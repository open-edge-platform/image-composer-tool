package network

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func sumHex(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func TestDownloadVerifiedChecksTokenHeadersAndHash(t *testing.T) {
	var gotAuth, gotAccept string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAccept = r.Header.Get("Authorization"), r.Header.Get("Accept")
		_, _ = w.Write([]byte("deb-bytes"))
	}))
	defer srv.Close()
	ca := pemOf(srv)
	dst := filepath.Join(t.TempDir(), "x.deb")

	err := DownloadVerified(VerifiedDownload{
		URL: srv.URL + "/a/x.deb?ref=1", SHA256: strings.ToUpper(sumHex("deb-bytes")),
		Token: "s3cret", Headers: map[string]string{"Accept": "application/vnd.github.raw"}, CACertPEM: ca,
	}, dst)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer s3cret" || gotAccept != "application/vnd.github.raw" {
		t.Errorf("auth = %q, accept = %q", gotAuth, gotAccept)
	}
	if data, _ := os.ReadFile(dst); string(data) != "deb-bytes" {
		t.Errorf("content = %q", data)
	}
}

func TestDownloadVerifiedRejectsAWrongHashAndRemovesTheFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("tampered")) }))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "x.deb")
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb?token=abc", SHA256: sumHex("original"), CACertPEM: pemOf(srv)}, dst)
	if err == nil || !strings.Contains(err.Error(), "pinned sha256") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "token=abc") {
		t.Errorf("a query string must not appear in an error: %v", err)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Errorf("the mismatching file must be removed: %v", statErr)
	}
}

func TestDownloadVerifiedFailsOnAnUntrustedCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }))
	defer srv.Close()
	err := DownloadVerified(VerifiedDownload{URL: srv.URL, SHA256: sumHex("x")}, filepath.Join(t.TempDir(), "x"))
	if err == nil {
		t.Fatal("a server whose CA is not trusted must fail")
	}
}

func TestDownloadVerifiedRejectsHTTPErrorsAndMissingHash(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusNotFound) }))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "x")
	if err := DownloadVerified(VerifiedDownload{URL: srv.URL, SHA256: sumHex("x"), CACertPEM: pemOf(srv)}, dst); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v, want the status", err)
	}
	if err := DownloadVerified(VerifiedDownload{URL: srv.URL}, dst); err == nil {
		t.Error("a download with no sha256 must be refused")
	}
}

func TestDownloadVerifiedRejectsABadCACert(t *testing.T) {
	if err := DownloadVerified(VerifiedDownload{URL: "https://example.invalid/x", SHA256: sumHex("x"), CACertPEM: []byte("not pem")}, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("want an error for a CA file with no certificate")
	}
}

// pemOf returns the test server's certificate as PEM.
func pemOf(srv *httptest.Server) []byte {
	cert := srv.Certificate()
	return pemEncode(cert.Raw)
}

func pemEncode(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestDownloadVerifiedRefusesARedirectToPlainHTTP(t *testing.T) {
	plainHits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits++
		_, _ = w.Write([]byte("body"))
	}))
	defer plain.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
	}))
	defer tlsSrv.Close()
	dst := filepath.Join(t.TempDir(), "x")
	err := DownloadVerified(VerifiedDownload{URL: tlsSrv.URL, SHA256: sumHex("body"), Token: "s3cret", CACertPEM: pemOf(tlsSrv)}, dst)
	if err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("err = %v, want a refusal of the plain-http redirect", err)
	}
	if plainHits != 0 {
		t.Errorf("the plain-http server was contacted %d time(s); the token would have gone out in clear text", plainHits)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("the token is in the error: %v", err)
	}
}

func TestDownloadVerifiedKeepsCredentialsOnlyForTheOriginalHost(t *testing.T) {
	var gotAuth, gotKey, gotReferer string
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotKey, gotReferer = r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("Referer")
		_, _ = w.Write([]byte("body"))
	}))
	defer other.Close()
	var sameAuth, sameKey string
	var origin *httptest.Server
	origin = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/again":
			http.Redirect(w, r, origin.URL+"/final", http.StatusFound)
		default:
			sameAuth, sameKey = r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
			_, _ = w.Write([]byte("body"))
		}
	}))
	defer origin.Close()
	// Both test servers use the same certificate authority, so one PEM covers them.
	ca := append(pemOf(origin), pemOf(other)...)
	d := VerifiedDownload{SHA256: sumHex("body"), Token: "s3cret", Headers: map[string]string{"X-Api-Key": "k1"}, CACertPEM: ca}

	// The starting URL carries a signed query, which net/http would repeat in a Referer.
	d.URL = origin.URL + "/away?token=signed-secret"
	if err := DownloadVerified(d, filepath.Join(t.TempDir(), "a")); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "" || gotKey != "" || gotReferer != "" {
		t.Errorf("another host received credentials: Authorization %q, X-Api-Key %q, Referer %q", gotAuth, gotKey, gotReferer)
	}

	d.URL = origin.URL + "/again"
	if err := DownloadVerified(d, filepath.Join(t.TempDir(), "b")); err != nil {
		t.Fatal(err)
	}
	if sameAuth != "Bearer s3cret" || sameKey != "k1" {
		t.Errorf("the original host must keep its credentials across a same-host redirect, got %q and %q", sameAuth, sameKey)
	}
}

