package overlay

import (
	"errors"
	"strings"
	"testing"
)

func stubDependencies(t *testing.T, deps []ArtifactDependency, err error) {
	t.Helper()
	old, oldLayer := readOverlayArtifactDependencies, readLayerDependencies
	stub := func(PackageManager, *ResolutionPlan) ([]ArtifactDependency, error) { return deps, err }
	readOverlayArtifactDependencies, readLayerDependencies = stub, stub
	t.Cleanup(func() { readOverlayArtifactDependencies, readLayerDependencies = old, oldLayer })
	stubConflicts(t, nil)
}

// stubConflicts makes the layer selection read these Breaks/Conflicts, for every package.
func stubConflicts(t *testing.T, conflicts []ArtifactConflict) {
	t.Helper()
	old := readLayerConflicts
	readLayerConflicts = func(PackageManager, *ResolutionPlan) ([]ArtifactConflict, error) { return conflicts, nil }
	t.Cleanup(func() { readLayerConflicts = old })
}

func edge(pkg string, alts ...string) ArtifactDependency {
	d := ArtifactDependency{Package: pkg}
	for _, a := range alts {
		d.Alternatives = append(d.Alternatives, DependencyAlternative{Name: a})
	}
	return d
}

func edgeVersioned(pkg, dep, op, ver string) ArtifactDependency {
	return ArtifactDependency{Package: pkg, Alternatives: []DependencyAlternative{{Name: dep, Constraint: &VersionConstraint{Op: op, Ver: ver}}}}
}

func installedPkg(name, version string) BaselinePackage {
	return BaselinePackage{Name: name, Version: version, Arch: "amd64", Installed: true}
}

func names(pkgs []ResolvedPackage) string {
	var out []string
	for _, p := range pkgs {
		out = append(out, p.Name)
	}
	return strings.Join(out, ",")
}

func TestDowngradeInstallSetWithoutDowngradesIsEmpty(t *testing.T) {
	// No dependency read may happen: the seam would fail the test if it did.
	stubDependencies(t, nil, errors.New("must not be called"))
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "hello"}}}
	got, err := downgradeInstallSet(plan, &PreflightReport{Actions: []PlannedAction{{Type: ActionAdd, Package: "hello"}}}, nil, "amd64")
	if err != nil || got != nil {
		t.Fatalf("got %v, %v; want nothing", got, err)
	}
}

func TestDowngradeInstallSetAddsTheNewPackagesItNeeds(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{
		edge("gst-bad", "libgst-bad", "libgst-bad-alt"), // the first alternative is in the plan
		edge("libgst-bad", "libgst-extra"),              // reached through a dependency
		edge("libgst-extra", "libc6"),                   // the baseline has libc6: not in the plan
		edge("unrelated", "libother"),
	}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "libgst-extra"},
		{Name: "libgst-bad"},
		{Name: "libother"},
		{Name: "gst-bad"},
		{Name: "unrelated"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{
		{Type: ActionDowngrade, Package: "gst-bad"},
		{Type: ActionAdd, Package: "unrelated"},
	}}
	got, err := downgradeInstallSet(plan, report, nil, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if want := "libgst-extra,libgst-bad,gst-bad"; names(got) != want {
		t.Fatalf("set = %s, want %s (the plan's order, only what the downgrade needs)", names(got), want)
	}
}

func TestDowngradeInstallSetFollowsProvidedNames(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{edge("app", "virtual-abi")}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "app"},
		{Name: "impl", Provides: []string{"virtual-abi"}},
	}}
	got, err := downgradeInstallSet(plan, &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "app"}}}, nil, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "app,impl" {
		t.Fatalf("set = %s, want the package that provides the capability", names(got))
	}
}

// "lib-a (>= 2) | lib-b": the plan's lib-a is too old, so only lib-b is needed, and
// pulling lib-a into the layer would install a package nothing asked for.
func TestDowngradeInstallSetSkipsAnAlternativeThePlanCannotSatisfy(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{{Package: "app", Alternatives: []DependencyAlternative{
		{Name: "lib-a", Constraint: &VersionConstraint{Op: ">=", Ver: "2"}},
		{Name: "lib-b"},
	}}}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "app", Version: "1"},
		{Name: "lib-a", Version: "1.0"},
		{Name: "lib-b", Version: "3"},
	}}
	got, err := downgradeInstallSet(plan, &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "app"}}}, nil, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "app,lib-b" {
		t.Fatalf("set = %s, want app and lib-b only", names(got))
	}
}

