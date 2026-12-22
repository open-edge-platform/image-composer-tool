package mount

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
)

var log = logger.Logger()

const (
	maxBlockDeviceMountAttempts = 5
	blockDeviceRetryDelay       = 200 * time.Millisecond
)

// mountFlagsPattern is the allowlist of characters permitted in a mountFlags
// string. Unlike the target and mount point, mountFlags cannot be shell-quoted
// because it legitimately expands to multiple tokens (e.g. "-t ext4 -o
// nosuid,noexec"); instead we constrain it to the characters that real mount
// option strings use: flag letters/dashes, a literal space as the token
// separator, and the "key=value,key=value" option syntax. Only a plain space
// is allowed as a separator (no tabs or other whitespace), which is all the
// callers ever emit. Some callers build mountFlags from
// externally influenced data (e.g. a partition's filesystem type coming from an
// image template), so any shell metacharacter (;, &, |, $, backtick, quotes,
// redirects, newlines, ...) must be rejected to close off command injection
// into the bash -c line.
var mountFlagsPattern = regexp.MustCompile(`^[A-Za-z0-9 ,=:./_-]*$`)

// validateMountFlags rejects a mountFlags string that contains characters
// outside the safe allowlist, preventing shell metacharacters from escaping the
// unquoted mountFlags into arbitrary shell syntax when the command runs via
// bash -c.
func validateMountFlags(mountFlags string) error {
	if !mountFlagsPattern.MatchString(mountFlags) {
		return fmt.Errorf("invalid mount flags %q: contains characters outside the allowed set [A-Za-z0-9 ,=:./_-]", mountFlags)
	}
	return nil
}

// isBlockDevicePath reports whether path is under /dev and is, or may become, a
// block device. A path there that exists and is not a device node is a regular file
// (an ISO in /dev/shm, for one) and is mounted as a file; a path that does not exist
// yet is taken for a device node that udev has not created.
func isBlockDevicePath(path string) bool {
	if !strings.HasPrefix(path, "/dev/") {
		return false
	}
	if info, err := os.Stat(path); err == nil && info.Mode()&os.ModeDevice == 0 {
		return false
	}
	return true
}

func isBlockDeviceReady(path string) error {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat failed: %w", err)
	}
	mode := fileInfo.Mode()
	if mode&os.ModeDevice == 0 || mode&os.ModeCharDevice != 0 {
		return fmt.Errorf("path is not a block device")
	}
	return nil
}

func waitForBlockDevice(path string) error {
	var lastErr error
	for attempt := 1; attempt <= maxBlockDeviceMountAttempts; attempt++ {
		if err := isBlockDeviceReady(path); err == nil {
			return nil
		} else {
			lastErr = err
			log.Debugf("Block device %s not ready on attempt %d/%d: %v", path, attempt, maxBlockDeviceMountAttempts, err)
		}
		if attempt < maxBlockDeviceMountAttempts {
			time.Sleep(blockDeviceRetryDelay)
		}
	}
	return fmt.Errorf("block device %s did not become ready after %d attempts: %w", path, maxBlockDeviceMountAttempts, lastErr)
}

func mountPathWithRetry(targetPath, mountPoint, mountCmdStr string) error {
	if err := waitForBlockDevice(targetPath); err != nil {
		return err
	}

	var lastErr error
	for attempt := 1; attempt <= maxBlockDeviceMountAttempts; attempt++ {
		if _, err := shell.ExecCmd(mountCmdStr, true, shell.HostPath, nil); err != nil {
			lastErr = err
			log.Warnf("Mount attempt %d/%d failed for %s on %s: %v", attempt, maxBlockDeviceMountAttempts, targetPath, mountPoint, err)
		} else {
			return nil
		}

		if attempt < maxBlockDeviceMountAttempts {
			time.Sleep(blockDeviceRetryDelay)
		}
	}
	return lastErr
}

func GetMountPathList() ([]string, error) {
	var mountPathList []string
	output, err := shell.ExecCmdSilent("mount", false, shell.HostPath, nil)
	if err != nil {
		return mountPathList, err
	}
	if output != "" {
		lines := strings.Split(output, "\n")
		for _, line := range lines {
			mountInfoList := strings.Fields(line)
			if len(mountInfoList) > 2 {
				mountPathList = append(mountPathList, mountInfoList[2])
			}
		}
	}
	return mountPathList, nil
}

