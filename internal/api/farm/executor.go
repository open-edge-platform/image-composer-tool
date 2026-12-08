// Package farm dispatches image builds to a farm of Jenkins workers.
//
// It implements service.Executor, so POST /builds, the SSE log stream and the
// build history work the same for every build; the farm is where the work
// happens.
//
// The farm is a *dispatch* mechanism, not a build system. A worker's whole job
// is to run one privileged container; picking a worker is how we get a machine
// that is allowed to do that, nothing more.
package farm

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// Config holds the farm's connection settings.
type Config struct {
	JenkinsURL         string
	JenkinsUser        string
	JenkinsToken       string
	JenkinsWorkersPath string
	// Environment names this deployment (e.g. "production") when several share
	// the worker pool. It is stamped on every dispatched template so Recover
	// never claims another deployment's build. Empty disables the stamp.
	Environment string
}

// Enabled reports whether all three credentials are present. Without them the
// server must not advertise farm dispatch.
func (c Config) Enabled() bool {
	return c.JenkinsURL != "" && c.JenkinsUser != "" && c.JenkinsToken != ""
}

// Executor runs builds on the Jenkins worker farm.
type Executor struct {
	client *jenkinsClient
	// runs maps build id to the Jenkins build URL, so Cancel can stop a build
	// that Run has already resolved a build number for.
	runs *runRegistry
	env  string
}

// New returns an Executor, or nil when the farm is not configured.
func New(cfg Config) *Executor {
	c := newJenkinsClient(cfg)
	if c == nil {
		return nil
	}
	return &Executor{client: c, runs: newRunRegistry(), env: cfg.Environment}
}

// Name identifies this executor in the startup banner and build details.
func (e *Executor) Name() string { return "jenkins-farm" }

// Run picks an idle worker, triggers it with the template, and streams the
// worker's console log back into the build until the job finishes.
func (e *Executor) Run(ctx context.Context, h service.ExecutorHandle) (service.BuildStatus, []service.Artifact, error) {
	log := logger.Logger()

	yaml, err := h.TemplateYAML()
	if err != nil {
		return service.StatusFailed, nil, fmt.Errorf("reading template: %w", err)
	}

	// 1) Pick a worker. Free-first, random fallback — see pickWorker.
	workers, err := e.client.listWorkers(ctx)
	if err != nil {
		return service.StatusFailed, nil, fmt.Errorf("listing workers: %w", err)
	}
	worker, err := pickWorker(workers)
	if err != nil {
		return service.StatusFailed, nil, err
	}
	h.PutMeta("worker", worker.Name)
	h.PutMeta("jobUrl", e.client.jobURL(worker.Name))
	h.AppendLog(fmt.Sprintf("[dispatcher] Picked worker %s (%s)", worker.Name, worker.Color))

	// 2) Trigger it.
	queueURL, err := e.client.trigger(ctx, worker.Name, stampEnvironment(yaml, e.env), h.OEPInstallerToken())
	if err != nil {
		return service.StatusFailed, nil, fmt.Errorf("triggering %s: %w", worker.Name, err)
	}
	h.PutMeta("queueUrl", queueURL)

	// 3) Wait for Jenkins to assign a build number.
	buildURL, buildNum, err := e.client.waitForBuild(ctx, queueURL, func(why string) {
		h.AppendLog("[dispatcher] Waiting: " + why)
	})
	if err != nil {
		return service.StatusFailed, nil, fmt.Errorf("waiting for build: %w", err)
	}
	e.runs.set(h.ID(), buildURL)
	defer e.runs.clear(h.ID())

	// Point at the pipeline-explorer view: it shows per-stage logs and timings
	// inline, which is what an operator actually wants from a "logs" link. If the
	// plugin is absent the path 404s cleanly and Jenkins redirects to the build root.
	explorer := strings.TrimRight(buildURL, "/") + "/cloudbees-pipeline-explorer/"
	h.PutMeta("buildUrl", explorer)
	h.PutMeta("rawBuildUrl", buildURL)
	h.PutMeta("buildNumber", fmt.Sprintf("%d", buildNum))
	h.AppendLog(fmt.Sprintf("[dispatcher] Executing as build #%d — %s", buildNum, explorer))

	// 4) Tail the console log until the writer closes.
	scraper := newArtifactScraper()
	if err := e.tail(ctx, h, buildURL, scraper); err != nil {
		return service.StatusFailed, scraper.artifacts(), err
	}

	// 5) Read the final result Jenkins recorded.
	run, err := e.client.getRun(ctx, buildURL)
	if err != nil {
		log.Warnf("build %s: reading final state: %v", h.ID(), err)
		h.AppendLog(fmt.Sprintf("[dispatcher] could not read final build state: %v", err))
		return service.StatusFailed, scraper.artifacts(), err
	}
	if u := scraper.artifactoryURL(); u != "" {
		h.PutMeta("artifactoryUrl", u)
	}

	switch strings.ToUpper(run.Result) {
	case "SUCCESS":
		return service.StatusSuccess, scraper.artifacts(), nil
	case "ABORTED":
		return service.StatusCancelled, scraper.artifacts(), nil
	default:
		return service.StatusFailed, scraper.artifacts(),
			fmt.Errorf("build service reported %s", run.Result)
	}
}

