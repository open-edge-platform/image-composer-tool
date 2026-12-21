package overlay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeApt answers the commands the pool check runs in the throwaway root. fail maps
// a package pin to the apt output printed when that package alone cannot install;
// failAll makes the combined simulation fail.
type fakeApt struct {
	cmds    []string
	fail    map[string]string
	failAll string
	update  error
	// okOut is what a simulation that succeeds prints.
	okOut string
	// outFor, when set, answers a simulation of the given pins instead of okOut.
	outFor func(pins []string) string
}

func (f *fakeApt) run(_, cmd string) (string, error) {
	f.cmds = append(f.cmds, cmd)
	if strings.HasSuffix(cmd, " update") {
		return "", f.update
	}
	_, args, ok := strings.Cut(cmd, "-s install ")
	if !ok {
		return "", nil
	}
	var pins []string
	for _, a := range strings.Fields(args) {
		pins = append(pins, strings.Trim(a, "'"))
	}
	for _, pin := range pins {
		if out, bad := f.fail[pin]; bad {
			if len(pins) == 1 {
				return out, errors.New("exit status 100")
			}
			return "E: Unable to satisfy dependencies", errors.New("exit status 100")
		}
	}
	if f.failAll != "" && len(pins) > 1 {
		return f.failAll, errors.New("exit status 100")
	}
	if f.outFor != nil {
		return f.outFor(pins), nil
	}
	return f.okOut, nil
}

func installFakeApt(t *testing.T, f *fakeApt) {
	t.Helper()
	orig := isoChrootFn
	t.Cleanup(func() { isoChrootFn = orig })
	isoChrootFn = f.run
}

func rootWithCdromSources(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "etc", "apt", "sources.list.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cdrom.sources"), []byte("Types: deb\nURIs: file:///cdrom\nSuites: resolute\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCheckInstallablePassesWhenAptCanInstallEverything(t *testing.T) {
	f := &fakeApt{}
	installFakeApt(t, f)
	root := rootWithCdromSources(t)
	pins := []string{"linux-image-7.3-intel", "hello=2.10-5build1"}
	if err := checkInstallable(root, "resolute", pins, nil, ""); err != nil {
		t.Fatal(err)
	}
	// An update, the simulated install of every pin, then the installer's step before the last pin.
	if len(f.cmds) != 3 || !strings.HasSuffix(f.cmds[0], " update") ||
		!strings.Contains(f.cmds[1], "-s install 'linux-image-7.3-intel' 'hello=2.10-5build1'") ||
		!strings.HasSuffix(f.cmds[2], "-s install 'linux-image-7.3-intel'") {
		t.Fatalf("commands = %q; want an update, the install of every pin, then the first step in order", f.cmds)
	}
	for _, want := range []string{"Dir::Etc::SourceList=/dev/null", "Dir::Etc::SourceParts=/etc/apt/ict-verify", "APT::Sandbox::User=root", "Debug::NoLocking=1"} {
		if !strings.Contains(f.cmds[1], want) {
			t.Errorf("the command lacks %q, so apt would not behave like the installer's pool-only step: %s", want, f.cmds[1])
		}
	}
	// apt is pointed at a copy of the layer's own cdrom.sources, which carries the new key.
	copied, err := os.ReadFile(filepath.Join(root, "etc", "apt", "ict-verify", "cdrom.sources"))
	if err != nil || !strings.Contains(string(copied), "Suites: resolute") {
		t.Fatalf("the apt source copy = %q, %v", copied, err)
	}
}

func TestCheckInstallableNamesThePackagesTheInstallerWouldStopAt(t *testing.T) {
	reason := "The following packages have unmet dependencies:\n libigfxcmrt7 : Depends: intel-media-va-driver (= 26.3.5) but it is not installable\nE: Unable to satisfy dependencies."
	f := &fakeApt{fail: map[string]string{"libigfxcmrt7=26.3.5-1ppa1~resolute2": reason}}
	installFakeApt(t, f)
	err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"hello=2.10-5build1", "libigfxcmrt7=26.3.5-1ppa1~resolute2", "bison=3.8"}, nil, "")
	if err == nil {
		t.Fatal("a pin apt cannot install must fail the build")
	}
	msg := err.Error()
	for _, want := range []string{"libigfxcmrt7=26.3.5-1ppa1~resolute2", "intel-media-va-driver (= 26.3.5) but it is not installable", "offline"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error lacks %q:\n%s", want, msg)
		}
	}
	for _, unwanted := range []string{"hello=2.10", "bison=3.8"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("the error names %q, which installs fine:\n%s", unwanted, msg)
		}
	}
}