func TestDowngradeInstallSetReportsAFailedDependencyRead(t *testing.T) {
	stubDependencies(t, nil, errors.New("no artifact"))
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "app"}}}
	_, err := downgradeInstallSet(plan, &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "app"}}}, nil, "amd64")
	if err == nil || !strings.Contains(err.Error(), "no artifact") {
		t.Fatalf("err = %v; a downgrade whose dependencies are unknown must not proceed", err)
	}
}

func TestRemoveBaselinePackagesInstallsOnlyTheDowngradeSet(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{edge("gst-bad", "libgst")}, nil)
	var got []string
	old := builderInstallFn
	builderInstallFn = func(_ *BaselineInfo, root string, p *ResolutionPlan, rep *PreflightReport) (*InstallResult, error) {
		got = append(got, names(p.ToInstall))
		if root != "/root-mount" || len(rep.ToRemove) != 1 {
			t.Errorf("root = %q, ToRemove = %v", root, rep.ToRemove)
		}
		return &InstallResult{}, nil
	}
	t.Cleanup(func() { builderInstallFn = old })

	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "libgst"}, {Name: "gst-bad"}, {Name: "hello"}}}
	b := &ISOBuilder{
		plan:    plan,
		report:  &PreflightReport{ToRemove: []string{"linux-image-old"}, Actions: []PlannedAction{{Type: ActionDowngrade, Package: "gst-bad"}}},
		info:    &BaselineInfo{Arch: "x86_64", PackageManager: PackageManagerAPT},
		session: &isoSession{rootMount: "/root-mount"},
	}
	if err := b.removeBaselinePackages(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "libgst,gst-bad" {
		t.Fatalf("install saw %v, want the downgrade and its dependency only", got)
	}
	if names(plan.ToInstall) != "libgst,gst-bad,hello" {
		t.Fatalf("the builder's own plan must stay whole for the pool, got %s", names(plan.ToInstall))
	}
}

func TestDowngradeInstallSetLeavesDependenciesTheBaselineSatisfies(t *testing.T) {
	// gst-bad needs libva2 (>= 1.0). The baseline has libva2 1.5, which is enough, and
	// the plan also upgrades libva2 to 2.0. That upgrade belongs to the pool: pulling it
	// into the layer would leave the packages that move with libva2 behind.
	stubDependencies(t, []ArtifactDependency{
		edgeVersioned("gst-bad", "libva2", ">=", "1.0"),
		edge("gst-bad", "libnew"),
	}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "libva2", Version: "2.0", Arch: "amd64"},
		{Name: "libnew", Version: "1", Arch: "amd64"},
		{Name: "gst-bad", Version: "1.28-ppa", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{
		{Type: ActionDowngrade, Package: "gst-bad"},
		{Type: ActionUpgrade, Package: "libva2", CurrentVersion: "1.5"},
		{Type: ActionAdd, Package: "libnew"},
	}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("libva2", "1.5")}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "libnew,gst-bad" {
		t.Fatalf("set = %s, want libnew (absent from the baseline) and gst-bad, without the libva2 upgrade", names(got))
	}
}

func TestDowngradeInstallSetPullsAnUpgradeTheBaselineCannotSatisfy(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{edgeVersioned("gst-bad", "libva2", ">=", "2.0")}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "libva2", Version: "2.0", Arch: "amd64"},
		{Name: "gst-bad", Version: "1.28-ppa", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{
		{Type: ActionDowngrade, Package: "gst-bad"},
		{Type: ActionUpgrade, Package: "libva2", CurrentVersion: "1.5"},
	}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("libva2", "1.5")}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "libva2,gst-bad" {
		t.Fatalf("set = %s; the baseline's libva2 1.5 does not satisfy (>= 2.0), so the upgrade is needed in the layer", names(got))
	}
}