func TestDownloadVerifiedRefusesAPlainHTTPURLBeforeSendingAnything(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb?token=abc", SHA256: sumHex("x"), Token: "s3cret"}, filepath.Join(t.TempDir(), "x.deb"))
	if err == nil || !strings.Contains(err.Error(), "only https") || strings.Contains(err.Error(), "token=abc") {
		t.Fatalf("err = %v", err)
	}
	if hits != 0 {
		t.Errorf("the server received %d request(s); a plain http URL must not be contacted", hits)
	}
}

func TestDownloadVerifiedNeverWritesThroughAnExistingEntry(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("new")) }))
	defer srv.Close()
	dir := t.TempDir()
	victim, link, plain := filepath.Join(dir, "victim"), filepath.Join(dir, "link.deb"), filepath.Join(dir, "plain.deb")
	for path, content := range map[string]string{victim: "precious", plain: "old"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{link, plain} {
		if err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("new"), CACertPEM: pemOf(srv)}, dst); err == nil {
			t.Errorf("%s: an existing destination must be refused", filepath.Base(dst))
		}
	}
	for path, want := range map[string]string{victim: "precious", plain: "old"} {
		if data, _ := os.ReadFile(path); string(data) != want {
			t.Errorf("%s was written to: %q", filepath.Base(path), data)
		}
	}
}

func TestDownloadVerifiedErrorsHideURLSecrets(t *testing.T) {
	// A redirect's target is never named; the download's own redacted URL may be.
	check := func(name string, err error, leaks ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		for _, leak := range append([]string{"secret", "password"}, leaks...) {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: %q leaked into the error: %v", name, leak, err)
			}
		}
	}
	check("malformed starting URL", DownloadVerified(VerifiedDownload{URL: "https://user:password@example.com/%zz?token=secret", SHA256: sumHex("x")}, filepath.Join(t.TempDir(), "x.deb")))
	for _, location := range []string{
		"https://example.com/%zz?token=secret",
		"https://example.com/%zz?token='secret'",
		`https://example.com/%zz?token="secret"`,
		"//user:password@example.com/%zz",
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		}))
		err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("x"), CACertPEM: pemOf(srv)}, filepath.Join(t.TempDir(), "x.deb"))
		srv.Close()
		check("redirect to "+location, err, "example.com")
	}
	check("opaque URL", DownloadVerified(VerifiedDownload{URL: "https:user:password@example.com/x.deb?token=secret", SHA256: sumHex("x")}, filepath.Join(t.TempDir(), "x.deb")))

	// A malformed trailer is echoed in the error net/http returns while reading the body.
	trailer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X\r\n\r\n4\r\nbody\r\n0\r\nBearer secret-token\r\n\r\n"))
	}))
	defer trailer.Close()
	check("malformed trailer", DownloadVerified(VerifiedDownload{URL: trailer.URL + "/x.deb", SHA256: sumHex("body"), CACertPEM: pemOf(trailer)}, filepath.Join(t.TempDir(), "x.deb")))
}

// hangingServer sends what start writes, flushed, and then nothing more.
func hangingServer(t *testing.T, start func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start(w)
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(done); srv.Close() })
	return srv
}

func partialBody(w http.ResponseWriter) { _, _ = w.Write([]byte("part")) }

func TestDownloadVerifiedGivesUpOnABodyThatStalls(t *testing.T) {
	srv := hangingServer(t, partialBody)
	dst := filepath.Join(t.TempDir(), "x.deb")
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("x"), CACertPEM: pemOf(srv), IdleTimeout: 200 * time.Millisecond}, dst)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Errorf("the partial file must be removed: %v", statErr)
	}
}