func TestCheckInstallableReportsPackagesThatInstallAloneButNotTogether(t *testing.T) {
	f := &fakeApt{failAll: "E: Unable to correct problems, you have held broken packages.\n a : Conflicts: b"}
	installFakeApt(t, f)
	err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"a=1", "b=1", "c=1"}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "alone, but not together") || !strings.Contains(err.Error(), "Conflicts: b") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckInstallableReportsAnUnreadablePool(t *testing.T) {
	f := &fakeApt{update: errors.New("exit status 100")}
	installFakeApt(t, f)
	err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"a=1"}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "cannot read the pool") {
		t.Fatalf("err = %v", err)
	}
	if len(f.cmds) != 1 {
		t.Errorf("nothing may be simulated when the pool cannot be read: %q", f.cmds)
	}
}

// An ISO that ships no cdrom.sources (Ubuntu 24.04) has its installer write the
// pool's source without a Signed-By; the check must use that same source.
func TestCheckInstallableUsesTheInstallersSourceWhenTheLayerHasNone(t *testing.T) {
	installFakeApt(t, &fakeApt{})
	root := t.TempDir()
	if err := checkInstallable(root, "noble", []string{"a=1"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, verifyAptDir, "installer.list"))
	if err != nil {
		t.Fatalf("the installer's source was not written: %v", err)
	}
	if string(got) != "deb [check-date=no] file:///cdrom noble main restricted\n" {
		t.Errorf("installer.list = %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, verifyAptDir, "cdrom.sources")); !os.IsNotExist(err) {
		t.Errorf("no cdrom.sources must be invented: %v", err)
	}
}

func TestCheckInstallableUsesTheLayersCdromSourcesWhenItHasOne(t *testing.T) {
	installFakeApt(t, &fakeApt{})
	root := rootWithCdromSources(t)
	if err := checkInstallable(root, "resolute", []string{"a=1"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, verifyAptDir, "cdrom.sources")); err != nil {
		t.Errorf("the layer's cdrom.sources was not used: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, verifyAptDir, "installer.list")); !os.IsNotExist(err) {
		t.Errorf("the installer's source must not be added next to it: %v", err)
	}
}

func TestCheckInstallableCapsTheReportedPackages(t *testing.T) {
	fail := map[string]string{}
	var pins []string
	for _, n := range []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9", "p10"} {
		pin := n + "=1"
		pins = append(pins, pin)
		fail[pin] = "E: broken " + n
	}
	installFakeApt(t, &fakeApt{fail: fail})
	err := checkInstallable(rootWithCdromSources(t), "resolute", pins, nil, "")
	if err == nil || !strings.Contains(err.Error(), "and 2 more") {
		t.Fatalf("err = %v", err)
	}
}

func TestAptProblemLines(t *testing.T) {
	t.Parallel()
	out := "Reading package lists...\nThe following packages have unmet dependencies:\n x : Depends: y but it is not installable\nE: Unable to satisfy dependencies.\nnoise\n"
	got := aptProblemLines(out, 2)
	if len(got) != 2 || !strings.HasPrefix(got[0], "The following packages have unmet") {
		t.Fatalf("lines = %q", got)
	}
	if got := aptProblemLines("nothing useful\n", 3); len(got) != 1 || got[0] != "apt gave no reason" {
		t.Fatalf("lines = %q", got)
	}
}

func TestVerifyPoolMountsTheInstallersRootAndReleasesIt(t *testing.T) {
	r := newISOBuilderRig(t)
	poolVerifyFn = (*ISOBuilder).verifyPool
	f := &fakeApt{}
	installFakeApt(t, f)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.HasSuffix(dir, "/verify/root") {
			src := filepath.Join(dir, isoCdromSourcesRel)
			if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
				return err
			}
			return os.WriteFile(src, []byte("Types: deb\nSuites: resolute\n"), 0o644)
		}
		return nil
	}
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	layer := filepath.Join(b.stage, isoCasperDir, overlayLayerFile(b.session.stackBase, b.template.ISOLayerName()))
	if err := os.MkdirAll(filepath.Dir(layer), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layer, []byte("layer"), 0o644); err != nil {
		t.Fatal(err)
	}
	// apt installs what the plan approved.
	for _, rp := range b.plan.ToInstall {
		f.okOut += fmt.Sprintf("Inst %s (%s Ubuntu:26.04/resolute [%s])\n", rp.Name, rp.Version, rp.Arch)
	}
	before := len(r.mounts.mounts)
	if err := b.verifyPool(); err != nil {
		t.Fatal(err)
	}
	verifyMounts := append([]isoMountCall(nil), r.mounts.mounts[before:]...)
	var sawLayer, sawBind, sawTree bool
	for _, m := range verifyMounts {
		sawLayer = sawLayer || (m.target == layer && strings.Contains(m.flags, "squashfs"))
		sawBind = sawBind || (strings.HasSuffix(m.dir, "/verify/root/cdrom") && strings.Contains(m.flags, "bind"))
		sawTree = sawTree || strings.HasSuffix(m.dir, "/tree")
	}
	if !sawLayer || !sawBind || !sawTree {
		t.Fatalf("mounts = %+v; want the new layer, the merged tree, and the tree bound at /cdrom", verifyMounts)
	}
	for _, m := range b.session.mounted {
		if strings.Contains(m, "/verify/") {
			t.Errorf("the scratch mount %s was left mounted", m)
		}
	}
	if _, err := os.Stat(filepath.Join(b.session.dir, "verify")); !os.IsNotExist(err) {
		t.Errorf("the scratch directory was not removed: %v", err)
	}
	if b.session.treeMount == "" {
		t.Error("the merged tree must stay mounted for the ISO write")
	}
	// The ISO write reuses the one tree mount instead of mounting it again.
	trees := 0
	for _, m := range r.mounts.mounts {
		if strings.HasSuffix(m.dir, "/tree") {
			trees++
		}
	}
	if _, err := b.session.mountMergedTree(b.stage); err != nil {
		t.Fatal(err)
	}
	after := 0
	for _, m := range r.mounts.mounts {
		if strings.HasSuffix(m.dir, "/tree") {
			after++
		}
	}
	if after != trees {
		t.Errorf("the merged tree was mounted %d more time(s)", after-trees)
	}
}

