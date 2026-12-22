package overlay

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// kernelModulesRig is an ISO builder whose build root is a plain directory: the fake
// install puts two kernels and a stale directory in it, and the fake command, run once
// per kernel, leaves a module in the kernel's extra directory and a file elsewhere.
type kernelModulesRig struct {
	b         *ISOBuilder
	f         *fakeISOMounts
	installed []string // package names the build root install was asked for
	cmds      []string
	atInstall int // commands run when the install started
	failCmd   bool
}

func newKernelModulesRig(t *testing.T, cmds ...config.ConfigurationInfo) *kernelModulesRig {
	t.Helper()
	s, f := openedISOSession(t)
	collectFixture(t) // swaps the copy for a merge that needs no root
	r := &kernelModulesRig{f: f}
	r.b = &ISOBuilder{
		template: &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: cmds}},
		session:  s,
		info:     &BaselineInfo{},
		report:   &PreflightReport{},
		plan: &ResolutionPlan{ToInstall: []ResolvedPackage{
			{Name: "linux-image-7.3-intel", Version: "1", Arch: "amd64"},
			{Name: "libgbm1", Version: "2", Arch: "amd64"},
		}},
		layerPackages: []ResolvedPackage{{Name: "libgbm1", Version: "2", Arch: "amd64"}},
	}
	origInstall, origExec, origMount, origUmount := builderInstallFn, configExecFn, mountSysfs, umountSysfs
	t.Cleanup(func() {
		builderInstallFn, configExecFn, mountSysfs, umountSysfs = origInstall, origExec, origMount, origUmount
	})
	mountSysfs = func(string) error { return nil }
	umountSysfs = func(string) error { return nil }
	builderInstallFn = func(_ *BaselineInfo, root string, p *ResolutionPlan, _ *PreflightReport) (*InstallResult, error) {
		r.atInstall = len(r.cmds)
		for _, p := range p.ToInstall {
			r.installed = append(r.installed, p.Name)
		}
		if err := os.MkdirAll(filepath.Join(root, "usr/lib"), 0o755); err != nil {
			return nil, err
		}
		if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil && !os.IsExist(err) {
			return nil, err
		}
		for _, d := range []string{"7.3-intel/kernel", "7.3-intel-rt/kernel", "6.0-old"} {
			if err := os.MkdirAll(filepath.Join(root, "usr/lib/modules", d), 0o755); err != nil {
				return nil, err
			}
		}
		return &InstallResult{}, nil
	}
	configExecFn = func(cmd string, _ bool, _ string, _ []string) (string, error) {
		r.cmds = append(r.cmds, cmd)
		if r.failCmd && strings.Contains(cmd, "build.sh") {
			return "", fmt.Errorf("make failed")
		}
		root := strings.Split(cmd, "'")[1]
		for _, rel := range []string{"7.3-intel", "7.3-intel-rt"} {
			if strings.Contains(cmd, shell.QuoteArg("export KERNEL_VERSION="+shell.QuoteArg(rel)+"\nbuild.sh")) {
				writeTestFile(t, filepath.Join(root, "lib/modules", rel, "extra/m.ko"), rel)
				writeTestFile(t, filepath.Join(root, "usr/local/scratch"), rel)
				writeTestFile(t, filepath.Join(root, "lib/modules", rel, "updates/dkms.ko"), rel)
			}
		}
		return "", nil
	}
	return r
}

func TestKernelModulesRunsEachCommandPerKernelAndKeepsOnlyExtra(t *testing.T) {
	r := newKernelModulesRig(t,
		config.ConfigurationInfo{Cmd: "echo default"},
		config.ConfigurationInfo{Cmd: "build.sh", Stage: config.ConfigurationStageKernelModules})
	s := r.b.session
	before := len(s.mounted)
	if err := r.b.kernelModules(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(r.cmds, "\n"), "build.sh"); n != 2 {
		t.Fatalf("ran build.sh %d times, want once per kernel with a kernel directory (not the stale one): %v", n, r.cmds)
	}
	if r.atInstall != 1 || !strings.Contains(r.cmds[0], "set -e;") || !strings.Contains(r.cmds[0], "force-confold") || !strings.Contains(r.cmds[0], "dpkg-divert") {
		t.Errorf("commands before the install = %d (%v), want the build root setup alone: a kernel's postinst runs update-grub, which fails on the build root, and a package's conffile prompt would fail the install", r.atInstall, r.cmds)
	}
	for _, rel := range []string{"7.3-intel", "7.3-intel-rt"} {
		if got, err := os.ReadFile(filepath.Join(s.rootMount, "lib/modules", rel, "extra/m.ko")); err != nil || string(got) != rel {
			t.Errorf("%s: module in the overlay root = %q, %v", rel, got, err)
		}
		if _, err := os.Lstat(filepath.Join(s.rootMount, "lib/modules", rel, "updates")); err == nil {
			t.Errorf("%s: updates/ reached the overlay root, only extra/ may", rel)
		}
		if _, err := os.Lstat(filepath.Join(s.rootMount, "lib/modules", rel, "kernel")); err == nil {
			t.Errorf("%s: the build root's kernel reached the overlay root", rel)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.rootMount, "usr/local/scratch")); err == nil {
		t.Error("a file the command left outside extra/ reached the overlay root")
	}
	if strings.Join(r.installed, ",") != "linux-image-7.3-intel" {
		t.Errorf("installed in the build root = %v, want the plan without the packages the layer holds", r.installed)
	}
	if len(s.mounted) != before {
		t.Errorf("mounted = %v, want the build root released", s.mounted[before:])
	}
	for _, d := range []string{"build", "kernel-modules"} {
		if _, err := os.Stat(filepath.Join(s.dir, d)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the session directory: %v", d, err)
		}
	}
}

