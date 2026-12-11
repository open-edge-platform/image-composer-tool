package debutils

import (
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

// providerPriorityPkgs models mesa on Ubuntu: a higher-priority repository
// ships mesa-libgallium 26.0.8 providing mesa-va-drivers, while the archive
// ships a real mesa-va-drivers 26.2.4 that needs mesa-libgallium 26.2.4.
func providerPriorityPkgs() []ospackage.PackageInfo {
	const hi, lo = "http://edge.example.com/pool/stable/m/mesa/", "http://archive.example.com/pool/main/m/mesa/"
	return []ospackage.PackageInfo{
		{Name: "mesa-libgallium", Version: "26.0.8-1ppa1", URL: hi + "mesa-libgallium_26.0.8-1ppa1_amd64.deb", Type: "deb", Provides: []string{"mesa-va-drivers"}},
		{Name: "mesa-libgallium", Version: "26.2.4-1", URL: lo + "mesa-libgallium_26.2.4-1_amd64.deb", Type: "deb"},
		{
			Name: "mesa-va-drivers", Version: "26.2.4-1", URL: lo + "mesa-va-drivers_26.2.4-1_amd64.deb", Type: "deb",
			Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (= 26.2.4-1)"},
		},
	}
}

func resolvedNameVersions(pkgs []ospackage.PackageInfo) map[string]string {
	m := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		m[p.Name] = p.Version
	}
	return m
}

func TestResolveDependenciesSelectedHigherPriorityProviderSatisfiesDep(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, consumer)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	got := resolvedNameVersions(resolved)
	if v, ok := got["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the selected mesa-libgallium provides it", v)
	}
	if got["mesa-libgallium"] != "26.0.8-1ppa1" {
		t.Errorf("mesa-libgallium = %q, want the higher-priority 26.0.8-1ppa1", got["mesa-libgallium"])
	}
}

func TestResolveDependenciesProviderOfEqualPriorityDoesNotReplaceRealPackage(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins(nil)

	all := providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, consumer)

	// The real mesa-va-drivers is still pulled in (as before), and its exact
	// mesa-libgallium requirement then conflicts with the selected 26.0.8.
	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all); err == nil {
		t.Error("real mesa-va-drivers was skipped although the provider has no higher priority")
	}
}

func TestResolveDependenciesVersionedDepIsNotSatisfiedByProvider(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers (>= 26.0)"},
	}
	all = append(all, consumer)

	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all); err == nil {
		t.Error("versioned dependency was treated as satisfied by an unversioned Provides")
	}
}

func TestResolveDependenciesProviderSatisfiesUnversionedAlternative(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | fallback"},
	}
	all = append(all, consumer)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s for an unversioned alternative the selected provider satisfies", v)
	}
}

func TestResolveDependenciesFailsWhenProviderIsReplacedByOneWithoutTheName(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// A later package needs mesa-libgallium >= 26.2, which replaces the
	// selected 26.0.8 with the archive build that does not provide
	// mesa-va-drivers in this fixture.
	all[1].Provides = nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, upgrader)

	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, upgrader}, all); err == nil {
		t.Error("resolution succeeded although nothing selected provides mesa-va-drivers any more")
	}
}

func TestResolveDependenciesIgnoresSkippedDepOfReplacedConsumer(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	desktop1 := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	// desktop 2 no longer needs mesa-va-drivers.
	desktop2 := ospackage.PackageInfo{
		Name: "desktop", Version: "2", URL: "http://archive.example.com/pool/main/d/desktop/desktop_2_amd64.deb", Type: "deb",
	}
	wantsDesktop2 := ospackage.PackageInfo{
		Name: "wants-desktop-2", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-desktop-2/wants-desktop-2_1_amd64.deb", Type: "deb",
		Requires: []string{"desktop"}, RequiresVer: []string{"desktop (>= 2)"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, desktop1, desktop2, wantsDesktop2, upgrader)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], desktop1, wantsDesktop2, upgrader}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if got := resolvedNameVersions(resolved)["desktop"]; got != "2" {
		t.Fatalf("desktop = %q, want the replacement 2", got)
	}
}

