// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Jenkins dispatch path. The UI's "Build Image" button in this fork does NOT
// invoke the local ICT binary -- it fans a build out to one of N sibling
// Jenkins workers (worker-01..worker-NN) under a folder we call the "workers
// path" (default: ict-farm/workers). Selection is free-first, random fallback.
//
// The dispatch handler:
//
//	1. Lists jobs under ${JenkinsWorkersPath}, filters to the worker-* prefix,
//	   picks a currently-idle one at random (or, if all busy, a fully random one).
//	2. POSTs buildWithParameters with TEMPLATE_YAML set from the request body.
//	   Every other configured parameter is deliberately OMITTED so Jenkins uses
//	   the worker's per-parameter defaults -- see farm/pipelines/.
//	3. Reads back the Location header (a queue item URL) and polls it until
//	   Jenkins assigns a build number (executable.number).
//	4. Tails ${buildURL}/logText/progressiveText via the X-Text-Size /
//	   X-More-Data offset protocol and appends each line to the in-memory
//	   build's log buffer. The existing SSE handler at
//	   /api/v1/builds/{id}/logs then relays those lines to the browser,
//	   with the event names "log" / "complete" / "error".
//	5. On termination, fetches artifacts[] and rewrites each into an
//	   {Name, Type, URL} triple so the UI's artifact-download link can point
//	   straight at Jenkins' /artifact/<relPath> endpoint.
//
// CSRF crumb: not needed with an API token (jenkins.io CSRF Protection page:
// "Requests authenticating with an API token are exempt from CSRF protection").
// The token replaces both auth + crumb.

package farm

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
)

// validateDispatchYAML parses the dispatched template and validates it against
// the UserTemplate half of os-image-template.schema.json — the same check
// `image-composer-tool validate` performs. Returns a message safe to hand back
// to the browser (schema errors name the offending JSON pointer, which is what
// the operator needs to fix the template).
func validateDispatchYAML(body string) error {
	jsonBytes, err := yaml.YAMLToJSON([]byte(body))
	if err != nil {
		return fmt.Errorf("template is not valid YAML: %w", err)
	}
	if err := validate.ValidateUserTemplateJSON(jsonBytes); err != nil {
		return fmt.Errorf("template failed schema validation: %w", err)
	}
	return nil
}

// artifactoryEcho catches the PUBLISH stage's marker line, e.g.:
//
//	Artefacts published to: https://artifacts.example.com/artifactory/…/
//
// so the UI can render the URL as a first-class hyperlink in the Build
// Status card. Matches British (Artefact) and American (Artifact) spellings,
// with or without a plural s, case-insensitively. \S already excludes \r.
var artifactoryEcho = regexp.MustCompile(`(?i)Art[ei]facts?\s+published\s+to:\s+(https?://\S+)`)

// artifactoryTarget catches artifactory-upload.sh's own directory echo:
//
//	==> Target:      https://artifacts.example.com/artifactory/…/
//
// Same URL as artifactoryEcho's, but printed before the uploads rather than
// after them, so the UI's Artifactory link lands a minute or two sooner.
var artifactoryTarget = regexp.MustCompile(`(?i)==>\s+Target:\s+(https?://\S+)`)

// publishedFileEcho catches artifactory-upload.sh's per-file echo:
//
//	"  + minimal-desktop-ubuntu-24.04.raw.gz (3663831040 bytes, sha256=ab12…)"
//
// This is the ONLY place the image filename appears in a machine-readable
// form — the pipeline archives just UPLOAD-MANIFEST.txt and the ICT log with
// Jenkins, so the image itself is invisible to the artifacts REST API.
//
// Deliberately NOT ^-anchored: Jenkins' timestamps() prefixes every console
// line with "[<ISO8601>] ". The 64-hex-digit sha256 group makes a false
// positive implausible without the anchor.
var publishedFileEcho = regexp.MustCompile(`\+\s+(\S+)\s+\((\d+)\s+bytes,\s+sha256=([0-9a-f]{64})\)`)

