package sourceprovenance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	utilsfile "github.com/open-edge-platform/image-composer-tool/internal/utils/file"
)

func TestFinalizeArtifactSidecarsHashesEveryOutput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	staged := filepath.Join(dir, "staged.json")
	provenance := manifest.NewProvenanceManifest(manifest.ProvenanceTarget{ImageName: "edge"}, "full-inventory", nil, nil)
	if err := manifest.WriteProvenanceManifest(staged, provenance); err != nil {
		t.Fatalf("write staged manifest: %v", err)
	}
	raw := filepath.Join(dir, "edge-1.0.raw")
	compressed := filepath.Join(dir, "edge-1.0.raw.gz")
	converted := filepath.Join(dir, "edge-1.0.vhdx")
	if err := os.WriteFile(raw, []byte("raw bytes"), 0o644); err != nil {
		t.Fatalf("write raw artifact: %v", err)
	}
	if err := os.WriteFile(compressed, []byte("gzip bytes"), 0o644); err != nil {
		t.Fatalf("write compressed artifact: %v", err)
	}
	if err := os.WriteFile(converted, []byte("vhdx bytes"), 0o644); err != nil {
		t.Fatalf("write converted artifact: %v", err)
	}

	sidecars, err := FinalizeArtifactSidecars(staged, raw, []string{raw, compressed, converted})
	if err != nil {
		t.Fatalf("FinalizeArtifactSidecars: %v", err)
	}
	if len(sidecars) != 3 {
		t.Fatalf("sidecars = %v, want 3", sidecars)
	}
	for _, artifact := range []string{raw, compressed, converted} {
		data, err := os.ReadFile(artifact + ".provenance.json")
		if err != nil {
			t.Fatalf("read sidecar for %s: %v", artifact, err)
		}
		var finalized manifest.ProvenanceManifest
		if err := json.Unmarshal(data, &finalized); err != nil {
			t.Fatalf("decode sidecar for %s: %v", artifact, err)
		}
		digest, err := utilsfile.SHA256(artifact)
		if err != nil {
			t.Fatalf("hash %s: %v", artifact, err)
		}
		if finalized.ImageSHA256 != digest {
			t.Errorf("sidecar digest for %s = %q, want %q", artifact, finalized.ImageSHA256, digest)
		}
	}
}

func TestFinalizeArtifactSidecarsRollsBackWrittenSidecars(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	staged := filepath.Join(dir, "staged.json")
	provenance := manifest.NewProvenanceManifest(manifest.ProvenanceTarget{ImageName: "edge"}, "full-inventory", nil, nil)
	if err := manifest.WriteProvenanceManifest(staged, provenance); err != nil {
		t.Fatalf("write staged manifest: %v", err)
	}
	first := filepath.Join(dir, "edge.raw")
	second := filepath.Join(dir, "edge.vhdx")
	for _, artifact := range []string{first, second} {
		if err := os.WriteFile(artifact, []byte(artifact), 0o644); err != nil {
			t.Fatalf("write artifact: %v", err)
		}
	}
	if err := os.Mkdir(second+".provenance.json", 0o755); err != nil {
		t.Fatalf("create failing sidecar path: %v", err)
	}

	if _, err := FinalizeArtifactSidecars(staged, first, []string{first, second}); err == nil {
		t.Fatal("FinalizeArtifactSidecars succeeded, want sidecar failure")
	}
	if _, err := os.Stat(first + ".provenance.json"); !os.IsNotExist(err) {
		t.Errorf("earlier sidecar was not rolled back: %v", err)
	}
}

func TestFinalizeArtifactSidecarsRemovesStaleOutputs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rawPath := filepath.Join(dir, "edge-1.0.raw")
	stale := filepath.Join(dir, "edge-1.0.qcow2.provenance.json")
	unrelated := filepath.Join(dir, "edge-1.0.debug.provenance.json")
	for path, content := range map[string]string{stale: "old", unrelated: "keep"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write sidecar fixture %s: %v", path, err)
		}
	}
	if err := os.WriteFile(rawPath, []byte("raw"), 0o644); err != nil {
		t.Fatalf("write raw artifact: %v", err)
	}

	sidecars, err := FinalizeArtifactSidecars("", rawPath, []string{rawPath})
	if err != nil {
		t.Fatalf("FinalizeArtifactSidecars: %v", err)
	}
	if len(sidecars) != 0 {
		t.Errorf("sidecars = %v, want none when provenance disabled", sidecars)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale sidecar still exists: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("unrelated sidecar was removed: %v", err)
	}
}