func TestResolveDependenciesAcceptsAnotherSelectedPackageForSkippedDep(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	// The real mesa-va-drivers carries no mesa-libgallium requirement here, so
	// selecting it through a versioned dependency does not conflict.
	all[2].Requires, all[2].RequiresVer = nil, nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	wantsVersioned := ospackage.PackageInfo{
		Name: "wants-va", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-va/wants-va_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers (>= 26)"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, wantsVersioned, upgrader)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, wantsVersioned, upgrader}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if _, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; !ok {
		t.Error("real mesa-va-drivers should be in the final selection")
	}
}

func TestResolveDependenciesAcceptsLaterSelectedAlternativeForSkippedDep(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | fallback"},
	}
	fallback := ospackage.PackageInfo{
		Name: "fallback", Version: "1", URL: "http://archive.example.com/pool/main/f/fallback/fallback_1_amd64.deb", Type: "deb",
	}
	wantsFallback := ospackage.PackageInfo{
		Name: "wants-fallback", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-fallback/wants-fallback_1_amd64.deb", Type: "deb",
		Requires: []string{"fallback"}, RequiresVer: []string{"fallback"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, fallback, wantsFallback, upgrader)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, wantsFallback, upgrader}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if _, ok := resolvedNameVersions(resolved)["fallback"]; !ok {
		t.Error("fallback should be in the final selection")
	}
}

func TestResolveDependenciesAcceptsVersionedAlternativeSatisfiedByProvidesVersion(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | fallback (= 2)"},
	}
	// Nothing is named "fallback"; fallback-impl provides it at version 2.
	fallbackImpl := ospackage.PackageInfo{
		Name: "fallback-impl", Version: "9", URL: "http://archive.example.com/pool/main/f/fallback-impl/fallback-impl_9_amd64.deb", Type: "deb",
		Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= 2)"},
	}
	wantsFallback := ospackage.PackageInfo{
		Name: "wants-fallback", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-fallback/wants-fallback_1_amd64.deb", Type: "deb",
		Requires: []string{"fallback"}, RequiresVer: []string{"fallback"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, fallbackImpl, wantsFallback, upgrader)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, wantsFallback, upgrader}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if _, ok := resolvedNameVersions(resolved)["fallback-impl"]; !ok {
		t.Error("fallback-impl should be in the final selection")
	}
}

func TestResolveDependenciesVersionedAlternativeIsOrderIndependent(t *testing.T) {
	for _, tt := range []struct {
		name        string
		v1First     bool
		wantInFinal []string
	}{
		{"version 1 supplier first", true, []string{"fallback-impl-1", "fallback-impl-2"}},
		{"version 2 supplier first", false, []string{"fallback-impl-2", "fallback-impl-1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() { ConfigurePins(nil) })
			ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

			all := providerPriorityPkgs()
			all[1].Provides = nil
			consumer := ospackage.PackageInfo{
				Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
				Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | fallback (= 2)"},
			}
			impl := func(n, v string) ospackage.PackageInfo {
				return ospackage.PackageInfo{
					Name: "fallback-impl-" + n, Version: "1", URL: "http://archive.example.com/pool/main/f/fallback-impl-" + n + "/fallback-impl-" + n + "_1_amd64.deb", Type: "deb",
					Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= " + v + ")"},
				}
			}
			impl1, impl2 := impl("1", "1"), impl("2", "2")
			upgrader := ospackage.PackageInfo{
				Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
				Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
			}
			all = append(all, consumer, impl1, impl2, upgrader)

			seed := []ospackage.PackageInfo{all[0], consumer}
			if tt.v1First {
				seed = append(seed, impl1, impl2)
			} else {
				seed = append(seed, impl2, impl1)
			}
			seed = append(seed, upgrader)

			if _, err := ResolveDependencies(seed, all); err != nil {
				t.Fatalf("ResolveDependencies: %v", err)
			}
		})
	}
}

func TestResolveDependenciesSeparateAlternativeTermsMayUseDifferentSuppliers(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	// Two edges share the first alternative; each is met by a different supplier.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"mesa-va-drivers"},
		RequiresVer: []string{"mesa-va-drivers | fallback (= 1)", "mesa-va-drivers | fallback (= 2)"},
	}
	impl := func(n string) ospackage.PackageInfo {
		return ospackage.PackageInfo{
			Name: "fallback-impl-" + n, Version: "1", URL: "http://archive.example.com/pool/main/f/fallback-impl-" + n + "/fallback-impl-" + n + "_1_amd64.deb", Type: "deb",
			Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= " + n + ")"},
		}
	}
	impl1, impl2 := impl("1"), impl("2")
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, impl1, impl2, upgrader)

	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, impl1, impl2, upgrader}, all); err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
}