func TestDowngradeInstallSetCountsOnlyWhatStaysInTheBaseline(t *testing.T) {
	// gst-bad needs libkernel-api. Only linux-modules-old provides it in the baseline,
	// and the kernel swap removes that package, so the plan's provider must come along.
	stubDependencies(t, []ArtifactDependency{edge("gst-bad", "libkernel-api")}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "linux-modules-new", Version: "2", Arch: "amd64", Provides: []string{"libkernel-api"}},
		{Name: "gst-bad", Version: "1.28-ppa", Arch: "amd64"},
	}}
	baseline := []BaselinePackage{{Name: "linux-modules-old", Version: "1", Arch: "amd64", Installed: true, Provides: []string{"libkernel-api"}}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "gst-bad"}}}

	got, err := downgradeInstallSet(plan, report, baseline, "amd64")
	if err != nil || names(got) != "gst-bad" {
		t.Fatalf("with the provider staying: set = %s, %v; want gst-bad alone", names(got), err)
	}
	report.ToRemove = []string{"linux-modules-old"}
	got, err = downgradeInstallSet(plan, report, baseline, "amd64")
	if err != nil || names(got) != "linux-modules-new,gst-bad" {
		t.Fatalf("with the provider removed: set = %s, %v; want the replacement provider too", names(got), err)
	}
}

// A baseline package that needed what the layer replaces moves with it: client needs
// lib (<< 2), the downgrade needs lib (>= 2), and the plan upgrades both.
func TestDowngradeInstallSetUpgradesBaselinePackagesTheSelectionBreaks(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{
		edgeVersioned("down", "lib", ">=", "2"),
		edgeVersioned("client", "lib", ">=", "2"),
		edge("client", "client-extra"),
	}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "lib", Version: "2", Arch: "amd64"},
		{Name: "client", Version: "3", Arch: "amd64"},
		{Name: "client-extra", Version: "1", Arch: "amd64"},
		{Name: "down", Version: "1", Arch: "amd64"},
	}}
	client := installedPkg("client", "1")
	client.Requirements = []ArtifactDependency{edgeVersioned("client", "lib", "<<", "2")}
	baseline := []BaselinePackage{installedPkg("lib", "1"), client, installedPkg("client-extra-old", "1")}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "down"}}}
	got, err := downgradeInstallSet(plan, report, baseline, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "lib,client,client-extra,down" {
		t.Fatalf("set = %s, want lib, the client that moves with it, the client's new dependency, and down", names(got))
	}
}

// libfoo is planned for amd64 and i386: the downgrade of the i386 one is checked as an
// i386 package, so an amd64 dependency in the baseline does not satisfy it.
func TestDowngradeInstallSetKeepsTheArchitectureOfEachPackage(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{edge("libfoo", "dep")}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "dep", Version: "1", Arch: "amd64"},
		{Name: "dep", Version: "1", Arch: "i386"},
		{Name: "libfoo", Version: "1", Arch: "amd64"},
		{Name: "libfoo", Version: "1", Arch: "i386"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "libfoo", Arch: "i386"}}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("dep", "1")}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, p := range got {
		have = append(have, p.Name+":"+p.Arch)
	}
	if strings.Join(have, ",") != "dep:i386,libfoo:i386" {
		t.Fatalf("set = %v, want only the i386 packages", have)
	}
}

// The baseline's lib=3 is replaced by the downgrade to lib=1, so app (lib (>= 2) | shim)
// is no longer met by it and shim has to come along.
func TestDowngradeInstallSetChecksDependenciesAgainstTheReplacedBaseline(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{{Package: "app", Alternatives: []DependencyAlternative{
		{Name: "lib", Constraint: &VersionConstraint{Op: ">=", Ver: "2"}},
		{Name: "shim"},
	}}}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "lib", Version: "1", Arch: "amd64"},
		{Name: "app", Version: "1", Arch: "amd64"},
		{Name: "shim", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{
		{Type: ActionDowngrade, Package: "lib"},
		{Type: ActionDowngrade, Package: "app"},
	}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("lib", "3")}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "lib,app,shim" {
		t.Fatalf("set = %s, want shim too", names(got))
	}
}

