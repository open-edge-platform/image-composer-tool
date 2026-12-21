package validate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// loadFile reads a test file from the project root testdata directory.
func loadFile(t *testing.T, relPath string) []byte {
	t.Helper()
	// Determine project root relative to this test file
	root := filepath.Join("..") //, "..") //, "..", "..")
	fullPath := filepath.Join(root, relPath)
	data, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatalf("failed to read file %s: %v", fullPath, err)
	}
	return data
}

// Test new YAML image template format
func TestValidImageTemplate(t *testing.T) {
	v := loadFile(t, "../../image-templates/azl3/azl3-x86_64-edge-raw.yml")

	// Parse to generic JSON interface
	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Errorf("yml parsing error: %v", err)
		return
	}

	// Re‐marshal to JSON bytes
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Errorf("json marshaling error: %v", err)
		return
	}
	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected image-templates/azl3/azl3-x86_64-edge-raw.yml to pass, but got: %v", err)
	}
}

// TestOverlayReplaceKernelTemplateValid confirms the shipped kernel-replacement
// example template validates against the schema (exercising the replaceKernel
// definition and the replaceKernel => additive-and-upgrade conditional).
func TestOverlayReplaceKernelTemplateValid(t *testing.T) {
	v := loadFile(t, "../../image-templates/ubuntu24/ubuntu24-x86_64-overlay-replace-kernel-raw.yml")

	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected the replace-kernel template to pass, but got: %v", err)
	}
}

// TestOverlayReplaceKernelRequiresAdditiveAndUpgrade confirms the schema's
// conditional rejects overlayPolicy.replaceKernel under the default additive-only
// packageOperation.
func TestOverlayReplaceKernelRequiresAdditiveAndUpgrade(t *testing.T) {
	tmpl := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
baseline:
  mode: overlay
  source:
    path: /path/to/base.img
    format: raw
overlayPolicy:
  packageOperation: additive-only
  replaceKernel:
    package: linux-image-6.11.0-1004-oem
systemConfig:
  name: t
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(tmpl), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Error("expected replaceKernel under additive-only to fail schema validation")
	}
}

// overlayReplaceKernelTemplate renders a minimal overlay template with the given
// replaceKernel.package value, for schema-level (not just Go validate()) checks.
func overlayReplaceKernelTemplate(pkg string) string {
	return fmt.Sprintf(`image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
baseline:
  mode: overlay
  source:
    path: /path/to/base.img
    format: raw
overlayPolicy:
  packageOperation: additive-and-upgrade
  replaceKernel:
    package: %s
systemConfig:
  name: t
`, pkg)
}

// TestOverlayReplaceKernelSchemaAcceptsGlobWildcards confirms the JSON schema
// itself (not just internal/config's Go validate()) accepts the same glob
// wildcards in replaceKernel.package as an ordinary systemConfig package, and
// still rejects a disallowed character/whitespace, so the schema and the Go
// check cannot silently drift apart.
func TestOverlayReplaceKernelSchemaAcceptsGlobWildcards(t *testing.T) {
	cases := []struct {
		name    string
		pkg     string
		wantErr bool
	}{
		{"star glob", "linux-image-*-oem", false},
		{"question mark glob", "linux-image-?-oem", false},
		{"bracket range", "kernel-[0-9]*", false},
		{"disallowed shell metacharacter", "linux-image;reboot", true},
		{"embedded whitespace", "linux image", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(overlayReplaceKernelTemplate(c.pkg)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if c.wantErr && err == nil {
				t.Errorf("expected replaceKernel.package %q to fail schema validation", c.pkg)
			}
			if !c.wantErr && err != nil {
				t.Errorf("expected replaceKernel.package %q to pass schema validation, got: %v", c.pkg, err)
			}
		})
	}
}

// TestOverlayReplaceKernelSchemaAcceptsAdditionalFields confirms the JSON schema
// accepts replaceKernel.additionalPackages, enableExtraModules, and version
// together (not just the Go-level checks in internal/config).
func TestOverlayReplaceKernelSchemaAcceptsAdditionalFields(t *testing.T) {
	tmpl := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
baseline:
  mode: overlay
  source:
    path: /path/to/base.img
    format: raw
overlayPolicy:
  packageOperation: additive-and-upgrade
  replaceKernel:
    package: linux-image-6.11.0-1004-oem
    additionalPackages:
      - linux-headers-6.11.0-1004-oem
    enableExtraModules: "intel_vpu uas"
    version: "6.11.0-1004-oem"
systemConfig:
  name: t
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(tmpl), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected replaceKernel with additionalPackages/enableExtraModules/version to pass schema validation, got: %v", err)
	}
}

func TestInvalidImageTemplate(t *testing.T) {
	v := loadFile(t, "/testdata/invalid-image.yml")

	// Parse to generic JSON interface
	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Errorf("yml parsing error: %v", err)
		return
	}

	// Re‐marshal to JSON bytes
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Errorf("json marshaling error: %v", err)
		return
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected testdata/invalid-image.yml to fail validation")
	}
}

