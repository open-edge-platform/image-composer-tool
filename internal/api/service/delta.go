// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"gopkg.in/yaml.v3"
)

// imageNameRe mirrors the schema pattern for image.name
// (#/$defs/Image/properties/name): starts and ends with an alphanumeric,
// dashes/underscores allowed in between. Enforced here too because the name
// is embedded in a generated delta before the schema ever sees it, and
// because it lands in build artifact filenames.
var imageNameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9\-_]*[a-zA-Z0-9])?$`)

// maxImageNameLen bounds the override independently of the schema's general
// string limits: the name becomes part of an artifact filename on disk.
const maxImageNameLen = 64

// packageEntryRe mirrors the schema pattern for systemConfig.packages items
// (#/$defs/SystemConfig/properties/packages/items). It admits the glob forms
// the schema documents (*, ?, bracket ranges) and the `name_version` pin form
// the resolvers match, since a Debian or rpm version uses only characters this
// set already allows. Enforced here as well as by the schema because a bad
// entry is easier to attribute at the field that produced it than inside a
// generated delta's validation failure.
var packageEntryRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:~*?\[\]-]*$`)

const (
	// maxPackages bounds how many packages one selection may carry, matching the
	// OpenAPI maxItems. It is a request-size guard, not a build limit: the
	// curated templates themselves list far more.
	maxPackages = 256
	// maxPackageEntryLen bounds a single entry. A pinned name_version is the
	// long case and stays well under this.
	maxPackageEntryLen = 256
)

// ValidatePackages reports whether every entry is a legal
// systemConfig.packages value, rejecting duplicates and an over-long list. An
// empty slice is valid (nothing selected).
func ValidatePackages(packages []string) error {
	if len(packages) > maxPackages {
		return fmt.Errorf("too many packages: %d exceeds the limit of %d", len(packages), maxPackages)
	}
	seen := make(map[string]bool, len(packages))
	for _, p := range packages {
		switch {
		case p == "":
			return fmt.Errorf("package name must not be empty")
		case len(p) > maxPackageEntryLen:
			return fmt.Errorf("package name exceeds %d characters", maxPackageEntryLen)
		case !packageEntryRe.MatchString(p):
			return fmt.Errorf("package %q must match %s", p, packageEntryRe.String())
		case seen[p]:
			// The schema marks the array uniqueItems, so a duplicate would fail
			// the generated delta's validation anyway — reported here instead so
			// the message names the package.
			return fmt.Errorf("package %q listed more than once", p)
		}
		seen[p] = true
	}
	return nil
}

// ValidateBaseImage checks a base image override: an absolute path on the
// server, or an https URL the build downloads, checked as the build checks
// baseline.source. Empty means "not overridden".
func ValidateBaseImage(image string) error {
	if image == "" {
		return nil
	}
	if strings.ContainsAny(image, "\n\r") {
		return fmt.Errorf("base image %q must be a single line", image)
	}
	if isBaseImageURL(image) {
		return (&config.BaselineSource{URL: image}).Validate()
	}
	if !filepath.IsAbs(image) || filepath.Clean(image) != image {
		return fmt.Errorf("base image %q must be an absolute path on the server, such as /images/ubuntu-26.04-base.raw, or an https URL", image)
	}
	return nil
}

// isBaseImageURL reports whether a base image is a URL (baseline.source.url)
// rather than a local path (baseline.source.path): anything with a scheme.
func isBaseImageURL(image string) bool {
	return strings.Contains(image, "://")
}

// isFile reports whether path is a regular file the server can see.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// packageName returns the package-name part of an entry, dropping a
// `name_version` pin's version. A version begins with a digit (an epoch is
// numeric too), so a suffix that doesn't is part of the name itself —
// createrepo_c is one package, not createrepo pinned to version "c".
//
// Used only to match entries by package name; nothing here rewrites what the
// user chose.
func packageName(entry string) string {
	i := strings.Index(entry, "_")
	if i <= 0 || i == len(entry)-1 {
		return entry
	}
	if c := entry[i+1]; c < '0' || c > '9' {
		return entry
	}
	return entry[:i]
}

