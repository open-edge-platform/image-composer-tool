package overlay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/mount"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// An installer ISO is opened for overlay without extracting it: the ISO is mounted
// read-only, each squashfs layer of the installer's root filesystem stack is
// mounted read-only from it, and an overlayfs on top of the stack gives the rest of
// the overlay pipeline an ordinary writable root to inspect, resolve against and
// chroot into. Everything the pipeline writes lands in the overlay's upper
// directory, which becomes the delta layer (see isolayer.go).

const isoCasperDir = "casper"

// Mount seams, so the session lifecycle is unit-testable without root.
var (
	isoMountFn = mount.MountPath
	// Unmounts are not lazy: a lazy unmount succeeds while a process still uses the
	// mount, and the build would go on to delete the directories behind it.
	isoUmountFn = strictUmount
	// isoStrictUmountFn is the unmount for the mounts that must be gone before the
	// overlay's upper directory is read.
	isoStrictUmountFn = strictUmount
)

// maxISOLayerDepth bounds the dotted levels of an installer layer stack.
const maxISOLayerDepth = 32

// strictUmount unmounts mountPoint with a plain umount and fails when it stays busy.
// A lazy unmount succeeds while a process still holds a file of the mount, and that
// process could go on writing to the overlay's upper directory after it was read.
func strictUmount(mountPoint string) error {
	// The mount table is read as the stale-mount scan reads it, with the escapes of a
	// space and the like decoded: the output of mount(8) cuts such a path short.
	info, err := readMountInfoFn()
	if err != nil {
		return fmt.Errorf("check the mount %s: %w", mountPoint, err)
	}
	if !slices.Contains(mountsUnder(info, mountPoint), mountPoint) {
		return nil
	}
	var last error
	// A process that has just exited can still hold the mount for a moment.
	for attempt := 0; attempt < 5; attempt++ {
		if _, last = shell.ExecCmd("umount "+shell.QuoteArg(mountPoint), true, shell.HostPath, nil); last == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("unmount %s (not lazily: nothing may still use it): %w", mountPoint, last)
}

// checkOverlayDirs refuses a directory whose name the overlayfs mount options cannot carry.
func checkOverlayDirs(dirs ...string) error {
	for _, d := range dirs {
		if !overlayOptionPathPattern.MatchString(d) {
			return fmt.Errorf("work directory %q contains characters the overlay mount cannot take; use a work directory made of letters, digits and . _ / -", d)
		}
	}
	return nil
}

// overlayOptionPathPattern limits the directories that go into the overlayfs
// option string. The option separators (",", ":") and whitespace would corrupt it,
// and the mount helper validates the option string against a strict allowlist.
var overlayOptionPathPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// isoSession is an installer ISO opened for overlay.
type isoSession struct {
	dir string // per-build workspace

	// wantSource is the id of the installer source the overlay is built on; empty
	// means the ISO's default source.
	wantSource string

	isoPath   string
	isoStat   os.FileInfo // the baseline ISO as it was when it was mounted
	isoMount  string
	upperDir  string
	rootMount string // the overlay root every later stage works on
	overlayWD string

	catalog   *installSources
	source    *isoSource // the installer's default source the overlay extends
	stackBase string     // layer name, without extension, whose dotted prefixes are the stack
	layers    []string   // layer files of the stack, lowest first

	mu         sync.Mutex // guards mounted, treeMount and unregister: the cancel handler unmounts too
	mounted    []string   // mount points in mount order
	treeMount  string     // the merged ISO tree, once mounted
	unregister func()     // removes the cancel-time cleanup registration
}

func newISOSession(dir string) *isoSession {
	s := &isoSession{}
	s.setDir(dir)
	return s
}

// setDir sets the workspace and the paths derived from it.
func (s *isoSession) setDir(dir string) {
	s.dir = dir
	s.isoMount = filepath.Join(dir, "iso")
	s.upperDir = filepath.Join(dir, "upper")
	s.rootMount = filepath.Join(dir, "root")
	s.overlayWD = filepath.Join(dir, "work")
}

// prepareWorkspace creates the workspace and makes the session use its canonical
// path: absolute and without links. The mount table names real, absolute paths, and
// teardown finds a mount by comparing with it, so a relative workspace or one reached
// through a link would never be found and would not be unmounted. The workspace is
// also checked before the first mount: a name the overlay mount cannot take, or that
// the mount table cannot hold (whitespace), would otherwise fail after the ISO and
// the layers are mounted.
func (s *isoSession) prepareWorkspace() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create the ISO workspace %s: %w", s.dir, err)
	}
	abs, err := filepath.Abs(s.dir)
	if err != nil {
		return fmt.Errorf("resolve the ISO workspace %s: %w", s.dir, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("resolve the ISO workspace %s: %w", s.dir, err)
	}
	if err := checkOverlayDirs(real); err != nil {
		return err
	}
	s.setDir(real)
	return nil
}

