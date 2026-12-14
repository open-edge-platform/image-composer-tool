// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/oepinstaller"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/artifact"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// BuildStatus is the lifecycle state of a build.
type BuildStatus string

const (
	// StatusNotStarted is the state between accepting the request and the ICT
	// child actually being spawned (runBuild promotes it to running once
	// cmd.Start succeeds). A cancel is already accepted in this window; see
	// setPgidCheckCancel.
	StatusNotStarted BuildStatus = "not-started"
	StatusRunning    BuildStatus = "running"
	StatusCancelling BuildStatus = "cancelling"
	StatusCancelled  BuildStatus = "cancelled"
	StatusSuccess    BuildStatus = "success" // surfaced as "completed" in the UI
	StatusFailed     BuildStatus = "failed"
)

// isTerminal reports whether a status is final, i.e. no further transition can
// happen. Used to make terminal recording single-shot: both the wait path and
// the cancel watchdog can reach a build, and the first one to classify it wins.
func isTerminal(s BuildStatus) bool {
	return s == StatusSuccess || s == StatusFailed || s == StatusCancelled
}

// Artifact describes one output file (image or SBOM).
type Artifact struct {
	Name string `json:"name"`
	Type string `json:"type"` // "image" | "sbom" | "unknown" (see internal/utils/artifact)
	Path string `json:"path"`
	Size string `json:"size,omitempty"` // human-readable, e.g. "1.13 GB" (from ICT output)
}

// build is the in-memory record of a single build (MVP-1: no persistence).
//
// All mutable fields are guarded by mu. ID, WorkDir, Template, and done are set
// once at construction and are safe to read without the lock.
type build struct {
	ID           string
	RootDir      string // per-build root (parent of work/ and cache/)
	WorkDir      string
	CacheDir     string
	Template     string          // template file name (for display)
	TemplatePath string          // resolved on-disk path (for download)
	Command      string          // exact command run, for the UI's troubleshoot panel
	Summary      *ComposeSummary // image configuration summary, nil for YAML builds
	CreatedAt    time.Time       // when the compose was started
	LogFile      string          // on-disk log file path, written at finish
	// DeltaPath is set only for a build started from an Advanced-mode override:
	// the path of the generated extends delta this build actually runs against
	// (TemplatePath, above). finish() re-resolves it into a self-contained
	// archived copy at RootDir/template.yml, repoints TemplatePath there, and
	// removes the delta from TemplatesDir — so an override never leaves a
	// generated file behind and the download endpoint keeps working after it's
	// gone. Empty for a build against a curated template directly.
	DeltaPath string
	// OpenedPath is the template opened in Author mode that this build runs,
	// written beside the matched template (see resolveBuildTemplate). Removed
	// with DeltaPath. Empty for any other build.
	OpenedPath string
	// retry captures exactly what this build was resolved from, with any
	// credential or new-user password already hashed, so RetryBuild can resubmit
	// the identical request without asking the caller to look up and retype a
	// login it already satisfied once. Set once in StartBuild; nil for a build
	// reconstructed from disk history (an older record predates this field).
	retry *retryInput
	// tokenFile is the private file holding the GitHub token entered for this
	// build, removed when the build process exits; "" when none was entered.
	// Never persisted.
	tokenFile string
	done      chan struct{} // closed when the build finishes

	doneOnce sync.Once // guards close(done): both runBuild and the cancel watchdog can finish a build

	// persistMu serializes the build's writes to compose.log and meta.json.
	// Several paths persist the same build — the initial record, each template
	// archive, the shutdown cancel path, and finish() — and the record each one
	// writes is snapshotted while this is held, so writers cannot interleave or
	// publish state older than one already on disk. Held only around the writes
	// themselves and never with mu, so the two cannot deadlock.
	persistMu sync.Mutex

	mu        sync.Mutex
	status    BuildStatus
	logLines  []string // buffered log history for late log subscribers
	artifacts []Artifact
	errMsg    string
	// pgid is the process-group id of the running ICT build (0 until started).
	// The build is spawned as its own group leader, so a cancel can signal the
	// whole child tree (sudo → ICT → its helpers) rather than only the immediate
	// child.
	pgid int
	// cancelRequested records that a user cancel was issued, so the terminal
	// classification can prefer "cancelled" over a bare failure.
	cancelRequested bool
	// residual, when non-nil, describes teardown trouble that left the machine in
	// a state a user may need to fix by hand: either the cancel signal itself
	// failed (cancellation-failure) or ICT reported leftover mounts/loop devices
	// during its own cleanup (cleanup-failure). Surfaced to the API/UI.
	residual *ResidualIssue
}

// ResidualKind classifies why teardown may have left residue.
type ResidualKind string

const (
	// residualCancellation: the cancel signal could not be delivered (e.g. the
	// `sudo -n kill` call failed), so ICT may never have started its teardown.
	residualCancellation ResidualKind = "cancellation-failure"
	// residualCleanup: ICT ran but reported leftover mounts/loop devices at ERROR
	// (with a `mount | grep` / `losetup -l` hint) — its own cleanup didn't fully
	// succeed.
	residualCleanup ResidualKind = "cleanup-failure"
)

// ResidualIssue carries enough detail for a user to remediate leftover state
// manually. Detail holds the specific hint (the failing kill error, or the
// mount/loop lines ICT logged).
type ResidualIssue struct {
	Kind   ResidualKind `json:"kind"`
	Detail string       `json:"detail"`
}

// Result is an immutable snapshot of a build's terminal state.
type Result struct {
	Status    BuildStatus
	Artifacts []Artifact
	ErrMsg    string
	LogFile   string
	Residual  *ResidualIssue
	// TemplatePath is included in the snapshot because finish() repoints it at
	// the archived resolved template under b.mu; reading it off the struct from
	// a handler would race a concurrently finishing build.
	TemplatePath string
}

// snapshot returns the build's current status, artifacts, error, and log-file
// path under lock. logFile is included in the snapshot because it is written
// under b.mu in finish(); reading it directly off the struct from a handler
// would race a concurrently finishing build.
func (b *build) snapshot() Result {
	b.mu.Lock()
	defer b.mu.Unlock()
	arts := make([]Artifact, len(b.artifacts))
	copy(arts, b.artifacts)
	// Ordered at this read boundary rather than where each list is built, so it
	// holds for every consumer — including a past build reconstructed from a
	// meta.json that was written before this ordering existed.
	sortArtifacts(arts)
	return Result{
		Status:       b.status,
		Artifacts:    arts,
		ErrMsg:       b.errMsg,
		LogFile:      b.LogFile,
		Residual:     b.residual,
		TemplatePath: b.TemplatePath,
	}
}

// buildTracker holds all builds for the process lifetime.
type buildTracker struct {
	mu     sync.Mutex
	builds map[string]*build
}

func newBuildTracker() *buildTracker {
	return &buildTracker{builds: make(map[string]*build)}
}

func (t *buildTracker) add(b *build) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.builds[b.ID] = b
}

func (t *buildTracker) get(id string) (*build, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, ok := t.builds[id]
	return b, ok
}

// all returns a snapshot slice of the currently tracked (in-memory) builds.
func (t *buildTracker) all() []*build {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]*build, 0, len(t.builds))
	for _, b := range t.builds {
		out = append(out, b)
	}
	return out
}

// appendLog records a log line and is safe for concurrent use.
func (b *build) appendLog(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logLines = append(b.logLines, line)
}

func (b *build) snapshotLogs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.logLines))
	copy(out, b.logLines)
	return out
}

// beginCancel marks the build as cancel-requested and transitions
// not-started/running → cancelling. It reports whether the transition happened
// (false if the build is already terminal or already cancelling) and returns the
// process-group id to signal — 0 when the child hasn't been spawned yet, in
// which case runBuild delivers the signal as soon as it has a group (see
// setPgidCheckCancel). Idempotent: a second cancel on an already-cancelling
// build returns transitioned=false so CancelBuild can 409.
func (b *build) beginCancel() (transitioned bool, pgid int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.status != StatusRunning && b.status != StatusNotStarted {
		return false, b.pgid
	}
	b.cancelRequested = true
	b.status = StatusCancelling
	return true, b.pgid
}

// setPgidCheckCancel records the running child's process-group id, promotes
// not-started → running, and reports — atomically under the same lock — whether
// a cancel was already requested while pgid was still unset (the start-race
// window). When pending is true the caller must deliver the cancel signal now,
// since the earlier CancelBuild call transitioned to cancelling but had no
// group to signal. Returns the recorded pgid so the caller can signal without
// re-taking the lock.
func (b *build) setPgidCheckCancel(pgid int) (recorded int, pending bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pgid = pgid
	if b.status == StatusNotStarted {
		b.status = StatusRunning
	}
	// A cancel is pending for us to service only if one was requested and the
	// build is still in the cancelling state (not already terminal).
	return pgid, b.cancelRequested && b.status == StatusCancelling
}

// currentPgid returns the recorded process-group id under lock (0 before the
// child is spawned). Used by the cancel watchdog, which may re-signal after the
// start race has resolved.
func (b *build) currentPgid() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pgid
}

// closeDone closes the done channel exactly once. Both runBuild's wait path and
// the cancel watchdog can conclude a build, so the close is guarded.
func (b *build) closeDone() {
	b.doneOnce.Do(func() { close(b.done) })
}

// wasCancelRequested reports whether a user cancel was issued for this build.
func (b *build) wasCancelRequested() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancelRequested
}

