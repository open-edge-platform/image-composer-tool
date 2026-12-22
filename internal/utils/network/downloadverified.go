package network

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// defaultIdleTimeout is how long a download may receive no data before it is given
// up. net/http does not bound a body that stops arriving.
const defaultIdleTimeout = time.Minute

// VerifiedDownload describes one download whose content is pinned by a SHA-256.
type VerifiedDownload struct {
	URL    string
	SHA256 string // hex, either case
	// Token is sent as "Authorization: Bearer <Token>", with the custom headers, only
	// to the host the download started at: a redirect to another host drops them, and
	// a redirect to a URL that is not https is refused.
	Token   string
	Headers map[string]string
	// CACertPEM is one more certificate authority to trust besides the system's.
	CACertPEM []byte
	// IdleTimeout is how long the download may stall before it fails (default one minute).
	IdleTimeout time.Duration
	// MaxBytes is the most the download may write (default DefaultMaxDownloadBytes). A
	// server that keeps sending a body with the wrong digest would otherwise fill the
	// disk before the digest is checked.
	MaxBytes int64
}

// DefaultMaxDownloadBytes is the size limit of a download that sets no MaxBytes. It
// is a ceiling against a wrong or hostile server filling the disk before the digest
// can be checked, not an estimate of any artifact: it is sized for the largest file
// the callers fetch (an installer image is around 6 GiB), and a caller whose
// artifact is known to be smaller sets MaxBytes to a tighter bound.
const DefaultMaxDownloadBytes int64 = 8 << 30

// DownloadVerified fetches d.URL into dstPath and fails, removing the file, when
// the content does not have the pinned SHA-256. dstPath must not exist: it is created
// exclusively, so a file or link already there is never written through. Only https
// URLs are accepted, and the token and headers never appear in an error message.
func DownloadVerified(d VerifiedDownload, dstPath string) error {
	return DownloadVerifiedContext(context.Background(), d, dstPath)
}

// DownloadVerifiedContext is DownloadVerified that stops when ctx is cancelled, and
// that fails when the body stops arriving for d.IdleTimeout.
//
// The time a download may take is bounded in these ways, and by no overall deadline:
// http.Client.Timeout is zero (NewSecureHTTPClient sets none), because an artifact of
// several GiB over a slow link takes as long as it takes. The bounds are the
// transport's dial (30 s) and TLS handshake (10 s) timeouts; the wait for the response
// headers (downloadResponseHeaderTimeout, which a proxy that scans the file needs);
// the idle timeout, which fails a connection, a redirect body or a body that goes
// quiet for d.IdleTimeout; the cancellation of ctx; and MaxBytes.
func DownloadVerifiedContext(ctx context.Context, d VerifiedDownload, dstPath string) error {
	want := strings.ToLower(strings.TrimSpace(d.SHA256))
	if want == "" {
		return fmt.Errorf("download of %s has no sha256 to check it against", RedactURL(d.URL))
	}
	// The redirect policy only sees later requests, so the first one is checked here:
	// the token and headers must never go out over plain http.
	if u, perr := url.Parse(d.URL); perr != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("download of %s: only https URLs are accepted", RedactURL(d.URL))
	}
	client, err := verifiedClient(d.CACertPEM)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		// The error repeats the whole URL, which can carry a token.
		return fmt.Errorf("download request for %s is invalid", RedactURL(d.URL))
	}
	for k, v := range d.Headers {
		req.Header.Set(k, v)
	}
	if d.Token != "" {
		req.Header.Set("Authorization", "Bearer "+d.Token)
	}
	idle := d.IdleTimeout
	headerWait := idle
	if idle <= 0 {
		idle = defaultIdleTimeout
		// With the default, the wait for the headers is the one packages get: a proxy
		// that inspects the file answers only when it has read the start of it.
		headerWait = max(idle, downloadResponseHeaderTimeout)
	}
	// The watchdog runs from here, not from the first body byte: net/http reads the
	// body of a redirect itself before Do returns, and a server can stall there.
	watch := newIdleReader(nil, headerWait, cancel)
	defer watch.stop()
	stalled := fmt.Errorf("download of %s stalled: no data for %s", RedactURL(d.URL), idle)
	client.CheckRedirect = redirectPolicy(req.URL.Host, d, watch.touch)
	// net/http reads the body of a redirect itself, so its reads must count as
	// progress too, or a slow but steady redirect body is cut off as if it stalled.
	// The transport also gives every response body the idle time and every request
	// the header allowance, so a redirect body gets the same limit as the last one.
	client.Transport = progressTransport{next: client.Transport, watch: watch, headerWait: headerWait, bodyIdle: idle}
	resp, err := client.Do(req)
	if err != nil {
		if watch.stalled() {
			return stalled
		}
		return fmt.Errorf("download of %s failed: %w", RedactURL(d.URL), scrubbedError{err})
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download of %s: unexpected HTTP status %d", RedactURL(d.URL), resp.StatusCode)
	}
	limit := d.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxDownloadBytes
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("download of %s is %d bytes, more than the limit of %d", RedactURL(d.URL), resp.ContentLength, limit)
	}
	watch.r = resp.Body
	if err = writeChecked(watch, dstPath, want, RedactURL(d.URL), limit); err != nil && watch.stalled() {
		return stalled
	}
	return err
}

