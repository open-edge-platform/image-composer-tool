package config

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
	"gopkg.in/yaml.v3"
)

// OEPInstallerPinFile is the file that pins the OEP Installer package lists a
// template's systemConfig.oepInstaller.list names. ICT looks for it next to the
// template and in each parent directory.
const OEPInstallerPinFile = "oep-installer.pin"

var (
	// oepCommitRe matches a full Git commit SHA, which pins content for good.
	oepCommitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// oepDirectoryRe matches a relative directory whose segments are safe to put in
	// a URL path unescaped: no '#', '?', '%' or empty segments.
	oepDirectoryRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	// oepListNameRe matches a list name: the part of sbom-<name>.yaml.
	oepListNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

// oepInstallerPin is the content of OEPInstallerPinFile. A list's file is
// <repository>/<commit>/<directory>/sbom-<name>.yaml, and lists maps each
// name to the hex SHA-256 digest of that file.
type oepInstallerPin struct {
	Repository string            `yaml:"repository"` // raw.githubusercontent.com URL of the repository
	Commit     string            `yaml:"commit"`     // full commit SHA the lists are pinned to
	Directory  string            `yaml:"directory"`  // directory of the list files in the repository
	Lists      map[string]string `yaml:"lists"`      // list name to hex SHA-256 of its file
}

// loadOEPInstallerPin reads and validates the pin file at pinPath.
func loadOEPInstallerPin(pinPath string) (*oepInstallerPin, error) {
	data, err := security.SafeReadFile(pinPath, security.RejectSymlinks)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", pinPath, err)
	}
	var pin oepInstallerPin
	if err := yaml.Unmarshal(data, &pin); err != nil {
		return nil, fmt.Errorf("parse %s: %w", pinPath, err)
	}
	if err := pin.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", pinPath, err)
	}
	return &pin, nil
}

// validate checks every field, so a bad pin fails when the template loads and
// not when the list is downloaded.
func (p *oepInstallerPin) validate() error {
	if err := ValidateOEPInstallerURL("repository", p.Repository); err != nil {
		return err
	}
	// The commit, directory and file name are appended to the repository, so a
	// query or fragment would swallow them and the request would miss the list.
	if strings.ContainsAny(p.Repository, "?#") {
		return fmt.Errorf("repository must not contain a query or fragment (got %q)", p.Repository)
	}
	if !oepCommitRe.MatchString(p.Commit) {
		return fmt.Errorf("commit must be a full 40-character lowercase hex commit SHA (got %q)", p.Commit)
	}
	if !oepDirectoryRe.MatchString(p.Directory) || slices.ContainsFunc(strings.Split(p.Directory, "/"),
		func(seg string) bool { return seg == "." || seg == ".." }) {
		return fmt.Errorf("directory must be a relative path of letters, digits, '.', '_' and '-' inside the "+
			"repository (got %q)", p.Directory)
	}
	if len(p.Lists) == 0 {
		return fmt.Errorf("lists must name at least one list")
	}
	for name, sum := range p.Lists {
		if !oepListNameRe.MatchString(name) {
			return fmt.Errorf("invalid list name %q: must match %s", name, oepListNameRe.String())
		}
		if !sha256HexRe.MatchString(sum) {
			return fmt.Errorf("list %q: %q is not a 64-character hex SHA-256 digest", name, sum)
		}
	}
	return nil
}

// listURL returns the URL of the file for the list called name.
func (p *oepInstallerPin) listURL(name string) string {
	return strings.TrimRight(p.Repository, "/") + "/" + p.Commit + "/" +
		path.Join(p.Directory, "sbom-"+name+".yaml")
}

// resolveOEPInstallerList replaces systemConfig.oepInstaller.list, when set,
// with the sbomUrl and sbomSha256 the pin file gives for it, so everything after
// loading sees the same fields as a template that sets them itself. It reads
// the pin file next to templatePath or in a parent directory.
func resolveOEPInstallerList(t *ImageTemplate, templatePath string) error {
	o := &t.SystemConfig.OEPInstaller
	if o.List == "" {
		return nil
	}
	// The list replaces sbomUrl and sbomSha256, so a template that also sets one
	// must fail here instead of having it overwritten.
	if err := validateOEPInstallerList(*o); err != nil {
		return err
	}
	// A relative path would stop the search at the working directory, so a
	// template loaded as "t.yml" from its own folder could not find a pin file
	// above it.
	absPath, err := filepath.Abs(templatePath)
	if err != nil {
		return fmt.Errorf("systemConfig.oepInstaller.list %q: resolve %s: %w", o.List, templatePath, err)
	}
	pinPath, ok := ResolveTemplateRelativePath([]string{absPath}, OEPInstallerPinFile)
	if !ok {
		return fmt.Errorf("systemConfig.oepInstaller.list %q needs %s next to the template or in a parent directory",
			o.List, OEPInstallerPinFile)
	}
	pin, err := loadOEPInstallerPin(pinPath)
	if err != nil {
		return fmt.Errorf("systemConfig.oepInstaller.list %q: %w", o.List, err)
	}
	sum, ok := pin.Lists[o.List]
	if !ok {
		return fmt.Errorf("systemConfig.oepInstaller.list %q is not listed in %s", o.List, pinPath)
	}
	o.SBOMURL, o.SBOMSHA256, o.List = pin.listURL(o.List), sum, ""
	return validateOEPInstallerDownload("sbomUrl", o.SBOMURL, "sbomSha256", o.SBOMSHA256, true)
}
