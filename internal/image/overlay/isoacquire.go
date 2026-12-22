package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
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
		return acquireLocalISO(src, dir)
	}
	if err := preparePrivateDir(dir); err != nil {
		return "", err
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
		sum, herr := regularFileSHA256(runctx.Context(), dst)
		if isCancellation(herr) {
			return "", fmt.Errorf("check the cached baseline ISO: %w", herr) // cancelled: not a cache miss
		}
		if herr == nil && sum == src.SHA256 {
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
	return lockFileIn(ctx, dir, isoLockName)
}

// lockFileIn takes an exclusive flock on the file name of dir, waiting without blocking
// so that a cancelled build stops waiting. See lockISOWorkspace.
func lockFileIn(ctx context.Context, dir, name string) (func(), error) {
	p := filepath.Join(dir, name)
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
func regularFileSHA256(ctx context.Context, p string) (string, error) {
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
	// A file past the limit is no cache hit, and is not read to find that out.
	if fi.Size() > maxBaselineBytes {
		return "", fmt.Errorf("%s is larger than %d bytes", p, int64(maxBaselineBytes))
	}
	// What this hashes is mounted as root afterwards, so it has to be a file only the
	// build can change: one another user owns or can write to, or that has another
	// name (a hard link), can differ from the bytes that pass the checksum.
	if err := checkPrivateFile(p, fi); err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(&ctxReader{ctx: ctx, r: f}, maxBaselineBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxBaselineBytes {
		return "", fmt.Errorf("%s is larger than %d bytes", p, int64(maxBaselineBytes))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkPrivateFile refuses a cached file that is owned by another user than root or
// the one running the build, that others can write to, or that has other names.
func checkPrivateFile(p string, fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("%s is owned by another user", p)
		}
		if st.Nlink > 1 {
			return fmt.Errorf("%s has more than one name", p)
		}
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be written by other users", p)
	}
	return nil
}

func acquireLocalISO(src *config.BaselineSource, dir string) (string, error) {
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
	if src.SHA256 == "" {
		return p, nil
	}
	return snapshotPinnedISO(p, dir, src.SHA256)
}

// pinnedSnapshotSuffix names the directory, beside the download directory, that holds
// the copies of pinned local ISOs.
const pinnedSnapshotSuffix = "-pinned"

// checkBaselineOutside refuses a baseline ISO that is in the directory dir, where the
// build keeps and removes its own files: a copy made there would replace it, and pruning
// would delete it. The path is resolved, so a link does not hide it.
func checkBaselineOutside(isoPath, dir string) error {
	real, err := filepath.EvalSymlinks(isoPath)
	if err != nil {
		return fmt.Errorf("baseline ISO %s: %w", isoPath, err)
	}
	dirs := []string{dir}
	if abs, aerr := filepath.Abs(dir); aerr == nil {
		dirs = append(dirs, abs)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("check %s: %w", dir, err)
	}
	dirs = append(dirs, realDir)
	// The path as given and every link on the way count as well as the file it leads to:
	// a link at the name of a copy would be replaced by the copy.
	given := append([]string{real}, symlinkHops(isoPath)...)
	for _, hop := range given {
		for _, d := range dirs {
			if strings.HasPrefix(hop, strings.TrimSuffix(d, "/")+"/") {
				return fmt.Errorf("the baseline ISO %s is in %s, where the build keeps its own copies; move the ISO somewhere else", isoPath, d)
			}
		}
	}
	return nil
}

// snapshotPinnedISO copies a local ISO whose checksum the template pins into the
// workspace, hashing it as it is copied, and returns the copy. The checksum says what
// the build may use, so the build uses the bytes that were hashed: a file at the
// original path can be replaced at any moment, and the copy cannot. The copy is made
// once and reused while it still has the pinned checksum.
func snapshotPinnedISO(p, dir, want string) (string, error) {
	if err := preparePrivateDir(dir); err != nil {
		return "", err
	}
	// The copies have a directory of their own, beside the download directory and not in
	// it: a name derived from a URL cannot collide with it, and pruning the old copies
	// cannot reach a downloaded ISO.
	snapDir := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+pinnedSnapshotSuffix)
	if err := preparePrivateDir(snapDir); err != nil {
		return "", err
	}
	if err := checkBaselineOutside(p, snapDir); err != nil {
		return "", err
	}
	dir = snapDir
	dst, err := filepath.Abs(filepath.Join(dir, "pinned-"+want[:12]+".iso"))
	if err != nil {
		return "", fmt.Errorf("baseline ISO destination in %s: %w", dir, err)
	}
	if err := checkISOPathChars(dst); err != nil {
		return "", err
	}
	unlock, err := lockISOWorkspace(runctx.Context(), dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	// What an interrupted copy left takes the space the next one needs: it is removed
	// first, under the lock that makes sure none is in progress. Completed copies stay
	// until the new one is verified.
	removeInterruptedCopies(dir)
	sum, herr := regularFileSHA256(runctx.Context(), dst)
	if isCancellation(herr) {
		return "", fmt.Errorf("check the cached copy of the baseline ISO: %w", herr) // cancelled: not a cache miss
	}
	if herr == nil && sum == want {
		// The template pins the file at p, not only the bytes of the copy: a file that
		// was replaced since is refused here as it is in a clean workspace.
		srcSum, serr := regularFileSHA256Following(runctx.Context(), p)
		if serr != nil {
			return "", fmt.Errorf("check the baseline ISO %s: %w", p, serr)
		}
		if srcSum != want {
			return "", fmt.Errorf("baseline ISO %s has SHA-256 %s, but the template pins %s", p, srcSum, want)
		}
		log.Infof("ISO overlay: reusing the verified copy of the baseline ISO %s", dst)
		pruneSnapshots(dir, dst)
		return dst, nil
	}
	// Opened without blocking and checked on the open file: the path can have become a
	// FIFO since it was looked at, and an open that waits for a writer cannot be
	// cancelled. A link to a regular file is still followed.
	in, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("baseline ISO %s: %w", p, err)
	}
	defer in.Close()
	if fi, serr := in.Stat(); serr != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("baseline ISO %s is not a regular file", p)
	}
	// The copy is written to a file of its own and put in place only once it has the
	// pinned checksum: until then nothing that is there is touched, and that can be
	// the very file the template names.
	out, err := os.CreateTemp(dir, "pinned-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create a copy of the baseline ISO in %s: %w", dir, err)
	}
	tmp := out.Name()
	log.Infof("ISO overlay: copying the pinned baseline ISO into the workspace while verifying it")
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(out, h), io.LimitReader(&ctxReader{ctx: runctx.Context(), r: in}, maxBaselineBytes+1))
	if err := errors.Join(cerr, out.Close()); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("copy the baseline ISO %s: %w", p, err)
	}
	if n > maxBaselineBytes {
		os.Remove(tmp)
		return "", fmt.Errorf("baseline ISO %s is larger than %d bytes", p, int64(maxBaselineBytes))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(tmp)
		return "", fmt.Errorf("baseline ISO %s has SHA-256 %s, but the template pins %s", p, got, want)
	}
	if err := prepareDestination(dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("publish the copy of the baseline ISO: %w", err)
	}
	pruneSnapshots(dir, dst)
	return dst, nil
}