// With nothing requested the installer installs nothing from the pool, which is right only when
// the layer installed every approved package already: another one is in the SBOM and not in the
// image.
func TestVerifyPoolRefusesAnEmptyTransactionThatLeavesApprovedPackagesOut(t *testing.T) {
	r := newISOBuilderRig(t)
	poolVerifyFn = (*ISOBuilder).verifyPool
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	planned := []ResolvedPackage{
		{Name: "python3.10", Version: "3.10.1-1", Arch: "amd64"},
		{Name: "python3.11", Version: "3.11.2-1", Arch: "amd64"},
	}
	b.plan = &ResolutionPlan{ToInstall: planned, Seed: []string{"no-such-package"}}
	b.layerPackages = nil
	err := b.verifyPool()
	if err == nil || !strings.Contains(err.Error(), "asks the installer for none") ||
		!strings.Contains(err.Error(), "python3.10 3.10.1-1") || !strings.Contains(err.Error(), "python3.11 3.11.2-1") {
		t.Fatalf("verifyPool = %v, want the approved packages no request installs", err)
	}

	// The layer installed them: nothing is left for the installer.
	b.layerPackages = planned
	if err := b.verifyPool(); err != nil {
		t.Fatalf("verifyPool with every package in the layer = %v, want success", err)
	}
	// An empty plan has nothing to install.
	b.plan = &ResolutionPlan{}
	b.layerPackages = nil
	if err := b.verifyPool(); err != nil {
		t.Fatalf("verifyPool with an empty plan = %v, want success", err)
	}
}

func TestVerifyPoolFailureStopsTheBuildBeforeTheISOIsWritten(t *testing.T) {
	r := newISOBuilderRig(t)
	r.failAt = "verifyPool"
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := b.Build(); err != nil {
		t.Fatal(err)
	}
	err := b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "verifyPool failed") {
		t.Fatalf("Postprocess = %v, want the pool check's failure", err)
	}
	for _, c := range r.calls {
		if c == "repack" {
			t.Error("the ISO was written although the pool check failed")
		}
	}
	if b.emittedArtifact != "" {
		t.Errorf("emitted %q", b.emittedArtifact)
	}
	if len(b.session.mounted) != 0 {
		t.Errorf("mounts left: %v", b.session.mounted)
	}
}

// planOf builds an approved plan from name=version pairs.
func planOf(pairs ...string) []ResolvedPackage {
	var out []ResolvedPackage
	for _, p := range pairs {
		name, ver, _ := strings.Cut(p, "=")
		out = append(out, ResolvedPackage{Name: name, Version: ver})
	}
	return out
}

