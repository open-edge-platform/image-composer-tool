package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// Executor runs a build somewhere other than this machine's ICT binary.
//
// ict-server always configures one: the Jenkins farm executor (internal/api/farm),
// so POST /builds and its SSE log stream go through it. With Config.Executor nil,
// runBuild would spawn a local ICT CLI and stream its stdout, the path this
// package inherited from the CLI monorepo, which only its tests still exercise.
type Executor interface {
	// Name identifies the executor in the startup banner and in build details.
	Name() string

	// Run drives one build to completion and reports how it ended. It must
	// append log lines through h as they arrive, not in a batch at the end, or
	// the SSE stream will appear hung for the life of the build.
	//
	// Returning a non-nil error means the build could not be run at all; a
	// build that ran and failed should return StatusFailed with a nil error so
	// its logs and partial artifacts are preserved.
	Run(ctx context.Context, h ExecutorHandle) (BuildStatus, []Artifact, error)

	// Cancel asks the executor to stop the build. It may return before the
	// build has actually stopped; Run is expected to return soon afterwards.
	Cancel(ctx context.Context, h ExecutorHandle) error
}

// Recovered is a past build read back from where it ran.
type Recovered struct {
	Status    BuildStatus
	ErrMsg    string
	Log       []string
	Artifacts []Artifact
	// Meta is the executor detail GET /builds/{id}/details shows (worker, build URL).
	Meta map[string]string
}

// ErrStillRunning is returned by Recover for a build that has not finished yet.
var ErrStillRunning = errors.New("build is still running")

// Recoverer is an Executor that can read a past build back from where it ran.
// The service uses it for a build it has neither files nor a stored record for:
// one that finished before records were kept, or one a rollout cut off. The
// build is identified by the worker it was dispatched to, when it was created,
// and the image name it was composed with (empty when unknown).
type Recoverer interface {
	Recover(ctx context.Context, worker string, createdAt time.Time, imageName string) (Recovered, error)
}

// ExecutorHandle is an executor's view of a single build. It deliberately exposes
// no way to set the terminal status: only the value Run returns decides that,
// so there is one path to completion rather than two that can disagree.
type ExecutorHandle interface {
	ID() string
	// TemplatePath is the on-disk template this build runs.
	TemplatePath() string
	// TemplateYAML is that template's contents, which remote executors send to
	// the worker rather than a path the worker cannot read.
	TemplateYAML() (string, error)
	// WorkDir is the per-build directory for outputs.
	WorkDir() string
	// AppendLog publishes one line to the build log and hence to SSE.
	AppendLog(line string)
	// PutMeta records backend-specific detail — Jenkins worker and job URL,
	// container name — for GET /builds/{id}/details.
	PutMeta(key, value string)
	// OEPInstallerToken is the GitHub token entered for this build, for the
	// worker to download the template's systemConfig.oepInstaller files from a
	// private repository; "" when none was entered or the template needs none.
	// An executor must pass it to the worker out of band — never in the
	// template, a log line, or metadata — and must not keep it after Run.
	OEPInstallerToken() string
}

// executorHandle adapts *build to ExecutorHandle.
type executorHandle struct {
	b *build
	s *Service
}

func (h executorHandle) ID() string                { return h.b.ID }
func (h executorHandle) TemplatePath() string      { return h.b.TemplatePath }
func (h executorHandle) WorkDir() string           { return h.b.WorkDir }
func (h executorHandle) OEPInstallerToken() string { return h.b.oepToken }
func (h executorHandle) AppendLog(line string) {
	h.b.appendLog(line)
}

func (h executorHandle) TemplateYAML() (string, error) {
	if h.b.DeltaPath != "" {
		return selfContainedDelta(h.b.DeltaPath)
	}
	data, err := os.ReadFile(h.b.TemplatePath)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// selfContainedDelta folds a generated delta into the curated template it
// extends, so a worker builds this host's template rather than resolving the
// extends path against its own checkout (which may lack the template or hold a
// different version). OS defaults are left out: the worker's ICT applies them.
// Host paths under the templates directory are made relative to it again,
// because the worker writes the file at the root of its own templates directory.
func selfContainedDelta(deltaPath string) (string, error) {
	merged, _, err := config.ResolveAndMergeExtendsChain(deltaPath, nil)
	if err != nil {
		return "", fmt.Errorf("resolving the build's template: %w", err)
	}
	merged.Extends = ""
	data, err := config.MarshalTemplateYAML(merged)
	if err != nil {
		return "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	pruneEmpty(&doc)
	if data, err = yaml.Marshal(&doc); err != nil {
		return "", err
	}
	if yaml.Unmarshal(data, &map[string]any{}) != nil {
		data = invalidBlockScalarHeader.ReplaceAll(data, []byte("$1$2\n"))
	}
	root, err := filepath.Abs(filepath.Dir(deltaPath))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), root+string(filepath.Separator), ""), nil
}