// GetMountSubPathList returns a list of mount points that are subdirectories of the specified root mount point
func GetMountSubPathList(rootMountPoint string) ([]string, error) {
	var mountSubpathList []string
	mountPathList, err := GetMountPathList()
	if err != nil {
		return mountSubpathList, fmt.Errorf("failed to get mount path list: %w", err)
	}
	for _, mountPath := range mountPathList {
		if strings.HasPrefix(mountPath, rootMountPoint) {
			mountSubpathList = append(mountSubpathList, mountPath)
		}
	}
	return mountSubpathList, nil
}

// IsMountPathExist checks if a given path is currently mounted
func IsMountPathExist(mountPoint string) (bool, error) {
	mountPathList, err := GetMountPathList()
	if err != nil {
		return false, fmt.Errorf("failed to get mount path list: %w", err)
	}
	for _, path := range mountPathList {
		if path == mountPoint {
			return true, nil
		}
	}

	return false, nil
}

// MountPath mounts a target path to a mount point with specific flags
func MountPath(targetPath, mountPoint, mountFlags string) error {
	// targetPath and mountPoint are single arguments that get concatenated into a
	// bash -c command line, so quote them to survive whitespace/metacharacters and
	// to close off command injection when either is (partly) externally influenced.
	// mountFlags is intentionally left unquoted: it is a caller-controlled option
	// string that legitimately expands to multiple tokens (e.g. "-t proc"). Since
	// it cannot be quoted, validate it against a strict allowlist so a caller that
	// builds it from externally influenced data (e.g. a template's filesystem
	// type) cannot inject shell syntax into the bash -c command line.
	if err := validateMountFlags(mountFlags); err != nil {
		return fmt.Errorf("refusing to mount %s to %s: %w", targetPath, mountPoint, err)
	}
	quotedTarget := shell.QuoteArg(targetPath)
	quotedMountPoint := shell.QuoteArg(mountPoint)
	if _, err := os.Stat(mountPoint); os.IsNotExist(err) {
		if _, err := shell.ExecCmd("mkdir -p "+quotedMountPoint, true, shell.HostPath, nil); err != nil {
			return fmt.Errorf("failed to create mount point %s: %w", mountPoint, err)
		}
	}
	pathExist, err := IsMountPathExist(mountPoint)
	if err != nil {
		return fmt.Errorf("failed to check if mount point %s exists: %w", mountPoint, err)
	}
	if !pathExist {
		mountCmdStr := "mount " + mountFlags + " " + quotedTarget + " " + quotedMountPoint
		if isBlockDevicePath(targetPath) {
			if err := mountPathWithRetry(targetPath, mountPoint, mountCmdStr); err != nil {
				return fmt.Errorf("failed to mount %s to %s after retries: %w", targetPath, mountPoint, err)
			}
		} else if _, err := shell.ExecCmd(mountCmdStr, true, shell.HostPath, nil); err != nil {
			return fmt.Errorf("failed to mount %s to %s: %w", targetPath, mountPoint, err)
		} else {
			log.Debugf("Mounted:", targetPath, "to", mountPoint)
		}
	} else {
		log.Debugf("Mount point already exists:", mountPoint)
	}
	return nil
}

func umountPath(mountPoint string) error {
	// Try different unmount strategies with increasing aggressiveness
	// mountPoint is a single argument interpolated into a bash -c command line;
	// quote it against whitespace/metacharacters and command injection.
	quotedMountPoint := shell.QuoteArg(mountPoint)
	unmountStrategies := []struct {
		cmd  string
		desc string
	}{
		{"umount " + quotedMountPoint, "standard"},
		{"umount -l " + quotedMountPoint, "lazy"},
		{"umount -f " + quotedMountPoint, "force"},
		{"umount -lf " + quotedMountPoint, "lazy-force"},
	}
	var lastErr error
	for _, strategy := range unmountStrategies {
		log.Debugf("Trying %s unmount for %s", strategy.desc, mountPoint)
		if output, err := shell.ExecCmd(strategy.cmd, true, shell.HostPath, nil); err == nil {
			log.Debugf("Successfully unmounted %s using %s approach", mountPoint, strategy.desc)
			return nil
		} else {
			lastErr = err
			log.Debugf("Unmount failed with %s approach: %v, output: %s", strategy.desc, err, output)
		}
	}
	if lastErr != nil {
		return fmt.Errorf("failed to unmount %s after trying all strategies: %w", mountPoint, lastErr)
	}
	return fmt.Errorf("failed to unmount %s after trying all strategies", mountPoint)
}

