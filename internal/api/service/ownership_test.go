// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/open-edge-platform/image-composer-tool/internal/api/store"
)

// testOwner is the identity the existing fixtures are attributed to. History is
// per-user now, so a build with no owner is visible to nobody and every fixture
// needs one.
const testOwner = "tester"

// withStore attaches a history store to a test service. The store is the
// production path — the disk-scan fallback only runs when none is configured —
// so the filtering tests must exercise it rather than the fallback. The
// in-memory implementation passes the same conformance suite as the PostgreSQL
// one, which is what makes it a faithful stand-in here.
func withStore(t *testing.T, s *Service) *store.Memory {
	t.Helper()
	db := store.NewMemory()
	t.Cleanup(db.Close)
	s.cfg.Store = db
	return db
}

// The whole point of the feature: one person's history is not another's.
func TestHistoryIsPerUser(t *testing.T) {
	s := newTestService(t)
	withStore(t, s)

	for _, tc := range []struct{ id, owner string }{
		{"alice-1", "alice"},
		{"alice-2", "alice"},
		{"bob-1", "bob"},
	} {
		b := &build{ID: tc.id, Owner: tc.owner, CreatedAt: time.Now(), done: make(chan struct{})}
		s.record(b)
	}

	alice := s.ListBuilds("alice")
	if len(alice) != 2 {
		t.Fatalf("alice sees %d builds, want 2: %+v", len(alice), alice)
	}
	for _, it := range alice {
		if it.ID == "bob-1" {
			t.Fatal("alice can see bob's build")
		}
	}
	if bob := s.ListBuilds("bob"); len(bob) != 1 || bob[0].ID != "bob-1" {
		t.Fatalf("bob sees %+v, want just bob-1", bob)
	}
}

// Each user sees only their store.ListLimit most recent builds, including when
// this process started all of them and holds them in memory as well.
func TestHistoryShowsOnlyTheMostRecent(t *testing.T) {
	s := newTestService(t)
	withStore(t, s)

	base := time.Now().Add(-time.Hour)
	for i := 0; i < store.ListLimit+2; i++ {
		b := &build{ID: fmt.Sprintf("b%02d", i), Owner: "alice", CreatedAt: base.Add(time.Duration(i) * time.Minute),
			status: StatusSuccess, done: make(chan struct{})}
		s.tracker.add(b)
		s.record(b)
	}
	s.record(&build{ID: "bob-1", Owner: "bob", CreatedAt: time.Now(), done: make(chan struct{})})

	got := s.ListBuilds("alice")
	if len(got) != store.ListLimit || got[0].ID != fmt.Sprintf("b%02d", store.ListLimit+1) || got[len(got)-1].ID != "b02" {
		ids := make([]string, len(got))
		for i, it := range got {
			ids[i] = it.ID
		}
		t.Fatalf("alice sees %v, want her %d newest", ids, store.ListLimit)
	}
}

// An unauthenticated caller reaching a handler must get nothing rather than
// everything — the failure mode that would make the filter worthless.
func TestEmptyOwnerSeesNothing(t *testing.T) {
	s := newTestService(t)
	withStore(t, s)
	s.record(&build{ID: "a1", Owner: "alice", CreatedAt: time.Now(), done: make(chan struct{})})

	if got := s.ListBuilds(""); len(got) != 0 {
		t.Fatalf("anonymous caller saw %d builds, want 0", len(got))
	}
	if s.owns("a1", "") {
		t.Fatal("anonymous caller owns a build")
	}
}

// Reading another user's build must be indistinguishable from reading one that
// does not exist, so the API cannot be used to confirm build IDs.
func TestDetailsAndArtifactsRefuseOtherOwners(t *testing.T) {
	s := newTestService(t)
	withStore(t, s)

	b := &build{ID: "a1", Owner: "alice", CreatedAt: time.Now(), done: make(chan struct{})}
	b.finish(StatusSuccess, []Artifact{{Name: "img", Type: "image", Path: "/o/img"}}, "")
	s.tracker.add(b)
	s.record(b)

	_, mineErr := s.BuildDetails("a1", "alice")
	if mineErr != nil {
		t.Fatalf("alice cannot read her own build: %v", mineErr)
	}

	_, theirsErr := s.BuildDetails("a1", "bob")
	_, missingErr := s.BuildDetails("does-not-exist", "bob")
	if theirsErr == nil {
		t.Fatal("bob read alice's build")
	}
	if theirsErr.Error() != missingErr.Error() {
		t.Fatalf("someone else's build reports %q but a missing one reports %q; "+
			"the difference tells bob that a1 exists", theirsErr, missingErr)
	}

	if _, err := s.BuildArtifacts("a1", "bob"); err == nil {
		t.Fatal("bob listed alice's artifacts")
	}
}

