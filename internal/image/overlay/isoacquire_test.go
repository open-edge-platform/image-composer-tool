package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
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

	// A pinned ISO is copied while it is hashed, and the copy is used: the file at the
	// original path can be replaced after the check, the copy cannot.
	got, err := acquireISO(&config.BaselineSource{Path: iso, SHA256: sumHex("iso bytes")}, dir)
	if err != nil || got == iso {
		t.Fatalf("acquireISO = %q, %v; want a copy of the pinned ISO", got, err)
	}
	if data, rerr := os.ReadFile(got); rerr != nil || string(data) != "iso bytes" {
		t.Fatalf("the copy = %q, %v", data, rerr)
	}
	if err := os.WriteFile(iso, []byte("swapped"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(got); string(data) != "iso bytes" {
		t.Errorf("the copy changed with the original: %q", data)
	}
	// An unpinned local ISO is used where it is.
	if got, err := acquireISO(&config.BaselineSource{Path: iso}, dir); err != nil || got != iso {
		t.Fatalf("an unpinned local ISO = %q, %v; want it used in place", got, err)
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

// The cached files of the workspace are removed as root, so a workspace directory that is
// a link or that others can write to is refused.
func TestAcquireISORefusesAWorkspaceThatIsNotPrivate(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := writeTempFile(t, target, "u.iso", "must survive")
	link := filepath.Join(base, "download")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	src := &config.BaselineSource{URL: "https://example.com/u.iso", SHA256: sumHex("fresh")}
	if _, err := acquireISO(src, link); err == nil || !strings.Contains(err.Error(), "not a plain directory") {
		t.Fatalf("err = %v, want the linked workspace refused", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a file outside the workspace was touched: %v", err)
	}
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireISO(src, open); err == nil || !strings.Contains(err.Error(), "can be written by other users") {
		t.Fatalf("err = %v, want the open workspace refused", err)
	}
}

// Pointing the template at the build's own cached copy is refused: the copy would be
// replaced and pruned, and the input with it. The file is left as it is.
func TestAcquireISOPinnedWithTheCachedCopyAsInput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	iso := writeTempFile(t, dir, "u.iso", "iso bytes")
	want := sumHex("iso bytes")
	cached, err := acquireISO(&config.BaselineSource{Path: iso, SHA256: want}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireISO(&config.BaselineSource{Path: cached, SHA256: want}, dir); err == nil || !strings.Contains(err.Error(), "keeps its own copies") {
		t.Fatalf("err = %v, want the cached copy refused as input", err)
	}
	// Also through a link.
	link := filepath.Join(t.TempDir(), "link.iso")
	if err := os.Symlink(cached, link); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireISO(&config.BaselineSource{Path: link, SHA256: want}, dir); err == nil || !strings.Contains(err.Error(), "keeps its own copies") {
		t.Fatalf("err = %v, want the linked cached copy refused as input", err)
	}
	if data, rerr := os.ReadFile(cached); rerr != nil || string(data) != "iso bytes" {
		t.Errorf("the input = %q, %v; want it untouched", data, rerr)
	}
}

// A cached copy another user can write to is not trusted, whatever its checksum is: it is
// rebuilt from the source.
func TestSnapshotPinnedISORebuildsACopyOthersCanWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "download")
	src := filepath.Join(t.TempDir(), "u.iso")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	cached, err := snapshotPinnedISO(src, dir, sumHex("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cached, 0o666); err != nil {
		t.Fatal(err)
	}
	again, err := snapshotPinnedISO(src, dir, sumHex("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(again); err != nil || fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("the copy was reused as it was: %v, %v", fi, err)
	}
}

func TestCheckTrustedChain(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	good := filepath.Join(base, "a", "b")
	if err := os.MkdirAll(good, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(good); err != nil {
		t.Fatalf("a private chain was refused: %v", err)
	}
	open := filepath.Join(base, "open")
	if err := os.MkdirAll(filepath.Join(open, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(filepath.Join(open, "inner")); err == nil || !strings.Contains(err.Error(), "can be written by other users") {
		t.Fatalf("err = %v, want the writable parent refused", err)
	}
}

func TestCtxReaderStopsACopyWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	r := &ctxReader{ctx: ctx, r: strings.NewReader(strings.Repeat("x", 1<<20))}
	buf := make([]byte, 1024)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.Copy(io.Discard, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the copy stopped by the cancellation", err)
	}
}

// Ctrl-C while a cached ISO is hashed ends the build; it is not a cache miss that goes on
// to download the file again.
func TestRegularFileSHA256StopsWhenCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	iso := writeTempFile(t, dir, "u.iso", strings.Repeat("x", 1<<16))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := regularFileSHA256(ctx, iso); !isCancellation(err) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if _, err := regularFileSHA256(context.Background(), iso); err != nil {
		t.Fatalf("a live context: %v", err)
	}
}

// A path that has become a FIFO since it was looked at must not block the copy: the open
// does not wait for a writer, and the type is checked on the open file.
func TestSnapshotPinnedISORefusesAFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "u.iso")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := snapshotPinnedISO(fifo, work, sumHex("x"))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("err = %v, want the FIFO refused", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the open blocked on a FIFO")
	}
}

// A warm workspace checks the file at the template's path as a clean one does: a file
// replaced without a new pin is refused, and the copy of an earlier pin is removed.
func TestSnapshotPinnedISOChecksTheSourceBeforeReusingTheCopy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "download")
	src := filepath.Join(t.TempDir(), "u.iso")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := snapshotPinnedISO(src, dir, sumHex("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPinnedISO(src, dir, sumHex("v1")); err == nil || !strings.Contains(err.Error(), "pins") {
		t.Fatalf("err = %v, want the replaced file refused", err)
	}
	// A new pin for the new release leaves one copy, not two.
	second, err := snapshotPinnedISO(src, dir, sumHex("v2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("the copy of the earlier pin is still there: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("the current copy is gone: %v", err)
	}
}

// A workspace that is sticky but writable by others is refused as the workspace itself,
// though a sticky ancestor such as /tmp is accepted.
func TestCheckTrustedChainRefusesAStickyWorkspaceOthersCanWrite(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ws, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(ws); err == nil {
		t.Fatal("a sticky, world-writable workspace was accepted")
	}
	inner := filepath.Join(ws, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(inner); err != nil {
		t.Fatalf("a private directory under a sticky one was refused: %v", err)
	}
}

// The copies are beside the download directory, not in it: a file a URL names "...-pinned"
// or "pinned" in the download directory cannot be in the way.
func TestSnapshotPinnedISOKeepsItsCopiesBesideTheDownloadDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "download")
	src := filepath.Join(t.TempDir(), "u.iso")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pinned"), []byte("a downloaded file"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := snapshotPinnedISO(src, dir, sumHex("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != filepath.Join(root, "download-pinned") {
		t.Errorf("the copy is in %s", filepath.Dir(got))
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "pinned")); string(data) != "a downloaded file" {
		t.Error("the download directory was touched")
	}
}

// A link at the name the copy will have, leading to an ISO elsewhere, is the template's
// input: the copy would replace it.
func TestSnapshotPinnedISORefusesALinkAtTheNameOfTheCopy(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "download")
	snap := filepath.Join(root, "download-pinned")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "u.iso")
	if err := os.WriteFile(outside, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(snap, "pinned-"+sumHex("v1")[:12]+".iso")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPinnedISO(link, dir, sumHex("v1")); err == nil || !strings.Contains(err.Error(), "keeps its own copies") {
		t.Fatalf("err = %v, want the link refused", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v", err)
	}
}

// The workspace is opened by the path the build was given, so a link on that path, in a
// directory another user can write to, is refused even when it leads to a trusted one.
func TestCheckTrustedChainRefusesALinkInAnOpenDirectory(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(open, "ws")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(link); err == nil || !strings.Contains(err.Error(), "can be written by other users") {
		t.Fatalf("err = %v, want the link in an open directory refused", err)
	}
	// A link in a private directory is fine.
	private := filepath.Join(base, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	ok := filepath.Join(private, "ws")
	if err := os.Symlink(real, ok); err != nil {
		t.Fatal(err)
	}
	if err := checkTrustedChain(ok); err != nil {
		t.Fatalf("a link in a private directory was refused: %v", err)
	}
}

// Directories that are missing are made only below an ancestor that passed the check.
func TestMkdirAllTrustedChecksTheAncestorBeforeCreating(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(open, "a", "b")
	if err := mkdirAllTrusted(target, 0o700); err == nil {
		t.Fatal("a directory was made below one others can write to")
	}
	if _, err := os.Stat(filepath.Join(open, "a")); !os.IsNotExist(err) {
		t.Errorf("something was created before the check: %v", err)
	}
	good := filepath.Join(base, "good", "x", "y")
	if err := mkdirAllTrusted(good, 0o700); err != nil {
		t.Fatalf("mkdirAllTrusted: %v", err)
	}
	if fi, err := os.Stat(good); err != nil || !fi.IsDir() {
		t.Errorf("the directory was not made: %v", err)
	}
}

// An unfinished copy takes the space the next one needs: it is removed before the copy,
// and a completed copy stays.
func TestSnapshotPinnedISORemovesUnfinishedCopiesFirst(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "download")
	snap := filepath.Join(root, "download-pinned")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(snap, "pinned-12345.tmp")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "u.iso")
	if err := os.WriteFile(src, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotPinnedISO(src, dir, sumHex("v1")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the unfinished copy is still there: %v", err)
	}
}

// A name another user made between the ancestor check and the mkdir is used as a parent
// only if it is a plain directory of a trusted user that others cannot write to.
func TestCheckMadeComponent(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	trusted := trustedUIDs()
	good := filepath.Join(base, "good")
	if err := os.Mkdir(good, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkMadeComponent(good, trusted); err != nil {
		t.Errorf("a private directory was refused: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := checkMadeComponent(link, trusted); err == nil {
		t.Error("a link was accepted")
	}
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkMadeComponent(open, trusted); err == nil {
		t.Error("a directory others can write to was accepted")
	}
	if err := checkMadeComponent(good, map[int]bool{}); err == nil {
		t.Error("a directory of an untrusted owner was accepted")
	}
}

// A cached file past the size limit is refused from its size, without being read.
func TestRegularFileSHA256RefusesAnOversizedFileWithoutReadingIt(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "big.iso")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxBaselineBytes + 1); err != nil {
		f.Close()
		t.Skipf("no sparse file this large here: %v", err)
	}
	f.Close()
	done := make(chan error, 1)
	go func() { _, err := regularFileSHA256(context.Background(), p); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Fatalf("err = %v, want the oversized file refused", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the file was read")
	}
}
