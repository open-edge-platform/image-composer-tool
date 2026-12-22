package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

// This file is the consolidated cleanup/rollback matrix for the overlay Builder.
// It injects a failure at EVERY pipeline stage and asserts the mount/loop
// lifecycle fully unwinds (teardown + detach exactly once, or zero when nothing
// was set up yet) and that no workspace copy or output artifact leaks. The
// per-behavior tests in session_test.go still own the fine-grained assertions;
// this guarantees blanket coverage across the whole stage list in one table.

// stageFailure describes one row of the failure matrix: which stage's seam is made
// to fail, the phase the failure surfaces in, and the expected teardown/detach/
// removeCopy counts after the full Preprocess→Build→Postprocess drive.
type stageFailure struct {
	name string
	// inject sets the failure on the recorder.
	inject func(*builderRecorder)
	// failsIn is "preprocess" or "build" (the phase whose call returns the error);
	// SBOM/emit/inspect/convert failures surface from Postprocess and use "post".
	failsIn string
	// wantTeardowns/wantDetaches are the expected cleanup counts after the whole
	// lifecycle has been driven (including Postprocess).
	wantTeardowns int
	wantDetaches  int
	// wantRemoveCopy is the expected number of workspace-copy force-removals.
	wantRemoveCopy int
}

// TestBuilder_CleanupMatrix_EveryStageFailureUnwinds drives a failure at each stage
// and asserts the lifecycle unwinds with no leaked mount, loop device, or workspace
// copy. It exercises the stages that previously had no dedicated failure-injection
// test (mount, resolve, resize, boot regen, additional files, SBOM) alongside the
// ones that did, so the whole pipeline is covered uniformly.
func TestBuilder_CleanupMatrix_EveryStageFailureUnwinds(t *testing.T) {
	boom := errors.New("injected failure")

	tests := []stageFailure{
		// Preprocess stages. acquire fails before anything is set up (0/0, and with a
		// nil ctx there is no copy to remove). Every later preprocess failure unwinds
		// the mount+loop opened by acquire, and the subsequent Postprocess(preErr)
		// force-removes the orphaned workspace copy once the loop is released
		// (removeCopy==1). mount failure sets no teardown (the mount never succeeded)
		// but the loop is still detached.
		{"acquire", func(r *builderRecorder) { r.acquireErr = boom }, "preprocess", 0, 0, 0},
		{"mount", func(r *builderRecorder) { r.mountErr = boom }, "preprocess", 0, 1, 1},
		{"detect", func(r *builderRecorder) { r.detectErr = boom }, "preprocess", 1, 1, 1},
		{"resolve", func(r *builderRecorder) { r.resolveErr = boom }, "preprocess", 1, 1, 1},
		{"preflight", func(r *builderRecorder) {
			r.preflightErr = boom
			r.report = &PreflightReport{Blocked: true}
		}, "preprocess", 1, 1, 1},

		// Build stages. Build never tears down itself (mounts span into Postprocess);
		// the unwind happens when Postprocess(buildErr) runs. A failed build never
		// emits, so the orphaned workspace copy is force-removed once (removeCopy==1).
		{"resize", func(r *builderRecorder) { r.resizeErr = boom }, "build", 1, 1, 1},
		{"install", func(r *builderRecorder) { r.installErr = boom }, "build", 1, 1, 1},
		{"configure", func(r *builderRecorder) { r.configureErr = boom }, "build", 1, 1, 1},
		{"boot-regen", func(r *builderRecorder) { r.regenErr = boom }, "build", 1, 1, 1},
		{"grub-regen", func(r *builderRecorder) { r.grubRegenErr = boom }, "build", 1, 1, 1},
		{"additional-files", func(r *builderRecorder) { r.addFilesErr = boom }, "build", 1, 1, 1},

		// Postprocess finalization stages. SBOM fails before the pre-emit release, so
		// the deferred cleanup does the single teardown/detach and removes the copy.
		{"sbom", func(r *builderRecorder) { r.sbomErr = boom }, "post", 1, 1, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer saveBuilderSeams().restore()
			r := &builderRecorder{}
			tt.inject(r)
			b := installOverlayTestBuilder(t, r)

			preErr := b.Preprocess()
			var buildErr error
			if preErr == nil {
				buildErr = b.Build()
			}
			// Postprocess always runs (mirroring the provider's goto-post flow),
			// threaded with whatever error occurred so far.
			phaseErr := preErr
			if phaseErr == nil {
				phaseErr = buildErr
			}
			postErr := b.Postprocess(phaseErr)

			// The failure must have surfaced in the expected phase.
			switch tt.failsIn {
			case "preprocess":
				if preErr == nil {
					t.Fatalf("expected %s failure to surface from Preprocess", tt.name)
				}
			case "build":
				if buildErr == nil {
					t.Fatalf("expected %s failure to surface from Build", tt.name)
				}
			case "post":
				// A post-phase (e.g. SBOM) failure must surface FROM Postprocess itself —
				// explicitly require it, so the test cannot pass if Postprocess ever
				// swallowed the injected error (the cleanup counts alone would not catch that).
				if postErr == nil {
					t.Fatalf("expected %s failure to surface from Postprocess", tt.name)
				}
			}

			if r.teardowns != tt.wantTeardowns || r.detaches != tt.wantDetaches {
				t.Errorf("%s: teardown/detach = %d/%d, want %d/%d",
					tt.name, r.teardowns, r.detaches, tt.wantTeardowns, tt.wantDetaches)
			}
			if r.removeCopies != tt.wantRemoveCopy {
				t.Errorf("%s: removeCopies = %d, want %d", tt.name, r.removeCopies, tt.wantRemoveCopy)
			}
		})
	}
}