// setResidual records a teardown-residue issue (cancellation-failure or
// cleanup-failure) so the terminal snapshot can surface it to the UI. The first
// issue recorded wins: a failed cancel signal (cancellation-failure) is the root
// cause and shouldn't be overwritten by a later cleanup observation.
func (b *build) setResidual(kind ResidualKind, detail string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.residual == nil {
		b.residual = &ResidualIssue{Kind: kind, Detail: detail}
	}
}

// BuildRequest starts a build. It carries exactly one of Compose (Basic-tab
// selections) or YAML (the complete edited template from the Advanced tab).
type BuildRequest struct {
	Compose *Selection
	YAML    string
	// OEPInstallerToken is a GitHub token entered for this build only, for a
	// template whose systemConfig.oepInstaller files are in a private
	// repository. It is never stored: not in the build record, so RetryBuild
	// cannot resubmit it, and not in a log or template.
	OEPInstallerToken string
}

// BuildAccepted is returned when a build is accepted and started.
type BuildAccepted struct {
	BuildID string
	Status  BuildStatus
	LogsURL string
}

// retryInput is what StartBuild actually resolved a build from: a Compose
// selection with any Credentials/NewUsers already hashed, or the posted YAML
// document. Exactly one of Compose or YAML is set, mirroring BuildRequest's
// own contract.
type retryInput struct {
	Compose *Selection
	YAML    string
	// unsupported marks a record a server wrote from inputs this one no longer
	// accepts — an imported document, or logins supplied with a posted one.
	// Those decode away silently, and resubmitting what is left would build
	// something else, so RetryBuild refuses it instead. Set when the record is
	// read back from meta.json (see retryInput.UnmarshalJSON); never written.
	unsupported bool
}

// ErrMsgConcurrentBuilds is the message a start refused for want of a free
// build slot carries (409 BUILD_IN_PROGRESS). The UI shows it as-is wherever a
// compose is held back by another build, so keep it in step with the web app.
const ErrMsgConcurrentBuilds = "additional concurrent builds are currently restricted"

// StartBuild resolves the template, starts an os/exec build, and returns a build
// id. Client errors (bad input, no match) return a 400 *Error; server errors
// (workspace creation, template write) return a 500 *Error.
func (s *Service) StartBuild(req BuildRequest) (*BuildAccepted, error) {
	if utf8.RuneCountInString(req.OEPInstallerToken) > maxOEPTokenLen {
		return nil, newError(http.StatusBadRequest, "BAD_REQUEST",
			fmt.Sprintf("oepInstallerToken is longer than %d characters", maxOEPTokenLen))
	}
	id := uuid.NewString()

	// Claim the single-build slot before doing any setup. If a build is already
	// in flight (including one still tearing down mounts/loops after a cancel or
	// failure), reject with 409 so a second compose can't race the teardown. The
	// slot is released by runBuild only after the ICT child fully exits; on the
	// error paths below we release it explicitly since no child was spawned.
	//
	// The same gate refuses starts once shutdown has closed admission, so a
	// request that arrived just before the signal cannot spawn a child that the
	// shutdown path has already finished cancelling and waiting for.
	ok, activeID, closed := s.tryAcquireBuildSlot(id)
	switch {
	case closed:
		return nil, newError(http.StatusServiceUnavailable, "SERVER_SHUTTING_DOWN",
			"the server is shutting down and is not accepting new builds")
	case !ok:
		// The id of the build holding the slot stays in the server log: the
		// caller is told only that it has to wait, in the same words every time.
		logger.Logger().Infof("build %s: rejected, build %s holds the slot", id, activeID)
		return nil, newError(http.StatusConflict, "BUILD_IN_PROGRESS", ErrMsgConcurrentBuilds)
	}
	// Setup is not instantaneous (it resolves the template and writes to disk),
	// and until tracker.add runs below the build is invisible to the shutdown
	// snapshots. Pair the claim with the matching close so shutdown can wait the
	// gap out — on every path out of this function, spawned or not.
	defer s.endBuildSetup()

	buildRoot := filepath.Join(s.cfg.WorkDir, "builds", id)
	workDir := filepath.Join(buildRoot, "work")
	cacheDir := filepath.Join(buildRoot, "cache")
	createdAt := time.Now()
	// 0700: build logs and artifact metadata may be sensitive; keep them private.
	for _, d := range []string{workDir, cacheDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			s.releaseBuildSlot(id) // no child spawned; free the slot for the next start
			return nil, newError(http.StatusInternalServerError, "WORKDIR",
				"cannot create build work directory")
		}
	}

	// Resolve the template path to build. Client errors (bad input, no match)
	// return 400; server errors (e.g. writing the inline template) return 500.
	templatePath, templateName, retry, openedPath, err := s.resolveBuildTemplate(&req, workDir)
	if err != nil {
		s.releaseBuildSlot(id) // no child spawned; free the slot for the next start
		// A missing login gets its own code: it is the one bad-request cause a
		// client can act on mechanically, by prompting for a credential and
		// retrying. Reporting it as NO_MATCH would say the selection matched no
		// template, which is the opposite of what happened.
		var apiErr *Error
		if errors.As(err, &apiErr) {
			return nil, apiErr
		}
		if errors.Is(err, errCredentialRequired) {
			return nil, newError(http.StatusBadRequest, "CREDENTIALS_REQUIRED", err.Error())
		}
		if errors.Is(err, errBadBuildRequest) {
			return nil, newError(http.StatusBadRequest, "NO_MATCH", err.Error())
		}
		return nil, newError(http.StatusInternalServerError, "TEMPLATE_RESOLVE", err.Error())
	}

	// Best-effort merge: a failure here doesn't block the build (the child
	// reports any real template error itself). It feeds the image summary
	// (display only) and tells buildCommand whether this is an overlay-mode
	// template, which rejects proxy composition overrides.
	merged, mergeErr := config.LoadAndMergeTemplate(templatePath)
	overlay := mergeErr == nil && merged.IsOverlayMode()
	var summary *ComposeSummary
	if req.Compose != nil && mergeErr == nil {
		sum := buildComposeSummary(*req.Compose, merged)
		summary = &sum
	}

	// A compose selection carrying an override resolved to a generated delta
	// (resolveBuildTemplate), not the curated file directly — remember that so
	// finish() knows to archive+clean it up. Must mirror resolveBuildTemplate's
	// own hasOverrides() check: a template resolved without overrides is the
	// curated file, and finish() must not delete that.
	//
	// A template opened in Author mode is a server-written file too: built
	// directly (no overrides) it is what finish() archives and removes, and
	// under a delta it is removed alongside it (OpenedPath).
	var deltaPath string
	if req.Compose != nil && (req.Compose.hasOverrides() || openedPath != "") {
		deltaPath = templatePath
	}

	// b.Command is redacted: it is persisted to history, logged, and streamed
	// to the UI, and the forwarded proxy URLs may carry credentials. Only the
	// raw cmdArgs reach exec.
	name, cmdArgs := s.buildCommand(templatePath, workDir, cacheDir, overlay)
	// A token entered for this build reaches it as the path of a private file,
	// so only the path is on the command line that b.Command logs. A template
	// that downloads nothing from the OEP Installer does not get it.
	var tokenFile string
	if req.OEPInstallerToken != "" && mergeErr == nil && s.oepInstallerInfo(merged).Uses {
		tokenFile, err = s.writeOEPToken(req.OEPInstallerToken)
		if err != nil {
			s.releaseBuildSlot(id) // no child spawned; free the slot for the next start
			logger.Logger().Errorf("build %s: %v", id, err)
			return nil, newError(http.StatusInternalServerError, "WORKDIR",
				"cannot store the GitHub token for the build")
		}
		cmdArgs = append(cmdArgs, oepinstaller.TokenFileFlag, tokenFile)
	}
	b := &build{
		ID: id,
		// not-started until runBuild's cmd.Start succeeds and records the process
		// group (setPgidCheckCancel promotes it to running). A cancel arriving in
		// that window is still accepted and serviced once there's a group to signal.
		status:       StatusNotStarted,
		RootDir:      buildRoot,
		WorkDir:      workDir,
		CacheDir:     cacheDir,
		Template:     templateName,
		TemplatePath: templatePath,
		DeltaPath:    deltaPath,
		OpenedPath:   openedPath,
		Command:      redactedCommand(name, cmdArgs),
		Summary:      summary,
		CreatedAt:    createdAt,
		retry:        retry,
		tokenFile:    tokenFile,
		done:         make(chan struct{}),
	}

	// Repoint TemplatePath at the merged, redacted archive before the build is
	// ever observable (tracker.add/runBuild haven't run yet, so nothing else
	// holds a reference to b): a client polling or downloading the artifact
	// while the build is still running must see the full merged template, not
	// the raw delta. archiveMergedTemplate no-ops when there's no delta/base
	// override, and finish() re-archives from the same source at the end
	// regardless, so this is safe for every build shape and outcome.
	b.archiveMergedTemplate()
	s.tracker.add(b)

	// Persist the initial record so the build shows in history immediately (and
	// survives a restart mid-build as a stale in-flight entry).
	if err := b.writeMeta(); err != nil {
		logger.Logger().Warnf("build %s: writing initial meta: %v", id, err)
	}

	go s.runBuild(b, name, cmdArgs)

	// Report the build's actual status rather than a hardcoded "running": the
	// child may not be spawned yet, and a client that echoed "running" here would
	// contradict what GET /builds returns a moment later.
	return &BuildAccepted{
		BuildID: id,
		Status:  b.snapshot().Status,
		LogsURL: fmt.Sprintf("/api/v1/builds/%s/logs", id),
	}, nil
}