// Test merged template validation with the new single-object structure
func TestValidMergedTemplate(t *testing.T) {
	// Create a sample merged template in the new format
	mergedTemplateYAML := `image:
  name: test-merged-image
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

disk:
  name: Default
  size: 4GiB
  partitionTableType: gpt
  partitions:
    - id: boot
      type: esp
      flags:
        - esp
        - boot
      start: 1MiB
      end: 513MiB
      fsType: fat32
      mountPoint: /boot/efi
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: "0"
      fsType: ext4
      mountPoint: /

systemConfig:
  name: default
  description: Default system configuration
  bootloader:
    bootType: efi
    provider: systemd-boot
  users:
    - name: admin
      sudo: true
      shell: /bin/bash
  packages:
    - filesystem
    - kernel
    - systemd
  kernel:
    version: "6.12"
    cmdline: "quiet splash"
`

	// Parse to generic JSON interface
	var raw interface{}
	if err := yaml.Unmarshal([]byte(mergedTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	// Re-marshal to JSON bytes
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected merged template to pass validation, but got: %v", err)
	}
}

func TestValidateImageTemplateJSONPartitionOffsets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		imageType  string
		partitions string
		wantErr    bool
	}{
		{
			name:      "raw final partition uses rest of disk",
			imageType: "raw",
			partitions: `[
{"id":"boot","start":"1MiB","end":"513MiB"},
{"id":"root","start":"513MiB","end":"0"}]`,
		},
		{
			name:      "ISO final partition uses rest of installation disk",
			imageType: "iso",
			partitions: `[
{"id":"boot","start":"1MiB","end":"513MiB"},
{"id":"root","start":"513MiB","end":"0"}]`,
		},
		{
			name:       "end-relative start",
			imageType:  "raw",
			partitions: `[ {"id":"root","start":"-1MiB","end":"0"} ]`,
		},
		{
			name:       "absolute start with end-relative end",
			imageType:  "raw",
			partitions: `[ {"id":"root","start":"1MiB","end":"-1GiB"} ]`,
		},
		{
			name:      "multiple end-relative partitions",
			imageType: "iso",
			partitions: `[
{"id":"root","start":"1MiB","end":"-20GiB"},
{"id":"data","start":"-20GiB","end":"-4GiB"},
{"id":"swap","start":"-4GiB","end":"0"}]`,
		},
		{
			name:       "zero start",
			imageType:  "raw",
			partitions: `[ {"id":"root","start":"0","end":"1GiB"} ]`,
			wantErr:    true,
		},
		{
			name:      "non-final rest of disk",
			imageType: "raw",
			partitions: `[
{"id":"boot","start":"1MiB","end":"0"},
{"id":"root","start":"513MiB","end":"2GiB"}]`,
			wantErr: true,
		},
		{
			name:      "multiple rest of disk partitions",
			imageType: "raw",
			partitions: `[
{"id":"boot","start":"1MiB","end":"0"},
{"id":"root","start":"513MiB","end":"0"}]`,
			wantErr: true,
		},
		{
			name:       "end equals start",
			imageType:  "raw",
			partitions: `[ {"id":"root","start":"1GiB","end":"1GiB"} ]`,
			wantErr:    true,
		},
		{
			name:       "end precedes start",
			imageType:  "raw",
			partitions: `[ {"id":"root","start":"2GiB","end":"1GiB"} ]`,
			wantErr:    true,
		},
		{
			name:      "partition overlap",
			imageType: "raw",
			partitions: `[
{"id":"boot","start":"1MiB","end":"513MiB"},
{"id":"root","start":"512MiB","end":"0"}]`,
			wantErr: true,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			template := fmt.Sprintf(`{
"image":{"name":"partition-offset-test","version":"1.0.0"},
"target":{"os":"ubuntu","dist":"ubuntu24","arch":"x86_64","imageType":%q},
"disk":{"name":"test","partitions":%s},
"systemConfig":{}}`, test.imageType, test.partitions)

			err := ValidateImageTemplateJSON([]byte(template))

			if (err != nil) != test.wantErr {
				t.Errorf("ValidateImageTemplateJSON() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

// TestAdditionalFilesRejectsUnknownKey guards the schema tightening: a misspelled
// stage marker (e.g. "stgae") must FAIL validation rather than being silently
// dropped by YAML unmarshalling and copied in the default post-initramfs pass —
// which would produce an image where the file was not baked into the initramfs.
func TestAdditionalFilesRejectsUnknownKey(t *testing.T) {
	base := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: t
  additionalFiles:
    - local: /host/foo
      final: /etc/foo
      %s
`
	cases := []struct {
		name    string
		line    string
		wantErr bool
	}{
		{"valid stage passes", `stage: pre-initramfs`, false},
		{"empty stage passes", `stage: ""`, false},
		{"omitted stage passes", ``, false}, // no stage key at all — the backward-compat path
		{"typo'd stage key fails", `stgae: pre-initramfs`, true},
		{"unrelated unknown key fails", `mode: "0644"`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(fmt.Sprintf(base, tc.line)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if tc.wantErr && err == nil {
				t.Errorf("expected %q to fail schema validation, but it passed", tc.line)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("expected %q to pass schema validation, but got: %v", tc.line, err)
			}
		})
	}
}

func TestValidMergedTemplateWithWildcardPackages(t *testing.T) {
	mergedTemplateYAML := `image:
  name: test-merged-image
  version: "1.0.0"

target:
  os: edge-microvisor-toolkit
  dist: emt3
  arch: x86_64
  imageType: raw

systemConfig:
  name: default
  packages:
    - wayland*
    - libva*
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(mergedTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected wildcard package template to pass validation, but got: %v", err)
	}
}

func TestValidWSL2Template(t *testing.T) {
	wsl2TemplateYAML := `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  artifacts:
    - type: tar
      compression: gz

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(wsl2TemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected WSL2 template to pass validation, but got: %v", err)
	}
}

func TestInvalidWSL2TemplateWithPartitionTable(t *testing.T) {
	invalidTemplateYAML := `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  partitionTableType: gpt
  artifacts:
    - type: tar
      compression: gz

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected WSL2 template with partitionTableType to fail validation")
	}
}

func TestInvalidWSL2TemplateWithoutCompression(t *testing.T) {
	invalidTemplateYAML := `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  artifacts:
    - type: tar

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected WSL2 template without artifact compression to fail validation")
	}
}

func TestInvalidWSL2TemplateWithNonGzipCompression(t *testing.T) {
	invalidTemplateYAML := `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  artifacts:
    - type: tar
      compression: xz

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected WSL2 template with non-gz artifact compression to fail validation")
	}
}

func TestInvalidWSL2TemplateWithKernelSection(t *testing.T) {
	invalidTemplateYAML := `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  artifacts:
    - type: tar
      compression: gz

systemConfig:
  name: default
  kernel:
    version: "6.12"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected WSL2 template with kernel section to fail validation")
	}
}

func TestInvalidNonWSL2TemplateWithTarArtifact(t *testing.T) {
	tests := []struct {
		name      string
		template  string
		validate  func([]byte) error
		errSubstr string
	}{
		{
			name: "full-template-raw-image-with-tar-artifact",
			template: `image:
  name: test-raw-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

disk:
  name: default
  artifacts:
    - type: tar
      compression: gz

systemConfig:
  name: default
`,
			validate:  ValidateImageTemplateJSON,
			errSubstr: "not",
		},
		{
			name: "user-template-raw-image-with-tar-artifact",
			template: `image:
  name: test-raw-user-template
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

disk:
  name: default
  artifacts:
    - type: tar
      compression: gz
`,
			validate:  ValidateUserTemplateJSON,
			errSubstr: "not",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var raw interface{}
			if err := yaml.Unmarshal([]byte(tt.template), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}

			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}

			err = tt.validate(dataJSON)
			if err == nil {
				t.Fatalf("expected non-WSL2 template with tar artifact to fail validation")
			}
			if !strings.Contains(err.Error(), tt.errSubstr) {
				t.Fatalf("expected error to contain %q, got: %v", tt.errSubstr, err)
			}
		})
	}
}

func TestInvalidMergedTemplate(t *testing.T) {
	// Create an invalid merged template (missing required fields)
	invalidMergedTemplateYAML := `image:
  name: test-merged-image
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

# Missing systemConfig which is required
`

	// Parse to generic JSON interface
	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidMergedTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	// Re-marshal to JSON bytes
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected invalid merged template to fail validation")
	}
}

func TestInvalidMergedTemplateWithMalformedAllowPackage(t *testing.T) {
	invalidTemplateYAML := `image:
  name: test-merged-image
  version: "1.0.0"

target:
  os: edge-microvisor-toolkit
  dist: emt3
  arch: x86_64
  imageType: raw

packageRepositories:
  - codename: "emtNext"
    url: "https://example.com/repo"
    pkey: "[trusted=yes]"
    allowPackages:
      - qemu-audio-oss"

systemConfig:
  name: default
  packages:
    - qemu-system-x86
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(invalidTemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("expected template with malformed allowPackages entry to fail validation")
	}
}

// Test global config validation
func TestValidConfig(t *testing.T) {
	v := loadFile(t, "/testdata/valid-config.yml")

	if v == nil {
		t.Fatal("failed to load testdata/valid-config.yml")
	}
	dataJSON, err := yaml.YAMLToJSON(v)

	if err != nil {
		t.Fatalf("YAML→JSON conversion failed: %v", err)
	}
	if err := ValidateConfigJSON(dataJSON); err != nil {
		t.Errorf("validation failed: %v", err)
	}
}

func TestInvalidConfig(t *testing.T) {
	v := loadFile(t, "/testdata/invalid-config.yml")

	// Parse to generic JSON interface
	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Errorf("yml parsing error: %v", err)
		return
	}

	// Re‐marshal to JSON bytes
	dataJSON, err := yaml.YAMLToJSON(v)
	if err != nil {
		t.Errorf("json marshaling error: %v", err)
		return
	}

	if err := ValidateConfigJSON(dataJSON); err == nil {
		t.Errorf("expected invalid-config.json to fail validation: %v", err)
	}
}

// Test validation of template structure using external test files
func TestImageTemplateStructure(t *testing.T) {
	v := loadFile(t, "/testdata/complete-valid-template.yml")

	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Fatalf("failed to parse minimal template: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("failed to marshal to JSON: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("minimal template should be valid, but got: %v", err)
	}
}

func TestImageTemplateMissingFields(t *testing.T) {
	v := loadFile(t, "/testdata/incomplete-template.yml")

	var raw interface{}
	if err := yaml.Unmarshal(v, &raw); err != nil {
		t.Fatalf("failed to parse invalid template: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("failed to marshal to JSON: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Errorf("incomplete template should fail validation")
	}
}

// Table-driven test for multiple template validation scenarios
func TestImageTemplateValidation(t *testing.T) {
	tests := []struct {
		name        string
		file        string
		shouldPass  bool
		description string
	}{
		{
			name:        "ValidComplete",
			file:        "/testdata/complete-valid-template.yml",
			shouldPass:  true,
			description: "complete template with all optional fields",
		},
		{
			name:        "InvalidMissingImage",
			file:        "/testdata/missing-image-section.yml",
			shouldPass:  false,
			description: "template missing image section",
		},
		{
			name:        "InvalidMissingTarget",
			file:        "/testdata/missing-target-section.yml",
			shouldPass:  false,
			description: "template missing target section",
		},
		{
			name:        "InvalidWrongTypes",
			file:        "/testdata/wrong-field-types.yml",
			shouldPass:  false,
			description: "template with incorrect field types",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := loadFile(t, tt.file)

			var raw interface{}
			if err := yaml.Unmarshal(v, &raw); err != nil {
				t.Fatalf("failed to parse template %s: %v", tt.file, err)
			}

			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("failed to marshal to JSON: %v", err)
			}

			err = ValidateImageTemplateJSON(dataJSON)
			if tt.shouldPass && err != nil {
				t.Errorf("expected %s to pass validation (%s), but got error: %v", tt.file, tt.description, err)
			} else if !tt.shouldPass && err == nil {
				t.Errorf("expected %s to fail validation (%s), but it passed", tt.file, tt.description)
			}
		})
	}
}