func TestCheckAgainstPlanAcceptsWhatTheApprovedPlanHas(t *testing.T) {
	out := "Reading package lists...\n" +
		"Inst hello (2.10-5build1 Ubuntu:26.04/resolute [amd64])\n" +
		"Inst libc6 [2.43-1ubuntu1] (2.43-1ubuntu2 Ubuntu:26.04/resolute [amd64]) []\n" +
		"Inst libfoo:i386 (1.0-1 Ubuntu:26.04/resolute [i386])\n" +
		"Conf hello (2.10-5build1 Ubuntu:26.04/resolute [amd64])\n"
	// Lines as `apt-get -s install` prints them: an upgrade shows the old version, and a
	// package from two origins lists both.
	out += "Inst tmux [3.4-1ubuntu0.1] (3.4-1ubuntu0.2 Ubuntu:24.04/noble-updates [amd64])\n" +
		"Inst libc-devtools [2.39-0ubuntu8.12] (2.39-0ubuntu8.13 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])\n" +
		"Inst motd-news-config [13ubuntu10.3] (13ubuntu10.5 Ubuntu:24.04/noble-updates [all])\n"
	plan := planOf("hello=2.10-5build1", "libc6=2.43-1ubuntu2", "libfoo=1.0-1", "tmux=3.4-1ubuntu0.2",
		"libc-devtools=2.39-0ubuntu8.13", "motd-news-config=13ubuntu10.5")
	if err := checkAgainstPlan(out, plan, ""); err != nil {
		t.Fatalf("a simulation equal to the plan was rejected: %v", err)
	}
}

func TestCheckAgainstPlanRejectsAVersionThatIsNotThePlannedOne(t *testing.T) {
	out := "Inst libigfxcmrt7 (26.3.5-1ppa1 Ubuntu:26.04/resolute [amd64])\n"
	err := checkAgainstPlan(out, planOf("libigfxcmrt7=26.1.0-1"), "")
	if err == nil {
		t.Fatal("a dependency version other than the plan's was accepted")
	}
	for _, want := range []string{"libigfxcmrt7: apt would install 26.3.5-1ppa1, the plan has 26.1.0-1", "exact version"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// apt prints a native install without its architecture: with only the i386 package
// planned, that is still the wrong package.
func TestCheckAgainstPlanComparesTheNativeArchitecture(t *testing.T) {
	out := "Inst libfoo (1.0-1 Ubuntu:26.04/resolute [amd64])\n"
	plan := []ResolvedPackage{{Name: "libfoo", Version: "1.0-1", Arch: "i386"}}
	if err := checkAgainstPlan(out, plan, "amd64"); err == nil || !strings.Contains(err.Error(), "for amd64, the plan has it for i386") {
		t.Fatalf("err = %v, want the architecture mismatch", err)
	}
	plan[0].Arch = "amd64"
	if err := checkAgainstPlan(out, plan, "amd64"); err != nil {
		t.Errorf("the planned architecture was rejected: %v", err)
	}
}

func TestCheckAgainstPlanRejectsAPackageTheApprovedPlanDoesNotHave(t *testing.T) {
	out := "Inst hello (2.10-5build1 Ubuntu:26.04/resolute [amd64])\nInst extra-lib (3.1-1 Ubuntu:26.04/resolute [amd64])\n"
	err := checkAgainstPlan(out, planOf("hello=2.10-5build1"), "")
	if err == nil || !strings.Contains(err.Error(), "extra-lib 3.1-1: apt would install it, the plan does not have it") {
		t.Fatalf("error = %v; want the unplanned package named", err)
	}
	if strings.Contains(err.Error(), "  hello") {
		t.Errorf("a planned package was reported: %v", err)
	}
}

func TestCheckAgainstPlanRejectsARemoval(t *testing.T) {
	err := checkAgainstPlan("Remv linux-image-6.17.0-5-generic [6.17.0-5.5]\n", nil, "")
	if err == nil || !strings.Contains(err.Error(), "linux-image-6.17.0-5-generic: apt would remove it") {
		t.Fatalf("error = %v; want the removal named", err)
	}
}

func TestCheckAgainstPlanCapsTheReportedPackages(t *testing.T) {
	var out strings.Builder
	for i := 0; i < maxReportedPins+3; i++ {
		fmt.Fprintf(&out, "Inst pkg%d (1.0 Ubuntu:26.04/resolute [amd64])\n", i)
	}
	err := checkAgainstPlan(out.String(), nil, "")
	if err == nil || !strings.Contains(err.Error(), "... and 3 more") {
		t.Fatalf("error = %v; want the list capped with a count", err)
	}
}

func TestCheckInstallableRejectsASimulationThatDiffersFromThePlan(t *testing.T) {
	f := &fakeApt{okOut: "Inst hello (2.10-5build1 Ubuntu:26.04/resolute [amd64])\nInst dep (9.9 Ubuntu:26.04/resolute [amd64])\n"}
	installFakeApt(t, f)
	err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"hello=2.10-5build1"}, planOf("hello=2.10-5build1", "dep=1.0"), "")
	if err == nil || !strings.Contains(err.Error(), "dep: apt would install 9.9, the plan has 1.0") {
		t.Fatalf("error = %v; want the dependency version difference", err)
	}
}