// jenkinsClient is a thin HTTP client over the Jenkins REST API. All calls use
// HTTP Basic auth with the configured user + API token.
type jenkinsClient struct {
	base        string // e.g. https://jenkins.example.com/farm
	user        string
	token       string
	workersPath string       // e.g. "ict-farm/workers"
	http        *http.Client // owns its own client so we can set a per-request timeout
}

// newJenkinsClient constructs the client, or returns nil if the required config
// is missing -- callers must check and refuse to serve the Jenkins routes.
func newJenkinsClient(cfg Config) *jenkinsClient {
	if cfg.JenkinsURL == "" || cfg.JenkinsUser == "" || cfg.JenkinsToken == "" {
		return nil
	}
	base := strings.TrimRight(cfg.JenkinsURL, "/")
	workers := strings.Trim(cfg.JenkinsWorkersPath, "/")
	if workers == "" {
		workers = "ict-farm/workers"
	}
	return &jenkinsClient{
		base:        base,
		user:        cfg.JenkinsUser,
		token:       cfg.JenkinsToken,
		workersPath: workers,
		http:        &http.Client{Timeout: 30 * time.Second},
	}
}

// folderURL builds the Jenkins URL for the workers folder itself.
//
//	ict-farm/workers -> {base}/job/ict-farm/job/workers/
func (j *jenkinsClient) folderURL() string {
	segs := strings.Split(j.workersPath, "/")
	var b strings.Builder
	b.WriteString(j.base)
	for _, s := range segs {
		b.WriteString("/job/")
		b.WriteString(url.PathEscape(s))
	}
	b.WriteString("/")
	return b.String()
}

// encodeRelativePath percent-encodes each "/"-separated segment of a Jenkins
// artifact relativePath so filenames with spaces / '#' / '?' / '+' / unicode
// don't produce malformed URLs when appended after ".../artifact/". Preserves
// the forward slashes between segments.
func encodeRelativePath(rel string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// jobURL builds the Jenkins URL for a specific worker job within the workers
// folder. name is the leaf job name (e.g. "worker-01").
func (j *jenkinsClient) jobURL(name string) string {
	return j.folderURL() + "job/" + url.PathEscape(name) + "/"
}

// do runs an authenticated request. Basic auth is set on every call; the
// caller supplies any extra headers.
func (j *jenkinsClient) do(req *http.Request) (*http.Response, error) {
	req.SetBasicAuth(j.user, j.token)
	req.Header.Set("Accept-Charset", "utf-8")
	return j.http.Do(req)
}

// jenkinsJob is one entry from the workers-folder listing.
type jenkinsJob struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Color string `json:"color"` // ends in "_anime" while a build is in progress
}

type jenkinsJobList struct {
	Jobs []jenkinsJob `json:"jobs"`
}

// listWorkers returns every "worker-*" job under the workers folder. Jenkins'
// `color` field ends in `_anime` while a build is running -- we return both so
// the picker can prefer idle workers but still fall back.
func (j *jenkinsClient) listWorkers(ctx context.Context) ([]jenkinsJob, error) {
	u := j.folderURL() + "api/json?tree=jobs%5Bname%2Curl%2Ccolor%5D"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := j.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("list workers: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out jenkinsJobList
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode workers list: %w", err)
	}
	filtered := make([]jenkinsJob, 0, len(out.Jobs))
	for _, jb := range out.Jobs {
		if strings.HasPrefix(jb.Name, "worker-") && !strings.HasPrefix(jb.Color, "disabled") {
			filtered = append(filtered, jb)
		}
	}
	return filtered, nil
}

// pickWorker returns one worker job by the "free-first, random fallback" rule:
// prefer any whose `color` doesn't end in `_anime` (idle), else pick uniformly
// at random across all eligible workers. Returns an error only when the fleet
// is empty.
func pickWorker(all []jenkinsJob) (jenkinsJob, error) {
	if len(all) == 0 {
		return jenkinsJob{}, errors.New("no worker jobs found under the configured workers path")
	}
	idle := make([]jenkinsJob, 0, len(all))
	for _, w := range all {
		if !strings.HasSuffix(w.Color, "_anime") {
			idle = append(idle, w)
		}
	}
	pool := idle
	if len(pool) == 0 {
		pool = all
	}
	return pool[cryptoRandIntn(len(pool))], nil
}

