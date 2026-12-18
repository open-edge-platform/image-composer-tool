package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

// isoDownloadFn is the download seam, so acquisition is unit-testable without a
// network. The default is the verified downloader: https only, bounded in size, it
// stops on Ctrl-C and when the body stalls, and it names no query string in an error
// (a baseline URL can be a signed one). A URL baseline always has a pinned sha256.
var isoDownloadFn = func(ctx context.Context, url, sha256, dst string) error {
	return network.DownloadVerifiedContext(ctx, network.VerifiedDownload{URL: url, SHA256: sha256, MaxBytes: maxBaselineBytes}, dst)
}

// defaultISODownloadName is the workspace file name used when a baseline URL has
// no usable file name.
const defaultISODownloadName = "baseline.iso"

// acquireISO returns the path of the baseline ISO on the host. A local ISO is used
// where it is and never modified. A remote ISO is downloaded into dir; when the
// template pins a checksum, an ISO already in dir that matches it is reused, so a
// rebuild does not download several gigabytes again. A pinned checksum is always
// verified, and a download that fails it is removed.
func acquireISO(src *config.BaselineSource, dir string) (string, error) {
	if src.Path != "" {
		return acquireLocalISO(src)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create the ISO workspace %s: %w", dir, err)
	}
	name, err := isoDownloadName(src.URL)
	if err != nil {
		return "", err
	}
	dst, err := filepath.Abs(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("baseline ISO destination in %s: %w", dir, err)
	}
	// The whole path is checked, not only the file name: the work directory can
	// hold a character the boot recipe cannot carry too.
	if err := checkISOPathChars(dst); err != nil {
		return "", err
	}
	// The check of the cached ISO, the removal of what is in the way and the download
	// are one step per workspace: another acquisition (a second build, in this process
	// or in another) must not remove the ISO this one has just published, or publish
	// while this one hashes the file it is about to replace.
	unlock, err := lockISOWorkspace(runctx.Context(), dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	if src.SHA256 != "" {
		if sum, herr := regularFileSHA256(dst); herr == nil && sum == src.SHA256 {
			log.Infof("ISO overlay: reusing the verified baseline ISO %s", dst)
			return dst, nil
		}
	}
	if err := prepareDestination(dst); err != nil {
		return "", err
	}
	log.Infof("ISO overlay: downloading the baseline ISO from %s", redactURL(src.URL))
	// The downloader publishes only a file that passed its checks and removes its own
	// temporary file when it fails, so dst is not touched here: it can already be the
	// verified ISO another acquisition of the same workspace has just published.
	if err := isoDownloadFn(runctx.Context(), src.URL, src.SHA256, dst); err != nil {
		return "", fmt.Errorf("download the baseline ISO: %w", err)
	}
	// The downloader hashed the body while it wrote it and did not publish a file whose
	// digest was not the pinned one, so the ISO is not read a second time.
	return dst, nil
}

// isoLockName is the lock file of an ISO workspace.
const isoLockName = ".acquire.lock"

// lockISOWorkspace takes an exclusive lock on the workspace dir and returns the
// function that releases it. The lock is an flock on a file in the directory, so it
// holds across processes and goes away with the process that holds it; the file is
// left in place, because removing it would let two holders lock different files.
// Waiting stops when ctx is cancelled.
func lockISOWorkspace(ctx context.Context, dir string) (func(), error) {
	p := filepath.Join(dir, isoLockName)
	// Not followed and not blocking on a FIFO, as the cached ISO is not: the
	// workspace is a predictable place.
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock the ISO workspace %s: %w", dir, err)
	}
	if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("lock the ISO workspace %s: %s is not a regular file", dir, p)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock the ISO workspace %s: %w", dir, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("lock the ISO workspace %s: %w", dir, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// regularFileSHA256 hashes the file at p when it is a regular file and not a link.
// The workspace is a predictable place, so something else can be there: a link to a
// file of the host, or a FIFO, which would block an open for ever. The file is opened
// without following a link and without blocking, and its type is checked on the open
// file, so nothing can be swapped in between.
func regularFileSHA256(p string) (string, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func acquireLocalISO(src *config.BaselineSource) (string, error) {
	// An absolute path cannot be read as an option by mount or xorriso, and the
	// characters the boot recipe cannot carry are found now, not after the build.
	p, err := filepath.Abs(src.Path)
	if err != nil {
		return "", fmt.Errorf("baseline ISO %s: %w", src.Path, err)
	}
	if err := checkISOPathChars(p); err != nil {
		return "", err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("baseline ISO %s: %w", p, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("baseline ISO %s is not a regular file", p)
	}
	if err := verifyISOChecksum(p, src.SHA256); err != nil {
		return "", err
	}
	return p, nil
}

// verifyISOChecksum checks the file against want (lower-case hex), or does nothing
// when want is empty.
func verifyISOChecksum(isoFile, want string) error {
	if want == "" {
		return nil
	}
	got, err := file.SHA256(isoFile)
	if err != nil {
		return fmt.Errorf("checksum the baseline ISO: %w", err)
	}
	if got != want {
		return fmt.Errorf("baseline ISO %s has SHA-256 %s, but the template pins %s", isoFile, got, want)
	}
	return nil
}

// isoDownloadName picks a safe single-segment workspace file name from a URL.
func isoDownloadName(rawURL string) (string, error) {
	u, err := network.ParseURL(rawURL)
	if err != nil {
		return "", fmt.Errorf("baseline.source.url is not a valid URL: %v", err)
	}
	name := path.Base(u.Path)
	// The lock file's name is reserved: an ISO of that name would be the lock, and
	// clearing it before the download would let another acquisition lock a new file.
	if name == "." || name == "/" || strings.TrimSpace(name) == "" || name == isoLockName {
		return defaultISODownloadName, nil
	}
	if err := validatePathSegment(name); err != nil {
		return "", fmt.Errorf("baseline.source.url file name %q: %w", name, err)
	}
	return name, nil
}

// checkISOPathChars refuses an ISO path with a character the boot recipe cannot carry.
func checkISOPathChars(isoPath string) error {
	if strings.ContainsAny(isoPath, ":\n'") {
		return fmt.Errorf("the ISO path %q has a character the boot recipe cannot carry (a colon, a newline or a quote)", isoPath)
	}
	return nil
}
