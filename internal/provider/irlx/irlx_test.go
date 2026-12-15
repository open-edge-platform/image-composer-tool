package irlx

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/chroot/chrootbuild"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

func TestLocalIRLXRepositories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "out", "RPMS", "x86_64")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg.rpm"), []byte("rpm"), 0644); err != nil {
		t.Fatal(err)
	}
	repos, err := localIRLXRepositories(root, "x86_64")
	if err != nil || len(repos) != 1 || repos[0].Path != dir || repos[0].Priority <= 500 ||
		repos[0].PKey != "[trusted=yes]" {
		t.Fatalf("unexpected local repositories: %+v, error: %v", repos, err)
	}
}

func TestLoadIRLXRepositoriesTrustsAllIRLXSourceTypes(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "image-composer-tool")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	configDir, err := filepath.Abs("../../../config")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workDir)
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = configDir
	config.SetGlobal(&g)

	base, extra, err := loadIRLXRepositories("irlx3", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if base.Section != "irlx-base" || !strings.HasSuffix(base.URL, "/base/x86_64") ||
		base.GPGCheck || base.RepoGPGCheck || base.GPGKey != "[trusted=yes]" {
		t.Fatalf("unexpected base repository: %+v", base)
	}
	want := map[string]string{
		"irlx-extended": "/extended/x86_64",
		"irlx-ms-oss":   "/ms-oss/x86_64",
		"irlx":          "/irlx/x86_64",
		"irlx-noarch":   "/irlx/noarch",
	}
	if len(extra) != len(want) {
		t.Fatalf("got %d extra repositories, want %d", len(extra), len(want))
	}
	for _, repo := range extra {
		suffix, ok := want[repo.Codename]
		if !ok || !strings.HasSuffix(repo.URL, suffix) || repo.PKey != "[trusted=yes]" {
			t.Errorf("unexpected extra repository: %+v", repo)
		}
		delete(want, repo.Codename)
	}

	armBase, armExtra, err := loadIRLXRepositories("irlx3", "aarch64")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(armBase.URL, "/base/aarch64") || len(armExtra) != 4 ||
		!strings.HasSuffix(armExtra[0].URL, "/extended/aarch64") {
		t.Fatalf("unexpected aarch64 repositories: base=%+v extra=%+v", armBase, armExtra)
	}

	localDir := filepath.Join(root, "out", "RPMS", "noarch")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "pkg.rpm"), []byte("unsigned"), 0644); err != nil {
		t.Fatal(err)
	}
	_, extra, err = loadIRLXRepositories("irlx3", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(extra) != 5 || extra[4].Path != localDir || extra[4].PKey != "[trusted=yes]" {
		t.Fatalf("unexpected repositories with local RPMs: %+v", extra)
	}
}

func TestLoadIRLXRepositoriesRejectsInvalidConfig(t *testing.T) {
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = t.TempDir()
	config.SetGlobal(&g)

	dir := filepath.Join(g.ConfigDir, "osv", "intel-linux", "irlx3", "providerconfigs")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	valid := "repositories:\n  - name: irlx-base\n    type: rpm\n    component: irlx-base\n" +
		"    baseURL: https://example.com/{arch}\n    gpgKey: '[trusted=yes]'\n    enabled: true\n"
	tests := []struct {
		name    string
		content string
	}{
		{"disabled base", strings.Replace(valid, "enabled: true", "enabled: false", 1)},
		{"insecure URL", strings.Replace(valid, "https://", "http://", 1)},
		{"unknown URL variable", strings.Replace(valid, "{arch}", "{release}", 1)},
		{"incompatible signature settings", valid + "    gpgCheck: true\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, "x86_64_repo.yml")
			if err := os.WriteFile(path, []byte(tt.content), 0644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := loadIRLXRepositories("irlx3", "x86_64"); err == nil {
				t.Fatal("expected invalid repository configuration to fail")
			}
		})
	}
}

