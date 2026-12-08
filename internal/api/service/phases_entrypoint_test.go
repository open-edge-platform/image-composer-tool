package service

import "testing"

// The container's entrypoint emits several stages before ICT itself says
// anything. Without markers for them the stepper sat on "dispatching" while the
// build was demonstrably running on a worker — and refresh-apt-index redirects
// both its streams to a file, so it stays silent for minutes, which is exactly
// when a wrong phase is most misleading.
func TestEntrypointStagesCountAsPreparing(t *testing.T) {
	for _, stage := range []string{
		"stage=flock", "stage=clone", "stage=materialise-inputs",
		"stage=go-build", "stage=tls-preflight", "stage=refresh-apt-index",
	} {
		logs := []string{
			"[dispatcher] Picked worker worker-08 (blue)",
			"2026-09-04T10:11:17Z [entrypoint] " + stage,
		}
		if got := DetectPhase(logs); got != "preparing" {
			t.Errorf("%s: phase = %q, want preparing", stage, got)
		}
	}
}

// Staging artifacts still has to win over the earlier entrypoint stages.
func TestEntrypointPublishStillReachesPublishing(t *testing.T) {
	logs := []string{
		"[entrypoint] stage=clone",
		"[entrypoint] stage=ict-build",
		"[entrypoint] stage=stage-artefacts",
	}
	if got := DetectPhase(logs); got != "publishing" {
		t.Fatalf("phase = %q, want publishing", got)
	}
}