func (s *isoSession) layerMountDir(i int) string {
	return filepath.Join(s.dir, "layers", fmt.Sprintf("%02d", i))
}

// layerPath returns the host path of the layer file on the mounted ISO. The name
// comes from the ISO's catalog, so it must be one file name, and the file must be a
// regular file that the ISO itself holds: a name with a separator or a link that
// leads out of the ISO would have root loop-mount a file of the host.
func (s *isoSession) layerPath(file string) (string, error) {
	if file == "" || file == "." || file == ".." || strings.ContainsRune(file, '/') {
		return "", fmt.Errorf("the ISO names the layer %q, which is not a plain file name", file)
	}
	host, err := resolveInRoot(s.isoMount, "/"+isoCasperDir+"/"+file)
	if err != nil {
		return "", fmt.Errorf("layer %s: %w", file, err)
	}
	return host, nil
}

// open mounts the ISO at isoPath, selects the installer's default source, and
// stacks its layers into the overlay root. On failure nothing is left mounted.
func (s *isoSession) open(isoPath string) (err error) {
	if err := s.prepareWorkspace(); err != nil {
		return err
	}
	s.isoPath = isoPath
	// A file that cannot be read here cannot be mounted either, and the mount reports it.
	// A baseline that was identified while it was verified keeps that identity.
	if s.isoStat == nil {
		s.isoStat, _ = os.Stat(isoPath)
	}
	defer func() {
		if err != nil {
			if terr := s.teardown(); terr != nil {
				log.Warnf("ISO overlay: cleanup after a failed open: %v", terr)
			}
		}
	}()
	if err = s.mountPoint(isoPath, s.isoMount, "-t iso9660 -o loop,ro"); err != nil {
		return fmt.Errorf("mount the baseline ISO: %w", err)
	}
	if err = s.selectStack(); err != nil {
		return err
	}
	return s.mountStack()
}