func TestResolveDependenciesUnrelatedORTermDoesNotBlockProvider(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// "Depends: mesa-va-drivers, other | mesa-va-drivers (= 99)" with other selected.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"mesa-va-drivers", "other"},
		RequiresVer: []string{"mesa-va-drivers", "other | mesa-va-drivers (= 99)"},
	}
	other := ospackage.PackageInfo{
		Name: "other", Version: "1", URL: "http://archive.example.com/pool/main/o/other/other_1_amd64.deb", Type: "deb",
	}
	all = append(all, consumer, other)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], other, consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the selected provider satisfies the direct dependency", v)
	}
}

func TestResolveDependenciesCompactRelationRejectsIncompatibleAlternative(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	all[1].Provides = nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | fallback (=2)"},
	}
	// fallback is selected late, but only at version 1, which "(=2)" rules out.
	fallback := ospackage.PackageInfo{
		Name: "fallback", Version: "1", URL: "http://archive.example.com/pool/main/f/fallback/fallback_1_amd64.deb", Type: "deb",
	}
	wantsFallback := ospackage.PackageInfo{
		Name: "wants-fallback", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-fallback/wants-fallback_1_amd64.deb", Type: "deb",
		Requires: []string{"fallback"}, RequiresVer: []string{"fallback"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, fallback, wantsFallback, upgrader)

	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer, wantsFallback, upgrader}, all); err == nil {
		t.Error("resolution succeeded although neither alternative of the dependency is satisfied")
	}
}

func TestSplitAltNameConstraintCompactRelations(t *testing.T) {
	for _, tt := range []struct{ in, name, op, ver string }{
		{"fallback (= 2)", "fallback", "=", "2"},
		{"fallback (=2)", "fallback", "=", "2"},
		{"fallback (>=1.0)", "fallback", ">=", "1.0"},
		{"fallback (<< 3)", "fallback", "<<", "3"},
		{"fallback", "fallback", "", ""},
	} {
		name, op, ver := splitAltNameConstraint(tt.in)
		if name != tt.name || op != tt.op || ver != tt.ver {
			t.Errorf("splitAltNameConstraint(%q) = %q %q %q, want %q %q %q", tt.in, name, op, ver, tt.name, tt.op, tt.ver)
		}
	}
}

func TestResolveDependenciesSatisfiedVersionedTermDoesNotBlockProvider(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// "Depends: mesa-va-drivers, mesa-va-drivers (= 99) | other" with other selected.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"mesa-va-drivers", "mesa-va-drivers", "other"},
		RequiresVer: []string{"mesa-va-drivers", "mesa-va-drivers (= 99) | other"},
	}
	other := ospackage.PackageInfo{
		Name: "other", Version: "1", URL: "http://archive.example.com/pool/main/o/other/other_1_amd64.deb", Type: "deb",
	}
	all = append(all, consumer, other)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], other, consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the versioned term is already met by other", v)
	}
}

func TestResolveDependenciesRejectsReplacedAlternativeOfVersionedTerm(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// "Depends: mesa-va-drivers, mesa-va-drivers (= 99) | other (= 1)".
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"mesa-va-drivers", "other"},
		RequiresVer: []string{"mesa-va-drivers", "mesa-va-drivers (= 99) | other (= 1)"},
	}
	other1 := ospackage.PackageInfo{
		Name: "other", Version: "1", URL: "http://archive.example.com/pool/main/o/other/other_1_amd64.deb", Type: "deb",
	}
	other2 := ospackage.PackageInfo{
		Name: "other", Version: "2", URL: "http://archive.example.com/pool/main/o/other/other_2_amd64.deb", Type: "deb",
	}
	wantsOther2 := ospackage.PackageInfo{
		Name: "wants-other-2", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-other-2/wants-other-2_1_amd64.deb", Type: "deb",
		Requires: []string{"other"}, RequiresVer: []string{"other (>= 2)"},
	}
	all = append(all, consumer, other1, other2, wantsOther2)

	// other 1 is replaced by other 2, so the versioned term is no longer met
	// and the unversioned provider cannot stand in for "mesa-va-drivers (= 99)".
	if _, err := ResolveDependencies([]ospackage.PackageInfo{all[0], other1, consumer, wantsOther2}, all); err == nil {
		t.Error("resolution succeeded although no selected package satisfies mesa-va-drivers (= 99) | other (= 1)")
	}
}

