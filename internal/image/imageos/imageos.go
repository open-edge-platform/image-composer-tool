package imageos

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/open-edge-platform/image-composer-tool/internal/chroot"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imageboot"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imagedisc"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imagenetwork"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imageprovision"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imagesecure"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imagesign"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/rpmutils"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/mount"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
)

type ImageOsInterface interface {
	GetInstallRoot() string
	InstallInitrd() (installRoot, versionInfo string, err error)
	InstallImageOs(diskPathIdMap map[string]string) (versionInfo string, err error)
}

type ImageOs struct {
	installRoot string
	template    *config.ImageTemplate
	chrootEnv   chroot.ChrootEnvInterface
	imageBoot   imageboot.ImageBootInterface
	// resolvedRepoDir is the staged resolved-only repository while in use, else empty.
	resolvedRepoDir string
}

var log = logger.Logger()

func NewImageOs(chrootEnv chroot.ChrootEnvInterface, template *config.ImageTemplate) (*ImageOs, error) {
	chrootImageBuildDir := chrootEnv.GetChrootImageBuildDir()
	if _, err := os.Stat(chrootImageBuildDir); os.IsNotExist(err) {
		log.Errorf("Chroot image build directory does not exist: %s", chrootImageBuildDir)
		return nil, fmt.Errorf("chroot image build directory does not exist: %s", chrootImageBuildDir)
	}
	if template == nil {
		return nil, fmt.Errorf("image template cannot be nil")
	}
	sysConfigName := template.GetSystemConfigName()
	installRoot := filepath.Join(chrootImageBuildDir, sysConfigName)
	if _, err := shell.ExecCmd("mkdir -p "+installRoot, true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to create install root directory %s: %v", installRoot, err)
		return nil, fmt.Errorf("failed to create directory %s: %w", installRoot, err)
	}

	imageBoot := imageboot.NewImageBoot()

	return &ImageOs{
		installRoot: installRoot,
		template:    template,
		chrootEnv:   chrootEnv,
		imageBoot:   imageBoot,
	}, nil
}

func (imageOs *ImageOs) GetInstallRoot() string {
	return imageOs.installRoot
}

func (imageOs *ImageOs) InstallRootfs() (installRoot, versionInfo string, err error) {
	installRoot = imageOs.installRoot
	versionInfo = ""
	log.Infof("Installing rootfs for image: %s", imageOs.template.GetImageName())

	// Fail before any package is installed, not after the long steps.
	if err = checkNoPostBootloaderStage(imageOs.template, "rootfs"); err != nil {
		return
	}

	pkgType := imageOs.chrootEnv.GetTargetOsPkgType()
	if pkgType == "deb" {
		restoreRepo, repoErr := imageOs.useResolvedDebRepo()
		if repoErr != nil {
			err = fmt.Errorf("failed to prepare resolved package repository: %w", repoErr)
			return
		}
		defer func() {
			if restoreErr := restoreRepo(); restoreErr != nil {
				if err != nil {
					err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, restoreErr)
				} else {
					err = fmt.Errorf("failed to restore package repository: %w", restoreErr)
				}
			}
		}()
		if err = imageOs.initRootfsForDeb(imageOs.installRoot); err != nil {
			err = fmt.Errorf("failed to initialize rootfs for deb: %w", err)
			return
		}
	}

	if err = imageOs.mountSysfsToRootfs(imageOs.installRoot); err != nil {
		return
	}

	defer func() {
		if umountErr := imageOs.umountSysfsFromRootfs(imageOs.installRoot); umountErr != nil {
			if err != nil {
				err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, umountErr)
			} else {
				err = fmt.Errorf("failed to unmount sysfs from image rootfs: %w", umountErr)
			}
		}
	}()

	log.Infof("Image installation pre-processing...")
	if err = preImageOsInstall(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("pre-install failed: %w", err)
		return
	}

	log.Infof("Image package installation...")
	if err = imageOs.installImagePkgs(imageOs.installRoot, imageOs.template); err != nil {
		imageOs.preserveDkmsMakeLogs()
		err = fmt.Errorf("failed to install image packages: %w", err)
		return
	}

	log.Infof("Image system configuration...")
	if err = updateRootfsConfig(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to update image config: %w", err)
		return
	}

	log.Infof("Image SBOM generation...")
	versionInfo, err = imageOs.generateSBOM(imageOs.installRoot, imageOs.template)
	if err != nil {
		err = fmt.Errorf("generating SBOM failed: %w", err)
		return
	}

	log.Infof("Image installation post-processing...")
	versionInfo, err = imageOs.postImageOsInstall(imageOs.installRoot, imageOs.template)
	if err != nil {
		err = fmt.Errorf("post-install failed: %w", err)
		return
	}

	return
}

func (imageOs *ImageOs) InstallInitrd() (installRoot, versionInfo string, err error) {
	installRoot = imageOs.installRoot
	versionInfo = ""
	log.Infof("Installing initrd for image: %s", imageOs.template.GetImageName())

	// Fail before any package is installed, not after the long steps.
	if err = checkNoPostBootloaderStage(imageOs.template, "initrd"); err != nil {
		return
	}

	pkgType := imageOs.chrootEnv.GetTargetOsPkgType()
	if pkgType == "deb" {
		if err = imageOs.initRootfsForDeb(imageOs.installRoot); err != nil {
			err = fmt.Errorf("failed to initialize rootfs for deb: %w", err)
			return
		}
	}

	if err = imageOs.mountSysfsToRootfs(imageOs.installRoot); err != nil {
		return
	}

	defer func() {
		if umountErr := imageOs.umountSysfsFromRootfs(imageOs.installRoot); umountErr != nil {
			if err != nil {
				err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, umountErr)
			} else {
				err = fmt.Errorf("failed to unmount sysfs from image rootfs: %w", umountErr)
			}
		}
	}()

	log.Infof("Image installation pre-processing...")
	if err = preImageOsInstall(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("pre-install failed: %w", err)
		return
	}

	log.Infof("Image package installation...")
	if err = imageOs.installImagePkgs(imageOs.installRoot, imageOs.template); err != nil {
		imageOs.preserveDkmsMakeLogs()
		err = fmt.Errorf("failed to install image packages: %w", err)
		return
	}

	log.Infof("Image system configuration...")
	if err = updateInitrdConfig(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to update image config: %w", err)
		return
	}

	log.Infof("Image installation post-processing...")
	versionInfo, err = imageOs.postImageOsInstall(imageOs.installRoot, imageOs.template)
	if err != nil {
		err = fmt.Errorf("post-install failed: %w", err)
		return
	}

	return
}

func (imageOs *ImageOs) InstallImageOs(diskPathIdMap map[string]string) (versionInfo string, err error) {
	versionInfo = ""
	var mountPointInfoList []map[string]string
	var openedLuks []string
	var mounted bool = false
	log.Infof("Installing OS for image: %s", imageOs.template.GetImageName())

	// LoadAndMergeTemplate rejects this before the disk is touched; this guards a template
	// built another way, and still fails before any package is installed.
	if err = imageOs.template.CheckPostBootloaderSupport(); err != nil {
		return
	}

	defer func() {
		if mounted {
			if umountErr := imageOs.umountDiskFromChroot(imageOs.installRoot, mountPointInfoList); umountErr != nil {
				if err != nil {
					err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, umountErr)
				} else {
					err = fmt.Errorf("failed to unmount disk from chroot: %w", umountErr)
				}
			}
		}
		// Close LUKS mappers after everything is unmounted so the backing loop
		// device can later be detached without "device is busy".
		for _, name := range openedLuks {
			if closeErr := closeLuks(name); closeErr != nil {
				log.Warnf("Failed to close LUKS mapper %s: %v", name, closeErr)
			}
		}
	}()

	pkgType := imageOs.chrootEnv.GetTargetOsPkgType()
	if pkgType == "deb" {
		if err = mountDiskRootToChroot(imageOs.installRoot, diskPathIdMap, imageOs.template); err != nil {
			err = fmt.Errorf("failed to mount disk root to chroot: %w", err)
			return
		}
		mounted = true
		mountPointInfoList = append(mountPointInfoList, map[string]string{"MountPoint": imageOs.installRoot})
		restoreRepo, repoErr := imageOs.useResolvedDebRepo()
		if repoErr != nil {
			err = fmt.Errorf("failed to prepare resolved package repository: %w", repoErr)
			return
		}
		defer func() {
			if restoreErr := restoreRepo(); restoreErr != nil {
				if err != nil {
					err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, restoreErr)
				} else {
					err = fmt.Errorf("failed to restore package repository: %w", restoreErr)
				}
			}
		}()
		if err = imageOs.initRootfsForDeb(imageOs.installRoot); err != nil {
			err = fmt.Errorf("failed to initialize rootfs for deb: %w", err)
			return
		}
	}

	mountedPointInfoList, mountErr := imageOs.mountDiskToChroot(imageOs.installRoot, diskPathIdMap, imageOs.template)
	if mountErr != nil {
		err = fmt.Errorf("failed to mount disk to chroot: %w", mountErr)
		return
	}
	mountPointInfoList = mountedPointInfoList
	mounted = true

	log.Infof("Image installation pre-processing...")
	if err = preImageOsInstall(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("pre-install failed: %w", err)
		return
	}

	log.Infof("Image package installation...")
	if err = imageOs.installImagePkgs(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to install image packages: %w", err)
		return
	}

	log.Infof("Image Kernel symlinks creation...")
	if err := fixKernelSymlinks(imageOs.installRoot); err != nil {
		// Don't fail the build if symlink fix fails, just warn as some distros may not need it
		log.Warnf("Failed to fix kernel symlinks: %v (continuing anyway)", err)
	}

	if err = buildDkmsModules(imageOs.installRoot, imageOs.template); err != nil {
		imageOs.preserveDkmsMakeLogs()
		err = fmt.Errorf("failed to build dkms modules: %w", err)
		return
	}

	if err = imageboot.EnsureDepmodForBootKernels(imageOs.installRoot); err != nil {
		err = fmt.Errorf("failed to prepare kernel module dependencies: %w", err)
		return
	}

	log.Infof("Image system configuration...")
	if err = updateImageConfig(imageOs.installRoot, diskPathIdMap, imageOs.template); err != nil {
		err = fmt.Errorf("failed to update image config: %w", err)
		return
	}

	versionInfo, err = imageOs.installBootAndSBOM(diskPathIdMap, pkgType)
	if err != nil {
		return
	}

	if err = imagesecure.ConfigImageSecurity(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to configure image security: %w", err)
		return
	}

	mountPointInfoList, openedLuks, err = imageOs.enablingFDE(imageOs.installRoot, diskPathIdMap, mountPointInfoList)
	if err != nil {
		err = fmt.Errorf("failed to enable FDE: %w", err)
		return
	}

	if err = wireFDEBoot(imageOs.installRoot, diskPathIdMap, imageOs.template); err != nil {
		err = fmt.Errorf("failed to wire FDE boot: %w", err)
		return
	}

	log.Infof("Configuring UKI... ")
	if err = buildImageUKI(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to configure UKI: %w", err)
		return
	}

	log.Infof("Configuring Sign Image...")
	if err = imagesign.SignImage(imageOs.installRoot, imageOs.template); err != nil {
		err = fmt.Errorf("failed to sign image: %w", err)
		return
	}

	log.Infof("Image installation post-processing...")
	versionInfo, err = imageOs.postImageOsInstall(imageOs.installRoot, imageOs.template)
	if err != nil {
		err = fmt.Errorf("post-install failed: %w", err)
		return
	}

	return
}

// installBootAndSBOM installs the bootloader and initramfs, runs the stage: post-bootloader
// commands, writes the deployment-site proxy, and generates the SBOM, in that order. The order
// is the stage's contract: those commands need the boot artifacts to exist, they are the last
// point where the image's content may change (the SBOM, read-only root, encryption, UKI and
// signing that follow seal what is on the image), and the proxy must not apply to them.
func (imageOs *ImageOs) installBootAndSBOM(diskPathIdMap map[string]string, pkgType string) (string, error) {
	log.Infof("Installing bootloader...")
	if err := imageOs.imageBoot.InstallImageBoot(imageOs.installRoot, diskPathIdMap, imageOs.template, pkgType); err != nil {
		return "", fmt.Errorf("failed to install image boot: %w", err)
	}

	// postBootloaderImageConfig already names what failed.
	if err := postBootloaderImageConfig(imageOs.installRoot, imageOs.template); err != nil {
		return "", err
	}

	log.Infof("Image SBOM generation...")
	versionInfo, err := imageOs.generateSBOM(imageOs.installRoot, imageOs.template)
	if err != nil {
		return "", fmt.Errorf("generating SBOM failed: %w", err)
	}
	return versionInfo, nil
}

func (imageOs *ImageOs) preserveDkmsMakeLogs() {
	if !imageOs.template.GetDkms().Enabled {
		return
	}

	dkmsLogDir := filepath.Join(
		filepath.Dir(imageOs.chrootEnv.GetChrootEnvRoot()),
		"imagebuild",
		filepath.Base(imageOs.template.GetSystemConfigName()),
		"dkms-logs",
	)
	copiedLogs, err := copyDkmsMakeLogs(imageOs.installRoot, dkmsLogDir)
	if err != nil {
		log.Errorf("Failed to preserve DKMS make.log files: %v", err)
	} else if copiedLogs == 0 {
		log.Warnf("No DKMS make.log files found under %s", filepath.Join(imageOs.installRoot, "var", "lib", "dkms"))
	}
}

func (imageOs *ImageOs) initRootfsForDeb(installRoot string) error {
	if imageOs.template.Target.ImageType == "wsl2" {
		if err := imageOs.prepareInstallRootForDebBootstrap(installRoot); err != nil {
			return err
		}
	}

	essentialPkgsList, err := imageOs.chrootEnv.GetChrootEnvEssentialPackageList()
	if err != nil {
		return fmt.Errorf("failed to get essential packages list: %w", err)
	}
	pkgListStr := strings.Join(essentialPkgsList, ",")
	localRepoConfigChrootPath := "/etc/apt/sources.list.d/local.list"
	localRepoConfigHostPath, err := imageOs.chrootEnv.GetChrootEnvHostPath(localRepoConfigChrootPath)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment host path for %s: %w", localRepoConfigChrootPath, err)
	}

	if _, err := os.Stat(localRepoConfigHostPath); os.IsNotExist(err) {
		log.Errorf("Local repository config file does not exist: %s", localRepoConfigHostPath)
		return fmt.Errorf("local repository config file does not exist: %s", localRepoConfigHostPath)
	}
	suite := debutils.DetectDebSuiteFromSourcesList(localRepoConfigHostPath)

	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path for install root %s: %w", installRoot, err)
	}

	// Normalize target architecture for mmdebstrap
	targetArch := imageOs.template.Target.Arch
	switch targetArch {
	case "aarch64":
		targetArch = "arm64"
	case "x86_64":
		targetArch = "amd64"
	}

	cmd := fmt.Sprintf("mmdebstrap "+
		"--variant=custom "+
		"--format=directory "+
		"--architectures=%s "+
		"--aptopt=APT::Authentication::Trusted=true "+
		"--hook-dir=/usr/share/mmdebstrap/hooks/file-mirror-automount "+
		"--include=%s "+
		"--verbose --debug "+
		"-- %s %s %s",
		targetArch, pkgListStr, suite, chrootInstallRoot, localRepoConfigChrootPath)

	chrootEnvRoot := imageOs.chrootEnv.GetChrootEnvRoot()
	if _, err = shell.ExecCmdWithStream(cmd, true, chrootEnvRoot, nil); err != nil {
		log.Errorf("Failed to install essential packages into image: %v", err)
		return fmt.Errorf("failed to install packages into image: %w", err)
	}
	return nil
}

