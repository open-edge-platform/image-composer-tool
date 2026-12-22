package validate

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const sha64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func downloadSchemaTemplate(source, files string) string {
	// An ISO baseline writes an ISO; a disk image baseline writes a disk image.
	imageType := "raw"
	if strings.Contains(source, "format: iso") {
		imageType = "iso"
	}
	return fmt.Sprintf(`image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: %s
baseline:
  mode: overlay
  source:
%s
systemConfig:
  name: t
%s`, imageType, source, files)
}

// TestSchemaChecksBaselineAndDownloadFields confirms the schema itself, not only
// the Go validation, refuses the combinations the Go validation refuses.
func TestSchemaChecksBaselineAndDownloadFields(t *testing.T) {
	isoURL := "    url: https://example.com/a.iso\n    format: iso\n"
	files := func(final, url, headers string) string {
		return fmt.Sprintf("  additionalFiles:\n    - final: %s\n      download:\n        url: %s\n        sha256: %s\n%s", final, url, sha64, headers)
	}
	cases := []struct {
		name    string
		source  string
		files   string
		wantErr bool
	}{
		{"iso url with sha256", isoURL + "    sha256: " + sha64 + "\n", "", false},
		{"iso url without sha256", isoURL, "", true},
		{"sha256 on a raw baseline", "    path: /a.img\n    format: raw\n    sha256: " + sha64 + "\n", "", true},
		{"sha256 without format", "    path: /a.img\n    sha256: " + sha64 + "\n", "", true},
		{"baseline url with userinfo", "    url: https://user:pw@example.com/a.iso\n    format: iso\n    sha256: " + sha64 + "\n", "", true},
		{"download to absolute path", "    path: /a.img\n    format: raw\n", files("/opt/x", "https://example.com/x", ""), false},
		{"download to relative path", "    path: /a.img\n    format: raw\n", files("opt/x", "https://example.com/x", ""), true},
		{"download url with userinfo", "    path: /a.img\n    format: raw\n", files("/opt/x", "https://u@example.com/x", ""), true},
		{"download url without host", "    path: /a.img\n    format: raw\n", files("/opt/x", "https:///x", ""), true},
		{"download header name", "    path: /a.img\n    format: raw\n", files("/opt/x", "https://example.com/x", "        headers:\n          Accept: text/plain\n"), false},
		{"download underscore header name", "    path: /a.img\n    format: raw\n", files("/opt/x", "https://example.com/x", "        headers:\n          X_API_KEY: v\n"), false},
		{"download bad header name", "    path: /a.img\n    format: raw\n", files("/opt/x", "https://example.com/x", "        headers:\n          \"Bad Name\": v\n"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(downloadSchemaTemplate(c.source, c.files)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			data, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			err = ValidateImageTemplateJSON(data)
			if c.wantErr && err == nil {
				t.Errorf("expected the schema to refuse this template")
			}
			if !c.wantErr && err != nil {
				t.Errorf("expected the schema to accept this template, got: %v", err)
			}
		})
	}
}