// cryptoRandIntn returns a uniformly-random int in [0, n). Uses crypto/rand so
// the picker is deterministic-free across restarts (math/rand seeded from time
// would be fine here too; crypto/rand just removes one line of ceremony and
// avoids the debate).
func cryptoRandIntn(n int) int {
	if n <= 1 {
		return 0
	}
	nBig, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(nBig.Int64())
}

// trigger POSTs buildWithParameters to the picked worker with just TEMPLATE_YAML.
// Every other configured parameter is omitted so the worker's declared defaults
// apply -- see farm/pipelines/ and farm/config/farm.yaml. Returns the
// queue item URL from the Location header.
func (j *jenkinsClient) trigger(ctx context.Context, workerName, yaml, oepToken string) (queueURL string, err error) {
	form := url.Values{}
	form.Set("TEMPLATE_YAML", yaml)
	if oepToken != "" {
		// A password parameter on the worker job: Jenkins masks it on the build
		// page and in the API. It travels beside the template, never inside it.
		form.Set(oepTokenParam, oepToken)
	}

	u := j.jobURL(workerName) + "buildWithParameters"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")

	resp, err := j.do(req)
	if err != nil {
		return "", fmt.Errorf("trigger %s: %w", workerName, err)
	}
	defer resp.Body.Close()
	// Modern Jenkins returns 201 Created + Location. Very old (<1.519) returned
	// 302; accept either. Anything else is a real error.
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("trigger %s: HTTP %d: %s", workerName, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("trigger %s: missing Location header", workerName)
	}
	return loc, nil
}

// jenkinsQueueItem models the fields of a queue item we care about.
type jenkinsQueueItem struct {
	ID         int    `json:"id"`
	Cancelled  bool   `json:"cancelled"`
	Why        string `json:"why"`
	Executable *struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
	} `json:"executable"`
}

