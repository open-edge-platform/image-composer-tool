// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package farm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// recoverWindow bounds how long after its creation a build may have started on
// its worker: it can wait in the queue behind another build, but not for days.
const recoverWindow = 24 * time.Hour

var _ service.Recoverer = (*Executor)(nil)

// jenkinsBuildRef is one entry of a worker job's build list.
type jenkinsBuildRef struct {
	Number    int    `json:"number"`
	URL       string `json:"url"`
	Timestamp int64  `json:"timestamp"` // start time, ms since the epoch
	Building  bool   `json:"building"`
	Result    string `json:"result"`
}

// Recover reads a past build back from its worker: the console as the build
// log, the artifacts published from it and the result Jenkins recorded. The
// build is the worker's first one started at or after createdAt whose
// TEMPLATE_YAML names imageName (any, when imageName is empty) and was not
// dispatched by another environment. A run with no environment marker still
// matches: it was dispatched before marking existed, for example a build in
// flight while this version rolled out.
func (e *Executor) Recover(ctx context.Context, worker string, createdAt time.Time, imageName string) (service.Recovered, error) {
	runs, err := e.client.listRuns(ctx, worker)
	if err != nil {
		return service.Recovered{}, fmt.Errorf("listing %s builds: %w", worker, err)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Timestamp < runs[j].Timestamp })
	from := createdAt.Add(-time.Minute) // clock skew between this host and Jenkins
	to := createdAt.Add(recoverWindow)
	for _, r := range runs {
		started := time.UnixMilli(r.Timestamp)
		if started.Before(from) || started.After(to) {
			continue
		}
		if imageName != "" || e.env != "" {
			doc, err := e.client.templateParam(ctx, r.URL)
			if err != nil {
				return service.Recovered{}, err
			}
			if imageName != "" && templateImageName(doc) != imageName {
				continue
			}
			if env := templateEnvironment(doc); env != "" && env != e.env {
				continue
			}
		}
		if r.Building {
			return service.Recovered{}, service.ErrStillRunning
		}
		return e.readRun(ctx, worker, r)
	}
	return service.Recovered{}, fmt.Errorf("no build on %s matches one created at %s", worker, createdAt.Format(time.RFC3339))
}

// readRun turns a finished Jenkins build into what Run would have reported.
func (e *Executor) readRun(ctx context.Context, worker string, r jenkinsBuildRef) (service.Recovered, error) {
	console, err := e.client.readConsole(ctx, r.URL)
	if err != nil {
		return service.Recovered{}, fmt.Errorf("reading the console of %s: %w", r.URL, err)
	}
	scraper := newArtifactScraper()
	var lines []string
	if text := strings.TrimSuffix(string(console), "\n"); text != "" {
		for _, line := range strings.Split(text, "\n") {
			line = normaliseConsoleLine(line)
			scraper.observe(line)
			lines = append(lines, line)
		}
	}
	meta := map[string]string{
		"executor":    e.Name(),
		"worker":      worker,
		"jobUrl":      e.client.jobURL(worker),
		"buildUrl":    strings.TrimRight(r.URL, "/") + "/cloudbees-pipeline-explorer/",
		"rawBuildUrl": r.URL,
		"buildNumber": strconv.Itoa(r.Number),
	}
	if u := scraper.artifactoryURL(); u != "" {
		meta["artifactoryUrl"] = u
	}
	out := service.Recovered{Log: lines, Artifacts: scraper.artifacts(), Meta: meta}
	switch strings.ToUpper(r.Result) {
	case "SUCCESS":
		out.Status = service.StatusSuccess
	case "ABORTED":
		out.Status = service.StatusCancelled
	default:
		out.Status = service.StatusFailed
		out.ErrMsg = "build service reported " + r.Result
	}
	return out, nil
}

// templateImageName returns the image.name of a dispatched template.
func templateImageName(doc string) string {
	var t struct {
		Image struct {
			Name string `yaml:"name"`
		} `yaml:"image"`
	}
	if yaml.Unmarshal([]byte(doc), &t) != nil {
		return ""
	}
	return t.Image.Name
}

// listRuns returns a worker job's most recent builds.
func (j *jenkinsClient) listRuns(ctx context.Context, worker string) ([]jenkinsBuildRef, error) {
	var out struct {
		Builds []jenkinsBuildRef `json:"builds"`
	}
	u := j.jobURL(worker) + "api/json?tree=builds%5Bnumber%2Curl%2Ctimestamp%2Cbuilding%2Cresult%5D%7B0%2C100%7D"
	if err := j.getJSON(ctx, u, &out); err != nil {
		return nil, err
	}
	return out.Builds, nil
}

// templateParam returns the TEMPLATE_YAML a build was triggered with.
func (j *jenkinsClient) templateParam(ctx context.Context, buildURL string) (string, error) {
	var out struct {
		Actions []struct {
			Parameters []struct {
				Name  string `json:"name"`
				Value any    `json:"value"`
			} `json:"parameters"`
		} `json:"actions"`
	}
	if err := j.getJSON(ctx, buildURL+"api/json?tree=actions%5Bparameters%5Bname%2Cvalue%5D%5D", &out); err != nil {
		return "", err
	}
	for _, a := range out.Actions {
		for _, p := range a.Parameters {
			if p.Name == "TEMPLATE_YAML" {
				s, _ := p.Value.(string)
				return s, nil
			}
		}
	}
	return "", nil
}

// readConsole returns a finished build's whole console.
func (j *jenkinsClient) readConsole(ctx context.Context, buildURL string) ([]byte, error) {
	var out []byte
	var offset int64
	for {
		chunk, next, more, err := j.fetchProgressiveText(ctx, buildURL, offset)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		if !more || next == offset {
			return out, nil
		}
		offset = next
	}
}

// getJSON GETs a Jenkins API URL and decodes the response into v.
func (j *jenkinsClient) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := j.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s: HTTP %d: %s", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