// ValidateImageName reports whether name is a legal image.name override, or ""
// (not overridden).
func ValidateImageName(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > maxImageNameLen {
		return fmt.Errorf("image name exceeds %d characters", maxImageNameLen)
	}
	if !imageNameRe.MatchString(name) {
		return fmt.Errorf("image name %q must match %s", name, imageNameRe.String())
	}
	return nil
}

// deltaTemplate is the minimal on-disk shape of a generated extends delta.
// Deliberately its own type rather than config.ImageTemplate: that struct's
// Image/Target/SystemConfig/Disk fields mostly lack `omitempty`, so marshaling
// it emits empty collections and zero-valued blocks that the schema's
// additionalProperties:false would then have to tolerate. This type only ever
// carries what Advanced mode currently allows a user to change.
type deltaTemplate struct {
	Extends string            `yaml:"extends"`
	Image   config.ImageInfo  `yaml:"image"`
	Target  config.TargetInfo `yaml:"target"`
	// SystemConfig is a local minimal type for the same reason the struct above
	// isn't config.ImageTemplate: config.SystemConfig's own Packages field lacks
	// omitempty, so embedding it would emit `packages: []` for a selection with
	// nothing in it.
	SystemConfig *deltaSystemConfig `yaml:"systemConfig,omitempty"`
	// PackageRepositories is safe to reuse from config: its fields carry
	// omitempty except Codename and PKey, both of which a delta always sets.
	PackageRepositories []config.PackageRepository `yaml:"packageRepositories,omitempty"`
	// Disk is the request's own override, emitted verbatim. Unlike the fields
	// above there is nothing to merge with the parent's: the extends merge
	// replaces disk wholesale (config/merge.go), so the override has to be the
	// complete block and the delta simply restates it. DiskOverride carries
	// omitempty throughout, so an unset field is omitted rather than emitted
	// zero-valued.
	Disk *DiskOverride `yaml:"disk,omitempty"`
	// Baseline carries a changed base image. extends replaces the whole
	// baseline block, so it is the parent's block with the new path.
	Baseline *config.Baseline `yaml:"baseline,omitempty"`
}

// deltaSystemConfig is the only systemConfig a delta ever declares. Advanced
// mode changes no other field of it, and the merge unions packages across the
// chain, so listing just the additions is enough.
type deltaSystemConfig struct {
	Packages []string `yaml:"packages,omitempty"`
	// Dkms is emitted only when the selection includes an Edge Pack package.
	// A pointer, not a value: config.Dkms's `enabled` is required by the
	// schema, so a zero-valued block would emit `dkms: {enabled: false}` into
	// every delta and override a parent template that had turned it on.
	Dkms *deltaDkms `yaml:"dkms,omitempty"`
	// Users carries credentials for accounts the parent already declares. The
	// merge matches on name and unions the key lists, so an entry here adds a
	// login to the parent's user rather than replacing it.
	Users []deltaUser `yaml:"users,omitempty"`
}

// deltaUser attaches a login to an account the parent template already
// declares, or declares a brand-new account. A name the parent knows
// identifies that account; a name it does not know creates one, which is what
// mergeUsers does with a child-only entry.
//
// hash_algo is deliberately absent: Password is always a complete crypt(3)
// hash by the time it gets here (config.HashPasswordForHost), and
// setUserPassword applies such a value with `usermod -p` as-is. Declaring an
// algorithm would instead make it hash the hash.
//
// The non-credential fields are only ever set for a new account. For a
// credential override they stay zero on purpose, since attaching a password or
// SSH key must never modify a curated account's privileges or shell — and
// mergeUserConfig keys "did the child change privileges?" off exactly these
// fields being present.
type deltaUser struct {
	Name              string   `yaml:"name"`
	Password          string   `yaml:"password,omitempty"`
	PasswordMaxAge    *int     `yaml:"passwordMaxAge,omitempty"`
	StartupScript     string   `yaml:"startupScript,omitempty"`
	Groups            []string `yaml:"groups,omitempty"`
	Sudo              bool     `yaml:"sudo,omitempty"`
	Home              string   `yaml:"home,omitempty"`
	Shell             string   `yaml:"shell,omitempty"`
	SSHAuthorizedKeys []string `yaml:"sshAuthorizedKeys,omitempty"`
}

