package config

import (
	"strings"
	"testing"
)

const testDownloadSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// downloadOverlayTemplate is an overlay-mode template, the only mode that takes downloads.
func downloadOverlayTemplate() *ImageTemplate {
	return &ImageTemplate{
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu26", Arch: "x86_64", ImageType: "raw"},
		Baseline: &Baseline{
			Mode:   BaselineModeOverlay,
			Source: &BaselineSource{URL: "https://example.com/ubuntu.raw", Format: BaselineFormatRaw},
		},
	}
}

func TestPackageDownloadValidate(t *testing.T) {
	t.Parallel()
	good := PackageDownload{URL: "https://api.example.com/x/a.deb?ref=1", SHA256: testDownloadSHA256}
	tests := []struct {
		name    string
		mutate  func(*PackageDownload)
		wantErr string
	}{
		{name: "minimal", mutate: func(*PackageDownload) {}},
		{name: "an uppercase sha256 is accepted, as the schema and the downloader allow", mutate: func(d *PackageDownload) { d.SHA256 = strings.ToUpper(d.SHA256) }},
		{name: "token and headers", mutate: func(d *PackageDownload) {
			d.TokenEnv = "GALAXY_TOKEN"
			d.Headers = map[string]string{"Accept": "application/vnd.github.raw"}
			d.CACert = "/etc/ssl/ca.pem"
		}},
		{name: "http is refused", mutate: func(d *PackageDownload) { d.URL = "http://x.example.com/a.deb" }, wantErr: "https URL"},
		{name: "credentials in the url", mutate: func(d *PackageDownload) { d.URL = "https://u:p@x.example.com/a.deb" }, wantErr: "credentials"},
		{name: "no sha256", mutate: func(d *PackageDownload) { d.SHA256 = "" }, wantErr: "64-digit hex sha256"},
		{name: "short sha256", mutate: func(d *PackageDownload) { d.SHA256 = "abcd" }, wantErr: "64-digit hex sha256"},
		{name: "token env is not a name", mutate: func(d *PackageDownload) { d.TokenEnv = "A B" }, wantErr: "environment variable name"},
		{name: "authorization header", mutate: func(d *PackageDownload) { d.Headers = map[string]string{"authorization": "Bearer x"} }, wantErr: "tokenEnv"},
		{name: "header value with a newline", mutate: func(d *PackageDownload) { d.Headers = map[string]string{"Accept": "a\nX: b"} }, wantErr: "control character"},
		{name: "relative caCert", mutate: func(d *PackageDownload) { d.CACert = "ca.pem" }, wantErr: "absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := good
			tt.mutate(&d)
			err := d.Validate("dev")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestPackageRepositoryWithOnlyDownloadsIsValid(t *testing.T) {
	t.Parallel()
	repo := PackageRepository{Codename: "dev", PKey: "[trusted=yes]",
		Downloads: []PackageDownload{{URL: "https://x.example.com/a.deb", SHA256: testDownloadSHA256}}}
	if err := repo.ValidatePackageRepository(); err != nil {
		t.Fatal(err)
	}
	repo.Downloads[0].SHA256 = ""
	if err := repo.ValidatePackageRepository(); err == nil {
		t.Fatal("a download without a sha256 must be rejected")
	}
}

func TestValidateAdditionalFileDownloads(t *testing.T) {
	t.Parallel()
	dl := func() *AdditionalFileDownload {
		return &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/a.tar.gz", SHA256: testDownloadSHA256}}
	}
	tests := []struct {
		name    string
		mutate  func(*ImageTemplate)
		wantErr string
	}{
		{name: "file download", mutate: func(*ImageTemplate) {}},
		{name: "unpack with strip and path", mutate: func(tm *ImageTemplate) {
			tm.SystemConfig.AdditionalFiles[0].Download.Unpack = &ArchiveUnpack{Path: "pkg/ucm2", StripComponents: 1}
		}},
		{name: "create mode is refused", mutate: func(tm *ImageTemplate) { tm.Baseline = nil }, wantErr: "only supported in overlay mode"},
		{name: "local and download", mutate: func(tm *ImageTemplate) { tm.SystemConfig.AdditionalFiles[0].Local = "/tmp/x" }, wantErr: "not both"},
		{name: "relative final", mutate: func(tm *ImageTemplate) { tm.SystemConfig.AdditionalFiles[0].Final = "etc/x" }, wantErr: "absolute path"},
		{name: "http url", mutate: func(tm *ImageTemplate) { tm.SystemConfig.AdditionalFiles[0].Download.URL = "http://x.example.com/a" }, wantErr: "https URL"},
		{name: "unpack of a non-archive", mutate: func(tm *ImageTemplate) {
			tm.SystemConfig.AdditionalFiles[0].Download.URL = "https://x.example.com/a.zip"
			tm.SystemConfig.AdditionalFiles[0].Download.Unpack = &ArchiveUnpack{}
		}, wantErr: "unpack supports"},
		{name: "unpack path escapes", mutate: func(tm *ImageTemplate) {
			tm.SystemConfig.AdditionalFiles[0].Download.Unpack = &ArchiveUnpack{Path: "../x"}
		}, wantErr: "clean relative path"},
		{name: "strip too large", mutate: func(tm *ImageTemplate) {
			tm.SystemConfig.AdditionalFiles[0].Download.Unpack = &ArchiveUnpack{StripComponents: 99}
		}, wantErr: "stripComponents"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tm := downloadOverlayTemplate()
			tm.SystemConfig.AdditionalFiles = []AdditionalFileInfo{{Final: "/usr/share/alsa", Download: dl()}}
			tt.mutate(tm)
			err := tm.validateAdditionalFileDownloads()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestGetAdditionalFileInfoLeavesDownloadsToTheOverlay(t *testing.T) {
	t.Parallel()
	tm := downloadOverlayTemplate()
	tm.SystemConfig.AdditionalFiles = []AdditionalFileInfo{
		{Final: "/etc/x", Download: &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/x", SHA256: testDownloadSHA256}}},
	}
	if got := tm.GetAdditionalFileInfo(); len(got) != 0 {
		t.Errorf("create-mode file list = %v, want it to leave downloads out", got)
	}
	if got := tm.GetAdditionalFileDownloads(); len(got) != 1 {
		t.Errorf("downloads = %v", got)
	}
}