func (imageOs *ImageOs) prepareInstallRootForDebBootstrap(installRoot string) error {
	installRoot = filepath.Clean(installRoot)
	imageBuildDir := filepath.Clean(imageOs.chrootEnv.GetChrootImageBuildDir())
	if installRoot == "" || installRoot == string(filepath.Separator) || installRoot == imageBuildDir {
		return fmt.Errorf("refusing to reset invalid install root %s", installRoot)
	}
	isSubPath, err := file.IsSubPath(imageBuildDir, installRoot)
	if err != nil {
		return fmt.Errorf("failed to validate install root %s: %w", installRoot, err)
	}
	if !isSubPath {
		return fmt.Errorf("install root %s is not under image build directory %s", installRoot, imageBuildDir)
	}

	if err := mount.UmountSubPath(installRoot); err != nil {
		return fmt.Errorf("failed to unmount stale rootfs mount points: %w", err)
	}
	if _, err := shell.ExecCmd(fmt.Sprintf("rm -rf -- %q", installRoot), true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to remove stale install root %s: %w", installRoot, err)
	}
	if _, err := shell.ExecCmd(fmt.Sprintf("mkdir -p -- %q", installRoot), true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to recreate install root %s: %w", installRoot, err)
	}
	return nil
}

func (imageOs *ImageOs) mountSysfsToRootfs(installRoot string) error {
	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path: %w", err)
	}
	if err = imageOs.chrootEnv.MountChrootSysfs(chrootInstallRoot); err != nil {
		return fmt.Errorf("failed to mount sysfs into image rootfs %s: %w", chrootInstallRoot, err)
	}
	return nil
}

func (imageOs *ImageOs) umountSysfsFromRootfs(installRoot string) error {
	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path: %w", err)
	}
	if err := imageOs.chrootEnv.UmountChrootSysfs(chrootInstallRoot); err != nil {
		return fmt.Errorf("failed to unmount sysfs for image rootfs: %w", err)
	}
	return nil
}

func mountDiskRootToChroot(installRoot string, diskPathIdMap map[string]string, template *config.ImageTemplate) error {
	diskInfo := template.GetDiskConfig()
	partions := diskInfo.Partitions

	// Debug logging
	log.Debugf("mountDiskRootToChroot: Looking for root partition")
	log.Debugf("  diskPathIdMap contents:")
	for id, path := range diskPathIdMap {
		log.Debugf("    ID=%s -> Path=%s", id, path)
	}
	log.Debugf("  Template partitions:")
	for i, p := range partions {
		log.Debugf("    Partition %d: ID=%s, MountPoint=%s, FsType=%s", i, p.ID, p.MountPoint, p.FsType)
	}

	for diskId, diskPath := range diskPathIdMap {
		for _, partition := range partions {
			if partition.ID == diskId {
				if partition.MountPoint == "/" {
					mountPoint := resolveInstallRootMountPoint(installRoot, partition.MountPoint)
					if err := validateFsType(partition.FsType); err != nil {
						return fmt.Errorf("refusing to mount root partition %s: %w", diskPath, err)
					}
					mountFlags := fmt.Sprintf("-t %s", partition.FsType)
					if err := mount.MountPath(diskPath, mountPoint, mountFlags); err != nil {
						log.Errorf("Failed to mount %s to %s: %v", diskPath, mountPoint, err)
						return fmt.Errorf("failed to mount %s to %s: %w", diskPath, mountPoint, err)
					}
					return nil
				}
			}
		}
	}
	log.Errorf("No root partition found in diskPathIdMap")
	return fmt.Errorf("no root partition found in diskPathIdMap")
}

// fsTypePattern constrains a partition filesystem type to a single safe token.
// FsType comes from the image template (config.PartitionInfo.FsType) and is
// interpolated into a "-t <fsType>" mountFlags string that mount.MountPath passes
// unquoted into a bash -c command line. mount.MountPath's own allowlist has to
// permit spaces (legitimate flag strings look like "-t ext4 -o nosuid"), so a
// template fsType such as "ext4 -o loop=/dev/sda1" would slip through as an extra
// mount option/argument. Constraining fsType to a single non-empty run of
// [A-Za-z0-9._-] (which covers every real filesystem name: ext4, xfs, vfat,
// btrfs, f2fs, linux-swap, ...) rejects the embedded space before it can inject
// options — closing option/argument injection at the template boundary.
var fsTypePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// validateFsType rejects a filesystem type that is not a single safe token, so a
// template cannot smuggle extra mount options through the "-t <fsType>" flag.
func validateFsType(fsType string) error {
	if !fsTypePattern.MatchString(fsType) {
		return fmt.Errorf("invalid filesystem type %q: must be a single token matching [A-Za-z0-9._-]+", fsType)
	}
	return nil
}

func isSwapFsType(fsType string) bool {
	return fsType == "swap" || fsType == "linux-swap"
}

func isNonMountablePartition(partition config.PartitionInfo) bool {
	mountPoint := strings.TrimSpace(partition.MountPoint)
	return mountPoint == "" || mountPoint == "none" || isSwapFsType(partition.FsType)
}

func resolveInstallRootMountPoint(installRoot, partitionMountPoint string) string {
	trimmed := strings.TrimSpace(partitionMountPoint)
	if trimmed == "" || trimmed == "/" {
		return installRoot
	}

	trimmed = strings.TrimPrefix(trimmed, "/")
	return filepath.Join(installRoot, trimmed)
}

func (imageOs *ImageOs) mountDiskToChroot(installRoot string, diskPathIdMap map[string]string, template *config.ImageTemplate) ([]map[string]string, error) {
	var mountPointInfoList []map[string]string
	mountedPaths := make([]string, 0)
	rollbackMountedPaths := func() error {
		for i := len(mountedPaths) - 1; i >= 0; i-- {
			if err := mount.UmountPath(mountedPaths[i]); err != nil {
				return fmt.Errorf("failed to rollback mount %s: %w", mountedPaths[i], err)
			}
		}
		return nil
	}
	diskInfo := template.GetDiskConfig()
	partions := diskInfo.Partitions
	for diskId, diskPath := range diskPathIdMap {
		for _, partition := range partions {
			if partition.ID == diskId {
				if isNonMountablePartition(partition) {
					log.Debugf("Skipping non-mountable partition %s (fsType=%s, mountPoint=%q)",
						partition.ID, partition.FsType, partition.MountPoint)
					continue
				}

				mountPointInfo := make(map[string]string)
				mountPointInfo["Id"] = diskId
				mountPointInfo["Path"] = diskPath
				mountPointInfo["MountPoint"] = resolveInstallRootMountPoint(installRoot, partition.MountPoint)
				// Normalize FAT filesystem types to vfat for Linux mount compatibility
				fsType := partition.FsType
				if fsType == "fat32" || fsType == "fat16" {
					fsType = "vfat"
				}
				// Validate the (normalized) fsType is a single safe token before it is
				// interpolated into the unquoted "-t <fsType>" mountFlags string, so a
				// template cannot inject extra mount options via the filesystem type.
				if err := validateFsType(fsType); err != nil {
					return nil, fmt.Errorf("refusing to mount partition %s: %w", diskId, err)
				}
				if strings.TrimPrefix(strings.TrimSpace(partition.MountPoint), "/") == "boot/efi" {
					mountPointInfo["Flags"] = fmt.Sprintf("-t %s -o umask=0077", fsType)
				} else {
					mountPointInfo["Flags"] = fmt.Sprintf("-t %s", fsType)
				}
				mountPointInfoList = append(mountPointInfoList, mountPointInfo)
			}
		}
	}

	if len(mountPointInfoList) == 0 {
		log.Errorf("No mount points found for the provided diskPathIdMap")
		return nil, fmt.Errorf("no mount points found for the provided diskPathIdMap")
	}

	// sort the mountPointInfoList by the partition.MountPoint
	// mount requires order that the "/" mounted first, then "/boot", "/boot/efi", etc.
	sort.Slice(mountPointInfoList, func(i, j int) bool {
		return mountPointInfoList[i]["MountPoint"] < mountPointInfoList[j]["MountPoint"]
	})

	for _, mountPointInfo := range mountPointInfoList {
		mountPoint := mountPointInfo["MountPoint"]
		path := mountPointInfo["Path"]
		flags := mountPointInfo["Flags"]
		if err := mount.MountPath(path, mountPoint, flags); err != nil {
			log.Errorf("Failed to mount %s to %s with flags %s: %v", path, mountPoint, flags, err)
			if rollbackErr := rollbackMountedPaths(); rollbackErr != nil {
				return nil, fmt.Errorf("failed to mount %s to %s with flags %s: %w; rollback error: %v", path, mountPoint, flags, err, rollbackErr)
			}
			return nil, fmt.Errorf("failed to mount %s to %s with flags %s: %w", path, mountPoint, flags, err)
		}
		mountedPaths = append(mountedPaths, mountPoint)
	}

	if err := imageOs.mountSysfsToRootfs(installRoot); err != nil {
		if rollbackErr := rollbackMountedPaths(); rollbackErr != nil {
			return nil, fmt.Errorf("%w; rollback error: %v", err, rollbackErr)
		}
		return nil, err
	}

	return mountPointInfoList, nil
}

func (imageOs *ImageOs) umountDiskFromChroot(installRoot string, mountPointInfoList []map[string]string) error {
	if err := imageOs.umountSysfsFromRootfs(installRoot); err != nil {
		return err
	}

	mountPointInfoListLen := len(mountPointInfoList)
	for i := mountPointInfoListLen - 1; i >= 0; i-- {
		mountPointInfo := mountPointInfoList[i]
		mountPoint := mountPointInfo["MountPoint"]
		if err := mount.UmountPath(mountPoint); err != nil {
			log.Errorf("Failed to unmount %s: %v", mountPoint, err)
			return fmt.Errorf("failed to unmount %s: %w", mountPoint, err)
		}
	}
	return nil
}

func getRpmPkgInstallList(template *config.ImageTemplate) []string {
	var head, middle, tail []string
	imagePkgList := template.GetPackages()
	for _, pkg := range imagePkgList {
		if strings.HasPrefix(pkg, "filesystem") {
			head = append(head, pkg)
		} else if strings.HasPrefix(pkg, "initramfs") {
			tail = append(tail, pkg)
		} else {
			middle = append(middle, pkg)
		}
	}
	return append(append(head, middle...), tail...)
}

func getDebPkgInstallList(template *config.ImageTemplate) []string {
	var head, middle, tail []string
	var imagePkgList []string
	// Exclude the template.EssentialPkgList as it is already installed by mmdebstrap.
	// Prefer the concrete kernel packages resolved at build time (persisted on the
	// template so an installer ISO's separate process installs only that kernel); a
	// glob would otherwise be re-expanded against apt and pull every matching kernel.
	if len(template.ResolvedKernelPackages) > 0 {
		imagePkgList = append(imagePkgList, template.ResolvedKernelPackages...)
	} else {
		imagePkgList = append(imagePkgList, template.KernelPkgList...)
	}
	imagePkgList = append(imagePkgList, template.SystemConfig.Packages...)
	imagePkgList = append(imagePkgList, template.BootloaderPkgList...)

	for _, pkg := range imagePkgList {
		if strings.HasPrefix(pkg, "base-files") {
			head = append(head, pkg)
		} else if strings.HasPrefix(pkg, "dracut") {
			tail = append(tail, pkg)
		} else if strings.HasPrefix(pkg, "systemd-boot") {
			tail = append(tail, pkg)
		} else {
			middle = append(middle, pkg)
		}
	}
	return append(append(head, middle...), tail...)
}

func (imageOs *ImageOs) initImageRpmDb(installRoot string, template *config.ImageTemplate) error {
	log.Infof("Initializing RPM database in %s", installRoot)
	rpmDbPath := filepath.Join(installRoot, "var", "lib", "rpm")
	if _, err := os.Stat(rpmDbPath); os.IsNotExist(err) {
		if _, err := shell.ExecCmd("mkdir -p "+rpmDbPath, true, shell.HostPath, nil); err != nil {
			log.Errorf("Failed to create RPM database directory %s: %v", rpmDbPath, err)
			return fmt.Errorf("failed to create RPM database directory: %w", err)
		}
	}
	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path: %w", err)
	}
	cmd := fmt.Sprintf("rpm --root %s --initdb", chrootInstallRoot)
	chrootEnvRoot := imageOs.chrootEnv.GetChrootEnvRoot()
	if _, err := shell.ExecCmd(cmd, true, chrootEnvRoot, nil); err != nil {
		log.Errorf("Failed to initialize RPM database in %s: %v", chrootInstallRoot, err)
		return fmt.Errorf("failed to initialize RPM database: %w", err)
	}
	return nil
}

func (imageOs *ImageOs) initDebLocalRepoWithinInstallRoot(installRoot string) error {
	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path for install root %s: %w", installRoot, err)
	}

	// from local.list
	repoPath := filepath.Join(chrootInstallRoot, "cdrom", "cache-repo")
	repoSrcDir := imageOs.resolvedRepoDir
	if repoSrcDir == "" {
		repoSrcDir = imageOs.chrootEnv.GetChrootPkgCacheDir()
	}
	if err := imageOs.chrootEnv.MountChrootPath(repoSrcDir, repoPath, "--bind"); err != nil {
		return fmt.Errorf("failed to mount package repository directory %s to chroot repo directory %s: %w",
			repoSrcDir, repoPath, err)
	}

	if err := imageOs.chrootEnv.UpdateChrootLocalRepoMetadata(
		repoPath,
		imageOs.template.Target.Arch,
		false,
	); err != nil {
		return fmt.Errorf("failed to refresh local debian repository metadata: %w", err)
	}

	imageRepoCongfigPath := filepath.Join(installRoot, "/etc/apt/sources.list.d/", "*")
	if _, err := shell.ExecCmd("rm -f "+imageRepoCongfigPath, true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to remove existing local repo config files: %v", err)
		return fmt.Errorf("failed to remove existing local repo config files: %w", err)
	}

	repoCongfigPath := filepath.Join(imageOs.chrootEnv.GetTargetOsConfigDir(), "chrootenvconfigs", "local.list")
	if _, err := os.Stat(repoCongfigPath); os.IsNotExist(err) {
		log.Errorf("Repo config file does not exist: %s", repoCongfigPath)
		return fmt.Errorf("repo config file does not exist: %s", repoCongfigPath)
	}

	targetPath := filepath.Join(chrootInstallRoot, "/etc/apt/sources.list.d/")
	if err := imageOs.chrootEnv.CopyFileFromHostToChroot(repoCongfigPath, targetPath); err != nil {
		return fmt.Errorf("failed to copy local repository config file to chroot: %w", err)
	}

	cmd := "apt-get update"
	if _, err := shell.ExecCmdWithStream(cmd, true, installRoot, nil); err != nil {
		log.Errorf("Failed to refresh cache for chroot repository: %v", err)
		return fmt.Errorf("failed to refresh cache for chroot repository: %w", err)
	}

	// Create a policy-rc.d file to prevent service startup in chroot
	policyFile := filepath.Join(installRoot, "/usr/sbin/policy-rc.d")
	policyContent := "#!/bin/sh\nexit 101\n"

	if _, err := shell.ExecCmd("mkdir -p "+filepath.Dir(policyFile), true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to create policy-rc.d directory: %v", err)
		return fmt.Errorf("failed to create policy-rc.d directory: %w", err)
	}

	if err := file.Write(policyContent, policyFile); err != nil {
		log.Errorf("Failed to create policy-rc.d file %s: %v", policyFile, err)
		return fmt.Errorf("failed to create policy-rc.d file: %w", err)
	}

	return nil
}

