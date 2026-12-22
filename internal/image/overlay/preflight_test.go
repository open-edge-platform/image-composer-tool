package overlay

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// installedDeb is a small helper for building a Slice A baseline entry.
func installedDeb(name, version string) BaselinePackage {
	return BaselinePackage{Name: name, Version: version, Arch: "amd64", Installed: true}
}

func TestAllowDowngradePreservesSafetyGates(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"grub-efi-amd64", "linux-image-7.3-intel"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			report := EvaluatePreflight(PreflightInput{Family: PackageManagerAPT,
				Baseline: []BaselinePackage{installedDeb(name, "2")},
				Resolved: []ResolvedPackage{{Name: name, Version: "1", Arch: "amd64"}},
				Policy:   config.OverlayPolicy{AllowUpgrade: true, AllowDowngrade: true}})
			if !report.Blocked {
				t.Fatalf("downgrade opt-in bypassed protection for %s", name)
			}
		})
	}
	consumer := installedDeb("consumer", "1")
	consumer.Requirements = parseDebDependsField("consumer", "library (>= 2)")
	report := EvaluatePreflight(PreflightInput{Family: PackageManagerAPT, NativeArch: "amd64",
		Baseline: []BaselinePackage{consumer, installedDeb("library", "2")},
		Resolved: []ResolvedPackage{{Name: "library", Version: "1", Arch: "amd64"}},
		Policy:   config.OverlayPolicy{AllowUpgrade: true, AllowDowngrade: true, AllowPackageRemoval: true}})
	if !report.Blocked || report.Downgrades != 1 {
		t.Fatalf("broken retained dependency must block approved downgrade: %+v", report)
	}
}

// TestEvaluatePreflight_PolicyPaths is the table-driven core: each row drives one
// classified action through the policy gate and asserts whether it is blocked,
// the action class, and the rule cited on a block.
func TestEvaluatePreflight_PolicyPaths(t *testing.T) {
	tests := []struct {
		name       string
		family     PackageManager
		baseline   []BaselinePackage
		resolved   []ResolvedPackage
		simulated  []PlannedAction
		policy     config.OverlayPolicy
		wantAction ActionType
		wantBlock  bool
		wantRule   string
	}{
		{
			name:       "pure add is always allowed",
			baseline:   []BaselinePackage{installedDeb("libc6", "2.34")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}},
			wantAction: ActionAdd,
			wantBlock:  false,
		},
		{
			name:       "upgrade blocked when allowUpgrade is false (additive-only default)",
			baseline:   []BaselinePackage{installedDeb("curl", "7.0")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}},
			wantAction: ActionUpgrade,
			wantBlock:  true,
			wantRule:   ruleAllowUpgrade,
		},
		{
			name:       "upgrade allowed when allowUpgrade is true",
			baseline:   []BaselinePackage{installedDeb("curl", "7.0")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}},
			policy:     config.OverlayPolicy{AllowUpgrade: true},
			wantAction: ActionUpgrade,
			wantBlock:  false,
		},
		{
			name:       "same version yields no action",
			baseline:   []BaselinePackage{installedDeb("curl", "8.0")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}},
			wantAction: "", // no action emitted
			wantBlock:  false,
		},
		{
			name:       "downgrade blocked when allowDowngrade is false",
			baseline:   []BaselinePackage{installedDeb("curl", "8.0")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "7.0", Arch: "amd64"}},
			policy:     config.OverlayPolicy{AllowDowngrade: false},
			wantAction: ActionDowngrade,
			wantBlock:  true,
			wantRule:   ruleAllowDowngrade,
		},
		{
			name:       "downgrade allowed when allowDowngrade is true",
			baseline:   []BaselinePackage{installedDeb("curl", "8.0")},
			resolved:   []ResolvedPackage{{Name: "curl", Version: "7.0", Arch: "amd64"}},
			policy:     config.OverlayPolicy{AllowDowngrade: true},
			wantAction: ActionDowngrade,
			wantBlock:  false,
		},
		{
			name:       "removal blocked when allowPackageRemoval is false",
			baseline:   []BaselinePackage{installedDeb("oldpkg", "1.0")},
			simulated:  []PlannedAction{{Type: ActionRemove, Package: "oldpkg"}},
			policy:     config.OverlayPolicy{AllowPackageRemoval: false},
			wantAction: ActionRemove,
			wantBlock:  true,
			wantRule:   ruleAllowRemoval,
		},
		{
			name:       "removal allowed when allowPackageRemoval is true",
			baseline:   []BaselinePackage{installedDeb("oldpkg", "1.0")},
			simulated:  []PlannedAction{{Type: ActionRemove, Package: "oldpkg"}},
			policy:     config.OverlayPolicy{AllowPackageRemoval: true},
			wantAction: ActionRemove,
			wantBlock:  false,
		},
		{
			name:       "conflict blocked under fail policy",
			simulated:  []PlannedAction{{Type: ActionConflict, Package: "foo", ConflictWith: "bar"}},
			policy:     config.OverlayPolicy{ConflictPolicy: config.OverlayConflictPolicyFail},
			wantAction: ActionConflict,
			wantBlock:  true,
			wantRule:   ruleConflictPolicyFail,
		},
		{
			name:       "conflict blocked under defaulted (empty) policy",
			simulated:  []PlannedAction{{Type: ActionConflict, Package: "foo"}},
			policy:     config.OverlayPolicy{}, // empty conflictPolicy defaults to fail
			wantAction: ActionConflict,
			wantBlock:  true,
			wantRule:   ruleConflictPolicyFail,
		},
		{
			name:       "conflict allowed under allow-explicit policy",
			simulated:  []PlannedAction{{Type: ActionConflict, Package: "foo"}},
			policy:     config.OverlayPolicy{ConflictPolicy: config.OverlayConflictPolicyAllowExplicit},
			wantAction: ActionConflict,
			wantBlock:  false,
		},
		{
			name:       "simulate-sourced conflict allowed under explicit policy with versions reported",
			baseline:   []BaselinePackage{installedDeb("foo", "1.0")},
			simulated:  []PlannedAction{{Type: ActionConflict, Package: "foo", RequestedVersion: "2.0", ConflictWith: "bar"}},
			policy:     config.OverlayPolicy{ConflictPolicy: config.OverlayConflictPolicyAllowExplicit},
			wantAction: ActionConflict,
			wantBlock:  false,
		},
		{
			name:       "bootloader upgrade blocked even when versions bump cleanly",
			baseline:   []BaselinePackage{installedDeb("grub-efi-amd64", "2.06")},
			resolved:   []ResolvedPackage{{Name: "grub-efi-amd64", Version: "2.12", Arch: "amd64"}},
			policy:     config.OverlayPolicy{AllowDowngrade: true, AllowPackageRemoval: true},
			wantAction: ActionUpgrade,
			wantBlock:  true,
			wantRule:   ruleBootloaderImmutable,
		},
		{
			name:       "bootloader removal blocked even when allowPackageRemoval is true",
			baseline:   []BaselinePackage{installedDeb("shim-signed", "1.0")},
			simulated:  []PlannedAction{{Type: ActionRemove, Package: "shim-signed"}},
			policy:     config.OverlayPolicy{AllowPackageRemoval: true},
			wantAction: ActionRemove,
			wantBlock:  true,
			wantRule:   ruleBootloaderImmutable,
		},
		{
			name:       "bootloader add is allowed (additive, does not replace)",
			resolved:   []ResolvedPackage{{Name: "grub-common", Version: "2.12", Arch: "amd64"}},
			policy:     config.OverlayPolicy{},
			wantAction: ActionAdd,
			wantBlock:  false,
		},
		{
			// Purpose of this case is the rpm version comparator (2.36-1 < 2.38-1),
			// so allow upgrades to isolate classification from the additive-only gate.
			name:       "rpm upgrade classified with rpm comparator",
			family:     PackageManagerDNF,
			baseline:   []BaselinePackage{{Name: "glibc", Version: "2.36-1", Arch: "x86_64", Installed: true}},
			resolved:   []ResolvedPackage{{Name: "glibc", Version: "2.38-1", Arch: "x86_64"}},
			policy:     config.OverlayPolicy{AllowUpgrade: true},
			wantAction: ActionUpgrade,
			wantBlock:  false,
		},
		{
			name:       "rpm downgrade classified and blocked",
			family:     PackageManagerDNF,
			baseline:   []BaselinePackage{{Name: "glibc", Version: "2.38-1", Arch: "x86_64", Installed: true}},
			resolved:   []ResolvedPackage{{Name: "glibc", Version: "2.36-1", Arch: "x86_64"}},
			policy:     config.OverlayPolicy{},
			wantAction: ActionDowngrade,
			wantBlock:  true,
			wantRule:   ruleAllowDowngrade,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			family := tt.family
			if family == "" {
				family = PackageManagerAPT
			}
			report := EvaluatePreflight(PreflightInput{
				Family:           family,
				Baseline:         tt.baseline,
				Resolved:         tt.resolved,
				SimulatedActions: tt.simulated,
				Policy:           tt.policy,
			})

			if report.Blocked != tt.wantBlock {
				t.Fatalf("Blocked = %v, want %v (actions=%+v violations=%+v)",
					report.Blocked, tt.wantBlock, report.Actions, report.Violations)
			}

			if tt.wantAction == "" {
				if len(report.Actions) != 0 {
					t.Fatalf("expected no action, got %+v", report.Actions)
				}
				return
			}

			if len(report.Actions) != 1 {
				t.Fatalf("expected exactly one action, got %+v", report.Actions)
			}
			if report.Actions[0].Type != tt.wantAction {
				t.Errorf("action type = %s, want %s", report.Actions[0].Type, tt.wantAction)
			}

			if tt.wantBlock {
				if len(report.Violations) != 1 {
					t.Fatalf("expected one violation, got %+v", report.Violations)
				}
				if report.Violations[0].Rule != tt.wantRule {
					t.Errorf("rule = %s, want %s", report.Violations[0].Rule, tt.wantRule)
				}
			} else if len(report.Violations) != 0 {
				t.Errorf("expected no violations, got %+v", report.Violations)
			}
		})
	}
}

