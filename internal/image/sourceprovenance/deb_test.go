package sourceprovenance

import (
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
)

func TestEnrichDebPackagesUsesExactRepository(t *testing.T) {
	t.Parallel()

	const binaryURL = "https://binary.example.test"
	const sourceURL = "https://source.example.test"
	repos := []config.PackageRepository{
		{ID: "mirror", URL: binaryURL, Codename: "stable", Component: "main",
			SourceProvenance: &config.SourceProvenanceConfig{Enabled: true}},
		{ID: "mirror", URL: binaryURL, Codename: "updates", Component: "main contrib",
			SourceProvenance: &config.SourceProvenanceConfig{Enabled: true, URL: sourceURL, Codename: "snapshot", Component: "archive"}},
	}
	selected := ospackage.BinaryRepository{ID: "mirror", URL: binaryURL, Suite: "updates", Component: "contrib"}
	packages := []ospackage.PackageInfo{
		{SourceName: "tools", SourceVersion: "1", BinaryRepository: selected},
		{SourceName: "tools", SourceVersion: "2", BinaryRepository: selected},
		{SourceName: "tools", SourceVersion: "1", BinaryRepository: ospackage.BinaryRepository{
			ID: "provider", URL: binaryURL, Suite: "updates", Component: "contrib",
		}},
	}
	loads := 0

	EnrichDebPackagesWithLoader(repos, packages, func(source config.SourceProvenanceConfig) SourceLookup {
		loads++
		if source.URL != sourceURL || source.Codename != "snapshot" || source.Component != "archive" {
			t.Fatalf("loaded unselected source repository: %+v", source)
		}
		return SourceLookup{Result: &debutils.SourceRepositoryResult{
			Release: []byte("release"), SigningKeyFingerprint: strings.Repeat("a", 40),
			IndexMetadata: debutils.SourceIndexMetadata{SHA256: strings.Repeat("b", 64)},
			Packages: []debutils.SourcePackageMetadata{{Name: "tools", Version: "1", Artifacts: []debutils.SourceArtifactMetadata{{
				Filename: "tools.dsc", URL: sourceURL + "/tools.dsc", Size: 42, SHA256: strings.Repeat("c", 64),
			}}}},
		}}
	})

	if loads != 1 || packages[0].SourceEvidence == nil || packages[0].SourceMappingStatus != manifest.ProvenanceStatusResolved {
		t.Fatalf("lookup count = %d, selected record = %+v; want one verified lookup", loads, packages[0])
	}
	if packages[1].SourceMappingStatus != manifest.ProvenanceStatusSourceVersionMissing || packages[1].SourceEvidence != nil {
		t.Errorf("unexpected evidence for missing version: %+v", packages[1])
	}
	if packages[2].SourceMappingStatus != manifest.ProvenanceStatusDisabled || packages[2].SourceEvidence != nil {
		t.Errorf("unexpected evidence for unmatched provider repository: %+v", packages[2])
	}
}

func TestEnrichDebPackagesSharesVerifiedRepositoryContext(t *testing.T) {
	t.Parallel()

	selected := ospackage.BinaryRepository{ID: "mirror", URL: "https://binary.example.test", Suite: "stable", Component: "main"}
	packages := []ospackage.PackageInfo{
		{SourceName: "tools", SourceVersion: "1", BinaryRepository: selected},
		{SourceName: "tools", SourceVersion: "2", BinaryRepository: selected},
	}
	repos := []config.PackageRepository{{
		ID: "mirror", URL: selected.URL, Codename: selected.Suite, Component: selected.Component,
		PKey: "https://keys.example.test/archive.asc", KeyFile: "/usr/share/keyrings/archive.gpg",
		SourceProvenance: &config.SourceProvenanceConfig{Enabled: true},
	}}
	loads := 0

	EnrichDebPackagesWithLoader(repos, packages, func(config.SourceProvenanceConfig) SourceLookup {
		loads++
		return SourceLookup{
			SigningKey: []byte("shared verified key"),
			Result: &debutils.SourceRepositoryResult{
				Release: []byte("release"), SigningKeyFingerprint: strings.Repeat("a", 40),
				IndexMetadata: debutils.SourceIndexMetadata{SHA256: strings.Repeat("b", 64)},
				Packages: []debutils.SourcePackageMetadata{
					{Name: "tools", Version: "1", Artifacts: []debutils.SourceArtifactMetadata{{Filename: "tools.dsc"}}},
					{Name: "tools", Version: "2", Artifacts: []debutils.SourceArtifactMetadata{{Filename: "tools.dsc"}}},
				},
			},
		}
	})

	if loads != 1 {
		t.Fatalf("lookup count = %d, want 1", loads)
	}
	first := packages[0].SourceEvidence
	second := packages[1].SourceEvidence
	if first == nil || second == nil || first.Repository == nil || first.Repository != second.Repository {
		t.Fatalf("verified repository context was not shared: first=%+v second=%+v", first, second)
	}
	if first.Repository.TargetKeyring != repos[0].KeyFile {
		t.Errorf("target keyring = %q, want %q", first.Repository.TargetKeyring, repos[0].KeyFile)
	}
}

