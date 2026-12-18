package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

func sumHex(data string) string {
	s := sha256.Sum256([]byte(data))
	return hex.EncodeToString(s[:])
}

func writeTempFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAcquireISOLocal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	iso := writeTempFile(t, dir, "u.iso", "iso bytes")

	got, err := acquireISO(&config.BaselineSource{Path: iso, SHA256: sumHex("iso bytes")}, dir)
	if err != nil || got != iso {
		t.Fatalf("acquireISO = %q, %v; want the file used in place", got, err)
	}
	if _, err := acquireISO(&config.BaselineSource{Path: iso}, dir); err != nil {
		t.Fatalf("an unpinned local ISO must be accepted: %v", err)
	}
}

func TestAcquireISOLocalRejects(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	iso := writeTempFile(t, dir, "u.iso", "iso bytes")
	tests := []struct {
		name string
		src  *config.BaselineSource
		want string
	}{
		{"checksum mismatch", &config.BaselineSource{Path: iso, SHA256: sumHex("other")}, "pins"},
		{"missing file", &config.BaselineSource{Path: filepath.Join(dir, "none.iso")}, "none.iso"},
		{"directory", &config.BaselineSource{Path: dir}, "not a regular file"},
		{"a path the boot recipe cannot carry", &config.BaselineSource{Path: filepath.Join(dir, "a:b.iso")}, "cannot carry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := acquireISO(tt.src, dir)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one containing %q", err, tt.want)
			}
			// Checked here, after the call: a parallel subtest only runs once the parent
			// function has returned, so a check in the parent would see nothing.
			if _, err := os.Stat(iso); err != nil {
				t.Fatal("a rejected local ISO must never be removed")
			}
		})
	}
}

// A relative path starting with "-" would be read as an option by mount and xorriso.
func TestAcquireISOLocalReturnsAnAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "-u.iso", "iso bytes")
	t.Chdir(dir)
	got, err := acquireISO(&config.BaselineSource{Path: "-u.iso"}, dir)
	if err != nil || !filepath.IsAbs(got) {
		t.Fatalf("acquireISO = %q, %v; want an absolute path", got, err)
	}
}

func fakeISODownload(t *testing.T, content string, calls *int) {
	t.Helper()
	orig := isoDownloadFn
	t.Cleanup(func() { isoDownloadFn = orig })
	isoDownloadFn = func(_ context.Context, _, _, dst string) error {
		*calls++
		return os.WriteFile(dst, []byte(content), 0o600)
	}
}

func TestAcquireISODownloadsAndVerifies(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	fakeISODownload(t, "downloaded", &calls)

	src := &config.BaselineSource{URL: "https://example.com/pub/ubuntu-26.04.iso?x=1", SHA256: sumHex("downloaded")}
	got, err := acquireISO(src, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(dir, "ubuntu-26.04.iso") || calls != 1 {
		t.Fatalf("got %q after %d downloads", got, calls)
	}

	// The same pinned ISO is reused rather than downloaded again.
	if _, err := acquireISO(src, dir); err != nil || calls != 1 {
		t.Fatalf("reuse: err = %v, downloads = %d, want the cached file reused", err, calls)
	}
}

func TestAcquireISOOverwritesAStaleDownload(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "u.iso", "stale")
	calls := 0
	fakeISODownload(t, "fresh", &calls)

	got, err := acquireISO(&config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("fresh")}, dir)
	if err != nil || calls != 1 {
		t.Fatalf("err = %v, downloads = %d", err, calls)
	}
	if data, _ := os.ReadFile(got); string(data) != "fresh" {
		t.Fatalf("content = %q, want the fresh download", data)
	}
}

func TestAcquireISOLeavesTheDestinationToTheDownloader(t *testing.T) {
	dir := t.TempDir()
	orig := isoDownloadFn
	t.Cleanup(func() { isoDownloadFn = orig })
	// Another acquisition of the same workspace publishes the verified ISO while this
	// one downloads, and the downloader then refuses to replace it. That file is the
	// other acquisition's result and must stay.
	isoDownloadFn = func(_ context.Context, _, _, dst string) error {
		if err := os.WriteFile(dst, []byte("expected"), 0o600); err != nil {
			return err
		}
		return errors.New("create the file: the file already exists")
	}
	_, err := acquireISO(&config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("expected")}, dir)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v", err)
	}
	if data, rerr := os.ReadFile(filepath.Join(dir, "u.iso")); rerr != nil || string(data) != "expected" {
		t.Fatalf("the ISO published by the other acquisition was removed: %q, %v", data, rerr)
	}
}

func TestAcquireISOChecksTheWholeWorkspacePath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "build:iso")
	calls := 0
	fakeISODownload(t, "x", &calls)
	_, err := acquireISO(&config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("x")}, dir)
	if err == nil || !strings.Contains(err.Error(), "boot recipe") {
		t.Fatalf("err = %v", err)
	}
	if calls != 0 {
		t.Error("the ISO was downloaded to a path the boot recipe cannot carry")
	}
}