// sameFileIdentity reports whether two stats describe the same file in the same state.
func sameFileIdentity(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// checkBaselineUnchanged fails when the file at the baseline's path is no longer the
// one that was mounted. The mount reads the original, and the new ISO takes its boot
// setup from the path: a file replaced in between would give an ISO of files from
// one and boot data from the other.
func (s *isoSession) checkBaselineUnchanged() error {
	if s.isoStat == nil {
		return nil
	}
	now, err := os.Stat(s.isoPath)
	if err != nil {
		return fmt.Errorf("the baseline ISO %s is gone: %w", s.isoPath, err)
	}
	if !sameFileIdentity(s.isoStat, now) {
		return fmt.Errorf("the baseline ISO %s changed while it was being overlaid; build again", s.isoPath)
	}
	return nil
}

// selectStack reads the installer's source catalog and resolves the layer stack of
// the source the overlay is built on: the template's, or the ISO's default.
func (s *isoSession) selectStack() error {
	// The new layer is laid in a casper/ directory of its own over the ISO's. Over a
	// link it would hide the link, and the layers the catalog refers to with it.
	if fi, err := os.Lstat(filepath.Join(s.isoMount, isoCasperDir)); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s/ of the baseline ISO is a link; an overlay cannot be laid over it", isoCasperDir)
	}
	data, err := readConfinedFile(s.isoMount, isoCasperDir+"/install-sources.yaml", maxISOCatalogSize)
	if err != nil {
		return fmt.Errorf("the baseline is not an Ubuntu installer ISO (no %s/install-sources.yaml): %w", isoCasperDir, err)
	}
	if s.catalog, err = parseInstallSources(data); err != nil {
		return err
	}
	if s.source, err = s.catalog.selectSource(s.wantSource); err != nil {
		return err
	}
	exists := func(file string) bool {
		_, lerr := s.layerPath(file)
		return lerr == nil
	}
	if s.stackBase, err = s.source.stackBase(exists); err != nil {
		return err
	}
	// The last layer is looked for before the stack is built: a name with thousands of
	// dots would otherwise be expanded into one file name per dot, for a file that is
	// not there.
	if !exists(s.stackBase + isoLayerExt) {
		return fmt.Errorf("installer source %q needs layer %s%s, which is not on the ISO", s.source.ID, s.stackBase, isoLayerExt)
	}
	if n := strings.Count(s.stackBase, ".") + 1; n > maxISOLayerDepth {
		return fmt.Errorf("installer source %q names a layer stack of %d levels; at most %d are supported", s.source.ID, n, maxISOLayerDepth)
	}
	s.layers = layerStack(s.stackBase)
	for _, f := range s.layers {
		if !exists(f) {
			return fmt.Errorf("installer source %q needs layer %s, which is not on the ISO", s.source.ID, f)
		}
	}
	return nil
}

// mountStack mounts each layer read-only and the overlay root on top of them.
func (s *isoSession) mountStack() error {
	lowers, err := s.mountLayers(s.layerMountDir)
	if err != nil {
		return err
	}
	return s.mountOverlay(lowers, s.upperDir, s.overlayWD, s.rootMount)
}

// mountLayers mounts each layer of the installer's stack read-only, layer i at
// dirOf(i), and returns the mount points highest layer first, the order overlayfs
// wants.
func (s *isoSession) mountLayers(dirOf func(int) string) ([]string, error) {
	lowers := make([]string, len(s.layers))
	for i, f := range s.layers {
		dir := dirOf(i)
		src, err := s.layerPath(f)
		if err != nil {
			return nil, err
		}
		if err := s.mountPoint(src, dir, "-t squashfs -o loop,ro"); err != nil {
			return nil, fmt.Errorf("mount layer %s: %w", f, err)
		}
		lowers[len(lowers)-1-i] = dir
	}
	return lowers, nil
}

