package overlay

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Some things can only be made where the installed system's kernel, headers and
// build tools are: a kernel module is built against the kernel it is for. The overlay
// root has none of them, because the installer installs the packages later. The build
// root is a throwaway copy of the overlay root, written on a second overlay, where
// the build can install them, run its commands and leave the result. Only the paths
// asked for are copied back into the overlay root, so the kernel and the build tools
// never reach the layer.

// mountBuildRoot mounts a writable root whose only lower layer is the overlay root as
// it is now, so nothing written there reaches the overlay root. release unmounts it
// and deletes what was written.
func (s *isoSession) mountBuildRoot() (root string, release func() error, err error) {
	base := filepath.Join(s.dir, "build")
	// mount is its own variable: the failing return below sets the named root to "",
	// and the cleanup deferred before it must still find the mount.
	mount := filepath.Join(base, "root")
	// The mount is found by its path when it is released, not by its place in the
	// session's list: a cancel-time teardown may have unmounted earlier mounts and left
	// this one, and what is mounted must never be deleted.
	cleanup := func() error {
		s.mu.Lock()
		i := slices.Index(s.mounted, mount)
		s.mu.Unlock()
		if i >= 0 {
			if uerr := s.unmountFrom(i); uerr != nil {
				return uerr
			}
		}
		return os.RemoveAll(base)
	}
	defer func() {
		if err != nil {
			if rerr := cleanup(); rerr != nil {
				log.Warnf("ISO overlay: cleanup after a failed build root: %v", rerr)
			}
		}
	}()
	if err = s.mountOverlay([]string{s.rootMount}, filepath.Join(base, "upper"), filepath.Join(base, "work"), mount); err != nil {
		return "", nil, err
	}
	return mount, cleanup, nil
}

// cleanCollectPath returns p as an absolute, clean path of the image, or an error for
// one that is relative, not in its clean form (a ".." or a doubled slash), or is the
// whole image.
func cleanCollectPath(p string) (string, error) {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return "", fmt.Errorf("collect path %q must be an absolute path of the image in its clean form, and not /", p)
	}
	return p, nil
}

// checkCollectPaths checks every path of dirs with cleanCollectPath and rejects a list in
// which one path is the same as, or inside, another. A copy of the outer directory can
// leave a link at the inner path, and the copy of the inner one would then follow it.
func checkCollectPaths(dirs []string) error {
	for i, p := range dirs {
		if _, err := cleanCollectPath(p); err != nil {
			return err
		}
		for _, q := range dirs[:i] {
			if p == q || strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") {
				return fmt.Errorf("collect paths %q and %q overlap: list the outer directory only", q, p)
			}
		}
	}
	return nil
}

// stageFromBuildRoot copies each of dirs of the build root into stage, laid out as in the
// image, and returns the ones it copied. A directory the build did not make is skipped.
// A path is resolved inside the build root, so a link in the image cannot send the copy
// to the host, and one that is not a directory is an error. The overlay root is not
// written here: it is the lower layer of the build root, and overlayfs does not support
// a change to a lower layer while the overlay is mounted. Release the build root, then
// call mergeStaged. stage must be outside both roots.
func stageFromBuildRoot(buildRoot, stage string, dirs []string) ([]string, error) {
	if err := checkCollectPaths(dirs); err != nil {
		return nil, err
	}
	var copied []string
	for _, p := range dirs {
		p, err := cleanCollectPath(p)
		if err != nil {
			return copied, err
		}
		src, fi, err := resolveInRootInfo(buildRoot, p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return copied, fmt.Errorf("collect %s: %w", p, err)
		}
		if !fi.IsDir() {
			return copied, fmt.Errorf("collect %s: it is not a directory", p)
		}
		if err := copyAdditionalDirFn(src, filepath.Join(stage, p), copyFlags, true); err != nil {
			return copied, fmt.Errorf("collect %s: %w", p, err)
		}
		copied = append(copied, p)
	}
	return copied, nil
}

// mergeStaged merges each of dirs of stage into the directory of the same name in the
// overlay root, then deletes stage. A path is resolved inside the overlay root. A link
// at the directory itself is followed when it leads to a directory of the image and
// replaced otherwise: cp would write through it, and an absolute target names a path of
// the host.
func mergeStaged(stage, root string, dirs []string) (err error) {
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	if err := checkCollectPaths(dirs); err != nil {
		return err
	}
	for _, p := range dirs {
		p, err := cleanCollectPath(p)
		if err != nil {
			return err
		}
		dst, err := confinedChrootDest(root, p)
		if err != nil {
			return fmt.Errorf("collect %s: %w", p, err)
		}
		if host, ok, lerr := linkedDirectory(root, p, dst); lerr != nil {
			return fmt.Errorf("collect %s: %w", p, lerr)
		} else if ok {
			dst = host
		} else if rerr := replaceFinalSymlink(dst); rerr != nil {
			return fmt.Errorf("collect %s: %w", p, rerr)
		}
		if err := copyAdditionalDirFn(filepath.Join(stage, p), dst, copyFlags, true); err != nil {
			return fmt.Errorf("collect %s: %w", p, err)
		}
	}
	return nil
}
