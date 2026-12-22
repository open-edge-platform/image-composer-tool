package overlay

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A build that was killed (SIGKILL, a second Ctrl-C, a crash) leaves its mounts
// behind, and a recursive delete of the work directory would then run through the
// mounted ISO and layers into real files. Before anything is deleted, the mounts
// under the directories are found and unmounted, and the build stops if one stays.

// readMountInfoFn is the seam over /proc/self/mountinfo.
var readMountInfoFn = func() (string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	return string(data), err
}

// mountsUnder returns the mount points in mountInfo that are dir or below it,
// deepest first.
func mountsUnder(mountInfo, dir string) []string {
	var found []string
	for _, line := range strings.Split(mountInfo, "\n") {
		// The fields are separated by single ASCII spaces, and the kernel writes a
		// space, tab, newline or backslash inside a mount point as an octal escape.
		// Any other character, a no-break space for one, is part of the name:
		// strings.Fields would split on it and cut the mount point short.
		fields := strings.Split(line, " ")
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountInfo(fields[4])
		if mp == dir || strings.HasPrefix(mp, strings.TrimSuffix(dir, "/")+"/") {
			found = append(found, mp)
		}
	}
	sort.Slice(found, func(i, j int) bool { return len(found[i]) > len(found[j]) })
	return found
}

// unescapeMountInfo undoes the octal escapes the kernel writes for a space, tab,
// newline and backslash in a mount point.
func unescapeMountInfo(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// unmountStale unmounts what an earlier build left mounted at or under any of dirs.
// It reports the mounts that could not be released, and then nothing may be deleted.
func unmountStale(dirs ...string) error {
	// The mount table names real paths; a work directory reached through a link
	// would never match. A directory that does not exist holds no mount.
	var real []string
	for _, d := range dirs {
		// A link in place of a directory of the workspace would lead the unmount, which
		// runs as root, to mounts that are not the build's.
		if fi, err := os.Lstat(d); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link; remove it and build again", d)
		}
		// The mount table holds absolute paths, and EvalSymlinks keeps a relative
		// path relative.
		abs, err := filepath.Abs(d)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", d, err)
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			real = append(real, r)
		}
	}
	dirs = real
	info, err := readMountInfoFn()
	if err != nil {
		return fmt.Errorf("read the mount table: %w", err)
	}
	var stale []string
	for _, d := range dirs {
		stale = append(stale, mountsUnder(info, d)...)
	}
	if len(stale) == 0 {
		return nil
	}
	sort.Slice(stale, func(i, j int) bool { return len(stale[i]) > len(stale[j]) })
	log.Warnf("ISO overlay: an earlier build left %d mount(s) behind; unmounting them: %s", len(stale), strings.Join(stale, ", "))
	for _, mp := range stale {
		_ = isoUmountFn(mp)
	}
	info, err = readMountInfoFn()
	if err != nil {
		return fmt.Errorf("read the mount table: %w", err)
	}
	var left []string
	for _, d := range dirs {
		left = append(left, mountsUnder(info, d)...)
	}
	if len(left) > 0 {
		return fmt.Errorf("an earlier build left mounts that could not be unmounted (%s); unmount them with 'sudo umount' and run the build again. Nothing was deleted", strings.Join(left, ", "))
	}
	return nil
}