// deltaDkms is systemConfig.dkms as a delta declares it: the enable switch and
// nothing else. `modules` is deliberately left unset — without it ICT runs
// `dkms autoinstall` for every module the installed packages registered, which
// is what an Edge Pack selection wants, since which DKMS sources the chosen
// metapackages pull in is owned by their Debian control files and not by this
// catalog. Secure Boot signing is likewise not declared: it needs real key
// material, which the Web UI has no way to supply.
type deltaDkms struct {
	Enabled bool `yaml:"enabled"`
}

// buildDelta renders the extends delta for a selection against its curated
// parent, applying the requested overrides. Deterministic: the same parent,
// image info, and selection always produce the same bytes, so the file the
// Review step resolves and the file a build runs can be generated
// independently and still agree.
//
// parentTemplate is the manifest's template filename (a bare, already
// safeTemplatePath-validated name) — used as-is as the `extends` value so the
// delta references its parent as a sibling, satisfying the containment guard
// in resolveExtendsParentPath.
//
// repos are the already-mapped packageRepositories entries for sel.Repos; the
// mapping needs the catalog, which buildDelta deliberately does not reach for,
// so the caller supplies them (see Service.toTemplateRepos).
//
// edgePackNames is the set of package names the Edge Pack catalog publishes
// (Service.edgePackNameSet). Supplied by the caller for the same reason repos
// are. A nil set simply means no selection is ever recognised as Edge Pack,
// which is what the plain-package tests want.
func buildDelta(parentTemplate string, parentImage config.ImageInfo, parentTarget config.TargetInfo,
	sel Selection, repos []config.PackageRepository, edgePackNames map[string]bool) ([]byte, error) {
	return buildDeltaWithBaseline(parentTemplate, parentImage, parentTarget, nil, sel, repos, edgePackNames)
}

// errBadBaseImage marks a base image override the matched template can't
// take, a client error.
var errBadBaseImage = errors.New("bad base image")

// buildDeltaWithBaseline is buildDelta for a parent whose baseline block is
// known, so a base image override (sel.BaseImage) can be applied to it.
func buildDeltaWithBaseline(parentTemplate string, parentImage config.ImageInfo, parentTarget config.TargetInfo,
	parentBaseline *config.Baseline, sel Selection, repos []config.PackageRepository, edgePackNames map[string]bool) ([]byte, error) {
	name := parentImage.Name
	if sel.ImageName != "" {
		name = sel.ImageName
	}
	d := deltaTemplate{
		Extends:             parentTemplate,
		Image:               config.ImageInfo{Name: name, Version: parentImage.Version},
		Target:              parentTarget,
		PackageRepositories: repos,
	}
	if sel.BaseImage != "" {
		if parentBaseline == nil || parentBaseline.Mode != config.BaselineModeOverlay {
			return nil, fmt.Errorf("%w: a base image applies only to a template built on one (baseline.mode: overlay)", errBadBaseImage)
		}
		b := *parentBaseline
		src := config.BaselineSource{}
		if parentBaseline.Source != nil {
			src = *parentBaseline.Source
		}
		// A source sets exactly one of path or url.
		if isBaseImageURL(sel.BaseImage) {
			src.Path, src.URL = "", sel.BaseImage
		} else {
			src.Path, src.URL = sel.BaseImage, ""
		}
		b.Source = &src
		d.Baseline = &b
	}
	if len(sel.Packages) > 0 {
		// Sorted rather than kept in click order, so the delta the Review pane
		// shows depends only on *which* packages were chosen and not on the order
		// they were clicked in — the same selection always renders the same file,
		// which is what makes the Delta view diffable against a previous compose.
		// Package order within systemConfig.packages carries no build meaning;
		// dependencies are resolved, not installed positionally.
		pkgs := make([]string, len(sel.Packages))
		copy(pkgs, sel.Packages)
		sort.Strings(pkgs)
		d.SystemConfig = &deltaSystemConfig{Packages: pkgs}
		if selectsEdgePack(pkgs, edgePackNames) {
			d.SystemConfig.Dkms = &deltaDkms{Enabled: true}
		}
	}
	if users := deltaUsers(sel.Credentials, sel.NewUsers); len(users) > 0 {
		if d.SystemConfig == nil {
			d.SystemConfig = &deltaSystemConfig{}
		}
		d.SystemConfig.Users = users
	}
	d.Disk = sel.Disk
	data, err := yaml.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("marshaling delta template: %w", err)
	}
	jsonData, convErr := yamlToJSONForValidation(string(data))
	if convErr != "" {
		return nil, fmt.Errorf("generated delta is not valid YAML: %s", convErr)
	}
	if issues := validate.ValidateUserTemplateIssues(jsonData); hasErrorIssue(issues) {
		return nil, fmt.Errorf("generated delta failed validation: %v", issues)
	}
	return data, nil
}