func TestAcquireISODoesNotHashAFifoOrFollowALinkInTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	fakeISODownload(t, "downloaded", &calls)
	src := &config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("downloaded")}

	// A FIFO with no writer would block an open for ever.
	fifo := filepath.Join(dir, "u.iso")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := acquireISO(src, dir); done <- err }()
	select {
	case err := <-done:
		if err != nil || calls != 1 {
			t.Fatalf("err = %v, downloads = %d", err, calls)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("acquiring over a FIFO blocked")
	}
	if fi, err := os.Lstat(fifo); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the FIFO was not replaced by the download: %v, %v", fi, err)
	}

	// A link to a file with the right content is not taken for the cached ISO, and
	// the file it names is not written through.
	outside := writeTempFile(t, t.TempDir(), "host-file", "downloaded")
	if err := os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, fifo); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if _, err := acquireISO(src, dir); err != nil || calls != 1 {
		t.Fatalf("err = %v, downloads = %d: a link was taken for the cached ISO", err, calls)
	}
	if fi, err := os.Lstat(fifo); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the link is still there: %v, %v", fi, err)
	}
}

func TestAcquireISODownloadFailure(t *testing.T) {
	dir := t.TempDir()
	orig := isoDownloadFn
	t.Cleanup(func() { isoDownloadFn = orig })
	isoDownloadFn = func(context.Context, string, string, string) error { return errors.New("connection reset") }

	_, err := acquireISO(&config.BaselineSource{URL: "https://example.com/u.iso"}, dir)
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("err = %v", err)
	}
}

func TestISODownloadName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		url     string
		want    string
		wantErr bool
	}{
		{url: "https://example.com/a/ubuntu.iso?x=1#frag", want: "ubuntu.iso"},
		{url: "https://example.com/", want: defaultISODownloadName},
		{url: "https://example.com", want: defaultISODownloadName},
		{url: "https://example.com/a/..", wantErr: true},
		{url: "https://example.com/a/%2e%2e", wantErr: true},
	}
	for _, tt := range tests {
		got, err := isoDownloadName(tt.url)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("isoDownloadName(%q) = %q, %v; want %q (err %v)", tt.url, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestAcquireISODownloadGetsTheBuildContextAndThePin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer runctx.SetContext(ctx)()
	cancel()
	orig := isoDownloadFn
	t.Cleanup(func() { isoDownloadFn = orig })
	var gotSum string
	isoDownloadFn = func(c context.Context, _, sum, _ string) error {
		gotSum = sum
		return c.Err()
	}
	pin := sumHex("x")
	_, err := acquireISO(&config.BaselineSource{URL: "https://example.com/u.iso?sig=s3cret", SHA256: pin}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v, want the cancelled build context to reach the download", err)
	}
	if gotSum != pin {
		t.Errorf("the download got sha256 %q, want the template's %q", gotSum, pin)
	}
}

func TestAcquisitionsOfOneWorkspaceTakeTurns(t *testing.T) {
	dir := t.TempDir()
	orig := isoDownloadFn
	t.Cleanup(func() { isoDownloadFn = orig })
	var mu sync.Mutex
	downloads := 0
	started := make(chan struct{})
	release := make(chan struct{})
	isoDownloadFn = func(_ context.Context, _, _, dst string) error {
		mu.Lock()
		downloads++
		first := downloads == 1
		mu.Unlock()
		if first {
			close(started)
			<-release // the first acquisition is still downloading
		}
		return os.WriteFile(dst, []byte("iso"), 0o600)
	}
	src := &config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("iso")}
	type result struct {
		path string
		err  error
	}
	first, second := make(chan result, 1), make(chan result, 1)
	go func() { p, err := acquireISO(src, dir); first <- result{p, err} }()
	<-started
	go func() { p, err := acquireISO(src, dir); second <- result{p, err} }()
	select {
	case <-second:
		t.Fatal("a second acquisition went on while the first was downloading")
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	r1, r2 := <-first, <-second
	if r1.err != nil || r2.err != nil || r1.path != r2.path {
		t.Fatalf("results: %+v, %+v", r1, r2)
	}
	if data, err := os.ReadFile(r2.path); err != nil || string(data) != "iso" {
		t.Fatalf("the ISO is gone or wrong: %q, %v", data, err)
	}
	if downloads != 1 {
		t.Errorf("the ISO was downloaded %d times; the second acquisition should reuse the first's", downloads)
	}
}

func TestWaitingForTheWorkspaceStopsWhenTheBuildIsCancelled(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockISOWorkspace(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := lockISOWorkspace(ctx, dir); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestAWorkspaceLockThatIsALinkIsRefused(t *testing.T) {
	dir := t.TempDir()
	victim := writeTempFile(t, t.TempDir(), "host-file", "keep")
	if err := os.Symlink(victim, filepath.Join(dir, isoLockName)); err != nil {
		t.Fatal(err)
	}
	if _, err := lockISOWorkspace(context.Background(), dir); err == nil {
		t.Fatal("a link at the lock file was followed")
	}
}

func TestAURLNamedLikeTheWorkspaceLockDownloadsUnderTheDefaultName(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	fakeISODownload(t, "iso", &calls)
	got, err := acquireISO(&config.BaselineSource{URL: "https://example.com/pub/" + isoLockName, SHA256: sumHex("iso")}, dir)
	if err != nil || calls != 1 {
		t.Fatalf("err = %v, downloads = %d", err, calls)
	}
	if filepath.Base(got) != defaultISODownloadName {
		t.Errorf("the ISO was written to %s, want the default name %s", got, defaultISODownloadName)
	}
	// The lock file is still there, so a later acquisition locks the same file.
	if fi, err := os.Stat(filepath.Join(dir, isoLockName)); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the lock file: %v, %v", fi, err)
	}
}