// TestEvaluatePreflight_Counts confirms the per-class counters add up across a
// mixed plan and that ordering is deterministic. The policy is permissive
// (allowPackageRemoval + allowDowngrade + allowUpgrade, conflictPolicy allow-explicit),
// so the declared "foo" conflict against a present baseline package IS reclassified
// into an explicit removal — yielding two removes (the simulated "oldpkg" plus the
// reclassified "foo") and zero conflicts. (The gated-vs-blocked conflict behavior is
// covered by TestEvaluatePreflight_ConflictDrivenRemoval.)
func TestEvaluatePreflight_Counts(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("curl", "7.0"),   // -> upgrade
			installedDeb("wget", "2.0"),   // -> downgrade
			installedDeb("zlib", "1.0"),   // unchanged in resolved -> no action
			installedDeb("oldpkg", "1.0"), // -> remove (via simulate)
		},
		Resolved: []ResolvedPackage{
			{Name: "curl", Version: "8.0", Arch: "amd64"},
			{Name: "wget", Version: "1.0", Arch: "amd64"},
			{Name: "zlib", Version: "1.0", Arch: "amd64"},
			{Name: "vim", Version: "9.0", Arch: "amd64"}, // -> add
		},
		SimulatedActions: []PlannedAction{
			{Type: ActionRemove, Package: "oldpkg"},
			{Type: ActionConflict, Package: "foo", ConflictWith: "bar"},
		},
		Policy: config.OverlayPolicy{AllowPackageRemoval: true, AllowDowngrade: true, AllowUpgrade: true, ConflictPolicy: config.OverlayConflictPolicyAllowExplicit},
	})

	// allowPackageRemoval reclassifies the "foo" conflict (a present baseline
	// package) into an explicit removal, so there are two removes and no conflicts.
	if report.Adds != 1 || report.Upgrades != 1 || report.Downgrades != 1 || report.Removes != 2 || report.Conflicts != 0 {
		t.Errorf("counts add=%d up=%d down=%d rm=%d conflict=%d, want add/up/down=1, rm=2, conflict=0",
			report.Adds, report.Upgrades, report.Downgrades, report.Removes, report.Conflicts)
	}
	if report.Blocked {
		t.Errorf("expected not blocked under permissive policy, violations=%+v", report.Violations)
	}
	// The reclassified conflict is surfaced to install as an explicit removal.
	if !contains(report.ToRemove, "foo") {
		t.Errorf("expected the reclassified conflict 'foo' in ToRemove, got %v", report.ToRemove)
	}

	// Actions are sorted by type, then package: add < downgrade < remove < upgrade
	// (no conflicts remain after reclassification).
	wantOrder := []struct {
		typ ActionType
		pkg string
	}{
		{ActionAdd, "vim"},
		{ActionDowngrade, "wget"},
		{ActionRemove, "foo"},
		{ActionRemove, "oldpkg"},
		{ActionUpgrade, "curl"},
	}
	if len(report.Actions) != len(wantOrder) {
		t.Fatalf("got %d actions, want %d: %+v", len(report.Actions), len(wantOrder), report.Actions)
	}
	for i, w := range wantOrder {
		if report.Actions[i].Type != w.typ || report.Actions[i].Package != w.pkg {
			t.Errorf("action[%d] = %s/%s, want %s/%s", i, report.Actions[i].Type, report.Actions[i].Package, w.typ, w.pkg)
		}
	}
}

// TestEvaluatePreflight_CoAddedVirtualConflictNotRemoved covers the removal-enabled
// path for a co-added virtual conflict. classifyConflicts reports such a conflict
// against the REAL provider (exim4), which is in the to-install set, so even with
// allowPackageRemoval the reclassification guard must leave it a blocking conflict
// rather than turn it into a no-op removal that lets both packages reach dpkg.
func TestEvaluatePreflight_CoAddedVirtualConflictNotRemoved(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Resolved: []ResolvedPackage{
			{Name: "postfix", Version: "3.8", Arch: "amd64", Provides: []string{"mail-transport-agent"}},
			{Name: "exim4", Version: "4.97", Arch: "amd64", Provides: []string{"mail-transport-agent"}},
		},
		SimulatedActions: []PlannedAction{
			{Type: ActionConflict, Package: "exim4", ConflictWith: "postfix"},
		},
		Policy: config.OverlayPolicy{PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade, AllowUpgrade: true, AllowPackageRemoval: true},
	})

	if report.Removes != 0 {
		t.Errorf("removes = %d, want 0 (co-added conflict must not become a removal): %+v", report.Removes, report.Actions)
	}
	if report.Conflicts != 1 {
		t.Errorf("conflicts = %d, want 1: %+v", report.Conflicts, report.Actions)
	}
	if !report.Blocked {
		t.Errorf("expected blocked (conflict left in place under the default fail policy), violations=%+v", report.Violations)
	}
}

// TestEvaluatePreflight_Deterministic confirms reordered inputs produce an
// identical report.
func TestEvaluatePreflight_Deterministic(t *testing.T) {
	baseline := []BaselinePackage{installedDeb("a", "1.0"), installedDeb("b", "1.0")}
	run := func(resolved []ResolvedPackage) *PreflightReport {
		return EvaluatePreflight(PreflightInput{
			Family:   PackageManagerAPT,
			Baseline: baseline,
			Resolved: resolved,
			Policy:   config.OverlayPolicy{},
		})
	}
	a := run([]ResolvedPackage{{Name: "a", Version: "2.0"}, {Name: "c", Version: "1.0"}})
	b := run([]ResolvedPackage{{Name: "c", Version: "1.0"}, {Name: "a", Version: "2.0"}})
	if !reflect.DeepEqual(a, b) {
		t.Errorf("reports differ for reordered inputs:\n a=%+v\n b=%+v", a, b)
	}
}

// TestPreflight_BlockedErrorIsActionable confirms the orchestrator returns the
// report plus an error naming the offending package, both versions, and the rule.
func TestPreflight_BlockedErrorIsActionable(t *testing.T) {
	info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT}
	baseline := []BaselinePackage{installedDeb("curl", "8.0")}
	plan := &ResolutionPlan{
		// A downgrade reaching ToInstall (the set actually installed) must block.
		ToInstall: []ResolvedPackage{{Name: "curl", Version: "7.0", Arch: "amd64"}},
	}

	report, err := Preflight(info, baseline, plan, &config.OverlayPolicy{})
	if err == nil {
		t.Fatal("expected preflight to be blocked")
	}
	if report == nil || !report.Blocked {
		t.Fatalf("expected a blocked report, got %+v", report)
	}
	for _, want := range []string{"curl", "8.0", "7.0", ruleAllowDowngrade, "downgrade"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

// TestPreflight_AllowedReturnsNoError confirms a clean additive plan passes.
func TestPreflight_AllowedReturnsNoError(t *testing.T) {
	info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT}
	baseline := []BaselinePackage{installedDeb("libc6", "2.34")}
	plan := &ResolutionPlan{
		// libc6 is in the closure but already present, so it is NOT in ToInstall;
		// only the genuinely-added curl reaches the preflight gate.
		ToInstall: []ResolvedPackage{
			{Name: "curl", Version: "8.0", Arch: "amd64"},
		},
	}
	report, err := Preflight(info, baseline, plan, &config.OverlayPolicy{})
	if err != nil {
		t.Fatalf("unexpected preflight error: %v", err)
	}
	if report.Blocked || report.Adds != 1 {
		t.Errorf("expected one clean add, got %+v", report)
	}
}

// TestPreflight_SimulateAidContributesActions confirms the simulate seam feeds
// remove/conflict actions into the policy gate, and that a simulate failure is
// non-fatal (two-slice model still drives the decision).
func TestPreflight_SimulateAidContributesActions(t *testing.T) {
	info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT}
	baseline := []BaselinePackage{installedDeb("oldpkg", "1.0")}
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}}}

	orig := simulateOverlayInstall
	defer func() { simulateOverlayInstall = orig }()

	t.Run("simulate-reported removal is gated", func(t *testing.T) {
		simulateOverlayInstall = func(*BaselineInfo, []BaselinePackage, *ResolutionPlan) ([]PlannedAction, error) {
			return []PlannedAction{{Type: ActionRemove, Package: "oldpkg"}}, nil
		}
		report, err := Preflight(info, baseline, plan, &config.OverlayPolicy{})
		if err == nil || !report.Blocked {
			t.Fatalf("expected removal to block, err=%v report=%+v", err, report)
		}
		if report.Violations[0].Rule != ruleAllowRemoval {
			t.Errorf("rule = %s, want %s", report.Violations[0].Rule, ruleAllowRemoval)
		}
		// The remove action carries the baseline version backfilled from Slice A.
		if report.Violations[0].Action.CurrentVersion != "1.0" {
			t.Errorf("current version = %q, want 1.0 (backfilled)", report.Violations[0].Action.CurrentVersion)
		}
	})

	t.Run("simulate failure is non-fatal", func(t *testing.T) {
		simulateOverlayInstall = func(*BaselineInfo, []BaselinePackage, *ResolutionPlan) ([]PlannedAction, error) {
			return nil, errors.New("simulate unavailable")
		}
		report, err := Preflight(info, baseline, plan, &config.OverlayPolicy{})
		if err != nil {
			t.Fatalf("simulate failure must not fail preflight: %v", err)
		}
		if report.Blocked || report.Adds != 1 {
			t.Errorf("expected clean add via two-slice model, got %+v", report)
		}
	})
}

// TestEvaluatePreflight_SimulatedEmptyPackageDropped guards that simulator
// output with a blank or whitespace-padded package name cannot slip into the
// report: empty names are dropped, and a padded name is trimmed so baseline
// backfill still resolves.
func TestEvaluatePreflight_SimulatedEmptyPackageDropped(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("oldpkg", "1.0")},
		SimulatedActions: []PlannedAction{
			{Type: ActionRemove, Package: ""},           // blank -> dropped
			{Type: ActionRemove, Package: "   "},        // whitespace-only -> dropped
			{Type: ActionRemove, Package: "  oldpkg  "}, // trimmed -> backfilled
		},
		Policy: config.OverlayPolicy{AllowPackageRemoval: true},
	})

	if report.Removes != 1 {
		t.Fatalf("removes = %d, want 1 (empty names dropped); actions=%+v", report.Removes, report.Actions)
	}
	if got := report.Actions[0].Package; got != "oldpkg" {
		t.Errorf("package = %q, want %q (trimmed)", got, "oldpkg")
	}
	if got := report.Actions[0].CurrentVersion; got != "1.0" {
		t.Errorf("current version = %q, want 1.0 (backfilled after trim)", got)
	}
}

func TestIsBootloaderPackage(t *testing.T) {
	bootloader := []string{"grub", "grub2", "grub-efi-amd64", "grub2-efi-x64-modules", "shim", "shim-signed", "systemd-boot", "efibootmgr", "GRUB2"}
	for _, n := range bootloader {
		if !isBootloaderPackage(n) {
			t.Errorf("isBootloaderPackage(%q) = false, want true", n)
		}
	}
	// Packages that merely share a prefix's letters must NOT be flagged:
	// systemd-bootchart is a boot profiler, grubbish/shimmer are not bootloaders.
	for _, n := range []string{"curl", "libc6", "vim", "", "graphite2", "systemd-bootchart", "shimmer"} {
		if isBootloaderPackage(n) {
			t.Errorf("isBootloaderPackage(%q) = true, want false", n)
		}
	}
	// grubby (rpm GRUB tool) is explicitly listed and must be caught.
	if !isBootloaderPackage("grubby") {
		t.Error("isBootloaderPackage(grubby) = false, want true")
	}
}