// useResolvedDebRepo makes the image's local APT repository hold only the
// packages this build resolved (template.FullPkgList): the cache can hold other
// versions from earlier builds and APT installs the highest it sees, in the
// bootstrap and the installation. They are staged in a new directory swapped in
// at the chroot environment's repository mount; the returned function restores
// the cache mount and removes it. Without a resolved list, or in an installer
// ISO whose repository already holds only those packages, the cache is used.
func (imageOs *ImageOs) useResolvedDebRepo() (restore func() error, err error) {
	if system.IsLiveInstallerExecution() || len(imageOs.template.FullPkgList) == 0 {
		return func() error { return nil }, nil
	}
	cacheDir := imageOs.chrootEnv.GetChrootPkgCacheDir()
	stageDir, err := os.MkdirTemp(imageOs.chrootEnv.GetChrootImageBuildDir(), "cache-repo-resolved-")
	if err != nil {
		return nil, fmt.Errorf("failed to create staging directory for the resolved packages: %w", err)
	}
	if err := os.Chmod(stageDir, 0o755); err != nil { // MkdirTemp makes it 0700; apt's _apt user must read it
		_ = os.RemoveAll(stageDir)
		return nil, fmt.Errorf("failed to set permissions on staging directory: %w", err)
	}
	unregister := func() {}
	restore = func() error {
		imageOs.resolvedRepoDir = ""
		// Release the install-root repository too, which installImagePkgs skips if its setup
		// failed after mounting. Unmount only: customization may have added files to keep.
		if err := imageOs.umountDebLocalRepoWithinInstallRoot(imageOs.installRoot); err != nil {
			return fmt.Errorf("failed to release install root repository: %w", err)
		}
		if err := imageOs.chrootEnv.UmountChrootPath(chroot.ChrootRepoDir); err != nil {
			return fmt.Errorf("failed to unmount resolved package repository: %w", err)
		}
		if err := imageOs.chrootEnv.MountChrootPath(cacheDir, chroot.ChrootRepoDir, "--bind"); err != nil {
			return fmt.Errorf("failed to restore package cache mount: %w", err)
		}
		if err := os.RemoveAll(stageDir); err != nil {
			return err
		}
		unregister()
		return nil
	}

	if err := stageResolvedDebs(cacheDir, stageDir, imageOs.template.FullPkgList); err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, err
	}
	unregister = imageOs.registerResolvedRepoCleanup(stageDir)
	if err := imageOs.chrootEnv.UmountChrootPath(chroot.ChrootRepoDir); err != nil {
		unregister()
		_ = os.RemoveAll(stageDir)
		return nil, fmt.Errorf("failed to unmount package cache repository: %w", err)
	}
	if err := imageOs.chrootEnv.MountChrootPath(stageDir, chroot.ChrootRepoDir, "--bind"); err != nil {
		if rerr := restore(); rerr != nil {
			err = fmt.Errorf("%w; restore failed: %v", err, rerr)
		}
		return nil, fmt.Errorf("failed to mount resolved package repository: %w", err)
	}
	if err := imageOs.chrootEnv.UpdateChrootLocalRepoMetadata(
		chroot.ChrootRepoDir, imageOs.template.Target.Arch, false); err != nil {
		if rerr := restore(); rerr != nil {
			err = fmt.Errorf("%w; restore failed: %v", err, rerr)
		}
		return nil, fmt.Errorf("failed to index resolved package repository: %w", err)
	}
	imageOs.resolvedRepoDir = stageDir
	return restore, nil
}

// registerResolvedRepoCleanup registers the staged repository's teardown with the cancellation
// coordinator (the deferred restore cannot unmount under the cancelled shell context); the
// directory goes only once its mounts are released. The result unregisters it after a restore.
func (imageOs *ImageOs) registerResolvedRepoCleanup(stageDir string) (unregister func()) {
	c := runctx.Get()
	if c == nil {
		return func() {}
	}
	return c.Register("resolved-deb-repo:"+stageDir, func(ctx context.Context) error {
		restoreShell := shell.SetContext(ctx)
		defer restoreShell()
		restoreRun := runctx.SetContext(ctx)
		defer restoreRun()
		if err := imageOs.umountDebLocalRepoWithinInstallRoot(imageOs.installRoot); err != nil {
			return fmt.Errorf("failed to release install root repository: %w", err)
		}
		if err := imageOs.chrootEnv.UmountChrootPath(chroot.ChrootRepoDir); err != nil {
			return fmt.Errorf("failed to unmount resolved package repository: %w", err)
		}
		return os.RemoveAll(stageDir)
	})
}

// stageResolvedDebs links (or, across filesystems, copies) the named .deb files into stageDir.
func stageResolvedDebs(cacheDir, stageDir string, files []string) error {
	for _, name := range files {
		if name == "" || filepath.Base(name) != name {
			return fmt.Errorf("invalid package file name %q", name)
		}
		src := filepath.Join(cacheDir, name)
		dst := filepath.Join(stageDir, name)
		if err := os.Link(src, dst); err == nil {
			continue
		}
		if err := copyDebFile(src, dst); err != nil {
			return fmt.Errorf("failed to stage package %s: %w", name, err)
		}
	}
	return nil
}

func copyDebFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	ctx := runctx.Context() // stop between chunks when the build is cancelled
	for err == nil && ctx.Err() == nil {
		_, err = io.CopyN(out, in, 1<<20)
	}
	if err == nil {
		return ctx.Err()
	}
	if err == io.EOF {
		return nil
	}
	return err
}

// umountDebLocalRepoWithinInstallRoot releases the install-root repository mount.
// UmountChrootPath prefixes the chroot root itself, so convert the host install
// root as the mount side does; a host path would be doubled and look unmounted.
func (imageOs *ImageOs) umountDebLocalRepoWithinInstallRoot(installRoot string) error {
	chrootInstallRoot, err := imageOs.chrootEnv.GetChrootEnvPath(installRoot)
	if err != nil {
		return fmt.Errorf("failed to get chroot environment path for install root %s: %w", installRoot, err)
	}
	repoPath := filepath.Join(chrootInstallRoot, "cdrom", "cache-repo")
	if err := imageOs.chrootEnv.UmountChrootPath(repoPath); err != nil {
		return fmt.Errorf("failed to unmount chroot repo directory %s: %w", repoPath, err)
	}
	return nil
}

func (imageOs *ImageOs) deInitDebLocalRepoWithinInstallRoot(installRoot string) error {
	// from local.list
	if err := imageOs.umountDebLocalRepoWithinInstallRoot(installRoot); err != nil {
		return err
	}

	repoconfigPath := filepath.Join(installRoot, "/etc/apt/sources.list.d/local.list")
	if _, err := os.Stat(repoconfigPath); err == nil {
		if _, err := shell.ExecCmd("rm -f "+repoconfigPath, true, shell.HostPath, nil); err != nil {
			log.Errorf("Failed to remove local repository config file %s: %v", repoconfigPath, err)
			return fmt.Errorf("failed to remove local repository config file %s: %w", repoconfigPath, err)
		}
	}

	policyFile := filepath.Join(installRoot, "/usr/sbin/policy-rc.d")
	if _, err := os.Stat(policyFile); err == nil {
		if _, err := shell.ExecCmd("rm -f "+policyFile, true, shell.HostPath, nil); err != nil {
			log.Errorf("Failed to remove policy-rc.d file %s: %v", policyFile, err)
			return fmt.Errorf("failed to remove policy-rc.d file %s: %w", policyFile, err)
		}
	}
	return nil
}

func isDebianBasedTargetOS(targetOS string) bool {
	switch strings.ToLower(strings.TrimSpace(targetOS)) {
	case "ubuntu", "debian", "wind-river-elxr", "elxr":
		return true
	default:
		return false
	}
}

func preImageOsInstall(installRoot string, template *config.ImageTemplate) error {
	// For Debian-based systems, configure dpkg for target architecture in cross-arch builds
	if isDebianBasedTargetOS(template.Target.OS) {
		// Normalize target architecture for dpkg
		targetArch := template.Target.Arch
		switch targetArch {
		case "aarch64":
			targetArch = "arm64"
		case "x86_64":
			targetArch = "amd64"
		}

		// Configure dpkg with the target architecture inside the chroot
		// This is needed for cross-architecture package installations
		// Set up binfmt_misc for cross-architecture binary execution if needed
		hostInfo, err := system.GetHostOsInfo()
		if err != nil {
			return fmt.Errorf("failed to determine host OS information: %w", err)
		}

		hostArch, ok := hostInfo["arch"]
		if !ok || hostArch == "" {
			return fmt.Errorf("failed to determine host architecture from host OS information")
		}

		// Normalize host architecture
		switch hostArch {
		case "aarch64":
			hostArch = "arm64"
		case "x86_64":
			hostArch = "amd64"
		}

		// If building for a different architecture, set up binfmt and dpkg
		if hostArch != targetArch {
			log.Debugf("Cross-arch build detected: host=%s target=%s, configuring dpkg", hostArch, targetArch)

			// Ensure /proc/sys/fs/binfmt_misc is mounted (needed for QEMU binary execution)
			binfmtCmd := "mount binfmt_misc -t binfmt_misc /proc/sys/fs/binfmt_misc 2>/dev/null || true"
			if _, err := shell.ExecCmd(binfmtCmd, true, shell.HostPath, nil); err != nil {
				log.Debugf("binfmt_misc mount attempt: %v", err)
			}

			// Add target architecture to dpkg in the chroot
			dpkgConfigCmd := fmt.Sprintf("dpkg --add-architecture %s 2>/dev/null || true", targetArch)
			if _, err := shell.ExecCmd(dpkgConfigCmd, true, installRoot, nil); err != nil {
				log.Debugf("dpkg architecture config: %v", err)
			}

			// Update apt cache
			updateAptCmd := "apt-get update 2>/dev/null || true"
			if _, err := shell.ExecCmd(updateAptCmd, true, installRoot, nil); err != nil {
				log.Debugf("apt-get update: %v", err)
			}
		}
	}
	return nil
}

func (imageOs *ImageOs) installImagePkgs(installRoot string, template *config.ImageTemplate) (err error) {
	pkgType := imageOs.chrootEnv.GetTargetOsPkgType()

	if pkgType == "rpm" {
		if err := imageOs.initImageRpmDb(installRoot, template); err != nil {
			return fmt.Errorf("failed to initialize RPM database: %w", err)
		}
		imagePkgOrderedList := getRpmPkgInstallList(template)
		imagePkgNum := len(imagePkgOrderedList)
		// Force to use the local cache repository
		var repositoryIDList []string = []string{"cache-repo"}
		for i, pkg := range imagePkgOrderedList {
			log.Infof("Installing package %d/%d: %s", i+1, imagePkgNum, pkg)
			if err := imageOs.chrootEnv.TdnfInstallPackage(pkg, installRoot, repositoryIDList); err != nil {
				return fmt.Errorf("failed to install package %s: %w", pkg, err)
			}
		}
	} else if pkgType == "deb" {
		imagePkgOrderedList := getDebPkgInstallList(template)
		// Prepare local cache repository
		if err := imageOs.initDebLocalRepoWithinInstallRoot(installRoot); err != nil {
			return fmt.Errorf("failed to initialize local repository within install root: %w", err)
		}
		defer func() {
			if deinitErr := imageOs.deInitDebLocalRepoWithinInstallRoot(installRoot); deinitErr != nil {
				if err == nil {
					err = fmt.Errorf("failed to de-initialize local repository within install root: %w", deinitErr)
				} else {
					err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, deinitErr)
				}
			}
		}()
		// Packages whose postinst keys off `uname -r` (e.g. DKMS) must see the
		// target kernel, not the build host's.
		removeUnameWrapper, unameErr := installTargetUnameWrapper(installRoot)
		if unameErr != nil {
			return fmt.Errorf("failed to set up the uname wrapper: %w", unameErr)
		}
		defer func() {
			if rmErr := removeUnameWrapper(); rmErr != nil {
				if err == nil {
					err = rmErr
				} else {
					err = fmt.Errorf("operation failed: %w, cleanup errors: %v", err, rmErr)
				}
			}
		}()
		imagePkgNum := len(imagePkgOrderedList)
		// Force to use the local cache repository
		var repoSrcList []string = []string{"/etc/apt/sources.list.d/local.list"}
		var efiVariableAccessPkg = []string{"systemd-boot", "dracut-core"}

		var initramfsBinaries = []string{"/usr/bin/dracut", "/usr/sbin/mkinitramfs", "/usr/sbin/update-initramfs"}
		backupPaths, divertedPaths := prepareInitramfsBinariesForDebInstall(installRoot, initramfsBinaries)

		defer func() {
			restoreInitramfsBinariesAfterDebInstall(installRoot, backupPaths, divertedPaths)
		}()

		for i, pkg := range imagePkgOrderedList {
			log.Infof("Installing package %d/%d: %s", i+1, imagePkgNum, pkg)
			if slice.Contains(efiVariableAccessPkg, pkg) {
				// systemd-boot and dracut-core are special cases that may fail post-install in chroot.
				// Skip post-install scripts using DPkg::Pre-Install-Pkgs and handle expected errors gracefully.
				installCmd := fmt.Sprintf("apt-get install -y --no-install-recommends -o DPkg::Pre-Install-Pkgs::=/bin/true -o DPkg::Post-Invoke::=/bin/true %s", pkg)

				if len(repoSrcList) > 0 {
					for _, repoSrc := range repoSrcList {
						installCmd += fmt.Sprintf(" -o Dir::Etc::sourcelist=%s", repoSrc)
					}
				}

				// Set environment variables to ensure non-interactive installation
				envVars := []string{
					"DEBIAN_FRONTEND=noninteractive",
					"DEBCONF_NONINTERACTIVE_SEEN=true",
					"DEBCONF_NOWARNINGS=yes",
				}

				output, err := shell.ExecCmdWithStream(installCmd, true, installRoot, envVars)
				// Always log the full output for debugging
				log.Infof("apt-get install output for %s:\n%s", pkg, output)
				if err != nil {
					// For EFI-aware packages, these errors are expected in chroot environments
					if strings.Contains(output, "LoaderSystemToken") ||
						strings.Contains(output, "EFI Boot variable") ||
						strings.Contains(output, "No such file or directory") {
						log.Debugf("Expected chroot error for %s: EFI variables cannot be accessed in chroot environment. Package files are installed correctly.", pkg)
					} else {
						log.Errorf("Error during package install: %s: %v", pkg, err)
						log.Errorf("Full apt-get output:\n%s", output)
					}
				}
			} else {
				if err := imageOs.chrootEnv.AptInstallPackage(pkg, installRoot, repoSrcList); err != nil {
					return fmt.Errorf("failed to install package %s: %w", pkg, err)
				}

				// After apparmor is installed, create a wrapper to prevent postinst failures in chroot
				pkgNameOnly := strings.Split(pkg, "_")[0]
				if pkgNameOnly == "apparmor" {
					// Create a wrapper script for apparmor_parser that always succeeds
					apparmorOrigPath := filepath.Join(installRoot, "usr/sbin/apparmor_parser")
					apparmorRealPath := filepath.Join(installRoot, "usr/sbin/apparmor_parser.real")

					// Check if apparmor_parser exists
					if _, err := os.Stat(apparmorOrigPath); err == nil {
						// Rename the real apparmor_parser
						if err := os.Rename(apparmorOrigPath, apparmorRealPath); err != nil {
							log.Warnf("Failed to rename apparmor_parser: %v", err)
						} else {
							// Create a wrapper that calls the real parser but always returns success
							wrapperScript := `#!/bin/bash
# Wrapper for apparmor_parser in chroot environment
# Calls the real parser but ignores errors since AppArmor kernel interface is not available
/usr/sbin/apparmor_parser.real "$@" 2>&1 | grep -v "Cache read/write disabled" | grep -v "Kernel needs AppArmor" | grep -v "interface file missing" || true
exit 0
`
							if err := os.WriteFile(apparmorOrigPath, []byte(wrapperScript), 0755); err != nil {
								log.Warnf("Failed to create apparmor_parser wrapper: %v", err)
							} else {
								log.Debugf("Created apparmor_parser wrapper at %s", apparmorOrigPath)
							}
						}
					} else {
						log.Warnf("apparmor_parser not found at %s", apparmorOrigPath)
					}
				}
			}

		}
		// Restore original apparmor_parser after all packages are installed
		apparmorRealPath := filepath.Join(installRoot, "usr/sbin/apparmor_parser.real")
		if _, statErr := os.Stat(apparmorRealPath); statErr == nil {
			apparmorOrigPath := filepath.Join(installRoot, "usr/sbin/apparmor_parser")
			// Remove the wrapper
			if err := os.Remove(apparmorOrigPath); err != nil {
				log.Warnf("Failed to remove apparmor_parser wrapper: %v", err)
			}
			// Restore the original
			if err := os.Rename(apparmorRealPath, apparmorOrigPath); err != nil {
				log.Warnf("Failed to restore original apparmor_parser: %v", err)
			} else {
				log.Debugf("Restored original apparmor_parser after package installation")
			}
		}
	} else {
		return fmt.Errorf("unsupported package type: %s", pkgType)
	}
	return nil
}

