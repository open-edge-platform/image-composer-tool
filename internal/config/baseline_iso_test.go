package config

import (
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
)

const testISOSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func isoOverlayTemplate(imageType string) *ImageTemplate {
	return &ImageTemplate{
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu26", Arch: "x86_64", ImageType: imageType},
		Baseline: &Baseline{
			Mode:   BaselineModeOverlay,
			Source: &BaselineSource{URL: "https://example.com/ubuntu.iso", Format: BaselineFormatISO, SHA256: testISOSHA256},
		},
	}
}

func TestValidateISOOverlay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mutate  func(*ImageTemplate)
		wantErr string
	}{
		{name: "iso baseline with iso output passes", mutate: func(*ImageTemplate) {}},
		{
			name: "iso baseline with a checksum passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Baseline.Source.SHA256 = strings.ToUpper(testISOSHA256)
			},
		},
		{
			name:    "iso baseline requires iso output",
			mutate:  func(tmpl *ImageTemplate) { tmpl.Target.ImageType = "raw" },
			wantErr: `requires target.imageType "iso"`,
		},
		{
			name: "iso output requires an iso baseline",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Baseline.Source = &BaselineSource{Path: "/tmp/u.raw", Format: BaselineFormatRaw}
			},
			wantErr: `requires baseline.source.format "iso"`,
		},
		{
			name:    "iso baseline is ubuntu only",
			mutate:  func(tmpl *ImageTemplate) { tmpl.Target.OS = "debian" },
			wantErr: `only supported for target.os "ubuntu"`,
		},
		{
			name:    "disk.maxSize is rejected",
			mutate:  func(tmpl *ImageTemplate) { tmpl.Disk.Size = "4GiB"; tmpl.Disk.MaxSize = "8GiB" },
			wantErr: "disk.maxSize is not supported",
		},
		{
			name: "replaceKernel.enableExtraModules is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ReplaceKernel: &ReplaceKernel{Package: "linux-image-x", EnableExtraModules: "intel_vpu"}}
			},
			wantErr: "enableExtraModules is not supported",
		},
		{
			name:    "a url baseline without sha256 is rejected",
			mutate:  func(tmpl *ImageTemplate) { tmpl.Baseline.Source.SHA256 = "" },
			wantErr: "baseline.source.sha256 is required",
		},
		{
			name:    "a url baseline with a blank sha256 is rejected",
			mutate:  func(tmpl *ImageTemplate) { tmpl.Baseline.Source.SHA256 = "  " },
			wantErr: "baseline.source.sha256 is required",
		},
		{
			name: "a local path baseline without sha256 passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Baseline.Source = &BaselineSource{Path: "/tmp/ubuntu.iso", Format: BaselineFormatISO}
			},
		},
		{
			name:    "systemConfig.dkms enabled is rejected",
			mutate:  func(tmpl *ImageTemplate) { tmpl.SystemConfig.Dkms = Dkms{Enabled: true} },
			wantErr: "systemConfig.dkms is not supported",
		},
		{
			name:   "systemConfig.dkms present but disabled passes",
			mutate: func(tmpl *ImageTemplate) { tmpl.SystemConfig.Dkms = Dkms{Enabled: false} },
		},
		{
			name: "a post-bootloader configuration is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.SystemConfig.Configurations = []ConfigurationInfo{{Cmd: "true", Stage: ConfigurationStagePostBootloader}}
			},
			wantErr: "post-bootloader",
		},
		{
			name: "a kernel-modules configuration passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.SystemConfig.Configurations = []ConfigurationInfo{{Cmd: "true", Stage: ConfigurationStageKernelModules}}
			},
		},
		{
			name: "pool package mode passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{PackageMode: "pool", LayerName: "nvl-s"}}
			},
		},
		{
			name: "unknown package mode is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{PackageMode: "layer"}}
			},
			wantErr: "packageMode must be",
		},
		{
			name: "layer name with a dot is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{LayerName: "a.b"}}
			},
			wantErr: "layerName",
		},
		{
			name: "layer name with uppercase is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{LayerName: "NVL"}}
			},
			wantErr: "layerName",
		},
		{
			name: "install mode interactive passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{InstallMode: " Interactive "}}
			},
		},
		{
			name: "install mode unattended passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{InstallMode: "unattended"}}
			},
		},
		{
			name: "unknown install mode is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{InstallMode: "silent"}}
			},
			wantErr: "installMode must be",
		},
		{
			name: "a source id passes",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{Source: " ubuntu-desktop "}}
			},
		},
		{
			name: "a source id with a space inside is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{Source: "ubuntu desktop"}}
			},
			wantErr: "overlayPolicy.iso.source",
		},
		{
			name: "a source id with a slash is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{Source: "../x"}}
			},
			wantErr: "overlayPolicy.iso.source",
		},
		{
			name: "overlayPolicy.iso on a raw baseline is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Target.ImageType = "raw"
				tmpl.Baseline.Source = &BaselineSource{Path: "/tmp/u.raw"}
				tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{}}
			},
			wantErr: "overlayPolicy.iso requires baseline.source.format",
		},
		{
			name: "checksum on a raw baseline is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Target.ImageType = "raw"
				tmpl.Baseline.Source = &BaselineSource{Path: "/tmp/u.raw", SHA256: testISOSHA256}
			},
			wantErr: "sha256 is only supported",
		},
		{
			name: "malformed checksum is rejected",
			mutate: func(tmpl *ImageTemplate) {
				tmpl.Baseline.Source.SHA256 = "abc"
			},
			wantErr: "64 hexadecimal",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpl := isoOverlayTemplate("iso")
			tt.mutate(tmpl)
			err := tmpl.validateBaseline()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestISOOverlayDefaults(t *testing.T) {
	t.Parallel()
	tmpl := isoOverlayTemplate("iso")
	tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{}}
	tmpl.Baseline.Source.SHA256 = " " + strings.ToUpper(testISOSHA256) + " "
	if err := tmpl.validateBaseline(); err != nil {
		t.Fatal(err)
	}
	if got := tmpl.OverlayPolicy.ISO.PackageMode; got != OverlayISOPackageModePool {
		t.Errorf("PackageMode = %q, want %q", got, OverlayISOPackageModePool)
	}
	if got := tmpl.ISOLayerName(); got != OverlayISODefaultLayerName {
		t.Errorf("ISOLayerName() = %q, want %q", got, OverlayISODefaultLayerName)
	}
	if got := tmpl.Baseline.Source.SHA256; got != testISOSHA256 {
		t.Errorf("SHA256 = %q, want it trimmed and lower-cased", got)
	}

	noPolicy := isoOverlayTemplate("iso")
	if got := noPolicy.ISOLayerName(); got != OverlayISODefaultLayerName {
		t.Errorf("ISOLayerName() without a policy = %q, want %q", got, OverlayISODefaultLayerName)
	}
	if got := noPolicy.ISOSource(); got != "" {
		t.Errorf("ISOSource() without a policy = %q, want the ISO's default (empty)", got)
	}
	if got := tmpl.ISOSource(); got != "" {
		t.Errorf("ISOSource() with no source set = %q, want empty", got)
	}
}