// TestBuilder_PostEmitFailureRemovesPartialOutput asserts the no-partial-state
// contract for the OUTPUT directory: when the artifact is emitted but a later
// stage (convert) fails, the emitted RAW and its sidecars are removed so nothing
// from an unsuccessful build lingers in the build output directory.
func TestBuilder_PostEmitFailureRemovesPartialOutput(t *testing.T) {
	defer saveBuilderSeams().restore()

	outDir := t.TempDir()
	rawPath := filepath.Join(outDir, "img-1.0.raw")

	r := &builderRecorder{convertErr: errors.New("qemu-img failed")}
	b := installOverlayTestBuilder(t, r)

	// Make emit actually create the output artifact + sidecars in outDir, so the
	// post-emit cleanup has real files to remove.
	sidecars := []string{
		rawPath,
		filepath.Join(outDir, "img-1.0"+overlayCompleteSBOMSuffix),
		filepath.Join(outDir, "img-1.0"+overlayDeltaSBOMSuffix),
	}
	builderEmitFn = func(_ *config.ImageTemplate, _, version string, _ *overlaySBOMArtifacts) (string, error) {
		r.note("emit:" + version)
		for _, p := range sidecars {
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatalf("seed output artifact %s: %v", p, err)
			}
		}
		return rawPath, nil
	}

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err == nil {
		t.Fatal("expected convert failure to surface from Postprocess")
	}

	// Every seeded output artifact must have been removed by the failure-path cleanup.
	for _, p := range sidecars {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("partial output artifact %s must be removed on a post-emit failure (stat err = %v)", p, err)
		}
	}
}

// TestBuilder_PanicInStageIsRecoveredAndCleansUp asserts cleanup never panics:
// a stage that panics during Postprocess finalization is recovered, the mount/loop
// release still runs, and the panic is surfaced as an error rather than crashing.
func TestBuilder_PanicInStageIsRecoveredAndCleansUp(t *testing.T) {
	defer saveBuilderSeams().restore()

	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)

	// Panic inside the SBOM stage (the first Postprocess finalization stage), after
	// the mount lifecycle is open, to prove the deferred cleanup recovers and unwinds.
	builderSBOMFn = func(*config.ImageTemplate, *BaselineInfo, string, *ResolutionPlan, *PreflightReport, string) (*overlaySBOMArtifacts, error) {
		r.note("sbom")
		panic("boom in sbom stage")
	}

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}

	err := b.Postprocess(nil)
	if err == nil {
		t.Fatal("expected the recovered panic to surface as an error")
	}
	if !strings.Contains(err.Error(), "panic during finalization") {
		t.Errorf("expected the error to name the recovered panic, got: %v", err)
	}
	// Despite the panic, the mount and loop device were released exactly once.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("panic path must still unwind mounts once: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
}