func UmountPath(mountPoint string) error {
	pathExist, err := IsMountPathExist(mountPoint)
	if err != nil {
		return fmt.Errorf("failed to check if mount point %s exists: %w", mountPoint, err)
	}
	if !pathExist {
		log.Debugf("Mount point does not exist:", mountPoint)
		return nil
	}
	return umountPath(mountPoint)
}

func UmountAndDeletePath(mountPoint string) error {
	if err := UmountPath(mountPoint); err != nil {
		return fmt.Errorf("failed to unmount %s: %w", mountPoint, err)
	}
	if _, err := shell.ExecCmd("rm -rf "+shell.QuoteArg(mountPoint), true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to remove mount point directory %s: %w", mountPoint, err)
	}
	return nil
}

func UmountSubPath(mountPoint string) error {
	mountSubpathList, err := GetMountSubPathList(mountPoint)
	if err != nil {
		return fmt.Errorf("failed to get mount subpath list for %s: %w", mountPoint, err)
	}

	if len(mountSubpathList) == 0 {
		log.Debugf("No mount subpaths found for %s", mountPoint)
		return nil
	}

	sort.Sort(sort.Reverse(sort.StringSlice(mountSubpathList)))
	for _, path := range mountSubpathList {
		if err := umountPath(path); err != nil {
			return fmt.Errorf("failed to unmount %s: %w", path, err)
		}
	}
	return nil
}

func umountPathListReverse(pathList []string) error {
	for i := len(pathList) - 1; i >= 0; i-- {
		path := pathList[i]
		if err := umountPath(path); err != nil {
			if !strings.Contains(err.Error(), "not found") {
				return fmt.Errorf("failed to unmount %s: %w", path, err)
			}
		}
	}
	return nil
}

// MountSysfs mounts system directories (e.g., /dev, /proc, /sys) into the chroot environment
func MountSysfs(mountPoint string) error {
	mountedPaths := make([]string, 0, 6)
	failWithRollback := func(message string, mountErr error) error {
		if rollbackErr := umountPathListReverse(mountedPaths); rollbackErr != nil {
			return fmt.Errorf("%s: %w; rollback failed: %v", message, mountErr, rollbackErr)
		}
		return fmt.Errorf("%s: %w", message, mountErr)
	}

	procMountPoint := filepath.Join(mountPoint, "proc")
	if err := MountPath("proc", procMountPoint, "-t proc"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /proc to %s", procMountPoint), err)
	}
	mountedPaths = append(mountedPaths, procMountPoint)

	sysMountPoint := filepath.Join(mountPoint, "sys")
	if err := MountPath("sysfs", sysMountPoint, "-t sysfs -o nosuid,noexec,nodev"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /sys to %s", sysMountPoint), err)
	}
	mountedPaths = append(mountedPaths, sysMountPoint)

	devMountPoint := filepath.Join(mountPoint, "dev")
	if err := MountPath("devtmpfs", devMountPoint, "-t devtmpfs -o mode=0700,nosuid"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /dev to %s", devMountPoint), err)
	}
	mountedPaths = append(mountedPaths, devMountPoint)

	devPtsMountPoint := filepath.Join(mountPoint, "dev/pts")
	if err := MountPath("devpts", devPtsMountPoint, "-t devpts -o gid=5,mode=620"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /dev/pts to %s", devPtsMountPoint), err)
	}
	mountedPaths = append(mountedPaths, devPtsMountPoint)

	devShmMountPoint := filepath.Join(mountPoint, "dev/shm")
	if err := MountPath("tmpfs", devShmMountPoint, "-t tmpfs -o mode=1700"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /dev/shm to %s", devShmMountPoint), err)
	}
	mountedPaths = append(mountedPaths, devShmMountPoint)

	runMountPoint := filepath.Join(mountPoint, "run")
	if err := MountPath("tmpfs", runMountPoint, "-t tmpfs -o mode=0700"); err != nil {
		return failWithRollback(fmt.Sprintf("failed to mount /run to %s", runMountPoint), err)
	}
	mountedPaths = append(mountedPaths, runMountPoint)

	runShmMountPoint := filepath.Join(mountPoint, "run/shm")
	if _, err := shell.ExecCmd("mkdir -p "+shell.QuoteArg(runShmMountPoint), true, shell.HostPath, nil); err != nil {
		return failWithRollback(fmt.Sprintf("failed to create %s", runShmMountPoint), err)
	}
	if _, err := shell.ExecCmd("chmod 1700 "+shell.QuoteArg(runShmMountPoint), true, shell.HostPath, nil); err != nil {
		return failWithRollback(fmt.Sprintf("failed to set permissions on %s", runShmMountPoint), err)
	}

	runLockMountPoint := filepath.Join(mountPoint, "run/lock")
	if _, err := shell.ExecCmd("mkdir -p "+shell.QuoteArg(runLockMountPoint), true, shell.HostPath, nil); err != nil {
		return failWithRollback(fmt.Sprintf("failed to create %s", runLockMountPoint), err)
	}

	return nil
}