// jenkinsTimestampPrefix matches the prefix Jenkins prepends to every console
// line because the worker pipeline enables the `timestamps()` option. ICT timestamps
// its own output already, so passing it through gives every line two clocks a
// few hundred milliseconds apart:
//
//	[2026-09-04T11:36:46.820Z] 2026-09-04T11:36:46.698Z\tINFO\tdebutils/verify.go:150\t...
//
// The Jenkins one is the less useful of the two — it records when the line
// reached the controller, not when the work happened — so that is the one to go.
var jenkinsTimestampPrefix = regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2}T[\d:.]+Z?\]\s`)

// normaliseConsoleLine makes one raw console line fit to display.
func normaliseConsoleLine(line string) string {
	// Jenkins' console is CRLF, so splitting on \n leaves a trailing \r. That is
	// not cosmetic: the UI treats text after the last \r as the survivor of a
	// progress-bar overwrite, so a line ending in one renders as empty and the
	// whole worker log looks like it never arrived.
	line = strings.TrimSuffix(line, "\r")
	return jenkinsTimestampPrefix.ReplaceAllString(line, "")
}

// tail streams the worker's console output into the build log, reassembling
// lines across chunk boundaries so a partial line is never published.
func (e *Executor) tail(ctx context.Context, h service.ExecutorHandle, buildURL string, scraper *artifactScraper) error {
	log := logger.Logger()
	var offset int64
	var partial strings.Builder

	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()

	// One transient failure (network blip, a 502 from the reverse proxy) must not
	// tear down a build that is still running on Jenkins.
	const maxConsecutiveErrs = 5
	consecErrs := 0

	for {
		chunk, next, more, err := e.client.fetchProgressiveText(ctx, buildURL, offset)
		if err != nil {
			consecErrs++
			log.Warnf("build %s: progressiveText error (%d/%d): %v", h.ID(), consecErrs, maxConsecutiveErrs, err)
			if consecErrs >= maxConsecutiveErrs {
				h.AppendLog(fmt.Sprintf("[dispatcher] log stream error: %v", err))
				return err
			}
			select {
			case <-ctx.Done():
				h.AppendLog("[dispatcher] cancelled")
				return ctx.Err()
			case <-poll.C:
			}
			continue
		}
		consecErrs = 0

		if len(chunk) > 0 {
			partial.Write(chunk)
			str := partial.String()
			if nl := strings.LastIndexByte(str, '\n'); nl >= 0 {
				for _, line := range strings.Split(str[:nl], "\n") {
					line = normaliseConsoleLine(line)
					scraper.observe(line)
					h.AppendLog(line)
				}
				remainder := str[nl+1:]
				partial.Reset()
				partial.WriteString(remainder)
			}
		}
		offset = next

		if !more {
			if partial.Len() > 0 {
				tail := normaliseConsoleLine(partial.String())
				scraper.observe(tail)
				h.AppendLog(tail)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			h.AppendLog("[dispatcher] cancelled")
			return ctx.Err()
		case <-poll.C:
		}
	}
}

// Cancel stops the Jenkins build. Jenkins runs the job's own teardown, so this
// is a request to stop rather than a kill.
func (e *Executor) Cancel(ctx context.Context, h service.ExecutorHandle) error {
	buildURL, ok := e.runs.get(h.ID())
	if !ok {
		// Still queued: Run's context cancel is the only lever, and the service
		// trips that for us.
		return nil
	}
	return e.client.stopBuild(ctx, buildURL)
}