func prepareInitramfsBinariesForDebInstall(installRoot string, initramfsBinaries []string) (map[string]string, map[string]string) {
	backupPaths := make(map[string]string)
	divertedPaths := make(map[string]string)
	dummyContent := "#!/bin/sh\necho \"Initramfs generation temporarily disabled during package installation\"\nexit 0\n"

	for _, binary := range initramfsBinaries {
		binaryPath := filepath.Join(installRoot, binary)
		divertPath := binary + ".oic-diverted"

		divertCmd := fmt.Sprintf("dpkg-divert --local --divert %s --add %s", divertPath, binary)
		if _, err := shell.ExecCmd(divertCmd, true, installRoot, nil); err == nil {
			if err := file.Write(dummyContent, binaryPath); err != nil {
				log.Warnf("Failed to write dummy binary %s: %v", binary, err)
				removeCmd := fmt.Sprintf("dpkg-divert --rename --divert %s --remove %s", divertPath, binary)
				if _, removeErr := shell.ExecCmd(removeCmd, true, installRoot, nil); removeErr != nil {
					log.Debugf("Failed to remove diversion for %s: %v", binary, removeErr)
				}
				continue
			}
			if _, err := shell.ExecCmd("chmod +x "+binaryPath, true, shell.HostPath, nil); err != nil {
				log.Debugf("Failed to chmod +x %s: %v", binaryPath, err)
			}
			divertedPaths[binary] = divertPath
			log.Debugf("Temporarily replaced %s with dummy binary", binary)
			continue
		}

		log.Debugf("Failed to add diversion for %s, falling back to direct replacement if present", binary)

		if _, err := os.Stat(binaryPath); err == nil {
			backupPath := binaryPath + ".backup"
			if err := file.CopyFile(binaryPath, backupPath, "", false); err != nil {
				log.Debugf("Failed to backup %s before replacement: %v", binaryPath, err)
				continue
			}
			backupPaths[binaryPath] = backupPath
			if err := file.Write(dummyContent, binaryPath); err != nil {
				log.Debugf("Failed to replace %s with dummy binary: %v", binaryPath, err)
				continue
			}
			if _, err := shell.ExecCmd("chmod +x "+binaryPath, true, shell.HostPath, nil); err != nil {
				log.Debugf("Failed to chmod +x %s: %v", binaryPath, err)
			}
			log.Debugf("Temporarily replaced %s with dummy binary", binary)
		}
	}

	return backupPaths, divertedPaths
}

func restoreInitramfsBinariesAfterDebInstall(installRoot string, backupPaths map[string]string, divertedPaths map[string]string) {
	for originalPath, backupPath := range backupPaths {
		if _, err := os.Stat(backupPath); err == nil {
			if err := file.CopyFile(backupPath, originalPath, "", false); err == nil {
				if _, err := shell.ExecCmd("rm -f "+backupPath, true, shell.HostPath, nil); err != nil {
					log.Debugf("Failed to remove backup file %s: %v", backupPath, err)
				}
				log.Debugf("Restored original binary: %s", originalPath)
			}
		}
	}

	for binary, divertPath := range divertedPaths {
		if _, err := shell.ExecCmd("rm -f "+binary, true, installRoot, nil); err != nil {
			log.Debugf("Failed to remove dummy binary %s: %v", binary, err)
		}
		removeCmd := fmt.Sprintf("dpkg-divert --rename --divert %s --remove %s", divertPath, binary)
		if _, err := shell.ExecCmd(removeCmd, true, installRoot, nil); err != nil {
			log.Warnf("Failed to restore diverted binary %s: %v", binary, err)
		} else {
			log.Debugf("Restored diverted binary: %s", binary)
		}
	}
}

func updateInitrdConfig(installRoot string, template *config.ImageTemplate) error {
	return updateRootfsConfig(installRoot, template)
}

func updateRootfsConfig(installRoot string, template *config.ImageTemplate) error {
	if err := updateImageHostname(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image hostname: %w", err)
	}
	if err := addImageAdditionalFiles(installRoot, template); err != nil {
		return fmt.Errorf("failed to add additional files to image: %w", err)
	}
	if err := configureFirstBootLastPartitionAutoExpand(installRoot, template); err != nil {
		return fmt.Errorf("failed to configure first-boot partition auto-expand: %w", err)
	}
	if err := updateImageUsrGroup(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image user/group: %w", err)
	}
	if err := updateImageNetwork(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image network: %w", err)
	}
	if err := addImageIDFile(installRoot, template); err != nil {
		return fmt.Errorf("failed to add image ID file: %w", err)
	}
	if err := createResolvConfSymlink(installRoot, template); err != nil {
		return fmt.Errorf("failed to create resolv.conf: %w", err)
	}
	if err := applyProvisioningConfig(installRoot, template); err != nil {
		return err
	}
	if err := addImageConfigs(installRoot, template); err != nil {
		return fmt.Errorf("failed to execute customized configurations to image: %w", err)
	}
	// A rootfs or initrd build has no bootloader, so it rejects post-bootloader commands up front
	// (checkNoPostBootloaderStage); this only writes the deployment-site proxy.
	return postBootloaderImageConfig(installRoot, template)
}

func updateImageConfig(installRoot string, diskPathIdMap map[string]string, template *config.ImageTemplate) error {
	if err := updateImageHostname(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image hostname: %w", err)
	}
	if err := addImageAdditionalFiles(installRoot, template); err != nil {
		return fmt.Errorf("failed to add additional files to image: %w", err)
	}
	if err := configureFirstBootLastPartitionAutoExpand(installRoot, template); err != nil {
		return fmt.Errorf("failed to configure first-boot partition auto-expand: %w", err)
	}
	if err := updateImageUsrGroup(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image user/group: %w", err)
	}
	if err := updateImageNetwork(installRoot, template); err != nil {
		return fmt.Errorf("failed to update image network: %w", err)
	}
	if err := addImageIDFile(installRoot, template); err != nil {
		return fmt.Errorf("failed to add image ID file: %w", err)
	}
	if err := updateImageFstab(installRoot, diskPathIdMap, template); err != nil {
		return fmt.Errorf("failed to update image fstab: %w", err)
	}
	if err := createResolvConfSymlink(installRoot, template); err != nil {
		return fmt.Errorf("failed to create resolv.conf: %w", err)
	}
	if err := applyProvisioningConfig(installRoot, template); err != nil {
		return err
	}
	if err := addImageConfigs(installRoot, template); err != nil {
		return fmt.Errorf("failed to execute customized configurations to image: %w", err)
	}
	// The deployment-site proxy is written by postBootloaderImageConfig, after the
	// bootloader is installed and the stage: post-bootloader commands have run.
	return nil
}

func (imageOs *ImageOs) getImageVersionInfo(installRoot string, template *config.ImageTemplate) (string, error) {
	var versionInfo string
	log.Infof("Getting image version info for: %s", template.GetImageName())

	switch template.Target.OS {
	case "azure-linux", "edge-microvisor-toolkit":
		imageVersionFilePath := filepath.Join(installRoot, "etc", "os-release")
		if _, err := os.Stat(imageVersionFilePath); os.IsNotExist(err) {
			log.Errorf("os-release file does not exist: %s", imageVersionFilePath)
			return "", fmt.Errorf("os-release file does not exist: %s", imageVersionFilePath)
		}
		content, err := file.Read(imageVersionFilePath)
		if err != nil {
			log.Errorf("Failed to read image version file %s: %v", imageVersionFilePath, err)
			return "", fmt.Errorf("failed to read image version file %s: %w", imageVersionFilePath, err)
		}
		// Parse the content to extract version information
		lines := strings.Split(content, "\n")
		for _, line := range lines {
			if strings.HasPrefix(line, "VERSION=") {
				// Remove prefix, quotes and trim whitespace
				value := strings.TrimPrefix(line, "VERSION=")
				versionInfo = strings.TrimSpace(strings.Trim(value, "\""))
				break
			}
		}
		if versionInfo == "" {
			log.Debugf("Version info not found in %s", imageVersionFilePath)
		}
	default:
		versionInfo = imageOs.chrootEnv.GetTargetOsReleaseVersion()
	}

	log.Infof("Extracted version info: %s", versionInfo)

	return versionInfo, nil
}

func (imageOs *ImageOs) postImageOsInstall(installRoot string, template *config.ImageTemplate) (string, error) {
	versionInfo, err := imageOs.getImageVersionInfo(installRoot, template)
	if err != nil {
		return versionInfo, fmt.Errorf("failed to get image version info: %w", err)
	}
	return versionInfo, nil
}

func updateImageHostname(installRoot string, template *config.ImageTemplate) error {
	hostname := template.SystemConfig.HostName
	if hostname != "" {
		log.Infof("Configuring Hostname...")
		hostnameFilePath := filepath.Join(installRoot, "etc", "hostname")
		if err := file.Write(hostname+"\n", hostnameFilePath); err != nil {
			return fmt.Errorf("failed to write hostname to %s: %w", hostnameFilePath, err)
		}
		if _, err := shell.ExecCmd("chmod 0644 "+hostnameFilePath, true, shell.HostPath, nil); err != nil {
			log.Errorf("Failed to set permissions for hostname file %s: %v", hostnameFilePath, err)
			return fmt.Errorf("failed to set permissions for hostname file %s: %w", hostnameFilePath, err)
		}
	}
	return nil
}

// applyProvisioningConfig writes the deployed-system cloud-init, provisioning
// unit, and APT policy settings. It runs after additionalFiles (which carry
// the scripts and cloud-init seed) and before configurations[].cmd, so
// template commands can still adjust the result.
func applyProvisioningConfig(installRoot string, template *config.ImageTemplate) error {
	sc := template.SystemConfig
	if err := imageprovision.ConfigureCloudInit(installRoot, sc.CloudInit, sc.HostName); err != nil {
		return fmt.Errorf("failed to configure cloud-init: %w", err)
	}
	scripts := template.SortedProvisioningScripts()
	beforeLogin := sc.Provisioning.RunsBeforeLogin()
	if err := imageprovision.ConfigureProvisioningScripts(installRoot, scripts, beforeLogin); err != nil {
		return fmt.Errorf("failed to configure provisioning scripts: %w", err)
	}
	if err := imageprovision.WriteAptPolicy(installRoot, template); err != nil {
		return fmt.Errorf("failed to configure apt upgrade policy: %w", err)
	}
	return nil
}

func updateImageUsrGroup(installRoot string, template *config.ImageTemplate) error {
	log.Infof("Configuring User...")
	if err := createUser(installRoot, template); err != nil {
		return fmt.Errorf("failed to configuring User: %w", err)
	}
	return nil
}

func updateImageNetwork(installRoot string, template *config.ImageTemplate) error {
	if err := imagenetwork.WriteNetworkConfig(installRoot, &template.SystemConfig.Network); err != nil {
		return fmt.Errorf("failed to write declarative network config: %w", err)
	}

	// Only enable systemd-networkd when the template explicitly opts into it
	// as the network backend. Leaving Backend unset means the template did
	// not ask ICT to manage networking at all, and the netplan backend
	// manages its own renderer — in both cases systemd-networkd must not be
	// unconditionally enabled, since the unit ships as part of the base
	// systemd package and is almost always present. Enabling it regardless
	// of backend makes it fight NetworkManager (or networkd's own default
	// renderer) for the same interfaces, producing a DHCP lease on one or
	// both managers with broken or duplicate routing and no real
	// connectivity, even though the interface still shows "connected".
	if template.SystemConfig.Network.Backend != "systemd-networkd" {
		return nil
	}

	unitFilePath := filepath.Join(installRoot, "lib", "systemd", "system", "systemd-networkd.service")
	if _, err := os.Stat(unitFilePath); os.IsNotExist(err) {
		log.Warnf("systemd-networkd is not installed in %s, skipping enable", installRoot)
		return nil
	}
	cmd := "systemctl enable --root=\"" + installRoot + "\" systemd-networkd"
	if _, err := shell.ExecCmd(cmd, true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to enable systemd-networkd: %w", err)
	}
	return nil
}

func addImageIDFile(installRoot string, template *config.ImageTemplate) error {
	log.Infof("Adding image ID file for image: %s", template.GetImageName())
	imageIDFilePath := filepath.Join(installRoot, "etc", "image-id")
	// Get the current time in UTC and in format "YYYYMMDDHHMMSS"
	imageBuildDate := time.Now().UTC().Format("20060102150405")
	imageIDContent := fmt.Sprintf("IMAGE_BUILD_DATE=%s\nIMAGE_UUID=%s\n", imageBuildDate, uuid.New().String())
	if err := file.Write(imageIDContent, imageIDFilePath); err != nil {
		log.Errorf("Failed to write file %s: %v", imageIDFilePath, err)
		return fmt.Errorf("failed to write file %s: %w", imageIDFilePath, err)
	}
	if _, err := shell.ExecCmd("chmod 0444 "+imageIDFilePath, true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to set permissions for image ID file %s: %v", imageIDFilePath, err)
		return fmt.Errorf("failed to set permissions for image ID file %s: %w", imageIDFilePath, err)
	}
	return nil
}