// Test merged template validation scenarios
func TestMergedTemplateValidation(t *testing.T) {
	tests := []struct {
		name        string
		template    string
		shouldPass  bool
		description string
	}{
		{
			name: "ValidMinimalMerged",
			template: `image:
  name: test
  version: "1.0.0"
target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw
systemConfig:
  name: minimal
  packages:
    - filesystem
  kernel:
    version: "6.12"`,
			shouldPass:  true,
			description: "minimal valid merged template",
		},
		{
			name: "InvalidOSDistMismatch",
			template: `image:
  name: test
  version: "1.0.0"
target:
  os: azure-linux
  dist: emt3
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  packages:
    - filesystem
  kernel:
    version: "6.12"`,
			shouldPass:  false,
			description: "invalid OS/dist combination",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(tt.template), &raw); err != nil {
				t.Fatalf("failed to parse template: %v", err)
			}

			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("failed to marshal to JSON: %v", err)
			}

			err = ValidateImageTemplateJSON(dataJSON)
			if tt.shouldPass && err != nil {
				t.Errorf("expected %s to pass validation (%s), but got error: %v", tt.name, tt.description, err)
			} else if !tt.shouldPass && err == nil {
				t.Errorf("expected %s to fail validation (%s), but it passed", tt.name, tt.description)
			}
		})
	}
}
func TestValidateAgainstSchema_InvalidJSON(t *testing.T) {
	invalidJSON := []byte(`{invalid json}`)
	err := ValidateAgainstSchema("test.schema.json", []byte(`{}`), invalidJSON, "")
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Errorf("expected invalid JSON error, got: %v", err)
	}
}