// progressTransport sets the watchdog's allowance around each request: the header
// allowance while a request waits for its response, the body idle time from the
// moment the headers arrive. It also reports every read of a body as progress.
type progressTransport struct {
	next       http.RoundTripper
	watch      *idleReader
	headerWait time.Duration
	bodyIdle   time.Duration
}

func (t progressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.watch.setIdle(t.headerWait)
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		t.watch.setIdle(t.bodyIdle)
		resp.Body = &progressBody{ReadCloser: resp.Body, progress: t.watch.touch}
	}
	return resp, err
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach the transport
// underneath.
func (t progressTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

type progressBody struct {
	io.ReadCloser
	progress func()
}

func (b *progressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.progress()
	}
	return n, err
}

// idleReader cancels the request when no data arrives for the idle time.
type idleReader struct {
	r     io.Reader
	idle  atomic.Int64 // the allowance, in nanoseconds
	timer *time.Timer
	fired chan struct{}
	once  sync.Once
}

func newIdleReader(r io.Reader, idle time.Duration, cancel context.CancelFunc) *idleReader {
	ir := &idleReader{r: r, fired: make(chan struct{})}
	ir.idle.Store(int64(idle))
	// Reset can schedule the callback again when it races with an expiry, so the
	// callback must be safe to run twice.
	ir.timer = time.AfterFunc(idle, func() {
		ir.once.Do(func() { close(ir.fired) })
		cancel()
	})
	return ir
}

func (ir *idleReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 {
		ir.touch()
	}
	return n, err
}

func (ir *idleReader) touch() { ir.timer.Reset(time.Duration(ir.idle.Load())) }

// setIdle changes the allowance and restarts the wait with it.
func (ir *idleReader) setIdle(d time.Duration) {
	ir.idle.Store(int64(d))
	ir.touch()
}

func (ir *idleReader) stop() { ir.timer.Stop() }

func (ir *idleReader) stalled() bool {
	select {
	case <-ir.fired:
		return true
	default:
		return false
	}
}

// maxRedirects matches net/http's default.
const maxRedirects = 10

// redirectPolicy follows a redirect only over https, and sends the token and the
// custom headers only to the host (and port) the download started at. net/http alone
// would keep them across an https-to-http redirect on the same host, and would carry
// custom headers to any other host.
func redirectPolicy(origHost string, d VerifiedDownload, progress func()) func(*http.Request, []*http.Request) error {
	return func(next *http.Request, via []*http.Request) error {
		progress()
		if len(via) >= maxRedirects {
			return &redirectRefusal{fmt.Sprintf("stopped after %d redirects", maxRedirects)}
		}
		if next.URL.Scheme != "https" {
			return &redirectRefusal{"redirected to a URL that is not https"}
		}
		// net/http fills Referer in itself, with the previous URL including its query,
		// which can be a signed token. That URL can belong to an intermediate host
		// (A to B to A), so the header is dropped on every redirect, not only when the
		// host changes.
		next.Header.Del("Referer")
		if next.URL.Host != origHost {
			next.Header.Del("Authorization")
			for k := range d.Headers {
				next.Header.Del(k)
			}
		}
		return nil
	}
}