// mountOverlay mounts an overlayfs of lowers (highest first) at root, with its own
// upper and work directories.
func (s *isoSession) mountOverlay(lowers []string, upper, work, root string) error {
	if err := checkOverlayDirs(append([]string{upper, work, root}, lowers...)...); err != nil {
		return err
	}
	if err := s.mkdirInWorkspace(work, 0o700); err != nil {
		return err
	}
	// The root of an overlay takes its owner and mode from the upper directory, so a
	// new one is made like the root of the highest layer, not 0700: a program that
	// drops its privileges inside the chroot must still be able to traverse "/". An
	// upper directory that is already there keeps its mode.
	if _, err := os.Lstat(upper); errors.Is(err, fs.ErrNotExist) {
		top, serr := os.Stat(lowers[0])
		if serr != nil {
			return fmt.Errorf("read the root of the top layer %s: %w", lowers[0], serr)
		}
		if err := s.mkdirInWorkspace(upper, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(upper, top.Mode().Perm()); err != nil {
			return fmt.Errorf("set the mode of %s: %w", upper, err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect %s: %w", upper, err)
	}
	if err := rejectLink(upper); err != nil {
		return err
	}
	opts := fmt.Sprintf("-t overlay -o lowerdir=%s,upperdir=%s,workdir=%s",
		strings.Join(lowers, ":"), upper, work)
	if err := s.mountPoint("overlay", root, opts); err != nil {
		return fmt.Errorf("mount the overlay root: %w", err)
	}
	return nil
}

// rejectLink fails when dir is, or has a parent that is, a link. The workspace path
// is canonical, so a directory that resolves elsewhere has a link in it (a "root" or
// "layers" left as a link to another directory). mount would resolve it and mount at
// the target, where teardown and the stale-mount scan, which look for this exact
// name, would not find it; overlayfs would follow an upper or work directory link
// and write outside the workspace.
func rejectLink(dir string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", dir, err)
	}
	if real != dir {
		return fmt.Errorf("%s is a link to %s; remove it and run the build again", dir, real)
	}
	return nil
}

// mkdirInWorkspace creates dir and any missing directory above it, below the
// workspace, and fails on a link or a file in the way. The links are looked for
// before anything is created: MkdirAll would follow a link such as
// "layers -> /host/dir" and create "00" there, as root, before a check of the final
// path could refuse it.
func (s *isoSession) mkdirInWorkspace(dir string, perm os.FileMode) error {
	rel, err := filepath.Rel(s.dir, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s is not inside the session directory %s", dir, s.dir)
	}
	cur := s.dir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		switch {
		case err == nil && fi.Mode()&os.ModeSymlink != 0:
			return rejectLink(cur)
		case err == nil && !fi.IsDir():
			return fmt.Errorf("%s is not a directory", cur)
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(cur, perm); err != nil {
				return fmt.Errorf("create %s: %w", cur, err)
			}
		default:
			return fmt.Errorf("inspect %s: %w", cur, err)
		}
	}
	return rejectLink(dir)
}

// mountPoint creates dir, mounts target on it, and records it for teardown.
func (s *isoSession) mountPoint(target, dir, flags string) error {
	if err := s.mkdirInWorkspace(dir, 0o700); err != nil {
		return err
	}
	// The mount is recorded, and the cleanup registered, before the mount command
	// runs: after a Ctrl-C the command can fail although the mount took effect, and
	// a mount that was not recorded would be missed by both teardown paths. A mount
	// that did not happen is a no-op for the unmount.
	s.mu.Lock()
	s.mounted = append(s.mounted, dir)
	s.mu.Unlock()
	s.registerCleanup()
	return isoMountFn(target, dir, flags)
}

// registerCleanup has the build's cancel handler unmount this session, as it does
// for the chroot mounts: after a Ctrl-C the normal cleanup path may never run, or
// run with a dead context in which every command fails at once.
func (s *isoSession) registerCleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unregister != nil {
		return
	}
	c := runctx.Get()
	if c == nil {
		return
	}
	s.unregister = c.Register("iso-session:"+s.dir, func(ctx context.Context) error {
		// Run the unmounts under the cleanup's own context, not the cancelled one.
		restoreShell := shell.SetContext(ctx)
		defer restoreShell()
		restoreRun := runctx.SetContext(ctx)
		defer restoreRun()
		return s.teardown()
	})
}

// teardown unmounts everything in reverse order. A mount that fails to unmount is
// kept so a later call retries it, and every failure is reported.
func (s *isoSession) teardown() error {
	err := s.unmountFrom(0)
	if err == nil {
		s.mu.Lock()
		if s.unregister != nil {
			s.unregister()
			s.unregister = nil
		}
		s.mu.Unlock()
	}
	return err
}

// releaseRoot unmounts the layers and the overlay root but keeps the ISO mounted,
// so the overlay's upper directory can be read while nothing writes to it.
//
// The unmounts are not lazy: a lazy unmount succeeds while a process still holds a
// file in the overlay, and that process could change the upper directory after it was
// read. A mount that stays busy is kept and reported, and no layer is made from it.
func (s *isoSession) releaseRoot() error { return s.unmountFromWith(1, isoStrictUmountFn) }

// unmountFrom unmounts, in reverse order, every mount made after the first n.
func (s *isoSession) unmountFrom(n int) error { return s.unmountFromWith(n, isoUmountFn) }