func TestValidateAgainstSchema_InvalidSchema(t *testing.T) {
	invalidSchema := []byte(`{invalid schema}`)
	validJSON := []byte(`{}`)
	err := ValidateAgainstSchema("test.schema.json", invalidSchema, validJSON, "")
	if err == nil || !strings.Contains(err.Error(), "loading schema") {
		t.Errorf("expected schema loading error, got: %v", err)
	}
}

func TestValidateAgainstSchema_InvalidRef(t *testing.T) {
	// Valid empty schema, but ref does not exist
	schemaBytes := []byte(`{"$schema":"http://json-schema.org/draft-07/schema#"}`)
	validJSON := []byte(`{}`)
	err := ValidateAgainstSchema("test.schema.json", schemaBytes, validJSON, "#/not-a-real-ref")
	if err == nil || !strings.Contains(err.Error(), "compiling schema") {
		t.Errorf("expected compiling schema error for invalid ref, got: %v", err)
	}
}

func TestValidateAgainstSchema_ValidationFails(t *testing.T) {
	// Schema expects a string, but we provide a number
	schemaBytes := []byte(`{"type":"string"}`)
	data := []byte(`123`)
	err := ValidateAgainstSchema("test.schema.json", schemaBytes, data, "")
	if err == nil || !strings.Contains(err.Error(), "schema validation against") {
		t.Errorf("expected schema validation error, got: %v", err)
	}
}

func TestValidateAgainstSchema_ValidationPasses(t *testing.T) {
	// Schema expects a string, and we provide a string
	schemaBytes := []byte(`{"type":"string"}`)
	data := []byte(`"hello"`)
	err := ValidateAgainstSchema("test.schema.json", schemaBytes, data, "")
	if err != nil {
		t.Errorf("expected validation to pass, got: %v", err)
	}
}

func TestValidateUserTemplateJSON_CallsValidateAgainstSchema(t *testing.T) {
	// This test just ensures the function calls ValidateAgainstSchema with correct ref
	// We use a minimal valid user template (should fail schema, but that's fine)
	data := []byte(`{"foo":"bar"}`)
	err := ValidateUserTemplateJSON(data)
	if err == nil {
		t.Errorf("expected error due to schema mismatch, got nil")
	}
}

func TestValidateImageTemplateJSON_CallsValidateAgainstSchema(t *testing.T) {
	// This test just ensures the function calls ValidateAgainstSchema with correct ref
	data := []byte(`{"foo":"bar"}`)
	err := ValidateImageTemplateJSON(data)
	if err == nil {
		t.Errorf("expected error due to schema mismatch, got nil")
	}
}

func TestValidateConfigJSON_CallsValidateAgainstSchema(t *testing.T) {
	// This test just ensures the function calls ValidateAgainstSchema with correct schema
	data := []byte(`{"foo":"bar"}`)
	err := ValidateConfigJSON(data)
	if err == nil {
		t.Errorf("expected error due to schema mismatch, got nil")
	}
}
func TestValidateAgainstSchema_RefVariants(t *testing.T) {
	schemaBytes := []byte(`{
        "$schema":"http://json-schema.org/draft-07/schema#",
        "$defs": {
            "Test": {
                "$anchor": "Test",
                "type": "object",
                "properties": { "foo": { "type": "string" } },
                "required": ["foo"]
            }
        }
    }`)
	validJSON := []byte(`{"foo":"bar"}`)

	// These should pass
	err := ValidateAgainstSchema("inline", schemaBytes, validJSON, "#/$defs/Test")
	if err != nil {
		t.Errorf("expected validation to pass with #/$defs/Test, got: %v", err)
	}

	err = ValidateAgainstSchema("inline", schemaBytes, validJSON, "/$defs/Test")
	if err != nil {
		t.Errorf("expected validation to pass with /$defs/Test, got: %v", err)
	}

	// This will only work if your validator supports $anchor and you reference as "#Test"
	err = ValidateAgainstSchema("inline", schemaBytes, validJSON, "#Test")
	if err != nil {
		t.Logf("anchor #Test not supported by this validator: %v", err)
	}
}

func TestValidateAgainstSchema_InvalidJSONErrorMessage(t *testing.T) {
	schemaBytes := []byte(`{"type":"object"}`)
	invalidJSON := []byte(`{invalid}`)
	err := ValidateAgainstSchema("test.schema.json", schemaBytes, invalidJSON, "")
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Errorf("expected invalid JSON error, got: %v", err)
	}
}

func TestValidateAgainstSchema_ValidationErrorMessage(t *testing.T) {
	schemaBytes := []byte(`{"type":"object","required":["foo"]}`)
	data := []byte(`{}`)
	err := ValidateAgainstSchema("test.schema.json", schemaBytes, data, "")
	if err == nil || !strings.Contains(err.Error(), "schema validation against") {
		t.Errorf("expected schema validation error, got: %v", err)
	}
}