func TestResolveDependenciesReplacedVirtualProviderIsNotReused(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	const hi, lo = "http://edge.example.com/pool/stable/", "http://archive.example.com/pool/main/"
	all := providerPriorityPkgs()
	// provider-one (edge) provides virt 1 and mesa-va-drivers; provider-two
	// (archive) provides virt 2 and replaces it when a consumer needs virt >= 2.
	one := ospackage.PackageInfo{
		Name: "provider-one", Version: "1", URL: hi + "p/provider-one/provider-one_1_amd64.deb", Type: "deb",
		Provides: []string{"virt", "mesa-va-drivers"}, ProvidesVer: []string{"virt (= 1)"},
	}
	two := ospackage.PackageInfo{
		Name: "provider-two", Version: "1", URL: lo + "p/provider-two/provider-two_1_amd64.deb", Type: "deb",
		Provides: []string{"virt"}, ProvidesVer: []string{"virt (= 2)"},
	}
	wantsVirt := ospackage.PackageInfo{
		Name: "wants-virt", Version: "1", URL: lo + "w/wants-virt/wants-virt_1_amd64.deb", Type: "deb",
		Requires: []string{"virt"}, RequiresVer: []string{"virt"},
	}
	// wants-virt-2 is reached only after provider-one has been selected, and
	// pulls in desktop once provider-one has been replaced.
	wantsVirt2 := ospackage.PackageInfo{
		Name: "wants-virt-2", Version: "1", URL: lo + "w/wants-virt-2/wants-virt-2_1_amd64.deb", Type: "deb",
		Requires: []string{"virt", "desktop"}, RequiresVer: []string{"virt (>= 2)", "desktop"},
	}
	middle := ospackage.PackageInfo{
		Name: "middle", Version: "1", URL: lo + "m/middle/middle_1_amd64.deb", Type: "deb",
		Requires: []string{"wants-virt-2"}, RequiresVer: []string{"wants-virt-2"},
	}
	desktop := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: lo + "d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, one, two, wantsVirt, wantsVirt2, middle, desktop)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{wantsVirt, middle}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	got := resolvedNameVersions(resolved)
	if _, ok := got["provider-one"]; ok {
		t.Errorf("provider-one was replaced but is still selected")
	}
	if _, ok := got["mesa-va-drivers"]; !ok {
		t.Errorf("mesa-va-drivers is not selected although its only provider was replaced")
	}
}

func TestResolveDependenciesProviderSatisfiesDepWithoutRawTerms(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// The consumer lists only Requires, with no RequiresVer.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"},
	}
	all = append(all, consumer)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the selected provider satisfies it", v)
	}
}

func TestResolveDependenciesVersionedVirtualAlternativeSelectedBeforeConsumer(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// "Depends: mesa-va-drivers, mesa-va-drivers (= 99) | fallback (= 2)" with a
	// package providing fallback (= 2) already selected.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"mesa-va-drivers"},
		RequiresVer: []string{"mesa-va-drivers", "mesa-va-drivers (= 99) | fallback (= 2)"},
	}
	fallbackImpl := ospackage.PackageInfo{
		Name: "fallback-impl", Version: "9", URL: "http://archive.example.com/pool/main/f/fallback-impl/fallback-impl_9_amd64.deb", Type: "deb",
		Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= 2)"},
	}
	all = append(all, consumer, fallbackImpl)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], fallbackImpl, consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the versioned term is already met by fallback-impl", v)
	}
}

