// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/ai/provider"
	httpapi "github.com/open-edge-platform/image-composer-tool/internal/api/http"
	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// minimalTemplate is a schema-valid user template; see the service tests for the
// rationale. Duplicated here so the api tests are self-contained.
const minimalTemplate = `image:
  name: test-image
  version: "1.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
`

// fakeICT is a shell script standing in for the image-composer-tool binary. It
// emits one ICT-style artifact block (bullet line + path line) so parseArtifacts
// records a single image artifact, then exits 0 — letting handler tests seed a
// completed, successful build without a real image build.
const fakeICT = `#!/bin/sh
echo "	INFO	display/display.go:79	    • image.raw.gz (1.13 GB)"
echo "	INFO	display/display.go:80	      /output/image.raw.gz"
exit 0
`

// fakeICTRealArtifact is like fakeICT but writes a real file inside the build's
// --work-dir and reports that path, so the artifact passes the service's
// "inside the workspace" guard and the download handler's success path runs.
// Args are: build <template> --work-dir <dir> --cache-dir <dir>, so $4 is the
// work dir.
const fakeICTRealArtifact = `#!/bin/sh
out="$4/image.raw.gz"
printf 'artifact-bytes' > "$out"
echo "	INFO	display/display.go:79	    • image.raw.gz (1.13 GB)"
echo "	INFO	display/display.go:80	      $out"
exit 0
`

// newTestServer builds a Server backed by a real service with a temp templates
// dir, manifest file, and a fake ICT binary, so handler tests exercise the full
// decode→service→encode path through the generated routes.
func newTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	return newTestServerWithICT(t, fakeICT)
}