// RetryBuild starts a fresh build from exactly what an earlier build (id) was
// resolved from, credentials and new-user passwords included — both already
// hashed, since retry re-validates rather than re-hashing (HashPasswordForHost
// passes a complete crypt(3) hash through unchanged). This is what lets
// "Retry compose" recover from a build that failed for a reason unrelated to
// its configuration (a transient package-repo timeout, say) without asking the
// caller to look up and retype a login it already supplied once.
//
// Returns a 404 *Error for an unknown build, and a 400 *Error for one that has
// no retry record — a build reconstructed from a meta.json written before this
// field existed — or one whose record names inputs this server no longer
// accepts (see retryInput.UnmarshalJSON).
func (s *Service) RetryBuild(id string) (*BuildAccepted, error) {
	b, ok := s.getBuild(id)
	if !ok {
		return nil, newError(http.StatusNotFound, "NOT_FOUND", "build not found")
	}
	if b.retry == nil {
		return nil, newError(http.StatusBadRequest, "NO_RETRY_RECORD",
			"this build predates retry support and cannot be retried directly; start a new compose instead")
	}
	if b.retry.unsupported {
		return nil, newError(http.StatusBadRequest, "RETRY_UNSUPPORTED",
			"this build was composed from an imported template, or from logins supplied with a posted "+
				"template; neither is accepted any more, so retrying it would build something else. "+
				"Start a new compose instead")
	}
	req := BuildRequest{YAML: b.retry.YAML}
	if b.retry.Compose != nil {
		sel := *b.retry.Compose
		req.Compose = &sel
	}
	return s.StartBuild(req)
}

// CancelAccepted is the result of a successful cancel request. The build is now
// cancelling; the terminal state (cancelled/failed) arrives later over SSE once
// the ICT child has torn down and exited.
//
// Residual is set when the cancel was accepted but the signal could not be
// delivered (cancellation-failure). The build is still reported as cancelling —
// the watchdog will conclude it — but the caller gets the remediation detail
// immediately rather than waiting for a terminal SSE event that may never come.
type CancelAccepted struct {
	BuildID  string
	Status   BuildStatus
	Residual *ResidualIssue
}

// CancelBuild transitions a running build to cancelling and signals the ICT
// process group with SIGTERM, letting ICT perform its own teardown (mounts, loop
// devices) and exit. We do not reimplement a mount/loop reconciler here.
//
// Terminal classification and the single-build slot release happen on runBuild's
// wait path, not here: this only requests the cancel. A 404 *Error means the
// build is unknown; a 409 *Error means it isn't cancellable (already terminal,
// already cancelling, or with no live process on this server).
func (s *Service) CancelBuild(id string) (*CancelAccepted, error) {
	// Only a live, in-process build can be cancelled. getBuild would happily
	// reconstruct a record from meta.json, but that copy has no process group and
	// no runBuild goroutine behind it: cancelling it would mutate a throwaway
	// struct and report a bogus 202. A build persisted as running whose server has
	// since restarted falls in here — its ICT process (if any) is orphaned and
	// must be dealt with on the host.
	b, live := s.tracker.get(id)
	if !live {
		if _, onDisk := s.getBuild(id); onDisk {
			return nil, newError(http.StatusConflict, "NOT_CANCELLABLE",
				"build has no live process on this server (it predates a restart); "+
					"check the host for an orphaned build process")
		}
		return nil, newError(http.StatusNotFound, "NOT_FOUND", "build not found")
	}

	transitioned, pgid := b.beginCancel()
	if !transitioned {
		// Already terminal, or a cancel is already in flight. 409 so the caller
		// knows the request didn't change anything.
		return nil, newError(http.StatusConflict, "NOT_CANCELLABLE",
			"build is not running (already finished or cancelling)")
	}
	b.appendLog("• cancel requested — signalling build to stop and clean up")

	// pgid 0 means cmd.Start hasn't recorded the group yet; runBuild delivers the
	// signal itself as soon as it can (setPgidCheckCancel reports it as pending),
	// so don't treat that as a delivery failure here.
	if pgid > 0 {
		if err := s.signalGroup(pgid); err != nil {
			// The signal never reached the process group, so ICT may never start its
			// teardown. Record a cancellation-failure with the underlying error so the
			// UI can tell the user the kill itself failed (distinct from ICT running
			// but leaving residue), and return it in the response body — the build
			// stays in cancelling, so a terminal SSE event may never arrive.
			detail := fmt.Sprintf("failed to signal build process group %d: %v", pgid, err)
			b.setResidual(residualCancellation, detail)
			b.appendLog("ERROR " + detail)
			// Warn, not Error: the logger attaches a stack trace at Error level, and a
			// stack trace here is actively misleading — a refused signal is an expected
			// host-configuration outcome (missing/mismatched sudoers rule), not a bug in
			// this code path. The condition is already reported to the user via the
			// response body and the build's residual, so the log line only needs to say
			// what happened.
			logger.Logger().Warnf("build %s: %s", id, detail)
			s.watchCancel(b) // still bound the cancelling state
			return &CancelAccepted{
				BuildID:  id,
				Status:   StatusCancelling,
				Residual: &ResidualIssue{Kind: residualCancellation, Detail: detail},
			}, nil
		}
	}

	// Bound the cancelling state: re-send TERM after a grace period and, past the
	// hard deadline, conclude the build so the single-build slot is freed.
	s.watchCancel(b)

	return &CancelAccepted{BuildID: id, Status: StatusCancelling}, nil
}

// Cancel watchdog timings. A cooperative ICT teardown (unmounting a chroot,
// detaching loop devices) can legitimately take a while, so the grace period is
// generous; the hard deadline exists only so a wedged build cannot hold the
// single-build slot — and thus the whole compose feature — hostage until the
// server restarts.
const (
	cancelGracePeriod = 2 * time.Minute
	cancelHardDeadman = 5 * time.Minute
)

// watchCancel bounds the cancelling state for a build that has been signalled.
//
// It waits for the child to exit on its own (runBuild closes b.done). If the
// grace period passes it re-sends SIGTERM once — the first signal can be missed
// if it landed while the group was still being set up. If the hard deadline
// passes it records a cancellation-failure, marks the build cancelled, and
// releases the single-build slot so composing still works.
//
// We deliberately do not escalate to SIGKILL: killing ICT mid-teardown skips the
// cleanup this whole feature exists to guarantee, and would need a wider root
// `kill` grant. A build that ignores TERM is reported to the user as residue to
// remediate by hand, which is the honest outcome.
func (s *Service) watchCancel(b *build) {
	go func() {
		log := logger.Logger()
		select {
		case <-b.done:
			return // exited within the grace period — the wait path classified it
		case <-time.After(cancelGracePeriod):
		}

		if pgid := b.currentPgid(); pgid > 0 {
			b.appendLog(fmt.Sprintf("• still cancelling after %s — re-sending SIGTERM", cancelGracePeriod))
			if err := s.signalGroup(pgid); err != nil {
				log.Warnf("build %s: re-signalling process group %d: %v", b.ID, pgid, err)
			}
		}

		select {
		case <-b.done:
			return
		case <-time.After(cancelHardDeadman - cancelGracePeriod):
		}

		s.concludeStalledCancel(b)
	}()
}

// concludeStalledCancel records the terminal state for a build that never exited
// after being cancelled. The build is marked cancelled with a
// cancellation-failure residual (its process group may still hold mounts or loop
// devices), the single-build slot is released so composing keeps working, and
// b.done is closed to wake anything waiting on it.
//
// The build's own child process may still be running (that is exactly why the
// hard deadline fired), so this archives the merged template for display
// (archiveMergedTemplate) without deleting the delta/base file a still-live
// process might have open — the matching deletion happens once runBuild's wait
// path eventually confirms the real exit, whenever that is. If that wait path
// got there first, archiveMergedTemplate becomes a harmless no-op (the source
// file is already gone, and TemplatePath already points at its archive).
//
// finish is single-shot, so if the child exited between the deadline expiring and
// this call, the wait path's classification stands and we touch nothing else.
func (s *Service) concludeStalledCancel(b *build) {
	detail := fmt.Sprintf(
		"build did not exit within %s of the cancel request; its process group (%d) may still be "+
			"running with mounts or loop devices held", cancelHardDeadman, b.currentPgid())
	b.setResidual(residualCancellation, detail)
	b.appendLog("ERROR " + detail)
	logger.Logger().Errorf("build %s: %s", b.ID, detail)
	b.archiveMergedTemplate()
	if b.finish(StatusCancelled, discoverArtifacts(b.WorkDir), detail) {
		s.releaseBuildSlot(b.ID)
		b.closeDone()
	}
}

// WaitForInFlightBuilds blocks until every currently-tracked build has reached
// a terminal state (and therefore archived its merged template — see
// archiveMergedTemplate/archiveAndCleanupDelta), or until timeout elapses,
// whichever comes first.
//
// Called from Server.Start on a shutdown signal: a container orchestrator's
// SIGTERM-then-SIGKILL grace period is the only window in which an in-flight
// build's own termination handling (ICT's teardown, then our merge-and-archive
// step) gets to run at all, so this gives it a bounded chance to do so before
// the process exits. It cannot do anything about a build that outlives
// timeout — that build is abandoned along with the rest of the process when
// the caller returns.
func (s *Service) WaitForInFlightBuilds(timeout time.Duration) {
	deadline := time.After(timeout)
	for _, b := range s.tracker.all() {
		// Wait on done even for a build that already reports terminal. finish()
		// publishes the terminal status before it writes compose.log and the
		// final meta.json, and done is closed only once those writes are through
		// — so a build can be terminal and still mid-write. Skipping it here
		// would let the process exit in that window and truncate its log or
		// metadata. A build that finished long ago has a closed done channel, so
		// waiting unconditionally costs nothing.
		select {
		case <-b.done:
		case <-deadline:
			return
		}
	}
}

