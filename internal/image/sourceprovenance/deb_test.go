package sourceprovenance

import (
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
)

func TestEnrichDebPackagesUsesBuiltInBinding(t *testing.T) {
	t.Parallel()

	binding := config.SourceProvenanceRepositoryBinding{
		BinaryRepositoryID: "provider-noble",
		SourceProvenance: config.SourceProvenanceConfig{
			Enabled: true, URL: "https://sources.example.test/ubuntu", Codename: "noble", Component: "main",
			PKey: "https://sources.example.test/key.gpg",
		},
	}
	packages := []ospackage.PackageInfo{{
		Name: "tool", Version: "1", SourceName: "tool-src", SourceVersion: "1",
		BinaryRepository: ospackage.BinaryRepository{ID: "provider-noble", URL: "http://binary.example.test", Suite: "noble", Component: "main"},
	}}
	loads := 0

	EnrichDebPackagesWithLoader(nil, []config.SourceProvenanceRepositoryBinding{binding}, packages,
		func(effective config.SourceProvenanceConfig) SourceLookup {
			loads++
			if effective.URL != binding.SourceProvenance.URL || effective.Codename != "noble" {
				t.Fatalf("source binding = %+v", effective)
			}
			return SourceLookup{Result: &debutils.SourceRepositoryResult{
				Release: []byte("signed release"), SigningKeyFingerprint: "fingerprint",
				IndexMetadata: debutils.SourceIndexMetadata{SHA256: "index"},
				Packages: []debutils.SourcePackageMetadata{{Name: "tool-src", Version: "1", Artifacts: []debutils.SourceArtifactMetadata{{
					Filename: "tool-src.dsc", URL: "https://sources.example.test/tool-src.dsc", Size: 1, SHA256: "digest",
				}}}},
			}}
		})

	if loads != 1 {
		t.Fatalf("source lookup count = %d, want 1", loads)
	}
	if packages[0].SourceMappingStatus != manifest.ProvenanceStatusResolved || packages[0].SourceEvidence == nil {
		t.Fatalf("package evidence = %+v", packages[0])
	}
	if packages[0].BinaryRepository.ID != "provider-noble" {
		t.Errorf("binary repository ID = %q, want provider-noble", packages[0].BinaryRepository.ID)
	}
}

func TestSelectedSourceRepositoryRejectsDuplicateBinding(t *testing.T) {
	t.Parallel()

	repos := []config.PackageRepository{{
		ID: "mirror", URL: "https://binary.example.test", Codename: "stable", Component: "main",
		SourceProvenance: &config.SourceProvenanceConfig{Enabled: true},
	}}
	bindings := []config.SourceProvenanceRepositoryBinding{{
		BinaryRepositoryID: "mirror", SourceProvenance: config.SourceProvenanceConfig{Enabled: true},
	}}

	_, status := SelectedSourceRepository(repos, bindings, ospackage.BinaryRepository{
		ID: "mirror", URL: "https://binary.example.test", Suite: "stable", Component: "main",
	})
	if status != manifest.ProvenanceStatusContradictory {
		t.Errorf("status = %q, want contradictory", status)
	}
}
