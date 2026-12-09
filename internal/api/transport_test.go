// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// --- middleware / helpers ---

const testToken = "test-token"

// withTestAuth adds the API token to requests that do not set Authorization,
// so tests aimed at other middleware are not stopped by the token check.
func withTestAuth(h http.Handler, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		h.ServeHTTP(w, r)
	})
}

func TestRequireToken(t *testing.T) {
	called := false
	h := withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}), allowedOrigins(""), newAPIAuth(testToken))

	cases := []struct {
		name, method, path, auth string
		want                     int
	}{
		{"no token", http.MethodGet, "/api/v1/builds", "", http.StatusUnauthorized},
		{"wrong token", http.MethodGet, "/api/v1/builds", "Bearer wrong", http.StatusUnauthorized},
		{"token without Bearer", http.MethodGet, "/api/v1/builds", testToken, http.StatusUnauthorized},
		{"token as prefix", http.MethodGet, "/api/v1/builds", "Bearer " + testToken + "x", http.StatusUnauthorized},
		{"POST without token", http.MethodPost, "/api/v1/builds", "", http.StatusUnauthorized},
		{"valid token", http.MethodGet, "/api/v1/builds", "Bearer " + testToken, http.StatusOK},
		{"UI file needs no token", http.MethodGet, "/", "", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != c.want {
				t.Fatalf("status = %d, want %d", rr.Code, c.want)
			}
			if called != (c.want == http.StatusOK) {
				t.Errorf("handler called = %v, want %v", called, c.want == http.StatusOK)
			}
			if c.want == http.StatusUnauthorized && rr.Header().Get("WWW-Authenticate") == "" {
				t.Error("401 without WWW-Authenticate")
			}
		})
	}

	// A CORS preflight carries no Authorization header and must still succeed.
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/builds", nil)
	req.Header.Set("Origin", viteDevOrigin)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rr.Code)
	}
	if got := rr.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Authorization") {
		t.Errorf("Access-Control-Allow-Headers = %q, want Authorization", got)
	}
}

func TestDownloadTicket(t *testing.T) {
	auth := newAPIAuth(testToken)
	h := withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), allowedOrigins(""), auth)
	const path = "/api/v1/builds/b1/artifacts/disk.raw"
	get := func(target, method string) int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
		return rr.Code
	}
	issue := func(p string) string {
		tk, err := auth.issueTicket(p)
		if err != nil {
			t.Fatalf("issueTicket: %v", err)
		}
		return tk
	}

	tk := issue(path)
	if code := get(path+"?ticket="+tk, http.MethodGet); code != http.StatusOK {
		t.Fatalf("first use: status = %d, want 200", code)
	}
	if code := get(path+"?ticket="+tk, http.MethodGet); code != http.StatusUnauthorized {
		t.Errorf("second use: status = %d, want 401 (single-use)", code)
	}
	if code := get("/api/v1/builds/b1/logfile?ticket="+issue(path), http.MethodGet); code != http.StatusUnauthorized {
		t.Errorf("other path: status = %d, want 401", code)
	}
	if code := get(path+"?ticket="+issue(path), http.MethodDelete); code != http.StatusUnauthorized {
		t.Errorf("non-GET with ticket: status = %d, want 401", code)
	}
	expired := issue(path)
	auth.mu.Lock()
	auth.tickets[expired] = downloadTicket{path: path, expires: time.Now().Add(-time.Second)}
	auth.mu.Unlock()
	if code := get(path+"?ticket="+expired, http.MethodGet); code != http.StatusUnauthorized {
		t.Errorf("expired ticket: status = %d, want 401", code)
	}
}