// TestEvaluatePreflight_BootChartNotBlocked guards the systemd-bootchart false
// positive: a clean upgrade of a non-bootloader package that shares a bootloader
// prefix must pass.
func TestEvaluatePreflight_BootChartNotBlocked(t *testing.T) {
	// This case isolates the bootloader-prefix false positive, so allow upgrades:
	// the assertion is that systemd-bootchart is not misclassified as a bootloader
	// package, not that upgrades are permitted by default (they are not).
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("systemd-bootchart", "233")},
		Resolved: []ResolvedPackage{{Name: "systemd-bootchart", Version: "234", Arch: "amd64"}},
		Policy:   config.OverlayPolicy{AllowUpgrade: true},
	})
	if report.Blocked {
		t.Errorf("systemd-bootchart upgrade wrongly blocked: %+v", report.Violations)
	}
	if report.Upgrades != 1 {
		t.Errorf("expected one upgrade, got %+v", report.Actions)
	}
}

func TestIsKernelImagePackage(t *testing.T) {
	// Bootable kernel images that must be treated as immutable.
	kernels := []string{
		"linux-image-generic", "linux-image-6.8.0-40-generic", "linux-image-unsigned",
		"kernel", "kernel-5.14.0-427", "kernel-core", "kernel-image",
	}
	for _, n := range kernels {
		if !isKernelImagePackage(n) {
			t.Errorf("isKernelImagePackage(%q) = false, want true", n)
		}
	}
	// Userspace kernel-adjacent packages that carry no boot entry and MUST stay
	// upgradable — including the two the WW28.1 template upgrades.
	for _, n := range []string{
		"linux-libc-dev", "linux-tools-common", "linux-tools-6.8.0-40",
		"kernel-headers", "kernel-devel", "kernel-tools", "kernelshark",
		"curl", "vim", "",
	} {
		if isKernelImagePackage(n) {
			t.Errorf("isKernelImagePackage(%q) = true, want false", n)
		}
	}
}

// TestEvaluatePreflight_KernelUpgradeBlocked confirms an in-place kernel-image
// upgrade is blocked even under an allowUpgrade policy (boot regeneration cannot
// rewrite the bootloader menu for a changed kernel), while a brand-new kernel
// installed alongside the existing one is permitted.
func TestEvaluatePreflight_KernelUpgradeBlocked(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("linux-image-generic", "6.8.0-40")},
		Resolved: []ResolvedPackage{{Name: "linux-image-generic", Version: "6.8.0-50", Arch: "amd64"}},
		Policy:   config.OverlayPolicy{AllowUpgrade: true},
	})
	if !report.Blocked {
		t.Fatalf("kernel upgrade should be blocked even with AllowUpgrade, got %+v", report.Actions)
	}
	if len(report.Violations) != 1 || report.Violations[0].Rule != ruleKernelImmutable {
		t.Errorf("expected kernel-immutable violation, got %+v", report.Violations)
	}

	// A new kernel added alongside (absent from the baseline) is an add, allowed.
	addReport := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
		Resolved: []ResolvedPackage{{Name: "linux-image-6.8.0-50-generic", Version: "6.8.0-50", Arch: "amd64"}},
		Policy:   config.OverlayPolicy{AllowUpgrade: true},
	})
	if addReport.Blocked {
		t.Errorf("adding a new kernel alongside should be allowed, got %+v", addReport.Violations)
	}
}

// TestEvaluatePreflight_KernelAdjacentUpgradeAllowed confirms the userspace
// kernel packages the WW28.1 overlay upgrades (linux-libc-dev, linux-tools-common)
// are NOT caught by the kernel-immutable gate.
func TestEvaluatePreflight_KernelAdjacentUpgradeAllowed(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-libc-dev", "6.8.0-124.124"),
			installedDeb("linux-tools-common", "6.8.0-124.124"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-libc-dev", Version: "6.8.0-134.134", Arch: "amd64"},
			{Name: "linux-tools-common", Version: "6.8.0-134.134", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{AllowUpgrade: true},
	})
	if report.Blocked {
		t.Errorf("kernel-adjacent userspace upgrades wrongly blocked: %+v", report.Violations)
	}
	if report.Upgrades != 2 {
		t.Errorf("expected 2 upgrades, got %+v", report.Actions)
	}
}

// TestIsKernelFamilyPackage confirms the broader kernel-family matcher used by a
// kernel replacement catches the whole family (image + meta + modules + headers,
// deb and rpm) while still excluding userspace kernel-adjacent packages.
func TestIsKernelFamilyPackage(t *testing.T) {
	family := []string{
		"linux-image-generic", "linux-image-6.8.0-40-generic",
		"linux-modules-6.8.0-40-generic", "linux-modules-extra-6.8.0-40-generic",
		"linux-main-modules-zfs-7.0.0-14-generic",
		"linux-headers-6.8.0-40-generic", "linux-headers-generic",
		"linux-generic", "linux-generic-hwe-24.04", "linux-oem-24.04", "linux-lowlatency",
		"kernel", "kernel-core", "kernel-modules", "kernel-modules-extra", "kernel-5.14.0-427",
	}
	for _, n := range family {
		if !isKernelFamilyPackage(n) {
			t.Errorf("isKernelFamilyPackage(%q) = false, want true", n)
		}
	}
	for _, n := range []string{
		"linux-libc-dev", "linux-tools-common", "linux-tools-6.8.0-40",
		"kernel-headers", "kernel-devel", "kernel-tools", "kernelshark",
		"linux-main-moduleshelper", "zfs-dkms", "zfsutils-linux",
		"curl", "vim", "",
	} {
		if isKernelFamilyPackage(n) {
			t.Errorf("isKernelFamilyPackage(%q) = true, want false", n)
		}
	}
}

func TestKernelReplacementMainModules(t *testing.T) {
	t.Parallel()
	oldModules := "linux-main-modules-zfs-7.0.0-14-generic"
	newModules := "linux-main-modules-zfs-7.3-intel"
	baseline := baselineVersionIndex([]BaselinePackage{
		installedDeb("linux-image-7.0.0-14-generic", "7.0.0-14"),
		installedDeb(oldModules, "7.0.0-14"),
		installedDeb(newModules, "7.3"),
		installedDeb("zfs-dkms", "2.4"),
	})
	resolved := []ResolvedPackage{{Name: "linux-image-7.3-intel", Version: "7.3"}}
	closure := append([]ResolvedPackage{{Name: newModules, Version: "7.3"}}, resolved...)
	policy := config.OverlayPolicy{ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-7.3-intel"}}

	actions := classifyKernelReplacementRemovals(PackageManagerAPT, baseline, resolved, closure, policy)

	removed := map[string]bool{}
	for _, action := range actions {
		removed[action.Package] = true
	}
	if !removed[oldModules] || !removed["linux-image-7.0.0-14-generic"] || len(removed) != 2 {
		t.Fatalf("removals = %v, want only old image and old main modules", removed)
	}
}

// TestClassifyKernelReplacementRemovals exercises the pure removal-set builder:
// it emits every baseline kernel-family package EXCEPT the replacement and
// anything the overlay is installing, and returns nothing when replaceKernel is
// unset.
func TestClassifyKernelReplacementRemovals(t *testing.T) {
	baseline := baselineVersionIndex([]BaselinePackage{
		installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
		installedDeb("linux-image-generic", "6.8.0.40"),
		installedDeb("linux-modules-6.8.0-40-generic", "6.8.0-40"),
		installedDeb("linux-headers-6.8.0-40-generic", "6.8.0-40"),
		installedDeb("linux-headers-generic", "6.8.0.40"),
		installedDeb("linux-libc-dev", "6.8.0-40"), // userspace: must stay
		installedDeb("curl", "8.0"),                // unrelated: must stay
	})

	// The overlay is installing the OEM replacement kernel and its modules; those
	// names must never appear in the removal set even though they are kernel-family.
	resolved := []ResolvedPackage{
		{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
		{Name: "linux-modules-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
	}
	policy := config.OverlayPolicy{ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-6.11.0-1004-oem"}}

	got := classifyKernelReplacementRemovals(PackageManagerAPT, baseline, resolved, nil, policy)
	gotNames := map[string]bool{}
	for _, a := range got {
		if a.Type != ActionRemove || !a.KernelReplacement || !a.ExplicitRemoval {
			t.Errorf("action %+v: want ActionRemove with KernelReplacement+ExplicitRemoval set", a)
		}
		gotNames[a.Package] = true
	}
	want := []string{
		"linux-image-6.8.0-40-generic", "linux-image-generic",
		"linux-modules-6.8.0-40-generic",
		"linux-headers-6.8.0-40-generic", "linux-headers-generic",
	}
	if len(gotNames) != len(want) {
		t.Fatalf("removal set = %v, want exactly %v", gotNames, want)
	}
	for _, n := range want {
		if !gotNames[n] {
			t.Errorf("removal set missing %q (got %v)", n, gotNames)
		}
	}
	for _, n := range []string{"linux-libc-dev", "curl", "linux-image-6.11.0-1004-oem", "linux-modules-6.11.0-1004-oem"} {
		if gotNames[n] {
			t.Errorf("removal set wrongly contains %q", n)
		}
	}

	// Unset replaceKernel yields no removals.
	if got := classifyKernelReplacementRemovals(PackageManagerAPT, baseline, resolved, nil, config.OverlayPolicy{}); got != nil {
		t.Errorf("expected nil removals when replaceKernel is unset, got %+v", got)
	}
}

// TestEvaluatePreflight_KernelReplacement is the end-to-end policy view of a full
// kernel swap: the new kernel is added, the baseline kernel family is removed and
// approved (recorded in ToRemove/ApprovedRemovals) WITHOUT allowPackageRemoval,
// and the build is not blocked.
func TestEvaluatePreflight_KernelReplacement(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("linux-image-generic", "6.8.0.40"),
			installedDeb("linux-modules-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("curl", "8.0"),
		},
		// ToInstall carries the injected replacement kernel (an add).
		Resolved: []ResolvedPackage{{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"}},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-6.11.0-1004-oem"},
			// Note: AllowPackageRemoval deliberately left false.
		},
	})

	if report.Blocked {
		t.Fatalf("kernel replacement should not be blocked, violations=%+v", report.Violations)
	}
	if report.Adds != 1 {
		t.Errorf("expected 1 add (the new kernel), got %d (%+v)", report.Adds, report.Actions)
	}
	if report.Removes != 3 {
		t.Errorf("expected 3 kernel-family removals, got %d (%+v)", report.Removes, report.Actions)
	}
	for _, n := range []string{"linux-image-6.8.0-40-generic", "linux-image-generic", "linux-modules-6.8.0-40-generic"} {
		if !contains(report.ToRemove, n) {
			t.Errorf("expected %q in ToRemove without allowPackageRemoval, got %v", n, report.ToRemove)
		}
		if !contains(report.ApprovedRemovals, n) {
			t.Errorf("expected %q in ApprovedRemovals, got %v", n, report.ApprovedRemovals)
		}
	}
	if contains(report.ToRemove, "curl") {
		t.Errorf("unrelated package wrongly queued for removal: %v", report.ToRemove)
	}
	// replaceKernel self-authorizes only its kernel-family removals; it must NOT grant
	// the install cascade blanket consent to purge collateral packages.
	if report.CollateralRemovalAuthorized {
		t.Errorf("CollateralRemovalAuthorized must stay false when allowPackageRemoval is off")
	}
}

// TestEvaluatePreflight_KernelRemoveBlockedWithoutReplaceKernel confirms a kernel
// removal is still blocked by kernel immutability when replaceKernel is NOT set,
// so the swap path does not weaken the default guard.
func TestEvaluatePreflight_KernelRemoveBlockedWithoutReplaceKernel(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family:           PackageManagerAPT,
		Baseline:         []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
		SimulatedActions: []PlannedAction{{Type: ActionRemove, Package: "linux-image-6.8.0-40-generic"}},
		Policy:           config.OverlayPolicy{AllowPackageRemoval: true}, // even with removals allowed
	})
	if !report.Blocked || len(report.Violations) != 1 || report.Violations[0].Rule != ruleKernelImmutable {
		t.Fatalf("expected kernel-immutable block without replaceKernel, got blocked=%v violations=%+v",
			report.Blocked, report.Violations)
	}
}

