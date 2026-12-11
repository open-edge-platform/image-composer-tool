package service

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestDiskArtifactClusterCompressionRoundTrip checks the override carries
// clusterCompression through YAML: an explicit false must be written out (it
// means a plain qcow2) and must read back as false, while an unset value stays unset.
func TestDiskArtifactClusterCompressionRoundTrip(t *testing.T) {
	plain := false
	in := DiskOverride{
		Name: "d",
		Artifacts: []DiskArtifactOverride{
			{Type: "qcow2", ClusterCompression: &plain},
			{Type: "vhdx"},
		},
	}
	out, err := yaml.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got := strings.Count(string(out), "clusterCompression"); got != 1 {
		t.Fatalf("clusterCompression written %d times, want 1 (only the qcow2 entry):\n%s", got, out)
	}
	if !strings.Contains(string(out), "clusterCompression: false") {
		t.Errorf("explicit false was dropped:\n%s", out)
	}

	var back DiskOverride
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(back.Artifacts) != 2 {
		t.Fatalf("got %d artifacts, want 2", len(back.Artifacts))
	}
	if cc := back.Artifacts[0].ClusterCompression; cc == nil || *cc {
		t.Errorf("qcow2 clusterCompression = %v, want an explicit false", cc)
	}
	if back.Artifacts[1].ClusterCompression != nil {
		t.Errorf("vhdx clusterCompression = %v, want unset", back.Artifacts[1].ClusterCompression)
	}
}
