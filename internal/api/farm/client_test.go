// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package farm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEncodeRelativePathKeepsSlashesAndEscapesSegments(t *testing.T) {
	for in, want := range map[string]string{
		"upload/image.raw.gz":        "upload/image.raw.gz",
		"upload/my image #1.raw":     "upload/my%20image%20%231.raw",
		"a?b/c+d":                    "a%3Fb/c+d",
		"minimal/spdx_manifest.json": "minimal/spdx_manifest.json",
		"unicodé/ünïcode.img":        "unicod%C3%A9/%C3%BCn%C3%AFcode.img",
		"":                           "",
	} {
		if got := encodeRelativePath(in); got != want {
			t.Errorf("encodeRelativePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateDispatchYAML(t *testing.T) {
	valid := "image:\n  name: test\n  version: \"1.0\"\ntarget:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n"
	if err := validateDispatchYAML(valid); err != nil {
		t.Errorf("a minimal valid template was rejected: %v", err)
	}
	if err := validateDispatchYAML("image: [unclosed\n"); err == nil || !strings.Contains(err.Error(), "not valid YAML") {
		t.Errorf("malformed YAML: err = %v, want a YAML error", err)
	}
	if err := validateDispatchYAML("image:\n  name: test\nunknownTopLevelKey: 1\n"); err == nil || !strings.Contains(err.Error(), "schema validation") {
		t.Errorf("schema violation: err = %v, want a schema error", err)
	}
}

// stubJenkins answers every request with status and body, and records the
// method and path of the last request.
func stubJenkins(t *testing.T, status int, body string) (*jenkinsClient, *http.Request) {
	t.Helper()
	last := &http.Request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = *r
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c := newJenkinsClient(Config{JenkinsURL: srv.URL, JenkinsUser: "u", JenkinsToken: "t"})
	if c == nil {
		t.Fatal("client not configured")
	}
	return c, last
}

func TestStopBuildPostsToStop(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusNoContent} {
		c, last := stubJenkins(t, status, "")
		buildURL := c.base + "/job/ict-farm/job/workers/job/worker-01/7/"
		if err := c.stopBuild(context.Background(), buildURL); err != nil {
			t.Errorf("HTTP %d: %v", status, err)
		}
		if last.Method != http.MethodPost || last.URL.Path != "/job/ict-farm/job/workers/job/worker-01/7/stop" {
			t.Errorf("HTTP %d: request = %s %s, want POST .../7/stop", status, last.Method, last.URL.Path)
		}
	}
}

func TestStopBuildReportsFailures(t *testing.T) {
	c, _ := stubJenkins(t, http.StatusForbidden, "no permission\n")
	err := c.stopBuild(context.Background(), c.base+"/job/x/1/")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403: no permission") {
		t.Errorf("err = %v, want the status and body", err)
	}
	if err := c.stopBuild(context.Background(), ""); err == nil {
		t.Error("an empty build URL was accepted")
	}
}

func TestListArtifacts(t *testing.T) {
	c, last := stubJenkins(t, http.StatusOK,
		`{"artifacts":[{"fileName":"UPLOAD-MANIFEST.txt","relativePath":"upload/UPLOAD-MANIFEST.txt"}]}`)
	got, err := c.listArtifacts(context.Background(), c.base+"/job/x/3/")
	if err != nil {
		t.Fatalf("listArtifacts: %v", err)
	}
	if len(got) != 1 || got[0].RelativePath != "upload/UPLOAD-MANIFEST.txt" {
		t.Errorf("artifacts = %+v", got)
	}
	if last.URL.Path != "/job/x/3/api/json" || !strings.Contains(last.URL.RawQuery, "tree=artifacts") {
		t.Errorf("request = %s?%s", last.URL.Path, last.URL.RawQuery)
	}

	c, _ = stubJenkins(t, http.StatusNotFound, "")
	if _, err := c.listArtifacts(context.Background(), c.base+"/job/x/3/"); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("err = %v, want HTTP 404", err)
	}
}

func TestEnabledNeedsURLUserAndToken(t *testing.T) {
	full := Config{JenkinsURL: "https://jenkins.example.com", JenkinsUser: "u", JenkinsToken: "t"}
	if !full.Enabled() {
		t.Error("a complete configuration is not enabled")
	}
	for name, c := range map[string]Config{
		"no url":   {JenkinsUser: "u", JenkinsToken: "t"},
		"no user":  {JenkinsURL: full.JenkinsURL, JenkinsToken: "t"},
		"no token": {JenkinsURL: full.JenkinsURL, JenkinsUser: "u"},
	} {
		if c.Enabled() {
			t.Errorf("%s: enabled", name)
		}
	}
}