func addImageAdditionalFiles(installRoot string, template *config.ImageTemplate) error {
	log.Infof("Adding additional files to image: %s", template.GetImageName())
	additionalFiles := template.GetAdditionalFileInfo()
	if len(additionalFiles) == 0 {
		log.Debug("No additional files to add to the image")
		return nil
	}

	for _, fileInfo := range additionalFiles {
		srcFile, err := resolveAdditionalFileLocalPath(fileInfo.Local, template.PathList)
		if err != nil {
			return fmt.Errorf("failed to resolve additional file %s: %w", fileInfo.Local, err)
		}
		dstFile := filepath.Join(installRoot, fileInfo.Final)
		if err := file.CopyFile(srcFile, dstFile, "-p", true); err != nil {
			log.Errorf("Failed to copy additional file %s to image: %v", srcFile, err)
			return fmt.Errorf("failed to copy additional file %s to image: %w", srcFile, err)
		}
		log.Debugf("Successfully added additional file: %s", dstFile)
	}
	return nil
}

func configureFirstBootLastPartitionAutoExpand(installRoot string, template *config.ImageTemplate) error {
	if template == nil {
		return nil
	}

	disk := template.GetDiskConfig()
	if !disk.ExtendLastPartitionToFillDisk {
		return nil
	}

	if template.Target.ImageType != "raw" {
		log.Infof("Skipping first-boot partition auto-expand configuration: imageType=%s", template.Target.ImageType)
		return nil
	}

	configDir, err := config.ConfigDir()
	if err != nil {
		return fmt.Errorf("failed to get config dir: %w", err)
	}
	assetDir := filepath.Join(configDir, "osv", "common", "imageconfigs", "firstboot")

	scriptSrc := filepath.Join(assetDir, "ict-auto-expand-last-partition.sh")
	serviceSrc := filepath.Join(assetDir, "ict-auto-expand-last-partition.service")
	if _, err := os.Stat(scriptSrc); err != nil {
		return fmt.Errorf("first-boot auto-expand script asset is missing: %w", err)
	}
	if _, err := os.Stat(serviceSrc); err != nil {
		return fmt.Errorf("first-boot auto-expand service asset is missing: %w", err)
	}

	scriptDst := filepath.Join(installRoot, "usr", "local", "sbin", "ict-auto-expand-last-partition.sh")
	serviceDst := filepath.Join(installRoot, "etc", "systemd", "system", "ict-auto-expand-last-partition.service")
	if err := file.CopyFile(scriptSrc, scriptDst, "-p", true); err != nil {
		return fmt.Errorf("failed to copy first-boot partition auto-expand script: %w", err)
	}
	if err := file.CopyFile(serviceSrc, serviceDst, "-p", true); err != nil {
		return fmt.Errorf("failed to copy first-boot partition auto-expand service: %w", err)
	}

	serviceName := "ict-auto-expand-last-partition.service"
	if _, err := shell.ExecCmd("chmod 0755 "+scriptDst, true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to set permissions for first-boot partition auto-expand script: %w", err)
	}

	enableCmd := "systemctl enable --root=\"" + installRoot + "\" " + serviceName
	if _, err := shell.ExecCmd(enableCmd, true, shell.HostPath, nil); err != nil {
		return fmt.Errorf("failed to enable first-boot partition auto-expand service: %w", err)
	}

	return nil
}

func resolveAdditionalFileLocalPath(localPath string, templatePaths []string) (string, error) {
	if localPath == "" || filepath.IsAbs(localPath) {
		return localPath, nil
	}

	for _, templatePath := range templatePaths {
		candidatePath := filepath.Join(filepath.Dir(templatePath), localPath)
		if _, err := os.Stat(candidatePath); err == nil {
			return candidatePath, nil
		}
	}

	return "", fmt.Errorf("relative path not found in template search paths")
}

// addImageConfigs runs the configurations[] commands of the default stage: with the
// system configuration, before the bootloader and initramfs are built.
func addImageConfigs(installRoot string, template *config.ImageTemplate) error {
	return runImageConfigs(installRoot, template, config.ConfigurationStageDefault)
}

// checkNoPostBootloaderStage rejects stage: post-bootloader in a build that installs no
// bootloader (rootfs, initrd). The stage exists for commands that read the bootloader and
// initramfs, which these builds never create, so running the command anyway would fail
// in a way that points away from the cause.
func checkNoPostBootloaderStage(template *config.ImageTemplate, buildKind string) error {
	for _, configInfo := range template.GetConfigurationInfo() {
		if configInfo.Stage == config.ConfigurationStagePostBootloader {
			return fmt.Errorf("configurations stage %q is not supported in a %s build: it installs no bootloader (command: %s)",
				config.ConfigurationStagePostBootloader, buildKind, configInfo.Cmd)
		}
	}
	return nil
}

// postBootloaderImageConfig runs the configurations[] commands marked stage: post-bootloader, which
// need the bootloader and initramfs to exist, then writes the deployment-site proxy.
// The proxy is written last of all: it must not apply to the build-time commands,
// which run with the build host's network.
func postBootloaderImageConfig(installRoot string, template *config.ImageTemplate) error {
	if err := runImageConfigs(installRoot, template, config.ConfigurationStagePostBootloader); err != nil {
		return fmt.Errorf("failed to execute post-bootloader configurations: %w", err)
	}
	if err := imageprovision.WriteProxyConfig(installRoot, template.SystemConfig.Proxy); err != nil {
		return fmt.Errorf("failed to configure proxy: %w", err)
	}
	return nil
}

// runImageConfigs runs, in template order, the configurations[] commands of one stage.
func runImageConfigs(installRoot string, template *config.ImageTemplate, stage string) error {
	customConfigs := template.GetConfigurationInfo()
	if len(customConfigs) == 0 {
		log.Debug("No custom configurations to add to the image")
		return nil
	}

	for _, configInfo := range customConfigs {
		switch configInfo.Stage {
		case config.ConfigurationStageDefault, config.ConfigurationStagePostBootloader:
		default:
			// The schema rejects this when a template is loaded; a template built another way
			// must not have a command silently skipped.
			return fmt.Errorf("unknown configurations stage %q for command %s", configInfo.Stage, configInfo.Cmd)
		}
		if configInfo.Stage != stage {
			continue
		}
		if stage == config.ConfigurationStagePostBootloader {
			log.Infof("Running post-bootloader configuration command...")
		}
		// TrimSpace to match overlay/configure.go's RunOverlayConfigurations:
		// YAML block scalars (cmd: |) carry a trailing newline that would
		// otherwise make create-mode and overlay-mode wrap the same template
		// differently.
		cmdStr := strings.TrimSpace(configInfo.Cmd)
		if cmdStr == "" {
			continue
		}
		// Use chroot to execute commands in the image context with proper shell.
		// Both installRoot and cmdStr are single-quoted (shell.QuoteArg), not
		// strconv.Quote/double-quoted: double quotes still let bash expand
		// $(...), backticks and $var inside the script, which both runs those
		// prematurely while building this command line and can corrupt/unbalance
		// the quoting of a multi-line script; single-quoting installRoot also
		// guards against whitespace/metacharacters in the path itself.
		chrootCmd := fmt.Sprintf("chroot %s /bin/bash -c %s", shell.QuoteArg(installRoot), shell.QuoteArg(cmdStr))
		// Keep the command's output and attach it to the error. ExecCmd's error is
		// only the exit status ("exit status 4"), which alone cannot distinguish a
		// DNS failure from a proxy failure from a 404. Discarding it here left
		// operators with nothing to go on. Mirrors overlay's RunOverlayConfigurations.
		if configInfo.Name != "" {
			log.Infof("Running configuration %q", configInfo.Name)
		}
		out, err := shell.ExecCmd(chrootCmd, true, shell.HostPath, nil)
		if err != nil {
			label := "custom configuration cmd " + configInfo.Cmd
			if configInfo.Name != "" {
				label = fmt.Sprintf("configuration %q (%s)", configInfo.Name, configInfo.Cmd)
			}
			log.Errorf("Failed to execute %s: %v%s", label, err, shell.FormatCommandOutput(out))
			return fmt.Errorf("failed to execute %s: %w%s", label, err, shell.FormatCommandOutput(out))
		}
		// DEBUG, not INFO: a command can print secrets, and a successful one's
		// output is only wanted when asked for.
		if strings.TrimSpace(out) != "" {
			log.Debugf("Configuration cmd output for %s:%s", configInfo.Cmd, shell.FormatCommandOutput(out))
		}
		log.Debugf("Successfully executed custom configuration cmd: %s", configInfo.Cmd)
	}

	return nil
}

func updateImageFstab(installRoot string, diskPathIdMap map[string]string, template *config.ImageTemplate) error {
	log.Infof("Updating fstab for image: %s", template.GetImageName())
	fstabFullPath := filepath.Join(installRoot, "etc", "fstab")
	// Iterate in template order so the generated fstab is deterministic.
	for _, partition := range template.GetDiskConfig().Partitions {
		diskPath, ok := diskPathIdMap[partition.ID]
		if !ok {
			continue
		}
		mountPoint := strings.TrimSpace(partition.MountPoint)
		if !isSwapFsType(partition.FsType) && (mountPoint == "" || mountPoint == "none") {
			// An unmounted data/application partition needs no fstab entry;
			// writing one with an empty mount point would corrupt fstab.
			log.Debugf("Partition %s has no mount point, skipping fstab entry", partition.ID)
			continue
		}
		partUUID, err := imagedisc.GetPartUUID(diskPath)
		if err != nil {
			return fmt.Errorf("failed to get partition UUID for %s: %w", diskPath, err)
		}
		mountId := fmt.Sprintf("PARTUUID=%s", partUUID)
		// FDE-encrypted non-root partitions become LUKS containers, so
		// their raw PARTUUID no longer resolves to a mountable filesystem.
		// They are unlocked via /etc/crypttab into /dev/mapper/<id> at
		// boot, so mount that mapper instead. The root volume is wired
		// separately through the kernel command line.
		if template.IsFDEEnabled() && template.IsFDEPartition(partition.ID) && mountPoint != "/" {
			mountId = filepath.Join("/dev/mapper", partition.ID)
		}
		newEntry := fstabEntry(mountId, mountPoint, partition)
		log.Debugf("Adding fstab entry: %s", newEntry)
		if err := file.Append(newEntry, fstabFullPath); err != nil {
			log.Errorf("Failed to append fstab entry for %s: %v", mountPoint, err)
			return fmt.Errorf("failed to append fstab entry for %s: %w", mountPoint, err)
		}
	}
	return nil
}

// fstabEntry formats one fstab line for a partition.
func fstabEntry(mountId, mountPoint string, partition config.PartitionInfo) string {
	fsType := partition.FsType
	if fsType == "fat16" || fsType == "fat32" {
		fsType = "vfat"
	}
	options := "defaults"
	if partition.MountOptions != "" {
		options = partition.MountOptions
	}
	pass := "2"
	if mountPoint == "/" {
		pass = "1"
	}
	if isSwapFsType(fsType) {
		fsType, options, pass = "swap", "sw", "0"
		if mountPoint == "" {
			mountPoint = "none"
		}
	}
	return fmt.Sprintf("%v %v %v %v %v %v\n", mountId, mountPoint, fsType, options, "0", pass)
}

func createResolvConfSymlink(installRoot string, template *config.ImageTemplate) error {
	log.Infof("Creating resolv.conf for image: %s", template.GetImageName())
	resolveConfPath := "/etc/resolv.conf"
	resolveConfFullPath := filepath.Join(installRoot, resolveConfPath)
	if _, err := os.Stat(resolveConfFullPath); os.IsNotExist(err) {
		stubResolveConfPath := "/run/systemd/resolve/stub-resolv.conf"
		cmdStr := fmt.Sprintf("ln -sf %s %s", stubResolveConfPath, resolveConfPath)
		if _, err := shell.ExecCmd(cmdStr, true, installRoot, nil); err != nil {
			log.Errorf("Failed to create symlink for resolv.conf: %v", err)
			return fmt.Errorf("failed to create symlink for resolv.conf: %w", err)
		}
		log.Debugf("Created symlink for resolv.conf to %s", stubResolveConfPath)
	} else {
		log.Debug("resolv.conf already exists, skipping creation")
	}
	return nil
}

func buildImageUKI(installRoot string, template *config.ImageTemplate) error {
	bootloaderConfig := template.GetBootloaderConfig()
	if bootloaderConfig.Provider == "systemd-boot" {
		// 1. Update initramfs
		kernelVersion, err := getKernelVersion(installRoot)
		if err != nil {
			return fmt.Errorf("failed to get kernel version: %w", err)
		}

		log.Debugf("Kernel version:%s", kernelVersion)

		if err := updateInitramfs(installRoot, kernelVersion, template); err != nil {
			return fmt.Errorf("failed to update initramfs: %w", err)
		}

		log.Debug("Initramfs updated successfully")

		// 2. Build UKI with ukify
		kernelPath := filepath.Join("/boot", "vmlinuz-"+kernelVersion)
		initrdPath := fmt.Sprintf("/boot/initramfs-%s.img", kernelVersion)

		espRoot := installRoot
		espDir, err := prepareESPDir(espRoot)
		if err != nil {
			return fmt.Errorf("failed to prepare ESP directory: %w", err)
		}
		log.Debugf("Succesfully Creating EspPath:", espDir)

		outputPath := filepath.Join(espDir, "EFI", "Linux", "linux.efi")
		log.Debugf("UKI Path:", outputPath)

		cmdlineFile := filepath.Join("/boot", "cmdline.conf")

		// do checks for file paths
		if _, err := os.Stat(installRoot); err == nil {
			log.Infof("Install Root Exists at %s", installRoot)
		} else {
			log.Warnf("Install Root does not exist at %s", installRoot)
		}

		if _, err := os.Stat(filepath.Join(installRoot, kernelPath)); err == nil {
			log.Infof("kernelPath  Exists at %s", kernelPath)
		} else {
			log.Warnf("kernelPath does not exist at %s", kernelPath)
		}

		if _, err := os.Stat(filepath.Join(installRoot, initrdPath)); err == nil {
			log.Infof("initrdPath  Exists at %s", initrdPath)
		} else {
			log.Warnf("initrdPath does not exist at %s", initrdPath)
		}

		if _, err := os.Stat(filepath.Join(installRoot, cmdlineFile)); err == nil {
			log.Infof("cmdlineFile  Exists at %s", cmdlineFile)
		} else {
			log.Warnf("cmdlineFile does not exist at %s", cmdlineFile)
		}

		if _, err := os.Stat(filepath.Join(installRoot, outputPath)); err == nil {
			log.Infof("outputPath  Exists at %s", outputPath)
		} else {
			log.Warnf("outputPath does not exist at %s", outputPath)
		}

		if err := buildUKI(installRoot, kernelPath, initrdPath, cmdlineFile, outputPath, template); err != nil {
			return fmt.Errorf("failed to build UKI: %w", err)
		}
		log.Debugf("UKI created successfully on:", outputPath)
		log.Infof("Target architecture is %v ", template.Target.Arch)

		srcBootloader := ""
		dstBootloader := ""

		switch template.Target.Arch {
		case "x86_64":
			log.Infof("Target architecture is x86_64, proceeding with bootloader copy")
			// 3. Copy systemd-bootx64.efi to ESP/EFI/BOOT/BOOTX64.EFI
			srcBootloader = filepath.Join("usr", "lib", "systemd", "boot", "efi", "systemd-bootx64.efi")
			dstBootloader = filepath.Join(espDir, "EFI", "BOOT", "BOOTX64.EFI")
		case "aarch64":
			log.Infof("Target architecture is ARM64, proceeding with bootloader copy")
			// 3. Copy systemd-bootx64.efi to ESP/EFI/BOOT/BOOT64.EFI
			srcBootloader = filepath.Join("usr", "lib", "systemd", "boot", "efi", "systemd-bootaa64.efi")
			dstBootloader = filepath.Join(espDir, "EFI", "BOOT", "BOOTAA64.EFI")
		default:
			log.Infof("Skipping bootloader copy for architecture: %s", template.Target.Arch)
			return nil
		}
		if err := copyBootloader(installRoot, srcBootloader, dstBootloader); err != nil {
			signedSrc := srcBootloader + ".signed"
			log.Warnf("Primary bootloader copy failed (%v). Retrying with signed EFI: %s", err, signedSrc)

			if err2 := copyBootloader(installRoot, signedSrc, dstBootloader); err2 != nil {
				return fmt.Errorf("failed to copy bootloader (unsigned: %s -> %s): %w; and signed attempt (signed: %s -> %s) failed: %v", srcBootloader, dstBootloader, err, signedSrc, dstBootloader, err2)
			}
		}
		log.Debugf("BuildImage UKI: Bootloader copied successfully to %s, from %s:", dstBootloader, srcBootloader)
	} else {
		log.Infof("Skipping UKI build for image: %s, bootloader provider is not systemd-boot", template.GetImageName())
	}

	return nil
}