// UmountSysfs unmounts system directories from the chroot environment
func UmountSysfs(mountPoint string) error {
	var pathList []string
	mountPathList, err := GetMountPathList()
	if err != nil {
		return fmt.Errorf("failed to get mount path list: %w", err)
	}
	if len(mountPathList) == 0 {
		log.Debugf("No mount points found")
		return nil
	}

	for _, path := range mountPathList {
		if strings.Contains(path, mountPoint) {
			pathList = append(pathList, path)
		}
	}

	for _, _mountPoint := range []string{"run", "dev/pts", "dev/shm", "dev", "sys", "proc"} {
		fullPath := filepath.Join(mountPoint, _mountPoint)
		if slice.Contains(pathList, fullPath) {
			if err := umountPath(fullPath); err != nil {
				// Only treat as error if not "not found"
				if !strings.Contains(err.Error(), "not found") {
					return fmt.Errorf("failed to unmount %s: %w", fullPath, err)
				} else {
					log.Warnf("Mount point not found (already unmounted?): %s", fullPath)
				}
			} else {
				log.Debugf("Unmounted: %s", fullPath)
			}
		}
	}
	return nil
}

// CleanSysfs cleans up system directories in the chroot environment.
//
// Contract: callers must unmount run/sys/proc/dev first. Cleanup then removes
// those top-level directories via rmdir, which requires each directory to be
// present and empty. Missing/non-empty directories are returned as errors.
func CleanSysfs(mountPoint string) error {
	var pathList []string
	mountPathList, err := GetMountPathList()
	if err != nil {
		return fmt.Errorf("failed to get mount path list: %w", err)
	}

	for _, path := range mountPathList {
		if strings.Contains(path, mountPoint) {
			pathList = append(pathList, path)
		}
	}

	for _, _mountPoint := range []string{"run", "sys", "proc", "dev"} {
		fullPath := filepath.Join(mountPoint, _mountPoint)
		if !slice.Contains(pathList, fullPath) {
			// Use rmdir (not rm -rf) here: "dev" is mounted with devtmpfs, which is a
			// single kernel-wide filesystem instance shared across every mountpoint of
			// that type. If the "still mounted" check above is ever wrong (e.g. mtab
			// parsing mismatch), a recursive rm -rf on this path would actually delete
			// the host's real /dev entries (e.g. /dev/null, /dev/ptmx). rmdir only
			// succeeds on an empty directory, so a false negative fails loudly instead
			// of destroying host device nodes.
			if _, err := shell.ExecCmd("rmdir "+shell.QuoteArg(fullPath), true, shell.HostPath, nil); err != nil {
				return fmt.Errorf("failed to remove path %s: %w", fullPath, err)
			}
		} else {
			return fmt.Errorf("failed to remove path: %s still mounted", fullPath)
		}
	}

	return nil
}