func TestDownloadVerifiedGivesUpOnARedirectWhoseBodyStalls(t *testing.T) {
	srv := hangingServer(t, func(w http.ResponseWriter) {
		w.Header().Set("Location", "/elsewhere")
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusFound)
	})
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("x"), CACertPEM: pemOf(srv), IdleTimeout: 200 * time.Millisecond}, filepath.Join(t.TempDir(), "x.deb"))
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadVerifiedAcceptsARedirectBodyThatKeepsArriving(t *testing.T) {
	// The body of a redirect is read by net/http itself. It is slower in total than
	// the idle time, but never idle for that long, so the download must go on.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			_, _ = w.Write([]byte("payload"))
			return
		}
		w.Header().Set("Location", "/final")
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusFound)
		for i := 0; i < 10; i++ {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "x.deb")
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("payload"), CACertPEM: pemOf(srv), IdleTimeout: 200 * time.Millisecond}, dst)
	if err != nil {
		t.Fatalf("a redirect body that keeps arriving was cut off: %v", err)
	}
}

func TestDownloadVerifiedContextStopsWhenCancelled(t *testing.T) {
	srv := hangingServer(t, partialBody)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := DownloadVerifiedContext(ctx, VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("x"), CACertPEM: pemOf(srv)}, filepath.Join(t.TempDir(), "x.deb")); err == nil {
		t.Fatal("a cancelled download must fail")
	}
}

func TestIdleReaderExpiryIsSafeWhenAReadResetsAFiredTimer(t *testing.T) {
	ir := newIdleReader(strings.NewReader("x"), 10*time.Millisecond, func() {})
	<-ir.fired
	// A read just as the timer expires resets it; the expiry then runs a second time.
	ir.timer.Reset(10 * time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	if !ir.stalled() {
		t.Error("the reader must report the stall")
	}
}

func TestDownloadVerifiedStopsAtTheByteLimit(t *testing.T) {
	// A chunked body has no Content-Length, so only the streaming limit can stop it;
	// the server keeps sending until the client gives up.
	chunked := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		block := make([]byte, 1024)
		for i := 0; i < 1<<20; i++ {
			if _, err := w.Write(block); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	defer chunked.Close()
	declared := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 4096))
	}))
	defer declared.Close()

	for name, srv := range map[string]*httptest.Server{"streamed": chunked, "declared": declared} {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "x.bin")
			err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x?token=abc", SHA256: sumHex("x"), CACertPEM: pemOf(srv), MaxBytes: 2048}, dst)
			if err == nil || !strings.Contains(err.Error(), "limit of 2048") {
				t.Fatalf("err = %v, want the limit", err)
			}
			if strings.Contains(err.Error(), "token=abc") {
				t.Errorf("a query string must not appear in an error: %v", err)
			}
			if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
				t.Errorf("the partial file must be removed: %v", statErr)
			}
		})
	}
}

// A TLS-inspecting proxy holds the headers of a large file until it has scanned it.
func TestVerifiedClientWaitsAsLongForHeadersAsPackageDownloads(t *testing.T) {
	t.Parallel()
	client, err := verifiedClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.ResponseHeaderTimeout != downloadResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", transport.ResponseHeaderTimeout, downloadResponseHeaderTimeout)
	}
}

func TestScrubbedErrorNamesNoHostOrCertificateName(t *testing.T) {
	cert := &x509.Certificate{DNSNames: []string{"secret-token.example.com"}}
	for name, err := range map[string]error{
		"hostname": x509.HostnameError{Certificate: cert, Host: "secret-token.example.com"},
		"dns":      &net.OpError{Op: "dial", Err: &net.DNSError{Name: "secret-token.example.com", Err: "no such host"}},
		"dial":     &net.OpError{Op: "dial", Addr: &net.TCPAddr{}, Err: errors.New("connect to secret-token.example.com refused")},
		"invalid":  x509.CertificateInvalidError{Cert: cert, Reason: x509.Expired, Detail: "secret-token"},
	} {
		got := scrubbedError{err}.Error()
		if strings.Contains(got, "secret") {
			t.Errorf("%s: the error repeats a name: %q", name, got)
		}
	}
	var hostname x509.HostnameError
	if !errors.As(scrubbedError{x509.HostnameError{Certificate: cert, Host: "h"}}, &hostname) {
		t.Error("the wrapped error must stay reachable")
	}
}

type recordingTransport struct {
	watch       *idleReader
	idleInCall  time.Duration
	idleClosed  int
	statusAfter int
}

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.idleInCall = time.Duration(r.watch.idle.Load())
	return &http.Response{StatusCode: r.statusAfter, Body: io.NopCloser(strings.NewReader("x"))}, nil
}