// TestEvaluatePreflight_KernelReplacementRejectsNonKernel confirms a replaceKernel
// whose package does not resolve to a bootable kernel image (e.g. "curl") is blocked
// and authorizes NO baseline kernel removals — so a typo can never produce an
// unbootable image.
func TestEvaluatePreflight_KernelReplacementRejectsNonKernel(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("linux-image-generic", "6.8.0.40"),
		},
		Resolved: []ResolvedPackage{{Name: "curl", Version: "8.0", Arch: "amd64"}}, // not a kernel image
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "curl"},
		},
	})
	if !report.Blocked {
		t.Fatalf("replaceKernel naming a non-kernel package must be blocked, got %+v", report.Actions)
	}
	found := false
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelInvalid {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a %q violation, got %+v", ruleReplaceKernelInvalid, report.Violations)
	}
	if len(report.ToRemove) != 0 || len(report.ApprovedRemovals) != 0 {
		t.Errorf("no removals may be authorized for an invalid replacement, got ToRemove=%v ApprovedRemovals=%v",
			report.ToRemove, report.ApprovedRemovals)
	}
}

// TestEvaluatePreflight_KernelReplacementAlreadyInstalled confirms a removal-only
// swap is NOT blocked: when the named replacement kernel is already present in the
// baseline it is absent from ToInstall, yet the swap is valid because the named
// replacement is itself a bootable kernel image. The stale baseline kernel family is
// still removed while the replacement is kept.
func TestEvaluatePreflight_KernelReplacementAlreadyInstalled(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),   // old kernel -> remove
			installedDeb("linux-image-generic", "6.8.0.40"),            // old meta -> remove
			installedDeb("linux-image-6.11.0-1004-oem", "6.11.0-1004"), // replacement, already present
		},
		Resolved: nil, // already installed, so nothing to install
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-6.11.0-1004-oem"},
		},
	})
	if report.Blocked {
		t.Fatalf("a removal-only swap with an already-installed replacement must not be blocked, violations=%+v", report.Violations)
	}
	for _, n := range []string{"linux-image-6.8.0-40-generic", "linux-image-generic"} {
		if !contains(report.ToRemove, n) {
			t.Errorf("stale baseline kernel %q must still be removed, got %v", n, report.ToRemove)
		}
	}
	if contains(report.ToRemove, "linux-image-6.11.0-1004-oem") {
		t.Errorf("the already-installed replacement must be kept, not removed, got %v", report.ToRemove)
	}
}

// TestEvaluatePreflight_KernelReplacementNonKernelWithForeignKernel confirms a
// replaceKernel naming a non-kernel package (curl) is blocked even when an unrelated
// systemConfig package independently adds a bootable kernel image — the swap must be
// authorized by the NAMED replacement, not by a coincidental foreign kernel.
func TestEvaluatePreflight_KernelReplacementNonKernelWithForeignKernel(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("linux-image-generic", "6.8.0.40"),
		},
		// curl is the (mistaken) replacement; a kernel image is added independently.
		Resolved: []ResolvedPackage{
			{Name: "curl", Version: "8.0", Arch: "amd64"},
			{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "curl"},
		},
	})
	found := false
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelInvalid {
			found = true
		}
	}
	if !found {
		t.Fatalf("replaceKernel: curl must be blocked even with a foreign kernel present, got %+v", report.Violations)
	}
	if len(report.ToRemove) != 0 {
		t.Errorf("no baseline kernel removals may be authorized for an invalid replacement, got %v", report.ToRemove)
	}
}

// TestReplacementKernelImages covers the concrete-kernel resolver: a direct kernel
// image (installed or not), an rpm kernel, a kernel meta whose closure supplies an
// image, the rejection of a non-kernel replacement even with a foreign kernel, and the
// glob cases — a wildcard matched to a single concrete kernel, an over-broad wildcard
// matching several (ambiguous), and a wildcard that matches only a userspace package.
func TestReplacementKernelImages_DebVersionPin(t *testing.T) {
	t.Parallel()
	resolved := []ResolvedPackage{{Name: "linux-image-7.3-intel", Version: "261014t080608z-resolute1"}}

	got := replacementKernelImages("linux-image-7.3-intel_261014t080608z-resolute1", resolved, nil, nil, nil)

	if len(got) != 1 || got[0] != "linux-image-7.3-intel" {
		t.Fatalf("replacementKernelImages(version-pinned request) = %v, want [linux-image-7.3-intel]", got)
	}
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT, Resolved: resolved, ResolvedClosure: resolved,
		Policy: config.OverlayPolicy{
			ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-7.3-intel_261014t080608z-resolute1"},
		},
	})
	if report.Blocked {
		t.Fatalf("single pinned kernel was blocked: %+v", report.Violations)
	}
}