// A downgrade that Breaks peer (<< 2) while the baseline has peer 1 needs the plan's
// peer 2 in the layer, or dpkg deconfigures peer and cannot configure it again.
func TestDowngradeInstallSetClearsAVersionedBreaks(t *testing.T) {
	stubDependencies(t, nil, nil)
	stubConflicts(t, []ArtifactConflict{{Package: "down", Conflicts: DependencyAlternative{Name: "peer", Constraint: &VersionConstraint{Op: "<<", Ver: "2"}}}})
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "peer", Version: "2", Arch: "amd64"},
		{Name: "down", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "down"}}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("peer", "1")}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if names(got) != "peer,down" {
		t.Fatalf("set = %s, want peer in the layer", names(got))
	}
}

// One artifact whose metadata cannot be read fails the strict read that the layer
// selection uses; the preflight's read skips it.
func TestLayerDependencyReadFailsOnAnUnreadableArtifact(t *testing.T) {
	plan := &ResolutionPlan{DownloadDir: t.TempDir(), ToInstall: []ResolvedPackage{
		{Name: "gone", Version: "1", Arch: "amd64", URL: "https://example.test/pool/gone_1_amd64.deb"},
	}}
	if _, err := readArtifactDependencies(PackageManagerAPT, plan, true); err == nil {
		t.Error("the strict read of a missing artifact must fail")
	}
	if _, err := readArtifactDependencies(PackageManagerAPT, plan, false); err != nil {
		t.Errorf("the lenient read must skip it: %v", err)
	}
	if _, err := readArtifactConflicts(PackageManagerAPT, plan, true); err == nil {
		t.Error("the strict conflict read of a missing artifact must fail")
	}
}

func conflictOf(pkg, target, op, ver string) ArtifactConflict {
	return ArtifactConflict{Package: pkg, Conflicts: DependencyAlternative{Name: target, Constraint: &VersionConstraint{Op: op, Ver: ver}}}
}

func archNames(pkgs []ResolvedPackage) string {
	var out []string
	for _, p := range pkgs {
		out = append(out, p.Name+":"+p.Arch)
	}
	return strings.Join(out, ",")
}

// An "all" package that becomes an amd64 one (or the reverse) is the same package to
// dpkg: baseline lib:all=3 is replaced by the downgrade to lib:amd64=1, so app
// (lib (>= 2) | shim) needs shim.
func TestDowngradeInstallSetTreatsAllAsReplacedByAnArchitecture(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{{Package: "app", Alternatives: []DependencyAlternative{
		{Name: "lib", Constraint: &VersionConstraint{Op: ">=", Ver: "2"}},
		{Name: "shim"},
	}}}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "lib", Version: "1", Arch: "amd64"},
		{Name: "app", Version: "1", Arch: "amd64"},
		{Name: "shim", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{
		{Type: ActionDowngrade, Package: "lib"}, {Type: ActionDowngrade, Package: "app"},
	}}
	lib := installedPkg("lib", "3")
	lib.Arch = "all"
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{lib}, "amd64")
	if err != nil || archNames(got) != "lib:amd64,app:amd64,shim:amd64" {
		t.Fatalf("set = %s, %v; want shim too", archNames(got), err)
	}
}

// Instances of a Multi-Arch: same package are at one version: the amd64 library moves
// to 3 for the downgraded app, and the installed i386 instance moves with it.
func TestDowngradeInstallSetMovesTheOtherInstancesOfAMultiArchSamePackage(t *testing.T) {
	stubDependencies(t, []ArtifactDependency{edgeVersioned("app", "lib", ">=", "3")}, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "lib", Version: "3", Arch: "amd64", MultiArch: "same"},
		{Name: "lib", Version: "3", Arch: "i386", MultiArch: "same"},
		{Name: "app", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "app"}}}
	amd64, i386 := installedPkg("lib", "2"), installedPkg("lib", "2")
	amd64.MultiArch, i386.MultiArch, i386.Arch = "same", "same", "i386"
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{amd64, i386}, "amd64")
	if err != nil || archNames(got) != "lib:amd64,lib:i386,app:amd64" {
		t.Fatalf("set = %s, %v; want both lib instances", archNames(got), err)
	}
}