func (r *recordingTransport) CloseIdleConnections() { r.idleClosed++ }

func TestProgressTransportGivesEachRequestTheHeaderWaitAndEachBodyTheIdleTime(t *testing.T) {
	watch := newIdleReader(nil, time.Hour, func() {})
	defer watch.stop()
	next := &recordingTransport{watch: watch, statusAfter: http.StatusFound}
	tr := progressTransport{next: next, watch: watch, headerWait: 5 * time.Minute, bodyIdle: time.Minute}
	// A redirect response is followed by another request: each one starts with the
	// header allowance and each response body gets the idle time.
	for i := 0; i < 2; i++ {
		resp, err := tr.RoundTrip(&http.Request{})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if next.idleInCall != 5*time.Minute {
			t.Errorf("request %d waited for headers with %v, want 5m", i, next.idleInCall)
		}
		if got := time.Duration(watch.idle.Load()); got != time.Minute {
			t.Errorf("response %d body has %v, want 1m", i, got)
		}
	}
	tr.CloseIdleConnections()
	if next.idleClosed != 1 {
		t.Error("CloseIdleConnections must reach the transport underneath")
	}
}

func TestDownloadVerifiedAcceptsTheLargestSizeLimit(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("payload")) }))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "x.deb")
	err := DownloadVerified(VerifiedDownload{URL: srv.URL + "/x.deb", SHA256: sumHex("payload"), CACertPEM: pemOf(srv), MaxBytes: math.MaxInt64}, dst)
	if err != nil {
		t.Fatalf("a download with the largest limit failed: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "payload" {
		t.Errorf("content = %q", data)
	}
}

func TestDownloadVerifiedDropsTheRefererOnEveryRedirectIncludingAViaAnIntermediateHost(t *testing.T) {
	var finalReferer, viaReferer string
	var origin *httptest.Server
	via := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		viaReferer = r.Header.Get("Referer")
		// The intermediate host sends the client back, from a URL with a signed query.
		http.Redirect(w, r, origin.URL+"/final", http.StatusFound)
	}))
	defer via.Close()
	origin = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, via.URL+"/signed?sig=intermediate-secret", http.StatusFound)
		case "/hop":
			http.Redirect(w, r, origin.URL+"/final", http.StatusFound)
		default:
			finalReferer = r.Header.Get("Referer")
			_, _ = w.Write([]byte("body"))
		}
	}))
	defer origin.Close()
	d := VerifiedDownload{SHA256: sumHex("body"), CACertPEM: append(pemOf(origin), pemOf(via)...)}

	// origin -> via -> origin: the last request is to the original host, and the
	// Referer net/http would set is the URL of the intermediate host.
	d.URL = origin.URL + "/start?token=first-secret"
	if err := DownloadVerified(d, filepath.Join(t.TempDir(), "a")); err != nil {
		t.Fatal(err)
	}
	if finalReferer != "" || viaReferer != "" {
		t.Errorf("a Referer was sent: to the original host %q, to the intermediate host %q", finalReferer, viaReferer)
	}
	// A same-host redirect carries none either.
	finalReferer = "unset"
	d.URL = origin.URL + "/hop?token=first-secret"
	if err := DownloadVerified(d, filepath.Join(t.TempDir(), "b")); err != nil {
		t.Fatal(err)
	}
	if finalReferer != "" {
		t.Errorf("a same-host redirect sent Referer %q", finalReferer)
	}
}

func TestDownloadVerifiedPublishesOnlyAVerifiedFile(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			w.Header().Set("Content-Length", "8")
			_, _ = w.Write([]byte("body"))
			w.(http.Flusher).Flush()
			close(started)
			<-release
			_, _ = w.Write([]byte("more"))
			return
		}
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	dst := filepath.Join(dir, "x.bin")

	done := make(chan error, 1)
	go func() {
		done <- DownloadVerified(VerifiedDownload{URL: srv.URL + "/slow", SHA256: sumHex("bodymore"), CACertPEM: pemOf(srv)}, dst)
	}()
	<-started
	// Mid-download the final path holds nothing; the bytes so far are in a temporary file.
	if _, err := os.Lstat(dst); err == nil {
		t.Error("the destination exists before the digest was checked")
	}
	var entries []os.DirEntry
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if entries, _ = os.ReadDir(dir); len(entries) == 1 {
			break
		}
	}
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".download-") {
		t.Errorf("directory = %v, want one temporary file", entries)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "bodymore" {
		t.Errorf("destination = %q", data)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a temporary file is left after the publish: %v", entries)
	}

	// A wrong digest and a body over the limit leave nothing at all.
	for name, d := range map[string]VerifiedDownload{
		"wrong digest": {URL: srv.URL + "/ok", SHA256: sumHex("other"), CACertPEM: pemOf(srv)},
		"over limit":   {URL: srv.URL + "/ok", SHA256: sumHex("body"), CACertPEM: pemOf(srv), MaxBytes: 2},
	} {
		empty := t.TempDir()
		if err := DownloadVerified(d, filepath.Join(empty, "y.bin")); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if entries, _ := os.ReadDir(empty); len(entries) != 0 {
			t.Errorf("%s: files left behind: %v", name, entries)
		}
	}
}