func TestCreateDownloadTicketEndpoint(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/download-tickets",
		strings.NewReader(`{"path":"/api/v1/builds/b1/logfile"}`)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body: %s)", rr.Code, rr.Body)
	}
	var resp struct{ Ticket string }
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Ticket) != 43 || !s.auth.redeemTicket(resp.Ticket, "/api/v1/builds/b1/logfile") {
		t.Errorf("ticket %q is not redeemable for the requested path", resp.Ticket)
	}
	for _, p := range []string{"/api/v1/builds", "/api/v1/manifest", "/etc/passwd", "/api/v1/builds/b1/../x/logfile"} {
		rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/download-tickets",
			strings.NewReader(`{"path":"`+p+`"}`)))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("path %q: status = %d, want 400", p, rr.Code)
		}
	}
}

func TestNewGeneratesAPIToken(t *testing.T) {
	a, err := New(Config{Addr: "127.0.0.1:9000", TemplatesDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b, err := New(Config{TemplatesDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(a.token) != 43 || a.token == b.token {
		t.Fatalf("tokens %q and %q: want two distinct 256-bit tokens", a.token, b.token)
	}
	if got, want := a.UIURL(), "http://localhost:9000/#token="+a.token; got != want {
		t.Errorf("UIURL = %q, want %q", got, want)
	}
	if got, want := b.DevUIURL(), "http://localhost:5174/#token="+b.token; got != want {
		t.Errorf("DevUIURL = %q, want %q", got, want)
	}
}

func TestWriteJSONAndError(t *testing.T) {
	rr := httptest.NewRecorder()
	writeJSON(rr, http.StatusTeapot, map[string]string{"k": "v"})
	if rr.Code != http.StatusTeapot || rr.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("writeJSON code=%d ct=%q", rr.Code, rr.Header().Get("Content-Type"))
	}

	rr2 := httptest.NewRecorder()
	writeError(rr2, http.StatusBadRequest, "CODE", "message")
	var eb errorBody
	if err := json.Unmarshal(rr2.Body.Bytes(), &eb); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if eb.Error.Code != "CODE" || eb.Error.Message != "message" {
		t.Fatalf("error body = %+v", eb)
	}
}

func TestCORSExactOriginAllowList(t *testing.T) {
	called := false
	h := withTestAuth(withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}), allowedOrigins("127.0.0.1:8080"), newAPIAuth(testToken)), testToken)

	cases := []struct {
		origin string
		want   int
	}{
		{"http://localhost:8080", http.StatusOK},
		{"http://localhost:5174", http.StatusOK},
		{"", http.StatusOK},
		{"http://127.0.0.1:8080", http.StatusForbidden},
		{"https://localhost:8080", http.StatusForbidden},
		{"http://localhost:9999", http.StatusForbidden},
		{"http://localhost:5173", http.StatusForbidden},
		{"http://[::1]:8080", http.StatusForbidden},
		{"https://evil.example.com", http.StatusForbidden},
		{"null", http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.origin, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != c.want {
				t.Fatalf("status = %d, want %d", rr.Code, c.want)
			}
			if called != (c.want == http.StatusOK) {
				t.Errorf("handler called = %v, want %v", called, c.want == http.StatusOK)
			}
			acao := rr.Header().Get("Access-Control-Allow-Origin")
			if c.want == http.StatusOK && acao != c.origin {
				t.Errorf("ACAO = %q, want %q", acao, c.origin)
			}
			if c.want != http.StatusOK && acao != "" {
				t.Errorf("ACAO = %q, want empty for a rejected origin", acao)
			}
		})
	}

	// A preflight from an allowed origin is answered without reaching the handler.
	called = false
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/builds", nil)
	req.Header.Set("Origin", "http://localhost:5174")
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent || called {
		t.Fatalf("preflight status = %d, handler called = %v; want 204 and false", rr.Code, called)
	}

	// The UI's static files are not API operations and load from any origin.
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/assets/index.css", nil)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("static asset status = %d, want 200", rr.Code)
	}
}