// removeInterruptedCopies removes the unfinished copies of pinned ISOs from dir.
func removeInterruptedCopies(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, "pinned-*.tmp"))
	for _, f := range old {
		if fi, err := os.Lstat(f); err == nil && fi.Mode().IsRegular() {
			if err := os.Remove(f); err == nil {
				log.Infof("ISO overlay: removed the unfinished copy %s", f)
			}
		}
	}
}

// pruneSnapshots removes the copies of other pinned ISOs and the leftovers of copies
// that were interrupted, so a workspace used with successive baselines keeps one ISO
// copy and not one per release. The caller holds the workspace lock.
func pruneSnapshots(dir, keep string) {
	for _, pattern := range []string{"pinned-*.iso", "pinned-*.tmp"} {
		old, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, f := range old {
			if f == keep {
				continue
			}
			if fi, err := os.Lstat(f); err == nil && fi.Mode().IsRegular() {
				if err := os.Remove(f); err == nil {
					log.Infof("ISO overlay: removed the copy of an earlier baseline ISO %s", f)
				}
			}
		}
	}
}

// regularFileSHA256Following hashes the regular file at p, following a link: the
// path of the template's baseline can be one.
func regularFileSHA256Following(ctx context.Context, p string) (string, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	// The same bound as the copy has: a file that was replaced by a far larger one is not
	// read to the end while the workspace is locked.
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(&ctxReader{ctx: ctx, r: f}, maxBaselineBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxBaselineBytes {
		return "", fmt.Errorf("%s is larger than %d bytes", p, int64(maxBaselineBytes))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// isCancellation reports whether err is the build's context ending.
func isCancellation(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ctxReader stops a copy when its context is cancelled, so Ctrl-C does not wait for a
// transfer of gigabytes.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// mkdirAllTrusted creates dir and the directories above it that are missing, as root
// would for the build, but only below an existing ancestor that has passed the trust
// check: root's write must not land through a link, or in a directory another user can
// change. Each missing component is made on its own, and none is followed.
func mkdirAllTrusted(dir string, perm os.FileMode) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var missing []string
	existing := abs
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		missing = append([]string{existing}, missing...)
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		existing = parent
	}
	if len(missing) == 0 {
		return nil
	}
	if err := checkTrustedAncestor(existing); err != nil {
		return err
	}
	trusted := trustedUIDs()
	for _, d := range missing {
		if err := os.Mkdir(d, perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		// Another user may have made the name between the check and now, as a link or a
		// directory of their own: the component is used as a parent only when it is a
		// plain directory that a trusted user owns and no one else can write to.
		if err := checkMadeComponent(d, trusted); err != nil {
			return err
		}
	}
	return nil
}

// checkMadeComponent checks, from one Lstat, that d is a plain directory owned by a
// trusted user that no one else can write to.
func checkMadeComponent(d string, trusted map[int]bool) error {
	fi, err := os.Lstat(d)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() || (ok && !trusted[int(st.Uid)]) || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not a plain directory of a trusted user that only they can write to", d)
	}
	return nil
}

// trustedUIDs are the users whose ownership of a directory of the workspace is accepted:
// root, the user running the build and the user who ran sudo.
func trustedUIDs() map[int]bool {
	trusted := map[int]bool{0: true, os.Geteuid(): true}
	if id, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil {
		trusted[id] = true
	}
	return trusted
}

// checkTrustedChain refuses a directory that someone else can change the path to: a
// directory of its path (links resolved) that is owned by neither root, the user running
// the build nor the user who ran sudo, or that other users can write to (a sticky
// directory such as /tmp keeps entries it does not own, so it counts as safe as an ancestor,
// but not as the workspace itself). The build
// opens the files of the directory again by path as root.
func checkTrustedChain(dir string) error { return checkTrusted(dir, true) }

// checkTrustedAncestor is checkTrustedChain for a directory that is only an ancestor of
// the workspace: a sticky directory such as /tmp is accepted there too.
func checkTrustedAncestor(dir string) error { return checkTrusted(dir, false) }

func checkTrusted(dir string, strictLeaf bool) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve the ISO workspace %s: %w", dir, err)
	}
	trusted := trustedUIDs()
	leaf := ""
	if strictLeaf {
		leaf = real
	}
	if err := checkChainOf(real, leaf, trusted); err != nil {
		return err
	}
	// The build opens the workspace by the path it was given, not by the one resolved
	// here, so a link on the way must not be one another user can replace: it has to
	// be owned by someone trusted, in a directory that is itself trusted.
	for _, hop := range symlinkHops(dir)[1:] {
		if !isLinkLocation(hop) {
			continue
		}
		if fi, lerr := os.Lstat(hop); lerr == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && !trusted[int(st.Uid)] {
				return fmt.Errorf("%s, a link on the path of the ISO workspace, is owned by another user; use a work directory in a place only you and root control", hop)
			}
		}
		if parent, perr := filepath.EvalSymlinks(filepath.Dir(hop)); perr == nil {
			if err := checkChainOf(parent, "", trusted); err != nil {
				return err
			}
		}
	}
	return nil
}