// CancelInFlightBuilds requests cancellation of every build still running, so
// each one's ICT child gets a chance to tear down its mounts and loop devices.
//
// Called from Server.Start on a shutdown signal, immediately before
// WaitForInFlightBuilds. Waiting alone is not enough: a real compose runs for
// minutes, so it would never conclude inside the drain window, and the child —
// spawned into its own process group, holding no reference to the server's
// context — would keep working until the process exits and the orchestrator's
// SIGKILL took it down mid-chroot, leaving the host with mounted filesystems and
// attached loop devices. Signalling first turns the drain window into teardown
// time rather than dead waiting.
//
// setupGrace bounds how long this waits for a start that is mid-setup to finish
// registering its build before the tracker is snapshotted; see waitForBuildSetup
// for why that wait exists at all. WaitForInFlightBuilds snapshots afterwards
// and therefore inherits the same guarantee.
//
// The cancel watchdog is deliberately not started here: its grace period and
// hard deadline both far exceed the drain window, and the process is exiting
// regardless. A build that doesn't finish tearing down in time stays recorded as
// cancelling — the same outcome a build orphaned by a restart already has. What
// it does not keep is memory, so each cancelled build is persisted below.
func (s *Service) CancelInFlightBuilds(setupGrace time.Duration) {
	log := logger.Logger()
	s.waitForBuildSetup(setupGrace)
	for _, b := range s.tracker.all() {
		transitioned, pgid := b.beginCancel()
		if !transitioned {
			continue // already terminal, or a cancel is already in flight
		}
		b.appendLog("• server is shutting down — signalling build to stop and clean up")
		// pgid == 0 means the child isn't spawned yet; beginCancel has recorded
		// the request and runBuild delivers it as soon as it has a group (see
		// setPgidCheckCancel), so there is nothing to signal here — but there is
		// still state worth persisting below.
		if pgid > 0 {
			if err := s.signalGroup(pgid); err != nil {
				// Same classification as an interactive cancel: the signal never
				// reached the group, so ICT may never start its teardown. Record it as
				// a cancellation-failure so the build carries the reason, and warn
				// rather than error — a refused signal is a host-configuration outcome
				// (missing sudoers rule), not a bug worth a stack trace.
				detail := fmt.Sprintf("failed to signal build process group %d on shutdown: %v", pgid, err)
				b.setResidual(residualCancellation, detail)
				b.appendLog("ERROR " + detail)
				log.Warnf("build %s: %s", b.ID, detail)
			}
		}
		// Save what we know before the process exits. Everything above only
		// mutates memory, and a build cancelled here may well never reach
		// finish() — the drain window is short and no watchdog is running — so
		// without this the cancellation, the reason a signal failed, and the log
		// explaining both die with the process. The build would then be
		// reconstructed after a restart as a generic interruption, hiding a
		// cancellation-failure that points at a real misconfiguration and at
		// mounts or loop devices still held on the host.
		//
		// The status stays non-terminal on purpose: the child may yet tear down
		// and conclude properly inside the drain window, and finish() must remain
		// the only thing that decides the outcome. If it does, its persist
		// supersedes this one (see persist).
		b.persist()
	}
}