func TestISOSourceIsTrimmedAndReturned(t *testing.T) {
	tmpl := isoOverlayTemplate("iso")
	tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{Source: "  ubuntu-desktop  "}}
	if err := tmpl.validateBaseline(); err != nil {
		t.Fatal(err)
	}
	if got := tmpl.ISOSource(); got != "ubuntu-desktop" {
		t.Errorf("ISOSource() = %q, want it trimmed", got)
	}
}

func TestIsISOOverlay(t *testing.T) {
	t.Parallel()
	if !isoOverlayTemplate("iso").IsISOOverlay() {
		t.Error("an overlay of an iso baseline must report IsISOOverlay")
	}
	raw := isoOverlayTemplate("raw")
	raw.Baseline.Source.Format = BaselineFormatRaw
	if raw.IsISOOverlay() {
		t.Error("an overlay of a raw baseline must not report IsISOOverlay")
	}
	if (&ImageTemplate{}).IsISOOverlay() {
		t.Error("a template without a baseline must not report IsISOOverlay")
	}
	create := &ImageTemplate{Baseline: &Baseline{Mode: BaselineModeCreate}}
	if create.IsISOOverlay() {
		t.Error("a create-mode template must not report IsISOOverlay")
	}
}

func TestSchemaISOOverlay(t *testing.T) {
	t.Parallel()
	base := func(source, policy string) string {
		return `{
			"image": {"name": "ub", "version": "1.0.0"},
			"target": {"os": "ubuntu", "dist": "ubuntu26", "arch": "x86_64", "imageType": "iso"},
			"baseline": {"mode": "overlay", "source": ` + source + `}` + policy + `
		}`
	}
	good := `{"url": "https://example.com/u.iso", "format": "iso", "sha256": "` + testISOSHA256 + `"}`
	tests := []struct {
		name    string
		doc     string
		wantErr bool
	}{
		{name: "iso with checksum", doc: base(good, "")},
		{
			name: "iso policy block",
			doc:  base(good, `, "overlayPolicy": {"iso": {"packageMode": "pool", "layerName": "nvl-s"}}`),
		},
		{
			name:    "unknown package mode",
			doc:     base(good, `, "overlayPolicy": {"iso": {"packageMode": "layer"}}`),
			wantErr: true,
		},
		{
			name:    "layer name with a dot",
			doc:     base(good, `, "overlayPolicy": {"iso": {"layerName": "a.b"}}`),
			wantErr: true,
		},
		{
			name: "iso source id",
			doc:  base(good, `, "overlayPolicy": {"iso": {"source": "ubuntu-desktop"}}`),
		},
		{
			name:    "iso source id with a slash",
			doc:     base(good, `, "overlayPolicy": {"iso": {"source": "a/b"}}`),
			wantErr: true,
		},
		{
			name:    "unknown iso key",
			doc:     base(good, `, "overlayPolicy": {"iso": {"autoinstall": {}}}`),
			wantErr: true,
		},
		{
			name:    "iso baseline with a raw output",
			doc:     strings.Replace(base(good, ""), `"imageType": "iso"`, `"imageType": "raw"`, 1),
			wantErr: true,
		},
		{
			name:    "iso baseline for another os",
			doc:     strings.Replace(base(good, ""), `"os": "ubuntu"`, `"os": "azure-linux"`, 1),
			wantErr: true,
		},
		{
			name:    "disk baseline with an iso output",
			doc:     base(`{"path": "/a.img", "format": "raw"}`, ""),
			wantErr: true,
		},
		{
			name:    "iso policy on a disk baseline",
			doc:     strings.Replace(base(`{"path": "/a.img", "format": "raw"}`, `, "overlayPolicy": {"iso": {"layerName": "x"}}`), `"imageType": "iso"`, `"imageType": "raw"`, 1),
			wantErr: true,
		},
		{
			name: "disk baseline with a raw output",
			doc:  strings.Replace(base(`{"path": "/a.img", "format": "raw"}`, ""), `"imageType": "iso"`, `"imageType": "raw"`, 1),
		},
		{
			name:    "short checksum",
			doc:     base(`{"url": "https://example.com/u.iso", "format": "iso", "sha256": "abc"}`, ""),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validate.ValidateUserTemplateJSON([]byte(tt.doc))
			if tt.wantErr && err == nil {
				t.Fatal("expected a schema error, got none")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected schema error: %v", err)
			}
		})
	}
}