func TestReplacementKernelImages(t *testing.T) {
	kimg := []ResolvedPackage{{Name: "linux-image-6.11.0-1004-oem"}}
	twoKernels := []ResolvedPackage{
		{Name: "linux-image-6.11.0-1004-oem"},
		{Name: "linux-image-6.11.0-1005-oem"},
	}
	headersOnly := []ResolvedPackage{{Name: "kernel-headers"}}
	// A real meta closure commonly contains an intermediary image-alias package
	// (e.g. "linux-image-oem-24.04") ALONGSIDE the concrete image it depends on
	// (e.g. "linux-image-6.11.0-1004-oem"). Both match the "linux-image" prefix,
	// so only the concrete one must be reported — the alias must not also count
	// as a second, spurious "replacement kernel".
	metaWithAlias := []ResolvedPackage{
		{Name: "linux-image-oem-24.04"},
		{Name: "linux-image-6.11.0-1004-oem"},
	}
	// An exact request can itself name a flavor alias (e.g. "linux-image-generic")
	// rather than a meta package: it must resolve to the concrete image it depends on
	// the same way a glob/meta request does, not be treated as a distinct package.
	genericAlias := []ResolvedPackage{
		{Name: "linux-image-generic"},
		{Name: "linux-image-6.8.0-40-generic"},
	}
	baseline := baselineVersionIndex([]BaselinePackage{
		installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
	})
	// A same-flavor upgrade: the old kernel is still in the baseline (not yet removed)
	// while the new one has already been resolved. Both match "linux-image-*-oem", but
	// only the resolved one must be reported — the baseline must not be consulted
	// once resolution/closure already supplied a concrete match.
	baselineSameFlavor := baselineVersionIndex([]BaselinePackage{
		installedDeb("linux-image-6.8.0-40-oem", "6.8.0-40"),
	})
	// rpmutils.ResolveWildcardPackageConflicts canonicalizes an RPM glob match
	// down to its base package name (e.g. an artifact matching "kernel-[0-9]*"
	// resolves to the plain ResolvedPackage.Name "kernel"), so the resolved set
	// never carries the version text the glob pattern targeted.
	rpmGlobCanonical := []ResolvedPackage{{Name: "kernel"}}
	cases := []struct {
		name        string
		replacement string
		resolved    []ResolvedPackage
		closure     []ResolvedPackage
		sliceA      map[string]BaselinePackage
		want        []string
	}{
		{"direct kernel image in ToInstall", "linux-image-6.11.0-1004-oem", kimg, nil, nil, []string{"linux-image-6.11.0-1004-oem"}},
		{"direct kernel image already installed (empty ToInstall)", "linux-image-6.8.0-40-generic", nil, nil, nil, []string{"linux-image-6.8.0-40-generic"}},
		{"rpm kernel", "kernel", nil, nil, nil, []string{"kernel"}},
		{"kernel meta with image in closure", "linux-oem-24.04", nil, kimg, nil, []string{"linux-image-6.11.0-1004-oem"}},
		{"kernel meta without any image", "linux-oem-24.04", nil, nil, nil, nil},
		{"kernel meta with image-alias and concrete image both in closure", "linux-oem-24.04", nil, metaWithAlias, nil, []string{"linux-image-6.11.0-1004-oem"}},
		{"non-kernel with foreign kernel in ToInstall", "curl", kimg, nil, nil, nil},
		{"empty replacement", "", kimg, nil, nil, nil},
		{"glob matches one concrete kernel", "linux-image-*-oem", kimg, nil, nil, []string{"linux-image-6.11.0-1004-oem"}},
		{"glob matches several kernels", "linux-image-*-oem", twoKernels, nil, nil, []string{"linux-image-6.11.0-1004-oem", "linux-image-6.11.0-1005-oem"}},
		{"glob matches only userspace package", "kernel-headers*", headersOnly, nil, nil, nil},
		{"glob matches already-installed kernel via baseline", "linux-image-6.8.0-*", nil, nil, baseline, []string{"linux-image-6.8.0-40-generic"}},
		{"glob same-flavor upgrade not made ambiguous by old baseline kernel", "linux-image-*-oem", kimg, nil, baselineSameFlavor, []string{"linux-image-6.11.0-1004-oem"}},
		{"rpm glob canonicalizes to base package name", "kernel-[0-9]*", rpmGlobCanonical, nil, nil, []string{"kernel"}},
		{"invalid glob syntax matches nothing", "kernel-[", rpmGlobCanonical, nil, nil, nil},
		{"exact flavor alias resolves to its concrete dependency", "linux-image-generic", nil, genericAlias, nil, []string{"linux-image-6.8.0-40-generic"}},
		{"glob matching only a flavor alias resolves to its concrete dependency", "linux-image-[g]eneric", nil, genericAlias, nil, []string{"linux-image-6.8.0-40-generic"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := replacementKernelImages(tc.replacement, tc.resolved, tc.closure, tc.sliceA, nil)
			if len(got) != len(tc.want) {
				t.Fatalf("replacementKernelImages(%q) = %v, want %v", tc.replacement, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("replacementKernelImages(%q)[%d] = %q, want %q", tc.replacement, i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestMatchReplacementRequest_RpmCanonicalFallback covers the fallback
// matchReplacementRequest applies when direct glob matching fails: a name
// exactly equal to the glob's literal prefix (trailing "-" trimmed) is still
// accepted, since that is what RPM wildcard resolution canonicalizes a
// version-specific match down to. The fallback is exact-equality only, so it
// must not turn a glob into an over-broad match.
func TestMatchReplacementRequest_RpmCanonicalFallback(t *testing.T) {
	cases := []struct {
		name    string
		request string
		pkg     string
		want    bool
	}{
		{"canonical base name accepted", "kernel-[0-9]*", "kernel", true},
		{"direct glob match still works", "kernel-[0-9]*", "kernel-5.14.0-570.19.1.el9_6.x86_64", true},
		{"unrelated package not accepted", "kernel-[0-9]*", "kernel-headers", false},
		{"unrelated package curl not accepted", "kernel-[0-9]*", "curl", false},
		{"no-dash prefix: exact base name accepted", "kernel*", "kernel", true},
		{"non-glob request has no fallback", "kernel", "kernel-core", false},
		{"invalid glob syntax matches nothing, even the canonical fallback name", "kernel-[", "kernel", false},
		{"literal text after the wildcard disqualifies the fallback", "kernel*headers", "kernel", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := matchReplacementRequest(c.request, c.pkg); got != c.want {
				t.Errorf("matchReplacementRequest(%q, %q) = %v, want %v", c.request, c.pkg, got, c.want)
			}
		})
	}
}

// TestKernelImagesIn_FiltersImageAliasWhenConcreteImagePresent confirms an
// intermediary "linux-image-<flavor>" alias (e.g. "linux-image-oem-24.04") is
// dropped from the result when a concrete, per-build image is also present in
// the resolved sets, so a valid meta-driven swap is never reported as matching
// two "replacement kernels".
func TestKernelImagesIn_FiltersImageAliasWhenConcreteImagePresent(t *testing.T) {
	got := kernelImagesIn([]ResolvedPackage{
		{Name: "linux-image-oem-24.04"},
		{Name: "linux-image-6.11.0-1004-oem"},
	})
	want := []string{"linux-image-6.11.0-1004-oem"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kernelImagesIn = %v, want %v", got, want)
	}
}

// TestKernelImagesIn_AliasOnlyFallsBack confirms that when the ONLY
// "linux-image"-prefixed match is an alias (no concrete image present anywhere),
// it is still returned rather than filtered down to an empty, falsely-ambiguous
// result.
func TestKernelImagesIn_AliasOnlyFallsBack(t *testing.T) {
	got := kernelImagesIn([]ResolvedPackage{{Name: "linux-image-generic"}})
	want := []string{"linux-image-generic"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kernelImagesIn = %v, want %v", got, want)
	}
}

// TestIsLinuxImageMetaAlias covers the flavor-alias vs. concrete-image
// distinction kernelImagesIn relies on.
func TestIsLinuxImageMetaAlias(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"linux-image-generic", true},
		{"linux-image-oem-24.04", true},
		{"linux-image-lowlatency", true},
		{"linux-image-6.11.0-1004-oem", false},
		{"linux-image-6.8.0-40-generic", false},
		{"linux-image-unsigned-6.17.0-1017-oem", false}, // Ubuntu unsigned variant of a concrete image
		{"kernel", false},                               // no "linux-image-" prefix at all
		{"kernel-core", false},                          // rpm: no alias tier, never treated as one
		{"linux-image-", true},                          // degenerate: empty flavor, not concrete
	}
	for _, c := range cases {
		if got := isLinuxImageMetaAlias(c.name); got != c.want {
			t.Errorf("isLinuxImageMetaAlias(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestEvaluatePreflight_KernelReplacementAmbiguousGlob confirms an over-broad glob
// that resolves to several bootable kernels is blocked (ruleReplaceKernelAmbig) with
// the matched kernels surfaced, and authorizes no baseline kernel removals.
func TestEvaluatePreflight_KernelReplacementAmbiguousGlob(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("linux-image-generic", "6.8.0.40"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
			{Name: "linux-image-6.11.0-1005-oem", Version: "6.11.0-1005", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-*-oem"},
		},
	})
	found := false
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelAmbig {
			found = true
		}
	}
	if !found {
		t.Fatalf("an ambiguous glob must be blocked with ruleReplaceKernelAmbig, got %+v", report.Violations)
	}
	if len(report.ReplacementKernels) != 2 {
		t.Errorf("expected both matched kernels surfaced, got %v", report.ReplacementKernels)
	}
	if len(report.ToRemove) != 0 {
		t.Errorf("an ambiguous replacement must authorize no baseline kernel removals, got %v", report.ToRemove)
	}
}

// TestEvaluatePreflight_KernelReplacementAdditionalPackageAddsSecondKernel confirms
// that an additionalPackages entry (or any other requested package) independently
// resolving to a second bootable kernel image is blocked with ruleReplaceKernelAmbig,
// even though replaceKernel.package itself resolves to exactly one kernel.
func TestEvaluatePreflight_KernelReplacementAdditionalPackageAddsSecondKernel(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
			// Smuggled in via additionalPackages (or an unrelated systemConfig entry):
			// a second, unrelated bootable kernel image.
			{Name: "linux-image-6.12.0-1-generic", Version: "6.12.0-1", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel: &config.ReplaceKernel{
				Package:            "linux-image-6.11.0-1004-oem",
				AdditionalPackages: []string{"linux-image-6.12.0-1-generic"},
			},
		},
	})
	found := false
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelAmbig {
			found = true
		}
	}
	if !found {
		t.Fatalf("a second bootable kernel introduced alongside the replacement must be blocked with ruleReplaceKernelAmbig, got %+v", report.Violations)
	}
	if len(report.ReplacementKernels) != 1 || report.ReplacementKernels[0] != "linux-image-6.11.0-1004-oem" {
		t.Errorf("replaceKernel.package alone must still resolve to exactly its own kernel, got %v", report.ReplacementKernels)
	}
	if !report.Blocked {
		t.Errorf("a second bootable kernel introduced alongside the replacement must block the build")
	}
}

// TestEvaluatePreflight_KernelReplacementRpmCoreCompanion confirms an rpm "kernel"
// request that resolves alongside its "kernel-core" companion (same NEVRA — the
// actual bootable image the "kernel" tracking package depends on) authorizes BOTH
// packages' install/upgrade and is not misread as installing a second, independent
// kernel.
func TestEvaluatePreflight_KernelReplacementRpmCoreCompanion(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerDNF,
		Baseline: []BaselinePackage{
			{Name: "kernel", Version: "5.14.0-503.el9", Arch: "x86_64"},
			{Name: "kernel-core", Version: "5.14.0-503.el9", Arch: "x86_64"},
		},
		Resolved: []ResolvedPackage{
			{Name: "kernel", Version: "5.14.0-570.19.1.el9", Arch: "x86_64"},
			{Name: "kernel-core", Version: "5.14.0-570.19.1.el9", Arch: "x86_64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "kernel"},
		},
	})
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelAmbig || v.Rule == ruleReplaceKernelInvalid {
			t.Fatalf("kernel-core companion must not be treated as a second kernel, got violation %+v", v)
		}
	}
	if report.Blocked {
		t.Fatalf("a same-build kernel/kernel-core upgrade must not be blocked, got %+v", report.Violations)
	}
	for _, a := range report.Actions {
		if a.Package == "kernel" || a.Package == "kernel-core" {
			if !a.KernelReplacement {
				t.Errorf("action for %q must be authorized as part of the kernel replacement, got %+v", a.Package, a)
			}
		}
	}
}

// TestEvaluatePreflight_KernelReplacementSameVersionNotCompanionOnAPT confirms the
// rpm kernel/kernel-core same-version companion exemption does NOT extend to APT
// (or to any non-rpm-kernel-component name): a distinct image installed alongside
// the chosen replacement that merely happens to share its version string (e.g. two
// flavors built in the same round) is still a second, independently requested
// kernel and must be blocked with ruleReplaceKernelAmbig.
func TestEvaluatePreflight_KernelReplacementSameVersionNotCompanionOnAPT(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-oem", "6.8.0-40"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
			// A distinct, independently requested (e.g. via additionalPackages) kernel
			// image that coincidentally shares the chosen replacement's version.
			{Name: "linux-image-6.11.0-1004-generic", Version: "6.11.0-1004", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel: &config.ReplaceKernel{
				Package:            "linux-image-6.11.0-1004-oem",
				AdditionalPackages: []string{"linux-image-6.11.0-1004-generic"},
			},
		},
	})
	found := false
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelAmbig {
			found = true
		}
	}
	if !found {
		t.Fatalf("a same-version but distinct APT kernel image must still be blocked with ruleReplaceKernelAmbig, got %+v", report.Violations)
	}
	if !report.Blocked {
		t.Errorf("a second, independently requested kernel image must block the build even when its version coincides with the replacement's")
	}
}

// TestEvaluatePreflight_KernelReplacementExactAlias confirms an exact
// replaceKernel.package request naming a Debian flavor alias (e.g.
// "linux-image-generic") resolves to its concrete per-build dependency instead of
// being compared as a distinct package, so it is not falsely reported as
// installing a second bootable kernel.
func TestEvaluatePreflight_KernelReplacementExactAlias(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-39-generic", "6.8.0-39"),
			installedDeb("linux-image-generic", "6.8.0.39.38"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-generic", Version: "6.8.0.40.44", Arch: "amd64"},
			{Name: "linux-image-6.8.0-40-generic", Version: "6.8.0-40", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-generic"},
		},
	})
	for _, v := range report.Violations {
		if v.Rule == ruleReplaceKernelAmbig {
			t.Fatalf("the alias's own concrete dependency must not be treated as a second kernel, got violation %+v", v)
		}
	}
	if len(report.ReplacementKernels) != 1 || report.ReplacementKernels[0] != "linux-image-6.8.0-40-generic" {
		t.Errorf("exact alias request must resolve to its concrete image, got %v", report.ReplacementKernels)
	}
}

// TestEvaluatePreflight_KernelReplacementGlob confirms a wildcard that resolves to a
// single concrete kernel drives the swap exactly like the equivalent exact name.
func TestEvaluatePreflight_KernelReplacementGlob(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family: PackageManagerAPT,
		Baseline: []BaselinePackage{
			installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"),
			installedDeb("linux-image-generic", "6.8.0.40"),
			installedDeb("linux-modules-6.8.0-40-generic", "6.8.0-40"),
		},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-*-oem"},
		},
	})
	if report.Blocked {
		t.Fatalf("a glob resolving to one kernel must not be blocked, violations=%+v", report.Violations)
	}
	if len(report.ReplacementKernels) != 1 || report.ReplacementKernels[0] != "linux-image-6.11.0-1004-oem" {
		t.Errorf("expected the concrete resolved kernel, got %v", report.ReplacementKernels)
	}
	if len(report.ToRemove) == 0 {
		t.Errorf("the baseline kernel family should be removed for a valid swap, got none")
	}
}