// signalCancel delivers SIGTERM to the build's process group (negative pid).
// The child is its own group leader (Setpgid at spawn), so -pgid reaches the
// whole tree (sudo → ICT → helpers), giving ICT the chance to tear down mounts
// and loop devices before exiting.
//
// Cross-sudo caveat: the server runs non-root and the build runs under `sudo`,
// so the process group is root-owned. A non-root process can't signal it, so
// under --sudo we deliver the signal as root via `sudo -n kill`. This requires a
// scoped sudoers rule for the kill (see serve.go's --sudo help). Without --sudo
// (dev/root), we signal the group directly.
func (s *Service) signalCancel(pgid int) error {
	if pgid <= 0 {
		return fmt.Errorf("no process group recorded for build")
	}
	// Never signal our own process group. The build is spawned with Setpgid so it
	// becomes its own group leader (pgid == child pid), but cmd.Start returns before
	// the child-side setpgid necessarily completes; if a cancel is serviced in that
	// window the recorded pgid can still be the server's own group. Signalling it
	// with TERM would take down the server — and, when the server shares a session
	// with the operator's shell (e.g. launched from an interactive SSH login rather
	// than a dedicated service unit), the whole login session with it. Refuse, and
	// report it so the caller records a cancellation-failure rather than self-terminating.
	if self := syscall.Getpgrp(); pgid == self {
		return fmt.Errorf("refusing to signal build process group %d: it matches the server's own group "+
			"(the build had not yet moved into its own process group)", pgid)
	}
	if s.cfg.Sudo {
		// `kill -TERM -<pgid>`: the leading `-` on the pid makes kill target the
		// process group. -n never prompts; a missing sudoers rule fails fast.
		out, err := exec.Command("sudo", "-n", "kill", "-TERM", fmt.Sprintf("-%d", pgid)).CombinedOutput()
		if err != nil {
			// Distinguish the one benign outcome — `kill` ran but the group was
			// already gone — from every genuine delivery failure.
			//
			// The build's own group leader is the `sudo` wrapper, so signalling
			// -pgid races that wrapper's exit: TERM reaches ICT, which begins its
			// cleanup and exits, and by the time `kill` walks the group a member has
			// already gone — so `kill` exits non-zero even though the signal *was*
			// delivered. Depending on the `kill` implementation that shows up either
			// as "no such process" (ESRCH) text on stderr or — as GNU coreutils
			// `kill` does for a partially-gone process group — as a bare non-zero
			// exit with no diagnostic at all. Reporting either as a cancellation-
			// failure would raise a false "machine may need manual cleanup" alarm on
			// a build that cancelled and tore down cleanly, so we swallow both.
			//
			// Everything else means the signal likely never reached the group and
			// must surface as a cancellation-failure: no sudoers rule (sudo won't
			// authorize non-interactively), sudo unable to execute kill ("command not
			// found", "unable to execute"), an invalid-usage error, etc. We default
			// to treating a non-zero exit as a real failure and make an exception only
			// for the recognizable already-gone race — the safe direction, since a
			// hidden delivery failure would otherwise masquerade as a clean cancel
			// until the watchdog's deadline.
			if isKillTargetGone(string(out)) {
				return nil
			}
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	// Direct group signal (dev/root): negative pid = process group. ESRCH means the
	// group already exited between our recording the pgid and signalling it — the
	// build is on its way down, not a delivery failure.
	if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// isKillTargetGone reports whether a failed `sudo -n kill` failed *only* because
// the target process group had already exited by the time kill walked it — the
// benign teardown race where the signal was nonetheless delivered. This is the
// one non-zero `kill` outcome we treat as success.
//
// Two shapes count as the benign race:
//
//   - stderr carries the "no such process" (ESRCH) family — how POSIX-y `kill`
//     implementations report an already-gone target; and
//   - the command produced no diagnostic output at all. GNU coreutils `kill`
//     exits 1 without printing anything when part of the target process group
//     has already exited (observed on live cancels: the `sudo` group leader dies
//     as ICT tears down, so `kill -TERM -<pgid>` walks a group whose members are
//     already gone). This is the same delivered-then-gone race, just silent.
//
// Every genuine delivery failure carries a diagnostic: sudo refusing to
// authorize prints "a password is required" / "a terminal is required" (no
// NOPASSWD rule), sudo unable to run kill prints "command not found" / "unable to
// execute", and kill misusage prints a usage error. So a non-empty message that
// isn't the ESRCH family is surfaced as a cancellation-failure, while an empty
// message is the silent already-gone race. Matching the benign cases rather than
// enumerating every failure keeps us on the safe side: an unrecognized *message*
// is reported, not silently swallowed.
func isKillTargetGone(out string) bool {
	if strings.TrimSpace(out) == "" {
		// Non-zero exit with no diagnostic: the group was (partially) already gone
		// when kill walked it. A real authorization/exec failure always says why.
		return true
	}
	o := strings.ToLower(out)
	return strings.Contains(o, "no such process") || // POSIX ESRCH text
		strings.Contains(o, "(esrch)")
}

// LogCancelSupport reports, at startup, the exact command the server will use to
// cancel a build under --sudo. Cancellation is the one privileged operation whose
// sudoers rule cannot be verified until a user actually clicks Cancel — possibly
// an hour into a build — so surfacing the resolved binary up front turns a
// late-breaking "a password is required" into something an operator can check
// against their sudoers drop-in immediately.
//
// The server invokes a bare `sudo -n kill`, so sudo resolves the binary against
// its own secure_path at runtime. We therefore log the path resolveSudoHelper
// finds on that same secure_path — the exact path `serve --print-sudoers`
// names in the generated rule — so the logged command and the generated rule
// always agree.
func LogCancelSupport(sudo bool) {
	if !sudo {
		return
	}
	logger.Logger().Infof(
		"cancellation will signal build process groups via: sudo -n kill -TERM -<pgid> "+
			"(sudo resolves kill on its secure_path to %s; the sudoers rule must name that path)",
		resolveSudoHelper("kill"))
}

// errBadBuildRequest marks resolution failures caused by client input (bad
// request shape or an unmatched combination) so StartBuild can return 400;
// other errors are treated as server-side (500).
var errBadBuildRequest = errors.New("bad build request")

// errCredentialRequired marks the one bad-request cause a client can resolve
// on its own: the template leaves an account subject to the credential rule
// with no login, and supplying one in the request's `credentials` makes the
// same build succeed.
// Wraps errBadBuildRequest so anything checking for a client error still
// matches it.
var errCredentialRequired = fmt.Errorf("%w: credential required", errBadBuildRequest)

// resolveBuildTemplate returns the on-disk template path to build. For {yaml} it
// writes the body to the work dir; for {compose} it looks up the manifest.
//
// Exactly one of the two must be set, matching the `oneOf` in the OpenAPI
// contract. Both-set is rejected rather than silently preferring one: the two
// inputs can disagree, and picking a winner would build something the caller
// didn't unambiguously ask for.
//
// opened is the path of a template opened in Author mode (Selection.TemplateYAML),
// written beside the matched template for the build. It is "" otherwise. Like a
// generated delta, the caller removes it once the build is over.
func (s *Service) resolveBuildTemplate(req *BuildRequest, workDir string) (path, name string, retry *retryInput, opened string, err error) {
	if req.YAML != "" && req.Compose != nil {
		return "", "", nil, "", fmt.Errorf("%w: provide either compose or yaml, not both", errBadBuildRequest)
	}
	if req.YAML != "" {
		p := filepath.Join(workDir, "template.yml")
		if werr := os.WriteFile(p, []byte(req.YAML), 0o600); werr != nil {
			return "", "", nil, "", fmt.Errorf("writing template: %w", werr) // server-side
		}
		// A posted template can declare a credential-less sudo account just as a
		// curated one can, and such a build always fails. Say so now rather than
		// after the chroot is populated.
		if verr := s.checkTemplateCredentials(p); verr != nil {
			return "", "", nil, "", verr
		}
		if verr := checkBaseImage(p); verr != nil {
			return "", "", nil, "", verr
		}
		return p, "template.yml", &retryInput{YAML: req.YAML}, opened, nil
	}
	if req.Compose == nil {
		return "", "", nil, "", fmt.Errorf("%w: provide either compose or yaml", errBadBuildRequest)
	}
	c := req.Compose
	tmpl := s.manifest.findTemplate(c.Vertical, c.SKU, c.Platform, c.OS, c.Kernel, c.ImageType)
	if tmpl == "" {
		return "", "", nil, "", fmt.Errorf("%w: no template maps to the selected combination", errBadBuildRequest)
	}
	full, perr := safeTemplatePath(s.cfg.TemplatesDir, tmpl)
	if perr != nil {
		return "", "", nil, "", fmt.Errorf("resolving template path: %w", perr) // server-side (bad manifest)
	}
	// A command reorder is applied to an opened template's text before it is
	// written, so one file carries both; the matched template is instead
	// rewritten beside itself below. Either way an order the template already
	// has is dropped, so the build summary does not report a reorder.
	if len(c.Commands) > 0 && c.TemplateYAML != "" {
		text, changed, rerr := applyCommandOrder(c.TemplateYAML, c.Commands)
		if rerr != nil {
			return "", "", nil, "", rerr // already an *Error: 400 or 422
		}
		// Copy rather than mutate, as for the hashed credentials below.
		withOrder := *c
		withOrder.TemplateYAML = text
		if !changed {
			withOrder.Commands = nil
		}
		c = &withOrder
		req.Compose = c
	}
	// A template opened in Author mode is built in place of the matched one,
	// written beside it; a delta for any logins then extends it instead.
	parentTmpl := tmpl
	if c.TemplateYAML != "" {
		openedPath, openedTmpl, cleanupOpened, oerr := s.openTemplate(tmpl, full, c.TemplateYAML)
		if oerr != nil {
			return "", "", nil, "", oerr // already an *Error: 403 or 400
		}
		// Removed again on any failure below; on success the build owns it.
		defer func() {
			if err != nil {
				cleanupOpened()
			}
		}()
		opened, full, parentTmpl = openedPath, openedPath, openedTmpl
	} else if len(c.Commands) > 0 {
		orderedPath, orderedTmpl, cleanupOrdered, reordered, oerr := withCommandOrder(tmpl, full, "", *c)
		if oerr != nil {
			return "", "", nil, "", oerr // already an *Error: 400, 422 or 500
		}
		if reordered {
			// Owned by the build like an opened template: finish() removes it.
			defer func() {
				if err != nil {
					cleanupOrdered()
				}
			}()
			opened, full, parentTmpl = orderedPath, orderedPath, orderedTmpl
		} else {
			withoutOrder := *c
			withoutOrder.Commands = nil
			c = &withoutOrder
			req.Compose = c
		}
	}
	if !c.hasOverrides() {
		// Without a delta the curated template is built as-is, so this is the
		// last chance to catch an account it leaves with no login. Checking here
		// fails in milliseconds; the build itself would only reach the same
		// check after the package download, minutes in.
		if verr := s.checkTemplateCredentials(full); verr != nil {
			return "", "", nil, "", verr
		}
		if verr := checkBaseImage(full); verr != nil {
			return "", "", nil, "", verr
		}
		sel := *c
		return full, tmpl, &retryInput{Compose: &sel}, opened, nil
	}
	// StartBuild can be posted directly, bypassing /templates/compose, so the
	// overrides must be validated here too rather than trusting a prior compose.
	if verr := ValidateImageName(c.ImageName); verr != nil {
		return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, verr)
	}
	if verr := ValidatePackages(c.Packages); verr != nil {
		return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, verr)
	}
	if verr := ValidateDisk(c.Disk, c.ImageType); verr != nil {
		return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, verr)
	}
	if verr := ValidateBaseImage(c.BaseImage); verr != nil {
		return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, verr)
	}
	// Credentials name users and carry a password to hash, and new accounts must
	// not collide with a user the parent already declares, so both are checked
	// against the curated parent and rewritten before the delta is rendered.
	if len(c.Credentials) > 0 || len(c.NewUsers) > 0 {
		parentMerged, perr := config.LoadAndMergeTemplate(full)
		if perr != nil {
			return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, perr)
		}
		hashed, cerr := validateCredentials(c.Credentials, parentMerged)
		if cerr != nil {
			return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, cerr)
		}
		created, uerr := validateNewUsers(c.NewUsers, parentMerged)
		if uerr != nil {
			return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, uerr)
		}
		// Copy rather than mutate: c points at the caller's request, which is
		// also stored on the build record and would otherwise carry the hash.
		withHashed := *c
		withHashed.Credentials = hashed
		withHashed.NewUsers = created
		c = &withHashed
	}
	deltaPath, _, cleanup, derr := s.deltaForOverride(parentTmpl, full, *c)
	if derr != nil {
		if errors.Is(derr, errBadBaseImage) {
			return "", "", nil, "", fmt.Errorf("%w: %v", errBadBuildRequest, derr)
		}
		return "", "", nil, "", fmt.Errorf("generating override template: %w", derr) // server-side
	}

	if verr := s.checkTemplateCredentials(deltaPath); verr != nil {
		cleanup()
		return "", "", nil, "", verr
	}
	if verr := checkBaseImage(deltaPath); verr != nil {
		cleanup()
		return "", "", nil, "", verr
	}
	// Display name stays the curated parent's, not the generated delta's — the
	// history/build-details panels show what the user actually chose.
	sel := *c
	return deltaPath, tmpl, &retryInput{Compose: &sel}, opened, nil
}

// checkBaseImage rejects an overlay build whose baseline image is a local path
// that isn't a file on the server, naming the path up front rather than
// leaving the builder to fail on it. A URL is fetched at build time and isn't
// checked here, and a template that fails to load is left to the build.
func checkBaseImage(templatePath string) error {
	merged, err := config.LoadAndMergeTemplate(templatePath)
	if err != nil || merged.Baseline == nil || merged.Baseline.Mode != config.BaselineModeOverlay || merged.Baseline.Source == nil {
		return nil
	}
	if p := merged.Baseline.Source.Path; p != "" && !isFile(p) {
		return fmt.Errorf("%w: base image %s is not on the server; set the base image to the path of the baseline image there", errBadBuildRequest, p)
	}
	return nil
}

// checkTemplateCredentials rejects a build whose template would create an
// account subject to the credential rule with an empty password.
//
// ICT already refuses such a build, but only once isomaker/imageos reaches
// account creation — after the chroot is populated, which for the curated
// unattended-ISO templates is several minutes of package downloads. Running
// the same check up front turns that into an immediate, actionable error, and
// is what lets those templates be offered in the UI at all: the caller is told
// to supply a credential instead of watching a long build fail.
//
// A load failure is not reported as a credential problem — Compose and the
// build itself both surface template errors with their own wording.
func (s *Service) checkTemplateCredentials(templatePath string) error {
	merged, err := config.LoadAndMergeTemplate(templatePath)
	if err != nil {
		return nil
	}
	if cerr := config.ValidateUserCredentials(merged.SystemConfig.Users); cerr != nil {
		return fmt.Errorf("%w: %v", errCredentialRequired, cerr)
	}
	return nil
}

// proxyEnvNames pairs each build composition-override flag with the
// environment variable names (uppercase checked before lowercase) that
// supply it from the serve process's own environment.
var proxyEnvNames = []struct {
	flag  string
	names []string
}{
	{"--http-proxy", []string{"HTTP_PROXY", "http_proxy"}},
	{"--https-proxy", []string{"HTTPS_PROXY", "https_proxy"}},
	{"--ftp-proxy", []string{"FTP_PROXY", "ftp_proxy"}},
	{"--no-proxy", []string{"NO_PROXY", "no_proxy"}},
}