func TestValidateImageTemplateJSON_DelegatesToValidateAgainstSchema(t *testing.T) {
	// This test ensures ValidateImageTemplateJSON calls ValidateAgainstSchema with correct params.
	// We use a minimal valid template for the fullRef.
	data := []byte(`{"image":{"name":"n","version":"1.0.0"},"target":{"os":"azure-linux","dist":"azl3","arch":"x86_64","imageType":"raw"},"systemConfig":{"name":"n","packages":["filesystem"],"kernel":{"version":"6.12"}}}`)
	err := ValidateImageTemplateJSON(data)
	// Should fail unless schema accepts this, but we only care that it calls ValidateAgainstSchema.
	if err == nil {
		// If schema is permissive, that's fine.
	} else if !strings.Contains(err.Error(), "schema validation against") && !strings.Contains(err.Error(), "compiling schema") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateUserTemplateJSON_DelegatesToValidateAgainstSchema(t *testing.T) {
	// This test ensures ValidateUserTemplateJSON calls ValidateAgainstSchema with correct params.
	data := []byte(`{"image":{"name":"n","version":"1.0.0"},"target":{"os":"azure-linux","dist":"azl3","arch":"x86_64","imageType":"raw"}}`)
	err := ValidateUserTemplateJSON(data)
	if err == nil {
		// If schema is permissive, that's fine.
	} else if !strings.Contains(err.Error(), "schema validation against") && !strings.Contains(err.Error(), "compiling schema") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateConfigJSON_DelegatesToValidateAgainstSchema(t *testing.T) {
	// This test ensures ValidateConfigJSON calls ValidateAgainstSchema with correct params.
	data := []byte(`{"foo":"bar"}`)
	err := ValidateConfigJSON(data)
	if err == nil {
		// If schema is permissive, that's fine.
	} else if !strings.Contains(err.Error(), "schema validation against") && !strings.Contains(err.Error(), "compiling schema") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestPackageRepositoryTrustedYes validates that [trusted=yes] is accepted as a valid pkey value
func TestPackageRepositoryTrustedYes(t *testing.T) {
	templateYAML := `image:
  name: test-trusted-repo
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

packageRepositories:
  - codename: "noble"
    url: "https://example.com/repo"
    pkey: "[trusted=yes]"
    component: "main"

systemConfig:
  name: test
  packages:
    - test-package
  kernel:
    version: "6.14"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(templateYAML), &raw); err != nil {
		t.Fatalf("YAML parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("JSON marshaling error: %v", err)
	}

	// This should pass validation with [trusted=yes] as a valid pkey value
	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected template with [trusted=yes] pkey to pass validation, but got: %v", err)
	}
}

// TestPackageRepositoryWithURL validates that a normal URL pkey is still accepted
func TestPackageRepositoryWithURL(t *testing.T) {
	templateYAML := `image:
  name: test-url-repo
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

packageRepositories:
  - codename: "noble"
    url: "https://example.com/repo"
    pkey: "https://example.com/key.gpg"
    component: "main"

systemConfig:
  name: test
  packages:
    - test-package
  kernel:
    version: "6.14"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(templateYAML), &raw); err != nil {
		t.Fatalf("YAML parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("JSON marshaling error: %v", err)
	}

	// This should pass validation with a normal URL
	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected template with URL pkey to pass validation, but got: %v", err)
	}
}

// TestPackageRepositoryWithLocalPath validates that a local path repository
// with [trusted=yes] is accepted by schema validation.
func TestPackageRepositoryWithLocalPath(t *testing.T) {
	templateYAML := `image:
  name: test-local-path-repo
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

packageRepositories:
  - codename: "localdeb"
    path: "/data/image-composer-tool/localdeb"
    pkey: "[trusted=yes]"
    component: "main"

systemConfig:
  name: test
  packages:
    - test-package
  kernel:
    version: "6.14"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(templateYAML), &raw); err != nil {
		t.Fatalf("YAML parsing error: %v", err)
	}

	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("JSON marshaling error: %v", err)
	}

	if err := ValidateImageTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected template with local path repo to pass validation, but got: %v", err)
	}
}

func TestNetworkInterfaceInvalidCIDRRejected(t *testing.T) {
	templateYAML := `image:
  name: test-net-cidr
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  packages:
    - p
  kernel:
    version: "6.14"
  network:
    backend: systemd-networkd
    interfaces:
      - name: enp1s0
        addresses:
          - "888.888.888.888/24"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(templateYAML), &raw); err != nil {
		t.Fatalf("YAML parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("JSON marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Fatal("expected invalid IPv4 CIDR to fail schema validation")
	}
}

func TestNetworkInterfaceDHCPWithStaticAddressesRejected(t *testing.T) {
	templateYAML := `image:
  name: test-net-dhcp-static
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  packages:
    - p
  kernel:
    version: "6.14"
  network:
    backend: systemd-networkd
    interfaces:
      - name: enp1s0
        dhcp4: true
        addresses:
          - "192.168.1.10/24"
`

	var raw interface{}
	if err := yaml.Unmarshal([]byte(templateYAML), &raw); err != nil {
		t.Fatalf("YAML parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("JSON marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Fatal("expected dhcp4 with static addresses to fail schema validation")
	}
}

func TestValidateImageTemplateJSON_AutoExpand(t *testing.T) {
	tests := []struct {
		name        string
		templateYML string
		wantErr     bool
		errContains string
	}{
		{
			name: "rejects-immutability-enabled",
			templateYML: `image:
  name: test-autoexpand-immutable
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
disk:
  name: test
  size: 4GiB
  partitionTableType: gpt
  extendLastPartitionToFillDisk: true
  partitions:
    - id: boot
      type: esp
      start: 1MiB
      end: 513MiB
      fsType: fat32
      mountPoint: /boot/efi
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: "0"
      fsType: ext4
      mountPoint: /
systemConfig:
  name: test
  immutability:
    enabled: true
  packages:
    - p
  kernel:
    version: "6.14"
`,
			wantErr:     true,
			errContains: "immutability",
		},
		{
			name: "rejects-non-rootfs-last-partition",
			templateYML: `image:
  name: test-autoexpand-nonroot-last
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
disk:
  name: test
  size: 4GiB
  partitionTableType: gpt
  extendLastPartitionToFillDisk: true
  partitions:
    - id: boot
      type: esp
      start: 1MiB
      end: 513MiB
      fsType: fat32
      mountPoint: /boot/efi
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: 2561MiB
      fsType: ext4
      mountPoint: /
    - id: swap
      type: linux-swap
      start: 2561MiB
      end: "0"
      fsType: linux-swap
      mountPoint: none
systemConfig:
  name: test
  immutability:
    enabled: false
  packages:
    - p
  kernel:
    version: "6.14"
`,
			wantErr:     true,
			errContains: "last partition",
		},
		{
			name: "allows-rootfs-last-partition",
			templateYML: `image:
  name: test-autoexpand-valid
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
disk:
  name: test
  size: 4GiB
  partitionTableType: gpt
  extendLastPartitionToFillDisk: true
  partitions:
    - id: boot
      type: esp
      start: 1MiB
      end: 513MiB
      fsType: fat32
      mountPoint: /boot/efi
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: "0"
      fsType: ext4
      mountPoint: /
systemConfig:
  name: test
  immutability:
    enabled: false
  packages:
    - p
  kernel:
    version: "6.14"
`,
			wantErr: false,
		},
		{
			name: "rejects-iso-image-type",
			templateYML: `image:
  name: test-autoexpand-iso
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: iso
disk:
  name: test
  size: 4GiB
  partitionTableType: gpt
  extendLastPartitionToFillDisk: true
  partitions:
    - id: rootfs
      type: linux-root-amd64
      start: 1MiB
      end: "0"
      fsType: ext4
      mountPoint: /
systemConfig:
  name: test
  immutability:
    enabled: false
  packages:
    - p
  kernel:
    version: "6.14"
`,
			wantErr:     true,
			errContains: "imageType=\"iso\"",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var raw interface{}
			if err := yaml.Unmarshal([]byte(tt.templateYML), &raw); err != nil {
				t.Fatalf("YAML parsing error: %v", err)
			}

			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("JSON marshaling error: %v", err)
			}

			err = ValidateImageTemplateJSON(dataJSON)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected validation to fail")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got: %v", tt.errContains, err)
				}
				return
			}

			if err != nil {
				t.Fatalf("expected validation to pass, got: %v", err)
			}
		})
	}
}

