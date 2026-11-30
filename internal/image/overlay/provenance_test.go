package overlay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

func verifiedSourceFixture() *ospackage.SourceEvidence {
	digest := strings.Repeat("a", 64)
	return &ospackage.SourceEvidence{
		RepositoryID: "repo-a", ReleaseDigest: digest, IndexDigest: digest,
		SigningKeyFingerprint: strings.Repeat("b", 40),
		Artifacts:             []ospackage.SourceArtifact{{Filename: "test.dsc", URL: "https://example.test/test.dsc", Size: 42, SHA256: digest}},
	}
}

func TestStageOverlayProvenanceArtifacts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	template := &config.ImageTemplate{
		Image:  config.ImageInfo{Name: "edge", Version: "1.0"},
		Target: config.TargetInfo{OS: "ubuntu", Dist: "24.04", Arch: "amd64", ImageType: "raw"},
		SourceProvenanceRepositories: []config.SourceProvenanceRepositoryBinding{{
			BinaryRepositoryID: "provider-noble",
			SourceProvenance:   config.SourceProvenanceConfig{Enabled: true},
		}},
	}
	report := &FinalInventoryReport{Packages: []ReconciledPackage{{
		Name: "gstreamer1.0-tools", Version: "1.28.2", Arch: "amd64",
		SourceName: "gstreamer1.0", SourceVersion: "1.28.2", RepositoryID: "repo-a",
		Class:         ReconciliationResolvedAndInstalled,
		MappingStatus: manifest.ProvenanceStatusResolved, SourceEvidence: verifiedSourceFixture(),
	}, {
		Name: "unverified", Version: "1", Arch: "amd64", SourceName: "unverified", SourceVersion: "1",
		BinaryRepositoryID: "provider-noble", BinaryRepositorySuite: "noble", BinaryRepositoryComponent: "main",
		Class: ReconciliationResolvedAndInstalled, MappingStatus: manifest.ProvenanceStatusVerificationFailed,
	}}}

	artifacts, err := stageOverlayProvenanceArtifacts(template, &BaselineInfo{OS: "ubuntu", Arch: "amd64"}, root, report)
	if err != nil {
		t.Fatalf("stageOverlayProvenanceArtifacts: %v", err)
	}
	embeddedPath := filepath.Join(root, "usr", "share", "sbom", provenanceEmbeddedFilename)
	data, err := os.ReadFile(embeddedPath)
	if err != nil {
		t.Fatalf("read embedded provenance: %v", err)
	}
	var embedded manifest.ProvenanceManifest
	if err := json.Unmarshal(data, &embedded); err != nil {
		t.Fatalf("decode embedded provenance: %v", err)
	}
	if embedded.ImageSHA256 != "" {
		t.Errorf("embedded provenance contains image digest %q", embedded.ImageSHA256)
	}
	if embedded.BinaryPackages[1].BinaryRepositoryID != "provider-noble" || embedded.BinaryPackages[1].BinaryRepositorySuite != "noble" {
		t.Errorf("unverified binary lost selected repository: %+v", embedded.BinaryPackages[1])
	}
	if len(embedded.BinaryPackages) != 2 || embedded.BinaryPackages[0].SourceName != "gstreamer1.0" ||
		embedded.BinaryPackages[0].MappingStatus != manifest.ProvenanceStatusResolved ||
		embedded.BinaryPackages[1].MappingStatus != manifest.ProvenanceStatusVerificationFailed {
		t.Errorf("unexpected embedded binary records: %+v", embedded.BinaryPackages)
	}
	if len(embedded.SourcePackages) != 1 || embedded.SourcePackages[0].ArtifactRetrieval != manifest.ProvenanceArtifactNotRequested {
		t.Fatalf("unexpected source records: %+v", embedded.SourcePackages)
	}
	source := embedded.SourcePackages[0]
	if evidence := verifiedSourceFixture(); source.SigningKeyFingerprint != evidence.SigningKeyFingerprint ||
		len(source.Artifacts) != 1 || source.Artifacts[0] != manifest.ProvenanceArtifact(evidence.Artifacts[0]) {
		t.Errorf("verified source evidence was not preserved: %+v", source)
	}
	if artifacts.embeddedPath == "" || artifacts.buildSidePath == "" {
		t.Errorf("missing staged provenance paths: %+v", artifacts)
	}

	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2", Arch: "amd64", Type: "deb"}}}
	spdxArtifacts, err := stageOverlaySBOMArtifacts(template, &BaselineInfo{PackageType: "deb"}, root, plan, nil)
	if err != nil {
		t.Fatalf("stageOverlaySBOMArtifacts after provenance: %v", err)
	}
	if filepath.Base(spdxArtifacts.completePath) == provenanceEmbeddedFilename {
		t.Fatalf("SPDX complete document collided with canonical provenance filename")
	}
	if data, err := os.ReadFile(embeddedPath); err != nil {
		t.Fatalf("read canonical provenance after SPDX staging: %v", err)
	} else {
		var check manifest.ProvenanceManifest
		if err := json.Unmarshal(data, &check); err != nil || check.SchemaVersion != manifest.ProvenanceManifestSchema {
			t.Fatalf("canonical provenance overwritten by SPDX: err=%v schema=%q", err, check.SchemaVersion)
		}
	}
}

func TestFinalizeOverlayProvenance(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	buildSide := filepath.Join(dir, "build-provenance.json")
	finalSide := filepath.Join(dir, "edge-1.0.provenance.json")
	provenance := manifest.NewProvenanceManifest(manifest.ProvenanceTarget{ImageName: "edge", ImageVersion: "1.0"}, "full-inventory", nil, nil)
	if err := manifest.WriteProvenanceManifest(buildSide, provenance); err != nil {
		t.Fatalf("write build-side source: %v", err)
	}

	digest := strings.Repeat("b", 64)
	if err := finalizeOverlayProvenance(buildSide, finalSide, digest); err != nil {
		t.Fatalf("finalizeOverlayProvenance: %v", err)
	}
	data, err := os.ReadFile(finalSide)
	if err != nil {
		t.Fatalf("read final provenance: %v", err)
	}
	var finalManifest manifest.ProvenanceManifest
	if err := json.Unmarshal(data, &finalManifest); err != nil {
		t.Fatalf("decode final provenance: %v", err)
	}
	if finalManifest.ImageSHA256 != digest {
		t.Errorf("final provenance digest = %q, want %q", finalManifest.ImageSHA256, digest)
	}
}