func TestEnrichDebPackagesReusesDistributionKeyring(t *testing.T) {
	t.Parallel()

	effective := config.SourceProvenanceConfig{PKey: "/usr/share/keyrings/distribution-archive.gpg"}
	repository := config.PackageRepository{PKey: effective.PKey}

	if got := sourceTargetKeyring(effective, repository); got != effective.PKey {
		t.Errorf("sourceTargetKeyring = %q, want %q", got, effective.PKey)
	}
}

func TestEnrichDebPackagesDoesNotReuseKeyringForSourceOverride(t *testing.T) {
	t.Parallel()

	selected := ospackage.BinaryRepository{ID: "mirror", URL: "https://binary.example.test", Suite: "stable", Component: "main"}
	packages := []ospackage.PackageInfo{{SourceName: "tools", SourceVersion: "1", BinaryRepository: selected}}
	repos := []config.PackageRepository{{
		ID: "mirror", URL: selected.URL, Codename: selected.Suite, Component: selected.Component,
		PKey: "https://keys.example.test/binary.asc", KeyFile: "/usr/share/keyrings/binary.gpg",
		SourceProvenance: &config.SourceProvenanceConfig{
			Enabled: true, URL: "https://source.example.test", PKey: "https://keys.example.test/source.asc",
		},
	}}

	EnrichDebPackagesWithLoader(repos, packages, func(config.SourceProvenanceConfig) SourceLookup {
		return SourceLookup{
			SigningKey: []byte("source key"),
			Result: &debutils.SourceRepositoryResult{
				Release: []byte("release"), SigningKeyFingerprint: strings.Repeat("a", 40),
				IndexMetadata: debutils.SourceIndexMetadata{SHA256: strings.Repeat("b", 64)},
				Packages: []debutils.SourcePackageMetadata{{
					Name: "tools", Version: "1", Artifacts: []debutils.SourceArtifactMetadata{{Filename: "tools.dsc"}},
				}},
			},
		}
	})

	evidence := packages[0].SourceEvidence
	if evidence == nil || evidence.Repository == nil {
		t.Fatalf("verified source evidence missing: %+v", packages[0])
	}
	if evidence.Repository.TargetKeyring != "" {
		t.Errorf("target keyring = %q, want source-specific key staging", evidence.Repository.TargetKeyring)
	}
}

func TestSelectedSourceRepositoryRejectsDuplicateExactMatch(t *testing.T) {
	t.Parallel()

	repos := []config.PackageRepository{
		{ID: "mirror", URL: "https://binary.example.test", Codename: "stable", Component: "main"},
		{ID: "mirror", URL: "https://binary.example.test", Codename: "stable", Component: "main"},
	}

	_, status := SelectedSourceRepository(repos, ospackage.BinaryRepository{
		ID: "mirror", URL: "https://binary.example.test", Suite: "stable", Component: "main",
	})

	if status != manifest.ProvenanceStatusContradictory {
		t.Errorf("status = %q, want contradictory", status)
	}
}

func TestEnrichDebPackagesDisabledMakesNoLookup(t *testing.T) {
	t.Parallel()

	selected := ospackage.BinaryRepository{
		ID: "user-stable", URL: "https://binary.example.test", Suite: "stable", Component: "main",
	}
	packages := []ospackage.PackageInfo{{
		SourceName: "tools", SourceVersion: "1", BinaryRepository: selected,
	}}
	repos := []config.PackageRepository{{
		Codename: "stable", URL: selected.URL, Component: "main",
	}}
	loads := 0

	EnrichDebPackagesWithLoader(repos, packages, func(config.SourceProvenanceConfig) SourceLookup {
		loads++
		return SourceLookup{}
	})

	if loads != 0 {
		t.Errorf("source lookup count = %d, want 0", loads)
	}
	if packages[0].SourceMappingStatus != manifest.ProvenanceStatusDisabled {
		t.Errorf("source mapping status = %q, want disabled", packages[0].SourceMappingStatus)
	}
}