func versionedVirtualFixture(consumerVer []string) (all, seeds []ospackage.PackageInfo, impls []ospackage.PackageInfo) {
	all = providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: consumerVer,
	}
	for _, v := range []string{"1", "2"} {
		impls = append(impls, ospackage.PackageInfo{
			Name: "fallback-impl-" + v, Version: "9", URL: "http://archive.example.com/pool/main/f/fallback-impl-" + v + "/fallback-impl-" + v + "_9_amd64.deb", Type: "deb",
			Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= " + v + ")"},
		})
	}
	all = append(all, consumer)
	all = append(all, impls...)
	return all, []ospackage.PackageInfo{all[0], consumer}, impls
}

func TestResolveDependenciesProviderSelectedThroughVirtualNameKeepsDeclaredVersion(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all, seeds, impls := versionedVirtualFixture([]string{"mesa-va-drivers", "mesa-va-drivers (= 99) | fallback (= 2)"})
	// wants-fallback is resolved first and selects fallback-impl-2 through the
	// virtual name "fallback", whose package version is 9 but declared version 2.
	wantsFallback := ospackage.PackageInfo{
		Name: "wants-fallback", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-fallback/wants-fallback_1_amd64.deb", Type: "deb",
		Requires: []string{"fallback"}, RequiresVer: []string{"fallback (= 2)"},
	}
	all = append(all, wantsFallback)
	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], wantsFallback, seeds[1]}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	got := resolvedNameVersions(resolved)
	if v, ok := got["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although fallback (= 2) is selected", v)
	}
	if _, ok := got[impls[1].Name]; !ok {
		t.Errorf("%s should be selected", impls[1].Name)
	}
}

func TestResolveDependenciesSeveralVersionedSuppliersSelectedBeforeConsumer(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	for i := 0; i < 20; i++ {
		all, seeds, impls := versionedVirtualFixture([]string{"mesa-va-drivers", "mesa-va-drivers (= 99) | fallback (= 2)"})
		resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], impls[0], impls[1], seeds[1]}, all)
		if err != nil {
			t.Fatalf("ResolveDependencies: %v", err)
		}
		if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
			t.Fatalf("run %d: pulled in lower-priority mesa-va-drivers %s although a selected package provides fallback (= 2)", i, v)
		}
	}
}

func TestResolveDependenciesReplacedSeedDoesNotSatisfyVersionedTerm(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// The edge mesa-libgallium also provides alpha, which the archive ships for real.
	all[0].Provides = append(all[0].Provides, "alpha")
	alpha := ospackage.PackageInfo{
		Name: "alpha", Version: "99", URL: "http://archive.example.com/pool/main/a/alpha/alpha_99_amd64.deb", Type: "deb",
	}
	// "Depends: alpha, alpha (= 99) | other (= 1)".
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires:    []string{"alpha"},
		RequiresVer: []string{"alpha", "alpha (= 99) | other (= 1)"},
	}
	other1 := ospackage.PackageInfo{
		Name: "other", Version: "1", URL: "http://archive.example.com/pool/main/o/other/other_1_amd64.deb", Type: "deb",
	}
	other2 := ospackage.PackageInfo{
		Name: "other", Version: "2", URL: "http://archive.example.com/pool/main/o/other/other_2_amd64.deb", Type: "deb",
	}
	wantsOther2 := ospackage.PackageInfo{
		Name: "wants-other-2", Version: "1", URL: "http://archive.example.com/pool/main/w/wants-other-2/wants-other-2_1_amd64.deb", Type: "deb",
		Requires: []string{"other"}, RequiresVer: []string{"other (>= 2)"},
	}
	all = append(all, alpha, consumer, other1, other2, wantsOther2)

	// The requested other 1 is replaced by other 2 before desktop is looked at,
	// so the versioned term is not met and the real alpha is needed.
	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], other1, wantsOther2, consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if got := resolvedNameVersions(resolved)["alpha"]; got != "99" {
		t.Errorf("alpha = %q, want the real 99 that the versioned term names", got)
	}
}