// newTestServerWithICT is newTestServer with a caller-supplied fake ICT script.
// Each option adjusts the server Config before the server is built.
func newTestServerWithICT(t *testing.T, ictScript string, opts ...func(*Config)) (*Server, string) {
	t.Helper()
	tdir := t.TempDir()
	for _, name := range []string{"robotics.yml", "retail.yml"} {
		if err := os.WriteFile(filepath.Join(tdir, name), []byte(minimalTemplate), 0o644); err != nil {
			t.Fatalf("writing template %s: %v", name, err)
		}
	}
	manifest := `combinations:
  - {vertical: robotics, sku: amr, platform: wcl, os: ubuntu24, imageType: iso, template: robotics.yml}
  - {vertical: retail, sku: dv, platform: arl, os: debian13, imageType: iso, template: retail.yml}
verticals:
  - {id: robotics, displayName: Robotics, skuLabel: Robot Kit}
  - {id: retail, displayName: Retail}
platforms:
  - {id: wcl, displayName: WCL}
targets:
  - {id: ubuntu24, displayName: "Ubuntu 24.04", os: ubuntu, arch: x86_64}
`
	mpath := filepath.Join(t.TempDir(), "manifest.yaml")
	if err := os.WriteFile(mpath, []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	ictBin := filepath.Join(t.TempDir(), "fake-ict")
	if err := os.WriteFile(ictBin, []byte(ictScript), 0o755); err != nil {
		t.Fatalf("write fake ICT: %v", err)
	}
	cfg := Config{
		TemplatesDir: tdir,
		ICTBinary:    ictBin,
		WorkDir:      t.TempDir(),
		ManifestPath: mpath,
	}
	for _, o := range opts {
		o(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv, tdir
}

// do routes a request through the full mux + middleware and returns the recorder.
func (s *Server) do(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	withMiddleware(s.routes()).ServeHTTP(rr, req)
	return rr
}

// seedBuild starts a real build (via the fake ICT binary) and waits for it to
// finish, returning its id. The build completes successfully with one image
// artifact, so it is ready to be queried by the details/artifacts/history
// handlers.
func (s *Server) seedBuild(t *testing.T) string {
	t.Helper()
	acc, err := s.svc.StartBuild(service.BuildRequest{Compose: &service.Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
	}})
	if err != nil {
		t.Fatalf("StartBuild: %v", err)
	}
	h, ok := s.svc.Build(acc.BuildID)
	if !ok {
		t.Fatalf("build %s not tracked", acc.BuildID)
	}
	<-h.Done() // fake ICT exits immediately
	return acc.BuildID
}

// --- manifest ---

func TestHandleGetManifest(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/manifest", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var m httpapi.Manifest
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(m.Combinations) != 2 {
		t.Errorf("combinations = %d, want 2", len(m.Combinations))
	}
	// Wire-format check: optional sku present, required camelCase fields.
	if m.Combinations[0].Sku == nil || *m.Combinations[0].Sku != "amr" {
		t.Errorf("combination sku not serialized: %+v", m.Combinations[0])
	}
	// skuLabel is carried when a use case sets it and omitted when it doesn't,
	// so the UI falls back to "SKU".
	if l := m.Verticals[0].SkuLabel; l == nil || *l != "Robot Kit" {
		t.Errorf("vertical skuLabel = %v, want Robot Kit", l)
	}
	if strings.Contains(rr.Body.String(), `"skuLabel":""`) || m.Verticals[1].SkuLabel != nil {
		t.Errorf("unset skuLabel should be omitted: %s", rr.Body)
	}
}

// --- session ---

func TestHandleGetSession(t *testing.T) {
	for _, authoring := range []bool{false, true} {
		s, _ := newTestServerWithICT(t, fakeICT, func(c *Config) { c.Authoring = authoring })
		rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/session", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		want := fmt.Sprintf(`{"capabilities":{"ai":false,"authoring":%t}}`, authoring)
		if got := strings.TrimSpace(rr.Body.String()); got != want {
			t.Errorf("authoring=%t: body = %s, want %s", authoring, got, want)
		}
	}
}

// aiAnswer is a fake AI service that always suggests adding docker.io.
type aiAnswer struct{}

func (aiAnswer) ChatJSON(context.Context, []provider.ChatMessage, string, map[string]any) (string, error) {
	return `{"note":"Added docker.io.","unsupported":[],"edits":[{"op":"add","package":"docker.io","version":"","value":""}]}`, nil
}

func TestHandleSuggestTemplateEdits(t *testing.T) {
	s, _ := newTestServerWithICT(t, fakeICT, func(c *Config) { c.Authoring = true; c.AI = aiAnswer{} })
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/session", nil))
	if got := strings.TrimSpace(rr.Body.String()); got != `{"capabilities":{"ai":true,"authoring":true}}` {
		t.Errorf("session = %s", got)
	}

	body := `{"templateYaml":"image:\n  name: x\n","request":"add docker"}`
	rr = s.do(httptest.NewRequest(http.MethodPost, "/api/v1/ai/template-edits", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var got httpapi.TemplateEditSuggestion
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Note != "Added docker.io." || len(got.Edits) != 1 || got.Edits[0].Op != httpapi.Add || got.Edits[0].Package != "docker.io" {
		t.Errorf("suggestion = %+v", got)
	}

	off, _ := newTestServer(t)
	rr = off.do(httptest.NewRequest(http.MethodPost, "/api/v1/ai/template-edits", strings.NewReader(body)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("without the ai capability: status = %d, want 403", rr.Code)
	}
}

// --- compose ---

func TestHandleComposeSuccess(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24","imageType":"iso"}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/compose", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var resp httpapi.ComposeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Template != "robotics.yml" || resp.Yaml == "" {
		t.Errorf("unexpected compose response: %+v", resp)
	}
	if resp.Summary.Vertical != "robotics" {
		t.Errorf("summary vertical = %q, want robotics", resp.Summary.Vertical)
	}
}

// Packages and repos posted to /templates/compose must reach the resolved
// template, and the delta/base views must be published alongside it so the
// Review pane can show what the selection contributed.
func TestHandleComposeWithPackages(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24","imageType":"iso",` +
		`"packages":["htop","curl_8.5.0-2ubuntu10.13"],"repos":["docker-ce-ubuntu"]}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/compose", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var resp httpapi.ComposeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.Contains(resp.Yaml, "htop") {
		t.Errorf("resolved YAML missing a selected package:\n%s", resp.Yaml)
	}
	if resp.DeltaYaml == nil || *resp.DeltaYaml == "" {
		t.Error("deltaYaml not published for a selection with packages")
	} else if !strings.Contains(*resp.DeltaYaml, "download.docker.com") {
		t.Errorf("delta missing the enabled repository:\n%s", *resp.DeltaYaml)
	}
	if resp.BaseYaml == nil || *resp.BaseYaml == "" {
		t.Error("baseYaml not published for a selection with packages")
	}
	if resp.BasePackages != nil && slices.Contains(*resp.BasePackages, "htop") {
		t.Errorf("basePackages = %v, must not carry the selected package", *resp.BasePackages)
	}
}

// A package name the template schema would reject is a client error, refused
// before any delta is written.
func TestHandleComposeRejectsInvalidPackage(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24","imageType":"iso",` +
		`"packages":["curl; rm -rf /"]}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/compose", strings.NewReader(body)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rr.Code, rr.Body)
	}
}

// A build posted with packages but no imageName must still generate a delta —
// the override gate tested imageName alone before, which would have dropped the
// picks silently.
func TestHandleStartBuildWithPackagesOnly(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"compose":{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24",` +
		`"imageType":"iso","packages":["htop"]}}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader(body)))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body: %s)", rr.Code, rr.Body)
	}
	var acc httpapi.BuildAccepted
	if err := json.Unmarshal(rr.Body.Bytes(), &acc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	h, ok := s.svc.Build(acc.BuildId)
	if !ok {
		t.Fatalf("build %s not tracked", acc.BuildId)
	}
	<-h.Done()
}

func TestHandleComposeErrors(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct {
		name, body string
		want       int
	}{
		{"bad json", `{`, http.StatusBadRequest},
		{"missing fields", `{"vertical":"robotics"}`, http.StatusBadRequest},
		{"no match", `{"vertical":"robotics","platform":"ptl","os":"ubuntu24","imageType":"iso"}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/compose", strings.NewReader(c.body)))
			if rr.Code != c.want {
				t.Errorf("status = %d, want %d (body: %s)", rr.Code, c.want, rr.Body)
			}
			// Error responses carry the {error:{code,message}} envelope.
			if rr.Code >= 400 {
				var eb httpapi.Error
				if err := json.Unmarshal(rr.Body.Bytes(), &eb); err != nil {
					t.Fatalf("error decode: %v", err)
				}
				if eb.Error.Code == "" || eb.Error.Message == "" {
					t.Errorf("error envelope incomplete: %s", rr.Body)
				}
			}
		})
	}
}

func TestHandleComposeInvalidTemplate(t *testing.T) {
	s, tdir := newTestServer(t)
	// Overwrite a matched template with schema-invalid content so load/merge
	// fails; compose must surface 422.
	if err := os.WriteFile(filepath.Join(tdir, "robotics.yml"), []byte("image:\n  name: broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := `{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24","imageType":"iso"}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/compose", strings.NewReader(body)))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (body: %s)", rr.Code, rr.Body)
	}
}

// --- package search ---

// packagesFixtureServer serves a single Packages.gz for the noble/main/amd64
// deb index, so a real /packages/search request has something to fetch.
func packagesFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	stanza := "Package: ros-jazzy-rviz2\nVersion: 14.1.4-1\nArchitecture: amd64\n" +
		"Description: ROS 2 3D visualization tool\n\n"
	if _, err := gz.Write([]byte(stanza)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/dists/noble/main/binary-amd64/Packages.gz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(buf.Bytes())
	})
	return httptest.NewServer(mux)
}