// writeChecked copies r to a temporary file beside dstPath, checks its SHA-256, and
// only then publishes it at dstPath, so dstPath never holds an unverified or partial
// file: a download that fails, is cut off or has the wrong digest leaves nothing there.
// The file is also refused when r holds more than limit bytes (the copy stops as soon
// as it does). Publishing does not replace: an existing file or link at dstPath is an
// error, and it is never written through. A temporary file is left only when the
// process is killed mid-download, and it has a name that no caller uses (".download-").
func writeChecked(r io.Reader, dstPath, want, label string, limit int64) error {
	dir, _ := filepath.Split(dstPath)
	if dir == "" {
		dir = "."
	}
	if _, err := os.Lstat(dstPath); err == nil {
		return fmt.Errorf("create %s: the file already exists", dstPath)
	}
	// Created exclusively in the directory of the destination, so the publish below
	// is a rename within one filesystem. The name is short and fixed, so a
	// destination name at the limit of the filesystem (255 bytes) still works.
	out, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return fmt.Errorf("create %s: %w", dstPath, err)
	}
	tmp := out.Name()
	defer os.Remove(tmp) // after a successful publish this removes the second name
	h := sha256.New()
	src := &readErrReader{r: r}
	// One byte more than the limit tells a body that is too long from one that ends
	// at the limit; at the largest limit there is no such byte to read.
	readLimit := limit
	if limit < math.MaxInt64 {
		readLimit = limit + 1
	}
	written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(src, readLimit))
	syncErr := error(nil)
	if copyErr == nil {
		syncErr = out.Sync() // a crash must not leave a published file without its content
	}
	closeErr := out.Close()
	if copyErr == nil && syncErr == nil && closeErr == nil && written > limit {
		return fmt.Errorf("download of %s is larger than the limit of %d bytes", label, limit)
	}
	if copyErr != nil || syncErr != nil || closeErr != nil {
		if src.err != nil {
			// A read error can repeat what the server sent, a malformed trailer for one.
			return fmt.Errorf("download of %s failed while reading: %w", label, scrubbedError{src.err})
		}
		for _, e := range []error{copyErr, syncErr, closeErr} {
			if e != nil {
				return fmt.Errorf("write %s: %w", dstPath, e)
			}
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s does not match its pinned sha256: expected %s, got %s", label, want, got)
	}
	return publishNoReplace(tmp, dstPath)
}

// publishNoReplace gives the file tmp the name dst, and fails when dst exists, a link
// included. A hard link is created and the temporary name is removed by the caller:
// unlike rename, link(2) never replaces, and it is atomic. A filesystem without hard
// links gets renameat2(RENAME_NOREPLACE), which is atomic and never replaces either.
// When neither is available the download fails, rather than risk replacing a file
// that another download has just published.
func publishNoReplace(tmp, dst string) error {
	err := linkFn(tmp, dst)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("create %s: the file already exists", dst)
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EMLINK):
		if rerr := renameNoReplaceFn(tmp, dst); rerr != nil {
			if errors.Is(rerr, fs.ErrExist) {
				return fmt.Errorf("create %s: the file already exists", dst)
			}
			return fmt.Errorf("create %s: the filesystem has no hard links and no atomic no-replace rename: %w", dst, rerr)
		}
		return nil
	default:
		return fmt.Errorf("create %s: %w", dst, err)
	}
}

// linkFn and renameNoReplaceFn are seams for the tests.
var linkFn = os.Link

// renameNoReplaceFn is the fallback when linkFn is refused.
var renameNoReplaceFn = func(tmp, dst string) error {
	return unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
}

// readErrReader tells a body read error from a failure to write the file.
type readErrReader struct {
	r   io.Reader
	err error
}