// TestEvaluatePreflight_KernelReplacementRpmSameNameUpgrade confirms the rpm case
// where the installonly kernel keeps the same name across versions: the resolved
// replacement is an ActionUpgrade of `kernel`, which is permitted (not blocked by
// kernel immutability) because it is the named replacement, while the package is
// kept (upgraded in place) rather than removed.
func TestEvaluatePreflight_KernelReplacementRpmSameNameUpgrade(t *testing.T) {
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerDNF,
		Baseline: []BaselinePackage{{Name: "kernel", Version: "6.8.0-1", Arch: "x86_64", Installed: true}},
		Resolved: []ResolvedPackage{{Name: "kernel", Version: "6.18.0-1", Arch: "x86_64"}}, // same name, newer
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			ReplaceKernel:    &config.ReplaceKernel{Package: "kernel"},
		},
	})
	if report.Blocked {
		t.Fatalf("rpm same-name kernel replacement (upgrade) must not be blocked, violations=%+v", report.Violations)
	}
	if report.Upgrades != 1 {
		t.Errorf("expected the replacement kernel to be classified as an upgrade, got %+v", report.Actions)
	}
	if len(report.ToRemove) != 0 {
		t.Errorf("same-name rpm swap upgrades the kernel in place, so nothing is removed, got ToRemove=%v", report.ToRemove)
	}
}

// TestClassifyKernelReplacementRemovals_KeepsClosureMembers confirms the keep-set is
// built from the full resolved closure, so a kernel-family package the replacement
// depends on but that is already present in the baseline (absent from ToInstall) is
// NOT swept into the removal set.
func TestClassifyKernelReplacementRemovals_KeepsClosureMembers(t *testing.T) {
	baseline := baselineVersionIndex([]BaselinePackage{
		installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40"), // old kernel -> remove
		installedDeb("linux-modules-6.18-intel", "6.18"),         // dep of the new kernel, baseline-satisfied
	})
	// ToInstall carries only the new image; its modules are already present in the
	// baseline, so they appear in the closure but not in resolved.
	resolved := []ResolvedPackage{{Name: "linux-image-6.18-intel", Version: "6.18", Arch: "amd64"}}
	closure := []ResolvedPackage{
		{Name: "linux-image-6.18-intel", Version: "6.18", Arch: "amd64"},
		{Name: "linux-modules-6.18-intel", Version: "6.18", Arch: "amd64"},
	}
	policy := config.OverlayPolicy{ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-6.18-intel"}}

	got := classifyKernelReplacementRemovals(PackageManagerAPT, baseline, resolved, closure, policy)
	var names []string
	for _, a := range got {
		names = append(names, a.Package)
		if a.Package == "linux-modules-6.18-intel" {
			t.Errorf("a closure member the new kernel needs must not be removed: %+v", a)
		}
	}
	if !contains(names, "linux-image-6.8.0-40-generic") {
		t.Errorf("the old baseline kernel should still be removed, got %v", names)
	}
}

// TestEvaluatePreflight_ObsoletesRemovalGated confirms an rpm Obsoletes on a
// present baseline package is classified as a removal and blocked by the default
// AllowRemoval=false, closing the rpm -U silent-removal gap.
func TestEvaluatePreflight_ObsoletesRemovalGated(t *testing.T) {
	base := BaselinePackage{Name: "oldlib", Version: "1.0", Arch: "x86_64", Installed: true}
	in := PreflightInput{
		Family:      PackageManagerDNF,
		Baseline:    []BaselinePackage{base},
		Resolved:    []ResolvedPackage{{Name: "newlib", Version: "2.0", Arch: "x86_64"}},
		Obsoletions: []ArtifactObsoletion{{Package: "newlib", Obsoletes: DependencyAlternative{Name: "oldlib"}}},
		Policy:      config.OverlayPolicy{}, // AllowRemoval defaults false
	}
	report := EvaluatePreflight(in)
	if !report.Blocked || report.Removes != 1 {
		t.Fatalf("expected a blocked removal from the obsoletion, got removes=%d blocked=%v actions=%+v",
			report.Removes, report.Blocked, report.Actions)
	}
	if report.Violations[0].Rule != ruleAllowRemoval {
		t.Errorf("expected allowPackageRemoval violation, got %+v", report.Violations)
	}

	// Same obsoletion is permitted once removal is explicitly allowed. An
	// Obsoletes-driven removal is implicit under `rpm -U`, so it lands in
	// ApprovedRemovals (for stats + SBOM exclusion) but NOT ToRemove (the install
	// step must not explicitly re-remove what rpm -U already erases).
	in.Policy = config.OverlayPolicy{AllowPackageRemoval: true}
	permitted := EvaluatePreflight(in)
	if permitted.Blocked {
		t.Errorf("obsoletion removal should pass with AllowRemoval=true, got %+v", permitted.Violations)
	}
	if !contains(permitted.ApprovedRemovals, "oldlib") {
		t.Errorf("an approved obsoletion must be in ApprovedRemovals, got %v", permitted.ApprovedRemovals)
	}
	if contains(permitted.ToRemove, "oldlib") {
		t.Errorf("an Obsoletes-driven removal must NOT be in ToRemove (rpm -U erases it implicitly), got %v", permitted.ToRemove)
	}

	// An Obsoletes targeting a package absent from the baseline is a no-op.
	in.Policy = config.OverlayPolicy{}
	in.Obsoletions = []ArtifactObsoletion{{Package: "newlib", Obsoletes: DependencyAlternative{Name: "not-installed"}}}
	if r := EvaluatePreflight(in); r.Blocked || r.Removes != 0 {
		t.Errorf("obsoletion of an absent package must be a no-op, got %+v", r.Actions)
	}
}

// TestEvaluatePreflight_SimulatorRemovalIsExplicit confirms that a removal surfaced
// by the simulator (an ActionRemove that is neither a conflict-driven
// reclassification nor an rpm Obsoletes) is queued for EXPLICIT execution in
// ToRemove — not silently assumed to happen on its own. Only an ObsoletesDriven
// removal (which `rpm -U` erases implicitly) is excluded from ToRemove. Otherwise a
// simulator removal would appear in ApprovedRemovals (stats + SBOM report it gone)
// while the install step never removes it, leaving the package in the image.
func TestEvaluatePreflight_SimulatorRemovalIsExplicit(t *testing.T) {
	base := installedDeb("obsolete-pkg", "1.0")
	// A simulator-surfaced removal: ActionRemove with no ExplicitRemoval/ObsoletesDriven marker.
	report := EvaluatePreflight(PreflightInput{
		Family:           PackageManagerAPT,
		Baseline:         []BaselinePackage{base},
		Resolved:         []ResolvedPackage{{Name: "newpkg", Version: "1", Arch: "amd64"}},
		SimulatedActions: []PlannedAction{{Type: ActionRemove, Package: "obsolete-pkg"}},
		Policy:           config.OverlayPolicy{AllowPackageRemoval: true},
	})
	if report.Blocked {
		t.Fatalf("simulator removal should be permitted with AllowRemoval, got %+v", report.Violations)
	}
	if !contains(report.ApprovedRemovals, "obsolete-pkg") {
		t.Errorf("simulator removal must be in ApprovedRemovals, got %v", report.ApprovedRemovals)
	}
	if !contains(report.ToRemove, "obsolete-pkg") {
		t.Errorf("a simulator removal must be queued for EXPLICIT execution in ToRemove (only Obsoletes-driven removals are implicit), got %v", report.ToRemove)
	}
}

// countOccurrences returns how many times want appears in ss.
func countOccurrences(ss []string, want string) int {
	n := 0
	for _, s := range ss {
		if s == want {
			n++
		}
	}
	return n
}

// TestEvaluatePreflight_DeduplicatesRemovals confirms that when TWO installed
// artifacts declare a conflict against the SAME baseline package, the package is
// counted and listed only once — not appended repeatedly to ToRemove/ApprovedRemovals
// (which would be passed twice to dpkg --purge / rpm -e and inflate the count).
func TestEvaluatePreflight_DeduplicatesRemovals(t *testing.T) {
	base := installedDeb("initramfs-tools", "0.142")
	// Two different to-install artifacts both conflict with initramfs-tools.
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{base},
		Resolved: []ResolvedPackage{
			{Name: "dracut", Version: "060", Arch: "amd64"},
			{Name: "dracut-core", Version: "060", Arch: "amd64"},
		},
		SimulatedActions: []PlannedAction{
			{Type: ActionConflict, Package: "initramfs-tools", ConflictWith: "dracut"},
			{Type: ActionConflict, Package: "initramfs-tools", ConflictWith: "dracut-core"},
		},
		Policy: config.OverlayPolicy{AllowPackageRemoval: true},
	})
	if report.Blocked {
		t.Fatalf("duplicate conflict-driven removal should be permitted, got %+v", report.Violations)
	}
	if report.Removes != 1 {
		t.Errorf("Removes must count the package once, got %d", report.Removes)
	}
	if got := countOccurrences(report.ToRemove, "initramfs-tools"); got != 1 {
		t.Errorf("ToRemove must list initramfs-tools once, got %d (%v)", got, report.ToRemove)
	}
	if got := countOccurrences(report.ApprovedRemovals, "initramfs-tools"); got != 1 {
		t.Errorf("ApprovedRemovals must list initramfs-tools once, got %d (%v)", got, report.ApprovedRemovals)
	}
}

