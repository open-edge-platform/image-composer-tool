package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testPinCommit = "69450d03d4262d901d0051800b3357302bc0d58a"
	testPinList   = "handheld-blueprint-docker-ubuntu-24.04.5"
	testPinSum    = "c78ae31dc866f6a60fb06c3e4308cb8cf0fb1657ec955c6dd91aa2dd1a6121e2"
	testPinURL    = "https://raw.githubusercontent.com/open-edge-platform/edge-ai-libraries/" + testPinCommit +
		"/frameworks/oep-installer-cli/rendered/sbom-" + testPinList + ".yaml"
)

const testPinYAML = `repository: https://raw.githubusercontent.com/open-edge-platform/edge-ai-libraries
commit: ` + testPinCommit + `
directory: frameworks/oep-installer-cli/rendered
lists:
  ` + testPinList + `: ` + testPinSum + `
`

// listTemplateYAML is a template that names its package list with list.
const listTemplateYAML = `image:
  name: handheld
  version: "1.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: iso
systemConfig:
  name: handheld
  users:
    - name: edge
  oepInstaller:
    list: ` + testPinList + `
    user: edge
`

func writePinTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestLoadTemplateResolvesOEPInstallerList(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		pinPath string // relative to the temp dir; "" writes no pin file
		pin     string
		tmpl    string
		wantErr string
	}{
		{name: "pin file next to the template", pinPath: "tmpl/oep-installer.pin", pin: testPinYAML},
		{name: "pin file in a parent directory", pinPath: "oep-installer.pin", pin: testPinYAML},
		{name: "no pin file", wantErr: "needs oep-installer.pin"},
		{name: "unknown list", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, testPinList, "other-list"),
			wantErr: "is not listed in"},
		{name: "bad commit", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, testPinCommit, "main"),
			wantErr: "full 40-character"},
		{name: "bad digest", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, testPinSum, "abc123"),
			wantErr: "64-character hex"},
		{name: "directory escapes the repository", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, "frameworks/oep-installer-cli/rendered", "../other"),
			wantErr: "relative path of letters"},
		{name: "repository with a fragment", pinPath: "oep-installer.pin",
			pin:     strings.Replace(testPinYAML, "edge-ai-libraries\n", "edge-ai-libraries#release\n", 1),
			wantErr: "must not contain a query or fragment"},
		{name: "repository with a query", pinPath: "oep-installer.pin",
			pin:     strings.Replace(testPinYAML, "edge-ai-libraries\n", "edge-ai-libraries?ref=1\n", 1),
			wantErr: "must not contain a query or fragment"},
		{name: "directory with a fragment", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, "frameworks/oep-installer-cli/rendered", "rendered#v2"),
			wantErr: "relative path of letters"},
		{name: "directory with a query", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, "frameworks/oep-installer-cli/rendered", "rendered?x=1"),
			wantErr: "relative path of letters"},
		{name: "directory with a dot segment", pinPath: "oep-installer.pin",
			pin:     strings.ReplaceAll(testPinYAML, "frameworks/oep-installer-cli/rendered", "a/../b"),
			wantErr: "relative path of letters"},
		{name: "list with sbomSha256", pinPath: "oep-installer.pin", pin: testPinYAML,
			tmpl:    strings.Replace(listTemplateYAML, "    user: edge\n", "    sbomSha256: "+testPinSum+"\n    user: edge\n", 1),
			wantErr: "not failed"},
		{name: "list with sbomUrl", pinPath: "oep-installer.pin", pin: testPinYAML,
			tmpl:    strings.Replace(listTemplateYAML, "    user: edge\n", "    sbomUrl: "+testPinURL+"\n    user: edge\n", 1),
			wantErr: "oneOf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tmplPath := filepath.Join(dir, "tmpl", "handheld.yml")
			tmplYAML := tt.tmpl
			if tmplYAML == "" {
				tmplYAML = listTemplateYAML
			}
			writePinTestFile(t, tmplPath, tmplYAML)
			if tt.pinPath != "" {
				writePinTestFile(t, filepath.Join(dir, tt.pinPath), tt.pin)
			}
			tmpl, err := LoadTemplate(tmplPath, false)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("LoadTemplate error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadTemplate: %v", err)
			}
			o := tmpl.SystemConfig.OEPInstaller
			if o.SBOMURL != testPinURL || o.SBOMSHA256 != testPinSum {
				t.Errorf("sbomUrl/sbomSha256 = %q / %q, want %q / %q", o.SBOMURL, o.SBOMSHA256, testPinURL, testPinSum)
			}
			if o.List != "" {
				t.Errorf("list = %q after loading, want it cleared", o.List)
			}
		})
	}
}

func TestValidateOEPInstallerList(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(*OEPInstallerConfig)
		wantErr string
	}{
		{name: "list alone", mutate: func(o *OEPInstallerConfig) { o.SBOMURL, o.SBOMSHA256, o.List = "", "", testPinList }},
		{name: "list with sbomSha256", mutate: func(o *OEPInstallerConfig) {
			o.SBOMURL, o.List = "", testPinList
		}, wantErr: "cannot be combined"},
		{name: "bad list name", mutate: func(o *OEPInstallerConfig) {
			o.SBOMURL, o.SBOMSHA256, o.List = "", "", "../x"
		}, wantErr: "invalid systemConfig.oepInstaller.list"},
		{name: "neither list nor sbomUrl", mutate: func(o *OEPInstallerConfig) { o.SBOMURL, o.SBOMSHA256 = "", "" },
			wantErr: "sbomUrl is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := validOEPInstaller()
			tt.mutate(&o)
			err := validateOEPInstallerList(o)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("validateOEPInstallerList: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("validateOEPInstallerList error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestLoadTemplateRelativePathFindsParentPin loads a template by a relative
// path from its own directory, as `validate TEMPLATE.yml` does, and expects the
// pin file in a parent directory to be found. It changes the working directory,
// so it does not run in parallel.
func TestLoadTemplateRelativePathFindsParentPin(t *testing.T) {
	dir := t.TempDir()
	writePinTestFile(t, filepath.Join(dir, "tmpl", "handheld.yml"), listTemplateYAML)
	writePinTestFile(t, filepath.Join(dir, "oep-installer.pin"), testPinYAML)
	t.Chdir(filepath.Join(dir, "tmpl"))
	tmpl, err := LoadTemplate("handheld.yml", false)
	if err != nil {
		t.Fatalf("LoadTemplate: %v", err)
	}
	if got := tmpl.SystemConfig.OEPInstaller.SBOMURL; got != testPinURL {
		t.Errorf("sbomUrl = %q, want %q", got, testPinURL)
	}
}

// TestResolveOEPInstallerListRejectsDigest checks the resolver's own guard: it
// must not overwrite an sbomSha256 or sbomUrl that a template set next to list.
func TestResolveOEPInstallerListRejectsDigest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writePinTestFile(t, filepath.Join(dir, "oep-installer.pin"), testPinYAML)
	for _, o := range []OEPInstallerConfig{
		{List: testPinList, SBOMSHA256: testPinSum},
		{List: testPinList, SBOMURL: testPinURL},
	} {
		tmpl := &ImageTemplate{}
		tmpl.SystemConfig.OEPInstaller = o
		err := resolveOEPInstallerList(tmpl, filepath.Join(dir, "t.yml"))
		if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
			t.Errorf("resolveOEPInstallerList(%+v) error = %v, want it to contain %q", o, err, "cannot be combined")
		}
	}
}
