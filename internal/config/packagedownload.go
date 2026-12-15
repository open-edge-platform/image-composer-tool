package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
)

// PackageDownload is a developmental package file that is not in any apt
// repository, fetched at build time into a repository entry's local repository. It
// differs from a plain entry of "packages" in that its content is pinned: the build
// fails when the file does not match SHA256.
type PackageDownload struct {
	// URL is the https location of a .deb, or of an archive (.tar, .tar.gz, .tgz,
	// .zip) that holds .deb files. The file name is the last segment of the URL path.
	URL string `yaml:"url"`
	// SHA256 is the hex SHA-256 the downloaded file must have. Required.
	SHA256 string `yaml:"sha256"`
	// TokenEnv names an environment variable that holds a bearer token. It is sent as
	// "Authorization: Bearer <value>" and only to the host of URL. The token itself is
	// never written in a template.
	TokenEnv string `yaml:"tokenEnv,omitempty"`
	// Headers are extra request headers, for example Accept for the GitHub contents
	// API. Authorization is set with TokenEnv, not here.
	Headers map[string]string `yaml:"headers,omitempty"`
	// CACert is an absolute path to a PEM file of one more certificate authority to
	// trust for this download, on top of the system's, for servers that use a private CA.
	CACert string `yaml:"caCert,omitempty"`
}

var (
	envVarNamePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	headerNamePattern   = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$") // an RFC 9110 token
	forbiddenHeaderName = map[string]bool{"authorization": true, "host": true, "cookie": true, "content-length": true}
)

// Validate checks a download; label names its owner in error messages.
func (d PackageDownload) Validate(label string) error {
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		// The URL may carry a signed query, so the message names only its location.
		return fmt.Errorf("%s: download url %s must be an https URL", label, network.RedactURL(d.URL))
	}
	if u.User != nil {
		return fmt.Errorf("%s: download url must not carry credentials; use tokenEnv", label)
	}
	if !sha256HexPattern.MatchString(strings.ToLower(d.SHA256)) {
		return fmt.Errorf("%s: download %s needs a 64-digit hex sha256", label, u.Host+u.Path)
	}
	if d.TokenEnv != "" && !envVarNamePattern.MatchString(d.TokenEnv) {
		return fmt.Errorf("%s: tokenEnv %q is not an environment variable name", label, d.TokenEnv)
	}
	for name, value := range d.Headers {
		if !headerNamePattern.MatchString(name) {
			return fmt.Errorf("%s: header name %q is not valid", label, name)
		}
		if forbiddenHeaderName[strings.ToLower(name)] {
			return fmt.Errorf("%s: header %q cannot be set here (use tokenEnv for credentials)", label, name)
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("%s: header %q has a control character in its value", label, name)
		}
	}
	if d.CACert != "" && !filepath.IsAbs(d.CACert) {
		return fmt.Errorf("%s: caCert %q must be an absolute path", label, d.CACert)
	}
	return nil
}

// packageDownloadName is the file name of a repository download: a package, or an
// archive the importer can read.
var packageDownloadName = regexp.MustCompile(`\.(deb|tar|tar\.gz|tgz|zip)$`)

// validateRepositoryFile checks the file a repository download saves: found at
// build time otherwise, when the importer meets a file it cannot read.
func (d PackageDownload) validateRepositoryFile(label string) error {
	name, err := network.FilenameFromURL(d.URL)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if !packageDownloadName.MatchString(strings.ToLower(name)) {
		return fmt.Errorf("%s: download %q must be a .deb, or a .tar, .tar.gz, .tgz or .zip archive of .deb files", label, name)
	}
	return nil
}