// TestRemoveEmittedArtifacts removes the RAW and all deterministic sidecars off the
// same base name, tolerates missing files, and leaves unrelated files untouched.
func TestRemoveEmittedArtifacts(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "myimage-1.0.raw")

	// A template declaring a converted artifact plus a compressed variant, so the
	// cleanup covers the configured output suffixes (".qcow2" and ".qcow2.zst"),
	// not just the hardcoded defaults.
	template := &config.ImageTemplate{
		Disk: config.DiskConfig{
			Artifacts: []config.ArtifactInfo{
				{Type: "qcow2", Compression: "zst"},
			},
		},
	}

	// A representative set: the RAW, a converted format, its compressed variant,
	// both SBOM sidecars, the inspection report, plus an unrelated file that must
	// survive.
	present := []string{
		raw,
		filepath.Join(dir, "myimage-1.0.qcow2"),
		filepath.Join(dir, "myimage-1.0.qcow2.zst"),
		filepath.Join(dir, "myimage-1.0"+overlayCompleteSBOMSuffix),
		filepath.Join(dir, "myimage-1.0"+overlayDeltaSBOMSuffix),
		filepath.Join(dir, "myimage-1.0"+overlayInspectReportSuffix),
	}
	unrelated := filepath.Join(dir, "other-2.0.raw")
	for _, p := range append(append([]string{}, present...), unrelated) {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	removeEmittedArtifacts(raw, template)

	for _, p := range present {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s removed, stat err = %v", p, err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("unrelated artifact %s must not be removed: %v", unrelated, err)
	}

	// Idempotent / tolerant of already-absent files: a second call is a no-op.
	removeEmittedArtifacts(raw, template)
	// Empty path and nil template are safe no-ops.
	removeEmittedArtifacts("", nil)
}

// TestRemoveStaleArtifact removes an existing deterministic artifact, tolerates an
// already-absent path, and is a safe no-op on an empty path.
func TestRemoveStaleArtifact(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "img-1.0.complete.spdx.json")
	if err := os.WriteFile(stale, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write stale: %v", err)
	}
	removeStaleArtifact(stale)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("expected stale artifact removed, stat err = %v", err)
	}
	// Absent path and empty path are safe no-ops (must not panic or error).
	removeStaleArtifact(stale)
	removeStaleArtifact("")
}

// TestRemoveEmittedOutputs removes each named output and tolerates missing/empty entries.
func TestRemoveEmittedOutputs(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "img-1.0.raw")
	b := filepath.Join(dir, "img-1.0.delta.spdx.json")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	// Include an already-absent path and an empty string among the inputs.
	removeEmittedOutputs(a, b, filepath.Join(dir, "missing"), "")
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s removed, stat err = %v", p, err)
		}
	}
}

// TestMoveFile_SameDeviceRenameSucceeds asserts the common same-filesystem path:
// moveFile renames src to dst in place, so dst exists afterward and src is gone.
func TestMoveFile_SameDeviceRenameSucceeds(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.raw")
	dst := filepath.Join(dir, "dst.raw")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := moveFile(src, dst); err != nil {
		t.Fatalf("moveFile: %v", err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Errorf("dst should exist after move: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("src should be gone after move: stat err = %v", err)
	}
}

// A failed disk build must not delete an ISO of the same name and version, and a
// failed ISO build must not delete a disk image.
func TestRemoveEmittedArtifactsOnlyRemovesWhatThatBuildWrites(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	raw, iso := write("img-1.0.raw"), write("img-1.0.iso")
	// The template keeps its disk.artifacts: a failed ISO build must not turn them
	// into names to delete.
	template := &config.ImageTemplate{Disk: config.DiskConfig{Artifacts: []config.ArtifactInfo{{Type: "raw", Compression: "gz"}, {Type: "qcow2"}}}}
	removeEmittedArtifacts(raw, nil)
	if _, err := os.Stat(raw); !os.IsNotExist(err) {
		t.Errorf("the RAW of the failed disk build must go: %v", err)
	}
	if _, err := os.Stat(iso); err != nil {
		t.Errorf("an earlier ISO must survive a failed disk build: %v", err)
	}
	raw, qcow := write("img-1.0.raw"), write("img-1.0.qcow2")
	removeEmittedArtifacts(iso, template)
	if _, err := os.Stat(iso); !os.IsNotExist(err) {
		t.Errorf("the ISO of the failed ISO build must go: %v", err)
	}
	for _, p := range []string{raw, qcow} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("a disk image must survive a failed ISO build: %v", err)
		}
	}
}

// The ISO build writes no inspection report, so one at its name belongs to a disk build.
func TestRemoveEmittedArtifactsOfAnISOKeepsADiskBuildsInspectReport(t *testing.T) {
	dir := t.TempDir()
	iso := filepath.Join(dir, "img-1.0.iso")
	report := filepath.Join(dir, "img-1.0.inspect.txt")
	for _, p := range []string{iso, report} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removeEmittedArtifacts(iso, nil)
	if _, err := os.Stat(report); err != nil {
		t.Errorf("the inspection report of a disk image was removed: %v", err)
	}
	if _, err := os.Stat(iso); !os.IsNotExist(err) {
		t.Errorf("the ISO stays: %v", err)
	}
}