func TestCheckAgainstPlanRejectsAForeignArchitectureTheApprovedPlanLacks(t *testing.T) {
	plan := []ResolvedPackage{{Name: "libfoo", Version: "1.0-1", Arch: "amd64"}}
	out := "Inst libfoo:i386 (1.0-1 Ubuntu:26.04/resolute [i386])\n"
	err := checkAgainstPlan(out, plan, "")
	if err == nil || !strings.Contains(err.Error(), "i386") {
		t.Fatalf("err = %v, want the unplanned architecture named", err)
	}
	both := append(plan, ResolvedPackage{Name: "libfoo", Version: "1.0-1", Arch: "i386"})
	// With both architectures approved, installing only i386 leaves amd64 out.
	if err := checkAgainstPlan(out, both, ""); err == nil || !strings.Contains(err.Error(), "libfoo 1.0-1 (amd64): the plan installs it, apt would not") {
		t.Fatalf("err = %v, want the missing amd64 package named", err)
	}
	out += "Inst libfoo (1.0-1 Ubuntu:26.04/resolute [amd64])\n"
	if err := checkAgainstPlan(out, both, ""); err != nil {
		t.Fatalf("both planned architectures installed, but: %v", err)
	}
}

// apt prints a purge as Purg when APT::Get::Purge is set.
func TestCheckAgainstPlanRejectsAPurge(t *testing.T) {
	err := checkAgainstPlan("Purg linux-image-6.17.0-5-generic [6.17.0-5.5]\n", nil, "")
	if err == nil || !strings.Contains(err.Error(), "linux-image-6.17.0-5-generic: apt would remove it") {
		t.Fatalf("error = %v; want the purge named", err)
	}
}

// The plan lists a package apt would not install (it met the dependency another way): the
// SBOM would list something that is not installed.
func TestCheckAgainstPlanRejectsAnApprovedPackageAptWouldNotInstall(t *testing.T) {
	out := "Inst app (1.0 Ubuntu:26.04/resolute [amd64])\n"
	err := checkAgainstPlan(out, planOf("app=1.0", "liba=2.0"), "")
	if err == nil || !strings.Contains(err.Error(), "liba 2.0: the plan installs it, apt would not") {
		t.Fatalf("error = %v; want liba named", err)
	}
	if strings.Contains(err.Error(), "app 1.0") {
		t.Errorf("an installed package was reported: %v", err)
	}
}

// The architecture is read from the version stanza: a package apt prints without a name
// suffix can be an all package, and all is not amd64.
func TestCheckAgainstPlanComparesTheStanzaArchitectureExactly(t *testing.T) {
	out := "Inst foo (1.0 Ubuntu:26.04/resolute [all])\n"
	amd64 := []ResolvedPackage{{Name: "foo", Version: "1.0", Arch: "amd64"}}
	if err := checkAgainstPlan(out, amd64, "amd64"); err == nil || !strings.Contains(err.Error(), "for all, the plan has it for amd64") {
		t.Fatalf("an all package passed for an amd64 plan: %v", err)
	}
	all := []ResolvedPackage{{Name: "foo", Version: "1.0", Arch: "all"}}
	out = "Inst foo (1.0 Ubuntu:26.04/resolute [amd64])\n"
	if err := checkAgainstPlan(out, all, "amd64"); err == nil || !strings.Contains(err.Error(), "for amd64, the plan has it for all") {
		t.Fatalf("an amd64 package passed for an all plan: %v", err)
	}
	if err := checkAgainstPlan("Inst foo (1.0 Ubuntu:26.04/resolute [all])\n", all, "amd64"); err != nil {
		t.Errorf("the planned all package was rejected: %v", err)
	}
}

// A cdrom.sources of blank lines and comments is no source: the installer's own is used, as when the
// pool is signed.
func TestCheckInstallableTreatsBlankCdromSourcesAsNone(t *testing.T) {
	installFakeApt(t, &fakeApt{})
	root := t.TempDir()
	dir := filepath.Join(root, "etc", "apt", "sources.list.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cdrom.sources"), []byte("\n  \n# configured by the installer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkInstallable(root, "resolute", []string{"a=1"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, verifyAptDir, "installer.list")); err != nil {
		t.Errorf("the installer's source was not used: %v", err)
	}
}