func TestAllowedOriginsFollowsListenPort(t *testing.T) {
	cases := map[string][]string{
		"127.0.0.1:8080": {"http://localhost:8080", "http://localhost:5174"},
		"127.0.0.1:9000": {"http://localhost:9000", "http://localhost:5174"},
		"":               {"http://localhost:8080", "http://localhost:5174"},
	}
	for addr, want := range cases {
		got := allowedOrigins(addr)
		if len(got) != len(want) {
			t.Errorf("allowedOrigins(%q) = %v, want %v", addr, got, want)
			continue
		}
		for _, o := range want {
			if !got[o] {
				t.Errorf("allowedOrigins(%q) missing %q", addr, o)
			}
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := withTestAuth(withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), allowedOrigins(""), newAPIAuth(testToken)), testToken)
	want := map[string]string{
		"Content-Security-Policy": contentSecurityPolicy,
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
	}
	// Successful, rejected and error responses all carry the headers.
	reqs := map[string]*http.Request{
		"GET":             httptest.NewRequest(http.MethodGet, "/", nil),
		"rejected origin": httptest.NewRequest(http.MethodGet, "/api/v1/builds", nil),
		"rejected body":   httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader("x")),
	}
	reqs["rejected origin"].Header.Set("Origin", "https://evil.example.com")
	for name, req := range reqs {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		for k, v := range want {
			if got := rr.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got, v)
			}
		}
	}
	for _, d := range []string{"default-src 'self'", "script-src 'self'", "object-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(contentSecurityPolicy, d) {
			t.Errorf("CSP missing %q", d)
		}
	}
	if strings.Contains(contentSecurityPolicy, "unsafe-") {
		t.Errorf("CSP must not allow unsafe-inline/unsafe-eval: %s", contentSecurityPolicy)
	}
}

func TestRecoverPanic(t *testing.T) {
	h := withTestAuth(withMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom")
	}), allowedOrigins(""), newAPIAuth(testToken)), testToken)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("panic recovery status = %d, want 500", rr.Code)
	}
}

func TestRequireJSONBodyContentType(t *testing.T) {
	called := false
	h := withTestAuth(withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}), allowedOrigins(""), newAPIAuth(testToken)), testToken)
	cases := []struct {
		name, method, contentType string
		want                      int
	}{
		{"text/plain POST is rejected", http.MethodPost, "text/plain", http.StatusUnsupportedMediaType},
		{"form POST is rejected", http.MethodPost, "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"missing Content-Type is rejected", http.MethodPost, "", http.StatusUnsupportedMediaType},
		{"JSON POST is accepted", http.MethodPost, "application/json", http.StatusOK},
		{"JSON with charset is accepted", http.MethodPost, "application/json; charset=utf-8", http.StatusOK},
		{"GET needs no Content-Type", http.MethodGet, "", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(c.method, "/api/v1/builds", strings.NewReader(`{}`))
			if c.contentType != "" {
				req.Header.Set("Content-Type", c.contentType)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != c.want {
				t.Fatalf("status = %d, want %d", rr.Code, c.want)
			}
			if called != (c.want == http.StatusOK) {
				t.Errorf("handler called = %v, want %v", called, c.want == http.StatusOK)
			}
		})
	}
}

func TestRequireJSONBodySizeLimit(t *testing.T) {
	s, _ := newTestServer(t)
	big := `{"yaml":"` + strings.Repeat("a", maxRequestBodyBytes) + `"}`

	// Declared length over the cap is rejected before the handler runs.
	rr := s.do(httptest.NewRequest(http.MethodPost, "/api/v1/templates/validate", strings.NewReader(big)))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversize: status = %d, want 413", rr.Code)
	}

	// A body with no declared length is cut off while decoding.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/templates/validate", strings.NewReader(big))
	req.ContentLength = -1
	rr = s.do(req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("streamed oversize: status = %d, want 413", rr.Code)
	}
}

// --- server construction + routing ---