// TestEvaluatePreflight_ConflictDrivenRemoval confirms that with allowPackageRemoval
// a declared conflict against a present baseline package is reclassified into a
// permitted, explicit removal (surfaced in ToRemove for the install step), while
// without it the conflict is gated by conflictPolicy, and a conflict against a
// bootloader package is NEVER reclassified/removed.
func TestEvaluatePreflight_ConflictDrivenRemoval(t *testing.T) {
	// dracut Conflicts: initramfs-tools, which is present in the baseline.
	base := installedDeb("initramfs-tools", "0.142")
	simConflict := PlannedAction{Type: ActionConflict, Package: "initramfs-tools", ConflictWith: "dracut"}

	t.Run("blocked by default (conflictPolicy=fail, no allowPackageRemoval)", func(t *testing.T) {
		report := EvaluatePreflight(PreflightInput{
			Family:           PackageManagerAPT,
			Baseline:         []BaselinePackage{base},
			Resolved:         []ResolvedPackage{{Name: "dracut", Version: "060", Arch: "amd64"}},
			SimulatedActions: []PlannedAction{simConflict},
			Policy:           config.OverlayPolicy{},
		})
		if !report.Blocked {
			t.Fatal("expected the conflict to block the build by default")
		}
		if report.Conflicts != 1 || report.Removes != 0 {
			t.Errorf("expected 1 conflict and 0 removes by default, got conflict=%d rm=%d", report.Conflicts, report.Removes)
		}
		if len(report.ToRemove) != 0 {
			t.Errorf("nothing may be queued for removal when allowPackageRemoval is off, got %v", report.ToRemove)
		}
	})

	t.Run("reclassified to a permitted removal with allowPackageRemoval", func(t *testing.T) {
		report := EvaluatePreflight(PreflightInput{
			Family:           PackageManagerAPT,
			Baseline:         []BaselinePackage{base},
			Resolved:         []ResolvedPackage{{Name: "dracut", Version: "060", Arch: "amd64"}},
			SimulatedActions: []PlannedAction{simConflict},
			Policy:           config.OverlayPolicy{AllowPackageRemoval: true},
		})
		if report.Blocked {
			t.Fatalf("conflict-driven removal should be permitted, got violations=%+v", report.Violations)
		}
		if report.Conflicts != 0 || report.Removes != 1 {
			t.Errorf("expected the conflict reclassified to a removal, got conflict=%d rm=%d", report.Conflicts, report.Removes)
		}
		if !contains(report.ToRemove, "initramfs-tools") {
			t.Errorf("expected initramfs-tools queued for explicit removal, got %v", report.ToRemove)
		}
		// An explicit conflict-driven removal appears in BOTH lists: ToRemove (the
		// install step performs it) and ApprovedRemovals (the removed-from-final set).
		if !contains(report.ApprovedRemovals, "initramfs-tools") {
			t.Errorf("expected initramfs-tools in ApprovedRemovals, got %v", report.ApprovedRemovals)
		}
		// The reclassified action carries the ExplicitRemoval marker.
		var found bool
		for _, a := range report.Actions {
			if a.Package == "initramfs-tools" && a.Type == ActionRemove && a.ExplicitRemoval {
				found = true
			}
		}
		if !found {
			t.Errorf("expected an ExplicitRemoval ActionRemove for initramfs-tools, got %+v", report.Actions)
		}
	})

	t.Run("bootloader conflict is never removed even with allowPackageRemoval", func(t *testing.T) {
		report := EvaluatePreflight(PreflightInput{
			Family:           PackageManagerAPT,
			Baseline:         []BaselinePackage{installedDeb("grub-efi-amd64", "2.06")},
			Resolved:         []ResolvedPackage{{Name: "some-boot-pkg", Version: "1.0", Arch: "amd64"}},
			SimulatedActions: []PlannedAction{{Type: ActionConflict, Package: "grub-efi-amd64", ConflictWith: "some-boot-pkg"}},
			Policy:           config.OverlayPolicy{AllowPackageRemoval: true},
		})
		if !report.Blocked {
			t.Fatal("a bootloader conflict must stay blocked, not be silently removed")
		}
		if len(report.ToRemove) != 0 {
			t.Errorf("a bootloader package must never be queued for removal, got %v", report.ToRemove)
		}
		if report.Violations[0].Rule != ruleBootloaderImmutable {
			t.Errorf("expected bootloader-immutable rule, got %+v", report.Violations)
		}
	})

	t.Run("bare conflict (no ConflictWith) is not reclassified into a removal", func(t *testing.T) {
		// classifyActions emits an ActionConflict with an empty ConflictWith when a
		// version comparison fails; that uncertainty must NOT become an approved purge
		// of a package the overlay is trying to install.
		report := EvaluatePreflight(PreflightInput{
			Family:   PackageManagerAPT,
			Baseline: []BaselinePackage{installedDeb("pkg", "1.0")},
			// An uncomparable version yields a bare ActionConflict (ConflictWith empty).
			Resolved: []ResolvedPackage{{Name: "pkg", Version: "not-a-version", Arch: "amd64"}},
			Policy:   config.OverlayPolicy{AllowPackageRemoval: true},
		})
		if len(report.ToRemove) != 0 {
			t.Errorf("a bare conflict must not be reclassified into a removal, got %v", report.ToRemove)
		}
		if report.Removes != 0 {
			t.Errorf("expected 0 removes for a bare conflict, got %d", report.Removes)
		}
	})

	t.Run("conflict target that is also being installed is not removed", func(t *testing.T) {
		// If the conflict target is itself in the to-install set, removing it would
		// just be reintroduced by the install — leave it a conflict, not a removal.
		report := EvaluatePreflight(PreflightInput{
			Family:           PackageManagerAPT,
			Baseline:         []BaselinePackage{installedDeb("foo", "1.0")},
			Resolved:         []ResolvedPackage{{Name: "foo", Version: "2.0", Arch: "amd64"}},
			SimulatedActions: []PlannedAction{{Type: ActionConflict, Package: "foo", ConflictWith: "bar"}},
			Policy:           config.OverlayPolicy{AllowPackageRemoval: true, PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade},
		})
		if contains(report.ToRemove, "foo") {
			t.Errorf("a to-install target must not be queued for removal, got %v", report.ToRemove)
		}
	})
}

// TestEvaluatePreflight_VersionedObsoletesOutOfRange confirms a versioned
// Obsoletes whose constraint the baseline version does NOT fall within is not
// treated as a removal.
func TestEvaluatePreflight_VersionedObsoletesOutOfRange(t *testing.T) {
	base := BaselinePackage{Name: "oldlib", Version: "3.0", Arch: "x86_64", Installed: true}
	// Obsoletes oldlib < 2.0; baseline has 3.0, which is outside the range.
	report := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerDNF,
		Baseline: []BaselinePackage{base},
		Resolved: []ResolvedPackage{{Name: "newlib", Version: "2.0", Arch: "x86_64"}},
		Obsoletions: []ArtifactObsoletion{{
			Package:   "newlib",
			Obsoletes: DependencyAlternative{Name: "oldlib", Constraint: &VersionConstraint{Op: "<", Ver: "2.0"}},
		}},
		Policy: config.OverlayPolicy{},
	})
	if report.Blocked || report.Removes != 0 {
		t.Errorf("versioned obsoletion out of range must not remove, got %+v", report.Actions)
	}
}

func TestPreflight_NilGuards(t *testing.T) {
	if _, err := Preflight(nil, nil, &ResolutionPlan{}, nil); err == nil {
		t.Error("expected error for nil info")
	}
	if _, err := Preflight(&BaselineInfo{PackageManager: PackageManagerAPT}, nil, nil, nil); err == nil {
		t.Error("expected error for nil plan")
	}
}

// TestPreflight_ReplaceKernelRejectedOnNonGrub2 confirms replaceKernel fails fast,
// before any simulate/install work is attempted, on a baseline whose bootloader is
// not grub2 — including a UKI baseline (detectBootloader reports "uki" for a
// /boot/efi/EFI/Linux layout, distinct from "grub2"/"systemd-boot"). A kernel swap
// only ever regenerates the GRUB config, so it is unsafe/unsupported anywhere else.
func TestPreflight_ReplaceKernelRejectedOnNonGrub2(t *testing.T) {
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"}}}
	policy := &config.OverlayPolicy{
		PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
		ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-6.11.0-1004-oem"},
	}

	for _, bootloader := range []string{"uki", "systemd-boot", "unknown", ""} {
		t.Run(bootloader, func(t *testing.T) {
			info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT, Bootloader: bootloader}
			report, err := Preflight(info, nil, plan, policy)
			if err == nil {
				t.Fatalf("expected replaceKernel to be rejected on bootloader %q, got nil error", bootloader)
			}
			if !strings.Contains(err.Error(), "grub2") {
				t.Errorf("error = %v, want it to mention grub2", err)
			}
			if report != nil {
				t.Errorf("expected no report on the fail-fast path, got %+v", report)
			}
		})
	}

	// A GRUB2 baseline is unaffected.
	info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT, Bootloader: "grub2"}
	if _, err := Preflight(info, nil, plan, policy); err != nil {
		t.Errorf("replaceKernel on a grub2 baseline must not be rejected by the bootloader guard: %v", err)
	}
}

// The ISO builder does not regenerate the baseline's GRUB configuration, so replaceKernel does
// not need a GRUB2 baseline there: the squashfs stack of an installer ISO that boots through
// GRUB has no GRUB directory of its own. The package checks still run.
func TestPreflightISO_ReplaceKernelDoesNotNeedGrub2(t *testing.T) {
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "linux-image-6.11.0-1004-oem", Version: "6.11.0-1004", Arch: "amd64"}}}
	policy := &config.OverlayPolicy{
		PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
		ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-6.11.0-1004-oem"},
	}
	for _, bootloader := range []string{"unknown", "uki", "systemd-boot", ""} {
		t.Run(bootloader, func(t *testing.T) {
			info := &BaselineInfo{OS: "ubuntu", Arch: "amd64", PackageManager: PackageManagerAPT, Bootloader: bootloader}
			if _, err := PreflightISO(info, nil, plan, policy); err != nil {
				t.Errorf("PreflightISO on bootloader %q = %v, want the kernel replacement accepted", bootloader, err)
			}
			if _, err := Preflight(info, nil, plan, policy); err == nil {
				t.Errorf("Preflight on bootloader %q accepted replaceKernel, want the GRUB2 gate to stay for disk overlays", bootloader)
			}
		})
	}
	// The package checks are not skipped: a nil plan is still refused.
	if _, err := PreflightISO(&BaselineInfo{PackageManager: PackageManagerAPT}, nil, nil, policy); err == nil {
		t.Error("PreflightISO accepted a nil plan")
	}
}

func twoKernelInput(grubDefault string, additional []string) PreflightInput {
	return PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("linux-image-7.0.0-30-generic", "7.0.0-30")},
		Resolved: []ResolvedPackage{
			{Name: "linux-intel-image-7.3.4-amd64", Version: "7.3.4", Arch: "amd64"},
			{Name: "linux-intel-image-7.3.4-rt-amd64", Version: "7.3.4", Arch: "amd64"},
			{Name: "linux-intel-modules-7.3.4-amd64", Version: "7.3.4", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			GrubDefault:      grubDefault,
			ReplaceKernel: &config.ReplaceKernel{
				Package:            "linux-intel-image-7.3.4-amd64",
				AdditionalPackages: additional,
			},
		},
	}
}

func hasRule(report *PreflightReport, rule string) bool {
	for _, v := range report.Violations {
		if string(v.Rule) == rule {
			return true
		}
	}
	return false
}

// TestEvaluatePreflight_IntelKernelImagesAreBootableKernels confirms the Intel mainline
// image packages (linux-intel-image-*) are recognized as kernels, so replaceKernel can
// name one and the stock kernel family is removed.
func TestEvaluatePreflight_IntelKernelImagesAreBootableKernels(t *testing.T) {
	in := twoKernelInput("Advanced options for Ubuntu>Ubuntu, with Linux 7.3.4-amd64", []string{"linux-intel-image-7.3.4-rt-amd64"})
	in.Resolved = in.Resolved[:1]
	report := EvaluatePreflight(in)
	if hasRule(report, string(ruleReplaceKernelInvalid)) || report.Blocked {
		t.Fatalf("a linux-intel-image package must be accepted as the replacement kernel, got %+v", report.Violations)
	}
	if len(report.ReplacementKernels) != 1 || report.ReplacementKernels[0] != "linux-intel-image-7.3.4-amd64" {
		t.Errorf("ReplacementKernels = %v", report.ReplacementKernels)
	}
}

// TestEvaluatePreflight_DeclaredExtraKernelNeedsGrubDefault confirms a second kernel is
// allowed only when it is named in additionalPackages AND grubDefault is set.
func TestEvaluatePreflight_DeclaredExtraKernelNeedsGrubDefault(t *testing.T) {
	rt := []string{"linux-intel-image-7.3.4-rt-amd64"}
	if report := EvaluatePreflight(twoKernelInput("Advanced options for Ubuntu>Ubuntu, with Linux 7.3.4-amd64", rt)); report.Blocked {
		t.Fatalf("a declared extra kernel with an explicit grubDefault must be allowed, got %+v", report.Violations)
	}
	if report := EvaluatePreflight(twoKernelInput("", rt)); !hasRule(report, string(ruleReplaceKernelAmbig)) {
		t.Fatalf("without grubDefault a second kernel must still be blocked, got %+v", report.Violations)
	}
	if report := EvaluatePreflight(twoKernelInput("Advanced options for Ubuntu>Ubuntu, with Linux 7.3.4-amd64", nil)); !hasRule(report, string(ruleReplaceKernelAmbig)) {
		t.Fatalf("a second kernel that is not named in additionalPackages must still be blocked, got %+v", report.Violations)
	}
}