func TestIRLXRejectsUnsupportedImageType(t *testing.T) {
	t.Parallel()
	p := &IRLX{}
	if err := p.BuildImage(&config.ImageTemplate{Target: config.TargetInfo{ImageType: "img"}}); err == nil {
		t.Fatal("expected unsupported image type to fail")
	}
}

func TestIRLXRawDispatch(t *testing.T) {
	t.Parallel()
	p := &IRLX{}
	err := p.BuildImage(&config.ImageTemplate{Target: config.TargetInfo{ImageType: "raw"}})
	if err == nil || !strings.Contains(err.Error(), "creating IRLx raw maker") {
		t.Fatalf("raw image should reach raw maker, got: %v", err)
	}
}

func TestFixedBinfmtEnabled(t *testing.T) {
	t.Parallel()
	tests := []struct {
		registration string
		want         bool
	}{
		{"enabled\ninterpreter /usr/bin/qemu-aarch64-static\nflags: F\n", true},
		{"enabled\nflags: OCF\n", true},
		{"enabled\nflags: OC\n", false},
		{"disabled\nflags: F\n", false},
		{"enabled\n", false},
	}
	for _, tt := range tests {
		if got := isFixedBinfmtEnabled(tt.registration); got != tt.want {
			t.Errorf("registration %q: got %t, want %t", tt.registration, got, tt.want)
		}
	}
}

func TestIRLXAarch64Template(t *testing.T) {
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = "../../../config"
	config.SetGlobal(&g)

	osConfig, err := os.ReadFile("../../../config/osv/intel-linux/irlx3/config.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := chrootbuild.ValidateOsConfigYAML(osConfig); err != nil {
		t.Fatalf("validate IRLx OS configuration: %v", err)
	}
	tmpl, err := config.LoadAndMergeTemplate("../../../image-templates/irlx3/irlx3-aarch64-virtual-machine-raw.yml")
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Target.Arch != "aarch64" || tmpl.Target.ImageType != "raw" ||
		tmpl.Disk.Size != "8GiB" || len(tmpl.Disk.Partitions) != 2 {
		t.Fatalf("unexpected aarch64 target or disk: %+v %+v", tmpl.Target, tmpl.Disk)
	}
	if tmpl.Disk.Partitions[0].Start != "1MiB" || tmpl.Disk.Partitions[0].End != "65MiB" ||
		tmpl.Disk.Partitions[0].FsType != "fat32" ||
		tmpl.Disk.Partitions[1].Type != "linux-root-arm64" || tmpl.Disk.Partitions[1].Start != "65MiB" {
		t.Fatalf("unexpected partition layout: %+v", tmpl.Disk.Partitions)
	}
	types := make([]string, 0, len(tmpl.Disk.Artifacts))
	for _, artifact := range tmpl.Disk.Artifacts {
		types = append(types, artifact.Type)
	}
	if !slices.Contains(types, "raw") || !slices.Contains(types, "vhdx") {
		t.Fatalf("missing raw or vhdx artifact: %v", types)
	}
	if !slices.Contains(tmpl.SystemConfig.Kernel.Packages, "kernel-irlx") ||
		!slices.Contains(tmpl.SystemConfig.Packages, "cloud-init") {
		t.Fatal("aarch64 image is missing its kernel or cloud-init")
	}
	if !slices.Contains(tmpl.SystemConfig.Packages, "diffutils") {
		t.Fatal("aarch64 image is missing diffutils for cmp")
	}
	if tmpl.SystemConfig.Bootloader.TimeoutSec == nil || *tmpl.SystemConfig.Bootloader.TimeoutSec != 0 {
		t.Fatal("aarch64 image must boot without a GRUB timeout")
	}
	if got := len(tmpl.GetAdditionalFileInfo()); got != 2 {
		t.Fatalf("resolved additional files = %d, want 2", got)
	}
}