func TestResolveDependenciesReplacedSeedProviderDoesNotSatisfyAlternative(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	const lo = "http://archive.example.com/pool/main/"
	all := providerPriorityPkgs()
	// Requested provider-1 provides fallback (= 2) but is replaced by provider-2,
	// which does not, before desktop's "primary | fallback (= 2)" is looked at.
	provider1 := ospackage.PackageInfo{
		Name: "provider", Version: "1", URL: lo + "p/provider/provider_1_amd64.deb", Type: "deb",
		Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= 2)"},
	}
	provider2 := ospackage.PackageInfo{
		Name: "provider", Version: "2", URL: lo + "p/provider/provider_2_amd64.deb", Type: "deb",
	}
	wantsProvider2 := ospackage.PackageInfo{
		Name: "wants-provider-2", Version: "1", URL: lo + "w/wants-provider-2/wants-provider-2_1_amd64.deb", Type: "deb",
		Requires: []string{"provider"}, RequiresVer: []string{"provider (>= 2)"},
	}
	primary := ospackage.PackageInfo{
		Name: "primary", Version: "1", URL: lo + "p/primary/primary_1_amd64.deb", Type: "deb",
	}
	desktop := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: lo + "d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"primary"}, RequiresVer: []string{"primary | fallback (= 2)"},
	}
	all = append(all, provider1, provider2, wantsProvider2, primary, desktop)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{provider1, wantsProvider2, desktop}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if _, ok := resolvedNameVersions(resolved)["primary"]; !ok {
		t.Error("primary should be selected: the replaced provider no longer supplies fallback (= 2)")
	}
}

func TestResolveDependenciesReplacementIsRecordedUnderItsRealName(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	const hi, lo = "http://edge.example.com/pool/stable/", "http://archive.example.com/pool/main/"
	all := providerPriorityPkgs()
	// provider 1 (edge) provides virt 1 and mesa-va-drivers; provider 2 (archive)
	// provides virt 2 and replaces it when a consumer needs virt >= 2.
	provider1 := ospackage.PackageInfo{
		Name: "provider", Version: "1", URL: hi + "p/provider/provider_1_amd64.deb", Type: "deb",
		Provides: []string{"virt", "mesa-va-drivers"}, ProvidesVer: []string{"virt (= 1)"},
	}
	provider2 := ospackage.PackageInfo{
		Name: "provider", Version: "2", URL: lo + "p/provider/provider_2_amd64.deb", Type: "deb",
		Provides: []string{"virt"}, ProvidesVer: []string{"virt (= 2)"},
	}
	wantsVirt := ospackage.PackageInfo{
		Name: "wants-virt", Version: "1", URL: lo + "w/wants-virt/wants-virt_1_amd64.deb", Type: "deb",
		Requires: []string{"virt"}, RequiresVer: []string{"virt"},
	}
	// After virt is replaced by provider 2, the same consumer names "provider".
	wantsBoth := ospackage.PackageInfo{
		Name: "wants-both", Version: "1", URL: lo + "w/wants-both/wants-both_1_amd64.deb", Type: "deb",
		Requires: []string{"virt", "provider", "desktop"}, RequiresVer: []string{"virt (>= 2)", "provider", "desktop"},
	}
	middle := ospackage.PackageInfo{
		Name: "middle", Version: "1", URL: lo + "m/middle/middle_1_amd64.deb", Type: "deb",
		Requires: []string{"wants-both"}, RequiresVer: []string{"wants-both"},
	}
	desktop := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: lo + "d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, provider1, provider2, wantsVirt, wantsBoth, middle, desktop)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{wantsVirt, middle}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	got := resolvedNameVersions(resolved)
	if got["provider"] != "2" {
		t.Errorf("provider = %q, want the replacement 2", got["provider"])
	}
	if _, ok := got["mesa-va-drivers"]; !ok {
		t.Error("mesa-va-drivers should be selected: provider 1 was replaced and no longer provides it")
	}
}