func (s *isoSession) unmountFromWith(n int, umount func(string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > len(s.mounted) {
		n = len(s.mounted)
	}
	var errs []error
	var remaining []string
	for i := len(s.mounted) - 1; i >= n; i-- {
		if err := umount(s.mounted[i]); err != nil {
			errs = append(errs, err)
			remaining = append([]string{s.mounted[i]}, remaining...)
		}
	}
	s.mounted = append(s.mounted[:n:n], remaining...)
	if s.treeMount != "" && !slices.Contains(s.mounted, s.treeMount) {
		s.treeMount = ""
	}
	return errors.Join(errs...)
}

// mountMergedTree mounts a read-only view of the ISO's files with the files in
// stage laid over them, which is the tree the new ISO is built from. It returns the
// mount point, and the same one if it is already mounted: the pool check and the
// ISO write use one view, and stage must not change while it is mounted.
func (s *isoSession) mountMergedTree(stage string) (string, error) {
	s.mu.Lock()
	existing := s.treeMount
	s.mu.Unlock()
	if existing != "" {
		return existing, nil
	}
	dir := filepath.Join(s.dir, "tree")
	if err := checkOverlayDirs(stage, s.isoMount, dir); err != nil {
		return "", err
	}
	opts := fmt.Sprintf("-t overlay -o lowerdir=%s:%s", stage, s.isoMount)
	if err := s.mountPoint("overlay", dir, opts); err != nil {
		return "", fmt.Errorf("mount the merged ISO tree: %w", err)
	}
	s.mu.Lock()
	s.treeMount = dir
	s.mu.Unlock()
	return dir, nil
}

// prepareBindTarget makes dir an empty-or-existing real directory to mount on. The
// root is built from the ISO's layers, so /cdrom in it may be a link (to /etc, say),
// and a mount follows the link: the link is replaced, never mounted through.
func prepareBindTarget(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		if err := os.Remove(dir); err != nil {
			return fmt.Errorf("replace the link %s: %w", dir, err)
		}
	case err == nil && !fi.IsDir():
		if err := os.Remove(dir); err != nil {
			return fmt.Errorf("replace %s: %w", dir, err)
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// mountScratchRoot mounts what the installer will unpack, the ISO's layers with
// newLayer on top, as a throwaway root with cdrom bound at /cdrom, so the pool can be
// tried the way the installer will use it. Whatever is written there is discarded.
// release unmounts it and removes it.
func (s *isoSession) mountScratchRoot(newLayer, cdrom string) (root string, release func() error, err error) {
	base := filepath.Join(s.dir, "verify")
	s.mu.Lock()
	keep := len(s.mounted)
	s.mu.Unlock()
	// cleanup is its own variable: the returns below set the named release result to
	// nil, and the deferred call must not run through it.
	cleanup := func() error {
		if uerr := s.unmountFrom(keep); uerr != nil {
			return uerr
		}
		return os.RemoveAll(base)
	}
	defer func() {
		if err != nil {
			if rerr := cleanup(); rerr != nil {
				log.Warnf("ISO overlay: cleanup after a failed pool check: %v", rerr)
			}
		}
	}()
	top := filepath.Join(base, "new")
	if err = s.mountPoint(newLayer, top, "-t squashfs -o loop,ro"); err != nil {
		return "", nil, fmt.Errorf("mount the overlay layer: %w", err)
	}
	lowers, err := s.mountLayers(func(i int) string { return filepath.Join(base, "layers", fmt.Sprintf("%02d", i)) })
	if err != nil {
		return "", nil, err
	}
	root = filepath.Join(base, "root")
	if err = s.mountOverlay(append([]string{top}, lowers...), filepath.Join(base, "upper"), filepath.Join(base, "work"), root); err != nil {
		return "", nil, err
	}
	target := filepath.Join(root, "cdrom")
	if err = prepareBindTarget(target); err != nil {
		return "", nil, fmt.Errorf("bind the ISO tree at /cdrom: %w", err)
	}
	if err = s.mountPoint(cdrom, target, "-o bind,ro"); err != nil {
		return "", nil, fmt.Errorf("bind the ISO tree at /cdrom: %w", err)
	}
	return root, cleanup, nil
}
