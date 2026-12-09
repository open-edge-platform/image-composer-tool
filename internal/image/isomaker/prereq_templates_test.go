package isomaker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// removedPackages lists, per target dist, packages an installer environment must
// not request because the release no longer ships them: apt stops the ISO build
// with "Unable to locate package" after all packages are downloaded.
var removedPackages = map[string][]string{
	"ubuntu26": {"policykit-1"}, // replaced by polkitd and pkexec
}

// TestBasePlatformInstallerEnvironmentFiles checks that the unattended installer
// environment of each shipped base platform ISO template references files that
// resolve: the installer script must exist, and live-installer must point at
// <repo>/build/live-installer (it is a build output, so it may not exist yet).
// A relative path one level off fails every ISO build before package download.
func TestBasePlatformInstallerEnvironmentFiles(t *testing.T) {
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = "../../../config"
	config.SetGlobal(&g)

	wantLiveInstaller, err := filepath.Abs("../../../build/live-installer")
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"../../../image-templates/ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml",
		"../../../image-templates/ubuntu24/ubuntu24-x86_64-edgepack-server-unattended-iso.yml",
		"../../../image-templates/ubuntu26/ubuntu26-x86_64-edgepack-unattended-iso.yml",
		"../../../image-templates/ubuntu26/ubuntu26-x86_64-edgepack-server-unattended-iso.yml",
	} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			tmpl, err := config.LoadAndMergeTemplate(path)
			if err != nil {
				t.Fatalf("LoadAndMergeTemplate: %v", err)
			}
			initrdPath, err := tmpl.GetInitramfsTemplate()
			if err != nil {
				t.Fatalf("GetInitramfsTemplate: %v", err)
			}
			initrd, err := config.LoadAndMergeTemplate(initrdPath)
			if err != nil {
				t.Fatalf("loading installer environment %s: %v", initrdPath, err)
			}
			for _, pkg := range initrd.SystemConfig.Packages {
				if slices.Contains(removedPackages[tmpl.Target.Dist], pkg) {
					t.Errorf("installer environment %s requests %s, which %s no longer ships", initrdPath, pkg, tmpl.Target.Dist)
				}
			}
			for _, f := range initrd.SystemConfig.AdditionalFiles {
				if isLiveInstaller(f.Local) {
					got, err := filepath.Abs(filepath.Join(filepath.Dir(initrdPath), f.Local))
					if err != nil || got != wantLiveInstaller {
						t.Errorf("live-installer source %q resolves to %s, want %s", f.Local, got, wantLiveInstaller)
					}
					continue
				}
				if _, ok := config.ResolveTemplateRelativePath(initrd.PathList, f.Local); !ok {
					t.Errorf("installer environment file %q (-> %s) not found", f.Local, f.Final)
				}
			}
		})
	}
}

func TestIRLXInstallerEnvironmentPath(t *testing.T) {
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = "../../../config"
	config.SetGlobal(&g)

	tmpl, err := config.LoadAndMergeTemplate("../../../image-templates/irlx3/irlx3-x86_64-spr-iso.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAdditionalFiles(tmpl); err != nil {
		t.Fatalf("IRLx target assets: %v", err)
	}
	wantFiles := map[string]string{
		"/etc/systemd/network/99-spr-dhcp-en.network":                              "99-spr-dhcp-en.network",
		"/etc/systemd/system/systemd-networkd-wait-online.service.d/override.conf": "systemd-networkd-wait-online-override.conf",
		"/etc/tdnf/tdnf.conf":                           "tdnf.conf",
		"/usr/local/lib/irlx/intel-linux-setup-boot.sh": "intel-linux-setup-boot.sh",
	}
	files := tmpl.GetAdditionalFileInfo()
	if len(files) != len(wantFiles) {
		t.Fatalf("resolved IRLx target assets = %d, want %d", len(files), len(wantFiles))
	}
	for _, file := range files {
		name, ok := wantFiles[file.Final]
		if !ok {
			t.Errorf("unexpected or duplicate IRLx target %q", file.Final)
			continue
		}
		wantPath, err := filepath.Abs(filepath.Join(
			"../../../config/osv/intel-linux/irlx3/imageconfigs/additionalfiles", name))
		if err != nil {
			t.Fatal(err)
		}
		if file.Local != wantPath {
			t.Errorf("source for %s = %s, want %s", file.Final, file.Local, wantPath)
		}
		delete(wantFiles, file.Final)
	}
	initrdPath, err := tmpl.GetInitramfsTemplate()
	if err != nil {
		t.Fatal(err)
	}
	initrd, err := config.LoadAndMergeTemplate(initrdPath)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("../../../../build/image-composer/live-installer")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range initrd.SystemConfig.AdditionalFiles {
		if isLiveInstaller(file.Local) {
			got, err := filepath.Abs(filepath.Join(filepath.Dir(initrdPath), file.Local))
			if err != nil || got != want {
				t.Fatalf("installer path = %s, error = %v; want %s", got, err, want)
			}
			return
		}
	}
	t.Fatal("IRLx initrd is missing live-installer")
}

func TestIRLXInstallerConsoleConfiguration(t *testing.T) {
	orig := config.Global()
	t.Cleanup(func() { config.SetGlobal(orig) })
	g := *orig
	g.ConfigDir = "../../../config"
	config.SetGlobal(&g)

	tmpl, err := config.LoadAndMergeTemplate("../../../image-templates/irlx3/irlx3-x86_64-spr-iso.yml")
	if err != nil {
		t.Fatal(err)
	}
	path, err := tmpl.GetInitramfsTemplate()
	if err != nil {
		t.Fatal(err)
	}
	initrd, err := config.LoadAndMergeTemplate(path)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for _, file := range initrd.GetAdditionalFileInfo() {
		files[file.Final] = file.Local
	}
	for _, dest := range []string{
		"/etc/systemd/system/getty@tty1.service.d/override.conf",
		"/etc/systemd/system/serial-getty@ttyS0.service.d/override.conf",
	} {
		data, err := os.ReadFile(files[dest])
		if err != nil || !strings.Contains(string(data), "--autologin root") {
			t.Errorf("missing root autologin configuration for %s: %v", dest, err)
		}
	}
	wrapper := files["/root/start-installer.sh"]
	info, err := os.Stat(wrapper)
	if err != nil || info.Mode()&0111 == 0 {
		t.Fatalf("installer console selector is missing or not executable: %v", err)
	}
	if len(initrd.SystemConfig.Users) != 1 || initrd.SystemConfig.Users[0].Name != "root" ||
		initrd.SystemConfig.Users[0].StartupScript != "/root/start-installer.sh" {
		t.Fatalf("unexpected installer user configuration: %+v", initrd.SystemConfig.Users)
	}
}