// TestHandleSearchPackages exercises GET /packages/search end to end — decode,
// service, pkgindex fetch, and response mapping — through a fixture repo
// catalog and a local httptest index server. This replaces the earlier 501
// stub test, which only asserted the endpoint was wired, not that it worked.
func TestHandleSearchPackages(t *testing.T) {
	fixture := packagesFixtureServer(t)
	defer fixture.Close()

	reposYAML := fmt.Sprintf(`repos:
  - id: ros2-jazzy
    displayName: ROS 2 Jazzy
    url: %s
    index:
      - codename: noble
        component: main
`, fixture.URL)
	reposPath := filepath.Join(t.TempDir(), "package-repos.yaml")
	if err := os.WriteFile(reposPath, []byte(reposYAML), 0o644); err != nil {
		t.Fatalf("write repos fixture: %v", err)
	}

	manifest := `targets:
  - {id: ubuntu24, displayName: "Ubuntu 24.04", os: ubuntu, arch: x86_64}
`
	mpath := filepath.Join(t.TempDir(), "manifest.yaml")
	if err := os.WriteFile(mpath, []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	srv, err := New(Config{TemplatesDir: t.TempDir(), ManifestPath: mpath, PackageReposPath: reposPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rr := srv.do(httptest.NewRequest(http.MethodGet, "/api/v1/packages/search?os=ubuntu24&q=ros", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.PackageSearchResults
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Packages) != 1 || out.Packages[0].Name != "ros-jazzy-rviz2" {
		t.Fatalf("got %+v, want exactly ros-jazzy-rviz2", out.Packages)
	}
	if out.Packages[0].Repository != "ros2-jazzy" || out.Packages[0].Version != "14.1.4-1" {
		t.Errorf("got repo %q version %q, want ros2-jazzy / 14.1.4-1",
			out.Packages[0].Repository, out.Packages[0].Version)
	}
}

// `names` looks up exactly those packages through the same endpoint, ignoring
// q/limit, so a list can be checked against a repo in one request.
func TestHandleSearchPackagesByNames(t *testing.T) {
	fixture := packagesFixtureServer(t)
	defer fixture.Close()

	reposYAML := fmt.Sprintf(`repos:
  - id: ros2-jazzy
    displayName: ROS 2 Jazzy
    url: %s
    index:
      - codename: noble
        component: main
`, fixture.URL)
	reposPath := filepath.Join(t.TempDir(), "package-repos.yaml")
	if err := os.WriteFile(reposPath, []byte(reposYAML), 0o644); err != nil {
		t.Fatalf("write repos fixture: %v", err)
	}
	manifest := `targets:
  - {id: ubuntu24, displayName: "Ubuntu 24.04", os: ubuntu, arch: x86_64}
`
	mpath := filepath.Join(t.TempDir(), "manifest.yaml")
	if err := os.WriteFile(mpath, []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	srv, err := New(Config{TemplatesDir: t.TempDir(), ManifestPath: mpath, PackageReposPath: reposPath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rr := srv.do(httptest.NewRequest(http.MethodGet,
		"/api/v1/packages/search?os=ubuntu24&names=ros-jazzy-rviz2&names=not-published&q=zz&limit=0", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.PackageSearchResults
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Total != 1 || len(out.Packages) != 1 || out.Packages[0].Name != "ros-jazzy-rviz2" {
		t.Fatalf("got %+v, want exactly ros-jazzy-rviz2", out)
	}
}

// A query below the minimum length is a 400, surfaced through the real handler
// and its error envelope — not just the service layer.
func TestHandleSearchPackagesQueryTooShort(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/packages/search?os=ubuntu24&q=a", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rr.Code, rr.Body)
	}
}

// --- edge pack ---

// TestHandleGetEdgePack exercises GET /edge-pack end to end against a local
// index server, so the version-resolution path is really run rather than only
// the catalog structure. The fixture repo publishes ros-jazzy-rviz2, which the
// pack's Media domain claims — so a resolved package must come back carrying
// that version, and the unresolvable one alongside it must come back anyway.
func TestHandleGetEdgePack(t *testing.T) {
	fixture := packagesFixtureServer(t)
	defer fixture.Close()

	reposYAML := fmt.Sprintf(`repos:
  - id: test-repo
    displayName: Test Repo
    url: %s
    os: [ubuntu24]
    index:
      - codename: noble
        component: main
`, fixture.URL)
	packYAML := `pack:
  id: edge-pack
  displayName: Edge Pack
  repo: test-repo
  baseRuntimes:
    - {id: standard, displayName: Standard, package: ros-jazzy-rviz2}
  domains:
    - {id: media, displayName: Media, packages: [ros-jazzy-rviz2, absent-package]}
    - {id: npu, displayName: NPU, os: [ubuntu24], packages: [ros-jazzy-rviz2]}
`
	dir := t.TempDir()
	reposPath := filepath.Join(dir, "package-repos.yaml")
	packPath := filepath.Join(dir, "edge-pack.yaml")
	manifestPath := filepath.Join(dir, "manifest.yaml")
	manifest := `targets:
  - {id: ubuntu24, displayName: "Ubuntu 24.04", os: ubuntu, arch: x86_64}
  - {id: debian13, displayName: "Debian 13", os: debian, arch: x86_64}
`
	for path, body := range map[string]string{
		reposPath: reposYAML, packPath: packYAML, manifestPath: manifest,
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	srv, err := New(Config{
		TemplatesDir:     t.TempDir(),
		ManifestPath:     manifestPath,
		PackageReposPath: reposPath,
		EdgePackPath:     packPath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rr := srv.do(httptest.NewRequest(http.MethodGet, "/api/v1/edge-pack?os=ubuntu24", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.EdgePack
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.RepoAvailable || out.Repo != "test-repo" {
		t.Errorf("repo = %q available = %v, want test-repo / true", out.Repo, out.RepoAvailable)
	}
	if out.VersionsPending != nil {
		t.Errorf("versionsPending = %v for an index that answered in time, want it omitted", *out.VersionsPending)
	}
	if len(out.Domains) != 2 {
		t.Fatalf("got %d domains, want 2", len(out.Domains))
	}
	media := out.Domains[0]
	if len(media.Packages) != 2 {
		t.Fatalf("media has %d packages, want 2", len(media.Packages))
	}
	// Resolved from the index: name, version and the version list all present.
	if media.Packages[0].Version == nil || *media.Packages[0].Version != "14.1.4-1" {
		t.Errorf("resolved package version = %v, want 14.1.4-1", media.Packages[0].Version)
	}
	if media.Packages[0].Versions == nil || len(*media.Packages[0].Versions) == 0 {
		t.Error("resolved package carries no versions list")
	}
	// Not in the index: still reported, so the domain doesn't look half-empty,
	// but with version omitted rather than emitted blank.
	if media.Packages[1].Name != "absent-package" {
		t.Errorf("second package = %q, want absent-package", media.Packages[1].Name)
	}
	if media.Packages[1].Version != nil {
		t.Errorf("unresolved package reports a version: %v", *media.Packages[1].Version)
	}
}

// A domain restricted to another target comes back reported-but-unavailable
// with a reason, rather than dropped — the UI shows it locked.
func TestHandleGetEdgePackOSGating(t *testing.T) {
	srv := edgePackTestServer(t)

	rr := srv.do(httptest.NewRequest(http.MethodGet, "/api/v1/edge-pack?os=debian13", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.EdgePack
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var npu *httpapi.EdgePackDomain
	for i := range out.Domains {
		if out.Domains[i].Id == "npu" {
			npu = &out.Domains[i]
		}
	}
	if npu == nil {
		t.Fatal("npu domain dropped instead of reported unavailable")
	}
	if npu.Available {
		t.Error("npu available on a target it is not published for")
	}
	if npu.UnavailableReason == nil || *npu.UnavailableReason == "" {
		t.Error("unavailable domain states no reason")
	}
}

// An `os` the manifest doesn't offer is a 404 through the real error envelope.
func TestHandleGetEdgePackUnknownTarget(t *testing.T) {
	srv := edgePackTestServer(t)
	rr := srv.do(httptest.NewRequest(http.MethodGet, "/api/v1/edge-pack?os=no-such-os", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rr.Code, rr.Body)
	}
}

// edgePackTestServer builds a Server over an index-less repo catalog, so the
// pack resolves its structure without reaching for any index — these tests are
// about gating and error mapping, not version lookup.
func edgePackTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"package-repos.yaml": `repos:
  - {id: test-repo, displayName: Test Repo, url: "https://example.com/repo", os: [ubuntu24]}
`,
		"edge-pack.yaml": `pack:
  id: edge-pack
  displayName: Edge Pack
  repo: test-repo
  baseRuntimes:
    - {id: standard, displayName: Standard, package: base-standard}
  domains:
    - {id: media, displayName: Media, packages: [media-pkg]}
    - {id: npu, displayName: NPU, os: [ubuntu24], packages: [npu-pkg]}
`,
		"manifest.yaml": `targets:
  - {id: ubuntu24, displayName: "Ubuntu 24.04", os: ubuntu, arch: x86_64}
  - {id: debian13, displayName: "Debian 13", os: debian, arch: x86_64}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	srv, err := New(Config{
		TemplatesDir:     t.TempDir(),
		ManifestPath:     filepath.Join(dir, "manifest.yaml"),
		PackageReposPath: filepath.Join(dir, "package-repos.yaml"),
		EdgePackPath:     filepath.Join(dir, "edge-pack.yaml"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv
}

// --- validate template ---

// A valid template returns 200 with valid=true and no errors.
func TestHandleValidateTemplateValid(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"yaml":"image:\n  name: my-image\n  version: \"1.0\"\ntarget:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n"}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/validate", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var resp httpapi.ValidationResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Valid {
		t.Errorf("valid = %v, want true (body: %s)", resp.Valid, rr.Body)
	}
	if resp.Errors != nil && len(*resp.Errors) != 0 {
		t.Errorf("expected no errors, got %+v", *resp.Errors)
	}
}

// An invalid template is a SUCCESSFUL call: 200 with valid=false and one issue
// per bad field, each carrying a usable path — not a 4xx.
func TestHandleValidateTemplateInvalidIs200(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"yaml":"image:\n  name: \"-bad\"\n  version: \"1.0\"\ntarget:\n  os: not-an-os\n  imageType: qcow2\n"}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/validate", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (a failed validation is a successful call); body: %s", rr.Code, rr.Body)
	}
	var resp httpapi.ValidationResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Valid {
		t.Fatalf("valid = %v, want false", resp.Valid)
	}
	if resp.Errors == nil || len(*resp.Errors) == 0 {
		t.Fatal("expected field-level errors")
	}
	for _, e := range *resp.Errors {
		if e.Path == "" {
			t.Errorf("issue missing field path: %+v", e)
		}
		if e.Message == "" {
			t.Errorf("issue missing message: %+v", e)
		}
	}
}

// A malformed request body (not the template — the JSON envelope) is a 400.
func TestHandleValidateTemplateBadJSON(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/validate", strings.NewReader(`{`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rr.Code, rr.Body)
	}
}

// --- package repos ---

// getRepos issues GET /package-repos (with an optional ?os=) and returns the
// decoded list, failing the test on any non-200 or undecodable response.
func (s *Server) getRepos(t *testing.T, query string) httpapi.PackageRepoList {
	t.Helper()
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/package-repos"+query, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.PackageRepoList
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// The unfiltered list serves the embedded catalog. Assert the wire contract —
// required fields populated and priority always present — rather than specific
// repo ids, so editing the catalog doesn't break the test.
func TestHandleListPackageRepos(t *testing.T) {
	s, _ := newTestServer(t)
	out := s.getRepos(t, "")
	if len(out.Repos) == 0 {
		t.Fatal("repos is empty; want the embedded catalog")
	}
	for _, r := range out.Repos {
		if r.Id == "" || r.DisplayName == "" || r.Url == "" {
			t.Errorf("repo missing required field: %+v", r)
		}
		// Priority is always emitted: the service defaults unset entries, so a nil
		// here would read as "no priority" rather than "the default".
		if r.Priority == nil {
			t.Errorf("repo %q: priority not serialized", r.Id)
		} else if *r.Priority <= 0 {
			t.Errorf("repo %q: priority = %d, want > 0", r.Id, *r.Priority)
		}
	}
	// Highest priority first, so the repo that wins a package tie leads.
	for i := 1; i < len(out.Repos); i++ {
		if *out.Repos[i-1].Priority < *out.Repos[i].Priority {
			t.Errorf("repos not ordered by descending priority at %d: %d then %d",
				i, *out.Repos[i-1].Priority, *out.Repos[i].Priority)
		}
	}
}

// hasSigningKey is always emitted, and true for every optional repo the catalog
// ships. The client warns on a false, so a nil would read as "unsigned" and warn
// on every repository.
func TestHandleListPackageReposReportsSigningKey(t *testing.T) {
	s, _ := newTestServer(t)
	out := s.getRepos(t, "")
	seen := map[string]bool{}
	for _, r := range out.Repos {
		if r.HasSigningKey == nil {
			t.Errorf("repo %q: hasSigningKey not serialized", r.Id)
			continue
		}
		seen[r.Id] = *r.HasSigningKey
		// Every optional repo carries a pkey.
		if !r.EnabledByDefault && !*r.HasSigningKey {
			t.Errorf("optional repo %q reports no signing key", r.Id)
		}
	}
	// The Ubuntu base repos are never given a pkey — toTemplateRepos skips base
	// repos entirely, so one would never be used — but they do carry a local
	// GPGKeyPath the picker's own search verifies against, so they must still
	// report true rather than warn the user about a verification gap they don't
	// have.
	for _, id := range []string{"ubuntu-noble-base", "ubuntu-resolute-base"} {
		if !seen[id] {
			t.Errorf("base repo %q reports no signing key despite its local keyring", id)
		}
	}
}

// The key URL stays server-side for the same reason the curated list does: the
// client needs only to know whether to warn.
func TestHandleListPackageReposOmitsTheKeyURL(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/package-repos", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); strings.Contains(body, "pkey") {
		t.Error("response carries the pkey URL; want only the hasSigningKey flag")
	}
}

// hasCuratedPackages is always emitted, and reports true for at least the base
// repos. The client hides its "Show frequently used" toggle on a false, so a nil
// would read as "no curated packages" for every repo and hide it everywhere.
func TestHandleListPackageReposReportsCuratedAvailability(t *testing.T) {
	s, _ := newTestServer(t)
	out := s.getRepos(t, "")
	curated := 0
	for _, r := range out.Repos {
		if r.HasCuratedPackages == nil {
			t.Errorf("repo %q: hasCuratedPackages not serialized", r.Id)
			continue
		}
		if *r.HasCuratedPackages {
			curated++
		}
	}
	if curated == 0 {
		t.Error("no repo reports curated packages; want at least the base repos")
	}
}

// The curated list itself stays server-side: the browser sends curated=true and
// the server filters, so publishing the names would be a second source of truth
// the UI could silently disagree with.
func TestHandleListPackageReposOmitsTheCuratedList(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/package-repos", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); strings.Contains(body, "curatedPackages\"") {
		t.Error("response carries the curatedPackages list; want only the hasCuratedPackages flag")
	}
}

func TestHandleListPackageReposOSFilter(t *testing.T) {
	s, _ := newTestServer(t)
	all := s.getRepos(t, "")

	// A known target filters to a non-empty subset of the full catalog.
	ubuntu := s.getRepos(t, "?os=ubuntu24")
	if len(ubuntu.Repos) == 0 {
		t.Fatal("os=ubuntu24 returned no repos")
	}
	if len(ubuntu.Repos) > len(all.Repos) {
		t.Errorf("filtered list (%d) larger than full catalog (%d)", len(ubuntu.Repos), len(all.Repos))
	}
	inAll := make(map[string]struct{}, len(all.Repos))
	for _, r := range all.Repos {
		inAll[r.Id] = struct{}{}
	}
	for _, r := range ubuntu.Repos {
		if _, ok := inAll[r.Id]; !ok {
			t.Errorf("filtered repo %q not present in the unfiltered catalog", r.Id)
		}
	}
	// Exactly one base repo is enabled by default per target — the OS's own.
	base := 0
	for _, r := range ubuntu.Repos {
		if r.EnabledByDefault {
			base++
		}
	}
	if base != 1 {
		t.Errorf("os=ubuntu24 has %d enabledByDefault repos, want exactly 1", base)
	}

	// A different target yields a different set (repos are OS-scoped).
	debian := s.getRepos(t, "?os=debian13")
	if len(debian.Repos) == 0 {
		t.Fatal("os=debian13 returned no repos")
	}
	if debian.Repos[0].Id == ubuntu.Repos[0].Id && len(debian.Repos) == len(ubuntu.Repos) {
		t.Errorf("debian13 and ubuntu24 returned the same repos; OS filter not applied")
	}

	// An unknown target is not an error: it just has nothing to offer, and the
	// empty list must serialize as [] rather than null so the UI can map over it.
	unknown := s.getRepos(t, "?os=no-such-os")
	if len(unknown.Repos) != 0 {
		t.Errorf("unknown os returned %d repos, want 0", len(unknown.Repos))
	}
	if unknown.Repos == nil {
		t.Error("empty repo list serialized as null, want []")
	}
}

// --- start build (error paths only; no real exec) ---

func TestHandleStartBuildErrors(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct {
		name, body string
		want       int
	}{
		{"bad json", `{`, http.StatusBadRequest},
		{"no match", `{"compose":{"vertical":"robotics","platform":"ptl","os":"ubuntu24","imageType":"iso"}}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader(c.body)))
			if rr.Code != c.want {
				t.Errorf("status = %d, want %d", rr.Code, c.want)
			}
		})
	}
}

// TestHandleStartBuildAccepted starts a real build against the fake ICT binary,
// which exits 0 immediately, so the handler returns 202 with the accepted
// envelope. The status is the build's real state at the instant the response is
// snapshotted: StartBuild launches the build goroutine and then reads the
// status, so under load (few CPUs, e.g. GOMAXPROCS=1) the fast-exiting fake can
// race all the way to success before that read. Accept any of the states this
// happy path can legitimately be in — not-started, running, or success — rather
// than pinning an early one and flaking when the goroutine wins the race.
func TestHandleStartBuildAccepted(t *testing.T) {
	s, _ := newTestServer(t)
	body := `{"compose":{"vertical":"robotics","sku":"amr","platform":"wcl","os":"ubuntu24","imageType":"iso"}}`
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader(body)))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body: %s)", rr.Code, rr.Body)
	}
	var acc httpapi.BuildAccepted
	if err := json.Unmarshal(rr.Body.Bytes(), &acc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if acc.BuildId == "" || !strings.HasPrefix(acc.LogsUrl, "/api/v1/builds/") ||
		!strings.HasSuffix(acc.LogsUrl, "/logs") {
		t.Errorf("unexpected accepted envelope: %+v", acc)
	}
	switch acc.Status {
	case httpapi.BuildStatus(service.StatusNotStarted),
		httpapi.BuildStatus(service.StatusRunning),
		httpapi.BuildStatus(service.StatusSuccess):
		// expected for a fast, successful build
	default:
		t.Errorf("status = %q, want not-started, running, or success", acc.Status)
	}
	// Wait for the async build goroutine to finish before returning, so its
	// writes under WorkDir complete before t.TempDir()'s deferred RemoveAll
	// runs. Otherwise cleanup races the still-running build and flakes with
	// "directory not empty".
	if h, ok := s.svc.Build(acc.BuildId); ok {
		<-h.Done()
	}
}

// --- artifacts / details handlers (through the mux, with path params) ---

func TestHandleBuildArtifacts(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/artifacts", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out httpapi.ArtifactList
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Status != "success" || len(out.Artifacts) != 1 {
		t.Errorf("artifacts response = %+v", out)
	}
	if out.Artifacts[0].Name != "image.raw.gz" {
		t.Errorf("artifact name = %q, want image.raw.gz", out.Artifacts[0].Name)
	}

	// missing build -> 404
	rr2 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/artifacts", nil))
	if rr2.Code != http.StatusNotFound {
		t.Errorf("missing build status = %d, want 404", rr2.Code)
	}
}

func TestHandleBuildDetails(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/details", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	var out httpapi.BuildDetails
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.BuildId != id || out.TemplateUrl != "/api/v1/builds/"+id+"/template" {
		t.Errorf("details mismatch: %+v", out)
	}

	// missing build -> 404
	rr2 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/details", nil))
	if rr2.Code != http.StatusNotFound {
		t.Errorf("missing build status = %d, want 404", rr2.Code)
	}
}

// --- history list ---

func TestHandleListBuilds(t *testing.T) {
	s, _ := newTestServer(t)
	s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out httpapi.BuildList
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Builds) != 1 {
		t.Fatalf("builds = %d, want 1", len(out.Builds))
	}
}

// The token entered for a build reaches the service trimmed, and the compose
// response reports OEP Installer use only when the template has it.
func TestOEPInstallerTokenMapping(t *testing.T) {
	t.Parallel()
	token := "  github_pat_x \n"
	req := toBuildRequest(httpapi.BuildRequest{Yaml: optStr("y"), OepInstallerToken: &token})
	if req.OEPInstallerToken != "github_pat_x" {
		t.Errorf("OEPInstallerToken = %q, want trimmed", req.OEPInstallerToken)
	}
	if got := fromComposeResult(&service.ComposeResult{}).OepInstaller; got != nil {
		t.Errorf("oepInstaller = %+v for a template without it, want nil", got)
	}
	got := fromComposeResult(&service.ComposeResult{
		OEPInstaller: service.OEPInstallerInfo{Uses: true, ServerToken: true},
	}).OepInstaller
	if got == nil || !got.Uses || !got.ServerToken {
		t.Errorf("oepInstaller = %+v, want uses and serverToken", got)
	}
}

// TestToDiskOverrideCarriesClusterCompression checks the API disk override keeps a
// qcow2 artifact's clusterCompression, so editing another disk field does not turn
// a plain qcow2 back into a compressed one.
func TestToDiskOverrideCarriesClusterCompression(t *testing.T) {
	var d httpapi.DiskOverride
	body := `{"name":"d","artifacts":[{"type":"qcow2","clusterCompression":false},{"type":"raw","compression":"gz"}]}`
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	got := toDiskOverride(&d)
	if len(got.Artifacts) != 2 {
		t.Fatalf("got %d artifacts, want 2", len(got.Artifacts))
	}
	if cc := got.Artifacts[0].ClusterCompression; cc == nil || *cc {
		t.Errorf("qcow2 clusterCompression = %v, want an explicit false", cc)
	}
	if got.Artifacts[1].ClusterCompression != nil {
		t.Errorf("raw clusterCompression = %v, want unset", got.Artifacts[1].ClusterCompression)
	}
}