// Helper to get the current kernel version from the rootfs
func getKernelVersion(installRoot string) (string, error) {
	kernelDir := filepath.Join(installRoot, "boot")
	fileList, err := file.GetFileList(kernelDir)
	if err != nil {
		log.Errorf("Failed to list kernel directory %s: %v", kernelDir, err)
		return "", fmt.Errorf("failed to list kernel directory %s: %w", kernelDir, err)
	}
	for _, f := range fileList {
		if strings.HasPrefix(f, "vmlinuz-") {
			return strings.TrimPrefix(f, "vmlinuz-"), nil
		}
	}
	log.Errorf("Kernel image not found in %s", kernelDir)
	return "", fmt.Errorf("kernel image not found in %s", kernelDir)
}

// Helper to update initramfs for the given kernel version
func updateInitramfs(installRoot, kernelVersion string, template *config.ImageTemplate) error {
	// Other distributions use initramfs- prefix
	initrdPath := fmt.Sprintf("/boot/initramfs-%s.img", kernelVersion)

	// Build dracut command with all required options
	var cmdParts []string
	cmdParts = append(cmdParts, "dracut")
	cmdParts = append(cmdParts, "--force")
	cmdParts = append(cmdParts, "--no-hostonly")
	cmdParts = append(cmdParts, "--verbose")

	// Add systemd-veritysetup module if immutability is enabled
	if template.IsImmutabilityEnabled() {
		cmdParts = append(cmdParts, "--add", "systemd-veritysetup")
		cmdParts = append(cmdParts, "--add", "dm")
		cmdParts = append(cmdParts, "--add", "crypt")
	} else if template.IsFDEEnabled() {
		// FDE needs the crypt/dm modules so the initramfs can unlock LUKS at boot.
		cmdParts = append(cmdParts, "--add", "dm")
		cmdParts = append(cmdParts, "--add", "crypt")
	}

	// For automatic (keyfile) unlock, embed crypttab and the shared keyfile into
	// the initramfs so it can unlock the root volume without a prompt. dracut
	// runs in-chroot, so these paths are relative to the image root.
	if template.IsFDEAutoUnlock() {
		cmdParts = append(cmdParts, "--install", "/etc/crypttab")
		cmdParts = append(cmdParts, "--install", fdeKeyfilePath)
	}

	// Add cut utility for EMT images only
	if template.Target.OS == "edge-microvisor-toolkit" {
		log.Debugf("Adding /usr/bin/cut to initramfs for EMT image")
		cmdParts = append(cmdParts, "--install", "/usr/bin/cut")
	} else {
		log.Debugf("Skipping /usr/bin/cut for non-EMT image (OS: %s)", template.Target.OS)
	}
	cmdParts = append(cmdParts, "--add", "systemd")

	// Always add USB drivers
	extraModules := strings.TrimSpace(template.SystemConfig.Kernel.EnableExtraModules)
	if extraModules != "" {
		cmdParts = append(cmdParts, fmt.Sprintf("--add-drivers '%s'", extraModules))
	}

	// Add kernel version and output path
	cmdParts = append(cmdParts, "--kver", kernelVersion)
	cmdParts = append(cmdParts, initrdPath)

	// Execute single dracut command
	cmd := strings.Join(cmdParts, " ")
	log.Debugf("\nInitramfs updated cmd string is: %s \n", cmd)
	_, err := shell.ExecCmd(cmd, true, installRoot, nil)
	if err != nil {
		if template.IsImmutabilityEnabled() {
			log.Errorf("Failed to update initramfs with veritysetup and USB drivers: %v", err)
			return fmt.Errorf("failed to update initramfs with veritysetup and USB drivers: %w", err)
		} else {
			log.Errorf("Failed to update initramfs with USB drivers: %v", err)
			return fmt.Errorf("failed to update initramfs with USB drivers: %w", err)
		}
	}

	if template.IsImmutabilityEnabled() {
		log.Debugf("Initramfs updated successfully with veritysetup and USB drivers")
	} else {
		log.Debugf("Initramfs updated successfully with USB drivers")
	}

	return nil
}

// Helper to determine the ESP directory (assumes /boot/efi)
func prepareESPDir(installRoot string) (string, error) {
	espDirs := []string{
		"/boot/efi",
		"/boot/efi/EFI/Linux",
		"/boot/efi/EFI/BOOT",
	}

	// remove previous bootloader
	cleanupDirs := []string{
		"/boot/efi/*",
	}

	// Remove all from efi directories
	for _, dir := range cleanupDirs {
		cmd := fmt.Sprintf("sh -c 'rm -rf %s'", dir)
		if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
			log.Errorf("Failed to clean up ESP directory %s: %v", dir, err)
			return "", fmt.Errorf("failed to clean up ESP directory %s: %w", dir, err)
		}
	}

	// Create required ESP directories
	for _, dir := range espDirs {
		cmd := fmt.Sprintf("mkdir -p %s", dir)
		if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
			log.Errorf("Failed to create ESP directory %s: %v", dir, err)
			return "", fmt.Errorf("failed to create ESP directory %s: %w", dir, err)
		}
	}

	// Return the ESP root directory
	return espDirs[0], nil
}

func extractRootHashPH(input string) string {
	parts := strings.Fields(input)
	for _, part := range parts {
		if strings.HasPrefix(part, "roothash=") {
			val := strings.TrimPrefix(part, "roothash=")
			val = strings.ReplaceAll(val, "-", " ")
			return val
		}
	}
	return ""
}

func replaceRootHashPH(input, newRootHash string) string {
	parts := strings.Fields(input)
	for i, part := range parts {
		if strings.HasPrefix(part, "roothash=") {
			parts[i] = "roothash=" + newRootHash
			break
		}
	}
	return strings.Join(parts, " ")
}

func prepareVeritySetup(partPair, installRoot string) error {
	// Extract the first part of partPair (before the space)
	parts := strings.Fields(partPair)
	if len(parts) < 1 {
		log.Errorf("Invalid partPair format: %s", partPair)
		return fmt.Errorf("invalid partPair: %s", partPair)
	}
	device := parts[0]

	// Remount the device as read-only
	remountCmd := fmt.Sprintf("mount -o remount,ro %s", device)
	log.Debugf("Remounting device as read-only: %s", remountCmd)
	if _, err := shell.ExecCmd(remountCmd, true, installRoot, nil); err != nil {
		log.Errorf("Failed to remount %s as read-only: %v", device, err)
		return fmt.Errorf("failed to remount %s as read-only: %w", device, err)
	}

	// Create and mount /tmp for ukify (Python tempfile needs this)
	tmpDir := filepath.Join(installRoot, "tmp")
	if _, err := shell.ExecCmd("mkdir -p "+tmpDir, true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to create /tmp directory: %v", err)
		return fmt.Errorf("failed to create /tmp directory: %w", err)
	}
	if _, err := shell.ExecCmd("mount -t tmpfs tmpfs /tmp", true, installRoot, nil); err != nil {
		log.Errorf("Failed to mount tmpfs on /tmp: %v", err)
		return fmt.Errorf("failed to mount tmpfs on /tmp: %w", err)
	}
	if _, err := shell.ExecCmd("chmod 1777 /tmp", true, installRoot, nil); err != nil {
		log.Errorf("Failed to chmod 1777 on /tmp: %v", err)
		return fmt.Errorf("failed to chmod 1777 on /tmp: %w", err)
	}

	// Create and mount /boot/efi/tmp for veritysetup
	veritytmpDir := filepath.Join(installRoot, "boot/efi/tmp")
	if _, err := shell.ExecCmd("mkdir -p "+veritytmpDir, true, shell.HostPath, nil); err != nil {
		log.Errorf("Failed to create /boot/efi/tmp directory: %v", err)
		return fmt.Errorf("failed to create /boot/efi/tmp directory: %w", err)
	}
	if _, err := shell.ExecCmd("mount -t tmpfs tmpfs /boot/efi/tmp", true, installRoot, nil); err != nil {
		log.Errorf("Failed to mount tmpfs on /boot/efi/tmp: %v", err)
		return fmt.Errorf("failed to mount tmpfs on /boot/efi/tmp: %w", err)
	}
	if _, err := shell.ExecCmd("chmod 1777 /boot/efi/tmp", true, installRoot, nil); err != nil {
		log.Errorf("Failed to chmod 1777 on /boot/efi/tmp: %v", err)
		return fmt.Errorf("failed to chmod 1777 on /boot/efi/tmp: %w", err)
	}
	return nil
}

func removeVerityTmp(installRoot string) {

	// Unmount and clean up /tmp
	tmpDir := filepath.Join(installRoot, "tmp")
	if _, err := shell.ExecCmd("umount /tmp", true, installRoot, nil); err != nil {
		log.Warnf("Failed to unmount tmpfs on /tmp: %v", err)
	}
	if _, err := shell.ExecCmd("rm -rf "+tmpDir, true, shell.HostPath, nil); err != nil {
		log.Warnf("Failed to remove tmp directory %s: %v", tmpDir, err)
	}

	// Unmount and clean up /boot/efi/tmp
	veritytmpDir := filepath.Join(installRoot, "boot/efi/tmp")
	if _, err := shell.ExecCmd("umount /boot/efi/tmp", true, installRoot, nil); err != nil {
		log.Warnf("Failed to unmount tmpfs on /boot/efi/tmp: %v", err)
	}

	if _, err := shell.ExecCmd("rm -rf "+veritytmpDir, true, shell.HostPath, nil); err != nil {
		log.Warnf("Failed to remove tmp directory %s: %v", veritytmpDir, err)
	}
}

func getVerityRootHash(partPair, installRoot string) (string, error) {
	cmd := fmt.Sprintf(`veritysetup format %s`, partPair)
	log.Debugf("Veritysetup Executing command:", cmd)
	// runs on host
	exists, _ := shell.IsCommandExist("ukify", installRoot)
	if !exists {
		log.Debugf("Ukify not found, running veritysetup on host")
		installRoot = shell.HostPath
	}
	output, err := shell.ExecCmd(cmd, true, installRoot, nil)
	if err != nil {
		log.Errorf("Failed to run veritysetup format: %v", err)
		return "", fmt.Errorf("failed to run veritysetup format: %w", err)
	}
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.Contains(line, "Root hash:") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2], nil
			}
		}
	}
	log.Errorf("Root hash not found in veritysetup output")
	return "", fmt.Errorf("root hash not found in veritysetup output")
}

func getUkifyStubPath(targetArch string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(targetArch)) {
	case "x86_64", "amd64":
		return filepath.Join("/usr", "lib", "systemd", "boot", "efi", "linuxx64.efi.stub"), nil
	case "aarch64", "arm64":
		return filepath.Join("/usr", "lib", "systemd", "boot", "efi", "linuxaa64.efi.stub"), nil
	default:
		return "", fmt.Errorf("unsupported architecture for ukify EFI stub: %s", targetArch)
	}
}

func getUkifyStubPathCandidates(targetArch string) ([]string, error) {
	primary, err := getUkifyStubPath(targetArch)
	if err != nil {
		return nil, err
	}

	// Some distros may only provide signed stub variants.
	return []string{primary, primary + ".signed"}, nil
}