// A live build belongs to whoever started it even before anything is persisted,
// because the tracker answers first.
func TestLiveBuildOwnershipFromTracker(t *testing.T) {
	s := newTestService(t)
	s.tracker.add(&build{ID: "l1", Owner: "alice", status: StatusRunning, done: make(chan struct{})})

	if !s.owns("l1", "alice") {
		t.Fatal("alice does not own her running build")
	}
	if s.owns("l1", "bob") {
		t.Fatal("bob owns alice's running build")
	}
}

// A retry is a new build for the same person, so it must land in the original
// owner's history rather than in nobody's.
func TestRetryKeepsTheOriginalOwner(t *testing.T) {
	s := newTestService(t)
	withStore(t, s)

	orig := &build{ID: "a1", Owner: "alice", status: StatusFailed, done: make(chan struct{}),
		retry: &retryInput{Compose: &Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso"}}}
	close(orig.done)
	s.tracker.add(orig)

	acc, err := s.RetryBuild("a1")
	if err != nil {
		t.Fatalf("RetryBuild: %v", err)
	}
	retried, ok := s.tracker.get(acc.BuildID)
	if !ok {
		t.Fatalf("retried build %s not tracked", acc.BuildID)
	}
	<-retried.done
	if !s.owns(acc.BuildID, "alice") || s.owns(acc.BuildID, "bob") {
		t.Fatalf("retried build owner = %q, want alice only", retried.Owner)
	}
}

// A rollout replaces the backend instance and its disk. A build that finished on
// the old instance must still show its details, log and template on the new one.
func TestPastBuildSurvivesANewInstance(t *testing.T) {
	old := newTestService(t)
	db := withStore(t, old)

	id := uuid.NewString()
	root := filepath.Join(old.buildsRoot(), id)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolvedTemplatePath(root), []byte("image:\n  name: amr\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &build{ID: id, Owner: "alice", RootDir: root, Template: "robotics.yml", CreatedAt: time.Now(),
		status: StatusRunning, recordTerminal: old.recordFinished, done: make(chan struct{})}
	b.putMeta("worker", "worker-02")
	b.appendLog("resolving packages")
	b.appendLog("image published")
	arts := []Artifact{{Name: "amr.iso", Type: "image", Path: "https://artifactory.example/amr.iso"}}
	if !b.finish(StatusSuccess, arts, "") {
		t.Fatal("finish did not record the terminal state")
	}

	fresh := newTestService(t)
	fresh.cfg.Store = db
	d, err := fresh.BuildDetails(id, "alice")
	if err != nil {
		t.Fatalf("BuildDetails on the new instance: %v", err)
	}
	if d.Status != StatusSuccess || !d.HasLogFile || d.Executor["worker"] != "worker-02" {
		t.Fatalf("details = status %q, log file %v, executor %v", d.Status, d.HasLogFile, d.Executor)
	}
	if len(d.Artifacts) != 1 || d.Artifacts[0].Path != arts[0].Path {
		t.Fatalf("artifacts = %+v, want %+v", d.Artifacts, arts)
	}
	h, ok := fresh.Build(id)
	if !ok {
		t.Fatal("build not found on the new instance")
	}
	logFile, ok := h.LogFilePath()
	if !ok {
		t.Fatal("no log file on the new instance")
	}
	if data, _ := os.ReadFile(logFile); !strings.Contains(string(data), "image published") {
		t.Fatalf("restored log = %q", data)
	}
	templatePath, _, err := h.TemplateFile()
	if err != nil {
		t.Fatalf("TemplateFile: %v", err)
	}
	if data, _ := os.ReadFile(templatePath); string(data) != "image:\n  name: amr\n" {
		t.Fatalf("restored template = %q", data)
	}
	if _, err := fresh.BuildDetails(id, "bob"); err == nil {
		t.Fatal("bob read alice's restored build")
	}
}

// A build that finished before records were kept has only its history row. The
// details view must show that row's status rather than fail.
func TestPastBuildWithoutRecordShowsItsHistoryRow(t *testing.T) {
	s := newTestService(t)
	db := withStore(t, s)
	id := uuid.NewString()
	if err := db.Save(context.Background(), store.Build{ID: id, Owner: "alice", Status: "success",
		Template: "robotics.yml", Worker: "worker-02", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	d, err := s.BuildDetails(id, "alice")
	if err != nil {
		t.Fatalf("BuildDetails: %v", err)
	}
	if d.Status != StatusSuccess || d.HasLogFile || d.Executor["worker"] != "worker-02" {
		t.Fatalf("details = status %q, log file %v, executor %v", d.Status, d.HasLogFile, d.Executor)
	}
	if l, err := s.BuildArtifacts(id, "alice"); err != nil || len(l.Artifacts) != 0 {
		t.Fatalf("artifacts = %+v, %v", l, err)
	}
	if _, err := s.BuildDetails(id, "bob"); err == nil {
		t.Fatal("bob read alice's build")
	}
}

// The build id becomes a directory name, so only a canonical UUID may be restored.
func TestRestoreIgnoresNonUUIDIDs(t *testing.T) {
	s := newTestService(t)
	db := withStore(t, s)
	ctx := context.Background()
	const id = "../escaped"
	if err := db.Save(ctx, store.Build{ID: id, Owner: "alice", Status: "success", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveRecord(ctx, store.Record{ID: id, Meta: []byte(`{"id":"../escaped","status":"success"}`)}); err != nil {
		t.Fatal(err)
	}

	if !s.owns(id, "alice") {
		t.Fatal("alice should own the row")
	}
	if _, err := os.Stat(filepath.Join(s.buildsRoot(), id)); !os.IsNotExist(err) {
		t.Fatalf("a non-UUID id was restored to disk: %v", err)
	}
}

// recoveringExecutor stands in for the farm: it runs nothing and reads back one
// past build.
type recoveringExecutor struct {
	result    Recovered
	err       error
	worker    string
	imageName string
}

func (e *recoveringExecutor) Name() string { return "test" }

func (e *recoveringExecutor) Run(context.Context, ExecutorHandle) (BuildStatus, []Artifact, error) {
	return StatusFailed, nil, errors.New("not used")
}

func (e *recoveringExecutor) Cancel(context.Context, ExecutorHandle) error { return nil }

func (e *recoveringExecutor) Recover(_ context.Context, worker string, _ time.Time, imageName string) (Recovered, error) {
	e.worker, e.imageName = worker, imageName
	return e.result, e.err
}

// pastFarmBuild saves a history row for a farm build with no files and no record.
func pastFarmBuild(t *testing.T, db *store.Memory) string {
	t.Helper()
	summary, err := json.Marshal(ComposeSummary{Vertical: "fed-aero", ImageName: "generic-handheld"})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if err := db.Save(context.Background(), store.Build{ID: id, Owner: "alice", Status: "not-started",
		Template: "ubuntu24/generic-handheld-os-template.yml", Worker: "worker-08", Summary: summary,
		CreatedAt: time.Now().Add(-4 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return id
}

// A build that finished before records were kept, or that a rollout cut off, is
// read back from the worker it ran on, then stored so that happens only once.
func TestPastBuildIsRecoveredFromItsWorker(t *testing.T) {
	s := newTestService(t)
	db := withStore(t, s)
	id := pastFarmBuild(t, db)
	arts := []Artifact{{Name: "generic-handheld.raw.gz", Type: "image", Path: "https://af/generic-handheld.raw.gz"}}
	ex := &recoveringExecutor{result: Recovered{Status: StatusSuccess, Log: []string{"stage=clone", "Finished: SUCCESS"},
		Artifacts: arts, Meta: map[string]string{"worker": "worker-08", "buildNumber": "39"}}}
	s.cfg.Executor = ex

	d, err := s.BuildDetails(id, "alice")
	if err != nil {
		t.Fatalf("BuildDetails: %v", err)
	}
	if ex.worker != "worker-08" || ex.imageName != "generic-handheld" {
		t.Fatalf("recovered from %q for image %q", ex.worker, ex.imageName)
	}
	if d.Status != StatusSuccess || !d.HasLogFile || len(d.Artifacts) != 1 || d.Executor["buildNumber"] != "39" {
		t.Fatalf("details = status %q, log file %v, artifacts %+v, executor %v", d.Status, d.HasLogFile, d.Artifacts, d.Executor)
	}
	h, _ := s.Build(id)
	logFile, ok := h.LogFilePath()
	if !ok {
		t.Fatal("no log file after recovery")
	}
	if data, _ := os.ReadFile(logFile); !strings.Contains(string(data), "Finished: SUCCESS") {
		t.Fatalf("recovered log = %q", data)
	}
	if _, err := db.GetRecord(context.Background(), id, "alice"); err != nil {
		t.Fatalf("the recovered build was not stored: %v", err)
	}
	if row, _ := db.Get(context.Background(), id, "alice"); row.Status != string(StatusSuccess) {
		t.Fatalf("history row status = %q, want success", row.Status)
	}
}

// A build still running on its worker is left alone until it finishes.
func TestStillRunningBuildIsNotRecoveredYet(t *testing.T) {
	s := newTestService(t)
	db := withStore(t, s)
	id := pastFarmBuild(t, db)
	s.cfg.Executor = &recoveringExecutor{err: ErrStillRunning}

	d, err := s.BuildDetails(id, "alice")
	if err != nil {
		t.Fatalf("BuildDetails: %v", err)
	}
	if d.HasLogFile {
		t.Fatal("a build still running was given a log file")
	}
	if _, err := db.GetRecord(context.Background(), id, "alice"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a build still running was stored: %v", err)
	}
}