// Across file systems the copy is made beside the destination and renamed over it, so
// an earlier file at the destination is replaced whole or kept, never deleted.
func TestMoveFileAcrossDevicesReplacesAnEarlierFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	first := true
	renameFn = func(a, b string) error {
		if first { // the direct rename of the move
			first = false
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return os.Rename(a, b)
	}
	if err := moveFile(src, dst); err != nil {
		t.Fatalf("moveFile: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "new" {
		t.Errorf("destination = %q, want the new file", data)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("the source stays: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 || entries[0].Name() != moveLockName || entries[1].Name() != "out.iso" {
		t.Errorf("the directory holds %v, want the destination and the lock file", entries)
	}
}

// A file that happens to be named like a scratch file is the user's, and is not touched.
func TestMoveFileAcrossDevicesLeavesAFileNamedLikeAScratchFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	other := dst + ".partial"
	for p, c := range map[string]string{src: "new", other: "users file"} {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	first := true
	renameFn = func(a, b string) error {
		if first {
			first = false
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return os.Rename(a, b)
	}
	if err := moveFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(other); string(data) != "users file" {
		t.Errorf("%s = %q, want it untouched", other, data)
	}
}

func TestMoveFileAcrossDevicesKeepsTheEarlierFileWhenTheCopyFails(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error { return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV} }
	if err := moveFile(filepath.Join(dir, "missing.iso"), dst); err == nil {
		t.Fatal("moving a missing file succeeded")
	}
	if data, _ := os.ReadFile(dst); string(data) != "old" {
		t.Errorf("destination = %q, want the earlier file kept", data)
	}
}

// The rename publishes the artifact. A source that cannot be removed afterwards is a
// leftover of the workspace, not a reason to delete what was published.
func TestMoveFileAcrossDevicesKeepsTheDestinationWhenTheSourceStays(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	first := true
	renameFn = func(a, b string) error {
		if first {
			first = false
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return os.Rename(a, b)
	}
	// A source in a directory that cannot be changed cannot be unlinked.
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	lockedSrc := filepath.Join(locked, "new.iso")
	if err := os.WriteFile(lockedSrc, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root can remove a file from a read-only directory")
	}
	if err := moveFile(lockedSrc, dst); err != nil {
		t.Fatalf("moveFile: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "new" {
		t.Errorf("destination = %q, want the published file kept", data)
	}
}

// A copy cut short by a kill leaves its scratch directory; the next move to the same
// destination reclaims it, so repeated interruptions do not fill the file system.
func TestMoveFileAcrossDevicesReclaimsTheLeftoverOfAnInterruptedMove(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(filepath.Base(dst)))
	leftover := filepath.Join(dir, ".ict-move-"+hex.EncodeToString(sum[:8]))
	if err := os.Mkdir(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "file"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, moveScratchMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	first := true
	renameFn = func(a, b string) error {
		if first {
			first = false
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return os.Rename(a, b)
	}
	if err := moveFile(src, dst); err != nil {
		t.Fatalf("moveFile: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 || entries[0].Name() != moveLockName || entries[1].Name() != "out.iso" {
		t.Errorf("the directory holds %v, want the destination and the lock file", entries)
	}
}

// A directory at the scratch path that the move did not make is somebody's: it is refused,
// not deleted.
func TestMoveFileAcrossDevicesRefusesADirectoryItDidNotMake(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(filepath.Base(dst)))
	theirs := filepath.Join(dir, ".ict-move-"+hex.EncodeToString(sum[:8]))
	if err := os.Mkdir(theirs, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(theirs, "u.iso")
	if err := os.WriteFile(keep, []byte("a user's ISO"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error {
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
	}
	if err := moveFile(src, dst); err == nil || !strings.Contains(err.Error(), "not a scratch directory of the build") {
		t.Fatalf("err = %v, want the directory refused", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "a user's ISO" {
		t.Errorf("the user's file = %q, %v; want it kept", data, err)
	}
}

// Only the files a move writes are removed from a scratch directory: anything else in it,
// or a marker that is a link, means it is not the build's.
func TestMoveFileAcrossDevicesRefusesAScratchDirectoryWithOtherEntries(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, leftover string){
		"extra file": func(t *testing.T, l string) {
			if err := errors.Join(
				os.WriteFile(filepath.Join(l, moveScratchMarker), nil, 0o600),
				os.WriteFile(filepath.Join(l, "u.iso"), []byte("theirs"), 0o600)); err != nil {
				t.Fatal(err)
			}
		},
		"marker is a link": func(t *testing.T, l string) {
			if err := os.Symlink("/etc/hostname", filepath.Join(l, moveScratchMarker)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "new.iso")
			dst := filepath.Join(dir, "out.iso")
			if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(filepath.Base(dst)))
			leftover := filepath.Join(dir, ".ict-move-"+hex.EncodeToString(sum[:8]))
			if err := os.Mkdir(leftover, 0o700); err != nil {
				t.Fatal(err)
			}
			setup(t, leftover)
			orig := renameFn
			t.Cleanup(func() { renameFn = orig })
			renameFn = func(a, b string) error {
				return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
			}
			before, _ := os.ReadDir(leftover)
			if err := moveFile(src, dst); err == nil {
				t.Fatal("the directory was reclaimed")
			}
			if after, _ := os.ReadDir(leftover); len(after) != len(before) {
				t.Errorf("the directory changed: %v -> %v", before, after)
			}
		})
	}
}

// The copy is removed before the marker, so a stop between the two leaves a directory
// that is still recognised as the build's.
func TestRemoveMoveScratchRemovesTheCopyBeforeTheMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".ict-move-x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "file"), []byte("c"), 0o600), os.WriteFile(filepath.Join(dir, moveScratchMarker), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := removeMoveScratch(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory stays: %v", err)
	}
	// A leftover without the copy (stopped after it was removed) is reclaimed.
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, moveScratchMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reclaimMoveScratch(dir); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
}

// A retry that spells the output directory another way (a link to it) finds the leftover of
// the interrupted move.
func TestMoveFileAcrossDevicesReclaimsTheLeftoverThroughAnAlias(t *testing.T) {
	real := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(real, "new.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("out.iso"))
	leftover := filepath.Join(real, ".ict-move-"+hex.EncodeToString(sum[:8]))
	if err := os.Mkdir(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(leftover, "file"), []byte("partial"), 0o600), os.WriteFile(filepath.Join(leftover, moveScratchMarker), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	first := true
	renameFn = func(a, b string) error {
		if first {
			first = false
			return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
		}
		return os.Rename(a, b)
	}
	if err := moveFile(src, filepath.Join(alias, "out.iso")); err != nil {
		t.Fatalf("moveFile: %v", err)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("the leftover stays: %v", err)
	}
}

// A build cancelled during the cross-device copy stops copying and leaves the earlier
// artifact as it is.
func TestMoveFileAcrossDevicesStopsWhenTheBuildIsCancelled(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer runctx.SetContext(ctx)()
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error {
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
	}
	err := moveFile(src, dst)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "old" {
		t.Errorf("the earlier artifact = %q, want it left as it was", data)
	}
}

// A build cancelled before the move leaves the earlier artifact, on the same file system too.
func TestMoveFileStopsWhenTheBuildIsCancelledBeforeTheRename(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer runctx.SetContext(ctx)()
	if err := moveFile(src, dst); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "old" {
		t.Errorf("the earlier artifact = %q", data)
	}
}

// The copy across file systems works in the destination directory as root can: a
// directory that other users can write to is refused, and the earlier file stays.
func TestMoveFileAcrossDevicesRefusesADirectoryOthersCanWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "new.iso")
	dst := filepath.Join(dir, "out.iso")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error {
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV}
	}
	if err := moveFile(src, dst); err == nil {
		t.Fatal("a directory other users can write to was accepted")
	}
	if data, _ := os.ReadFile(dst); string(data) != "old" {
		t.Errorf("destination = %q, want the earlier file untouched", data)
	}
}

// A template built in code can name an artifact type the converter does not write: it
// must not make a failed disk build remove an earlier ISO.
func TestRemoveEmittedArtifactsIgnoresTypesTheConverterDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "img-1.0.raw")
	iso := filepath.Join(dir, "img-1.0.iso")
	for _, p := range []string{raw, iso} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	template := &config.ImageTemplate{Disk: config.DiskConfig{Artifacts: []config.ArtifactInfo{{Type: "iso"}, {Type: "ISO", Compression: "gz"}}}}
	removeEmittedArtifacts(raw, template)
	if _, err := os.Stat(iso); err != nil {
		t.Errorf("the earlier ISO was removed: %v", err)
	}
	if _, err := os.Stat(raw); !os.IsNotExist(err) {
		t.Errorf("the raw file stays: %v", err)
	}
}