func TestResolveDependenciesReplacementKeepsAliasesItStillSupplies(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	const hi, lo = "http://edge.example.com/pool/stable/", "http://archive.example.com/pool/main/"
	all := providerPriorityPkgs()
	// provider 1 (edge) provides virt, other-virt and mesa-va-drivers; provider 2
	// (archive) provides virt 2 and other-virt, and replaces provider 1 when a
	// consumer needs virt >= 2. other-virt is still supplied after the swap.
	provider1 := ospackage.PackageInfo{
		Name: "provider", Version: "1", URL: hi + "p/provider/provider_1_amd64.deb", Type: "deb",
		Provides: []string{"virt", "other-virt", "mesa-va-drivers"}, ProvidesVer: []string{"virt (= 1)"},
	}
	provider2 := ospackage.PackageInfo{
		Name: "provider", Version: "2", URL: lo + "p/provider/provider_2_amd64.deb", Type: "deb",
		Provides: []string{"virt", "other-virt"}, ProvidesVer: []string{"virt (= 2)"},
	}
	wantsOtherVirt := ospackage.PackageInfo{
		Name: "wants-other-virt", Version: "1", URL: lo + "w/wants-other-virt/wants-other-virt_1_amd64.deb", Type: "deb",
		Requires: []string{"virt", "other-virt"}, RequiresVer: []string{"virt", "other-virt"},
	}
	// Revisits other-virt after provider 2 has replaced provider 1.
	wantsBoth := ospackage.PackageInfo{
		Name: "wants-both", Version: "1", URL: lo + "w/wants-both/wants-both_1_amd64.deb", Type: "deb",
		Requires: []string{"virt", "other-virt", "desktop"}, RequiresVer: []string{"virt (>= 2)", "other-virt", "desktop"},
	}
	middle := ospackage.PackageInfo{
		Name: "middle", Version: "1", URL: lo + "m/middle/middle_1_amd64.deb", Type: "deb",
		Requires: []string{"wants-both"}, RequiresVer: []string{"wants-both"},
	}
	desktop := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: lo + "d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, provider1, provider2, wantsOtherVirt, wantsBoth, middle, desktop)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{wantsOtherVirt, middle}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	got := resolvedNameVersions(resolved)
	if got["provider"] != "2" {
		t.Errorf("provider = %q, want the replacement 2", got["provider"])
	}
	if _, ok := got["mesa-va-drivers"]; !ok {
		t.Error("mesa-va-drivers should be selected: provider 1 was replaced and no longer provides it")
	}
}

func TestResolveDependenciesRepeatedNameInLaterAlternativeAddsNoConstraint(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// "Depends: mesa-va-drivers | mesa-va-drivers (= 99)": the first alternative is unversioned.
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers | mesa-va-drivers (= 99)"},
	}
	all = append(all, consumer)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("pulled in lower-priority mesa-va-drivers %s although the unversioned first alternative is provided", v)
	}
}

func TestResolveDependenciesProviderSatisfiesDepWhoseRealPackageIsBlocked(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{
		{Packages: []string{"mesa-va-drivers"}, Origin: "archive.example.com", Priority: -1},
		{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001},
	})

	all := providerPriorityPkgs()
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	all = append(all, consumer)

	resolved, err := ResolveDependencies([]ospackage.PackageInfo{all[0], consumer}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if v, ok := resolvedNameVersions(resolved)["mesa-va-drivers"]; ok {
		t.Errorf("installed mesa-va-drivers %s although a pin forbids it and the selected provider satisfies the dependency", v)
	}
}

func orSkipFixture() (all []ospackage.PackageInfo, primary, client, impl1, impl2 ospackage.PackageInfo) {
	const lo = "http://archive.example.com/pool/main/"
	primary = ospackage.PackageInfo{Name: "primary", Version: "1", URL: lo + "p/primary/primary_1_amd64.deb", Type: "deb"}
	client = ospackage.PackageInfo{
		Name: "client", Version: "1", URL: lo + "c/client/client_1_amd64.deb", Type: "deb",
		Requires: []string{"primary"}, RequiresVer: []string{"primary | fallback"},
	}
	impl1 = ospackage.PackageInfo{
		Name: "fallback-impl", Version: "1", URL: lo + "f/fallback-impl/fallback-impl_1_amd64.deb", Type: "deb",
		Provides: []string{"fallback"},
	}
	// impl2 no longer provides fallback.
	impl2 = ospackage.PackageInfo{Name: "fallback-impl", Version: "2", URL: lo + "f/fallback-impl/fallback-impl_2_amd64.deb", Type: "deb"}
	return []ospackage.PackageInfo{primary, client, impl1, impl2}, primary, client, impl1, impl2
}