func TestDownloadVerifiedHasNoOverallDeadlineOnTheClient(t *testing.T) {
	client, err := verifiedClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	if client.Timeout != 0 {
		t.Errorf("client.Timeout = %s; a download is bounded by the idle timeout, not by a deadline", client.Timeout)
	}
}

func TestPublishWithoutHardLinksNeverReplacesAnExistingFile(t *testing.T) {
	origLink := linkFn
	linkFn = func(string, string) error { return syscall.EPERM }
	t.Cleanup(func() { linkFn = origLink })

	dir := t.TempDir()
	tmp := filepath.Join(dir, ".f.download-1")
	dst := filepath.Join(dir, "f")
	if err := os.WriteFile(tmp, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The rename must refuse to replace, whatever an earlier check saw.
	if err := publishNoReplace(tmp, dst); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("an existing file was not refused: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "first" {
		t.Errorf("the existing file was replaced: %q", b)
	}

	// Without an existing file the rename publishes.
	other := filepath.Join(dir, "g")
	if err := publishNoReplace(tmp, other); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "second" {
		t.Errorf("published content %q", b)
	}
}

func TestPublishFailsClosedWhenNothingAtomicIsAvailable(t *testing.T) {
	origLink, origRename := linkFn, renameNoReplaceFn
	linkFn = func(string, string) error { return syscall.ENOTSUP }
	renameNoReplaceFn = func(string, string) error { return syscall.EINVAL }
	t.Cleanup(func() { linkFn, renameNoReplaceFn = origLink, origRename })

	dir := t.TempDir()
	tmp := filepath.Join(dir, ".f.download-1")
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "f")
	if err := publishNoReplace(tmp, dst); err == nil {
		t.Fatal("the file was published without an atomic no-replace operation")
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Error("a destination was created")
	}
}

func TestDownloadVerifiedAcceptsADestinationNameAtTheFilesystemLimit(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), strings.Repeat("a", 255))
	if err := DownloadVerified(VerifiedDownload{URL: srv.URL, SHA256: sumHex("body"), CACertPEM: pemOf(srv)}, dst); err != nil {
		t.Fatalf("a 255-byte name was refused: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "body" {
		t.Errorf("destination = %q", data)
	}
}

func TestNewVerifiedDownloadReadsTheTokenAndCAAndHidesURLCredentials(t *testing.T) {
	const raw = "https://user:password@example.com/x.deb?token=secret"
	t.Setenv("ICT_TEST_TOKEN", "tok")
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, []byte("pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := NewVerifiedDownload(raw, sumHex("x"), "ICT_TEST_TOKEN", nil, caFile)
	if err != nil || d.Token != "tok" || string(d.CACertPEM) != "pem" {
		t.Fatalf("got %+v, %v", d, err)
	}
	t.Setenv("ICT_TEST_UNSET_TOKEN", "")
	_, unset := NewVerifiedDownload(raw, sumHex("x"), "ICT_TEST_UNSET_TOKEN", nil, "")
	_, noCA := NewVerifiedDownload(raw, sumHex("x"), "", nil, "/nonexistent/ca.pem")
	for name, err := range map[string]error{"unset token": unset, "unreadable CA": noCA} {
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		for _, leak := range []string{"user:password", "password", "secret"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: %q leaked into the error: %v", name, leak, err)
			}
		}
	}
}

func TestParseURLErrorDoesNotRepeatTheURL(t *testing.T) {
	t.Parallel()
	if _, err := ParseURL("https://h.example.com/%zz?token=SECRET"); err == nil {
		t.Fatal("expected a parse error")
	} else if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("the error repeats the URL: %v", err)
	}
	if u, err := ParseURL("https://h.example.com/a"); err != nil || u.Host != "h.example.com" {
		t.Errorf("a valid URL: %v %v", u, err)
	}
}