// Helper to build UKI using ukify
func buildUKI(installRoot, kernelPath, initrdPath, cmdlineFile, outputPath string, template *config.ImageTemplate) error {
	data, err := file.Read(filepath.Join(installRoot, cmdlineFile))
	if err != nil {
		log.Errorf("Failed to read cmdline file %s: %v", cmdlineFile, err)
		return fmt.Errorf("failed to read cmdline file: %w", err)
	}

	// ukify expects a single line cmdline argument.
	cmdlineStr := strings.TrimSpace(string(data))
	if template.IsImmutabilityEnabled() {
		partData := extractRootHashPH(cmdlineStr)
		err := prepareVeritySetup(partData, installRoot)
		if err != nil {
			return fmt.Errorf("failed to get root hash part: %w", err)
		}
		rootHashR, err := getVerityRootHash(partData, installRoot)
		if err != nil {
			return fmt.Errorf("failed to get verity root hash: %w", err)
		}
		cmdlineStr = replaceRootHashPH(cmdlineStr, rootHashR)
	}

	toRootPath := func(root, p string) string {
		trimmed := strings.TrimPrefix(filepath.Clean(p), string(filepath.Separator))
		return filepath.Join(root, trimmed)
	}
	compactOutput := func(output string) string {
		trimmed := strings.TrimSpace(output)
		if trimmed == "" {
			return ""
		}
		const maxLen = 2048
		if len(trimmed) <= maxLen {
			return trimmed
		}
		return trimmed[:maxLen] + "..."
	}
	wrapUkifyErr := func(prefix string, execErr error, output string) error {
		out := compactOutput(output)
		if out == "" {
			return fmt.Errorf("%s: %w", prefix, execErr)
		}
		return fmt.Errorf("%s: %w; ukify output: %s", prefix, execErr, out)
	}

	var cmd string
	backInstallRoot := installRoot
	exists, _ := shell.IsCommandExist("ukify", installRoot)
	stubCandidates, err := getUkifyStubPathCandidates(template.Target.Arch)
	if err != nil {
		return fmt.Errorf("failed to resolve ukify EFI stub: %w", err)
	}

	fileExists := func(path string) bool {
		if path == "" {
			return false
		}
		info, statErr := os.Stat(path)
		return statErr == nil && !info.IsDir()
	}

	findFirstExisting := func(paths []string) string {
		for _, p := range paths {
			if fileExists(p) {
				return p
			}
		}
		return ""
	}

	// For cross-arch builds, chroot binaries cannot execute on the host.
	// Fall back to the host ukify even when the binary exists in the chroot.
	isCrossArch := false
	hostInfo, hostInfoErr := system.GetHostOsInfo()
	if hostInfoErr == nil && hostInfo["arch"] != template.Target.Arch {
		isCrossArch = true
		log.Debugf("Cross-arch build detected: host=%s target=%s, forcing host ukify", hostInfo["arch"], template.Target.Arch)
	}

	if !exists || isCrossArch {
		log.Debugf("Ukify not found or cross-arch build, running ukify on host")
		kernelPath = toRootPath(installRoot, kernelPath)
		initrdPath = toRootPath(installRoot, initrdPath)
		outputPath = toRootPath(installRoot, outputPath)
		osRelease := toRootPath(installRoot, "/etc/os-release")

		stubInImageCandidates := make([]string, 0, len(stubCandidates))
		for _, candidate := range stubCandidates {
			stubInImageCandidates = append(stubInImageCandidates, toRootPath(installRoot, candidate))
		}

		// In host-ukify mode, same-arch builds should prefer host stubs first;
		// cross-arch builds should prefer image-root stubs first.
		stubPath := ""
		if isCrossArch {
			stubPath = findFirstExisting(stubInImageCandidates)
			if stubPath == "" {
				stubPath = findFirstExisting(stubCandidates)
			}
		} else {
			stubPath = findFirstExisting(stubCandidates)
			if stubPath == "" {
				stubPath = findFirstExisting(stubInImageCandidates)
			}
		}
		installRoot = shell.HostPath

		if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
			return fmt.Errorf("failed to create UKI output directory %s: %w", filepath.Dir(outputPath), err)
		}

		stubArg := ""
		if stubPath != "" && fileExists(stubPath) {
			stubArg = fmt.Sprintf(" --stub \"%s\"", stubPath)
		} else {
			log.Warnf("Could not find ukify EFI stub for arch %s in image rootfs or host defaults; letting ukify choose default stub", template.Target.Arch)
		}

		cmd = fmt.Sprintf(
			"ukify build --linux \"%s\" --initrd \"%s\" --cmdline \"%s\"%s --os-release @\"%s\" --output \"%s\"",
			kernelPath,
			initrdPath,
			cmdlineStr,
			stubArg,
			osRelease,
			outputPath,
		)
	} else {
		stubInChrootCandidates := make([]string, 0, len(stubCandidates))
		for _, candidate := range stubCandidates {
			stubInChrootCandidates = append(stubInChrootCandidates, filepath.Join(installRoot, strings.TrimPrefix(candidate, "/")))
		}

		selectedStubInChroot := findFirstExisting(stubInChrootCandidates)
		if selectedStubInChroot == "" {
			log.Warnf("ukify found in chroot but EFI stub is missing in target rootfs for arch %s; retrying with host ukify", template.Target.Arch)
			kernelPath = toRootPath(installRoot, kernelPath)
			initrdPath = toRootPath(installRoot, initrdPath)
			outputPath = toRootPath(installRoot, outputPath)
			osRelease := toRootPath(installRoot, "/etc/os-release")
			installRoot = shell.HostPath

			if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
				return fmt.Errorf("failed to create UKI output directory %s: %w", filepath.Dir(outputPath), err)
			}

			selectedStub := findFirstExisting(stubCandidates)
			stubArg := ""
			if selectedStub != "" {
				stubArg = fmt.Sprintf(" --stub \"%s\"", selectedStub)
			} else {
				log.Warnf("Could not find ukify EFI stub for arch %s on host defaults; letting ukify choose default stub", template.Target.Arch)
			}

			cmd = fmt.Sprintf(
				"ukify build --linux \"%s\" --initrd \"%s\" --cmdline \"%s\"%s --os-release @\"%s\" --output \"%s\"",
				kernelPath,
				initrdPath,
				cmdlineStr,
				stubArg,
				osRelease,
				outputPath,
			)
		} else {
			selectedStub := ""
			for i, candidateOnHost := range stubInChrootCandidates {
				if candidateOnHost == selectedStubInChroot {
					selectedStub = stubCandidates[i]
					break
				}
			}
			if selectedStub == "" {
				selectedStub = stubCandidates[0]
			}

			if err := os.MkdirAll(filepath.Join(installRoot, filepath.Dir(outputPath)), 0o755); err != nil {
				return fmt.Errorf("failed to create UKI output directory %s: %w", filepath.Dir(outputPath), err)
			}

			cmd = fmt.Sprintf(
				"ukify build --linux \"%s\" --initrd \"%s\" --cmdline \"%s\" --stub \"%s\" --output \"%s\"",
				kernelPath,
				initrdPath,
				cmdlineStr,
				selectedStub,
				outputPath,
			)
		}
	}

	log.Debugf("UKI executing command")
	if template.IsImmutabilityEnabled() {
		// Set TMPDIR environment variable to use the mounted tmpfs
		envVars := []string{"TMPDIR=/tmp"}
		output, execErr := shell.ExecCmd(cmd, true, installRoot, envVars)
		if execErr != nil {
			log.Errorf("Failed to build UKI with veritysetup: %v", execErr)
			err = wrapUkifyErr("failed to build UKI with veritysetup", execErr, output)
		}
		installRoot = backInstallRoot
		removeVerityTmp(installRoot)
	} else {
		output, execErr := shell.ExecCmd(cmd, true, installRoot, nil)
		if execErr != nil {
			log.Errorf("non-immutable: Failed to build UKI: %v", execErr)
			err = wrapUkifyErr("failed to build UKI", execErr, output)
		} else {
			log.Infof("non-immutable: Successfully built UKI")
		}
	}
	return err
}

// Helper to copy the bootloader EFI file
func copyBootloader(installRoot, src, dst string) error {
	// src and dst should be absolute paths inside the chroot
	// (e.g., /usr/lib/systemd/boot/efi/systemd-bootx64.efi
	// and /boot/efi/EFI/BOOT/BOOTX64.EFI)
	cmd := fmt.Sprintf("cp %s %s", src, dst)
	if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
		log.Errorf("Failed to copy bootloader from %s to %s: %v", src, dst, err)
		return fmt.Errorf("failed to copy bootloader from %s to %s: %w", src, dst, err)
	}
	return nil
}

// Verify that the user was created correctly
func verifyUserCreated(installRoot, username string) error {

	// Check if user exists in passwd file
	passwdCmd := fmt.Sprintf("grep '^%s:' /etc/passwd", username)
	// output, err := shell.ExecCmd(passwdCmd, true, installRoot, nil)
	_, err := shell.ExecCmd(passwdCmd, true, installRoot, nil)
	if err != nil {
		// log.Errorf("User %s not found in passwd file: %v", username, err)
		// return fmt.Errorf("user %s not found in passwd file: %w", username, err)
		// Do not log command output or sensitive file contents
		log.Errorf("User %s not found in passwd file", username)
		return fmt.Errorf("user %s not found in passwd file", username)
	}
	// log.Debugf("User in passwd: %s", strings.TrimSpace(output))
	// User was found in passwd; avoid logging the line content to prevent leaking sensitive data

	// Check if user has password in shadow file
	shadowCmd := fmt.Sprintf("grep '^%s:' /etc/shadow", username)
	// output, err = shell.ExecCmd(shadowCmd, true, installRoot, nil)
	_, err = shell.ExecCmd(shadowCmd, true, installRoot, nil)
	if err != nil {
		// log.Errorf("User %s not found in shadow file: %v", username, err)
		// return fmt.Errorf("user %s not found in shadow file: %w", username, err)
		// Do not log command output or sensitive file contents
		log.Errorf("User %s not found in shadow file", username)
		return fmt.Errorf("user %s not found in shadow file", username)
	}
	// log.Debugf("User in shadow: %s", strings.TrimSpace(output))
	// User was found in shadow; avoid logging the line content to prevent leaking sensitive data

	return nil
}

// CreateUsers provisions the template's systemConfig.users into the image rooted
// at installRoot, reusing the create-mode useradd/password/group/sudo/startupScript
// logic. It is exported so the overlay build path can apply users onto a mounted
// baseline root without duplicating this logic.
func CreateUsers(installRoot string, template *config.ImageTemplate) error {
	return createUser(installRoot, template)
}

func createUser(installRoot string, template *config.ImageTemplate) error {
	// Check if there are any users to create
	if len(template.SystemConfig.Users) == 0 {
		log.Debug("No users defined in template, skipping user creation")
		return nil
	}

	// Loop through each user in the template configuration
	for _, user := range template.SystemConfig.Users {
		log.Infof("Creating user: %s", user.Name)

		if err := config.ValidateUserCredentials([]config.UserConfig{user}); err != nil {
			return err
		}

		if err := addOrUpdateUserAccount(installRoot, user); err != nil {
			return err
		}

		// Set password if provided
		if user.Password != "" {
			if err := setUserPassword(installRoot, user); err != nil {
				return fmt.Errorf("failed to set password for user %s: %w", user.Name, err)
			}
		} else if err := clearUserPassword(installRoot, user); err != nil {
			return err
		}

		if err := setPasswordMaxAge(installRoot, user); err != nil {
			return err
		}

		// Collect requested groups and auto-add sudo groups when needed
		groupCandidates := collectUserGroups(user, template)
		for _, group := range groupCandidates {
			if err := ensureGroupExists(installRoot, group); err != nil {
				return fmt.Errorf("failed to ensure group %s exists: %w", group, err)
			}

			groupCmd := fmt.Sprintf("usermod -aG %s %s", group, user.Name)
			if _, err := shell.ExecCmd(groupCmd, true, installRoot, nil); err != nil {
				log.Errorf("Failed to add user %s to group %s: %v", user.Name, group, err)
				return fmt.Errorf("failed to add user %s to group %s: %w", user.Name, group, err)
			}
			log.Debugf("Added user %s to group %s", user.Name, group)
		}

		// Verify user creation
		if err := verifyUserCreated(installRoot, user.Name); err != nil {
			return fmt.Errorf("user verification failed for %s: %w", user.Name, err)
		}

		if user.StartupScript != "" {
			if err := configUserStartupScript(installRoot, user); err != nil {
				return fmt.Errorf("failed to configure startup script for user %s: %w", user.Name, err)
			}
		}

		if err := imageprovision.WriteAuthorizedKeys(installRoot, user); err != nil {
			return fmt.Errorf("failed to install SSH authorized keys for user %s: %w", user.Name, err)
		}

		log.Infof("User %s created successfully", user.Name)
	}

	if err := imageprovision.WriteKeyOnlySudoers(installRoot, template.SystemConfig.Users); err != nil {
		return fmt.Errorf("failed to configure sudo for key-only users: %w", err)
	}
	return nil
}

// clearUserPassword handles an account with no password in the template. An
// account with SSH authorized keys is locked (`passwd -l`), so it is
// reachable only through those keys. Any other account has its password
// deleted, which allows a passwordless local login.
func clearUserPassword(installRoot string, user config.UserConfig) error {
	if len(user.SSHAuthorizedKeys) > 0 {
		cmd := fmt.Sprintf("passwd -l %s", user.Name)
		if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
			return fmt.Errorf("failed to lock password for user %s: %w", user.Name, err)
		}
		log.Debugf("Locked password for user %s (SSH key login only)", user.Name)
		return nil
	}
	cmd := fmt.Sprintf("passwd -d %s", user.Name)
	if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
		log.Errorf("Failed to delete password for user %s: %v", user.Name, err)
		return fmt.Errorf("failed to delete password for user %s: %w", user.Name, err)
	}
	log.Debugf("Deleted password for user %s (no password set)", user.Name)
	return nil
}

// setPasswordMaxAge applies passwordMaxAge when the template sets it. An explicit
// 0 means no limit and runs `passwd -x -1`, so it also overrides a finite
// PASS_MAX_DAYS that the image's login defaults or an existing account carry.
func setPasswordMaxAge(installRoot string, user config.UserConfig) error {
	if user.PasswordMaxAge == nil {
		return nil
	}
	days := *user.PasswordMaxAge
	if days == 0 {
		days = -1
	}
	cmd := fmt.Sprintf("passwd -x %d %s", days, user.Name)
	if _, err := shell.ExecCmd(cmd, true, installRoot, nil); err != nil {
		return fmt.Errorf("failed to set password max age for user %s: %w", user.Name, err)
	}
	return nil
}

// defaultUserShell is the login shell used when the template sets none.
const defaultUserShell = "/bin/bash"

// addOrUpdateUserAccount creates the account with the configured shell and
// home directory. An account that already exists in the image (for example
// root) keeps its home, but gets the configured shell.
func addOrUpdateUserAccount(installRoot string, user config.UserConfig) error {
	loginShell := defaultUserShell
	if user.Shell != "" {
		loginShell = user.Shell
	}
	cmd := fmt.Sprintf("useradd -m -s %s", shell.QuoteArg(loginShell))
	if user.Home != "" {
		cmd += " -d " + shell.QuoteArg(user.Home)
	}
	cmd += " " + user.Name
	output, err := shell.ExecCmdSilent(cmd, true, installRoot, nil)
	if err == nil {
		return nil
	}
	if !strings.Contains(output, "already exists") {
		log.Errorf("Failed to create user %s: output: %s, err: %v", user.Name, output, err)
		return fmt.Errorf("failed to create user %s: output: %s, err: %w", user.Name, output, err)
	}
	log.Warnf("User %s already exists", user.Name)
	if user.Home != "" {
		log.Warnf("Keeping the existing home directory of user %s; home %s is only applied to new accounts",
			user.Name, user.Home)
	}
	if user.Shell == "" {
		return nil
	}
	usermodCmd := fmt.Sprintf("usermod -s %s %s", shell.QuoteArg(user.Shell), user.Name)
	if _, err := shell.ExecCmd(usermodCmd, true, installRoot, nil); err != nil {
		return fmt.Errorf("failed to set shell for existing user %s: %w", user.Name, err)
	}
	return nil
}

func ensureGroupExists(installRoot, group string) error {
	cmd := fmt.Sprintf("getent group %s", group)
	if _, err := shell.ExecCmdSilent(cmd, true, installRoot, nil); err == nil {
		return nil
	}

	createCmd := fmt.Sprintf("groupadd %s", group)
	if output, err := shell.ExecCmd(createCmd, true, installRoot, nil); err != nil {
		if strings.Contains(output, "already exists") {
			return nil
		}
		return fmt.Errorf("groupadd failed: %w", err)
	}
	return nil
}

func collectUserGroups(user config.UserConfig, template *config.ImageTemplate) []string {
	var groups []string
	seen := make(map[string]struct{})

	appendGroup := func(group string) {
		group = strings.TrimSpace(group)
		if group == "" {
			return
		}
		if strings.HasPrefix(group, "<") && strings.HasSuffix(group, ">") {
			return
		}
		if _, ok := seen[group]; ok {
			return
		}
		seen[group] = struct{}{}
		groups = append(groups, group)
	}

	for _, group := range user.Groups {
		appendGroup(group)
	}

	if user.Sudo {
		for _, sudoGroup := range defaultSudoGroups(template) {
			appendGroup(sudoGroup)
		}
	}

	return groups
}

func defaultSudoGroups(template *config.ImageTemplate) []string {
	switch template.Target.OS {
	case "azure-linux", "edge-microvisor-toolkit":
		return []string{"wheel", "sudo"}
	default:
		return []string{"sudo"}
	}
}