func TestTheBaselineURLIsRedactedWhereTheTemplateIsShownOrShipped(t *testing.T) {
	t.Parallel()
	signed := "https://bucket.example.com/ubuntu.iso?X-Amz-Signature=SECRET"
	tmpl := &ImageTemplate{Baseline: &Baseline{Source: &BaselineSource{URL: signed, SHA256: testISOSHA256}}}
	if got := RedactSensitiveData(tmpl).Baseline.Source.URL; strings.Contains(got, "SECRET") {
		t.Errorf("RedactSensitiveData kept the signed query: %s", got)
	}
	if tmpl.Baseline.Source.URL != signed {
		t.Error("the template itself was changed by the redaction")
	}
	tmpl.DropDownloadSecrets()
	if strings.Contains(tmpl.Baseline.Source.URL, "SECRET") {
		t.Errorf("DropDownloadSecrets kept the signed query: %s", tmpl.Baseline.Source.URL)
	}
}

func TestBaselineSourceURLErrorsDoNotRepeatTheURL(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://user:pw@host.example.com/a.iso":  "must not carry credentials",
		"https://host.example.com/%zz?sig=SECRET": "not a valid URL",
	} {
		s := &BaselineSource{URL: raw, Format: BaselineFormatISO, SHA256: testISOSHA256}
		err := s.Validate()
		if err == nil {
			t.Errorf("%s was accepted", raw)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: the error is not the one for the URL (%q): %v", raw, want, err)
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "pw@") {
			t.Errorf("the error repeats the URL: %v", err)
		}
	}
}