func TestValidateUserTemplateJSON_AutoExpand(t *testing.T) {
	tests := []struct {
		name        string
		dataJSON    []byte
		wantErr     bool
		errContains string
	}{
		{
			name: "rejects-non-rootfs-last-partition",
			dataJSON: []byte(`{
	"image": {"name": "test-user-autoexpand", "version": "1.0.0"},
	"target": {"os": "ubuntu", "dist": "ubuntu24", "arch": "x86_64", "imageType": "raw"},
	"disk": {
		"name": "test",
		"extendLastPartitionToFillDisk": true,
		"partitions": [{"mountPoint": "/"}, {"mountPoint": "none"}]
	},
	"systemConfig": {"immutability": {"enabled": false}}
}`),
			wantErr:     true,
			errContains: "last partition",
		},
		{
			name: "rejects-iso-image-type",
			dataJSON: []byte(`{
	"image": {"name": "test-user-autoexpand-iso", "version": "1.0.0"},
	"target": {"os": "ubuntu", "dist": "ubuntu24", "arch": "x86_64", "imageType": "iso"},
	"disk": {
		"name": "test",
		"extendLastPartitionToFillDisk": true,
		"partitions": [{"mountPoint": "/"}]
	},
	"systemConfig": {"immutability": {"enabled": false}}
}`),
			wantErr:     true,
			errContains: "imageType=\"iso\"",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateUserTemplateJSON(tt.dataJSON)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected validation to fail")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got: %v", tt.errContains, err)
				}
				return
			}

			if err != nil {
				t.Fatalf("expected validation to pass, got: %v", err)
			}
		})
	}
}