// Helper function to set user password based on hash algorithm
func setUserPassword(installRoot string, user config.UserConfig) error {
	// A complete crypt(3) hash is set as-is, whatever hash_algo says. With
	// hash_algo unset this matters: mergeUserConfig clears hash_algo for
	// "$..." values, and feeding the hash to passwd would make it the literal
	// password. Anything that is not a complete hash is treated as plaintext.
	preHashed := config.IsCryptHash(user.Password)
	if user.HashAlgo != "" || preHashed {
		log.Debugf("Setting password with hash algorithm %s for user %s", user.HashAlgo, user.Name)

		if preHashed {
			// Password is already hashed, use usermod to set it directly. The hash is
			// template-supplied data, so quote it to keep shell metacharacters inert.
			usermodCmd := fmt.Sprintf("usermod -p %s %s", shell.QuoteArg(user.Password), user.Name)
			if _, err := shell.ExecCmd(usermodCmd, true, installRoot, nil); err != nil {
				// log.Errorf("Failed to set hashed password for user %s: %v", user.Name, err)
				// return fmt.Errorf("failed to set hashed password for user %s: %w", user.Name, err)
				log.Errorf("Failed to set hashed password for user %s", user.Name)
				return fmt.Errorf("failed to set hashed password for user %s", user.Name)
			}
		} else {
			// Password is plaintext, need to hash it first
			hashedPassword, err := hashPassword(user.Password, user.HashAlgo, installRoot)
			if err != nil {
				return fmt.Errorf("failed to hash password for user %s: %w", user.Name, err)
			}

			usermodCmd := fmt.Sprintf("usermod -p %s %s", shell.QuoteArg(hashedPassword), user.Name)
			if _, err := shell.ExecCmd(usermodCmd, true, installRoot, nil); err != nil {
				// log.Errorf("Failed to set hashed password for user %s: %v", user.Name, err)
				// return fmt.Errorf("failed to set hashed password for user %s: %w", user.Name, err)
				log.Errorf("Failed to set password for user %s", user.Name)
				return fmt.Errorf("failed to set password for user %s", user.Name)
			}
		}
	} else {
		// No hash algorithm specified, use interactive passwd command (legacy behavior)
		passwdInput := fmt.Sprintf("%s\n%s\n", user.Password, user.Password)
		passwdCmd := fmt.Sprintf("passwd %s", user.Name)
		if _, err := shell.ExecCmdWithInput(passwdInput, passwdCmd, true, installRoot, nil); err != nil {
			// log.Errorf("Failed to set password for user %s: %v", user.Name, err)
			// return fmt.Errorf("failed to set password for user %s: %w", user.Name, err)
			log.Errorf("Failed to set password for user %s", user.Name)
			return fmt.Errorf("failed to set password for user %s", user.Name)
		}
	}

	return nil
}

// Helper function to hash password using specified algorithm
func hashPassword(password, hashAlgo, installRoot string) (string, error) {
	var cmd string
	var env []string

	switch strings.ToLower(hashAlgo) {
	case "sha512":
		// Use openssl to generate SHA-512 hash
		cmd = fmt.Sprintf("openssl passwd -6 %s", shell.QuoteArg(password))
	case "sha256":
		// Use openssl to generate SHA-256 hash
		cmd = fmt.Sprintf("openssl passwd -5 %s", shell.QuoteArg(password))
	case "md5":
		// Use openssl to generate MD5 hash (not recommended for production)
		cmd = fmt.Sprintf("openssl passwd -1 %s", shell.QuoteArg(password))
	case "bcrypt":
		// Pass the password through the environment rather than interpolating it
		// into the Python source, so quotes or shell metacharacters in the password
		// cannot break out of the string literal and inject commands.
		env = []string{"ICT_HASH_PASSWORD=" + shell.QuoteArg(password)}
		pythonScript := "import bcrypt, os; print(bcrypt.hashpw(os.environ['ICT_HASH_PASSWORD'].encode(), bcrypt.gensalt()).decode())"
		cmd = fmt.Sprintf("python3 -c %s", shell.QuoteArg(pythonScript))
	default:
		return "", fmt.Errorf("unsupported hash algorithm: %s", hashAlgo)
	}

	log.Debugf("Hashing password with algorithm %s", hashAlgo)
	output, err := shell.ExecCmd(cmd, true, installRoot, env)
	if err != nil {
		// log.Errorf("Failed to hash password with algorithm %s: %v", hashAlgo, err)
		log.Errorf("Failed to hash password with algorithm %s", hashAlgo)
		return "", fmt.Errorf("failed to hash password with algorithm %s: %w", hashAlgo, err)
	}

	hashedPassword := strings.TrimSpace(output)
	log.Debugf("Password hashed successfully with algorithm %s", hashAlgo)

	return hashedPassword, nil
}

func configUserStartupScript(installRoot string, user config.UserConfig) (err error) {
	log.Infof("Configuring user '%s' startup script to: %s", user.Name, user.StartupScript)

	// Reject a relative/non-canonical path, or one carrying the /etc/passwd field
	// delimiter or a control character, up front (clear error; also keeps the passwd
	// line well-formed). This mirrors config.validateUsers; confinement itself is
	// enforced below by resolving through the image root.
	if !filepath.IsAbs(user.StartupScript) || filepath.Clean(user.StartupScript) != user.StartupScript ||
		strings.ContainsRune(user.StartupScript, ':') || strings.ContainsAny(user.StartupScript, "\x00\n\r") {
		return fmt.Errorf("invalid startup script for user %s: must be a clean absolute in-image path "+
			"with no ':' or control characters", user.Name)
	}

	// Open the image root ONCE and do every subsequent lookup relative to that
	// retained directory descriptor. os.Root resolves each component with openat
	// under the root, so neither the existence check nor the passwd write can be
	// redirected outside installRoot — and, unlike resolving to a path string and
	// reopening it, there is no window in which a concurrent process (e.g. one left
	// running by a package maintainer script) can swap a component for a
	// host-pointing symlink between the check and the write.
	root, err := os.OpenRoot(installRoot)
	if err != nil {
		return fmt.Errorf("opening image root %s: %w", installRoot, err)
	}
	defer func() {
		if cerr := root.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("closing image root %s: %w", installRoot, cerr)
		}
	}()

	// os.Root names are relative to the root, so drop the leading separator.
	if _, serr := root.Stat(strings.TrimPrefix(user.StartupScript, "/")); serr != nil {
		log.Errorf("Startup script does not resolve to a file in image for user %s", user.Name)
		return fmt.Errorf("startup script %s does not exist in image for user %s", user.StartupScript, user.Name)
	}

	// Edit passwd through that same confined handle as structured text: read,
	// replace the login-shell (7th) field of the exact account in Go, write back.
	// The value never reaches a shell or sed, so metacharacters stay inert.
	f, err := root.OpenFile("etc/passwd", os.O_RDWR, 0)
	if err != nil {
		log.Errorf("Failed to open passwd file while updating startup command for user %s", user.Name)
		return fmt.Errorf("opening /etc/passwd under image root: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("closing /etc/passwd: %w", cerr)
		}
	}()
	content, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("reading /etc/passwd: %w", err)
	}
	updated, err := replacePasswdShell(string(content), user.Name, user.StartupScript)
	if err != nil {
		log.Errorf("Failed to update startup command for user %s", user.Name)
		return fmt.Errorf("failed to update user %s startup command: %w", user.Name, err)
	}
	if err = f.Truncate(0); err != nil {
		return fmt.Errorf("truncating /etc/passwd: %w", err)
	}
	if _, err = f.WriteAt([]byte(updated), 0); err != nil {
		return fmt.Errorf("writing /etc/passwd: %w", err)
	}
	return nil
}

// replacePasswdShell returns the /etc/passwd content with the login-shell (7th)
// field of the named user's entry set to shellPath. It matches the account name
// exactly (not as a line prefix, as the previous sed did) and leaves every other
// line byte-for-byte unchanged, returning an error if no entry matches so a silent
// no-op cannot be mistaken for success.
func replacePasswdShell(content, name, shellPath string) (string, error) {
	lines := strings.Split(content, "\n")
	found := false
	for i, line := range lines {
		fields := strings.Split(line, ":")
		if len(fields) != 7 || fields[0] != name {
			continue
		}
		fields[6] = shellPath
		lines[i] = strings.Join(fields, ":")
		found = true
	}
	if !found {
		return "", fmt.Errorf("no /etc/passwd entry for user %q", name)
	}
	return strings.Join(lines, "\n"), nil
}

// SBOMFileName returns the SPDX file name for an image of the given package type.
func SBOMFileName(pkgType, imageName string) string {
	if pkgType == "deb" {
		return debutils.GenerateSPDXFileName(imageName)
	}
	return rpmutils.GenerateSPDXFileName(imageName)
}

func (imageOs *ImageOs) generateSBOM(installRoot string, template *config.ImageTemplate) (string, error) {
	pkgType := imageOs.chrootEnv.GetTargetOsPkgType()
	cmd := "rpm -qa"
	if pkgType == "deb" {
		cmd = "dpkg -l | awk '/^ii/ {print $2}'"
	}
	manifest.DefaultSPDXFile = SBOMFileName(pkgType, template.GetImageName())

	result, err := shell.ExecCmd(cmd, true, installRoot, nil)
	if err != nil {
		log.Errorf("failed to pull BOM from actual image: %v", err)
		return "", fmt.Errorf("Failed to pull BOM from actual image: %w", err)
	}

	installRootPkgs := strings.Split(strings.TrimSpace(result), "\n")
	downloadedPkgs := template.FullPkgListBom
	if len(downloadedPkgs) == 0 {
		// live-installer loads template-dump.yaml where FullPkgListBom is not serialized.
		// Fallback to installed package metadata only in this case; RAW flow remains unchanged.
		log.Warnf("SBOM metadata list is empty; falling back to installed package metadata")
		downloadedPkgs = imageOs.installedPackageNamesAsSBOMMetadata(installRootPkgs, pkgType)
	}

	// Create a map of normalized package names from installed packages for faster lookup
	installedPkgMap := make(map[string]bool)
	for _, pkg := range installRootPkgs {
		// Remove architecture tag (e.g., ":amd64") if present
		normalizedPkg := pkg
		if colonIndex := strings.Index(pkg, ":"); colonIndex != -1 {
			normalizedPkg = pkg[:colonIndex]
		}
		installedPkgMap[normalizedPkg] = true
	}

	var finalPkgs []ospackage.PackageInfo
	for _, pkg := range downloadedPkgs {
		// Normalize package name by removing file extensions
		normalizedName := pkg.Name
		if strings.HasSuffix(normalizedName, ".rpm") {
			normalizedName = strings.TrimSuffix(normalizedName, ".rpm")
		} else if strings.HasSuffix(normalizedName, ".deb") {
			normalizedName = strings.TrimSuffix(normalizedName, ".deb")
		}

		if installedPkgMap[normalizedName] {
			finalPkgs = append(finalPkgs, pkg)
		}
	}

	log.Infof("SBOM raw data (installed=%d, downloaded=%d, final=%d)", len(installRootPkgs), len(downloadedPkgs), len(finalPkgs))

	// Generate SPDX manifest, generated in temp directory
	spdxFile := filepath.Join(config.TempDir(), manifest.DefaultSPDXFile)
	if err := manifest.WriteSPDXToFile(finalPkgs, spdxFile); err != nil {
		log.Warnf("SPDX SBOM creation error: %v", err)
	}
	log.Infof("SPDX file created at %s", spdxFile)

	// Copy SBOM into image filesystem
	if err := manifest.CopySBOMToChroot(installRoot); err != nil {
		log.Warnf("failed to copy SBOM into image filesystem: %v", err)
		// Don't fail the build if SBOM copy fails, just log warning
	}

	return result, nil
}

func (imageOs *ImageOs) installedPackageNamesAsSBOMMetadata(installedPkgs []string, pkgType string) []ospackage.PackageInfo {
	pkgs := make([]ospackage.PackageInfo, 0, len(installedPkgs))
	for _, pkg := range installedPkgs {
		name := strings.TrimSpace(pkg)
		if name == "" {
			continue
		}

		if colonIndex := strings.Index(name, ":"); colonIndex != -1 {
			name = name[:colonIndex]
		}

		pkgs = append(pkgs, ospackage.PackageInfo{
			Name:    name,
			Type:    pkgType,
			URL:     "NOASSERTION",
			License: "NOASSERTION",
			Origin:  "NOASSERTION",
		})
	}

	return pkgs
}

// isSymlink checks if a given path is a symbolic link
func isSymlink(path string) (bool, error) {
	fileInfo, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	return fileInfo.Mode()&os.ModeSymlink != 0, nil
}

// fixKernelSymlinks ensures that /boot/vmlinuz-{version} symlinks exist
// pointing to /lib/modules/{version}/vmlinuz. This is normally done by the
// kernel package's post-install script, but that may not run properly in chroot.
func fixKernelSymlinks(installRoot string) error {
	log.Debug("Creating kernel symlinks if needed")
	bootDir := filepath.Join(installRoot, "boot")
	libModulesDir := filepath.Join(installRoot, "lib", "modules")

	// Check if boot directory exists
	if _, err := os.Stat(bootDir); os.IsNotExist(err) {
		log.Debugf("boot directory does not exist at %s, skipping symlink fix", bootDir)
		return nil
	}

	// Check if destination directory already has vmlinuz files - if so, ignore and return
	bootEntries, err := os.ReadDir(bootDir)
	if err == nil {
		for _, entry := range bootEntries {
			if strings.HasPrefix(entry.Name(), "vmlinuz") {
				log.Debugf("Found existing vmlinuz file in boot directory: %s, skipping kernel symlink creation", entry.Name())
				return nil
			}
		}
	}

	// Check if lib/modules directory exists
	if _, err := os.Stat(libModulesDir); os.IsNotExist(err) {
		log.Debugf("lib/modules directory does not exist at %s, skipping symlink fix", libModulesDir)
		return nil
	}

	// Read lib/modules directory to find kernel versions
	entries, err := os.ReadDir(libModulesDir)
	if err != nil {
		return fmt.Errorf("failed to read lib/modules directory: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		kernelVersion := entry.Name()

		// Skip non-kernel version directories (like "build", "source", etc.)
		if !strings.Contains(kernelVersion, ".") {
			log.Debugf("Skipping non-version directory: %s", kernelVersion)
			continue
		}

		kernelSourcePath := filepath.Join(libModulesDir, kernelVersion, "vmlinuz")
		kernelBootLink := filepath.Join(bootDir, "vmlinuz-"+kernelVersion)

		// Check if the source file exists
		if _, err := os.Stat(kernelSourcePath); os.IsNotExist(err) {
			log.Debugf("vmlinuz file not found at %s, skipping symlink creation", kernelSourcePath)
			continue
		}

		// Check if symlink already exists
		if _, err := os.Lstat(kernelBootLink); err == nil {
			// Symlink or file already exists
			if isSymlink, _ := isSymlink(kernelBootLink); isSymlink {
				log.Debugf("vmlinuz symlink already exists at %s", kernelBootLink)
				continue
			}

			// If it's not a symlink, try to replace it
			log.Debugf("Non-symlink file exists at %s, removing it", kernelBootLink)
			if err := os.Remove(kernelBootLink); err != nil {
				log.Warnf("Failed to remove file at %s: %v", kernelBootLink, err)
				continue
			}
		}

		// Create the symlink - use relative path from /boot to /lib/modules
		relPath := filepath.Join("..", "..", "lib", "modules", kernelVersion, "vmlinuz")
		if err := os.Symlink(relPath, kernelBootLink); err != nil {
			log.Warnf("Failed to create symlink from %s to %s: %v", kernelBootLink, relPath, err)
			// Don't fail, continue with other kernel versions
			continue
		}

		log.Infof("Created vmlinuz symlink for kernel %s: %s -> %s", kernelVersion, kernelBootLink, relPath)
	}
	log.Debug("Finished creating kernel symlinks")
	return nil
}