// The installer installs the packages one after the other: with a=1 first, apt picks the
// pool's b=2 for it, though only b=1 is approved. The whole list at once selects b=1, so
// only the steps in order show it.
func TestCheckInstallableChecksTheInstallersOrder(t *testing.T) {
	f := &fakeApt{outFor: func(pins []string) string {
		if len(pins) == 1 && pins[0] == "a=1" {
			return "Inst a (1 Ubuntu:26.04/resolute [amd64])\nInst b (2 Ubuntu:26.04/resolute [amd64])\n"
		}
		return "Inst a (1 Ubuntu:26.04/resolute [amd64])\nInst b (1 Ubuntu:26.04/resolute [amd64])\n"
	}}
	installFakeApt(t, f)
	plan := planOf("a=1", "b=1")
	err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"a=1", "b=1"}, plan, "")
	if err == nil || !strings.Contains(err.Error(), "b: apt would install 2, the plan has 1") || !strings.Contains(err.Error(), "one after the other") {
		t.Fatalf("err = %v, want the step that installs a to be refused", err)
	}
	// With b=1 first, a finds it installed.
	f.outFor = func(pins []string) string {
		return "Inst b (1 Ubuntu:26.04/resolute [amd64])\nInst a (1 Ubuntu:26.04/resolute [amd64])\n"
	}
	if err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"b=1", "a=1"}, plan, ""); err != nil {
		t.Fatalf("an order that works was refused: %v", err)
	}
}

// A network source in cdrom.sources is not read: only the media is.
func TestOfflineSourcesKeepsOnlyTheMedia(t *testing.T) {
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nSigned-By: /usr/share/keyrings/x.gpg\n\n" +
		"# a mirror\nTypes: deb\nURIs: http://archive.example.test/ubuntu\nSuites: resolute\n\n" +
		"Types: deb\nURIs: http://mirror.example.test\n file:///cdrom\nSuites: resolute\n"
	got := offlineSources(in)
	if strings.Contains(got, "http") {
		t.Errorf("a network URI stays:\n%s", got)
	}
	if strings.Count(got, "URIs: file:///cdrom") != 2 || !strings.Contains(got, "Signed-By: /usr/share/keyrings/x.gpg") {
		t.Errorf("the media stanzas were not kept as they are:\n%s", got)
	}
	if offlineSources("Types: deb\nURIs: https://x.example.test\nSuites: s\n") != "" {
		t.Error("a network-only file must leave no source")
	}
}

// A package the layer installed is in the root already: apt does not install it again, so
// the completeness check does not ask for it.
func TestCheckInstallableDoesNotExpectPackagesTheLayerInstalled(t *testing.T) {
	f := &fakeApt{okOut: "Inst hello (2.10-5build1 Ubuntu:26.04/resolute [amd64])\n"}
	installFakeApt(t, f)
	plan := []ResolvedPackage{
		{Name: "hello", Version: "2.10-5build1", Arch: "amd64"},
		{Name: "gst-bad", Version: "1.28-ppa", Arch: "amd64"},
	}
	pins := []string{"hello=2.10-5build1"}
	if err := checkInstallable(rootWithCdromSources(t), "resolute", pins, plan, ""); err == nil {
		t.Fatal("with the plan as it is, gst-bad is expected from apt")
	}
	layer := []ResolvedPackage{{Name: "gst-bad", Version: "1.28-ppa", Arch: "amd64"}}
	if err := checkInstallable(rootWithCdromSources(t), "resolute", pins, withoutPackages(plan, layer), ""); err != nil {
		t.Fatalf("a package the layer installed was expected from apt: %v", err)
	}
}

// A baseline's own packages are installed first and are checked with the overlay's: what they
// pull in that the plan does not name is allowed, and the order is the file's.
func TestCheckInstallableAfterAllowsWhatTheBaselinePackagesPullIn(t *testing.T) {
	f := &fakeApt{outFor: func(pins []string) string {
		out := ""
		for _, p := range pins {
			switch strings.SplitN(p, "=", 2)[0] {
			case "base":
				out += "Inst base (1.0 Ubuntu:26.04/resolute [amd64])\nInst basedep (2.0 Ubuntu:26.04/resolute [amd64])\n"
			case "hello":
				out += "Inst hello (2.10 Ubuntu:26.04/resolute [amd64])\n"
			}
		}
		return out
	}}
	installFakeApt(t, f)
	plan := planOf("hello=2.10")
	if err := checkInstallableAfter(rootWithCdromSources(t), "resolute", []string{"base=1.0", "hello=2.10"}, []string{"base=1.0"}, plan, nil, "amd64"); err != nil {
		t.Fatalf("a baseline package and its dependency must not be reported as unplanned: %v", err)
	}
	if err := checkInstallable(rootWithCdromSources(t), "resolute", []string{"base=1.0", "hello=2.10"}, plan, "amd64"); err == nil {
		t.Fatal("without the baseline allowance the baseline's packages are unplanned installs")
	}
}