// deltaUsers renders validated credentials and new accounts as delta user
// entries, sorted by name for the same reason packages are: the same selection
// must always produce the same bytes, so the Review pane's delta is diffable.
//
// Passwords are expected to arrive already hashed (validateCredentials and
// validateNewUsers do it); this does not hash, so that a plain-text value can
// never be emitted by a caller that skipped validation.
func deltaUsers(creds []CredentialInput, newUsers []NewUserInput) []deltaUser {
	if len(creds) == 0 && len(newUsers) == 0 {
		return nil
	}
	out := make([]deltaUser, 0, len(creds)+len(newUsers))
	for _, c := range creds {
		u := deltaUser{Name: c.User, Password: c.Password}
		if c.SSHAuthorizedKey != "" {
			u.SSHAuthorizedKeys = []string{c.SSHAuthorizedKey}
		}
		out = append(out, u)
	}
	for _, n := range newUsers {
		u := deltaUser{
			Name:           n.User,
			Password:       n.Password,
			PasswordMaxAge: n.PasswordMaxAge,
			StartupScript:  n.StartupScript,
			Groups:         n.Groups,
			Sudo:           n.Sudo,
			Home:           n.Home,
			Shell:          n.Shell,
		}
		if n.SSHAuthorizedKey != "" {
			u.SSHAuthorizedKeys = []string{n.SSHAuthorizedKey}
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// redactDeltaYAML re-renders a generated delta with every password replaced,
// for returning to a caller. The bytes written to disk for the build keep the
// real value; only this display copy is scrubbed.
//
// Falls back to dropping the YAML entirely if it cannot be parsed back: an
// unreadable delta is worth losing from the Review pane, a leaked credential
// is not.
func redactDeltaYAML(data []byte) string {
	var d deltaTemplate
	if err := yaml.Unmarshal(data, &d); err != nil {
		logger.Logger().Warnf("compose: re-reading generated delta for redaction failed, omitting it: %v", err)
		return ""
	}
	if d.SystemConfig == nil || len(d.SystemConfig.Users) == 0 {
		return string(data)
	}
	for i := range d.SystemConfig.Users {
		if d.SystemConfig.Users[i].Password != "" {
			d.SystemConfig.Users[i].Password = config.RedactedValue
		}
	}
	out, err := yaml.Marshal(d)
	if err != nil {
		logger.Logger().Warnf("compose: re-rendering redacted delta failed, omitting it: %v", err)
		return ""
	}
	return string(out)
}

// selectsEdgePack reports whether any selected entry is an Edge Pack package.
//
// Compared on the package name alone, so a version-pinned pick
// (`intel-edge-npu_1.2.3`) counts exactly as the unpinned one does — the pin
// changes which build is installed, not whether it ships DKMS module sources.
func selectsEdgePack(packages []string, edgePackNames map[string]bool) bool {
	for _, entry := range packages {
		if edgePackNames[packageName(entry)] {
			return true
		}
	}
	return false
}

// hasErrorIssue reports whether any issue is error-severity (warnings are
// tolerated; the delta is machine-generated and minimal by construction, so an
// error here means a generator bug, not a user mistake).
func hasErrorIssue(issues []validate.Issue) bool {
	for _, iss := range issues {
		if iss.Severity == validate.SeverityError {
			return true
		}
	}
	return false
}

// openTemplate writes a template the user opened in Author mode beside the
// matched one (tmpl, at path), so relative paths in it resolve as they do for
// the matched template. It returns the written file's path, its name relative
// to TemplatesDir (what a delta extends), and a cleanup func that removes it.
func (s *Service) openTemplate(tmpl, path, text string) (string, string, func(), error) {
	if !s.cfg.Authoring {
		return "", "", nil, newError(http.StatusForbidden, "FORBIDDEN",
			"opening a template needs the authoring capability")
	}
	var top map[string]any
	if err := yaml.Unmarshal([]byte(text), &top); err != nil {
		return "", "", nil, newError(http.StatusBadRequest, "BAD_REQUEST",
			"the opened template is not valid YAML: "+err.Error())
	}
	if _, ok := top["extends"]; ok {
		return "", "", nil, newError(http.StatusBadRequest, "BAD_REQUEST",
			"the opened template uses extends, which Author mode doesn't support yet")
	}
	return writeBeside(tmpl, path, text)
}

// writeBeside writes a server-made variant of the template tmpl (at path) beside
// it, under a server-chosen name, so relative paths in it resolve as they do for
// tmpl. Returns the same three values as openTemplate.
func writeBeside(tmpl, path, text string) (string, string, func(), error) {
	name := ".ict-open-" + uuid.NewString() + ".yml"
	full := filepath.Join(filepath.Dir(path), name)
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		return "", "", nil, newError(http.StatusInternalServerError, "TEMPLATE_INVALID",
			fmt.Sprintf("writing the template: %v", err))
	}
	return full, filepath.ToSlash(filepath.Join(filepath.Dir(tmpl), name)), func() { _ = os.Remove(full) }, nil
}

// withCommandOrder applies sel.Commands to the template tmpl (at path), whose
// text is given when it is an opened template rather than a file of the
// catalog. It returns the template to resolve in its place, written beside it,
// a cleanup func, and whether the order differed from the template's own - or
// path, tmpl, a no-op and false when sel asks for no reorder or for the order
// the template already has. A bad order is an *Error (400).
func withCommandOrder(tmpl, path, text string, sel Selection) (string, string, func(), bool, error) {
	noop := func() {}
	if len(sel.Commands) == 0 {
		return path, tmpl, noop, false, nil
	}
	if text == "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", "", nil, false, newError(http.StatusInternalServerError, "TEMPLATE_STAT_FAILED",
				fmt.Sprintf("reading matched template file: %v", err))
		}
		text = string(raw)
	}
	out, changed, err := applyCommandOrder(text, sel.Commands)
	if err != nil {
		return "", "", nil, false, err
	}
	if !changed {
		return path, tmpl, noop, false, nil
	}
	full, name, cleanup, err := writeBeside(tmpl, path, out)
	if err != nil {
		return "", "", nil, false, err
	}
	return full, name, cleanup, true, nil
}

