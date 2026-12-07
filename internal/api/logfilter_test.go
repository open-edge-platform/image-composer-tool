// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// fixtures are compact slices of three real worker console logs (retail/ARL/Debian 13
// ISO, robotics/WCL/Ubuntu 24 ISO, fed-aero/PTL/Ubuntu 24 raw), each stitched from the
// full pre-ICT preamble, a sample of the ICT window, and the entire publish tail. They
// keep their CRLF line endings because the upstream stream has them.
var fixtures = []string{
	"retail-arl-debian13-iso.log",
	"robotics-wcl-ubuntu24-iso.log",
	"fed-aero-ptl-ubuntu24-raw.log",
}

// forbidden are substrings that must never survive into the displayed log. Each names
// the build infrastructure the web UI is not supposed to expose.
var forbidden = []string{
	"ci.example.com", // Jenkins controller host
	"ha:////",        // ANSI-hidden pipeline step blobs
	"[Pipeline]",     // pipeline step echoes
	"Finished:",      // Jenkins' terminal line
	"[entrypoint]",   // container provisioning chatter
	"Queue item",     // dispatcher preamble
	"Picked worker",  // dispatcher preamble
	"Executing as build",
	"> git ",          // Jenkins git-tool trace
	"Loading library", // shared-library resolution
	"using credential",
	"Started by user",
	"/var/jenkins_home",
	"Jenkins result",
}

// runFilter streams a fixture through the filter and returns the display lines.
func runFilter(t *testing.T, name string) []string {
	t.Helper()
	fh, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = fh.Close() }()

	f := &logDisplayFilter{}
	var out []string
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024) // some Artifactory JSON lines are long
	for sc.Scan() {
		out = append(out, f.apply(sc.Text())...)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	return out
}

// TestFilterShape is the contract: the displayed log opens with a single provisioning
// line, streams the ICT build, collapses the upload to one line, and ends with the
// published image URL — nothing else.
func TestFilterShape(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			out := runFilter(t, name)

			if len(out) < 10 {
				t.Fatalf("suspiciously short output: %d lines", len(out))
			}
			if out[0] != displayInfra {
				t.Errorf("first line = %q, want %q", out[0], displayInfra)
			}
			// Exactly one provisioning line and one upload line.
			if n := count(out, displayInfra); n != 1 {
				t.Errorf("%q appears %d times, want 1", displayInfra, n)
			}
			if n := count(out, displayUploading); n != 1 {
				t.Errorf("%q appears %d times, want 1", displayUploading, n)
			}
			// The image URL is the final line, verbatim.
			last := out[len(out)-1]
			if !strings.HasPrefix(last, publishedImagePrefix) {
				t.Errorf("last line = %q, want prefix %q", last, publishedImagePrefix)
			}
			if !strings.Contains(last, "https://artifacts.example.com/artifactory/") {
				t.Errorf("last line lost its Artifactory URL: %q", last)
			}
			// "uploading image" must come after the ICT body, not before it.
			if idxOf(out, displayUploading) < 5 {
				t.Errorf("%q appeared at index %d — before any ICT output",
					displayUploading, idxOf(out, displayUploading))
			}
		})
	}
}

// TestFilterLeaksNothing checks every display line against the forbidden list. The
// published-image line is exempt from the worker-name check only: the worker name is a
// legitimate path segment inside the Artifactory URL.
func TestFilterLeaksNothing(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			out := runFilter(t, name)
			for i, line := range out {
				for _, bad := range forbidden {
					if strings.Contains(line, bad) {
						t.Errorf("line %d leaks %q: %s", i, bad, truncate(line))
					}
				}
				if strings.Contains(strings.ToLower(line), "jenkins") {
					t.Errorf("line %d mentions jenkins: %s", i, truncate(line))
				}
				// Jenkins' timestamper prefix must be stripped.
				if jenkinsTimestampPrefix.MatchString(line) {
					t.Errorf("line %d kept the timestamper prefix: %s", i, truncate(line))
				}
			}
		})
	}
}

// TestFilterPreservesICTBody guards against over-filtering: the whole point is that the
// ICT build output still reaches the user, looking as it does from a local CLI run.
func TestFilterPreservesICTBody(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			out := runFilter(t, name)
			body := 0
			for _, l := range out {
				if l != displayInfra && l != displayUploading &&
					!strings.HasPrefix(l, publishedImagePrefix) {
					body++
				}
			}
			if body < 50 {
				t.Errorf("only %d ICT body lines survived — filter is too aggressive", body)
			}
			// ICT's own structured log format must come through intact.
			if !containsMatch(out, ictLogSignature.MatchString) {
				t.Error("no line matches ICT's logger signature; body was mangled")
			}
		})
	}
}

// TestFilterRunningBuild asserts a build still in progress never claims to be uploading.
func TestFilterRunningBuild(t *testing.T) {
	f := &logDisplayFilter{}
	var out []string
	for _, l := range []string{
		"[dispatcher] Picked worker: worker-03",
		"[2026-08-17T08:13:12.888Z] 2026-08-17T08:13:12Z [entrypoint] stage=clone",
		"[2026-08-17T08:14:08Z] 2026-08-17T08:14:08Z [entrypoint] stage=ict-build",
		"[2026-08-17T08:14:09.213Z] 2026-08-17T08:14:08.354Z\tINFO\timageos/imageos.go:863\tInstalling package 5/262: systemd",
	} {
		out = append(out, f.apply(l)...)
	}
	if got := count(out, displayUploading); got != 0 {
		t.Errorf("%q emitted for an in-progress build", displayUploading)
	}
	if out[0] != displayInfra {
		t.Errorf("first line = %q, want %q", out[0], displayInfra)
	}
	if !strings.Contains(out[len(out)-1], "Installing package 5/262") {
		t.Errorf("ICT line missing, got %q", out[len(out)-1])
	}
	if strings.Contains(out[len(out)-1], "[2026-08-17T08:14:09.213Z]") {
		t.Errorf("timestamper prefix survived: %q", out[len(out)-1])
	}
}