// buildCommand assembles the argv for an ICT build, prefixing sudo when
// configured (ICT builds require root for chroot/mount operations). overlay
// reports whether the resolved template is an overlay-mode template, which
// rejects proxy composition overrides.
//
// This intentionally uses os/exec directly rather than internal/utils/shell:
// the shell package runs commands synchronously via `bash -c` and returns the
// captured output as a string, whereas the API needs to hold the *exec.Cmd to
// stream stdout line-by-line to SSE subscribers and (in the cancellation story)
// signal the process group. The command surface here is fixed and minimal — a
// single hard-coded `image-composer-tool build` invocation with no user-derived
// arguments on the command line (selections are only manifest lookup keys) — so
// the allowlist the shell package provides adds no safety here.
func (s *Service) buildCommand(templatePath, workDir, cacheDir string, overlay bool) (name string, args []string) {
	// Per-build --work-dir and --cache-dir keep each build's scratch and package
	// cache isolated under the build root, so concurrent/repeat builds don't share
	// (root-owned) state and cleanup is a single directory removal.
	ictArgs := []string{"build", templatePath, "--work-dir", workDir, "--cache-dir", cacheDir}
	if s.cfg.ConfigPath != "" {
		ictArgs = append(ictArgs, "--config", s.cfg.ConfigPath)
	}

	// Forward the server's own proxy configuration into systemConfig.proxy so
	// images built on a proxied network can still reach the network during
	// first-boot provisioning. These flags unconditionally override whatever
	// systemConfig.proxy a template sets (CLI wins over template, by design
	// of applyCompositionFlagOverrides) — only passed when actually set, so
	// a host with no proxy configured leaves every template's proxy block
	// (or lack of one) untouched. Overlay-mode templates reject proxy
	// overrides, so they get only the host-side environment forwarding below.
	if !overlay {
		for _, p := range proxyEnvNames {
			v := firstEnv(p.names)
			if p.flag == "--no-proxy" {
				v = normalizeNoProxy(v)
			}
			if v != "" {
				ictArgs = append(ictArgs, p.flag, v)
			}
		}
	}

	if s.cfg.Sudo {
		// -n: never prompt; fail fast if passwordless sudo isn't configured.
		// NAME=value assignments ahead of the command set the invoked process's
		// environment directly; sudo strips them from the command it matches
		// against the sudoers rule, so this still resolves to the scoped
		// "<ICTPath> build *" rule (see sudoers.go's env_keep for these
		// variables, which is what lets sudo honor them without SETENV).
		//
		// Only forward a variable that's actually set: sudo rejects an
		// unrecognized NAME=value assignment outright ("not allowed to set
		// the following environment variables") unless the sudoers env_keep
		// rule for it is installed, so an always-present empty NO_PROXY=
		// would break every --sudo build on a host that has no proxy
		// configured and hasn't re-run the sudoers generator for this rule.
		sudoArgs := []string{"-n"}
		for _, p := range proxyEnvNames {
			for _, name := range p.names {
				if v := os.Getenv(name); v != "" {
					sudoArgs = append(sudoArgs, name+"="+v)
				}
			}
		}
		return "sudo", append(append(sudoArgs, s.cfg.ICTBinary), ictArgs...)
	}
	return s.cfg.ICTBinary, ictArgs
}

// firstEnv returns the value of the first set variable among names, checked
// in order (uppercase before lowercase, matching the sudo env_keep order).
func firstEnv(names []string) string {
	for _, name := range names {
		if v := os.Getenv(name); v != "" {
			return v
		}
	}
	return ""
}