// A baseline package that pulls in a package the plan names at another version is reported.
func TestCheckInstallableAfterStillComparesPlannedPackages(t *testing.T) {
	f := &fakeApt{okOut: "Inst base (1.0 Ubuntu:26.04/resolute [amd64])\nInst dep (9.9 Ubuntu:26.04/resolute [amd64])\nInst hello (2.10 Ubuntu:26.04/resolute [amd64])\n"}
	installFakeApt(t, f)
	err := checkInstallableAfter(rootWithCdromSources(t), "resolute", []string{"base=1.0", "hello=2.10"}, []string{"base=1.0"}, planOf("hello=2.10", "dep=1.0"), nil, "amd64")
	if err == nil || !strings.Contains(err.Error(), "dep: apt would install 9.9, the plan has 1.0") {
		t.Fatalf("error = %v; want the planned dependency's version difference", err)
	}
}

func TestEmittedPackagesSplitsTheBaselinesFromTheOverlays(t *testing.T) {
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, isoAutoinstallRel), []byte("packages:\n  - vim\n  - hello:amd64=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	all, baseline, err := emittedPackages(stage, []string{"hello=2"}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(all, ",") != "vim,hello:amd64=2" || strings.Join(baseline, ",") != "vim" {
		t.Fatalf("all = %v, baseline = %v", all, baseline)
	}
	if all, baseline, err := emittedPackages(t.TempDir(), []string{"hello=2"}, "amd64"); err != nil || len(all) != 1 || baseline != nil {
		t.Fatalf("without a staged file: all = %v, baseline = %v", all, baseline)
	}
}

// A package the layer installed is still named by the plan: a baseline package that pulls it in
// at another version is not allowed as an unplanned addition.
func TestCheckInstallableAfterDoesNotAllowALayerPackageAtAnotherVersion(t *testing.T) {
	f := &fakeApt{okOut: "Inst base (1.0 Ubuntu:26.04/resolute [amd64])\nInst dep (2 Ubuntu:26.04/resolute [amd64])\nInst hello (2.10 Ubuntu:26.04/resolute [amd64])\n"}
	installFakeApt(t, f)
	layer := planOf("dep=1")
	err := checkInstallableAfter(rootWithCdromSources(t), "resolute", []string{"base=1.0", "hello=2.10"}, []string{"base=1.0"}, planOf("hello=2.10"), layer, "amd64")
	if err == nil || !strings.Contains(err.Error(), "dep") {
		t.Fatalf("error = %v; want the layer package's other version reported", err)
	}
}

// What a baseline package pulls in is an allowance, not a requirement: when the combined
// install does not install it (another alternative is used), the check still passes.
func TestCheckInstallableAfterDoesNotRequireTheBaselineAllowance(t *testing.T) {
	f := &fakeApt{outFor: func(pins []string) string {
		if len(pins) == 1 && strings.HasPrefix(pins[0], "base") {
			return "Inst base (1.0 Ubuntu:26.04/resolute [amd64])\nInst foo (1 Ubuntu:26.04/resolute [amd64])\n"
		}
		return "Inst base (1.0 Ubuntu:26.04/resolute [amd64])\nInst bar (1 Ubuntu:26.04/resolute [amd64])\nInst hello (2.10 Ubuntu:26.04/resolute [amd64])\n"
	}}
	installFakeApt(t, f)
	plan := planOf("hello=2.10", "bar=1")
	if err := checkInstallableAfter(rootWithCdromSources(t), "resolute", []string{"base=1.0", "hello=2.10", "bar=1"}, []string{"base=1.0"}, plan, nil, "amd64"); err != nil {
		t.Fatalf("the baseline's optional dependency was required: %v", err)
	}
}

// A baseline install of a foreign architecture of a planned package is allowed.
func TestBaselineInstallsMatchesByNameAndArchitecture(t *testing.T) {
	out := "Inst libfoo:i386 (1 Ubuntu:26.04/resolute [i386])\nInst libfoo (1 Ubuntu:26.04/resolute [amd64])\nInst libany:i386 (1 Ubuntu:26.04/resolute [i386])\n"
	plan := []ResolvedPackage{{Name: "libfoo", Version: "1", Arch: "amd64"}, {Name: "libany", Version: "1"}}
	got := baselineInstalls(out, plan, "amd64")
	if len(got) != 1 || got[0].Name != "libfoo" || got[0].Arch != "i386" {
		t.Fatalf("allowed = %+v, want only libfoo for i386", got)
	}
}

// A staged file that cannot be read or decoded fails the check; it does not skip the baseline.
func TestEmittedPackagesFailsOnAFileItCannotUse(t *testing.T) {
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, isoAutoinstallRel), []byte("packages: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := emittedPackages(bad, nil, "amd64"); err == nil {
		t.Error("a staged file that does not decode must fail")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, isoAutoinstallRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := emittedPackages(dir, nil, "amd64"); err == nil {
		t.Error("a staged file that cannot be read must fail")
	}
}