func TestFDEEnabledRequiresPassphraseFile(t *testing.T) {
	base := `image:
  name: fde-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  fde:
    enabled: true
`

	validYAML := base + `    passphraseFile: "/tmp/fde-passphrase.txt"
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(validYAML), &raw); err != nil {
		t.Fatalf("yaml parse: %v", err)
	}
	validJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if err := ValidateImageTemplateJSON(validJSON); err != nil {
		t.Fatalf("expected valid FDE template to pass, got: %v", err)
	}

	invalidInlineYAML := base + `    passphrase: "secret"
`
	var rawInline interface{}
	if err := yaml.Unmarshal([]byte(invalidInlineYAML), &rawInline); err != nil {
		t.Fatalf("yaml parse inline passphrase: %v", err)
	}
	invalidInlineJSON, err := json.Marshal(rawInline)
	if err != nil {
		t.Fatalf("json marshal inline passphrase: %v", err)
	}
	if err := ValidateImageTemplateJSON(invalidInlineJSON); err == nil {
		t.Fatal("expected validation to fail when fde.passphrase is used")
	}

	var rawInvalid interface{}
	if err := yaml.Unmarshal([]byte(base), &rawInvalid); err != nil {
		t.Fatalf("yaml parse: %v", err)
	}
	invalidJSON, err := json.Marshal(rawInvalid)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if err := ValidateImageTemplateJSON(invalidJSON); err == nil {
		t.Fatal("expected validation to fail when fde.enabled is true without passphraseFile")
	}
}

func TestDkmsSecureBootEnabledRequiresSigningKeyAndCert(t *testing.T) {
	base := `image:
  name: dkms-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  dkms:
    enabled: true
    secureBoot:
      enabled: true
`

	toJSON := func(t *testing.T, y string) []byte {
		var raw interface{}
		if err := yaml.Unmarshal([]byte(y), &raw); err != nil {
			t.Fatalf("yaml parse: %v", err)
		}
		out, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("json marshal: %v", err)
		}
		return out
	}

	validYAML := base + `      signingKeyPath: "/run/secrets/edgepack/signing.key"
      signingCertPath: "/run/secrets/edgepack/signing.crt"
`
	if err := ValidateImageTemplateJSON(toJSON(t, validYAML)); err != nil {
		t.Fatalf("expected valid dkms secure boot template to pass, got: %v", err)
	}

	if err := ValidateImageTemplateJSON(toJSON(t, base)); err == nil {
		t.Fatal("expected validation to fail when secureBoot.enabled is true without signingKeyPath/signingCertPath")
	}
}

func TestDkmsSecureBootRetainSigningIdentityRequiresTargetPaths(t *testing.T) {
	base := `image:
  name: dkms-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  dkms:
    enabled: true
    secureBoot:
      enabled: true
      signingKeyPath: "/run/secrets/edgepack/signing.key"
      signingCertPath: "/run/secrets/edgepack/signing.crt"
      retainSigningIdentity: true
`

	toJSON := func(t *testing.T, y string) []byte {
		var raw interface{}
		if err := yaml.Unmarshal([]byte(y), &raw); err != nil {
			t.Fatalf("yaml parse: %v", err)
		}
		out, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("json marshal: %v", err)
		}
		return out
	}

	validYAML := base + `      targetKeyPath: "/var/lib/edgepack/secureboot/signing.key"
      targetCertPath: "/var/lib/edgepack/secureboot/signing.crt"
`
	if err := ValidateImageTemplateJSON(toJSON(t, validYAML)); err != nil {
		t.Fatalf("expected valid retainSigningIdentity template to pass, got: %v", err)
	}

	if err := ValidateImageTemplateJSON(toJSON(t, base)); err == nil {
		t.Fatal("expected validation to fail when retainSigningIdentity is true without targetKeyPath/targetCertPath")
	}
}

func TestDkmsSecureBootEnabledRequiresDkmsEnabled(t *testing.T) {
	toJSON := func(t *testing.T, y string) []byte {
		var raw interface{}
		if err := yaml.Unmarshal([]byte(y), &raw); err != nil {
			t.Fatalf("yaml parse: %v", err)
		}
		out, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("json marshal: %v", err)
		}
		return out
	}

	// dkms.enabled: false but secureBoot.enabled: true (with otherwise-valid
	// key/cert paths) is an internally contradictory manifest: buildDkmsModules
	// returns immediately when dkms.enabled is false, so signing never runs.
	contradictoryYAML := `image:
  name: dkms-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  dkms:
    enabled: false
    secureBoot:
      enabled: true
      signingKeyPath: "/run/secrets/edgepack/signing.key"
      signingCertPath: "/run/secrets/edgepack/signing.crt"
`
	if err := ValidateImageTemplateJSON(toJSON(t, contradictoryYAML)); err == nil {
		t.Fatal("expected validation to fail when secureBoot.enabled is true but dkms.enabled is false")
	}

	validYAML := `image:
  name: dkms-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  dkms:
    enabled: true
    secureBoot:
      enabled: true
      signingKeyPath: "/run/secrets/edgepack/signing.key"
      signingCertPath: "/run/secrets/edgepack/signing.crt"
`
	if err := ValidateImageTemplateJSON(toJSON(t, validYAML)); err != nil {
		t.Fatalf("expected valid dkms+secureBoot template to pass, got: %v", err)
	}
}

func TestDkmsRetainSigningIdentityRequiresSecureBootEnabled(t *testing.T) {
	toJSON := func(t *testing.T, y string) []byte {
		var raw interface{}
		if err := yaml.Unmarshal([]byte(y), &raw); err != nil {
			t.Fatalf("yaml parse: %v", err)
		}
		out, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("json marshal: %v", err)
		}
		return out
	}

	// secureBoot.enabled: false but retainSigningIdentity: true (with
	// otherwise-valid target paths) is contradictory: signDkmsModules, which
	// performs the retention copy, never runs when secureBoot.enabled is false.
	contradictoryYAML := `image:
  name: dkms-test
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: test
  dkms:
    enabled: true
    secureBoot:
      enabled: false
      retainSigningIdentity: true
      targetKeyPath: "/var/lib/edgepack/secureboot/signing.key"
      targetCertPath: "/var/lib/edgepack/secureboot/signing.crt"
`
	if err := ValidateImageTemplateJSON(toJSON(t, contradictoryYAML)); err == nil {
		t.Fatal("expected validation to fail when retainSigningIdentity is true but secureBoot.enabled is false")
	}
}

// overlayDiskSizeTemplate renders a minimal overlay template with the given
// disk.size/disk.maxSize values (either may be omitted).
func overlayDiskSizeTemplate(size, maxSize string) string {
	tmpl := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
baseline:
  mode: overlay
  source:
    path: /path/to/base.img
    format: raw
disk:
  name: test
`
	if size != "" {
		tmpl += fmt.Sprintf("  size: %s\n", size)
	}
	if maxSize != "" {
		tmpl += fmt.Sprintf("  maxSize: %s\n", maxSize)
	}
	tmpl += `systemConfig:
  name: t
`
	return tmpl
}

func TestValidateImageTemplateJSON_DiskMaxSize(t *testing.T) {
	tests := []struct {
		name        string
		size        string
		maxSize     string
		wantErr     bool
		errContains string
	}{
		{name: "unset both", size: "", maxSize: "", wantErr: false},
		{name: "size only", size: "8GiB", maxSize: "", wantErr: false},
		{name: "maxSize greater than size", size: "8GiB", maxSize: "16GiB", wantErr: false},
		{name: "maxSize without size", size: "", maxSize: "16GiB", wantErr: true, errContains: "requires disk.size"},
		{name: "maxSize equal to size", size: "8GiB", maxSize: "8GiB", wantErr: true, errContains: "must be greater than"},
		{name: "maxSize less than size", size: "8GiB", maxSize: "4GiB", wantErr: true, errContains: "must be greater than"},
		{name: "overflowing maxSize", size: "1GiB", maxSize: "9000000000GiB", wantErr: true, errContains: "overflows"},
		{
			// disk.size's format must be validated even when maxSize is unset, not
			// only as a side effect of the maxSize > size comparison.
			name: "malformed size without maxSize", size: "not-a-size", maxSize: "",
			wantErr: true, errContains: "size format incorrect",
		},
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(overlayDiskSizeTemplate(c.size, c.maxSize)), &raw); err != nil {
				t.Fatalf("yaml parse: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshal: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got none")
				}
				if !strings.Contains(err.Error(), c.errContains) {
					t.Errorf("error = %q, want it to contain %q", err.Error(), c.errContains)
				}
				return
			}
			if err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
		})
	}
}

