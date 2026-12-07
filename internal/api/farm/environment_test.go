// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package farm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

func TestStampEnvironment(t *testing.T) {
	const doc = "image:\n  name: amr\n"
	tests := []struct {
		name string
		doc  string
		env  string
		want string
	}{
		{"no environment leaves the template alone", doc, "", doc},
		{"marks the first line", doc, "production", "# ict-environment: production\n" + doc},
		{"replaces an existing marker", "# ict-environment: dev-staging\n" + doc, "production",
			"# ict-environment: production\n" + doc},
		{"drops a marker further down", "image:\n# ict-environment: dev-staging\n  name: amr\n", "production",
			"# ict-environment: production\n" + doc},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stampEnvironment(tt.doc, tt.env); got != tt.want {
				t.Fatalf("stampEnvironment() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTemplateEnvironment(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want string
	}{
		{"unmarked", "image:\n  name: amr\n", ""},
		{"marked", "# ict-environment: validation-staging\nimage:\n  name: amr\n", "validation-staging"},
		{"marked with CRLF", "# ict-environment: production\r\nimage:\r\n", "production"},
		{"round trip", stampEnvironment("image:\n  name: amr\n", "dev-staging"), "dev-staging"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := templateEnvironment(tt.doc); got != tt.want {
				t.Fatalf("templateEnvironment() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidEnvironment(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"production", true},
		{"dev-staging", true},
		{"env2", true},
		{"", false},
		{"Production", false},
		{"-staging", false},
		{"dev staging", false},
		{"prod\nimage:", false},
		{strings.Repeat("a", 64), false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.name), func(t *testing.T) {
			if got := ValidEnvironment(tt.name); got != tt.ok {
				t.Fatalf("ValidEnvironment(%q) = %v, want %v", tt.name, got, tt.ok)
			}
		})
	}
}

// fakeHandle is the minimum ExecutorHandle Run needs.
type fakeHandle struct {
	template string
	token    string
}

func (h *fakeHandle) ID() string           { return "b1" }
func (h *fakeHandle) TemplatePath() string { return h.template }
func (h *fakeHandle) TemplateYAML() (string, error) {
	b, err := os.ReadFile(h.template)
	return string(b), err
}
func (h *fakeHandle) WorkDir() string           { return filepath.Dir(h.template) }
func (h *fakeHandle) AppendLog(string)          {}
func (h *fakeHandle) PutMeta(string, string)    {}
func (h *fakeHandle) OEPInstallerToken() string { return h.token }

// idleWorkerJenkins serves one idle worker that accepts a build and reports it
// successful, recording the parameters of the trigger.
func idleWorkerJenkins(t *testing.T) (srv *httptest.Server, params *url.Values) {
	t.Helper()
	const folder = "/job/ict-farm/job/workers/"
	const job = folder + "job/worker-01/"
	params = &url.Values{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case folder + "api/json":
			fmt.Fprintf(w, `{"jobs":[{"name":"worker-01","url":"%s%s","color":"blue"}]}`, srv.URL, job)
		case job + "buildWithParameters":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing trigger form: %v", err)
			}
			*params = r.PostForm
			w.Header().Set("Location", srv.URL+"/queue/item/1/")
			w.WriteHeader(http.StatusCreated)
		case "/queue/item/1/api/json":
			fmt.Fprintf(w, `{"id":1,"executable":{"number":5,"url":"%s%s5/"}}`, srv.URL, job)
		case job + "5/logText/progressiveText":
			w.Header().Set("X-Text-Size", "0")
		case job + "5/api/json":
			fmt.Fprint(w, `{"building":false,"result":"SUCCESS"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, params
}

func TestRunStampsTheEnvironmentOnDispatch(t *testing.T) {
	srv, params := idleWorkerJenkins(t)

	template := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(template, []byte("image:\n  name: amr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(Config{JenkinsURL: srv.URL, JenkinsUser: "u", JenkinsToken: "t", Environment: "production"})

	status, _, err := e.Run(context.Background(), &fakeHandle{template: template})
	if err != nil || status != service.StatusSuccess {
		t.Fatalf("Run = %q, %v; want success", status, err)
	}
	if want := "# ict-environment: production\nimage:\n  name: amr\n"; params.Get("TEMPLATE_YAML") != want {
		t.Fatalf("dispatched TEMPLATE_YAML = %q, want %q", params.Get("TEMPLATE_YAML"), want)
	}
	if _, has := (*params)[oepTokenParam]; has {
		t.Fatalf("%s was sent for a build without a token", oepTokenParam)
	}
}

// The GitHub token for a build's OEP Installer downloads goes to the worker as
// its own (password) job parameter, beside the template and never inside it.
func TestRunSendsTheOEPInstallerTokenAsAParameter(t *testing.T) {
	srv, params := idleWorkerJenkins(t)

	template := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(template, []byte("image:\n  name: blueprint\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(Config{JenkinsURL: srv.URL, JenkinsUser: "u", JenkinsToken: "t", Environment: "staging"})

	const token = "ghp_exampletoken1234567890"
	status, _, err := e.Run(context.Background(), &fakeHandle{template: template, token: token})
	if err != nil || status != service.StatusSuccess {
		t.Fatalf("Run = %q, %v; want success", status, err)
	}
	if got := params.Get(oepTokenParam); got != token {
		t.Fatalf("%s = %q, want the token", oepTokenParam, got)
	}
	if y := params.Get("TEMPLATE_YAML"); strings.Contains(y, token) {
		t.Fatalf("the token leaked into TEMPLATE_YAML: %q", y)
	}
}