// apt can choose another alternative for a baseline package when it is installed alone than
// when the whole list is: what each prefix of the baseline installs is allowed.
func TestCheckInstallableAfterCollectsTheAllowanceOfEveryBaselinePrefix(t *testing.T) {
	f := &fakeApt{outFor: func(pins []string) string {
		if strings.Join(pins, " ") == "a=1" {
			return "Inst a (1 Ubuntu:26.04/resolute [amd64])\nInst foo (1 Ubuntu:26.04/resolute [amd64])\n"
		}
		return "Inst a (1 Ubuntu:26.04/resolute [amd64])\nInst bar (1 Ubuntu:26.04/resolute [amd64])\n"
	}}
	installFakeApt(t, f)
	pins := []string{"a=1", "bar=1"}
	if err := checkInstallableAfter(rootWithCdromSources(t), "resolute", pins, pins, nil, nil, "amd64"); err != nil {
		t.Fatalf("foo, chosen for a alone, was not allowed: %v", err)
	}
}

// An "all" package replaces the installed instance of a planned package of any architecture,
// so it is not an allowance for a distinct foreign instance.
func TestBaselineInstallsDoesNotAllowAnAllPackageReplacingAPlannedOne(t *testing.T) {
	out := "Inst dep (2 Ubuntu:26.04/resolute [all])\nInst libfoo:i386 (1 Ubuntu:26.04/resolute [i386])\n"
	plan := []ResolvedPackage{{Name: "dep", Version: "1", Arch: "amd64"}, {Name: "libfoo", Version: "1", Arch: "amd64"}}
	got := baselineInstalls(out, plan, "amd64")
	if len(got) != 1 || got[0].Name != "libfoo" {
		t.Fatalf("allowed = %+v, want only the foreign libfoo; dep is the planned package replaced by an all one", got)
	}
}

// With a nested autoinstall mapping, only its packages are the installer's.
func TestEmittedPackagesUsesTheNestedMappingOnly(t *testing.T) {
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, isoAutoinstallRel), []byte("packages:\n  - outer\nautoinstall:\n  packages:\n    - inner\n    - hello=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	all, baseline, err := emittedPackages(stage, []string{"hello=2"}, "amd64")
	if err != nil || strings.Join(all, ",") != "inner,hello=2" || strings.Join(baseline, ",") != "inner" {
		t.Fatalf("all = %v, baseline = %v, err = %v", all, baseline, err)
	}
}

// Only the selected mapping's packages are decoded: an unrelated outer value that is not a
// list of strings does not matter when the nested mapping is the installer's.
func TestEmittedPackagesIgnoresTheUnselectedScope(t *testing.T) {
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, isoAutoinstallRel), []byte("packages:\n  - [curl, '1']\nautoinstall:\n  packages:\n    - inner\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	all, _, err := emittedPackages(stage, nil, "amd64")
	if err != nil || strings.Join(all, ",") != "inner" {
		t.Fatalf("all = %v, err = %v", all, err)
	}
}

// The replacement kernel is installed before the baseline's packages, so it is part of the
// allowance simulations; what it pulls in alone is not allowed as a baseline addition.
func TestCheckInstallableAfterSimulatesTheBaselineWithTheKernelFirst(t *testing.T) {
	f := &fakeApt{outFor: func(pins []string) string {
		joined := strings.Join(pins, " ")
		switch {
		case joined == "kern=1":
			return "Inst kern (1 Ubuntu:26.04/resolute [amd64])\nInst kerndep (1 Ubuntu:26.04/resolute [amd64])\n"
		case strings.HasPrefix(joined, "kern=1 base"):
			// With the kernel present apt picks y for the baseline package.
			return "Inst kern (1 Ubuntu:26.04/resolute [amd64])\nInst kerndep (1 Ubuntu:26.04/resolute [amd64])\nInst base (1 Ubuntu:26.04/resolute [amd64])\nInst y (1 Ubuntu:26.04/resolute [amd64])\n"
		}
		return "Inst base (1 Ubuntu:26.04/resolute [amd64])\nInst x (1 Ubuntu:26.04/resolute [amd64])\n"
	}}
	installFakeApt(t, f)
	plan := planOf("kern=1")
	pins := []string{"kern=1", "base=1"}
	err := checkInstallableAfter(rootWithCdromSources(t), "resolute", pins, []string{"base=1"}, plan, nil, "amd64")
	if err == nil || !strings.Contains(err.Error(), "kerndep") || strings.Contains(err.Error(), "  y ") {
		t.Fatalf("error = %v; want only the kernel's own unplanned dependency reported, y being allowed", err)
	}
}