// normalizeNoProxy trims whitespace around each comma-separated entry and
// drops empty ones: hosts commonly set NO_PROXY="localhost, 127.0.0.1", but
// systemConfig.proxy.noProxy must not contain whitespace.
func normalizeNoProxy(v string) string {
	var entries []string
	for _, e := range strings.Split(v, ",") {
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	return strings.Join(entries, ",")
}

// redactedCommand renders a build argv for display, logging, and build
// history with credentials masked in proxy flag values and in sudo proxy
// environment assignments. The unredacted argv is only ever passed to exec.
func redactedCommand(name string, args []string) string {
	out := make([]string, 0, len(args)+1)
	out = append(out, name)
	redactNext := false
	for _, a := range args {
		switch {
		case redactNext:
			a = redactProxyValue(a)
			redactNext = false
		case isProxyFlag(a):
			redactNext = true
		default:
			if k, v, ok := strings.Cut(a, "="); ok && isProxyEnvName(k) {
				a = k + "=" + redactProxyValue(v)
			}
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

func isProxyFlag(a string) bool {
	for _, p := range proxyEnvNames {
		if p.flag == a {
			return true
		}
	}
	return false
}

func isProxyEnvName(k string) bool {
	for _, p := range proxyEnvNames {
		if slices.Contains(p.names, k) {
			return true
		}
	}
	return false
}

// redactProxyValue masks the userinfo of a proxy URL and drops any query or
// fragment, either of which can carry credentials. It works on the raw string
// rather than url.Parse so malformed or scheme-less values are masked too;
// everything up to the last '@' is masked so a password containing '/', '?'
// or '#' cannot leak.
func redactProxyValue(v string) string {
	start := 0
	if i := strings.Index(v, "://"); i != -1 {
		start = i + len("://")
	}
	if i := strings.LastIndex(v, "@"); i >= start {
		v = v[:start] + "REDACTED" + v[i:]
	}
	if i := strings.IndexAny(v[start:], "?#"); i != -1 {
		v = v[:start+i] + "?REDACTED"
	}
	return v
}

// runBuild executes the ICT binary, streams its output into the build's log
// buffer, and records the terminal status + artifacts.
func (s *Service) runBuild(b *build, name string, cmdArgs []string) {
	log := logger.Logger()
	// Release the single-build slot only once this function returns — which
	// happens after cmd.Wait() observes the ICT child fully exit (post-teardown),
	// or after a failed cmd.Start where no child was spawned. Either way the next
	// compose can't start while mounts/loop devices may still be tearing down.
	// Ordered to run after b.done is closed (defers run LIFO), so a waiter that
	// unblocks on b.done and immediately re-POSTs still sees the slot as taken
	// until this returns.
	defer s.releaseBuildSlot(b.ID)
	defer b.closeDone()
	// Runs once the child has exited (or failed to start), before the build is
	// reported done.
	defer removeOEPToken(b.tokenFile)

	// ICT builds require root (chroot, mounts), so the build runs under sudo, and
	// from the repo root since ICT resolves config/osv/... relative to cwd. The
	// per-build --work-dir/--cache-dir keep outputs isolated.
	//
	// Echo the command (proxy credentials redacted) so the operator can
	// reproduce it on the shell. This
	// is both logged server-side and pushed as the first build-log line so it
	// surfaces in the UI's Build page over SSE.
	log.Infof("build %s command: %s", b.ID, b.Command)
	b.appendLog("$ " + b.Command)

	cmd := exec.Command(name, cmdArgs...)
	// Run the build in its own process group so a later cancel can signal the
	// whole child tree (sudo → ICT → helpers) with a single kill to -pgid, not
	// just the immediate child.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Merge stdout+stderr into a single stream via one pipe writer shared by both
	// fds. os/exec guards concurrent writes to the same *os.File writer with a
	// lock, so interleaving is safe — unlike assigning cmd.Stderr = cmd.Stdout,
	// which hands both fds the same pipe end and races. A pipe (not
	// CombinedOutput) is required so logs stream line-by-line to SSE as the build
	// runs rather than buffering until it exits.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		b.appendLog(fmt.Sprintf("failed to start build: %v", err))
		b.archiveAndCleanupDelta()
		b.finish(StatusFailed, nil, err.Error())
		_ = pw.Close()
		_ = pr.Close()
		return
	}
	// Record the process-group id now that the child is running. With Setpgid the
	// child is its own group leader, so the group id equals its pid — but read it
	// back with Getpgid rather than assuming pid == pgid: if the child hasn't been
	// placed in its new group yet (or setpgid failed), Getpgid returns the group it
	// is actually in, so we never record — and later signal — a group that isn't the
	// build's. Fall back to the pid only if the lookup fails.
	childPgid := cmd.Process.Pid
	if pg, err := syscall.Getpgid(cmd.Process.Pid); err == nil {
		childPgid = pg
	}
	// A cancel can arrive in the window between the build being tracked as running
	// (in StartBuild) and this point, when pgid was still 0. beginCancel
	// would have transitioned to cancelling but signalCancel(0) could not signal
	// anything. setPgidCheckCancel records the pgid and, atomically under b.mu,
	// reports whether such an early cancel is pending so we can deliver the signal
	// now that we finally have a group to target.
	if pgid, pending := b.setPgidCheckCancel(childPgid); pending {
		if err := s.signalGroup(pgid); err != nil {
			detail := fmt.Sprintf("failed to signal build process group %d: %v", pgid, err)
			b.setResidual(residualCancellation, detail)
			b.appendLog("ERROR " + detail)
			log.Errorf("build %s: %s", b.ID, detail)
		} else {
			b.appendLog("• cancel requested before start completed — signalling now")
		}
	}
	// Wait for the process in a goroutine and close the pipe writer when it
	// exits, so the scanner below sees EOF. The exit error is delivered on
	// waitCh (cmd.Wait is called exactly once, here).
	waitCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = pw.Close()
		waitCh <- err
	}()

	scanner := bufio.NewScanner(pr)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		b.appendLog(scanner.Text())
	}
	// A scanner error (read failure, or a token exceeding the buffer) means the
	// captured log is truncated; record it so a build isn't silently marked
	// successful with incomplete output.
	scanErr := scanner.Err()
	if scanErr != nil {
		b.appendLog(fmt.Sprintf("warning: build log stream error: %v", scanErr))
	}

	waitErr := <-waitCh
	b.archiveAndCleanupDelta()
	if waitErr != nil {
		// Classify the terminal state. A cancel was requested → the child was
		// signalled, so map the signal-terminated / signal-code exits to cancelled;
		// otherwise a non-zero exit is a genuine build failure. We gate on
		// cancelRequested (not the code alone) because we wait on `sudo`, not ICT
		// directly, and sudo doesn't always translate the child's exit cleanly.
		status := classifyExit(waitErr, b.wasCancelRequested())
		log.Warnf("build %s ended (%s): %v", b.ID, status, waitErr)
		// If ICT ran its own teardown but reported leftover mounts/loop devices,
		// surface that as a cleanup-failure so the UI can point the user at manual
		// remediation. (A cancellation-failure — the signal itself failing — is
		// recorded earlier, by Cancel, and takes precedence.)
		if detail := scanResidualCleanup(b.snapshotLogs()); detail != "" {
			b.setResidual(residualCleanup, detail)
		}
		// Surface any partial outputs left on disk so the UI can point at their
		// location on a failed or cancelled compose.
		partial := discoverArtifacts(b.WorkDir)
		b.finish(status, partial, waitErr.Error())
		return
	}
	if scanErr != nil {
		b.finish(StatusFailed, nil, fmt.Sprintf("log stream error: %v", scanErr))
		return
	}

	// Prefer artifacts parsed from ICT's own output (authoritative name+path,
	// and immune to the root-owned output dirs the build creates under sudo).
	// Fall back to scanning the work dir if the output block wasn't found.
	arts := parseArtifacts(b.snapshotLogs())
	if len(arts) == 0 {
		arts = discoverArtifacts(b.WorkDir)
	}

	b.finish(StatusSuccess, arts, "")
}

// finish records the build's terminal status, artifacts, and error under lock,
// persists the buffered logs to a file (so past builds can offer a log download
// without keeping logs in memory), then writes meta.json so the compose history
// reflects the final outcome across restarts.
//
// It reports whether it recorded the terminal state. Recording is single-shot:
// both runBuild's wait path and the cancel watchdog can conclude a build, and
// whichever gets there first owns the outcome — so the watchdog can't relabel a
// build that exited cleanly a moment earlier. Delta cleanup (removing the
// generated file) is deliberately handled by runBuild only after the real child
// exits — see archiveAndCleanupDelta vs archiveMergedTemplate below. A caller
// that reaches a terminal state before that, like the cancel watchdog, must
// still give the UI a correct merged-template artifact; it does so by calling
// archiveMergedTemplate itself before finish, which is safe to do while the
// real child's fate is still unknown.
func (b *build) finish(status BuildStatus, arts []Artifact, errMsg string) bool {
	b.mu.Lock()
	if isTerminal(b.status) {
		b.mu.Unlock()
		return false
	}
	b.status = status
	b.artifacts = arts
	b.errMsg = errMsg
	b.mu.Unlock()

	// Publish the log and the final record as one serialized unit. Nothing that
	// persists concurrently (the shutdown cancel path in particular) can
	// overwrite this with an earlier view of the build — see persist.
	b.persist()
	return true
}

// archiveMergedTemplate resolves a delta-backed build's generated extends delta
// (or materialized base document) into the fully-resolved, redacted template,
// writes it to RootDir/template.yml, and repoints TemplatePath there — without
// touching the source file on TemplatesDir.
//
// This is the subset of archiveAndCleanupDelta that is safe to run even when
// the build's real child process may still be alive — the merge only reads
// files, so it can't race a still-running process, but deleting the delta out
// from under a process that might still have it open could. StartBuild calls
// this before the build even starts running, so the artifact is already
// correct for the entire "composing" duration, not just once the build
// concludes; the cancel watchdog (concludeStalledCancel) uses it again for the
// same reason, so the UI keeps a correct merged-template artifact even though
// a wedged process's fate is unknown. archiveAndCleanupDelta below performs
// the matching deletion once runBuild's wait path confirms the real exit.
func (b *build) archiveMergedTemplate() {
	source := b.DeltaPath
	if source == "" {
		return
	}

	merged, err := config.LoadAndMergeTemplate(source)
	if err != nil {
		logger.Logger().Warnf("build %s: re-resolving delta template for archive failed", b.ID)
		return
	}
	data, err := config.MarshalTemplateYAML(config.RedactSensitiveData(merged))
	if err != nil {
		logger.Logger().Warnf("build %s: marshaling archived template: %v", b.ID, err)
		return
	}
	// Publish atomically. The archive is written more than once per build — once
	// up front, then again when the build concludes (or when the cancel watchdog
	// gives up) — and the download handler reads the published path without any
	// coordination with those writes. Writing in place would truncate the file
	// first, so a download landing mid-rewrite would be served empty or partial
	// YAML under a 200. A rename over the path is atomic, so a reader sees either
	// the previous archive or the new one, never a half-written file.
	archivePath := filepath.Join(b.RootDir, "template.yml")
	if err := writeFileAtomic(archivePath, data, 0o600); err != nil {
		logger.Logger().Warnf("build %s: writing archived template: %v", b.ID, err)
		return
	}
	b.mu.Lock()
	b.TemplatePath = archivePath
	terminal := isTerminal(b.status)
	b.mu.Unlock()
	if terminal {
		if err := b.writeMeta(); err != nil {
			logger.Logger().Warnf("build %s: writing archived template metadata: %v", b.ID, err)
		}
	}
}

// writeFileAtomic writes data to path by staging it in a temporary file in the
// same directory and renaming that into place, so a concurrent reader of path
// sees either the old contents or the new ones — never a truncated or
// half-written file, as an in-place os.WriteFile would expose. Staging in the
// target's own directory keeps the rename within one filesystem, which is what
// makes it atomic.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating staged file: %w", err)
	}
	staged := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(staged) // leave no stray stage behind on failure
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing staged file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("closing staged file: %w", err)
	}
	// CreateTemp always makes 0600; apply the caller's mode explicitly.
	if err = os.Chmod(staged, perm); err != nil {
		return fmt.Errorf("setting staged file mode: %w", err)
	}
	if err = os.Rename(staged, path); err != nil {
		return fmt.Errorf("publishing staged file: %w", err)
	}
	return nil
}

// archiveAndCleanupDelta archives the merged template (see archiveMergedTemplate)
// and then removes the generated delta/base file from TemplatesDir — so the
// download endpoint keeps serving a self-contained file after the delta itself
// is gone. On any archive failure the delta is still removed (the generated
// file must never be left behind), but TemplatePath is left as-is, which then
// 404s on download exactly as an already-missing template would.
//
// Called only from runBuild, after the real child process has been reaped by
// cmd.Wait() (or failed to start) — never from the cancel watchdog, which
// cannot confirm the child has actually exited; see archiveMergedTemplate.
func (b *build) archiveAndCleanupDelta() {
	if b.DeltaPath != "" {
		defer func() { _ = os.Remove(b.DeltaPath) }()
	}
	if b.OpenedPath != "" {
		defer func() { _ = os.Remove(b.OpenedPath) }()
	}
	b.archiveMergedTemplate()
}

// exitCode returns the process exit code carried by a cmd.Wait error, or -1 if
// the error is not an *exec.ExitError (e.g. the process was never started).
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// classifyExit maps a non-nil cmd.Wait error to a terminal status. When a cancel
// was requested, an exit consistent with signal termination is treated as
// cancelled; otherwise every non-zero exit is a failure.
//
// We watch a set of codes rather than only 130 because we wait on `sudo`, not
// ICT directly: ICT's own SIGINT handler exits 130, but if it (or sudo) is
// terminated by the signal instead we see 143 (128+SIGTERM) or 137 (128+SIGKILL),
// and a signal-terminated child reports via WaitStatus.Signaled() with no code
// at all. Any of these, under a requested cancel, is a clean cancellation.
func classifyExit(waitErr error, cancelRequested bool) BuildStatus {
	if !cancelRequested {
		return StatusFailed
	}
	switch exitCode(waitErr) {
	case 130, 143, 137: // 128 + SIGINT / SIGTERM / SIGKILL
		return StatusCancelled
	}
	// A child killed by a signal (not exiting with a code) surfaces as Signaled().
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return StatusCancelled
		}
	}
	// Cancel was requested but the child failed for an unrelated reason before the
	// signal took effect — report the real failure.
	return StatusFailed
}

// residualHeader is the marker ICT logs (at ERROR) when its backstop cleanup
// couldn't release every resource. It is followed by one indented "  - <label>:
// <error>" item per leftover resource, then a WARN line carrying the
// `mount | grep` / `losetup -l` remediation hint. See the residual report in
// cmd/image-composer-tool/build.go's backstop-cleanup defer.
const residualHeader = "residual cleanup issues"