func (r *readErrReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// verifiedClient is the secure client, trusting the system's authorities plus
// caPEM when given.
func verifiedClient(caPEM []byte) (*http.Client, error) {
	client := NewSecureHTTPClient()
	// No overall deadline: see DownloadVerifiedContext for what bounds a download.
	client.Timeout = 0
	// The files are large, and a TLS-inspecting proxy holds the headers until it has
	// scanned the start of the file (see downloadResponseHeaderTimeout).
	if transport, ok := client.Transport.(*http.Transport); ok {
		transport.ResponseHeaderTimeout = downloadResponseHeaderTimeout
	}
	if len(caPEM) == 0 {
		return client, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("the caCert file holds no PEM certificate")
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil {
		return nil, fmt.Errorf("cannot add a certificate authority to the HTTP client")
	}
	cfg := transport.TLSClientConfig.Clone()
	cfg.RootCAs = pool
	cfg.MinVersion = tls.VersionTLS12
	transport.TLSClientConfig = cfg
	return client, nil
}

// ParseURL parses raw like url.Parse, but its error does not repeat the URL: the
// error of url.Parse carries it, and a signed URL carries a token in its query.
func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, err
	}
	return u, nil
}

// RedactURL drops the query and any credentials from a URL for messages: a
// query string can carry a token.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	// "https:user:password@host" parses with the credentials in Opaque, which is not
	// cleared below, so a URL that is not in the usual form is not printed at all.
	if err != nil || u.Opaque != "" || u.Host == "" {
		return "(unprintable URL)"
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return u.String()
}

// redirectRefusal is a redirect this package refused. Its text names no URL.
type redirectRefusal struct{ msg string }

func (e *redirectRefusal) Error() string { return e.msg }

// scrubbedError is an error from the HTTP client with its text replaced by a fixed
// diagnostic: net/http repeats URLs in its errors, and a signed URL carries its token
// in the query. The wrapped error is kept for errors.Is and errors.As.
type scrubbedError struct{ err error }

func (e scrubbedError) Error() string {
	var refusal *redirectRefusal
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.As(e.err, &refusal):
		return refusal.Error()
	case errors.Is(e.err, context.Canceled):
		return "the download was cancelled"
	case errors.Is(e.err, context.DeadlineExceeded):
		return "the download timed out"
	case errors.Is(e.err, io.ErrUnexpectedEOF):
		return "the connection closed early"
	case errors.As(e.err, &unknownAuthority):
		return "the server's certificate is signed by an unknown authority"
	case errors.As(e.err, &hostname):
		return "the server's certificate is not valid for the host"
	case errors.As(e.err, &invalid):
		return "the server's certificate is not valid"
	case errors.As(e.err, &dnsErr):
		return "the host name could not be resolved"
	case errors.As(e.err, &opErr):
		if opErr.Timeout() {
			return opErr.Op + " timed out"
		}
		return opErr.Op + " failed"
	}
	return "the request failed"
}

func (e scrubbedError) Unwrap() error { return e.err }

// NewVerifiedDownload builds a VerifiedDownload from a template's settings: the
// bearer token is read from the environment variable tokenEnv (when given) and the
// private CA from the PEM file caCertPath. It fails when the variable is unset,
// rather than sending an unauthenticated request that a private server answers
// with a misleading 404.
func NewVerifiedDownload(rawURL, sha256hex, tokenEnv string, headers map[string]string, caCertPath string) (VerifiedDownload, error) {
	spec := VerifiedDownload{URL: rawURL, SHA256: sha256hex, Headers: headers}
	if tokenEnv != "" {
		spec.Token = os.Getenv(tokenEnv)
		if strings.TrimSpace(spec.Token) == "" {
			return spec, fmt.Errorf("download of %s needs a token, but the environment variable %s is not set "+
				"(with sudo, run it as: sudo -E)", RedactURL(rawURL), tokenEnv)
		}
	}
	if caCertPath != "" {
		pem, err := os.ReadFile(caCertPath)
		if err != nil {
			return spec, fmt.Errorf("read the caCert of %s: %w", RedactURL(rawURL), err)
		}
		spec.CACertPEM = pem
	}
	return spec, nil
}