// waitForBuild polls a queue item URL until Jenkins assigns a build number or
// the item is cancelled. Returns the build URL + build number.
//
// The waitCtx is expected to include a deadline; we do not enforce a hard
// timeout inside this function. A busy fleet can leave an item queued
// arbitrarily long.
func (j *jenkinsClient) waitForBuild(waitCtx context.Context, queueURL string, onWait func(reason string)) (buildURL string, buildNumber int, err error) {
	u := strings.TrimRight(queueURL, "/") + "/api/json?tree=id%2Ccancelled%2Cwhy%2Cexecutable%5Bnumber%2Curl%5D"
	// Poll every 1 s. The queue item URL is guaranteed to resolve for 5
	// minutes after the item leaves the queue, so we don't have to be clever
	// about switching endpoints mid-wait.
	tick := time.NewTicker(1 * time.Second)
	defer tick.Stop()
	lastWhy := ""
	for {
		req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, u, nil)
		if err != nil {
			return "", 0, err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := j.do(req)
		if err != nil {
			return "", 0, err
		}
		// A non-200 (typically 404 after the 5-min queue-item retention
		// window, or a 502 from the reverse proxy) means we can't make
		// forward progress on this queue item -- surface it instead of
		// looping on a garbage-decoded empty struct.
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return "", 0, fmt.Errorf("queue item poll: HTTP %d: %s",
				resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var item jenkinsQueueItem
		derr := json.NewDecoder(resp.Body).Decode(&item)
		resp.Body.Close()
		if derr != nil {
			return "", 0, fmt.Errorf("decode queue item: %w", derr)
		}
		if item.Cancelled {
			return "", 0, errors.New("queue item was cancelled before execution")
		}
		if item.Executable != nil && item.Executable.Number != 0 {
			return strings.TrimRight(item.Executable.URL, "/") + "/", item.Executable.Number, nil
		}
		if onWait != nil && item.Why != "" && item.Why != lastWhy {
			onWait(item.Why)
			lastWhy = item.Why
		}
		select {
		case <-waitCtx.Done():
			return "", 0, waitCtx.Err()
		case <-tick.C:
		}
	}
}

// jenkinsRun models the fields of a build we care about while polling.
type jenkinsRun struct {
	Building bool   `json:"building"`
	Result   string `json:"result"` // "SUCCESS" | "FAILURE" | "UNSTABLE" | "ABORTED" | "NOT_BUILT"
}

func (j *jenkinsClient) getRun(ctx context.Context, buildURL string) (jenkinsRun, error) {
	u := buildURL + "api/json?tree=building%2Cresult"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return jenkinsRun{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := j.do(req)
	if err != nil {
		return jenkinsRun{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return jenkinsRun{}, fmt.Errorf("get run: HTTP %d", resp.StatusCode)
	}
	var run jenkinsRun
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		return jenkinsRun{}, fmt.Errorf("decode run: %w", err)
	}
	return run, nil
}

// stopBuild issues Jenkins' graceful abort on a running build. Jenkins
// responds with a 302 redirect to the build page — the actual worker
// shutdown is asynchronous on Jenkins' side. Returns nil on 200/302/204;
// wraps any other status code with the response body (up to 4 KiB) for
// diagnostics.
//
// This is the /stop endpoint (not /term or /kill) — see
// https://www.jenkins.io/doc/book/using/aborting-a-build/ — the least
// forceful of the three, and the right one for a UI "Stop" button.
// /term is intended as a follow-up if /stop hangs; /kill is a last
// resort. Callers who need escalation should retry with /term after
// waiting.
func (j *jenkinsClient) stopBuild(ctx context.Context, buildURL string) error {
	if buildURL == "" {
		return fmt.Errorf("stop build: empty buildURL (build not yet dispatched?)")
	}
	u := strings.TrimRight(buildURL, "/") + "/stop"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	// Some Jenkins versions want a content type on POST even without a body.
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := j.do(req)
	if err != nil {
		return fmt.Errorf("stop build: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusFound, http.StatusNoContent:
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("stop build: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

// jenkinsArtifact mirrors one entry of a build's artifacts[] array.
type jenkinsArtifact struct {
	FileName     string `json:"fileName"`
	RelativePath string `json:"relativePath"`
}

// listArtifacts returns the archived artifact list for a completed build.
func (j *jenkinsClient) listArtifacts(ctx context.Context, buildURL string) ([]jenkinsArtifact, error) {
	u := buildURL + "api/json?tree=artifacts%5BfileName%2CrelativePath%5D"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := j.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list artifacts: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Artifacts []jenkinsArtifact `json:"artifacts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode artifacts: %w", err)
	}
	return out.Artifacts, nil
}

// fetchProgressiveText makes a single progressiveText call. Returns the new
// bytes, the next-offset to poll with, and whether the log writer is still open.
func (j *jenkinsClient) fetchProgressiveText(ctx context.Context, buildURL string, offset int64) (chunk []byte, nextOffset int64, more bool, err error) {
	u := fmt.Sprintf("%slogText/progressiveText?start=%d", buildURL, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, offset, false, err
	}
	resp, err := j.do(req)
	if err != nil {
		return nil, offset, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, offset, false, fmt.Errorf("progressiveText: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, offset, false, err
	}
	// Advance the offset. Normally we trust Jenkins' X-Text-Size header (which
	// is the new cumulative byte offset). If the header is missing or
	// unparseable -- e.g. a reverse proxy stripped X-* headers -- fall back to
	// advancing by the chunk length so the caller doesn't re-fetch the same
	// range on the next tick and duplicate every log line forever.
	next := offset + int64(len(body))
	if s := resp.Header.Get("X-Text-Size"); s != "" {
		if v, perr := strconv.ParseInt(s, 10, 64); perr == nil && v >= offset {
			next = v
		}
	}
	// X-More-Data is present with value "true" while the writer is open.
	// Absent (== not "true") means we've hit the final chunk.
	more = resp.Header.Get("X-More-Data") == "true"
	return body, next, more, nil
}

// --- HTTP handlers ---

// jenkinsDispatchRequest is the incoming POST body from the browser.