// TestEvaluatePreflight_GrubDefaultMustNameAnInstalledKernel: a grubDefault menu title
// that mentions none of the installed kernels would be ignored by GRUB, so the build
// fails; a title that mentions one of them, a numeric/"saved" value and an unset value
// pass.
func TestEvaluatePreflight_GrubDefaultMustNameAnInstalledKernel(t *testing.T) {
	run := func(grubDefault string) *PreflightReport {
		return EvaluatePreflight(PreflightInput{
			Family:   PackageManagerAPT,
			Baseline: []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
			Resolved: []ResolvedPackage{
				{Name: "linux-image-7.3-intel", Version: "261014", Arch: "amd64"},
				{Name: "linux-image-rt-7.3-intel", Version: "261014", Arch: "amd64"},
			},
			Policy: config.OverlayPolicy{
				PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
				AllowUpgrade:     true,
				GrubDefault:      grubDefault,
				ReplaceKernel: &config.ReplaceKernel{
					Package:            "linux-image-7.3-intel",
					AdditionalPackages: []string{"linux-image-rt-7.3-intel"},
				},
			},
		})
	}
	has := func(r *PreflightReport) bool {
		for _, v := range r.Violations {
			if v.Rule == ruleGrubDefaultNoKernel {
				return true
			}
		}
		return false
	}
	for _, ok := range []string{
		"",
		"0",
		"1>2",
		"saved",
		"Advanced options for Ubuntu>Ubuntu, with Linux 7.3-intel",
		"Advanced options for Ubuntu>Ubuntu, with Linux rt-7.3-intel",
	} {
		if r := run(ok); has(r) {
			t.Errorf("grubDefault %q must pass, got %+v", ok, r.Violations)
		}
	}
	bad := run("Advanced options for Ubuntu>Ubuntu, with Linux 7.4-intel")
	if !has(bad) {
		t.Fatalf("a grubDefault naming an uninstalled kernel must be blocked, got %+v", bad.Violations)
	}
	if !bad.Blocked {
		t.Error("the build must be blocked")
	}
}

func TestContainsKernelReleaseNeedsTheWholeRelease(t *testing.T) {
	t.Parallel()
	for title, want := range map[string]bool{
		"Ubuntu, with Linux 7.3-intel":                     true,
		"Ubuntu, with Linux 7.3-intel (recovery mode)":     true,
		"Advanced options>Ubuntu, with Linux rt-7.3-intel": false,
		"Ubuntu, with Linux 7.3-intel-rt":                  false,
		"Ubuntu, with Linux 17.3-intel":                    false,
		"Ubuntu, with Linux 7.3-intel2":                    false,
	} {
		if got := containsKernelRelease(title, "7.3-intel"); got != want {
			t.Errorf("containsKernelRelease(%q) = %v, want %v", title, got, want)
		}
	}
	// The real-time image has its own release, and its title names that one.
	if !containsKernelRelease("Ubuntu, with Linux rt-7.3-intel", "rt-7.3-intel") {
		t.Error("the real-time release was not found in its own title")
	}
	for gd, want := range map[string]bool{"0": false, "1>2": false, ">0": true, "0>": true, "saved": false, "": false, "Ubuntu": true} {
		if got := grubDefaultIsTitle(gd); got != want {
			t.Errorf("grubDefaultIsTitle(%q) = %v, want %v", gd, got, want)
		}
	}
}

// TestGrubDefaultKernelReleases_CannotJudge covers the cases that are never blocked.
func TestGrubDefaultKernelReleases_CannotJudge(t *testing.T) {
	sets := []ResolvedPackage{{Name: "linux-image-7.3-intel", Version: "1", Arch: "amd64"}}
	if got := grubDefaultKernelReleases(PackageManagerDNF, "anything", sets); got != nil {
		t.Errorf("rpm family must not be judged, got %v", got)
	}
	other := []ResolvedPackage{{Name: "some-kernel-image-6.1", Version: "1", Arch: "amd64"}}
	if got := grubDefaultKernelReleases(PackageManagerAPT, "anything", other); got != nil {
		t.Errorf("a kernel whose release cannot be read must not be judged, got %v", got)
	}
	intel := []ResolvedPackage{{Name: "linux-intel-image-7.3.4-mainline+preprod+linux+261118t103453z-amd64", Version: "1", Arch: "amd64"}}
	if got := grubDefaultKernelReleases(PackageManagerAPT, "Advanced options for Ubuntu>Ubuntu, with Linux 7.3.4-mainline+preprod+linux+261118t103453z-amd64", intel); got != nil {
		t.Errorf("the NVL-S kernel title must match its package, got %v", got)
	}
	if got := grubDefaultKernelReleases(PackageManagerAPT, "Ubuntu, with Linux 7.3.4-mainline+other", intel); len(got) != 1 {
		t.Errorf("a title for a different Intel kernel must be flagged, got %v", got)
	}
	if got := grubDefaultKernelReleases(PackageManagerAPT, "Ubuntu, with Linux 7.3-intel", []ResolvedPackage{{Name: "linux-image-unsigned-7.3-intel", Version: "1", Arch: "amd64"}}); got != nil {
		t.Errorf("an unsigned kernel package must match its release, got %v", got)
	}
}

// Replacing an installed Intel kernel removes the old Intel image and its modules,
// not only the stock linux-image family.
func TestEvaluatePreflight_IntelKernelReplacementRemovesTheOldIntelFamily(t *testing.T) {
	in := twoKernelInput("Advanced options for Ubuntu>Ubuntu, with Linux 7.3.4-amd64", nil)
	in.Baseline = []BaselinePackage{
		installedDeb("linux-intel-image-7.0.1-amd64", "7.0.1"),
		installedDeb("linux-intel-modules-7.0.1-amd64", "7.0.1"),
	}
	in.Resolved = in.Resolved[:1]
	report := EvaluatePreflight(in)
	if report.Blocked {
		t.Fatalf("blocked: %+v", report.Violations)
	}
	for _, old := range []string{"linux-intel-image-7.0.1-amd64", "linux-intel-modules-7.0.1-amd64"} {
		if !contains(report.ToRemove, old) {
			t.Errorf("%s was left in the image; ToRemove = %v", old, report.ToRemove)
		}
	}
}

// A kernel that only arrives as a meta alias has no release to look for in the title.
func TestGrubDefaultKernelReleases_IgnoresMetaAliases(t *testing.T) {
	alias := []ResolvedPackage{{Name: "linux-image-virtual", Version: "1", Arch: "amd64"}}
	title := "Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-40-generic"
	if got := grubDefaultKernelReleases(PackageManagerAPT, title, alias); got != nil {
		t.Errorf("an alias gave the release %v, so a valid title would be blocked", got)
	}
	both := append(alias, ResolvedPackage{Name: "linux-image-6.8.0-41-generic", Version: "1", Arch: "amd64"})
	if got := grubDefaultKernelReleases(PackageManagerAPT, title, both); len(got) != 1 || got[0] != "6.8.0-41-generic" {
		t.Errorf("releases = %v, want the concrete image's only", got)
	}
}

// A real-time title passes only when the real-time image is installed: with only the plain
// image, rt-7.3-intel names a release that is not there.
func TestEvaluatePreflight_GrubDefaultRealTimeTitleNeedsTheRealTimeImage(t *testing.T) {
	run := func(resolved ...ResolvedPackage) *PreflightReport {
		return EvaluatePreflight(PreflightInput{
			Family:   PackageManagerAPT,
			Baseline: []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
			Resolved: resolved,
			Policy: config.OverlayPolicy{
				PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
				AllowUpgrade:     true,
				GrubDefault:      "Advanced options for Ubuntu>Ubuntu, with Linux rt-7.3-intel",
				ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-7.3-intel"},
			},
		})
	}
	plain := ResolvedPackage{Name: "linux-image-7.3-intel", Version: "261014", Arch: "amd64"}
	if r := run(plain); !hasRule(r, string(ruleGrubDefaultNoKernel)) {
		t.Errorf("an RT title with only the plain image installed must be blocked, got %+v", r.Violations)
	}
}

// The top-level "Ubuntu" entry names no kernel release: GRUB has it whatever is installed,
// so it is not judged against the kernels.
func TestEvaluatePreflight_GrubDefaultWithoutAReleaseIsNotJudged(t *testing.T) {
	r := EvaluatePreflight(PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
		Resolved: []ResolvedPackage{{Name: "linux-image-7.3-intel", Version: "261014", Arch: "amd64"}},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			GrubDefault:      "Ubuntu",
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-7.3-intel"},
		},
	})
	if hasRule(r, string(ruleGrubDefaultNoKernel)) {
		t.Errorf("grubDefault Ubuntu was blocked: %+v", r.Violations)
	}
}

// replaceKernel.package names the meta alias; a concrete second image is declared in
// additionalPackages and grubDefault pins a kernel: the alias resolves to the primary
// image alone, and the replacement is authorized.
func TestEvaluatePreflight_MetaAliasRequestWithADeclaredExtraKernel(t *testing.T) {
	in := PreflightInput{
		Family:   PackageManagerAPT,
		Baseline: []BaselinePackage{installedDeb("linux-image-6.8.0-40-generic", "6.8.0-40")},
		Resolved: []ResolvedPackage{
			{Name: "linux-image-generic", Version: "1", Arch: "amd64"},
			{Name: "linux-image-7.3-intel", Version: "261014", Arch: "amd64"},
			{Name: "linux-image-rt-7.3-intel", Version: "261014", Arch: "amd64"},
		},
		Policy: config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			AllowUpgrade:     true,
			GrubDefault:      "Advanced options for Ubuntu>Ubuntu, with Linux 7.3-intel",
			ReplaceKernel: &config.ReplaceKernel{
				Package:            "linux-image-generic",
				AdditionalPackages: []string{"linux-image-rt-7.3-intel"},
			},
		},
	}
	r := EvaluatePreflight(in)
	if r.Blocked {
		t.Fatalf("blocked: %+v", r.Violations)
	}
	if len(r.ReplacementKernels) != 1 || r.ReplacementKernels[0] != "linux-image-7.3-intel" {
		t.Errorf("replacement kernels = %v, want the primary image", r.ReplacementKernels)
	}
	if !contains(r.ToRemove, "linux-image-6.8.0-40-generic") {
		t.Errorf("the baseline kernel was not authorized for removal: %v", r.ToRemove)
	}
	// Without the declaration, the second image makes the request ambiguous.
	in.Policy.ReplaceKernel.AdditionalPackages = nil
	if r := EvaluatePreflight(in); !r.Blocked {
		t.Error("two images without a declaration must still be refused")
	}
}