// TestFilterLegacyPathFallback covers the dockerMode:false pipeline, which never emits
// the `[entrypoint] stage=` markers. Without the signature fallback the log would be
// empty apart from the provisioning line.
func TestFilterLegacyPathFallback(t *testing.T) {
	f := &logDisplayFilter{}
	var out []string
	for _, l := range []string{
		"[dispatcher] Picked worker: worker-01",
		"Started by user someone",
		"[2026-08-17T09:00:00.000Z] 2026-08-17T09:00:00.000Z\tINFO\tubuntu/ubuntu.go:135\tBuilding image: demo",
		"[2026-08-17T09:00:01.000Z] ==> Publishing 46 file(s)",
	} {
		out = append(out, f.apply(l)...)
	}
	if !containsSub(out, "Building image: demo") {
		t.Fatalf("legacy fallback did not enter the ICT phase: %#v", out)
	}
	if count(out, displayUploading) != 1 {
		t.Errorf("legacy publish boundary missed: %#v", out)
	}
}

// TestFilterInfraFailure covers a build that dies before ICT starts: the user must get
// a terminal line instead of "setting up infra" followed by silence.
func TestFilterInfraFailure(t *testing.T) {
	f := &logDisplayFilter{}
	out := f.apply("[dispatcher] Picked worker: worker-03")
	out = append(out, f.apply("[2026-08-17T08:13:12Z] 2026-08-17T08:13:12Z [entrypoint] stage=clone")...)
	out = append(out, f.finish(true)...)

	if len(out) != 2 || out[0] != displayInfra || out[1] != displayInfraFatal {
		t.Errorf("got %#v, want [%q %q]", out, displayInfra, displayInfraFatal)
	}
	// Idempotent, and silent on success.
	if extra := f.finish(true); extra != nil {
		t.Errorf("finish() repeated itself: %#v", extra)
	}
	g := &logDisplayFilter{}
	g.apply("[dispatcher] Picked worker: worker-03")
	if extra := g.finish(false); extra != nil {
		t.Errorf("finish(false) emitted %#v, want nil", extra)
	}
}

// TestFilterNoFinishLineAfterICT asserts the infra-failure line is scoped to the infra
// phase — a build that fails inside ICT already shows ICT's own error.
func TestFilterNoFinishLineAfterICT(t *testing.T) {
	f := &logDisplayFilter{}
	f.apply("[dispatcher] Picked worker: worker-03")
	f.apply("[2026-08-17T08:14:08Z] 2026-08-17T08:14:08Z [entrypoint] stage=ict-build")
	f.apply("[2026-08-17T08:14:09Z] 2026-08-17T08:14:08.354Z\tERROR\timageos/imageos.go:1337\tFailed to execute custom configuration cmd")
	if extra := f.finish(true); extra != nil {
		t.Errorf("finish() fired after ICT started: %#v", extra)
	}
}

func TestSanitiseErr(t *testing.T) {
	for _, tc := range []struct{ name, in, wantAbsent string }{
		{"controller url", "get https://ci.example.com/farm/job/x/8/ failed: 502", "ci.example.com"},
		{"queue url", "get https://jenkins.internal:8443/queue/item/42/api/json failed: 404", "jenkins.internal"},
		{"bare product name", "Jenkins returned 500", "Jenkins"},
		{"lowercase", "jenkins unreachable", "jenkins"},
		{"legacy result message", "jenkins reported FAILURE", "jenkins"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitiseErr(tc.in)
			if strings.Contains(strings.ToLower(got), strings.ToLower(tc.wantAbsent)) {
				t.Errorf("sanitiseErr(%q) = %q, still leaks %q", tc.in, got, tc.wantAbsent)
			}
			if strings.TrimSpace(got) == "" {
				t.Errorf("sanitiseErr(%q) erased the whole message", tc.in)
			}
		})
	}
	if got := sanitiseErr(""); got != "" {
		t.Errorf("sanitiseErr(\"\") = %q, want empty", got)
	}
}

// TestBuildDetailsSanitisesErrMsg covers the Compose page opened after a build
// ended: it reads the failure from GET /builds/{id}, not from the SSE stream, so
// that path must scrub the build infrastructure out of the message too. Records
// written before the farm's own wording changed still say "jenkins reported".
func TestBuildDetailsSanitisesErrMsg(t *testing.T) {
	got := fromBuildDetails(&service.BuildDetails{
		BuildID: "b",
		Status:  service.StatusFailed,
		ErrMsg:  "jenkins reported FAILURE",
	})
	if got.ErrMsg == nil {
		t.Fatal("errMsg dropped")
	}
	if msg := *got.ErrMsg; strings.Contains(strings.ToLower(msg), "jenkins") {
		t.Fatalf("errMsg = %q, still names the build infrastructure", msg)
	}
	if empty := fromBuildDetails(&service.BuildDetails{BuildID: "b"}); empty.ErrMsg != nil {
		t.Fatalf("errMsg = %q for a build with none, want omitted", *empty.ErrMsg)
	}
}

// --- helpers ---

func count(lines []string, want string) int {
	n := 0
	for _, l := range lines {
		if l == want {
			n++
		}
	}
	return n
}

func idxOf(lines []string, want string) int {
	for i, l := range lines {
		if l == want {
			return i
		}
	}
	return -1
}

func containsSub(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func containsMatch(lines []string, pred func(string) bool) bool {
	for _, l := range lines {
		if pred(l) {
			return true
		}
	}
	return false
}

func truncate(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}