func TestKernelModulesDoesNothingWithoutTheStage(t *testing.T) {
	r := newKernelModulesRig(t, config.ConfigurationInfo{Cmd: "echo default"})
	before := len(r.f.mounts)
	if err := r.b.kernelModules(); err != nil {
		t.Fatal(err)
	}
	if len(r.f.mounts) != before || len(r.installed) != 0 || len(r.cmds) != 0 {
		t.Errorf("a build root was made for a template without the stage: mounts %d, installs %v, commands %v", len(r.f.mounts)-before, r.installed, r.cmds)
	}
}

func TestKernelModulesFailureLeavesTheOverlayRootAndMountsClean(t *testing.T) {
	r := newKernelModulesRig(t, config.ConfigurationInfo{Cmd: "build.sh", Stage: config.ConfigurationStageKernelModules})
	r.failCmd = true
	s := r.b.session
	before := len(s.mounted)
	if err := r.b.kernelModules(); err == nil || !strings.Contains(err.Error(), "make failed") {
		t.Fatalf("err = %v, want the command's failure", err)
	}
	if len(r.installed) == 0 {
		t.Error("the build failed before the packages were installed, so the cleanup after a failed build is not covered")
	}
	if _, err := os.Lstat(filepath.Join(s.rootMount, "lib")); err == nil {
		t.Error("a failed build changed the overlay root")
	}
	if len(s.mounted) != before {
		t.Errorf("mounted = %v, want the build root released", s.mounted[before:])
	}
	if _, err := os.Stat(filepath.Join(s.dir, "build")); !os.IsNotExist(err) {
		t.Errorf("the build directory is still there: %v", err)
	}
}

func TestKernelModulesNeedsAKernelInThePlan(t *testing.T) {
	r := newKernelModulesRig(t, config.ConfigurationInfo{Cmd: "build.sh", Stage: config.ConfigurationStageKernelModules})
	builderInstallFn = func(*BaselineInfo, string, *ResolutionPlan, *PreflightReport) (*InstallResult, error) {
		return &InstallResult{}, nil
	}
	if err := r.b.kernelModules(); err == nil || !strings.Contains(err.Error(), "no installed kernel") {
		t.Fatalf("err = %v, want a message that names the missing kernel", err)
	}
	if strings.Contains(strings.Join(r.cmds, "\n"), "build.sh") {
		t.Errorf("the build command ran without a kernel: %v", r.cmds)
	}
}

func TestISOBuilderRunsKernelModulesAfterAdditionalFilesAndBeforeTheProxy(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	var stages []string
	for _, st := range r.b.timings {
		stages = append(stages, st.Stage)
	}
	i, j, k := indexOf(stages, "Additional Files"), indexOf(stages, "Kernel Modules"), indexOf(stages, "Proxy")
	if i < 0 || j != i+1 || k != j+1 {
		t.Errorf("stages = %v, want Kernel Modules right after Additional Files, then Proxy", stages)
	}
}

// A link in /lib/modules is read inside the build root: an absolute one that leads to a
// kernel of the image counts, and one that only leads to a directory of the host does not.
func TestKernelReleasesResolveLinksInsideTheBuildRoot(t *testing.T) {
	root := t.TempDir()
	mods := filepath.Join(root, "usr/lib/modules")
	if err := os.MkdirAll(filepath.Join(mods, "real/kernel"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"alias":    "/usr/lib/modules/real",
		"hostlink": "/proc/sys", // the host has /proc/sys/kernel, the build root has no /proc/sys
		"dangling": "/usr/lib/modules/gone",
	} {
		if err := os.Symlink(target, filepath.Join(mods, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	got, err := kernelReleases(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "alias,real" {
		t.Errorf("releases = %v, want alias and real: the host's /proc/sys/kernel must not count", got)
	}
}

// A kernel that is in the overlay root already was installed by a downgrade, and the
// installer does not run depmod for it, so the build does.
func TestKernelModulesIndexesAKernelTheOverlayRootAlreadyHolds(t *testing.T) {
	r := newKernelModulesRig(t, config.ConfigurationInfo{Cmd: "build.sh", Stage: config.ConfigurationStageKernelModules})
	if err := os.MkdirAll(filepath.Join(r.b.session.rootMount, "lib/modules/7.3-intel/kernel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.b.kernelModules(); err != nil {
		t.Fatal(err)
	}
	var depmods []string
	for _, c := range r.cmds {
		if strings.Contains(c, "depmod") {
			depmods = append(depmods, c)
		}
	}
	if len(depmods) != 1 || !strings.Contains(depmods[0], shell.QuoteArg(r.b.session.rootMount)) || !strings.Contains(depmods[0], shell.QuoteArg("depmod -a "+shell.QuoteArg("7.3-intel"))) {
		t.Errorf("depmod commands = %v, want one for 7.3-intel in the overlay root and none for the kernel it does not hold", depmods)
	}
}
