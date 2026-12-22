package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
)

func TestSchemaPackageRepositorySources(t *testing.T) {
	t.Parallel()
	dl := `"downloads": [{"url": "https://x.example.com/a.deb", "sha256": "` + testDownloadSHA256 + `"}]`
	tests := []struct {
		name    string
		repo    string
		wantErr bool
	}{
		{name: "downloads alone", repo: dl},
		{name: "path with downloads", repo: `"path": "/srv/repo", ` + dl},
		{name: "packages with downloads", repo: `"packages": ["/srv/a.deb"], ` + dl},
		{name: "path alone", repo: `"path": "/srv/repo"`},
		{name: "url alone", repo: `"url": "https://x.example.com/repo"`},
		{name: "no source", repo: `"component": "main"`, wantErr: true},
		{name: "url with path", repo: `"url": "https://x.example.com/repo", "path": "/srv/repo"`, wantErr: true},
		{name: "url with downloads", repo: `"url": "https://x.example.com/repo", ` + dl, wantErr: true},
		{name: "path with packages", repo: `"path": "/srv/repo", "packages": ["/srv/a.deb"]`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := fmt.Sprintf(`{"image": {"name": "ub", "version": "1.0.0"},
				"target": {"os": "ubuntu", "dist": "ubuntu24", "arch": "x86_64", "imageType": "raw"},
				"packageRepositories": [{"codename": "dev", "pkey": "[trusted=yes]", %s}]}`, tt.repo)
			err := validate.ValidateUserTemplateJSON([]byte(doc))
			if tt.wantErr != (err != nil) {
				t.Fatalf("schema error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestChildOfAnOverlayParentMayAddDownloads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent := `image:
  name: parent
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
baseline:
  mode: overlay
  source:
    path: /tmp/u.raw
systemConfig:
  name: parent-config
`
	child := `extends: parent.yml
image:
  name: child
  version: "1.0.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
systemConfig:
  name: child-config
  additionalFiles:
    - final: /etc/vendor.conf
      download:
        url: https://x.example.com/vendor.conf
        sha256: ` + testDownloadSHA256 + `
`
	create := strings.Replace(parent, "baseline:\n  mode: overlay\n  source:\n    path: /tmp/u.raw\n", "", 1)
	for name, tt := range map[string]struct {
		parent  string
		wantErr string
	}{
		"overlay parent":     {parent: parent},
		"create-mode parent": {parent: create, wantErr: "only supported in overlay mode"},
	} {
		t.Run(name, func(t *testing.T) {
			sub := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			for file, body := range map[string]string{"parent.yml": tt.parent, "child.yml": child} {
				if err := os.WriteFile(filepath.Join(sub, file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := ResolveAndMergeExtendsChain(filepath.Join(sub, "child.yml"), nil)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("a child that inherits overlay mode must be accepted: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestAdditionalFileReplacementDropsTheDownload(t *testing.T) {
	t.Parallel()
	local := filepath.Join(t.TempDir(), "mine.conf")
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmpl := &ImageTemplate{SystemConfig: SystemConfig{AdditionalFiles: []AdditionalFileInfo{{
		Final:    "/etc/vendor.conf",
		Download: &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/v.conf", SHA256: testDownloadSHA256}},
	}}}}
	if err := tmpl.ApplyCompositionOverrides(CompositionOverrides{
		AdditionalFileReplacements: []AdditionalFileReplacement{{Final: "/etc/vendor.conf", Local: local}},
	}); err != nil {
		t.Fatal(err)
	}
	got := tmpl.SystemConfig.AdditionalFiles[0]
	if got.Download != nil || got.Local != local {
		t.Fatalf("entry = %+v, want the host file and no download", got)
	}
	if n := len(tmpl.GetAdditionalFileDownloads()); n != 0 {
		t.Errorf("%d download(s) would still be fetched", n)
	}
}

func TestADownloadEntryWrittenAsATemplateLoadsAgain(t *testing.T) {
	t.Parallel()
	tmpl := overlayDownloadTemplate()
	tmpl.Image = ImageInfo{Name: "ub", Version: "1.0.0"}
	tmpl.SystemConfig.AdditionalFiles = []AdditionalFileInfo{{
		Final:    "/usr/share/alsa",
		Download: &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/a.tar.gz", SHA256: testDownloadSHA256}},
	}}
	data, err := MarshalTemplateYAML(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "local:") {
		t.Errorf("a download entry must not be written with an empty local:\n%s", data)
	}
	// The marshalled bare template has other empty sections the schema does not take,
	// so the written entry is checked in a template of its own.
	var doc struct {
		SystemConfig struct {
			AdditionalFiles []any `yaml:"additionalFiles"`
		} `yaml:"systemConfig"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{
		"image":  map[string]any{"name": "ub", "version": "1.0.0"},
		"target": map[string]any{"os": "ubuntu", "dist": "ubuntu26", "arch": "x86_64", "imageType": "iso"},
		"systemConfig": map[string]any{
			"name":            "c",
			"additionalFiles": doc.SystemConfig.AdditionalFiles,
		},
	}
	if err := validate.ValidateUserTemplateJSON(mustJSON(t, entry)); err != nil {
		t.Fatalf("the written entry does not pass the schema: %v\n%s", err, data)
	}
}

func TestRedactSensitiveDataHidesDownloadSecrets(t *testing.T) {
	t.Parallel()
	d := PackageDownload{
		URL: "https://x.example.com/a.deb?sig=s3cret", SHA256: testDownloadSHA256,
		Headers: map[string]string{"X-Api-Key": "k3y"}, TokenEnv: "TOK",
	}
	tmpl := &ImageTemplate{
		PackageRepositories: []PackageRepository{{Codename: "dev", Downloads: []PackageDownload{d}}},
		SystemConfig:        SystemConfig{AdditionalFiles: []AdditionalFileInfo{{Final: "/etc/f", Download: &AdditionalFileDownload{PackageDownload: d}}}},
	}
	out, err := MarshalTemplateYAML(RedactSensitiveData(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"k3y", "s3cret"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("%q is in the redacted output:\n%s", secret, out)
		}
	}
	if !strings.Contains(string(out), "X-Api-Key") || !strings.Contains(string(out), RedactedValue) {
		t.Errorf("the header name should stay and its value be marked:\n%s", out)
	}
	// The template itself is untouched: the build still needs the real values.
	if tmpl.PackageRepositories[0].Downloads[0].Headers["X-Api-Key"] != "k3y" || tmpl.SystemConfig.AdditionalFiles[0].Download.Headers["X-Api-Key"] != "k3y" {
		t.Error("redaction changed the original template")
	}
}

func TestDropDownloadSecretsLeavesOnlyWhatDescribesTheFile(t *testing.T) {
	t.Parallel()
	tmpl := &ImageTemplate{PackageRepositories: []PackageRepository{{Codename: "dev", Downloads: []PackageDownload{{
		URL: "https://x.example.com/a.deb?sig=s3cret", SHA256: testDownloadSHA256,
		Headers: map[string]string{"X-Api-Key": "k3y"}, TokenEnv: "TOK", CACert: "/home/me/ca.pem",
	}}}}}
	tmpl.DropDownloadSecrets()
	got := tmpl.PackageRepositories[0].Downloads[0]
	if got.URL != "https://x.example.com/a.deb" || got.SHA256 != testDownloadSHA256 || got.Headers != nil || got.TokenEnv != "" || got.CACert != "" {
		t.Fatalf("download = %+v", got)
	}
	if err := tmpl.validatePackageRepositories(); err != nil {
		t.Errorf("the shipped template must still be valid: %v", err)
	}
}

func TestUnpackPathMustBeCleanWithoutATrailingSlash(t *testing.T) {
	t.Parallel()
	for path, wantErr := range map[string]bool{"pkg/ucm2": false, "pkg/ucm2/": true, ".": true, "a//b": true, "/abs": true, "../x": true} {
		d := AdditionalFileDownload{
			PackageDownload: PackageDownload{URL: "https://x.example.com/a.tar.gz", SHA256: testDownloadSHA256},
			Unpack:          &ArchiveUnpack{Path: path},
		}
		if err := d.Validate("/usr/share/alsa"); (err != nil) != wantErr {
			t.Errorf("unpack.path %q: err = %v, wantErr %v", path, err, wantErr)
		}
	}
}

func TestInvalidDownloadURLErrorsHideTheQuery(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://x.example.com/a.deb?token=s3cret", "ftp://x.example.com/a.deb?token=s3cret"} {
		err := PackageDownload{URL: raw, SHA256: testDownloadSHA256}.Validate("repository 'dev'")
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("url %q: err = %v, want an error without the query", raw, err)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSameStageEntriesMayNotOverlapADownload(t *testing.T) {
	t.Parallel()
	dl := func(final, stage string, unpack bool) AdditionalFileInfo {
		d := &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/a.tar.gz", SHA256: testDownloadSHA256}}
		if unpack {
			d.Unpack = &ArchiveUnpack{}
		}
		return AdditionalFileInfo{Final: final, Stage: stage, Download: d}
	}
	local := func(final, stage string) AdditionalFileInfo {
		return AdditionalFileInfo{Final: final, Stage: stage, Local: "/tmp/x"}
	}
	tests := []struct {
		name    string
		files   []AdditionalFileInfo
		wantErr bool
	}{
		{"a local file inside an unpacked download", []AdditionalFileInfo{dl("/usr/share/alsa", "", true), local("/usr/share/alsa/ucm2/custom.conf", "")}, true},
		{"listed the other way round", []AdditionalFileInfo{local("/usr/share/alsa/ucm2/custom.conf", ""), dl("/usr/share/alsa", "", true)}, true},
		{"the same destination", []AdditionalFileInfo{local("/etc/f", ""), dl("/etc/f", "", false)}, true},
		{"a local file placed in the directory the download names", []AdditionalFileInfo{{Final: "/etc", Local: "/tmp/f.conf"}, dl("/etc/f.conf", "", false)}, true},
		{"a local file placed in a directory beside the download", []AdditionalFileInfo{{Final: "/etc", Local: "/tmp/other.conf"}, dl("/etc/f.conf", "", false)}, false},
		{"another stage orders them", []AdditionalFileInfo{dl("/usr/share/alsa", "pre-initramfs", true), local("/usr/share/alsa/custom.conf", "")}, false},
		{"a sibling path", []AdditionalFileInfo{dl("/usr/share/alsa", "", true), local("/usr/share/alsa2/x", "")}, false},
		{"a file download does not own a directory", []AdditionalFileInfo{dl("/etc/f", "", false), local("/etc/f/x", "")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tm := overlayDownloadTemplate()
			tm.SystemConfig.AdditionalFiles = tt.files
			err := tm.validateAdditionalFileDownloads()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestDownloadURLAndShaMustNotCarrySurroundingWhitespace(t *testing.T) {
	t.Parallel()
	good := PackageDownload{URL: "https://x.example.com/a.deb", SHA256: testDownloadSHA256}
	if err := good.Validate("repository 'dev'"); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]PackageDownload{
		"padded url":    {URL: " https://x.example.com/a.deb", SHA256: testDownloadSHA256},
		"padded sha256": {URL: good.URL, SHA256: " " + testDownloadSHA256},
	} {
		if err := d.Validate("repository 'dev'"); err == nil {
			t.Errorf("%s was accepted, and would fail later in the build", name)
		}
	}
}

// The name an archive is saved under is the URL's path, so a fragment or query does
// not hide the extension.
func TestUnpackValidatesTheSavedNameOfTheURL(t *testing.T) {
	t.Parallel()
	for url, wantErr := range map[string]bool{
		"https://x.example.com/a.tar.gz#release": false,
		"https://x.example.com/a.tar.gz?v=2":     false,
		"https://x.example.com/a.zip#a.tar.gz":   true,
	} {
		d := AdditionalFileDownload{PackageDownload: PackageDownload{URL: url, SHA256: testDownloadSHA256}, Unpack: &ArchiveUnpack{}}
		if err := d.Validate("/usr/share/x"); (err != nil) != wantErr {
			t.Errorf("%s: err = %v, wantErr %v", url, err, wantErr)
		}
	}
}

func TestMergeAdditionalFilesKeepsTheOrderAndReplacesInPlace(t *testing.T) {
	t.Parallel()
	def := []AdditionalFileInfo{{Final: "/a", Local: "a1"}, {Final: "/b", Local: "b1"}, {Final: "/c", Local: "c1"}}
	user := []AdditionalFileInfo{{Final: "/b", Local: "b2"}, {Final: "/d", Local: "d1"}}
	for i := 0; i < 20; i++ { // a map would shuffle these
		got := mergeAdditionalFiles(def, user)
		want := []string{"a1", "b2", "c1", "d1"}
		for j, f := range got {
			if f.Local != want[j] {
				t.Fatalf("merged[%d] = %s, want %s (%v)", j, f.Local, want[j], got)
			}
		}
	}
}

func TestMergePackageRepositoriesKeepsPackagesWhenAChildAddsDownloads(t *testing.T) {
	t.Parallel()
	parent := []PackageRepository{{Codename: "local", Packages: []string{"/srv/a.deb"}}}
	child := []PackageRepository{{Codename: "local", Downloads: []PackageDownload{{URL: "https://x.example.com/b.deb", SHA256: testDownloadSHA256}}}}
	got := mergePackageRepositories(parent, child)
	if len(got) != 1 || len(got[0].Packages) != 1 || len(got[0].Downloads) != 1 {
		t.Fatalf("merged = %+v, want the parent's packages and the child's downloads", got)
	}
}

func TestOverlapChecksNormalizeThePathAndAllowTwoDownloads(t *testing.T) {
	t.Parallel()
	d := func(final string, unpack bool) AdditionalFileInfo {
		dl := &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/a.tar.gz", SHA256: testDownloadSHA256}}
		if unpack {
			dl.Unpack = &ArchiveUnpack{}
		}
		return AdditionalFileInfo{Final: final, Download: dl}
	}
	check := func(files ...AdditionalFileInfo) error {
		tmpl := &ImageTemplate{SystemConfig: SystemConfig{AdditionalFiles: files}}
		return tmpl.validateAdditionalFileOverlap()
	}
	if err := check(d("/", true), AdditionalFileInfo{Final: "/etc/f", Local: "x"}); err == nil {
		t.Error("an unpack into / overlaps every local file")
	}
	if err := check(d("/usr/lib", true), AdditionalFileInfo{Final: "usr/lib/f", Local: "x"}); err == nil {
		t.Error("a relative final path was not compared")
	}
	if err := check(d("/usr/lib/firmware", true), d("/usr/lib/firmware", true)); err != nil {
		t.Errorf("two downloads are applied in order and may share a destination: %v", err)
	}
}

func TestRepositoryDownloadsAreCheckedAtValidateTime(t *testing.T) {
	t.Parallel()
	dl := func(url string) []PackageDownload { return []PackageDownload{{URL: url, SHA256: testDownloadSHA256}} }
	repo := PackageRepository{Codename: "local", Downloads: dl("https://x.example.com/readme.txt")}
	if err := repo.ValidatePackageRepository(); err == nil || !strings.Contains(err.Error(), ".deb") {
		t.Errorf("a download that is not a package or archive: %v", err)
	}
	repo = PackageRepository{Codename: "local", Downloads: dl("https://x.example.com/a_1_amd64.deb")}
	if err := repo.ValidatePackageRepository(); err != nil {
		t.Errorf("a .deb download: %v", err)
	}
	for _, osName := range []string{"azure-linux", "edge-microvisor-toolkit", "redhat-compatible-distro"} {
		tmpl := &ImageTemplate{Target: TargetInfo{OS: osName}, PackageRepositories: []PackageRepository{repo}}
		if err := tmpl.validatePackageRepositories(); err == nil || !strings.Contains(err.Error(), "only supported for deb") {
			t.Errorf("downloads on the rpm target %s: %v", osName, err)
		}
	}
	for _, osName := range []string{"ubuntu", "debian", "wind-river-elxr"} {
		tmpl := &ImageTemplate{Target: TargetInfo{OS: osName}, PackageRepositories: []PackageRepository{repo}}
		if err := tmpl.validatePackageRepositories(); err != nil {
			t.Errorf("downloads on the deb target %s: %v", osName, err)
		}
	}
	add := AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/", SHA256: testDownloadSHA256}}
	if err := add.Validate("/etc/f"); err == nil {
		t.Error("a URL with no file name must be refused")
	}
}

// overlayDownloadTemplate is a template that may carry additionalFiles downloads.
func overlayDownloadTemplate() *ImageTemplate {
	return &ImageTemplate{
		Target:   TargetInfo{OS: "ubuntu", Dist: "ubuntu26", Arch: "x86_64", ImageType: "iso"},
		Baseline: &Baseline{Mode: BaselineModeOverlay, Source: &BaselineSource{Path: "/a.img"}},
	}
}

func TestDownloadHeaderNamesMayBeAnyHTTPToken(t *testing.T) {
	t.Parallel()
	for name, ok := range map[string]bool{"X_API_KEY": true, "X.Trace-ID": true, "Accept": true, "Bad Name": false, "X:Y": false, "": false} {
		d := PackageDownload{URL: "https://x.example.com/a.deb", SHA256: testDownloadSHA256, Headers: map[string]string{name: "v"}}
		if err := d.Validate("t"); (err == nil) != ok {
			t.Errorf("header %q: err = %v, want accepted=%v", name, err, ok)
		}
	}
}

func TestUnpackNamesAreReadFromTheDecodedPathOfTheURL(t *testing.T) {
	t.Parallel()
	unpack := &ArchiveUnpack{}
	for url, ok := range map[string]bool{
		"https://example.com/payload.tar.gz#release":    true,
		"https://example.com/bundle%2Etar%2Egz":         true,
		"https://example.com/payload.zip#fake.tar":      false,
		"https://example.com/payload.tar.gz?name=a.zip": true,
	} {
		d := AdditionalFileDownload{PackageDownload: PackageDownload{URL: url, SHA256: testDownloadSHA256}, Unpack: unpack}
		if err := d.Validate("/opt/x"); (err == nil) != ok {
			t.Errorf("%s: err = %v, want accepted=%v", url, err, ok)
		}
	}
	for p, ok := range map[string]bool{"..assets/config": true, "..": false, "../x": false, "a/../b": false, "pkg/": false} {
		d := AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://example.com/a.tar", SHA256: testDownloadSHA256}, Unpack: &ArchiveUnpack{Path: p}}
		if err := d.Validate("/opt/x"); (err == nil) != ok {
			t.Errorf("unpack.path %q: err = %v, want accepted=%v", p, err, ok)
		}
	}
}

func TestMergeAdditionalFilesKeepsEachLayersDownloadSequence(t *testing.T) {
	t.Parallel()
	dl := func(name string) AdditionalFileInfo {
		return AdditionalFileInfo{Final: "/opt/vendor", Download: &AdditionalFileDownload{
			PackageDownload: PackageDownload{URL: "https://x.example.com/" + name + ".tar.gz", SHA256: testDownloadSHA256}, Unpack: &ArchiveUnpack{}}}
	}
	names := func(files []AdditionalFileInfo) (out []string) {
		for _, f := range files {
			if f.Download != nil {
				out = append(out, path.Base(f.Download.URL))
			} else {
				out = append(out, f.Local)
			}
		}
		return out
	}
	base := []AdditionalFileInfo{dl("a"), dl("b"), {Final: "/etc/f", Local: "f1"}}
	if got := names(mergeAdditionalFiles(base, nil)); strings.Join(got, ",") != "a.tar.gz,b.tar.gz,f1" {
		t.Errorf("one layer: %v", got)
	}
	// A child that names the same destination replaces the parent's whole sequence there.
	child := []AdditionalFileInfo{dl("c"), {Final: "/etc/f", Local: "f2"}}
	if got := names(mergeAdditionalFiles(base, child)); strings.Join(got, ",") != "c.tar.gz,f2" {
		t.Errorf("child override: %v", got)
	}
	if got := names(mergeAdditionalFiles(base, []AdditionalFileInfo{dl("c"), dl("d")}))[:2]; strings.Join(got, ",") != "c.tar.gz,d.tar.gz" {
		t.Errorf("a child's own sequence: %v", got)
	}
	// Downloads of overlapping destinations keep the order of the layer that lists
	// them, whatever the parent has.
	at := func(final, name string) AdditionalFileInfo {
		f := dl(name)
		f.Final = final
		return f
	}
	parent := []AdditionalFileInfo{at("/opt/vendor", "p"), {Final: "/etc/f", Local: "f1"}}
	interleaved := []AdditionalFileInfo{at("/opt/vendor", "a"), at("/opt/vendor/subdir", "b"), at("/opt/vendor", "c")}
	if got := names(mergeAdditionalFiles(parent, interleaved)); strings.Join(got, ",") != "a.tar.gz,b.tar.gz,c.tar.gz,f1" {
		t.Errorf("interleaved destinations: %v", got)
	}
}

func TestADownloadHostIsTheHostNameNotJustThePort(t *testing.T) {
	t.Parallel()
	d := PackageDownload{URL: "https://:443/a.deb", SHA256: testDownloadSHA256}
	if err := d.Validate("t"); err == nil {
		t.Error("a URL without a host name was accepted")
	}
	d.URL = "https://x.example.com:8443/a.deb"
	if err := d.Validate("t"); err != nil {
		t.Errorf("a host with a port: %v", err)
	}
}

func TestAReplacementThatCreatesAnOverlapWithADownloadIsRefused(t *testing.T) {
	t.Parallel()
	local := filepath.Join(t.TempDir(), "mine.conf")
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmpl := overlayDownloadTemplate()
	tmpl.SystemConfig.AdditionalFiles = []AdditionalFileInfo{
		{Final: "/opt/vendor", Download: &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/v.tar.gz", SHA256: testDownloadSHA256}, Unpack: &ArchiveUnpack{}}},
		{Final: "/opt/vendor/config", Download: &AdditionalFileDownload{PackageDownload: PackageDownload{URL: "https://x.example.com/c", SHA256: testDownloadSHA256}}},
	}
	if err := tmpl.validateAdditionalFileDownloads(); err != nil {
		t.Fatalf("two downloads are applied in order: %v", err)
	}
	err := tmpl.ApplyCompositionOverrides(CompositionOverrides{
		AdditionalFileReplacements: []AdditionalFileReplacement{{Final: "/opt/vendor/config", Local: local}},
	})
	if err == nil || !strings.Contains(err.Error(), "same stage") {
		t.Fatalf("err = %v, want the overlap to be refused", err)
	}
}

func TestMergedDownloadsKeepTheParentsLaterArchiveAfterTheChildsRun(t *testing.T) {
	t.Parallel()
	dl := func(final, name string) AdditionalFileInfo {
		return AdditionalFileInfo{Final: final, Download: &AdditionalFileDownload{
			PackageDownload: PackageDownload{URL: "https://x.example.com/" + name + ".tar.gz", SHA256: testDownloadSHA256}, Unpack: &ArchiveUnpack{}}}
	}
	names := func(files []AdditionalFileInfo) string {
		var out []string
		for _, f := range files {
			if f.Download != nil {
				out = append(out, path.Base(f.Download.URL))
			} else {
				out = append(out, f.Local)
			}
		}
		return strings.Join(out, ",")
	}
	// The parent unpacks into /opt/vendor, then below it. The child replaces the
	// parent's /opt/vendor archive: its archive takes that place, so the parent's later
	// archive below it is still applied after the child's and can overwrite its files.
	parent := []AdditionalFileInfo{dl("/opt/vendor", "p-top"), dl("/opt/vendor/sub", "p-sub"), {Final: "/etc/f", Local: "f1"}}
	child := []AdditionalFileInfo{dl("/opt/vendor", "c-top")}
	if got := names(mergeAdditionalFiles(parent, child)); got != "c-top.tar.gz,p-sub.tar.gz,f1" {
		t.Errorf("replacing the parent's outer archive: %s", got)
	}
	// Replacing both archives gives the child the whole sequence.
	child = []AdditionalFileInfo{dl("/opt/vendor", "c-top"), dl("/opt/vendor/sub", "c-sub")}
	if got := names(mergeAdditionalFiles(parent, child)); got != "c-top.tar.gz,c-sub.tar.gz,f1" {
		t.Errorf("replacing both: %s", got)
	}
	// An archive of the child that replaces nothing follows the parent's entries.
	child = []AdditionalFileInfo{dl("/srv/other", "c-new")}
	if got := names(mergeAdditionalFiles(parent, child)); got != "p-top.tar.gz,p-sub.tar.gz,f1,c-new.tar.gz" {
		t.Errorf("a new destination: %s", got)
	}
}

func TestMergedRepositoryDownloadsAreReplacedAsAWholeLikePackages(t *testing.T) {
	t.Parallel()
	d := func(name string) PackageDownload {
		return PackageDownload{URL: "https://x.example.com/" + name + ".deb", SHA256: testDownloadSHA256}
	}
	parent := []PackageRepository{{Codename: "local", Packages: []string{"/srv/a.deb"}, Downloads: []PackageDownload{d("p1"), d("p2")}}}
	// A child that sets downloads replaces the list, and keeps the parent's packages.
	got := mergePackageRepositories(parent, []PackageRepository{{Codename: "local", Downloads: []PackageDownload{d("c1")}}})
	if len(got) != 1 || len(got[0].Downloads) != 1 || !strings.HasSuffix(got[0].Downloads[0].URL, "c1.deb") || len(got[0].Packages) != 1 {
		t.Errorf("a child's downloads: %+v", got)
	}
	// A child that sets none keeps the parent's.
	got = mergePackageRepositories(parent, []PackageRepository{{Codename: "local", Packages: []string{"/srv/b.deb"}}})
	if len(got) != 1 || len(got[0].Downloads) != 2 || got[0].Packages[0] != "/srv/b.deb" {
		t.Errorf("a child without downloads: %+v", got)
	}
	// A repository entry of its own adds a download without touching the parent's.
	got = mergePackageRepositories(parent, []PackageRepository{{Codename: "more", Downloads: []PackageDownload{d("m1")}}})
	if len(got) != 2 || len(got[0].Downloads) != 2 || len(got[1].Downloads) != 1 {
		t.Errorf("a separate repository: %+v", got)
	}
}

func TestRepositoryDownloadsAreCheckedOnTheFoldedTemplateToo(t *testing.T) {
	t.Parallel()
	repo := PackageRepository{Codename: "dev", PKey: "[trusted=yes]",
		Downloads: []PackageDownload{{URL: "https://x.example.com/a.deb", SHA256: testDownloadSHA256}}}
	folded := func(os, dist string) *ImageTemplate {
		return &ImageTemplate{Target: TargetInfo{OS: os, Dist: dist, Arch: "x86_64", ImageType: "raw"}, PackageRepositories: []PackageRepository{repo}}
	}
	// validate, resolve and build all end in validateMergedBaseline on the folded template.
	if err := folded("azure-linux", "azl3").validateMergedBaseline(); err == nil || !strings.Contains(err.Error(), "only supported for deb repositories") {
		t.Errorf("an rpm target: err = %v, want the deb-only restriction", err)
	}
	if err := folded("ubuntu", "ubuntu24").validateMergedBaseline(); err != nil {
		t.Errorf("a deb target: %v", err)
	}
}

func TestAChainMustKeepOneTargetSoTheRepositoryRestrictionCannotBeSidestepped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	layer := func(extends, os, dist string) string {
		out := ""
		if extends != "" {
			out = "extends: " + extends + "\n"
		}
		return out + "image:\n  name: x\n  version: \"1.0.0\"\ntarget:\n  os: " + os + "\n  dist: " + dist + "\n  arch: x86_64\n  imageType: raw\nsystemConfig:\n  name: c\n" + `packageRepositories:
  - codename: dev
    pkey: "[trusted=yes]"
    downloads:
      - url: https://x.example.com/a.deb
        sha256: ` + testDownloadSHA256 + "\n"
	}
	// A child cannot retarget an rpm distribution and inherit a deb parent's
	// repositories: the chain is refused before any repository is merged.
	for file, body := range map[string]string{"parent.yml": layer("", "ubuntu", "ubuntu24"), "child.yml": layer("parent.yml", "azure-linux", "azl3")} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := ResolveAndMergeExtendsChain(filepath.Join(dir, "child.yml"), nil); err == nil {
		t.Error("ResolveAndMergeExtendsChain accepted a chain whose layers target different distributions")
	}
	if _, err := LoadAndMergeTemplate(filepath.Join(dir, "child.yml")); err == nil {
		t.Error("LoadAndMergeTemplate accepted a chain whose layers target different distributions")
	}
}
