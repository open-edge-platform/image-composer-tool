package sourceprovenance

import (
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

func TestReconcileCreateUsesExactIdentity(t *testing.T) {
	t.Parallel()

	final := []InstalledPackage{
		{Name: "library", Version: "1", Arch: "amd64", Installed: true},
		{Name: "library", Version: "1", Arch: "i386", Installed: true},
		{Name: "script", Version: "2", Arch: "all", Installed: true},
	}
	resolved := []ResolvedPackage{
		{Name: "library", Version: "1", Arch: "amd64", SourceName: "source", SourceVersion: "1", MappingStatus: manifest.ProvenanceStatusResolved},
		{Name: "library", Version: "1", Arch: "i386", SourceName: "source", SourceVersion: "1", MappingStatus: manifest.ProvenanceStatusResolved},
	}

	report := Reconcile(nil, final, resolved)

	classes := make(map[string]InventoryClass)
	for _, pkg := range report.Packages {
		classes[pkg.Name+":"+pkg.Arch] = pkg.Class
	}
	if classes["library:amd64"] != ResolvedAndInstalled || classes["library:i386"] != ResolvedAndInstalled {
		t.Errorf("multiarch classes = %+v, want resolved-and-installed", classes)
	}
	if classes["script:all"] != ScriptInstalled {
		t.Errorf("script class = %q, want %q", classes["script:all"], ScriptInstalled)
	}
}

func TestReconcileDoesNotBorrowProvenanceForReplacement(t *testing.T) {
	t.Parallel()

	report := Reconcile(nil,
		[]InstalledPackage{{Name: "curl", Version: "1", Arch: "amd64", Installed: true}},
		[]ResolvedPackage{{
			Name: "curl", Version: "2", Arch: "amd64", SourceName: "curl", SourceVersion: "2",
			SourceRepository: "repo-a", MappingStatus: manifest.ProvenanceStatusResolved,
		}},
	)

	if len(report.Packages) != 2 {
		t.Fatalf("packages = %+v, want installed replacement and resolved-not-installed", report.Packages)
	}
	classes := make(map[InventoryClass]Package)
	for _, pkg := range report.Packages {
		classes[pkg.Class] = pkg
	}
	if classes[ScriptInstalled].Version != "1" || classes[ScriptInstalled].RepositoryID != "" {
		t.Errorf("script replacement borrowed resolved provenance: %+v", classes[ScriptInstalled])
	}
	if classes[ResolvedNotInstalled].Version != "2" || !classes[ResolvedNotInstalled].CoverageGap {
		t.Errorf("resolved package status = %+v", classes[ResolvedNotInstalled])
	}
}

func TestReconcileReportsAmbiguousAndAbsentResolvedPackages(t *testing.T) {
	t.Parallel()

	final := []InstalledPackage{{Name: "ambiguous", Version: "1", Arch: "amd64", Installed: true}}
	resolved := []ResolvedPackage{
		{Name: "ambiguous", Version: "1", Arch: "amd64", BinaryRepository: ospackage.BinaryRepository{ID: "repo-a"}},
		{Name: "ambiguous", Version: "1", Arch: "amd64", BinaryRepository: ospackage.BinaryRepository{ID: "repo-b"}},
		{Name: "not-installed", Version: "2", Arch: "all"},
	}

	report := Reconcile(nil, final, resolved)

	var ambiguous, missing Package
	for _, pkg := range report.Packages {
		switch pkg.Name {
		case "ambiguous":
			ambiguous = pkg
		case "not-installed":
			missing = pkg
		}
	}
	if ambiguous.Class != OriginUnknown || ambiguous.MappingStatus != manifest.ProvenanceStatusContradictory {
		t.Errorf("ambiguous package = %+v, want contradictory origin", ambiguous)
	}
	if missing.Class != ResolvedNotInstalled || !missing.CoverageGap {
		t.Errorf("missing package = %+v, want resolved-not-installed gap", missing)
	}
}