// applyCommandOrder is reorderCommands for a caller that reports errors over
// HTTP: a bad order is a 400, a template it can't rewrite a 422.
func applyCommandOrder(text string, order []string) (string, bool, error) {
	out, changed, err := reorderCommands([]byte(text), order)
	if err != nil {
		if errors.Is(err, errBadCommandOrder) {
			return "", false, newError(http.StatusBadRequest, "BAD_REQUEST", err.Error())
		}
		return "", false, newError(http.StatusUnprocessableEntity, "TEMPLATE_INVALID", err.Error())
	}
	return string(out), changed, nil
}

// writeDelta writes a generated delta into TemplatesDir under a server-chosen
// name, never a user-derived one. The extends containment guard
// (resolveExtendsParentPath) requires the parent to resolve at or below the
// child's directory, so the delta cannot live in the per-build work
// directory — it must be a sibling of the curated templates it extends.
//
// The returned cleanup func removes the file; callers must invoke it once the
// delta is no longer needed (compose: immediately after use; build: once the
// build finishes and the resolved template has been archived).
func (s *Service) writeDelta(data []byte) (path string, cleanup func(), err error) {
	base, absErr := filepath.Abs(s.cfg.TemplatesDir)
	if absErr != nil {
		return "", nil, fmt.Errorf("resolving templates dir: %w", absErr)
	}
	name := ".ict-adv-" + uuid.NewString() + ".yml"
	full := filepath.Join(base, name)
	if err := os.WriteFile(full, data, 0o600); err != nil {
		return "", nil, fmt.Errorf("writing delta template: %w", err)
	}
	return full, func() { _ = os.Remove(full) }, nil
}