// invalidBlockScalarHeader matches the indent indicators yaml.v3 can emit
// invalidly ("|4-"); config.MarshalTemplateYAML applies the same fix.
var invalidBlockScalarHeader = regexp.MustCompile(`(: \|)\d+([+-]?)\n`)

// pruneEmpty drops mapping entries whose value is an empty string, an empty
// list, or a map left empty after pruning. The config structs marshal every
// unset field, and some of those zero values (an empty bootType) are not valid
// template input; ICT reads an absent field and an empty one alike.
func pruneEmpty(n *yaml.Node) bool {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			pruneEmpty(c)
		}
		return false
	case yaml.MappingNode:
		kept := n.Content[:0]
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !pruneEmpty(n.Content[i+1]) {
				kept = append(kept, n.Content[i], n.Content[i+1])
			}
		}
		n.Content = kept
		return len(kept) == 0
	case yaml.SequenceNode:
		kept := n.Content[:0]
		for _, c := range n.Content {
			if c.Kind != yaml.MappingNode || !pruneEmpty(c) {
				kept = append(kept, c)
			}
		}
		n.Content = kept
		return len(kept) == 0
	case yaml.ScalarNode:
		return n.Tag == "!!null" || (n.Tag == "!!str" && n.Value == "")
	}
	return false
}

func (h executorHandle) PutMeta(key, value string) {
	h.b.putMeta(key, value)
	// Saved now rather than when the build ends, so a build a rollout cuts off
	// still names the worker it ran on and can be recovered from it.
	if key == "worker" && h.s != nil {
		h.s.record(h.b)
	}
}

// runViaExecutor drives one build through the configured Executor and records
// the same terminal state the local path would: status, artifacts, log file.
//
// It is deliberately the only place that knows an executor exists, so the rest
// of the service — history, SSE, details, cancel bookkeeping — is shared by both
// backends rather than duplicated per backend.
func (s *Service) runViaExecutor(b *build) {
	log := logger.Logger()
	ex := s.cfg.Executor
	b.putMeta("executor", ex.Name())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.setExecutorCancel(b.ID, cancel)
	defer s.clearExecutorCancel(b.ID)

	// Without this the build reports not-started for its whole life: the local
	// path leaves not-started only when it records the child's process group,
	// and an executor never has one.
	b.markRunning()

	status, arts, err := ex.Run(ctx, executorHandle{b: b, s: s})
	// finish() does not remove the generated delta, so the executor path must.
	b.archiveAndCleanupDelta()

	var errMsg string
	if err != nil {
		errMsg = err.Error()
		// A build that ran and failed reports StatusFailed with a nil error; a
		// non-nil error means it could not be run at all. Only override the status
		// when the executor left it unset, so a cancelled build stays cancelled.
		if status == "" {
			status = StatusFailed
		}
		log.Warnf("build %s: %s executor: %v", b.ID, ex.Name(), err)
	}
	if status == "" {
		status = StatusFailed
		errMsg = "executor returned no status"
	}
	if b.wasCancelRequested() && status == StatusFailed {
		// A cancel that lands mid-build usually surfaces as a non-zero exit; prefer
		// the user's intent over the symptom, matching classifyExit on the local path.
		status = StatusCancelled
	}

	b.finish(status, arts, errMsg)
	if err := b.writeMeta(); err != nil {
		log.Warnf("build %s: writing meta: %v", b.ID, err)
	}
	s.record(b)
}

// setExecutorCancel records the cancel func for an in-flight executor build so
// CancelBuild can stop it. The local path signals a process group instead.
func (s *Service) setExecutorCancel(id string, cancel context.CancelFunc) {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	if s.executorCancels == nil {
		s.executorCancels = make(map[string]context.CancelFunc)
	}
	s.executorCancels[id] = cancel
}

func (s *Service) clearExecutorCancel(id string) {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	delete(s.executorCancels, id)
}

func (s *Service) executorCancel(id string) context.CancelFunc {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	return s.executorCancels[id]
}