func TestResolveDependenciesFailsWhenAlternativeThatSkippedAnEdgeIsReplaced(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins(nil)

	all, _, client, impl1, _ := orSkipFixture()
	upgrader := ospackage.PackageInfo{
		Name: "needs-impl-2", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-impl-2/needs-impl-2_1_amd64.deb", Type: "deb",
		Requires: []string{"fallback-impl"}, RequiresVer: []string{"fallback-impl (>= 2)"},
	}
	all = append(all, upgrader)

	// client's "primary | fallback" is skipped because fallback-impl 1 is
	// selected; fallback-impl 2 then replaces it and provides nothing.
	if _, err := ResolveDependencies([]ospackage.PackageInfo{impl1, client, upgrader}, all); err == nil {
		t.Error("resolution succeeded although neither primary nor fallback is in the final selection")
	}
}

func TestResolveDependenciesAcceptsSkippedEdgeWhileAlternativeRemains(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins(nil)

	all, _, client, impl1, _ := orSkipFixture()
	resolved, err := ResolveDependencies([]ospackage.PackageInfo{impl1, client}, all)
	if err != nil {
		t.Fatalf("ResolveDependencies: %v", err)
	}
	if _, ok := resolvedNameVersions(resolved)["primary"]; ok {
		t.Error("primary should not be selected: fallback-impl already provides fallback")
	}
}

func TestResolveDependenciesAlternativeLookupIsOrderIndependentAcrossSuppliers(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins(nil)

	all, _, _, _, _ := orSkipFixture()
	all = all[:1] // primary only
	consumer := ospackage.PackageInfo{
		Name: "client", Version: "1", URL: "http://archive.example.com/pool/main/c/client/client_1_amd64.deb", Type: "deb",
		Requires: []string{"primary"}, RequiresVer: []string{"primary | fallback (= 2)"},
	}
	var impls []ospackage.PackageInfo
	for _, v := range []string{"1", "2"} {
		impls = append(impls, ospackage.PackageInfo{
			Name: "fallback-impl-" + v, Version: "9", URL: "http://archive.example.com/pool/main/f/fallback-impl-" + v + "/fallback-impl-" + v + "_9_amd64.deb", Type: "deb",
			Provides: []string{"fallback"}, ProvidesVer: []string{"fallback (= " + v + ")"},
		})
	}
	all = append(all, consumer, impls[0], impls[1])

	for i := 0; i < 30; i++ {
		resolved, err := ResolveDependencies([]ospackage.PackageInfo{impls[0], impls[1], consumer}, all)
		if err != nil {
			t.Fatalf("ResolveDependencies: %v", err)
		}
		if _, ok := resolvedNameVersions(resolved)["primary"]; ok {
			t.Fatalf("run %d: primary was pulled in although a selected package provides fallback (= 2)", i)
		}
	}
}

func TestResolveDependenciesReplacedPackageStillQueuedIsDropped(t *testing.T) {
	t.Cleanup(func() { ConfigurePins(nil) })
	ConfigurePins([]Pin{{Packages: []string{"*"}, Origin: "edge.example.com", Priority: 1001}})

	all := providerPriorityPkgs()
	// The archive mesa-libgallium does not provide mesa-va-drivers here.
	all[1].Provides = nil
	consumer := ospackage.PackageInfo{
		Name: "desktop", Version: "1", URL: "http://archive.example.com/pool/main/d/desktop/desktop_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-va-drivers"}, RequiresVer: []string{"mesa-va-drivers"},
	}
	upgrader := ospackage.PackageInfo{
		Name: "needs-new-mesa", Version: "1", URL: "http://archive.example.com/pool/main/n/needs-new-mesa/needs-new-mesa_1_amd64.deb", Type: "deb",
		Requires: []string{"mesa-libgallium"}, RequiresVer: []string{"mesa-libgallium (>= 26.2)"},
	}
	all = append(all, consumer, upgrader)

	// The edge mesa-libgallium is a seed that is still queued when the upgrader
	// replaces it, so the stale copy must not be selected afterwards.
	resolved, err := ResolveDependencies([]ospackage.PackageInfo{consumer, upgrader, all[0]}, all)
	if err == nil {
		t.Errorf("resolution succeeded with mesa-libgallium %s although the replacement no longer provides mesa-va-drivers",
			resolvedNameVersions(resolved)["mesa-libgallium"])
	}
}