// The baseline's peer 1 declares Breaks: down (<< 2). The plan downgrades down to 1 and
// upgrades peer to 2, which no longer declares it: peer has to be in the layer.
func TestDowngradeInstallSetClearsABreaksTheBaselineDeclaresAgainstTheSelection(t *testing.T) {
	stubDependencies(t, nil, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "peer", Version: "2", Arch: "amd64"},
		{Name: "down", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "down"}}}
	peer := installedPkg("peer", "1")
	peer.Conflicts = []ArtifactConflict{conflictOf("peer", "down", "<<", "2")}
	baseline := []BaselinePackage{peer, installedPkg("down", "2")}
	got, err := downgradeInstallSet(plan, report, baseline, "amd64")
	if err != nil || names(got) != "peer,down" {
		t.Fatalf("set = %s, %v; want peer in the layer", names(got), err)
	}
	// A planned peer that still declares the Breaks does not clear it.
	stubConflicts(t, []ArtifactConflict{conflictOf("peer", "down", "<<", "2")})
	got, err = downgradeInstallSet(plan, report, baseline, "amd64")
	if err != nil || names(got) != "down" {
		t.Fatalf("set = %s, %v; want down alone, peer 2 would still break it", names(got), err)
	}
}

// A versioned Breaks applies to what a package provides with a version: impl provides
// virtual-abi (= 1), and the planned impl provides (= 2), which is outside << 2.
func TestDowngradeInstallSetMatchesVersionedProvidesInBreaks(t *testing.T) {
	stubDependencies(t, nil, nil)
	stubConflicts(t, []ArtifactConflict{conflictOf("down", "virtual-abi", "<<", "2")})
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "impl", Version: "2", Arch: "amd64", ProvidesVer: []string{"virtual-abi (= 2)"}},
		{Name: "down", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "down"}}}
	impl := installedPkg("impl", "1")
	impl.ProvidedRelations = []DependencyAlternative{{Name: "virtual-abi", Constraint: &VersionConstraint{Op: "=", Ver: "1"}}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{impl}, "amd64")
	if err != nil || names(got) != "impl,down" {
		t.Fatalf("set = %s, %v; want impl in the layer", names(got), err)
	}
}

// client stays as it is, but needs lib (>= 2) | shim, and the downgrade of lib breaks
// that: shim is met from the plan though client itself has no planned version.
func TestDowngradeInstallSetMeetsTheDependencyOfAnUnchangedPackage(t *testing.T) {
	stubDependencies(t, nil, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "lib", Version: "1", Arch: "amd64"},
		{Name: "shim", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "lib"}}}
	client := installedPkg("client", "1")
	client.Requirements = []ArtifactDependency{{Package: "client", Alternatives: []DependencyAlternative{
		{Name: "lib", Constraint: &VersionConstraint{Op: ">=", Ver: "2"}}, {Name: "shim"},
	}}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("lib", "3"), client}, "amd64")
	if err != nil || names(got) != "lib,shim" {
		t.Fatalf("set = %s, %v; want shim", names(got), err)
	}
}

// Breaks: peer:i386 (<< 2) does not touch peer:amd64.
func TestDowngradeInstallSetFiltersBreaksByTheTargetArchitecture(t *testing.T) {
	stubDependencies(t, nil, nil)
	c := conflictOf("down", "peer", "<<", "2")
	c.Conflicts.Arch = "i386"
	stubConflicts(t, []ArtifactConflict{c})
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{
		{Name: "peer", Version: "3", Arch: "amd64"},
		{Name: "down", Version: "1", Arch: "amd64"},
	}}
	report := &PreflightReport{Actions: []PlannedAction{{Type: ActionDowngrade, Package: "down"}}}
	got, err := downgradeInstallSet(plan, report, []BaselinePackage{installedPkg("peer", "1")}, "amd64")
	if err != nil || names(got) != "down" {
		t.Fatalf("set = %s, %v; want down alone, the amd64 peer is not affected", names(got), err)
	}
}

func TestWithoutPackagesDropsTheLayersPackages(t *testing.T) {
	all := []ResolvedPackage{{Name: "a", Version: "1", Arch: "amd64"}, {Name: "b", Version: "2", Arch: "amd64"}, {Name: "a", Version: "1", Arch: "i386"}}
	got := withoutPackages(all, []ResolvedPackage{{Name: "a", Version: "1", Arch: "amd64"}})
	if archNames(got) != "b:amd64,a:i386" {
		t.Errorf("got %s", archNames(got))
	}
	if len(withoutPackages(all, nil)) != 3 {
		t.Error("nothing to drop must keep all")
	}
}