func TestValidateImageTemplateJSON_DiskMaxSizeRequiresOverlayMode(t *testing.T) {
	tmpl := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
disk:
  name: test
  size: 8GiB
  maxSize: 16GiB
systemConfig:
  name: t
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(tmpl), &raw); err != nil {
		t.Fatalf("yaml parse: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Fatal("expected disk.maxSize in create mode (no baseline.mode: overlay) to fail validation")
	}
}

// TestValidateUserTemplateJSON_DiskMaxSizeExtendsDefersMode confirms a
// document with `extends` set is not rejected for disk.maxSize without
// baseline.mode: overlay declared locally — mode may be inherited from the
// parent layer being folded by LoadAndMergeTemplate. Uses the user (minimal)
// schema, the same one a raw `extends` layer validates against before folding;
// the full/merged schema rejects `extends` outright since it's stripped by then.
func TestValidateUserTemplateJSON_DiskMaxSizeExtendsDefersMode(t *testing.T) {
	tmpl := `extends: parent.yml
image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
disk:
  name: test
  size: 8GiB
  maxSize: 16GiB
systemConfig:
  name: t
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(tmpl), &raw); err != nil {
		t.Fatalf("yaml parse: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if err := ValidateUserTemplateJSON(dataJSON); err != nil {
		t.Errorf("expected disk.maxSize with extends set to defer the mode check, got: %v", err)
	}
}

// TestQcow2ClusterCompressionSchema checks the schema accepts clusterCompression as a
// boolean on a disk artifact and rejects any other type.
func TestQcow2ClusterCompressionSchema(t *testing.T) {
	const tmpl = `image:
  name: test-qcow2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw

disk:
  name: default
  artifacts:
    - type: qcow2
      clusterCompression: %s

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`
	for _, tt := range []struct {
		value   string
		wantErr bool
	}{
		{"false", false},
		{"true", false},
		{`"no"`, true},
	} {
		t.Run(tt.value, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(fmt.Sprintf(tmpl, tt.value)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if (err != nil) != tt.wantErr {
				t.Errorf("clusterCompression: %s: error = %v, wantErr %v", tt.value, err, tt.wantErr)
			}
		})
	}
}

// TestWSL2ArtifactRejectsClusterCompression pins that the strict WSL2 artifact schema
// (tar + gz only) rejects clusterCompression, which applies to qcow2 only.
func TestWSL2ArtifactRejectsClusterCompression(t *testing.T) {
	const wsl2TemplateYAML = `image:
  name: test-wsl2-image
  version: "1.0.0"

target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2

disk:
  name: wsl2-rootfs
  artifacts:
    - type: tar
      compression: gz
      clusterCompression: false

systemConfig:
  name: default
  packages:
    - ubuntu-minimal
`
	var raw interface{}
	if err := yaml.Unmarshal([]byte(wsl2TemplateYAML), &raw); err != nil {
		t.Fatalf("yml parsing error: %v", err)
	}
	dataJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("json marshaling error: %v", err)
	}
	if err := ValidateImageTemplateJSON(dataJSON); err == nil {
		t.Error("expected a WSL2 tar artifact with clusterCompression to fail validation, but it passed")
	}
}

// TestConfigurationsStageValidation guards the stage marker on configurations[] commands:
// a misspelled key ("stgae") or an unknown stage must FAIL validation. Otherwise the
// command would silently run in the default stage, before the bootloader and initramfs
// exist, which is the exact order the stage is there to change.
func TestConfigurationsStageValidation(t *testing.T) {
	base := `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: t
  configurations:
    - cmd: "echo hi"
      %s
`
	cases := []struct {
		name    string
		line    string
		wantErr bool
	}{
		{"post-bootloader stage passes", `stage: post-bootloader`, false},
		{"empty stage passes", `stage: ""`, false},
		{"omitted stage passes", ``, false}, // the backward-compatible path: every existing template
		{"unknown stage fails", `stage: post-boot`, true},
		{"typo'd stage key fails", `stgae: post-bootloader`, true},
		{"unrelated unknown key fails", `timeout: 30`, true},
		{"name and description pass", "name: ROS 2 setup\n      description: Source ROS 2 in every shell", false},
		{"empty name fails", `name: ""`, true},
		{"two-line name fails", `name: "ROS 2\nsetup"`, true},
		{"65-character name fails", "name: " + strings.Repeat("a", 65), true},
		{"501-character description fails", "description: " + strings.Repeat("a", 501), true},
		{"title key fails", `title: ROS 2 setup`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(fmt.Sprintf(base, tc.line)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if tc.wantErr && err == nil {
				t.Errorf("expected %q to fail schema validation, but it passed", tc.line)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("expected %q to pass schema validation, got: %v", tc.line, err)
			}
		})
	}
}

// TestConfigurationsCmdRequired checks that a configurations entry without cmd (for example
// only a stage) fails validation instead of running as an empty command.
func TestConfigurationsCmdRequired(t *testing.T) {
	const tmpl = `image:
  name: t
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: t
  configurations:
    - %s
`
	cases := []struct {
		name    string
		entry   string
		wantErr bool
	}{
		{"cmd present passes", `cmd: "echo hi"`, false},
		{"stage without cmd fails", `stage: post-bootloader`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw interface{}
			if err := yaml.Unmarshal([]byte(fmt.Sprintf(tmpl, tc.entry)), &raw); err != nil {
				t.Fatalf("yml parsing error: %v", err)
			}
			dataJSON, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json marshaling error: %v", err)
			}
			err = ValidateImageTemplateJSON(dataJSON)
			if tc.wantErr && err == nil {
				t.Errorf("expected %q to fail schema validation, but it passed", tc.entry)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("expected %q to pass schema validation, got: %v", tc.entry, err)
			}
		})
	}
}
