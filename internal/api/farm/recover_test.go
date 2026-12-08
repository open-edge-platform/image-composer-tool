// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package farm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// fakeRun is one build of the fake worker job.
type fakeRun struct {
	number   int
	started  time.Time
	building bool
	result   string
	image    string
	env      string // environment marker on the dispatched template; "" for none
	console  string
}

// fakeJenkins serves one worker job's build list, each build's parameters and
// each build's console, the three calls Recover makes.
func fakeJenkins(t *testing.T, worker string, runs []fakeRun) *Executor {
	t.Helper()
	var srv *httptest.Server
	jobPath := "/job/ict-farm/job/workers/job/" + worker + "/"
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == jobPath+"api/json" {
			var items []string
			for _, run := range runs {
				items = append(items, fmt.Sprintf(`{"number":%d,"url":"%s%s%d/","timestamp":%d,"building":%t,"result":%q}`,
					run.number, srv.URL, jobPath, run.number, run.started.UnixMilli(), run.building, run.result))
			}
			fmt.Fprintf(w, `{"builds":[%s]}`, strings.Join(items, ","))
			return
		}
		for _, run := range runs {
			build := jobPath + strconv.Itoa(run.number) + "/"
			switch r.URL.Path {
			case build + "api/json":
				fmt.Fprintf(w, `{"actions":[{},{"parameters":[{"name":"TEMPLATE_YAML","value":%q}]}]}`,
					stampEnvironment("image:\n  name: "+run.image+"\n", run.env))
				return
			case build + "logText/progressiveText":
				w.Header().Set("X-Text-Size", strconv.Itoa(len(run.console)))
				_, _ = w.Write([]byte(run.console))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	e := New(Config{JenkinsURL: srv.URL, JenkinsUser: "u", JenkinsToken: "t"})
	if e == nil {
		t.Fatal("executor not configured")
	}
	return e
}

func TestRecoverReadsBackTheMatchingBuild(t *testing.T) {
	created := time.Date(2026, 10, 16, 4, 44, 0, 0, time.UTC)
	sha := strings.Repeat("a", 64)
	console := "[2026-10-16T04:44:20.000Z] 2026-10-16T04:44:20Z [entrypoint] stage=clone\r\n" +
		"==> Target:      https://af/artifactory/core-os/worker-08/20261016-0444/\r\n" +
		"  + generic-handheld.raw.gz (3714479259 bytes, sha256=" + sha + ")\r\n" +
		"Finished: SUCCESS\r\n"
	e := fakeJenkins(t, "worker-08", []fakeRun{
		{number: 38, started: created.Add(-2 * time.Hour), result: "SUCCESS", image: "generic-handheld"},
		{number: 39, started: created.Add(10 * time.Second), result: "SUCCESS", image: "someone-else"},
		{number: 40, started: created.Add(20 * time.Minute), result: "SUCCESS", image: "generic-handheld", console: console},
	})

	got, err := e.Recover(context.Background(), "worker-08", created, "generic-handheld")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got.Status != service.StatusSuccess || got.Meta["buildNumber"] != "40" || got.Meta["worker"] != "worker-08" {
		t.Fatalf("recovered status %q, meta %v; want build 40 succeeded", got.Status, got.Meta)
	}
	if len(got.Log) != 4 || got.Log[0] != "2026-10-16T04:44:20Z [entrypoint] stage=clone" {
		t.Fatalf("log = %q", got.Log)
	}
	if len(got.Artifacts) != 1 ||
		got.Artifacts[0].Path != "https://af/artifactory/core-os/worker-08/20261016-0444/generic-handheld.raw.gz" {
		t.Fatalf("artifacts = %+v", got.Artifacts)
	}
}

// A failed build's message reaches the UI, which must not reveal what runs the
// build underneath.
func TestRecoverReportsAFailureWithoutNamingTheFarm(t *testing.T) {
	created := time.Now()
	e := fakeJenkins(t, "worker-05", []fakeRun{
		{number: 3, started: created.Add(5 * time.Second), result: "FAILURE", image: "amr"},
	})
	got, err := e.Recover(context.Background(), "worker-05", created, "amr")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got.Status != service.StatusFailed {
		t.Fatalf("status = %q, want failed", got.Status)
	}
	if got.ErrMsg != "build service reported FAILURE" {
		t.Fatalf("ErrMsg = %q, want %q", got.ErrMsg, "build service reported FAILURE")
	}
}

func TestRecoverReportsABuildStillRunning(t *testing.T) {
	created := time.Now()
	e := fakeJenkins(t, "worker-09", []fakeRun{
		{number: 7, started: created.Add(5 * time.Second), building: true, image: "amr"},
	})
	if _, err := e.Recover(context.Background(), "worker-09", created, "amr"); !errors.Is(err, service.ErrStillRunning) {
		t.Fatalf("err = %v, want ErrStillRunning", err)
	}
}

func TestRecoverFindsNothingOutsideTheWindow(t *testing.T) {
	created := time.Now()
	e := fakeJenkins(t, "worker-01", []fakeRun{
		{number: 1, started: created.Add(-time.Hour), result: "SUCCESS", image: "amr"},
		{number: 2, started: created.Add(recoverWindow + time.Hour), result: "SUCCESS", image: "amr"},
	})
	if _, err := e.Recover(context.Background(), "worker-01", created, "amr"); err == nil {
		t.Fatal("recovered a build outside the window")
	}
}

func TestRecoverSkipsBuildsFromOtherEnvironments(t *testing.T) {
	created := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	runs := []fakeRun{
		{number: 11, started: created.Add(5 * time.Second), result: "FAILURE", image: "amr", env: "dev-staging"},
		{number: 12, started: created.Add(10 * time.Second), result: "SUCCESS", image: "amr", env: "production"},
		{number: 13, started: created.Add(15 * time.Second), result: "SUCCESS", image: "amr"},
	}
	tests := []struct {
		name      string
		env       string
		wantBuild string
	}{
		{"production skips the dev-staging build", "production", "12"},
		{"dev-staging takes its own build", "dev-staging", "11"},
		{"validation-staging falls back to the unmarked build", "validation-staging", "13"},
		{"an unset environment skips every marked build", "", "13"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := fakeJenkins(t, "worker-03", runs)
			e.env = tt.env
			got, err := e.Recover(context.Background(), "worker-03", created, "amr")
			if err != nil {
				t.Fatalf("Recover: %v", err)
			}
			if got.Meta["buildNumber"] != tt.wantBuild {
				t.Fatalf("recovered build %s, want %s", got.Meta["buildNumber"], tt.wantBuild)
			}
		})
	}
}

func TestRecoverFindsNothingWhenOnlyOtherEnvironmentsMatch(t *testing.T) {
	created := time.Now()
	e := fakeJenkins(t, "worker-04", []fakeRun{
		{number: 1, started: created.Add(time.Second), result: "SUCCESS", image: "amr", env: "dev-staging"},
	})
	e.env = "production"
	if _, err := e.Recover(context.Background(), "worker-04", created, "amr"); err == nil {
		t.Fatal("recovered another environment's build")
	}
}