// scanResidualCleanup extracts ICT's residual-cleanup report from a build's log
// buffer. It returns the per-resource items (and the remediation hint that
// follows them) with logger prefixes stripped, or "" when teardown was clean.
//
// The report is parsed as a block anchored on residualHeader rather than by
// keyword-matching individual lines: the item labels are "chroot:<root>" and
// "loop:<dev>" (see runctx registrations), so a leftover *mount* item carries no
// keyword a line-by-line filter could latch onto, and the hint line is logged at
// WARN so it wouldn't pass an ERROR gate either.
func scanResidualCleanup(logs []string) string {
	var hits []string
	inReport := false
	for _, line := range logs {
		msg := strings.TrimRight(stripLogPrefix(line), " \t")
		if !inReport {
			if strings.Contains(strings.ToLower(msg), residualHeader) {
				inReport = true
				// Keep the header itself: it carries the count, and it guarantees a
				// non-empty detail even if the items never made it into the buffer.
				hits = append(hits, strings.TrimSpace(msg))
			}
			continue
		}
		// Inside the report: collect the indented "  - label: err" items, then the
		// remediation hint that closes it. Anything else ends the block (the report
		// is contiguous, so an unrelated line means ICT has moved on).
		trimmed := strings.TrimSpace(msg)
		switch {
		case strings.HasPrefix(trimmed, "- "):
			hits = append(hits, trimmed)
		case strings.Contains(trimmed, "mount | grep") || strings.Contains(trimmed, "losetup -l"):
			hits = append(hits, trimmed)
			inReport = false
		default:
			inReport = false
		}
	}
	return strings.Join(hits, "\n")
}

// stripLogPrefix trims the logger's leading "<ts>\t<LEVEL>\t<source>\t" fields
// from a log line, leaving the message. The prefix is exactly three tab-
// separated fields, so we split off the first three and keep the remainder
// verbatim — including any tabs inside the message itself (LastIndex would drop
// everything up to the message's own last tab). Falls back to the whole line
// when the line has fewer than three tabs (not logger-formatted).
func stripLogPrefix(line string) string {
	if parts := strings.SplitN(line, "\t", 4); len(parts) == 4 {
		return parts[3]
	}
	return line
}

// parseArtifacts extracts the artifact list from ICT's build output. ICT prints
// each artifact as a bullet line with "name (size)" followed by a line holding
// the absolute path:
//
//   - minimal-os-image-ubuntu-26.04.raw.gz (1.13 GB)
//     /home/.../minimal/minimal-os-image-ubuntu-26.04.raw.gz
//
// Log lines carry a leading "<timestamp> INFO ..." prefix from the logger, so we
// match on the bullet and on a path segment rather than line position.
func parseArtifacts(logs []string) []Artifact {
	var out []Artifact
	var pending *Artifact // artifact awaiting its path line

	for _, line := range logs {
		if idx := strings.Index(line, "• "); idx >= 0 {
			rest := strings.TrimSpace(line[idx+len("• "):])
			// Split a trailing " (size)" suffix: keep the filename and the size.
			// ICT prints sizes like "0.01 MB"; normalize so small files show in KB.
			name, size := rest, ""
			if p := strings.LastIndex(rest, " ("); p >= 0 && strings.HasSuffix(rest, ")") {
				name = strings.TrimSpace(rest[:p])
				size = normalizeSize(strings.TrimSpace(rest[p+2 : len(rest)-1]))
			}
			if name != "" {
				out = append(out, Artifact{Name: name, Type: classifyArtifact(name), Size: size})
				pending = &out[len(out)-1]
			}
			continue
		}
		// The path line for the most recent bullet: an absolute path ending in
		// that artifact's name.
		if pending != nil {
			if p := extractPath(line); p != "" && strings.HasSuffix(p, pending.Name) {
				pending.Path = p
				pending = nil
			}
		}
	}
	return out
}

// sortArtifacts puts the images the user asked for first and the SBOM last,
// leaving anything unclassified in between so an SBOM is the final row whatever
// else the build emitted. Applied by snapshot(), so a live completion and a
// reloaded history build list outputs in the same order rather than inheriting
// ICT's log order in one and the directory walk's alphabetical order in the
// other. The sort is stable, so each source's own order survives within a group.
//
// It ranks on the recorded type and deliberately does not re-derive it from the
// name. A build recorded before this change carries whatever the old classifier
// decided — so an old history entry can still list a working file as an image —
// and reclassifying on read would repair that at the cost of the invariant this
// whole change rests on: the type is what the build recorded, never what a later
// reader infers. That also keeps a finished build's reported types from shifting
// underneath it whenever the classifier is extended. A re-run records the
// corrected list; the stale entry is left as the history it is.
func sortArtifacts(arts []Artifact) {
	rank := func(a Artifact) int {
		switch artifact.Type(a.Type) {
		case artifact.TypeImage:
			return 0
		case artifact.TypeSBOM:
			return 2
		default:
			return 1
		}
	}
	slices.SortStableFunc(arts, func(a, b Artifact) int { return rank(a) - rank(b) })
}

// extractPath returns the trailing absolute path on a log line, or "".
func extractPath(line string) string {
	// Logger lines are tab-separated: "<ts>\t<LEVEL>\t<source:line>\t<message>".
	// The path lives in the final field; taking the first "/" would wrongly match
	// the "display/display.go:80" source prefix. Fall back to the whole line when
	// there are no tabs (a bare path line).
	if i := strings.LastIndex(line, "\t"); i >= 0 {
		line = line[i+1:]
	}
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "/") {
		return ""
	}
	return line
}

// classifyArtifact labels an output file by name. It reports whatever the shared
// rules recognise and "unknown" for anything else — this path scrapes ICT's log
// text, so it must report a line it cannot place rather than assume it is an image.
func classifyArtifact(name string) string {
	return string(artifact.Classify(name))
}

// imageBuildDirName is the directory every image-maker writes its outputs into,
// as <workDir>/<providerId>/imagebuild/<systemConfigName>/ — see rawmaker,
// isomaker, initrdmaker, wsl2maker and overlayImageBuildDir, which all build
// that same path.
const imageBuildDirName = "imagebuild"

// discoverArtifacts scans the build work dir for image + SBOM outputs. Used as a
// fallback when ICT's artifact block cannot be parsed from the logs, and to
// surface partial outputs after a failed or cancelled compose.
//
// The search is confined to the imagebuild subtrees rather than the whole work
// dir. The work dir also holds the chroot the build ran in, and the chroot
// contains files that look exactly like outputs: the SBOM is copied into the
// image filesystem at /usr/share/sbom, so an unrestricted walk reported that
// inner copy as a second SBOM, and any .iso or .raw an installed package happens
// to ship as an image. Both are real files of the right shape in the wrong
// place, so no name rule can exclude them — only the location can.
//
// Unlike classifyArtifact this also drops what it cannot recognise: reporting
// unclassified files from a directory scan would bury the real outputs.
func discoverArtifacts(workDir string) []Artifact {
	var out []Artifact
	_ = filepath.WalkDir(workDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// Prune anything that is neither an imagebuild subtree nor on the way
			// to one, so the chroot is never descended into at all.
			if !onImageBuildPath(workDir, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !underImageBuildDir(workDir, path) {
			return nil
		}
		name := d.Name()
		typ := artifact.Classify(name)
		if typ == artifact.TypeUnknown {
			return nil
		}
		size := ""
		if fi, statErr := d.Info(); statErr == nil {
			size = humanSize(fi.Size())
		}
		out = append(out, Artifact{Name: name, Type: string(typ), Path: path, Size: size})
		return nil
	})
	return out
}

// onImageBuildPath reports whether dir is an imagebuild directory, inside one,
// or shallow enough to still be an ancestor of one. It is what lets the walk
// reach <workDir>/<providerId>/imagebuild without descending into the sibling
// chroot directories at the same depth.
func onImageBuildPath(workDir, dir string) bool {
	rel, err := filepath.Rel(workDir, dir)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	segs := strings.Split(rel, string(filepath.Separator))
	for _, s := range segs {
		if s == imageBuildDirName {
			return true
		}
	}
	// Not yet at an imagebuild directory: keep walking only while we are still
	// above the depth one appears at (<providerId>/imagebuild).
	return len(segs) < 2
}

// underImageBuildDir reports whether a file sits inside an imagebuild subtree.
func underImageBuildDir(workDir, file string) bool {
	rel, err := filepath.Rel(workDir, filepath.Dir(file))
	if err != nil {
		return false
	}
	for _, s := range strings.Split(rel, string(filepath.Separator)) {
		if s == imageBuildDirName {
			return true
		}
	}
	return false
}

// humanSize formats a byte count as a short human-readable string, choosing the
// largest unit under which the value is >= 1 (e.g. 12 KB, 4.3 MB, 1.13 GB).
func humanSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	val := float64(n) / float64(div)
	// Whole KB read better without a trailing ".00" (e.g. "12 KB" not "12.00 KB").
	if exp == 0 && val == float64(int64(val)) {
		return fmt.Sprintf("%d KB", int64(val))
	}
	return fmt.Sprintf("%.2f %cB", val, "KMGTPE"[exp])
}

// normalizeSize re-formats a size string that ICT already printed (e.g.
// "0.01 MB", "1.13 GB", "512 B") into a sensible unit, so tiny artifacts don't
// show as "0.01 MB". Unparseable input is returned unchanged.
func normalizeSize(s string) string {
	fields := strings.Fields(s)
	if len(fields) != 2 {
		return s
	}
	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return s
	}
	mult := map[string]float64{
		"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
		"KIB": 1024, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40,
	}
	m, ok := mult[strings.ToUpper(fields[1])]
	if !ok {
		return s
	}
	return humanSize(int64(val * m))
}