// isLinkLocation reports whether p is a symbolic link (as opposed to a path the walk
// of a link's target ends in).
func isLinkLocation(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// checkChainOf checks every directory from p up to the root: each is owned by a trusted
// user and not writable by others. A sticky directory is accepted as an ancestor; leaf
// names the directory that must not be writable by others even when it is sticky.
func checkChainOf(p, leaf string, trusted map[int]bool) error {
	for ; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("check %s: %w", p, err)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && !trusted[int(st.Uid)] {
			return fmt.Errorf("%s, a parent of the ISO workspace, is owned by another user; use a work directory in a place only you and root control", p)
		}
		// A sticky directory such as /tmp is safe as an ancestor, since the entries of
		// others cannot be replaced; the workspace itself must not be writable by others
		// at all, as they could add paths to it between its reset and its re-creation.
		if fi.Mode().Perm()&0o022 != 0 && (fi.Mode()&os.ModeSticky == 0 || p == leaf) {
			return fmt.Errorf("%s, a parent of the ISO workspace, can be written by other users; use a work directory in a place only you and root control", p)
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

// preparePrivateDir creates the workspace directory for the ISO and refuses one that
// is not the build's own: a link, or a directory another user owns or can write to.
// Cached files in it are inspected and removed as root, so what it holds must not be
// able to lead outside it.
func preparePrivateDir(dir string) error {
	if err := mkdirAllTrusted(dir, 0o700); err != nil {
		return fmt.Errorf("create the ISO workspace %s: %w", dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("check the ISO workspace %s: %w", dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a plain directory (a symbolic link, or not a directory); remove it and build again", dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be written by other users; make it private (chmod 700) or remove it", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is owned by another user; remove it and build again", dir)
	}
	return checkTrustedChain(dir)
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