// stage: kernel-modules builds against a kernel the ISO overlay root does not have; any
// other build has its own kernel in the root and must not accept the stage silently.
func TestKernelModulesStageIsOnlyForAnISOOverlay(t *testing.T) {
	t.Parallel()
	cfg := []ConfigurationInfo{{Cmd: "true", Stage: ConfigurationStageKernelModules}}
	create := &ImageTemplate{SystemConfig: SystemConfig{Configurations: cfg}}
	if err := create.validateBaseline(); err == nil || !strings.Contains(err.Error(), "kernel-modules") {
		t.Errorf("create mode: err = %v, want the stage rejected", err)
	}
	// A template that extends another may inherit the mode, so the folded template decides.
	create.Extends = "base.yml"
	if err := create.validateBaseline(); err != nil {
		t.Errorf("create mode with extends: err = %v, want the check deferred", err)
	}
	raw := &ImageTemplate{
		Target:       TargetInfo{OS: "ubuntu", ImageType: "raw"},
		Baseline:     &Baseline{Mode: BaselineModeOverlay, Source: &BaselineSource{Path: "/tmp/u.raw", Format: BaselineFormatRaw}},
		SystemConfig: SystemConfig{Configurations: cfg},
	}
	if err := raw.validateBaseline(); err == nil || !strings.Contains(err.Error(), "kernel-modules") {
		t.Errorf("disk overlay: err = %v, want the stage rejected", err)
	}
}

func TestISOInstallModeIsEmptyUntilTheTemplateSetsIt(t *testing.T) {
	t.Parallel()
	var none *ImageTemplate
	if got := none.ISOInstallMode(); got != "" {
		t.Errorf("a nil template = %q, want empty", got)
	}
	tmpl := isoOverlayTemplate("iso")
	if got := tmpl.ISOInstallMode(); got != "" {
		t.Errorf("without a policy = %q, want empty", got)
	}
	tmpl.OverlayPolicy = &OverlayPolicy{ISO: &OverlayISO{InstallMode: " Unattended "}}
	if err := tmpl.validateBaseline(); err != nil {
		t.Fatal(err)
	}
	if got := tmpl.ISOInstallMode(); got != OverlayISOInstallModeUnattended {
		t.Errorf("ISOInstallMode() = %q, want %q", got, OverlayISOInstallModeUnattended)
	}
}