func TestNewAppliesDefaults(t *testing.T) {
	s, err := New(Config{TemplatesDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.svc == nil {
		t.Fatal("service not initialized")
	}
	// Routed manifest request works end to end through the mux + middleware.
	srv := httptest.NewServer(withTestAuth(withMiddleware(s.routes(), s.origins, s.auth), s.token))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/manifest")
	if err != nil {
		t.Fatalf("GET manifest: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("routed manifest status = %d", resp.StatusCode)
	}
}

// --- sse event formatting ---

func TestSendEvent(t *testing.T) {
	rr := httptest.NewRecorder()
	sendEvent(rr, "log", map[string]string{"message": "hello"})
	out := rr.Body.String()
	if !strings.Contains(out, "event: log\n") || !strings.Contains(out, `"message":"hello"`) {
		t.Fatalf("sse output = %q", out)
	}
	if !strings.HasSuffix(out, "\n\n") {
		t.Fatalf("sse event must end with blank line: %q", out)
	}
}

// --- sse log stream ---

func TestHandleBuildLogsMissingBuild(t *testing.T) {
	s, _ := newTestServer(t)
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/logs", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
}

// handleBuildLogs streams a completed build's buffered logs plus a terminal
// complete event, then returns.
func TestHandleBuildLogsCompletedBuild(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/logs", nil))
	out := rr.Body.String()
	if !strings.Contains(out, "event: log") {
		t.Errorf("missing log event: %q", out)
	}
	if !strings.Contains(out, "event: complete") {
		t.Errorf("missing complete event: %q", out)
	}
}

// --- template / logfile / artifact downloads ---

func TestHandleBuildTemplate(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/template", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/yaml" {
		t.Errorf("Content-Type = %q, want application/yaml", ct)
	}
	if !strings.Contains(rr.Body.String(), "name: test-image") {
		t.Errorf("body missing template content: %q", rr.Body.String())
	}

	// missing build -> 404
	rr2 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/template", nil))
	if rr2.Code != http.StatusNotFound {
		t.Errorf("missing build status = %d, want 404", rr2.Code)
	}
}

func TestHandleBuildLogFile(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/logfile", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", rr.Header().Get("Content-Type"))
	}

	// missing build -> 404
	rr2 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/logfile", nil))
	if rr2.Code != http.StatusNotFound {
		t.Errorf("missing build status = %d, want 404", rr2.Code)
	}
}

func TestHandleBuildArtifactDownloadStreams(t *testing.T) {
	// Success path: the fake ICT writes a real artifact inside the build work dir,
	// so the service opens it and the handler streams it to completion. Guards the
	// error-logging added around io.Copy/Close against regressing the happy path.
	s, _ := newTestServerWithICT(t, fakeICTRealArtifact)
	id := s.seedBuild(t)

	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/artifacts/image.raw.gz", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body)
	}
	if got := rr.Body.String(); got != "artifact-bytes" {
		t.Errorf("body = %q, want %q", got, "artifact-bytes")
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("Content-Type = %q, want application/octet-stream", ct)
	}
	if cd := rr.Header().Get("Content-Disposition"); !strings.Contains(cd, "image.raw.gz") {
		t.Errorf("Content-Disposition = %q, want it to name the artifact", cd)
	}
}

func TestHandleBuildArtifactDownloadMissing(t *testing.T) {
	s, _ := newTestServer(t)
	id := s.seedBuild(t)

	// The seeded artifact path (/output/image.raw.gz) is outside the build work
	// dir, so the service rejects the download with 403 — exercises the guard.
	rr := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/artifacts/image.raw.gz", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body: %s)", rr.Code, rr.Body)
	}

	// unknown artifact name -> 404
	rr2 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/"+id+"/artifacts/nope.iso", nil))
	if rr2.Code != http.StatusNotFound {
		t.Errorf("unknown artifact status = %d, want 404", rr2.Code)
	}

	// missing build -> 404
	rr3 := s.do(httptest.NewRequest(http.MethodGet, "/api/v1/builds/nope/artifacts/x.iso", nil))
	if rr3.Code != http.StatusNotFound {
		t.Errorf("missing build status = %d, want 404", rr3.Code)
	}
}
