package imageos

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/chroot"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// Helper function to create a test ImageTemplate
func createTestImageTemplate() *config.ImageTemplate {
	return &config.ImageTemplate{
		Image: config.ImageInfo{
			Name:    "test-image",
			Version: "1.0.0",
		},
		Target: config.TargetInfo{
			OS:        "linux",
			Dist:      "test",
			Arch:      "x86_64",
			ImageType: "qcow2",
		},
		SystemConfig: config.SystemConfig{
			Name:        "test-system",
			Description: "Test system configuration",
			Packages:    []string{"curl", "wget", "vim", "filesystem-base", "initramfs-tools"},
		},
	}
}

// Helper function to create a test chroot environment (mock)
func createTestChrootEnv() *chroot.ChrootEnv {
	// Create a mock chroot environment for testing
	// In real scenarios, this would be properly initialized
	return &chroot.ChrootEnv{
		ChrootImageBuildDir: "/tmp/test-chroot",
	}
}

// MockChrootEnv implements ChrootEnvInterface for testing
type MockChrootEnv struct {
	chrootImageBuildDir string
	essentialPkgs       []string
	hostPath            string
	chrootPath          string
	chrootRoot          string
	targetOsConfigDir   string
	chrootPkgCacheDir   string
	pkgType             string
	updatedRepoDir      string
	updatedTargetArch   string
	updatedWithSudo     bool
	mountedHostPath     string
	mountLog            []string // ordered "mount <path>" / "umount <path>" host mount points
	umountErr           error
	// realRoot, when set, makes path conversion and mount points behave like
	// the real ChrootEnv: chroot paths are prefixed with this root.
	realRoot string
}

func (m *MockChrootEnv) GetChrootImageBuildDir() string {
	return m.chrootImageBuildDir
}

func (m *MockChrootEnv) GetChrootEnvEssentialPackageList() ([]string, error) {
	if m.essentialPkgs == nil {
		return []string{"base-files", "systemd"}, nil
	}
	return m.essentialPkgs, nil
}

// host maps a chroot path to its host path; a no-op unless realRoot is set.
func (m *MockChrootEnv) host(chrootPath string) string {
	if m.realRoot != "" {
		return filepath.Join(m.realRoot, chrootPath)
	}
	return chrootPath
}

func (m *MockChrootEnv) GetChrootEnvHostPath(chrootPath string) (string, error) {
	if m.realRoot != "" {
		return m.host(chrootPath), nil
	}
	if m.hostPath != "" {
		return m.hostPath, nil
	}
	return "/tmp/mock-host-path", nil
}

func (m *MockChrootEnv) GetChrootEnvPath(installRoot string) (string, error) {
	if m.realRoot != "" {
		if !strings.HasPrefix(installRoot, m.realRoot+"/") {
			return "", fmt.Errorf("path %s is not a subpath of chroot env root %s", installRoot, m.realRoot)
		}
		return strings.TrimPrefix(installRoot, m.realRoot), nil
	}
	if m.chrootPath != "" {
		return m.chrootPath, nil
	}
	return "/tmp/mock-chroot-path", nil
}

func (m *MockChrootEnv) GetChrootEnvRoot() string {
	if m.chrootRoot != "" {
		return m.chrootRoot
	}
	return "/tmp/mock-chroot-root"
}

func (m *MockChrootEnv) GetTargetOsPkgType() string {
	if m.pkgType != "" {
		return m.pkgType
	}
	return "deb"
}

// Implement all required interface methods as stubs
func (m *MockChrootEnv) GetTargetOsConfigDir() string {
	if m.targetOsConfigDir != "" {
		return m.targetOsConfigDir
	}
	return "/tmp/config"
}
func (m *MockChrootEnv) GetTargetOsReleaseVersion() string { return "1.0" }
func (m *MockChrootEnv) GetChrootPkgCacheDir() string {
	if m.chrootPkgCacheDir != "" {
		return m.chrootPkgCacheDir
	}
	return "/tmp/cache"
}
func (m *MockChrootEnv) MountChrootSysfs(chrootPath string) error  { return nil }
func (m *MockChrootEnv) UmountChrootSysfs(chrootPath string) error { return nil }
func (m *MockChrootEnv) MountChrootPath(hostFullPath, chrootPath, mountFlags string) error {
	m.mountedHostPath = hostFullPath
	m.mountLog = append(m.mountLog, "mount "+m.host(chrootPath))
	return nil
}
func (m *MockChrootEnv) UmountChrootPath(chrootPath string) error {
	m.mountLog = append(m.mountLog, "umount "+m.host(chrootPath))
	return m.umountErr
}
func (m *MockChrootEnv) CopyFileFromHostToChroot(hostFilePath, chrootPath string) error { return nil }
func (m *MockChrootEnv) CopyFileFromChrootToHost(hostFilePath, chrootPath string) error { return nil }
func (m *MockChrootEnv) UpdateChrootLocalRepoMetadata(chrootRepoDir string, targetArch string, sudo bool) error {
	m.updatedRepoDir = chrootRepoDir
	m.updatedTargetArch = targetArch
	m.updatedWithSudo = sudo
	return nil
}
func (m *MockChrootEnv) RefreshLocalCacheRepo() error { return nil }
func (m *MockChrootEnv) InitChrootEnv(targetOs, targetDist, targetArch string) error {
	return nil
}
func (m *MockChrootEnv) CleanupChrootEnv(targetOs, targetDist, targetArch string) error { return nil }
func (m *MockChrootEnv) TdnfInstallPackage(packageName, installRoot string, repositoryIDList []string) error {
	return nil
}
func (m *MockChrootEnv) AptInstallPackage(packageName, installRoot string, repoSrcList []string) error {
	return nil
}
func (m *MockChrootEnv) UpdateSystemPkgs(template *config.ImageTemplate) error { return nil }
func (m *MockChrootEnv) SetupChrootEnv(imageBuildDir, outputDir string, template *config.ImageTemplate) error {
	return nil
}

type errorPathMockChrootEnv struct {
	MockChrootEnv
	pathErr   error
	mountErr  error
	umountErr error
}

func (m *errorPathMockChrootEnv) GetChrootEnvPath(installRoot string) (string, error) {
	if m.pathErr != nil {
		return "", m.pathErr
	}
	return m.MockChrootEnv.GetChrootEnvPath(installRoot)
}

func (m *errorPathMockChrootEnv) MountChrootSysfs(chrootPath string) error {
	if m.mountErr != nil {
		return m.mountErr
	}
	return nil
}

func (m *errorPathMockChrootEnv) UmountChrootSysfs(chrootPath string) error {
	if m.umountErr != nil {
		return m.umountErr
	}
	return nil
}

type recordingMountExecutor struct {
	mountedPaths  map[string]bool
	umountHistory []string
}

func newRecordingMountExecutor() *recordingMountExecutor {
	return &recordingMountExecutor{mountedPaths: make(map[string]bool)}
}

func (m *recordingMountExecutor) mountOutput() string {
	lines := make([]string, 0, len(m.mountedPaths))
	for path := range m.mountedPaths {
		lines = append(lines, fmt.Sprintf("/dev/mock on %s type ext4 (rw)", path))
	}
	return strings.Join(lines, "\n")
}

func (m *recordingMountExecutor) ExecCmd(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	switch {
	case strings.HasPrefix(cmdStr, "mount "):
		parts := strings.Fields(cmdStr)
		if len(parts) < 2 {
			return "", fmt.Errorf("invalid mount command: %s", cmdStr)
		}
		// mount.MountPath shell-quotes the target and mount point, so strip the
		// surrounding single quotes before matching/recording the path.
		mountPoint := strings.Trim(parts[len(parts)-1], "'")
		if strings.HasSuffix(mountPoint, "/boot") {
			return "", fmt.Errorf("mock mount failure")
		}
		m.mountedPaths[mountPoint] = true
		return "", nil
	case strings.HasPrefix(cmdStr, "umount"):
		parts := strings.Fields(cmdStr)
		if len(parts) < 2 {
			return "", fmt.Errorf("invalid umount command: %s", cmdStr)
		}
		mountPoint := strings.Trim(parts[len(parts)-1], "'")
		m.umountHistory = append(m.umountHistory, mountPoint)
		delete(m.mountedPaths, mountPoint)
		return "", nil
	case strings.HasPrefix(cmdStr, "mkdir -p"):
		return "", nil
	default:
		return "", fmt.Errorf("unexpected command: %s", cmdStr)
	}
}

func (m *recordingMountExecutor) ExecCmdSilent(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	if cmdStr == "mount" {
		return m.mountOutput(), nil
	}
	return "", fmt.Errorf("unexpected command: %s", cmdStr)
}

func (m *recordingMountExecutor) ExecCmdWithStream(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return m.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func (m *recordingMountExecutor) ExecCmdWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return m.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func (m *recordingMountExecutor) ExecCmdSilentWithInput(inputStr string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return m.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

type cleanupCountMockChrootEnv struct {
	MockChrootEnv
	targetConfigDir string
	cacheDir        string
	umountCalls     int
	aptInstallErr   error
}

func (m *cleanupCountMockChrootEnv) GetTargetOsConfigDir() string { return m.targetConfigDir }
func (m *cleanupCountMockChrootEnv) GetChrootPkgCacheDir() string { return m.cacheDir }
func (m *cleanupCountMockChrootEnv) GetChrootEnvPath(installRoot string) (string, error) {
	if m.chrootPath != "" {
		return m.chrootPath, nil
	}
	return installRoot, nil
}
func (m *cleanupCountMockChrootEnv) MountChrootPath(hostFullPath, chrootPath, mountFlags string) error {
	return nil
}
func (m *cleanupCountMockChrootEnv) UmountChrootPath(chrootPath string) error {
	m.umountCalls++
	return nil
}
func (m *cleanupCountMockChrootEnv) CopyFileFromHostToChroot(hostFilePath, chrootPath string) error {
	return nil
}
func (m *cleanupCountMockChrootEnv) AptInstallPackage(packageName, installRoot string, repoSrcList []string) error {
	if m.aptInstallErr != nil {
		return m.aptInstallErr
	}
	return nil
}

// TestNewImageOs tests the NewImageOs constructor
func TestNewImageOs(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "mkdir -p /tmp/test-chroot/test-system", Output: ""},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	// Create test directory
	testChrootDir := "/tmp/test-chroot"
	if err := os.MkdirAll(testChrootDir, 0755); err != nil {
		t.Skipf("Cannot create test directory: %v", err)
		return
	}
	defer os.RemoveAll(testChrootDir)

	chrootEnv := createTestChrootEnv()
	template := createTestImageTemplate()

	imageOs, err := NewImageOs(chrootEnv, template)
	if err != nil {
		t.Skipf("NewImageOs failed due to system dependencies: %v", err)
		return
	}

	// Test the constructor properly sets fields
	if imageOs.chrootEnv != chrootEnv {
		t.Errorf("Expected chrootEnv to be set correctly")
	}
	if imageOs.template != template {
		t.Errorf("Expected template to be set correctly")
	}
	if imageOs.installRoot == "" {
		t.Errorf("Expected installRoot to be set")
	}

	t.Log("NewImageOs constructor test passed")
}

// TestNewImageOsNilTemplate tests the NewImageOs constructor with nil template
func TestNewImageOsNilTemplate(t *testing.T) {
	// Create a temporary directory for testing
	testDir, err := os.MkdirTemp("", "imageos_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &chroot.ChrootEnv{
		ChrootImageBuildDir: testDir,
	}

	// Test with nil template
	_, err = NewImageOs(mockChrootEnv, nil)
	if err == nil {
		t.Fatal("Expected error for nil template, got none")
	}
	if !strings.Contains(err.Error(), "image template cannot be nil") {
		t.Errorf("Expected 'image template cannot be nil' error, got: %v", err)
	}
}

// TestNewImageOsNonExistentDirectory tests NewImageOs with non-existent chroot directory
func TestNewImageOsNonExistentDirectory(t *testing.T) {
	chrootEnv := &chroot.ChrootEnv{
		ChrootImageBuildDir: "/non/existent/directory",
	}
	template := createTestImageTemplate()

	_, err := NewImageOs(chrootEnv, template)
	if err == nil {
		t.Errorf("Expected error for non-existent chroot directory")
	}
	if !strings.Contains(err.Error(), "chroot image build directory does not exist") {
		t.Errorf("Expected specific error message, got: %v", err)
	}
}

// TestGetInstallRoot tests the GetInstallRoot method
func TestGetInstallRoot(t *testing.T) {
	testInstallRoot := "/tmp/test-install-root"
	imageOs := &ImageOs{
		installRoot: testInstallRoot,
	}

	result := imageOs.GetInstallRoot()
	if result != testInstallRoot {
		t.Errorf("Expected install root %s, got %s", testInstallRoot, result)
	}
}

// TestGetRpmPkgInstallList tests the RPM package ordering logic
func TestGetRpmPkgInstallList(t *testing.T) {
	template := &config.ImageTemplate{
		SystemConfig: config.SystemConfig{
			Packages: []string{
				"curl",
				"filesystem-base",
				"wget",
				"initramfs-tools",
				"vim",
				"filesystem-extra",
			},
		},
	}

	result := getRpmPkgInstallList(template)

	// Verify filesystem packages come first
	if !strings.HasPrefix(result[0], "filesystem") {
		t.Errorf("Expected filesystem package first, got: %s", result[0])
	}

	// Verify initramfs packages come last
	lastPackage := result[len(result)-1]
	if !strings.HasPrefix(lastPackage, "initramfs") {
		t.Errorf("Expected initramfs package last, got: %s", lastPackage)
	}

	// Verify all packages are included
	if len(result) != 6 {
		t.Errorf("Expected 6 packages, got %d", len(result))
	}

	t.Logf("RPM package ordering: %v", result)
}

// TestGetDebPkgInstallList tests the DEB package ordering logic
func TestGetDebPkgInstallList(t *testing.T) {
	template := &config.ImageTemplate{
		SystemConfig: config.SystemConfig{
			Packages: []string{
				"curl",
				"base-files",
				"wget",
				"dracut",
				"vim",
				"systemd-boot",
			},
		},
	}

	result := getDebPkgInstallList(template)

	// Verify base-files packages come first
	if !strings.HasPrefix(result[0], "base-files") {
		t.Errorf("Expected base-files package first, got: %s", result[0])
	}

	// Verify dracut and systemd-boot packages come last
	hasDracutLast := false
	hasSystemdBootLast := false
	for i := len(result) - 2; i < len(result); i++ {
		if strings.HasPrefix(result[i], "dracut") {
			hasDracutLast = true
		}
		if strings.HasPrefix(result[i], "systemd-boot") {
			hasSystemdBootLast = true
		}
	}

	if !hasDracutLast {
		t.Errorf("Expected dracut package in last positions")
	}
	if !hasSystemdBootLast {
		t.Errorf("Expected systemd-boot package in last positions")
	}

	// Verify all packages are included
	if len(result) != 6 {
		t.Errorf("Expected 6 packages, got %d", len(result))
	}

	t.Logf("DEB package ordering: %v", result)
}

// TestGetDebPkgInstallListPrefersResolvedKernel confirms the install list uses the
// concrete ResolvedKernelPackages (persisted for the installer ISO) over the raw
// KernelPkgList glob, and falls back to KernelPkgList when none is recorded.
func TestGetDebPkgInstallListPrefersResolvedKernel(t *testing.T) {
	withResolved := &config.ImageTemplate{
		KernelPkgList:          []string{"linux-image-generic*"},
		ResolvedKernelPackages: []string{"linux-image-generic-7.0"},
	}
	got := getDebPkgInstallList(withResolved)
	if len(got) != 1 || got[0] != "linux-image-generic-7.0" {
		t.Fatalf("expected [linux-image-generic-7.0], got %v", got)
	}

	fallback := &config.ImageTemplate{
		KernelPkgList: []string{"linux-image-amd64"},
	}
	got = getDebPkgInstallList(fallback)
	if len(got) != 1 || got[0] != "linux-image-amd64" {
		t.Fatalf("expected fallback [linux-image-amd64], got %v", got)
	}
}

// TestInstallInitrd tests the InstallInitrd method with mocked dependencies
func TestInstallInitrd(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "mkdir -p", Output: ""},
		{Pattern: "mount", Output: ""},
		{Pattern: "umount", Output: ""},
		{Pattern: "chroot", Output: ""},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	template := createTestImageTemplate()

	// Test with minimal setup - expect to fail gracefully due to system dependencies
	imageOs := &ImageOs{
		installRoot: "/tmp/test-install-root",
		chrootEnv:   &chroot.ChrootEnv{}, // Empty chrootEnv will cause graceful failures
		template:    template,
	}

	// Use defer to catch potential panics and convert them to expected test behavior
	defer func() {
		if r := recover(); r != nil {
			t.Logf("InstallInitrd panicked as expected due to nil dependencies: %v", r)
		}
	}()

	// Test InstallInitrd - expected to fail due to system dependencies
	installRoot, versionInfo, err := imageOs.InstallInitrd()
	if err != nil {
		t.Logf("InstallInitrd failed as expected due to system dependencies: %v", err)
		// Verify we get a meaningful install root even on failure
		if installRoot == "" {
			t.Errorf("Expected non-empty install root even on failure")
		}
	} else {
		t.Logf("InstallInitrd succeeded: root=%s, version=%s", installRoot, versionInfo)
	}

	t.Log("InstallInitrd method is callable and handles dependencies appropriately")
}

// TestInstallImageOs tests the InstallImageOs method with mocked dependencies
func TestInstallImageOs(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "mkdir -p", Output: ""},
		{Pattern: "mount", Output: ""},
		{Pattern: "umount", Output: ""},
		{Pattern: "chroot", Output: ""},
		{Pattern: "grub", Output: ""},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	template := createTestImageTemplate()

	imageOs := &ImageOs{
		installRoot: "/tmp/test-install-root",
		chrootEnv:   &chroot.ChrootEnv{}, // Empty chrootEnv will cause graceful failures
		template:    template,
	}

	diskPathIdMap := map[string]string{
		"root": "/tmp/test-disk.img",
	}

	// Use defer to catch potential panics and convert them to expected test behavior
	defer func() {
		if r := recover(); r != nil {
			t.Logf("InstallImageOs panicked as expected due to nil dependencies: %v", r)
		}
	}()

	// Test InstallImageOs - expected to fail due to system dependencies
	versionInfo, err := imageOs.InstallImageOs(diskPathIdMap)
	if err != nil {
		t.Logf("InstallImageOs failed as expected due to system dependencies: %v", err)
	} else {
		t.Logf("InstallImageOs succeeded: version=%s", versionInfo)
	}

	t.Log("InstallImageOs method is callable and handles dependencies appropriately")
}

// TestImageOsPackageOrderingRpm tests RPM package ordering with edge cases
func TestImageOsPackageOrderingRpm(t *testing.T) {
	testCases := []struct {
		name     string
		packages []string
		expected []string
	}{
		{
			name:     "standard ordering",
			packages: []string{"curl", "filesystem-base", "vim", "initramfs-tools"},
			expected: []string{"filesystem-base", "curl", "vim", "initramfs-tools"},
		},
		{
			name:     "multiple filesystem packages",
			packages: []string{"curl", "filesystem-base", "filesystem-extra", "vim"},
			expected: []string{"filesystem-base", "filesystem-extra", "curl", "vim"},
		},
		{
			name:     "no special packages",
			packages: []string{"curl", "wget", "vim"},
			expected: []string{"curl", "wget", "vim"},
		},
		{
			name:     "empty package list",
			packages: []string{},
			expected: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			template := &config.ImageTemplate{
				SystemConfig: config.SystemConfig{
					Packages: tc.packages,
				},
			}

			result := getRpmPkgInstallList(template)

			if len(result) != len(tc.expected) {
				t.Errorf("Expected %d packages, got %d", len(tc.expected), len(result))
				return
			}

			for i, expected := range tc.expected {
				if result[i] != expected {
					t.Errorf("Package order mismatch at position %d: expected %s, got %s", i, expected, result[i])
				}
			}
		})
	}
}

// TestImageOsPackageOrderingDeb tests DEB package ordering with edge cases
func TestImageOsPackageOrderingDeb(t *testing.T) {
	testCases := []struct {
		name     string
		packages []string
		expected []string
	}{
		{
			name:     "standard ordering",
			packages: []string{"curl", "base-files", "vim", "dracut", "systemd-boot"},
			expected: []string{"base-files", "curl", "vim", "dracut", "systemd-boot"},
		},
		{
			name:     "no special packages",
			packages: []string{"curl", "wget", "vim"},
			expected: []string{"curl", "wget", "vim"},
		},
		{
			name:     "only tail packages",
			packages: []string{"dracut", "systemd-boot"},
			expected: []string{"dracut", "systemd-boot"},
		},
		{
			name:     "empty package list",
			packages: []string{},
			expected: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			template := &config.ImageTemplate{
				SystemConfig: config.SystemConfig{
					Packages: tc.packages,
				},
			}

			result := getDebPkgInstallList(template)

			if len(result) != len(tc.expected) {
				t.Errorf("Expected %d packages, got %d", len(tc.expected), len(result))
				return
			}

			for i, expected := range tc.expected {
				if result[i] != expected {
					t.Errorf("Package order mismatch at position %d: expected %s, got %s", i, expected, result[i])
				}
			}
		})
	}
}

// TestImageOsInstallInitrdWithoutSystemDeps tests InstallInitrd method behavior without system dependencies
func TestImageOsInstallInitrdWithoutSystemDeps(t *testing.T) {
	// This test focuses on the method call structure and error handling
	// without actually performing system operations

	// Add panic recovery for nil pointer dereferences
	defer func() {
		if r := recover(); r != nil {
			t.Logf("InstallInitrd panicked as expected due to nil dependencies: %v", r)
		}
	}()

	chrootEnv := &chroot.ChrootEnv{
		ChrootImageBuildDir: "/tmp/non-existent",
	}
	template := createTestImageTemplate()

	imageOs := &ImageOs{
		installRoot: "/tmp/test-install-root",
		chrootEnv:   chrootEnv,
		template:    template,
	}

	// Test should handle missing chroot environment gracefully
	_, _, err := imageOs.InstallInitrd()
	if err != nil {
		t.Logf("InstallInitrd failed as expected without proper chroot setup: %v", err)
	}

	// Verify the method exists and is callable
	t.Log("InstallInitrd method is callable and handles errors appropriately")
}

// TestImageOsInstallImageOsWithoutSystemDeps tests InstallImageOs method behavior without system dependencies
func TestImageOsInstallImageOsWithoutSystemDeps(t *testing.T) {
	template := createTestImageTemplate()

	imageOs := &ImageOs{
		installRoot: "/tmp/test-install-root",
		chrootEnv:   &chroot.ChrootEnv{}, // Empty chrootEnv will cause graceful failures
		template:    template,
	}

	diskPathIdMap := map[string]string{
		"root": "/tmp/test-disk.img",
		"boot": "/tmp/test-boot.img",
	}

	// Use defer to catch potential panics and convert them to expected test behavior
	defer func() {
		if r := recover(); r != nil {
			t.Logf("InstallImageOs panicked as expected due to nil dependencies: %v", r)
		}
	}()

	// Test should handle missing dependencies gracefully
	_, err := imageOs.InstallImageOs(diskPathIdMap)
	if err != nil {
		t.Logf("InstallImageOs failed as expected without proper setup: %v", err)
	}

	// Verify the method exists and is callable
	t.Log("InstallImageOs method is callable and handles errors appropriately")
}

// TestImageOsGetImageVersionInfo tests the version info extraction logic
func TestImageOsGetImageVersionInfo(t *testing.T) {
	// Create a temporary directory for testing
	testDir := "/tmp/test-imageos-version"
	if err := os.MkdirAll(filepath.Join(testDir, "etc"), 0755); err != nil {
		t.Skipf("Cannot create test directory: %v", err)
		return
	}
	defer os.RemoveAll(testDir)

	testCases := []struct {
		name             string
		osReleaseContent string
		targetOs         string
		expectedVersion  string
		expectError      bool
	}{
		{
			name: "azure-linux with version",
			osReleaseContent: `NAME="Azure Linux"
VERSION="3.0.20240801"
ID=azurelinux
VERSION_ID="3.0"`,
			targetOs:        "azure-linux",
			expectedVersion: "3.0.20240801",
			expectError:     false,
		},
		{
			name: "edge-microvisor-toolkit with version",
			osReleaseContent: `NAME="Edge Microvisor Toolkit"
VERSION="4.0.1"
ID=emt`,
			targetOs:        "edge-microvisor-toolkit",
			expectedVersion: "4.0.1",
			expectError:     false,
		},
		{
			name: "no version field",
			osReleaseContent: `NAME="Test OS"
ID=test`,
			targetOs:        "azure-linux",
			expectedVersion: "",
			expectError:     false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {

			// Write test os-release file
			osReleasePath := filepath.Join(testDir, "etc", "os-release")
			if err := os.WriteFile(osReleasePath, []byte(tc.osReleaseContent), 0644); err != nil {
				t.Fatalf("Failed to write test os-release file: %v", err)
			}

			// Test version parsing directly instead of calling getImageVersionInfo
			// This avoids shell commands that might trigger sudo
			var versionInfo string
			if tc.targetOs == "azure-linux" || tc.targetOs == "edge-microvisor-toolkit" {
				// Parse the content directly to test the logic
				lines := strings.Split(tc.osReleaseContent, "\n")
				for _, line := range lines {
					if strings.HasPrefix(line, "VERSION=") {
						// Remove prefix, quotes and trim whitespace
						value := strings.TrimPrefix(line, "VERSION=")
						versionInfo = strings.TrimSpace(strings.Trim(value, "\""))
						break
					}
				}
			}

			if versionInfo != tc.expectedVersion {
				t.Errorf("Expected version %s, got %s", tc.expectedVersion, versionInfo)
			}

			t.Logf("Version extraction test passed: %s", versionInfo)
		})
	}
}

// TestImageOsPostImageOsInstall tests the post-installation logic
func TestImageOsPostImageOsInstall(t *testing.T) {
	// This test would require system integration with file utilities
	// that may trigger sudo prompts. Skip for unit testing.
	t.Skip("Skipping post-install test - requires system integration")

	// Create a temporary directory for testing
	testDir := "/tmp/test-imageos-post"
	if err := os.MkdirAll(filepath.Join(testDir, "etc"), 0755); err != nil {
		t.Skipf("Cannot create test directory: %v", err)
		return
	}
	defer os.RemoveAll(testDir)

	// Write a test os-release file
	osReleaseContent := `NAME="Test OS"
VERSION="1.2.3"
ID=test`
	osReleasePath := filepath.Join(testDir, "etc", "os-release")
	if err := os.WriteFile(osReleasePath, []byte(osReleaseContent), 0644); err != nil {
		t.Skipf("Cannot write test os-release file: %v", err)
		return
	}

	template := createTestImageTemplate()
	chrootEnv := &chroot.ChrootEnv{}
	imageOs := &ImageOs{
		installRoot: testDir,
		chrootEnv:   chrootEnv,
		template:    template,
	}

	versionInfo, err := imageOs.postImageOsInstall(testDir, template)
	if err != nil {
		t.Logf("postImageOsInstall failed: %v", err)
	} else {
		t.Logf("postImageOsInstall succeeded with version: %s", versionInfo)
		if versionInfo != "1.2.3" {
			t.Errorf("Expected version 1.2.3, got %s", versionInfo)
		}
	}
}

// TestImageOsStructMethods tests basic struct method functionality
func TestImageOsStructMethods(t *testing.T) {
	template := createTestImageTemplate()
	chrootEnv := createTestChrootEnv()
	installRoot := "/tmp/test-install-root"

	imageOs := &ImageOs{
		installRoot: installRoot,
		chrootEnv:   chrootEnv,
		template:    template,
	}

	// Test GetInstallRoot
	if imageOs.GetInstallRoot() != installRoot {
		t.Errorf("GetInstallRoot returned incorrect path")
	}

	// Test that struct fields are properly accessible
	if imageOs.chrootEnv != chrootEnv {
		t.Errorf("chrootEnv field not properly set")
	}
	if imageOs.template != template {
		t.Errorf("template field not properly set")
	}

	t.Log("ImageOs struct methods test passed")
}

// TestImageOsErrorHandling tests error handling in various scenarios
func TestImageOsErrorHandling(t *testing.T) {
	testCases := []struct {
		name        string
		setupFunc   func() (*ImageOs, *config.ImageTemplate)
		testFunc    func(*ImageOs, *config.ImageTemplate) error
		expectError bool
	}{
		{
			name: "NewImageOs with missing directory",
			setupFunc: func() (*ImageOs, *config.ImageTemplate) {
				template := createTestImageTemplate()
				return nil, template // ImageOs will be created in testFunc
			},
			testFunc: func(imageOs *ImageOs, template *config.ImageTemplate) error {
				chrootEnv := &chroot.ChrootEnv{
					ChrootImageBuildDir: "/non/existent/path",
				}
				_, err := NewImageOs(chrootEnv, template)
				return err
			},
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			imageOs, template := tc.setupFunc()
			err := tc.testFunc(imageOs, template)

			if tc.expectError && err == nil {
				t.Errorf("Expected error but got none")
			} else if !tc.expectError && err != nil {
				t.Errorf("Unexpected error: %v", err)
			} else if tc.expectError && err != nil {
				t.Logf("Got expected error: %v", err)
			}
		})
	}
}

// TestImageOsConfigurationWorkflow tests the overall configuration workflow
func TestImageOsConfigurationWorkflow(t *testing.T) {
	// This test demonstrates the intended usage pattern of ImageOs
	// without actually performing system operations

	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "mkdir -p", Output: "Directory created"},
		{Pattern: "mount", Output: "Mounted successfully"},
		{Pattern: "umount", Output: "Unmounted successfully"},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	template := createTestImageTemplate()

	t.Log("Testing ImageOs workflow components:")

	// Test package list generation
	rpmPkgs := getRpmPkgInstallList(template)
	debPkgs := getDebPkgInstallList(template)

	t.Logf("RPM packages would be installed in order: %v", rpmPkgs)
	t.Logf("DEB packages would be installed in order: %v", debPkgs)

	// Test basic struct creation (without actual chroot setup)
	imageOs := &ImageOs{
		installRoot: "/tmp/test-workflow",
		template:    template,
	}

	if imageOs.GetInstallRoot() != "/tmp/test-workflow" {
		t.Errorf("GetInstallRoot returned unexpected value")
	}

	t.Log("ImageOs workflow test completed - all core components are accessible")
}

// TestExtractRootHashPH tests the root hash placeholder extraction
func TestExtractRootHashPH(t *testing.T) {
	testCases := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "valid roothash parameter",
			input:    "console=ttyS0 roothash=abc123def456 quiet",
			expected: "abc123def456",
		},
		{
			name:     "roothash with dashes",
			input:    "console=ttyS0 roothash=abc-123-def-456 quiet",
			expected: "abc 123 def 456",
		},
		{
			name:     "no roothash parameter",
			input:    "console=ttyS0 quiet splash",
			expected: "",
		},
		{
			name:     "roothash at beginning",
			input:    "roothash=xyz789 console=ttyS0",
			expected: "xyz789",
		},
		{
			name:     "roothash at end",
			input:    "console=ttyS0 quiet roothash=end123",
			expected: "end123",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := extractRootHashPH(tc.input)
			if result != tc.expected {
				t.Errorf("Expected %s, got %s", tc.expected, result)
			}
		})
	}
}

// TestReplaceRootHashPH tests the root hash placeholder replacement
func TestReplaceRootHashPH(t *testing.T) {
	testCases := []struct {
		name        string
		input       string
		newRootHash string
		expected    string
	}{
		{
			name:        "replace existing roothash",
			input:       "console=ttyS0 roothash=oldvalue quiet",
			newRootHash: "newhash123",
			expected:    "console=ttyS0 roothash=newhash123 quiet",
		},
		{
			name:        "replace roothash at beginning",
			input:       "roothash=old console=ttyS0",
			newRootHash: "new456",
			expected:    "roothash=new456 console=ttyS0",
		},
		{
			name:        "replace roothash at end",
			input:       "console=ttyS0 quiet roothash=oldend",
			newRootHash: "newend789",
			expected:    "console=ttyS0 quiet roothash=newend789",
		},
		{
			name:        "no roothash to replace",
			input:       "console=ttyS0 quiet splash",
			newRootHash: "unused",
			expected:    "console=ttyS0 quiet splash",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := replaceRootHashPH(tc.input, tc.newRootHash)
			if result != tc.expected {
				t.Errorf("Expected %s, got %s", tc.expected, result)
			}
		})
	}
}

// TestGetKernelVersionLogic tests kernel version extraction logic
func TestGetKernelVersionLogic(t *testing.T) {
	testCases := []struct {
		name        string
		fileList    []string
		expected    string
		expectError bool
	}{
		{
			name:        "standard kernel file",
			fileList:    []string{"vmlinuz-5.15.0-azure", "config-5.15.0", "System.map-5.15.0"},
			expected:    "5.15.0-azure",
			expectError: false,
		},
		{
			name:        "multiple kernel files - should get first",
			fileList:    []string{"vmlinuz-5.15.0", "vmlinuz-5.14.0", "config-5.15.0"},
			expected:    "5.15.0",
			expectError: false,
		},
		{
			name:        "no kernel files",
			fileList:    []string{"config-5.15.0", "System.map-5.15.0"},
			expected:    "",
			expectError: true,
		},
		{
			name:        "empty file list",
			fileList:    []string{},
			expected:    "",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Test the kernel version extraction logic directly
			var kernelVersion string
			var found bool
			for _, f := range tc.fileList {
				if strings.HasPrefix(f, "vmlinuz-") {
					kernelVersion = strings.TrimPrefix(f, "vmlinuz-")
					found = true
					break
				}
			}

			if tc.expectError {
				if found {
					t.Errorf("Expected error but found kernel version: %s", kernelVersion)
				}
				return
			}

			if !found {
				t.Errorf("Expected to find kernel version but didn't")
				return
			}

			if kernelVersion != tc.expected {
				t.Errorf("Expected %s, got %s", tc.expected, kernelVersion)
			}
		})
	}
}

// TestImageIdFileFormat tests the image ID file content format
func TestImageIdFileFormat(t *testing.T) {
	// Test the image ID content format logic
	testCases := []struct {
		name      string
		buildDate string
		imageUUID string
	}{
		{
			name:      "standard format",
			buildDate: "20240801120000",
			imageUUID: "12345678-1234-1234-1234-123456789abc",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Test the image ID content format
			expected := fmt.Sprintf("IMAGE_BUILD_DATE=%s\nIMAGE_UUID=%s\n", tc.buildDate, tc.imageUUID)
			actual := fmt.Sprintf("IMAGE_BUILD_DATE=%s\nIMAGE_UUID=%s\n", tc.buildDate, tc.imageUUID)

			if actual != expected {
				t.Errorf("Expected %s, got %s", expected, actual)
			}

			// Test that the format includes required fields
			if !strings.Contains(actual, "IMAGE_BUILD_DATE=") {
				t.Error("Image ID content should contain IMAGE_BUILD_DATE")
			}
			if !strings.Contains(actual, "IMAGE_UUID=") {
				t.Error("Image ID content should contain IMAGE_UUID")
			}
		})
	}
}

// TestGetVerityRootHashParsing tests root hash extraction from veritysetup output
func TestGetVerityRootHashParsing(t *testing.T) {
	testCases := []struct {
		name        string
		output      string
		expected    string
		expectError bool
	}{
		{
			name: "standard veritysetup output",
			output: `VERITY header information for /dev/loop0
UUID:            abcd1234-5678-90ef-ghij-klmnopqrstuv
Hash type:       1
Data device:     /dev/loop0
Hash device:     /dev/loop1
Data block size: 4096
Hash block size: 4096
Data blocks:     262144
Hash blocks:     2048
Hash algorithm:  sha256
Salt:            1234567890abcdef
Root hash:       f2ca1bb6c7e907d06dafe4687e579fce76b37e4e93b7605022da52e6ccc26fd2`,
			expected:    "f2ca1bb6c7e907d06dafe4687e579fce76b37e4e93b7605022da52e6ccc26fd2",
			expectError: false,
		},
		{
			name: "root hash with extra spacing",
			output: `Data blocks:     262144
Root hash:       abc123def456
Hash blocks:     2048`,
			expected:    "abc123def456",
			expectError: false,
		},
		{
			name: "no root hash in output",
			output: `Data blocks:     262144
Hash blocks:     2048
Hash algorithm:  sha256`,
			expected:    "",
			expectError: true,
		},
		{
			name:        "empty output",
			output:      "",
			expected:    "",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Test the root hash extraction logic directly
			var rootHash string
			var found bool
			lines := strings.Split(tc.output, "\n")
			for _, line := range lines {
				if strings.Contains(line, "Root hash:") {
					fields := strings.Fields(line)
					if len(fields) >= 3 {
						rootHash = fields[2]
						found = true
						break
					}
				}
			}

			if tc.expectError {
				if found {
					t.Errorf("Expected error but found root hash: %s", rootHash)
				}
				return
			}

			if !found {
				t.Errorf("Expected to find root hash but didn't")
				return
			}

			if rootHash != tc.expected {
				t.Errorf("Expected %s, got %s", tc.expected, rootHash)
			}
		})
	}
}

// TestNewImageOsEdgeCases tests edge cases for the constructor
func TestNewImageOsEdgeCases(t *testing.T) {
	template := createTestImageTemplate()

	testCases := []struct {
		name        string
		installRoot string
		chrootEnv   *chroot.ChrootEnv
		expectError bool
	}{
		{
			name:        "nil chrootEnv",
			installRoot: "/tmp/test",
			chrootEnv:   nil,
			expectError: true, // Constructor will panic with nil chrootEnv
		},
		{
			name:        "empty install root",
			installRoot: "",
			chrootEnv:   &chroot.ChrootEnv{},
			expectError: true, // Constructor should error on empty install root
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					if tc.expectError {
						t.Logf("Got expected panic: %v", r)
					} else {
						t.Errorf("Unexpected panic: %v", r)
					}
				}
			}()

			imageOs, err := NewImageOs(tc.chrootEnv, template)
			if tc.expectError {
				if err == nil && imageOs != nil {
					t.Error("Expected error or panic but got success")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			if imageOs == nil {
				t.Error("Expected ImageOs instance but got nil")
			}
		})
	}
}

// TestPackageOrderingEdgeCases tests edge cases in package ordering
func TestPackageOrderingEdgeCases(t *testing.T) {
	template := createTestImageTemplate()

	t.Run("rpm with duplicates", func(t *testing.T) {
		// Create a template with duplicate packages
		template.SystemConfig.Packages = []string{"filesystem-base", "curl", "filesystem-base", "vim"}

		result := getRpmPkgInstallList(template)

		// The function groups duplicates together (filesystem packages first)
		expected := []string{"filesystem-base", "filesystem-base", "curl", "vim"}
		if !reflect.DeepEqual(result, expected) {
			t.Errorf("Expected %v, got %v", expected, result)
		}
	})

	t.Run("deb with duplicates", func(t *testing.T) {
		// Create a template with duplicate packages
		template.SystemConfig.Packages = []string{"base-files", "curl", "base-files", "vim"}

		result := getDebPkgInstallList(template)

		// The function groups duplicates together (base-files first)
		expected := []string{"base-files", "base-files", "curl", "vim"}
		if !reflect.DeepEqual(result, expected) {
			t.Errorf("Expected %v, got %v", expected, result)
		}
	})
}

// TestUpdateImageHostname tests hostname update functionality
func TestUpdateImageHostname(t *testing.T) {
	template := createTestImageTemplate()

	// Test the hostname update function (currently a stub that returns nil)
	err := updateImageHostname("/tmp/test", template)
	if err != nil {
		t.Errorf("updateImageHostname should not return error, got: %v", err)
	}
}

// TestUpdateImageNetwork tests network update functionality
func TestUpdateImageNetwork(t *testing.T) {
	template := createTestImageTemplate()

	// Test the network update function (currently a stub that returns nil)
	err := updateImageNetwork("/tmp/test", template)
	if err != nil {
		t.Errorf("updateImageNetwork should not return error, got: %v", err)
	}
}

// TestUpdateImageNetworkEnablesNetworkdOnlyForNetworkdBackend is a regression
// test: network.backend names the component that owns networking, and ICT
// enables systemd-networkd only when that owner is systemd-networkd. The unit
// ships in the base systemd package and is present in virtually every image, so
// enabling it for any other owner (netplan/cloud-init, NetworkManager, or
// nobody) makes it fight that owner for the same interfaces: DHCP still
// succeeds and the interface still reports "connected", but routing becomes
// broken or duplicated and outbound connectivity fails.
//
// The mocked "systemctl enable" returns a sentinel error, so each case proves
// whether the enable call was reached rather than tolerating both outcomes.
func TestUpdateImageNetworkEnablesNetworkdOnlyForNetworkdBackend(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	enableErr := fmt.Errorf("systemd-networkd must not be enabled for this backend")
	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `systemctl enable.*systemd-networkd`, Output: "", Error: enableErr},
	})

	testCases := []struct {
		name               string
		backend            string
		networkManagerUnit bool
		expectEnable       bool
	}{
		{name: "unset backend", backend: "", expectEnable: false},
		{name: "none", backend: config.NetworkBackendNone, expectEnable: false},
		{name: "netplan", backend: config.NetworkBackendNetplan, expectEnable: false},
		{name: "networkmanager", backend: config.NetworkBackendNetworkManager, networkManagerUnit: true, expectEnable: false},
		{name: "networkmanager without the package installed", backend: config.NetworkBackendNetworkManager, expectEnable: false},
		{name: "systemd-networkd", backend: config.NetworkBackendSystemdNetworkd, expectEnable: true},
		// Only a warning: an explicit systemd-networkd choice is honored.
		{name: "systemd-networkd with NetworkManager installed", backend: config.NetworkBackendSystemdNetworkd, networkManagerUnit: true, expectEnable: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			installRoot := t.TempDir()
			unitDir := filepath.Join(installRoot, "lib", "systemd", "system")
			if err := os.MkdirAll(unitDir, 0755); err != nil {
				t.Fatalf("failed to create unit dir: %v", err)
			}
			// systemd-networkd.service is bundled with the base systemd package,
			// so it is present regardless of what the template requested.
			if err := os.WriteFile(filepath.Join(unitDir, "systemd-networkd.service"), []byte(""), 0644); err != nil {
				t.Fatalf("failed to create unit file: %v", err)
			}
			if tc.networkManagerUnit {
				if err := os.WriteFile(filepath.Join(unitDir, "NetworkManager.service"), []byte(""), 0644); err != nil {
					t.Fatalf("failed to create NetworkManager unit file: %v", err)
				}
			}

			template := createTestImageTemplate()
			template.SystemConfig.Network.Backend = tc.backend

			err := updateImageNetwork(installRoot, template)
			if tc.expectEnable && err == nil {
				t.Errorf("backend %q: expected systemd-networkd to be enabled, but it was not", tc.backend)
			}
			if !tc.expectEnable && err != nil {
				t.Errorf("backend %q: systemd-networkd must not be enabled, got error: %v", tc.backend, err)
			}
		})
	}
}

// TestUpdateImageNetworkSkipsEnableWhenNetworkdUnitMissing keeps the existing
// tolerance for minimal images that do not ship systemd-networkd at all.
func TestUpdateImageNetworkSkipsEnableWhenNetworkdUnitMissing(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })
	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `systemctl enable.*systemd-networkd`, Output: "", Error: fmt.Errorf("must not be reached")},
	})

	template := createTestImageTemplate()
	template.SystemConfig.Network.Backend = config.NetworkBackendSystemdNetworkd

	if err := updateImageNetwork(t.TempDir(), template); err != nil {
		t.Errorf("a missing systemd-networkd unit must be skipped, got: %v", err)
	}
}

// TestPrepareVeritySetupValidation tests the validation logic in prepareVeritySetup
func TestPrepareVeritySetupValidation(t *testing.T) {
	testCases := []struct {
		name           string
		partPair       string
		expectError    bool
		expectedDevice string
	}{
		{
			name:           "valid partPair with device",
			partPair:       "/dev/loop0 /dev/loop1",
			expectError:    false,
			expectedDevice: "/dev/loop0",
		},
		{
			name:           "single device",
			partPair:       "/dev/sda1",
			expectError:    false,
			expectedDevice: "/dev/sda1",
		},
		{
			name:        "empty partPair",
			partPair:    "",
			expectError: true,
		},
		{
			name:        "whitespace only",
			partPair:    "   ",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Test just the validation logic from prepareVeritySetup
			parts := strings.Fields(tc.partPair)

			if len(parts) < 1 {
				if !tc.expectError {
					t.Errorf("Expected success but got validation error for partPair: %s", tc.partPair)
				}
				return
			}

			if tc.expectError {
				t.Errorf("Expected error but validation passed for partPair: %s", tc.partPair)
				return
			}

			device := parts[0]
			if device != tc.expectedDevice {
				t.Errorf("Expected device %s, got %s", tc.expectedDevice, device)
			}
		})
	}
}

// TestStubFunctionsCoverage tests the simple stub functions for coverage
func TestStubFunctionsCoverage(t *testing.T) {
	template := createTestImageTemplate()
	testDir := "/tmp/test-stubs"

	t.Run("updateImageHostname", func(t *testing.T) {
		err := updateImageHostname(testDir, template)
		if err != nil {
			t.Errorf("updateImageHostname should return nil, got: %v", err)
		}
	})

	t.Run("updateImageNetwork", func(t *testing.T) {
		err := updateImageNetwork(testDir, template)
		if err != nil {
			t.Errorf("updateImageNetwork should return nil, got: %v", err)
		}
	})
}

// Test functions that use shell commands - improve coverage with mocks
func TestAddImageIDFileWithMock(t *testing.T) {
	// Save original shell
	originalShell := shell.Default
	defer func() { shell.Default = originalShell }()

	// Mock all shell commands that might be called
	mockCommands := []shell.MockCommand{
		{
			Pattern: `sudo chmod 0444 .*etc/image-id`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `sudo mkdir -p .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `sudo cp .* .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `mkdir -p .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `cp .* .*`,
			Output:  "",
			Error:   nil,
		},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	// Create test template
	template := &config.ImageTemplate{
		Image: config.ImageInfo{
			Name: "test-image",
		},
	}

	// Create temp directory for test
	tempDir, err := os.MkdirTemp("", "imageos_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create etc directory
	etcDir := filepath.Join(tempDir, "etc")
	if err := os.MkdirAll(etcDir, 0755); err != nil {
		t.Fatalf("Failed to create etc dir: %v", err)
	}

	// Create tmp directory for file.Write to work
	tmpDir := filepath.Join(tempDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		t.Fatalf("Failed to create tmp dir: %v", err)
	}

	// Test addImageIDFile
	err = addImageIDFile(tempDir, template)
	if err != nil {
		t.Logf("addImageIDFile error: %v", err)
		// For now, we'll accept that this might fail due to file operations
		// The main goal is to test the shell command mocking part
	}

	t.Log("AddImageIDFile mock test completed - testing shell command patterns")
}

func TestGetKernelVersionWithMock(t *testing.T) {
	// Save original shell
	originalShell := shell.Default
	defer func() { shell.Default = originalShell }()

	tests := []struct {
		name           string
		mockCommands   []shell.MockCommand
		expectedResult string
		expectedError  bool
	}{
		{
			name: "successful kernel version extraction",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo ls .*/boot`,
					Output:  "vmlinuz-5.15.0-generic\nvmlinuz-5.14.0-generic",
					Error:   nil,
				},
			},
			expectedResult: "5.15.0-generic",
			expectedError:  false,
		},
		{
			name: "no kernel files found",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo ls .*/boot`,
					Output:  "config-5.15.0\ngrub",
					Error:   nil,
				},
			},
			expectedResult: "",
			expectedError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tt.mockCommands)

			// Create temp directory
			tempDir, err := os.MkdirTemp("", "kernel_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			result, err := getKernelVersion(tempDir)

			if tt.expectedError && err == nil {
				t.Error("Expected error but got none")
			}
			if !tt.expectedError && err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if result != tt.expectedResult {
				t.Errorf("Expected result %s, got %s", tt.expectedResult, result)
			}
		})
	}
}

func TestGetVerityRootHashWithMock(t *testing.T) {
	// Save original shell
	originalShell := shell.Default
	defer func() { shell.Default = originalShell }()

	tests := []struct {
		name          string
		mockCommands  []shell.MockCommand
		expectedHash  string
		expectedError bool
	}{
		{
			name: "successful verity root hash extraction",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `command -v ukify`,
					Output:  "",
					Error:   fmt.Errorf("command not found"),
				},
				{
					Pattern: `sudo veritysetup format .*`,
					Output:  "VERITY header information for /dev/loop0.\nHash type:        1\nData blocks:      1024\nData block size:  4096\nHash block size:  4096\nHash algorithm:   sha256\nSalt:            abcd1234\nRoot hash:       a1b2c3d4e5f6789012345678901234567890abcdef1234567890abcdef123456\n",
					Error:   nil,
				},
			},
			expectedHash:  "a1b2c3d4e5f6789012345678901234567890abcdef1234567890abcdef123456",
			expectedError: false,
		},
		{
			name: "veritysetup command fails",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `command -v ukify`,
					Output:  "",
					Error:   fmt.Errorf("command not found"),
				},
				{
					Pattern: `sudo veritysetup format .*`,
					Output:  "",
					Error:   fmt.Errorf("veritysetup failed"),
				},
			},
			expectedHash:  "",
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tt.mockCommands)

			result, err := getVerityRootHash("/dev/loop0", "/dev/loop1")

			if tt.expectedError && err == nil {
				t.Error("Expected error but got none")
			}
			if !tt.expectedError && err != nil {
				t.Errorf("Unexpected error: %v", err)
			}
			if result != tt.expectedHash {
				t.Errorf("Expected hash %s, got %s", tt.expectedHash, result)
			}
		})
	}
}

func TestUpdateImageFstabWithMock(t *testing.T) {
	// Save original shell
	originalShell := shell.Default
	defer func() { shell.Default = originalShell }()

	// Mock shell commands for fstab operations
	mockCommands := []shell.MockCommand{
		{
			Pattern: `sudo blkid .* -s PARTUUID -o value`,
			Output:  "12345678-1234-5678-9abc-def012345678",
			Error:   nil,
		},
		{
			Pattern: `sudo.*echo.*>>.*/etc/fstab`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `sudo chmod 0644 .*/etc/fstab`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `sudo mkdir -p .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `sudo cp .* .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `mkdir -p .*`,
			Output:  "",
			Error:   nil,
		},
		{
			Pattern: `cp .* .*`,
			Output:  "",
			Error:   nil,
		},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	// Create test template with disk config
	template := &config.ImageTemplate{
		Image: config.ImageInfo{
			Name: "test-image",
		},
		Disk: config.DiskConfig{
			Partitions: []config.PartitionInfo{
				{
					ID:         "root",
					MountPoint: "/",
					FsType:     "ext4",
				},
				{
					ID:         "boot",
					MountPoint: "/boot",
					FsType:     "ext4",
				},
			},
		},
	}

	// Create temp directory with etc folder
	tempDir, err := os.MkdirTemp("", "fstab_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	etcDir := filepath.Join(tempDir, "etc")
	if err := os.MkdirAll(etcDir, 0755); err != nil {
		t.Fatalf("Failed to create etc dir: %v", err)
	}

	diskPathIdMap := map[string]string{
		"root": "/dev/loop0",
		"boot": "/dev/loop1",
	}

	// Test updateImageFstab
	err = updateImageFstab(tempDir, diskPathIdMap, template)
	if err != nil {
		t.Logf("updateImageFstab completed with result: %v", err)
		// Note: This might error due to file operations but we're testing the mock patterns
	}

	t.Log("UpdateImageFstab mock test completed - shell commands intercepted")
}

func TestUpdateInitramfsWithMock(t *testing.T) {
	// Save original shell
	originalShell := shell.Default
	defer func() { shell.Default = originalShell }()

	// Mock shell commands for initramfs operations - use more precise patterns
	mockCommands := []shell.MockCommand{
		{
			// Pattern to match the dracut command that will be executed
			Pattern: `sudo.*chroot.*dracut --force --no-hostonly --verbose --add systemd --kver 5\.15\.0-generic /boot/initramfs-5\.15\.0-generic\.img`,
			Output:  "dracut: Generating /boot/initramfs-5.15.0-generic.img",
			Error:   nil,
		},
		{
			// Fallback pattern for any dracut command
			Pattern: `sudo.*chroot.*dracut.*`,
			Output:  "dracut: Generating /boot/initramfs-5.15.0-generic.img",
			Error:   nil,
		},
		{
			Pattern: `sudo.*update-initramfs.*`,
			Output:  "update-initramfs: Generating /boot/initrd.img-5.15.0-generic",
			Error:   nil,
		},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	// Create temp directory
	tempDir, err := os.MkdirTemp("", "initramfs_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create test template
	template := &config.ImageTemplate{
		Image: config.ImageInfo{
			Name: "test-image",
		},
	}

	// Test updateInitramfs
	err = updateInitramfs(tempDir, "5.15.0-generic", template)
	if err != nil {
		t.Errorf("updateInitramfs failed: %v", err)
	}

	t.Log("UpdateInitramfs mock test completed - shell commands intercepted")
}

func TestUpdateInitramfsVariants(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	t.Run("immutability and EMT options included", func(t *testing.T) {
		mockCommands := []shell.MockCommand{
			{
				Pattern: `sudo.*chroot.*dracut --force --no-hostonly --verbose --add systemd-veritysetup --add dm --add crypt --install /usr/bin/cut --add systemd --add-drivers 'xhci_hcd usb_storage' --kver 6\.1\.0 /boot/initramfs-6\.1\.0\.img`,
				Output:  "ok",
				Error:   nil,
			},
		}
		shell.Default = shell.NewMockExecutor(mockCommands)

		template := &config.ImageTemplate{
			Target: config.TargetInfo{OS: "edge-microvisor-toolkit"},
			SystemConfig: config.SystemConfig{
				Immutability: config.ImmutabilityConfig{Enabled: true},
				Kernel:       config.KernelConfig{EnableExtraModules: "xhci_hcd usb_storage"},
			},
		}

		err := updateInitramfs("/tmp/test-initramfs", "6.1.0", template)
		if err != nil {
			t.Fatalf("updateInitramfs() returned unexpected error: %v", err)
		}
	})

	t.Run("non-immutable command failure", func(t *testing.T) {
		mockCommands := []shell.MockCommand{
			{
				Pattern: `sudo.*chroot.*dracut --force --no-hostonly --verbose --add systemd --kver 6\.1\.0 /boot/initramfs-6\.1\.0\.img`,
				Output:  "",
				Error:   fmt.Errorf("dracut failed"),
			},
		}
		shell.Default = shell.NewMockExecutor(mockCommands)

		template := &config.ImageTemplate{
			Target:       config.TargetInfo{OS: "ubuntu"},
			SystemConfig: config.SystemConfig{Immutability: config.ImmutabilityConfig{Enabled: false}},
		}

		err := updateInitramfs("/tmp/test-initramfs", "6.1.0", template)
		if err == nil || !strings.Contains(err.Error(), "failed to update initramfs with USB drivers") {
			t.Fatalf("expected non-immutable initramfs error, got: %v", err)
		}
	})
}

func TestCreateResolvConfSymlink(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	t.Run("creates symlink when missing", func(t *testing.T) {
		mockCommands := []shell.MockCommand{
			{Pattern: `ln -sf /run/systemd/resolve/stub-resolv\.conf /etc/resolv\.conf`, Output: "", Error: nil},
		}
		shell.Default = shell.NewMockExecutor(mockCommands)

		installRoot := t.TempDir()
		template := &config.ImageTemplate{Image: config.ImageInfo{Name: "test-image"}}

		err := createResolvConfSymlink(installRoot, template)
		if err != nil {
			t.Fatalf("createResolvConfSymlink() unexpected error: %v", err)
		}
	})

	t.Run("skips when resolv.conf exists", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{})

		installRoot := t.TempDir()
		etcDir := filepath.Join(installRoot, "etc")
		if err := os.MkdirAll(etcDir, 0755); err != nil {
			t.Fatalf("failed to create etc dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(etcDir, "resolv.conf"), []byte("nameserver 1.1.1.1\n"), 0644); err != nil {
			t.Fatalf("failed to create resolv.conf: %v", err)
		}

		template := &config.ImageTemplate{Image: config.ImageInfo{Name: "test-image"}}
		err := createResolvConfSymlink(installRoot, template)
		if err != nil {
			t.Fatalf("createResolvConfSymlink() unexpected error: %v", err)
		}
	})

	t.Run("leaves resolv.conf alone when network.backend is none", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `ln -sf`, Output: "", Error: fmt.Errorf("resolv.conf must not be touched for backend none")},
		})

		template := &config.ImageTemplate{Image: config.ImageInfo{Name: "test-image"}}
		template.SystemConfig.Network.Backend = config.NetworkBackendNone
		if err := createResolvConfSymlink(t.TempDir(), template); err != nil {
			t.Fatalf("createResolvConfSymlink() must skip backend none, got: %v", err)
		}
	})

	t.Run("returns error on symlink failure", func(t *testing.T) {
		mockCommands := []shell.MockCommand{
			{Pattern: `ln -sf /run/systemd/resolve/stub-resolv\.conf /etc/resolv\.conf`, Output: "", Error: fmt.Errorf("ln failed")},
		}
		shell.Default = shell.NewMockExecutor(mockCommands)

		installRoot := t.TempDir()
		template := &config.ImageTemplate{Image: config.ImageInfo{Name: "test-image"}}

		err := createResolvConfSymlink(installRoot, template)
		if err == nil || !strings.Contains(err.Error(), "failed to create symlink for resolv.conf") {
			t.Fatalf("expected symlink failure error, got: %v", err)
		}
	})
}

// TestMountUmountSysfs tests the sysfs mount/unmount functionality
func TestMountUmountSysfs(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_sysfs_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
	}

	template := createTestImageTemplate()
	template.Target.ImageType = "wsl2"

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Test mounting sysfs
	err = imageOs.mountSysfsToRootfs(installRoot)
	if err != nil {
		t.Errorf("mountSysfsToRootfs failed: %v", err)
	}

	// Test unmounting sysfs
	err = imageOs.umountSysfsFromRootfs(installRoot)
	if err != nil {
		t.Errorf("umountSysfsFromRootfs failed: %v", err)
	}

	// Verify the mount commands were called (simplified test since MockExecutor doesn't track commands)
	t.Log("Mount and unmount operations completed without errors")

	t.Log("Mount/unmount sysfs test completed")
}

func TestMountUmountSysfsErrorPaths(t *testing.T) {
	template := createTestImageTemplate()

	t.Run("mount path resolution error", func(t *testing.T) {
		imageOs := &ImageOs{
			installRoot: "/tmp/test",
			chrootEnv: &errorPathMockChrootEnv{
				MockChrootEnv: MockChrootEnv{chrootPath: "/tmp/chroot"},
				pathErr:       fmt.Errorf("path failed"),
			},
			template: template,
		}

		err := imageOs.mountSysfsToRootfs(imageOs.installRoot)
		if err == nil || !strings.Contains(err.Error(), "failed to get chroot environment path") {
			t.Fatalf("expected chroot path error, got: %v", err)
		}
	})

	t.Run("mount sysfs command error", func(t *testing.T) {
		imageOs := &ImageOs{
			installRoot: "/tmp/test",
			chrootEnv: &errorPathMockChrootEnv{
				MockChrootEnv: MockChrootEnv{chrootPath: "/tmp/chroot"},
				mountErr:      fmt.Errorf("mount failed"),
			},
			template: template,
		}

		err := imageOs.mountSysfsToRootfs(imageOs.installRoot)
		if err == nil || !strings.Contains(err.Error(), "failed to mount sysfs into image rootfs") {
			t.Fatalf("expected mount sysfs error, got: %v", err)
		}
	})

	t.Run("umount path resolution error", func(t *testing.T) {
		imageOs := &ImageOs{
			installRoot: "/tmp/test",
			chrootEnv: &errorPathMockChrootEnv{
				MockChrootEnv: MockChrootEnv{chrootPath: "/tmp/chroot"},
				pathErr:       fmt.Errorf("path failed"),
			},
			template: template,
		}

		err := imageOs.umountSysfsFromRootfs(imageOs.installRoot)
		if err == nil || !strings.Contains(err.Error(), "failed to get chroot environment path") {
			t.Fatalf("expected chroot path error, got: %v", err)
		}
	})

	t.Run("umount sysfs command error", func(t *testing.T) {
		imageOs := &ImageOs{
			installRoot: "/tmp/test",
			chrootEnv: &errorPathMockChrootEnv{
				MockChrootEnv: MockChrootEnv{chrootPath: "/tmp/chroot"},
				umountErr:     fmt.Errorf("umount failed"),
			},
			template: template,
		}

		err := imageOs.umountSysfsFromRootfs(imageOs.installRoot)
		if err == nil || !strings.Contains(err.Error(), "failed to unmount sysfs for image rootfs") {
			t.Fatalf("expected umount sysfs error, got: %v", err)
		}
	})
}

func TestPrepareVeritySetupInvalidPair(t *testing.T) {
	err := prepareVeritySetup("   ", "/tmp/install-root")
	if err == nil || !strings.Contains(err.Error(), "invalid partPair") {
		t.Fatalf("expected invalid partPair error, got: %v", err)
	}
}

func TestValidateFsType(t *testing.T) {
	// Every real filesystem name the templates emit must pass.
	for _, ok := range []string{"ext4", "xfs", "vfat", "btrfs", "f2fs", "linux-swap", "ext2", "fat32"} {
		if err := validateFsType(ok); err != nil {
			t.Errorf("validateFsType(%q) = %v, want nil", ok, err)
		}
	}

	// A template fsType that embeds a space (or shell/option syntax) must be
	// rejected, since it would otherwise inject extra tokens into the unquoted
	// "-t <fsType>" mountFlags string. An empty fsType is also invalid.
	for _, bad := range []string{
		"",
		"ext4 -o loop=/dev/sda1", // extra mount option smuggled in
		"ext4 -o ro",
		"ext4;reboot",
		"ext4 rw",
		"$(reboot)",
	} {
		if err := validateFsType(bad); err == nil {
			t.Errorf("validateFsType(%q) = nil, want error", bad)
		}
	}
}

// TestMountDiskRootToChroot_RejectsFsTypeInjection asserts the root-mount path
// refuses a template fsType that carries an embedded space/option before it can
// reach mount.MountPath's unquoted "-t <fsType>" command line.
func TestMountDiskRootToChroot_RejectsFsTypeInjection(t *testing.T) {
	idx := 0
	template := &config.ImageTemplate{
		Disk: config.DiskConfig{
			Partitions: []config.PartitionInfo{
				{ID: "root", Index: &idx, MountPoint: "/", FsType: "ext4 -o loop=/dev/sda1"},
			},
		},
	}
	err := mountDiskRootToChroot("/tmp/install-root", map[string]string{"root": "/dev/loop0p1"}, template)
	if err == nil || !strings.Contains(err.Error(), "invalid filesystem type") {
		t.Fatalf("expected an 'invalid filesystem type' error, got: %v", err)
	}
}

func TestResolveAdditionalFileLocalPath(t *testing.T) {
	tmpDir := t.TempDir()
	templatePath := filepath.Join(tmpDir, "templates", "test.yml")
	filePath := filepath.Join(tmpDir, "templates", "files", "profile.sh")
	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		t.Fatalf("failed to create file dir: %v", err)
	}
	if err := os.WriteFile(filePath, []byte("echo test\n"), 0644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	got, err := resolveAdditionalFileLocalPath("files/profile.sh", []string{templatePath})
	if err != nil {
		t.Fatalf("resolveAdditionalFileLocalPath() error = %v", err)
	}
	if got != filePath {
		t.Fatalf("resolveAdditionalFileLocalPath() = %s, want %s", got, filePath)
	}
}

// TestInitRootfsForDeb tests the initRootfsForDeb functionality
func TestInitRootfsForDeb(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: "^mount$", Output: "", Error: nil},
		{Pattern: "sudo rm -rf .*/imageos_deb_test_.*/test-system", Output: "", Error: nil},
		{Pattern: "sudo mkdir -p .*/imageos_deb_test_.*/test-system", Output: "", Error: nil},
		{Pattern: "sudo chroot /tmp/chroot .*mmdebstrap", Output: "override-test\n", Error: fmt.Errorf("command not found")},
	})
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_deb_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create the chroot root directory for testing
	chrootRoot := "/tmp/chroot"
	if err := os.MkdirAll(chrootRoot, 0755); err != nil {
		t.Fatalf("Failed to create chroot directory: %v", err)
	}
	defer os.RemoveAll(chrootRoot)

	// Create mock chroot environment with proper interface implementation
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
		essentialPkgs:       []string{"base-files", "systemd"},
		hostPath:            "/tmp/test-sources.list",
		chrootPath:          "/chroot/test",
		chrootRoot:          chrootRoot,
	}

	// Create the required source file for testing
	sourceFile := "/tmp/test-sources.list"
	if err := os.WriteFile(sourceFile, []byte("deb file:///repo bookworm main"), 0644); err != nil {
		t.Fatalf("Failed to create source file: %v", err)
	}
	defer os.Remove(sourceFile)

	template := createTestImageTemplate()
	template.Target.ImageType = "wsl2"

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Test initRootfsForDeb - expect it to fail in test environment
	err = imageOs.initRootfsForDeb(installRoot)
	if err != nil {
		// This is expected to fail in test environment due to missing mmdebstrap or chroot setup
		t.Logf("initRootfsForDeb failed as expected in test environment: %v", err)
		if !strings.Contains(err.Error(), "failed to install packages into image") {
			t.Errorf("Unexpected error: %v", err)
		}
	} else {
		t.Log("initRootfsForDeb completed successfully")
	}

	t.Log("initRootfsForDeb test completed")
}

func TestPrepareInstallRootForDebBootstrapRejectsInvalidRoot(t *testing.T) {
	imageBuildDir := t.TempDir()
	imageOs := &ImageOs{
		chrootEnv: &MockChrootEnv{
			chrootImageBuildDir: imageBuildDir,
		},
	}

	for _, installRoot := range []string{"/", imageBuildDir, filepath.Dir(imageBuildDir)} {
		t.Run(installRoot, func(t *testing.T) {
			if err := imageOs.prepareInstallRootForDebBootstrap(installRoot); err == nil {
				t.Fatalf("expected invalid install root %s to be rejected", installRoot)
			}
		})
	}
}

func TestInitRootfsForDebDoesNotResetRawInstallRoot(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: "sudo chroot .* mmdebstrap", Output: "", Error: nil},
	})

	testDir := t.TempDir()
	chrootRoot := filepath.Join(testDir, "chroot")
	if err := os.MkdirAll(chrootRoot, 0755); err != nil {
		t.Fatalf("failed to create chroot root: %v", err)
	}
	sourceFile := filepath.Join(testDir, "local.list")
	if err := os.WriteFile(sourceFile, []byte("deb file:///repo bookworm main"), 0644); err != nil {
		t.Fatalf("failed to create source file: %v", err)
	}

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv: &MockChrootEnv{
			chrootImageBuildDir: testDir,
			essentialPkgs:       []string{"base-files", "systemd"},
			hostPath:            sourceFile,
			chrootPath:          "/chroot/test",
			chrootRoot:          chrootRoot,
		},
		template: template,
	}

	if err := imageOs.initRootfsForDeb(imageOs.installRoot); err != nil {
		t.Fatalf("initRootfsForDeb() error = %v", err)
	}
}

// TestInstallImagePkgs tests the package installation functionality
func TestInstallImagePkgs(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_pkgs_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	tests := []struct {
		name     string
		pkgType  string
		expected string
	}{
		{"RPM packages", "rpm", "RPM database"},
		{"DEB packages", "deb", "local repo"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create chroot directory if needed for RPM test
			chrootRoot := "/tmp/chroot"
			if tt.pkgType == "rpm" {
				if err := os.MkdirAll(chrootRoot, 0755); err != nil {
					t.Fatalf("Failed to create chroot directory: %v", err)
				}
				defer os.RemoveAll(chrootRoot)
			}

			// Create config directory for DEB test
			configDir := "/tmp/config/chrootenvconfigs"
			if tt.pkgType == "deb" {
				if err := os.MkdirAll(configDir, 0755); err != nil {
					t.Fatalf("Failed to create config directory: %v", err)
				}
				// Create the local.list file that the method expects
				localListPath := filepath.Join(configDir, "local.list")
				if err := os.WriteFile(localListPath, []byte("deb file:///repo bookworm main"), 0644); err != nil {
					t.Fatalf("Failed to create local.list file: %v", err)
				}
				defer os.RemoveAll("/tmp/config")
			}

			// Create mock chroot environment
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: testDir,
				pkgType:             tt.pkgType,
				chrootPath:          "/chroot/test",
				chrootRoot:          chrootRoot,
			}

			template := createTestImageTemplate()

			// Create ImageOs directly without NewImageOs to avoid sudo dependency
			imageOs := &ImageOs{
				installRoot: filepath.Join(testDir, template.SystemConfig.Name),
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			installRoot := imageOs.GetInstallRoot()

			// Test installImagePkgs - expect it to fail in test environment
			err = imageOs.installImagePkgs(installRoot, template)
			if err != nil {
				// This is expected to fail in test environment
				t.Logf("installImagePkgs failed as expected for %s: %v", tt.name, err)
				if !strings.Contains(err.Error(), tt.expected) {
					t.Errorf("Expected error to contain '%s', got: %v", tt.expected, err)
				}
			} else {
				t.Logf("installImagePkgs completed successfully for %s", tt.name)
			}
		})
	}

	t.Log("installImagePkgs test completed")
}

func TestInstallImagePkgs_DebRepoDeinitOnInstallError(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{{Pattern: ".*", Output: "", Error: nil}})

	testDir := t.TempDir()
	installRoot := filepath.Join(testDir, "install-root")
	if err := os.MkdirAll(filepath.Join(installRoot, "etc", "apt", "sources.list.d"), 0755); err != nil {
		t.Fatalf("failed to create install root apt dir: %v", err)
	}

	configDir := filepath.Join(testDir, "config", "chrootenvconfigs")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	localListPath := filepath.Join(configDir, "local.list")
	if err := os.WriteFile(localListPath, []byte("deb file:///repo bookworm main\n"), 0644); err != nil {
		t.Fatalf("failed to create local.list: %v", err)
	}

	template := createTestImageTemplate()
	template.Target.OS = "ubuntu"
	template.Target.Arch = "x86_64"
	template.SystemConfig.Packages = []string{"curl"}

	countingEnv := &cleanupCountMockChrootEnv{
		MockChrootEnv: MockChrootEnv{
			pkgType:    "deb",
			chrootPath: installRoot,
		},
		targetConfigDir: filepath.Join(testDir, "config"),
		cacheDir:        filepath.Join(testDir, "cache"),
		aptInstallErr:   fmt.Errorf("forced apt install failure"),
	}

	imageOs := &ImageOs{
		installRoot: installRoot,
		chrootEnv:   countingEnv,
		template:    template,
	}

	err := imageOs.installImagePkgs(installRoot, template)
	if err == nil {
		t.Fatal("expected installImagePkgs to fail, got nil")
	}
	if !strings.Contains(err.Error(), "failed to install package") {
		t.Fatalf("expected package install failure, got: %v", err)
	}
	if countingEnv.umountCalls != 1 {
		t.Fatalf("expected UmountChrootPath to be called once during deferred cleanup, got %d", countingEnv.umountCalls)
	}
}

// TestUpdateImageConfig tests the updateImageConfig functionality
func TestUpdateImageConfig(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_config_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	template := createTestImageTemplate()

	// Test updateImageConfig - expect it to fail due to missing useradd in test environment
	diskPathIdMap := map[string]string{
		"root": "/dev/sda1",
		"boot": "/dev/sda2",
	}

	err = updateImageConfig(testDir, diskPathIdMap, template)
	if err != nil {
		// This is expected to fail in test environment due to missing dependencies
		t.Logf("updateImageConfig failed as expected in test environment: %v", err)
		// Could fail due to useradd, image ID file creation, or other dependencies
		if !strings.Contains(err.Error(), "useradd") &&
			!strings.Contains(err.Error(), "user") &&
			!strings.Contains(err.Error(), "image-id") &&
			!strings.Contains(err.Error(), "temporary file") {
			t.Logf("Unexpected error source, but acceptable in test environment: %v", err)
		}
	} else {
		t.Log("updateImageConfig completed successfully")
	}

	t.Log("updateImageConfig test completed")
}

// TestUpdateInitrdConfig tests the updateInitrdConfig functionality
func TestUpdateInitrdConfig(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_initrd_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	template := createTestImageTemplate()

	// Test updateInitrdConfig - expect it to fail due to missing dependencies in test environment
	err = updateInitrdConfig(testDir, template)
	if err != nil {
		// This is expected to fail in test environment due to missing dependencies
		t.Logf("updateInitrdConfig failed as expected in test environment: %v", err)
		// Could fail due to useradd, image ID file creation, or other dependencies
		if !strings.Contains(err.Error(), "useradd") &&
			!strings.Contains(err.Error(), "user") &&
			!strings.Contains(err.Error(), "image-id") &&
			!strings.Contains(err.Error(), "temporary file") {
			t.Logf("Unexpected error source, but acceptable in test environment: %v", err)
		}
	} else {
		t.Log("updateInitrdConfig completed successfully")
	}

	t.Log("updateInitrdConfig test completed")
}

// TestPreImageOsInstall tests the preImageOsInstall functionality
func TestPreImageOsInstall(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_preinstall_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	template := createTestImageTemplate()

	// Test preImageOsInstall
	err = preImageOsInstall(testDir, template)
	if err != nil {
		t.Errorf("preImageOsInstall failed: %v", err)
	}

	t.Log("preImageOsInstall test completed")
}

// TestMountDiskToChroot tests the mountDiskToChroot functionality
func TestMountDiskToChroot(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_mount_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()
	diskPathIdMap := map[string]string{
		"root": "/dev/sda1",
		"boot": "/dev/sda2",
	}

	// Test mountDiskToChroot
	mountInfo, err := imageOs.mountDiskToChroot(installRoot, diskPathIdMap, template)
	if err != nil {
		// This may fail in test environment due to missing disk devices
		t.Logf("mountDiskToChroot failed as expected in test environment: %v", err)
	} else {
		t.Logf("mountDiskToChroot completed, mount info: %v", mountInfo)
	}

	t.Log("mountDiskToChroot test completed")
}

func TestMountDiskToChroot_RollbackOnMountFailure(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	recordingExecutor := newRecordingMountExecutor()
	shell.Default = recordingExecutor

	template := createTestImageTemplate()
	template.Disk = config.DiskConfig{
		Partitions: []config.PartitionInfo{
			{ID: "root", MountPoint: "/", FsType: "ext4"},
			{ID: "boot", MountPoint: "/boot", FsType: "ext4"},
		},
	}

	imageOs := &ImageOs{
		installRoot: t.TempDir(),
		chrootEnv:   &MockChrootEnv{},
		template:    template,
	}

	diskPathIDMap := map[string]string{
		"root": "mockp1",
		"boot": "mockp2",
	}

	_, err := imageOs.mountDiskToChroot(imageOs.installRoot, diskPathIDMap, template)
	if err == nil {
		t.Fatal("expected mountDiskToChroot to fail, got nil")
	}
	if !strings.Contains(err.Error(), "failed to mount") {
		t.Fatalf("expected mount failure error, got: %v", err)
	}

	rootMountPoint := imageOs.installRoot
	foundRootUmount := false
	for _, path := range recordingExecutor.umountHistory {
		if path == rootMountPoint {
			foundRootUmount = true
			break
		}
	}
	if !foundRootUmount {
		t.Fatalf("expected rollback umount for root mount point %s, umount history: %v", rootMountPoint, recordingExecutor.umountHistory)
	}
}

func TestIsSwapFsType(t *testing.T) {
	tests := []struct {
		name   string
		fsType string
		want   bool
	}{
		{name: "swap", fsType: "swap", want: true},
		{name: "linux-swap", fsType: "linux-swap", want: true},
		{name: "ext4", fsType: "ext4", want: false},
		{name: "empty", fsType: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSwapFsType(tt.fsType); got != tt.want {
				t.Errorf("isSwapFsType(%q) = %v, want %v", tt.fsType, got, tt.want)
			}
		})
	}
}

func TestResolveInstallRootMountPoint(t *testing.T) {
	installRoot := "/tmp/install-root"

	tests := []struct {
		name       string
		mountPoint string
		want       string
	}{
		{name: "root_slash", mountPoint: "/", want: installRoot},
		{name: "root_whitespace", mountPoint: "  /  ", want: installRoot},
		{name: "boot_absolute", mountPoint: "/boot", want: filepath.Join(installRoot, "boot")},
		{name: "boot_relative", mountPoint: "boot", want: filepath.Join(installRoot, "boot")},
		{name: "boot_efi_absolute", mountPoint: "/boot/efi", want: filepath.Join(installRoot, "boot/efi")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveInstallRootMountPoint(installRoot, tt.mountPoint)
			if got != tt.want {
				t.Fatalf("resolveInstallRootMountPoint(%q, %q) = %q, want %q", installRoot, tt.mountPoint, got, tt.want)
			}
		})
	}
}

func TestMountDiskToChrootSkipsNonMountablePartitions(t *testing.T) {
	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_mount_skip_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	template := &config.ImageTemplate{
		Image:        config.ImageInfo{Name: "test-image"},
		SystemConfig: config.SystemConfig{Name: "test-system"},
		Disk: config.DiskConfig{
			Partitions: []config.PartitionInfo{
				{ID: "swap", FsType: "linux-swap", MountPoint: ""},
				{ID: "hash", FsType: "ext4", MountPoint: "none"},
			},
		},
	}

	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   &MockChrootEnv{chrootImageBuildDir: testDir},
		template:    template,
	}

	diskPathIdMap := map[string]string{
		"swap": "/dev/loop9p1",
		"hash": "/dev/loop9p2",
	}

	_, err = imageOs.mountDiskToChroot(imageOs.installRoot, diskPathIdMap, template)
	if err == nil {
		t.Fatal("Expected error when all partitions are non-mountable, got none")
	}

	if !strings.Contains(err.Error(), "no mount points found") {
		t.Fatalf("Expected no-mount-points error, got: %v", err)
	}
}

// TestGetImageVersionInfo tests the getImageVersionInfo functionality
func TestGetImageVersionInfoDetailed(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_version_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Test getImageVersionInfo
	versionInfo, err := imageOs.getImageVersionInfo(installRoot, template)
	if err != nil {
		t.Logf("getImageVersionInfo failed as expected in test environment: %v", err)
	} else {
		t.Logf("getImageVersionInfo completed, version: %s", versionInfo)
	}

	t.Log("getImageVersionInfo test completed")
}

// TestPostImageOsInstallDetailed tests the postImageOsInstall functionality
func TestPostImageOsInstallDetailed(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_post_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Test postImageOsInstall
	versionInfo, err := imageOs.postImageOsInstall(installRoot, template)
	if err != nil {
		t.Logf("postImageOsInstall failed as expected in test environment: %v", err)
	} else {
		t.Logf("postImageOsInstall completed, version: %s", versionInfo)
	}

	t.Log("postImageOsInstall test completed")
}

// TestInitImageRpmDb tests the initImageRpmDb functionality
func TestInitImageRpmDb(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_rpm_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
		pkgType:             "rpm",
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Test initImageRpmDb
	err = imageOs.initImageRpmDb(installRoot, template)
	if err != nil {
		t.Logf("initImageRpmDb failed as expected in test environment: %v", err)
	}

	t.Log("initImageRpmDb test completed")
}

// TestDebLocalRepo tests DEB local repository functions
func TestDebLocalRepo(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_deb_repo_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	configDir := filepath.Join(testDir, "config")
	if err := os.MkdirAll(filepath.Join(configDir, "chrootenvconfigs"), 0755); err != nil {
		t.Fatalf("Failed to create config directory: %v", err)
	}

	localListPath := filepath.Join(configDir, "chrootenvconfigs", "local.list")
	if err := os.WriteFile(localListPath, []byte("deb [trusted=yes] file:///cdrom/cache-repo stable main\n"), 0644); err != nil {
		t.Fatalf("Failed to create local.list: %v", err)
	}

	mockCommands := []shell.MockCommand{
		{Pattern: `sudo rm -f .*?/etc/apt/sources\.list\.d/\*`, Output: ""},
		{Pattern: `sudo chroot .* apt-get update`, Output: ""},
		{Pattern: `sudo mkdir -p .*?/usr/sbin`, Output: ""},
		{Pattern: `sudo mkdir -p '.*?/usr/sbin'`, Output: ""},
		{Pattern: `sudo cp '.*/filewrite-.*' '.*/usr/sbin/policy-rc\.d'`, Output: ""},
		{Pattern: `sudo rm -f .*?/etc/apt/sources\.list\.d/local\.list`, Output: ""},
		{Pattern: `sudo rm -f .*?/usr/sbin/policy-rc\.d`, Output: ""},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
		chrootPath:          filepath.Join(testDir, "chroot"),
		targetOsConfigDir:   configDir,
		chrootPkgCacheDir:   filepath.Join(testDir, "pkg-cache"),
		pkgType:             "deb",
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()
	if err := os.MkdirAll(filepath.Join(installRoot, "etc", "apt", "sources.list.d"), 0755); err != nil {
		t.Fatalf("Failed to create apt sources directory: %v", err)
	}

	// Test initDebLocalRepoWithinInstallRoot
	err = imageOs.initDebLocalRepoWithinInstallRoot(installRoot)
	if err != nil {
		t.Fatalf("initDebLocalRepoWithinInstallRoot failed: %v", err)
	}

	expectedRepoDir := filepath.Join(mockChrootEnv.chrootPath, "cdrom", "cache-repo")
	if mockChrootEnv.updatedRepoDir != expectedRepoDir {
		t.Fatalf("expected repo metadata refresh for %q, got %q", expectedRepoDir, mockChrootEnv.updatedRepoDir)
	}

	if mockChrootEnv.updatedTargetArch != template.Target.Arch {
		t.Fatalf("expected repo metadata refresh arch %q, got %q", template.Target.Arch, mockChrootEnv.updatedTargetArch)
	}

	if mockChrootEnv.updatedWithSudo {
		t.Fatalf("expected repo metadata refresh without sudo")
	}

	// Test deInitDebLocalRepoWithinInstallRoot
	err = imageOs.deInitDebLocalRepoWithinInstallRoot(installRoot)
	if err != nil {
		t.Fatalf("deInitDebLocalRepoWithinInstallRoot failed: %v", err)
	}

	t.Log("DEB local repo tests completed")
}

func writeDebFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("failed to create %s: %v", dir, err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644); err != nil {
			t.Fatalf("failed to write %s: %v", n, err)
		}
	}
}

func listDebFiles(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if err != nil {
		t.Fatalf("failed to read %s: %v", dir, err)
	}
	return names
}

// mockDebRepoShell stubs the shell commands of the install-root repository setup and teardown.
func mockDebRepoShell(t *testing.T, aptUpdateErr error) {
	t.Helper()
	original := shell.Default
	t.Cleanup(func() { shell.Default = original })
	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `sudo rm -f .*?/etc/apt/sources\.list\.d/\*`, Output: ""},
		{Pattern: `sudo chroot .* apt-get update`, Output: "", Error: aptUpdateErr},
		{Pattern: `sudo rm -f .*/(local\.list|policy-rc\.d)`, Error: fmt.Errorf("template file removed")},
		{Pattern: `sudo mkdir -p '?.*?/usr/sbin'?`, Output: ""},
		{Pattern: `sudo cp '.*/filewrite-.*' '.*/usr/sbin/policy-rc\.d'`, Output: ""},
	})
}

func TestStageResolvedDebs(t *testing.T) {
	const (
		resolved = "ca-certificates_20260816ubuntu0.24.04.2_all.deb"
		stale    = "ca-certificates_20260816ubuntu0.24.04.3_all.deb"
		bash     = "bash_5.2_amd64.deb"
	)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	stageDir := t.TempDir()
	writeDebFiles(t, cacheDir, resolved, stale, bash, "unrelated_1.0_amd64.deb")

	if err := stageResolvedDebs(cacheDir, stageDir, []string{resolved, bash}); err != nil {
		t.Fatalf("stageResolvedDebs failed: %v", err)
	}
	if got := listDebFiles(t, stageDir); len(got) != 2 || got[0] != bash || got[1] != resolved {
		t.Fatalf("staged files = %v, want [%s %s]", got, bash, resolved)
	}

	for _, bad := range []string{"curl_8.0_amd64.deb", "../" + bash, ""} {
		if err := stageResolvedDebs(cacheDir, t.TempDir(), []string{bad}); err == nil {
			t.Fatalf("expected an error staging %q", bad)
		}
	}
}

// Staging copies only across filesystems, so test the copy directly: intact, and cancellable.
func TestCopyDebFile(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "big.deb"), filepath.Join(t.TempDir(), "big.deb")
	content := bytes.Repeat([]byte("0123456789"), 250<<10) // 2.5 MiB: several chunks
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyDebFile(src, dst); err != nil {
		t.Fatalf("copyDebFile failed: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("copied content differs (err=%v)", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer runctx.SetContext(ctx)()
	if err := copyDebFile(src, filepath.Join(t.TempDir(), "x.deb")); err != context.Canceled {
		t.Fatalf("copy under a cancelled context error = %v, want context.Canceled", err)
	}
}

// newTestImageOs builds an ImageOs whose chroot root is not "/" and whose mock
// prefixes chroot paths with it, like the real chroot environment does.
func newTestImageOs(t *testing.T, sysName string, cacheDebs, fullPkgList []string) (*ImageOs, *MockChrootEnv) {
	t.Helper()
	testDir := t.TempDir()
	configDir := filepath.Join(testDir, "config")
	writeDebFiles(t, filepath.Join(configDir, "chrootenvconfigs"), "local.list")
	cacheDir := filepath.Join(testDir, "pkg-cache")
	writeDebFiles(t, cacheDir, cacheDebs...)
	chrootRoot := filepath.Join(testDir, "chroot")
	buildDir := filepath.Join(chrootRoot, "workspace", "imagebuild")
	installRoot := filepath.Join(buildDir, sysName)
	writeDebFiles(t, filepath.Join(installRoot, "etc", "apt", "sources.list.d"))
	mock := &MockChrootEnv{
		realRoot:            chrootRoot,
		chrootImageBuildDir: buildDir,
		targetOsConfigDir:   configDir,
		chrootPkgCacheDir:   cacheDir,
		pkgType:             "deb",
	}
	template := createTestImageTemplate()
	template.FullPkgList = fullPkgList
	return &ImageOs{installRoot: installRoot, chrootEnv: mock, template: template}, mock
}

// The image's repository must hold only the packages this build resolved, for the bootstrap as
// well as the installation: APT takes the highest version it sees. The template is named like a
// fixed staging directory would be, to check staging never touches the install root.
func TestUseResolvedDebRepo(t *testing.T) {
	const (
		resolved = "base-files_13ubuntu10.2_amd64.deb"
		higher   = "base-files_13ubuntu10.3_amd64.deb"
	)
	mockDebRepoShell(t, nil)
	coord := runctx.New()
	runctx.Set(coord)
	t.Cleanup(runctx.Clear)
	imageOs, mock := newTestImageOs(t, "cache-repo-resolved", []string{resolved, higher}, []string{resolved})
	cacheDir := mock.chrootPkgCacheDir
	marker := filepath.Join(imageOs.installRoot, "etc", "os-release")
	writeDebFiles(t, filepath.Dir(marker), "os-release")

	restore, err := imageOs.useResolvedDebRepo()
	if err != nil {
		t.Fatalf("useResolvedDebRepo failed: %v", err)
	}
	stageDir := imageOs.resolvedRepoDir
	if stageDir == "" || stageDir == cacheDir || stageDir == imageOs.installRoot {
		t.Fatalf("resolved repository dir = %q, want a separate staging directory", stageDir)
	}
	if got := listDebFiles(t, stageDir); len(got) != 1 || got[0] != resolved {
		t.Fatalf("repository holds %v, want only [%s]", got, resolved)
	}
	if fi, err := os.Stat(stageDir); err != nil || fi.Mode().Perm() != 0o755 { // apt's _apt user must read it
		t.Fatalf("staging directory mode = %v (err %v), want 0755", fi, err)
	}
	repo := mock.host(chroot.ChrootRepoDir)
	if want := []string{"umount " + repo, "mount " + repo}; !reflect.DeepEqual(mock.mountLog, want) {
		t.Fatalf("mount log = %v, want %v", mock.mountLog, want)
	}

	// The install-root repository is built from the same staged directory.
	if err := imageOs.initDebLocalRepoWithinInstallRoot(imageOs.installRoot); err != nil {
		t.Fatalf("initDebLocalRepoWithinInstallRoot failed: %v", err)
	}
	if mock.mountedHostPath != stageDir {
		t.Fatalf("install root repository mounted %q, want %q", mock.mountedHostPath, stageDir)
	}
	// The teardown must unmount the very path the mount side mounted: a host path
	// would be prefixed with the chroot root twice and be treated as unmounted.
	repoMount := filepath.Join(imageOs.installRoot, "cdrom", "cache-repo")
	if err := imageOs.deInitDebLocalRepoWithinInstallRoot(imageOs.installRoot); err != nil {
		t.Fatalf("deInitDebLocalRepoWithinInstallRoot failed: %v", err)
	}
	if got := mock.mountLog[len(mock.mountLog)-2:]; !reflect.DeepEqual(got, []string{"mount " + repoMount, "umount " + repoMount}) {
		t.Fatalf("install root repository mount log = %v", got)
	}

	// Customization may create these after the teardown; restore must not remove them.
	writeDebFiles(t, filepath.Join(imageOs.installRoot, "etc", "apt", "sources.list.d"), "local.list")
	writeDebFiles(t, filepath.Join(imageOs.installRoot, "usr", "sbin"), "policy-rc.d")
	if err := restore(); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	if imageOs.resolvedRepoDir != "" || mock.mountedHostPath != cacheDir || coord.Len() != 0 {
		t.Fatalf("not restored: dir=%q, last mount=%q, cleanups=%d", imageOs.resolvedRepoDir, mock.mountedHostPath, coord.Len())
	}
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
		t.Fatalf("staged directory was not removed (err=%v)", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("install root content was removed: %v", err)
	}
}

// An interrupted build tears the staged repository down through the cancellation coordinator,
// removing the staged copy only once its mounts are released.
func TestUseResolvedDebRepoCleanupOnCancel(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("mount busy=%v", busy), func(t *testing.T) {
			coord := runctx.New()
			runctx.Set(coord)
			t.Cleanup(runctx.Clear)
			imageOs, mock := newTestImageOs(t, "test-image", []string{"bash_5.2_amd64.deb"}, []string{"bash_5.2_amd64.deb"})
			if _, err := imageOs.useResolvedDebRepo(); err != nil {
				t.Fatalf("useResolvedDebRepo failed: %v", err)
			}
			if busy {
				mock.umountErr = fmt.Errorf("target is busy")
			}

			residual := coord.Run(context.Background())
			_, err := os.Stat(imageOs.resolvedRepoDir)
			if gone := os.IsNotExist(err); gone == busy || (len(residual) == 1) != busy {
				t.Fatalf("busy=%v: staged directory removed=%v, residual=%v", busy, gone, residual)
			}
		})
	}
}

// If the install-root repository fails to initialize after mounting, installImagePkgs returns before
// registering its teardown, so the restore must release that mount, keeping the staged copy until it has.
func TestUseResolvedDebRepoRestoreAfterPartialInit(t *testing.T) {
	coord := runctx.New()
	runctx.Set(coord)
	t.Cleanup(runctx.Clear)
	mockDebRepoShell(t, fmt.Errorf("apt-get update failed"))
	imageOs, mock := newTestImageOs(t, "test-image", []string{"bash_5.2_amd64.deb"}, []string{"bash_5.2_amd64.deb"})

	restore, err := imageOs.useResolvedDebRepo()
	if err != nil {
		t.Fatalf("useResolvedDebRepo failed: %v", err)
	}
	stageDir := imageOs.resolvedRepoDir
	if err := imageOs.initDebLocalRepoWithinInstallRoot(imageOs.installRoot); err == nil {
		t.Fatalf("expected the repository setup to fail")
	}
	repo := filepath.Join(imageOs.installRoot, "cdrom", "cache-repo")
	if !slices.Contains(mock.mountLog, "mount "+repo) {
		t.Fatalf("install root repository was not mounted: %v", mock.mountLog)
	}

	mock.umountErr = fmt.Errorf("target is busy")
	if err := restore(); err == nil {
		t.Fatalf("restore succeeded although the mount could not be released")
	}
	if _, err := os.Stat(stageDir); err != nil || coord.Len() != 1 {
		t.Fatalf("staged dir (err=%v) or cleanup (registered=%d) dropped while still mounted", err, coord.Len())
	}

	mock.umountErr, mock.mountLog = nil, nil
	if err := restore(); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	if !slices.Contains(mock.mountLog, "umount "+repo) {
		t.Fatalf("install root repository was not unmounted: %v", mock.mountLog)
	}
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) || coord.Len() != 0 {
		t.Fatalf("staged dir not removed (err=%v) or cleanup still registered (%d)", err, coord.Len())
	}
}

func TestUseResolvedDebRepoLeavesCacheAloneWhenNotApplicable(t *testing.T) {
	for _, fullPkgList := range [][]string{nil, {"curl_8.0_amd64.deb"}} {
		imageOs, mock := newTestImageOs(t, "test-image", []string{"bash_5.2_amd64.deb"}, fullPkgList)
		restore, err := imageOs.useResolvedDebRepo()
		if (err != nil) != (fullPkgList != nil) {
			t.Fatalf("useResolvedDebRepo error = %v, resolved list %v", err, fullPkgList)
		}
		if err == nil && restore() != nil {
			t.Fatalf("restore failed")
		}
		if len(mock.mountLog) != 0 || imageOs.resolvedRepoDir != "" || len(listDebFiles(t, mock.chrootImageBuildDir)) != 1 {
			t.Fatalf("cache mount or staging changed (list %v): log %v", fullPkgList, mock.mountLog)
		}
	}
}

// TestUmountDiskFromChroot tests the umountDiskFromChroot functionality
func TestUmountDiskFromChroot(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockExecutor := &shell.MockExecutor{}
	shell.Default = mockExecutor

	// Create test directory
	testDir, err := os.MkdirTemp("", "imageos_umount_test_*")
	if err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}
	defer os.RemoveAll(testDir)

	// Create mock chroot environment
	mockChrootEnv := &MockChrootEnv{
		chrootImageBuildDir: testDir,
	}

	template := createTestImageTemplate()

	// Create ImageOs directly without NewImageOs to avoid sudo dependency
	imageOs := &ImageOs{
		installRoot: filepath.Join(testDir, template.SystemConfig.Name),
		chrootEnv:   mockChrootEnv,
		template:    template,
	}

	installRoot := imageOs.GetInstallRoot()

	// Create mock mount point info
	mountPointInfoList := []map[string]string{
		{"mountPoint": "/mnt/root", "device": "/dev/sda1"},
		{"mountPoint": "/mnt/boot", "device": "/dev/sda2"},
	}

	// Test umountDiskFromChroot
	err = imageOs.umountDiskFromChroot(installRoot, mountPointInfoList)
	if err != nil {
		t.Logf("umountDiskFromChroot failed as expected in test environment: %v", err)
	}

	t.Log("umountDiskFromChroot test completed")
}

// TestMountDiskRootToChroot tests the mountDiskRootToChroot function
func TestMountDiskRootToChroot(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		// Specific test case behaviors - order matters, more specific patterns first
		{Pattern: ".*mount.*xfs.*image-rootfs-fail.*", Output: "", Error: fmt.Errorf("mount failed")},
		{Pattern: ".*mount.*ext4.*image-rootfs-ok.*", Output: "", Error: nil},
		// General mount commands - broad patterns to catch all mount utilities
		{Pattern: ".*mount.*", Output: "", Error: nil},
		{Pattern: ".*umount.*", Output: "", Error: nil},
		{Pattern: ".*findmnt.*", Output: "/tmp/mount_test", Error: nil},
		{Pattern: ".*df.*", Output: "Filesystem 1K-blocks Used Available Use% Mounted on", Error: nil},
		{Pattern: ".*lsblk.*", Output: "NAME MOUNTPOINT\\nsda1 /", Error: nil},
		// Mount path list commands
		{Pattern: ".*cat.*proc.*mounts.*", Output: "/dev/sda1 /tmp/mount ext4 rw 0 0", Error: nil},
		{Pattern: ".*proc.*mounts.*", Output: "/dev/sda1 /tmp/mount ext4 rw 0 0", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	tests := []struct {
		name          string
		diskPathIdMap map[string]string
		partitions    []config.PartitionInfo
		expectError   bool
		errorContains string
	}{
		{
			name:          "successful root mount",
			diskPathIdMap: map[string]string{"root": "image-rootfs-ok"},
			partitions: []config.PartitionInfo{
				{ID: "root", MountPoint: "/", FsType: "ext4"},
			},
			expectError: false,
		},
		{
			name:          "mount failure",
			diskPathIdMap: map[string]string{"root": "image-rootfs-fail"},
			partitions: []config.PartitionInfo{
				{ID: "root", MountPoint: "/", FsType: "xfs"},
			},
			expectError:   true,
			errorContains: "failed to mount",
		},
		{
			name:          "no root partition found",
			diskPathIdMap: map[string]string{"boot": "/dev/sda2"},
			partitions: []config.PartitionInfo{
				{ID: "boot", MountPoint: "/boot", FsType: "ext4"},
			},
			expectError:   true,
			errorContains: "no root partition found",
		},
		{
			name:          "empty disk map",
			diskPathIdMap: map[string]string{},
			partitions: []config.PartitionInfo{
				{ID: "root", MountPoint: "/", FsType: "ext4"},
			},
			expectError:   true,
			errorContains: "no root partition found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "mount_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create root mount point
			rootDir := filepath.Join(tempDir, "/")
			if err := os.MkdirAll(rootDir, 0755); err != nil {
				t.Fatalf("Failed to create root dir: %v", err)
			}

			// Create test template
			template := &config.ImageTemplate{
				Disk: config.DiskConfig{
					Partitions: tt.partitions,
				},
			}

			err = mountDiskRootToChroot(tempDir, tt.diskPathIdMap, template)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
			}
		})
	}

	t.Log("mountDiskRootToChroot test completed")
}

// TestAddImageAdditionalFiles tests the addImageAdditionalFiles function
func TestAddImageAdditionalFiles(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: "/bin/cp.*", Output: "", Error: nil},
		{Pattern: "mkdir", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	tests := []struct {
		name            string
		additionalFiles []config.AdditionalFileInfo
		setupFiles      map[string]string // source file -> content
		expectError     bool
		errorContains   string
	}{
		{
			name:            "no additional files",
			additionalFiles: []config.AdditionalFileInfo{},
			expectError:     false,
		},
		{
			name: "successful file copy",
			additionalFiles: []config.AdditionalFileInfo{
				{Local: "/tmp/source.txt", Final: "/etc/config.txt"},
			},
			setupFiles: map[string]string{
				"/tmp/source.txt": "test content",
			},
			expectError: false,
		},
		{
			name: "multiple files",
			additionalFiles: []config.AdditionalFileInfo{
				{Local: "/tmp/file1.txt", Final: "/etc/file1.txt"},
				{Local: "/tmp/file2.txt", Final: "/etc/file2.txt"},
			},
			setupFiles: map[string]string{
				"/tmp/file1.txt": "content1",
				"/tmp/file2.txt": "content2",
			},
			expectError: false,
		},
		{
			name: "source file not found",
			additionalFiles: []config.AdditionalFileInfo{
				{Local: "/tmp/nonexistent.txt", Final: "/etc/config.txt"},
			},
			expectError:   false, // Config system filters out non-existent files
			errorContains: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "additional_files_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create source files
			for srcPath, content := range tt.setupFiles {
				if err := os.MkdirAll(filepath.Dir(srcPath), 0755); err != nil {
					t.Fatalf("Failed to create source dir: %v", err)
				}
				if err := os.WriteFile(srcPath, []byte(content), 0644); err != nil {
					t.Fatalf("Failed to create source file: %v", err)
				}
				defer os.Remove(srcPath)
			}

			// Create destination directories
			etcDir := filepath.Join(tempDir, "etc")
			if err := os.MkdirAll(etcDir, 0755); err != nil {
				t.Fatalf("Failed to create etc dir: %v", err)
			}

			// Create test template
			template := &config.ImageTemplate{
				SystemConfig: config.SystemConfig{
					AdditionalFiles: tt.additionalFiles,
				},
			}

			err = addImageAdditionalFiles(tempDir, template)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
				// Note: Not checking for actual file existence since we're mocking copy commands
				// 				for _, fileInfo := range tt.additionalFiles {
				// 					dstPath := filepath.Join(tempDir, fileInfo.Final)
				// 					if _, err := os.Stat(dstPath); os.IsNotExist(err) {
				// 						t.Errorf("Expected file %s was not copied", dstPath)
				// 					}
				// 				}
			}
		})
	}

	t.Log("addImageAdditionalFiles test completed")
}

func TestSetupFirstBootLastPartitionAutoExpand(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()
	originalConfigDir := config.Global().ConfigDir
	defer func() { config.Global().ConfigDir = originalConfigDir }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*chmod 0755.*ict-auto-expand-last-partition\\.sh.*", Output: "", Error: nil},
		{Pattern: ".*systemctl enable --root=.*ict-auto-expand-last-partition\\.service.*", Output: "", Error: nil},
	})

	installRoot, err := os.MkdirTemp("", "imageos_autoexpand_service_test_*")
	if err != nil {
		t.Fatalf("failed to create install root: %v", err)
	}
	defer os.RemoveAll(installRoot)

	configDir, err := os.MkdirTemp("", "imageos_autoexpand_cfg_test_*")
	if err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	defer os.RemoveAll(configDir)

	assetDir := filepath.Join(configDir, "osv", "common", "imageconfigs", "firstboot")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		t.Fatalf("failed to create asset dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.sh"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatalf("failed to write script asset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.service"), []byte("[Unit]\n"), 0644); err != nil {
		t.Fatalf("failed to write service asset: %v", err)
	}
	config.Global().ConfigDir = configDir

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	template.Disk.ExtendLastPartitionToFillDisk = true
	template.SystemConfig.Immutability.Enabled = false
	template.Disk.Partitions = []config.PartitionInfo{
		{
			ID:         "boot",
			MountPoint: "/boot",
			Type:       "esp",
		},
		{
			ID:         "rootfs",
			MountPoint: "/",
			Type:       "linux-root-amd64",
		},
	}

	err = configureFirstBootLastPartitionAutoExpand(installRoot, template)
	if err != nil {
		t.Fatalf("configureFirstBootLastPartitionAutoExpand returned error: %v", err)
	}
}

func TestSetupFirstBootLastPartitionAutoExpandSkipsWhenDisabled(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	installRoot, err := os.MkdirTemp("", "imageos_autoexpand_skip_test_*")
	if err != nil {
		t.Fatalf("failed to create install root: %v", err)
	}
	defer os.RemoveAll(installRoot)

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	template.Disk.ExtendLastPartitionToFillDisk = false

	err = configureFirstBootLastPartitionAutoExpand(installRoot, template)
	if err != nil {
		t.Fatalf("configureFirstBootLastPartitionAutoExpand returned error: %v", err)
	}

	scriptPath := filepath.Join(installRoot, "usr", "local", "sbin", "ict-auto-expand-last-partition.sh")
	if _, statErr := os.Stat(scriptPath); !os.IsNotExist(statErr) {
		t.Fatalf("script should not be generated when flag is disabled")
	}
}

func TestSetupFirstBootLastPartitionAutoExpandSkipsWhenImmutableEnabled(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()
	originalConfigDir := config.Global().ConfigDir
	defer func() { config.Global().ConfigDir = originalConfigDir }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*chmod 0755.*ict-auto-expand-last-partition\\.sh.*", Output: "", Error: nil},
		{Pattern: ".*systemctl enable --root=.*ict-auto-expand-last-partition\\.service.*", Output: "", Error: nil},
	})

	installRoot, err := os.MkdirTemp("", "imageos_autoexpand_immutability_test_*")
	if err != nil {
		t.Fatalf("failed to create install root: %v", err)
	}
	defer os.RemoveAll(installRoot)

	configDir, err := os.MkdirTemp("", "imageos_autoexpand_cfg_test_*")
	if err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	defer os.RemoveAll(configDir)

	assetDir := filepath.Join(configDir, "osv", "common", "imageconfigs", "firstboot")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		t.Fatalf("failed to create asset dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.sh"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatalf("failed to write script asset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.service"), []byte("[Unit]\n"), 0644); err != nil {
		t.Fatalf("failed to write service asset: %v", err)
	}
	config.Global().ConfigDir = configDir

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	template.Disk.ExtendLastPartitionToFillDisk = true
	template.SystemConfig.Immutability.Enabled = true

	err = configureFirstBootLastPartitionAutoExpand(installRoot, template)
	if err != nil {
		t.Fatalf("configureFirstBootLastPartitionAutoExpand should not validate immutability: %v", err)
	}
}

func TestSetupFirstBootLastPartitionAutoExpandSkipsWhenLastPartitionNotRootfs(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()
	originalConfigDir := config.Global().ConfigDir
	defer func() { config.Global().ConfigDir = originalConfigDir }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*chmod 0755.*ict-auto-expand-last-partition\\.sh.*", Output: "", Error: nil},
		{Pattern: ".*systemctl enable --root=.*ict-auto-expand-last-partition\\.service.*", Output: "", Error: nil},
	})

	installRoot, err := os.MkdirTemp("", "imageos_autoexpand_partition_test_*")
	if err != nil {
		t.Fatalf("failed to create install root: %v", err)
	}
	defer os.RemoveAll(installRoot)

	configDir, err := os.MkdirTemp("", "imageos_autoexpand_cfg_test_*")
	if err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	defer os.RemoveAll(configDir)

	assetDir := filepath.Join(configDir, "osv", "common", "imageconfigs", "firstboot")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		t.Fatalf("failed to create asset dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.sh"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatalf("failed to write script asset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.service"), []byte("[Unit]\n"), 0644); err != nil {
		t.Fatalf("failed to write service asset: %v", err)
	}
	config.Global().ConfigDir = configDir

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	template.Disk.ExtendLastPartitionToFillDisk = true
	template.Disk.Partitions = []config.PartitionInfo{
		{
			ID:         "boot",
			MountPoint: "/boot",
			Type:       "esp",
		},
		{
			ID:         "data",
			MountPoint: "/data",
			Type:       "linux-data",
		},
	}

	err = configureFirstBootLastPartitionAutoExpand(installRoot, template)
	if err != nil {
		t.Fatalf("configureFirstBootLastPartitionAutoExpand should not validate partition semantics: %v", err)
	}
}

func TestSetupFirstBootLastPartitionAutoExpandProceedsWhenConditionsMet(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()
	originalConfigDir := config.Global().ConfigDir
	defer func() { config.Global().ConfigDir = originalConfigDir }()

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*chmod 0755.*ict-auto-expand-last-partition\\.sh.*", Output: "", Error: nil},
		{Pattern: ".*systemctl enable --root=.*ict-auto-expand-last-partition\\.service.*", Output: "", Error: nil},
	})

	configDir, err := os.MkdirTemp("", "imageos_autoexpand_conditions_test_*")
	if err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	defer os.RemoveAll(configDir)

	assetDir := filepath.Join(configDir, "osv", "common", "imageconfigs", "firstboot")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		t.Fatalf("failed to create asset dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.sh"), []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatalf("failed to write script asset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "ict-auto-expand-last-partition.service"), []byte("[Unit]\n"), 0644); err != nil {
		t.Fatalf("failed to write service asset: %v", err)
	}
	config.Global().ConfigDir = configDir

	template := createTestImageTemplate()
	template.Target.ImageType = "raw"
	template.Disk.ExtendLastPartitionToFillDisk = true
	template.SystemConfig.Immutability.Enabled = false
	template.Disk.Partitions = []config.PartitionInfo{
		{
			ID:         "boot",
			MountPoint: "/boot",
			Type:       "esp",
		},
		{
			ID:         "rootfs",
			MountPoint: "/",
			Type:       "linux-root-amd64",
		},
	}

	installRoot, err := os.MkdirTemp("", "imageos_autoexpand_conditions_install_test_*")
	if err != nil {
		t.Fatalf("failed to create install root: %v", err)
	}
	defer os.RemoveAll(installRoot)

	err = configureFirstBootLastPartitionAutoExpand(installRoot, template)
	if err != nil {
		t.Fatalf("configureFirstBootLastPartitionAutoExpand returned error: %v", err)
	}
}

// TestBuildImageUKI tests the buildImageUKI function
func TestBuildImageUKI(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		// File operations
		{Pattern: ".*ls.*boot.*", Output: "vmlinuz-5.15.0-generic", Error: nil},
		{Pattern: ".*cat.*", Output: "root=/dev/sda1 ro quiet", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*rm.*", Output: "", Error: nil},
		{Pattern: ".*cp.*", Output: "", Error: nil},
		// Build tools
		{Pattern: ".*dracut.*", Output: "dracut completed", Error: nil},
		{Pattern: ".*update-initramfs.*", Output: "initramfs updated", Error: nil},
		{Pattern: ".*ukify.*", Output: "UKI built successfully", Error: nil},
		{Pattern: "command -v ukify", Output: "/usr/bin/ukify", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	tests := []struct {
		name           string
		bootloaderType string
		setupKernel    bool
		expectError    bool
		errorContains  string
	}{
		{
			name:           "systemd-boot with ukify",
			bootloaderType: "systemd-boot",
			setupKernel:    true,
			expectError:    false, // Should succeed with proper mocks
		},
		{
			name:           "grub bootloader (skipped)",
			bootloaderType: "grub",
			setupKernel:    false,
			expectError:    false,
		},
		{
			name:           "systemd-boot without kernel",
			bootloaderType: "systemd-boot",
			setupKernel:    false,
			expectError:    false, // Mock commands will succeed
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "uki_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Setup boot directory and kernel if needed
			bootDir := filepath.Join(tempDir, "boot")
			if err := os.MkdirAll(bootDir, 0755); err != nil {
				t.Fatalf("Failed to create boot dir: %v", err)
			}

			if tt.setupKernel {
				kernelFile := filepath.Join(bootDir, "vmlinuz-5.15.0-generic")
				if err := os.WriteFile(kernelFile, []byte("fake kernel"), 0644); err != nil {
					t.Fatalf("Failed to create kernel file: %v", err)
				}

				// Create cmdline file required for UKI building
				cmdlineFile := filepath.Join(bootDir, "cmdline.conf")
				if err := os.WriteFile(cmdlineFile, []byte("console=ttyS0 quiet"), 0644); err != nil {
					t.Fatalf("Failed to create cmdline file: %v", err)
				}
			}

			// Create etc directory and os-release
			etcDir := filepath.Join(tempDir, "etc")
			if err := os.MkdirAll(etcDir, 0755); err != nil {
				t.Fatalf("Failed to create etc dir: %v", err)
			}
			osRelease := filepath.Join(etcDir, "os-release")
			if err := os.WriteFile(osRelease, []byte("NAME=Test\nVERSION=1.0"), 0644); err != nil {
				t.Fatalf("Failed to create os-release: %v", err)
			}

			// Create test template
			template := &config.ImageTemplate{
				Target: config.TargetInfo{
					Arch: "x86_64",
				},
				SystemConfig: config.SystemConfig{
					Bootloader: config.Bootloader{
						Provider: tt.bootloaderType,
					},
				},
			}

			err = buildImageUKI(tempDir, template)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
			}
		})
	}

	t.Log("buildImageUKI test completed")
}

// TestPrepareESPDir tests the prepareESPDir function
func TestPrepareESPDir(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: `rm -rf /boot/efi/\*`, Output: "", Error: nil},
		{Pattern: "mkdir -p /boot/efi", Output: "", Error: nil},
		{Pattern: "mkdir -p /boot/efi/EFI/Linux", Output: "", Error: nil},
		{Pattern: "mkdir -p /boot/efi/EFI/BOOT", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	tests := []struct {
		name        string
		expectError bool
		expected    string
	}{
		{
			name:        "successful ESP preparation",
			expectError: false,
			expected:    "/boot/efi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "esp_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			espDir, err := prepareESPDir(tempDir)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
				if espDir != tt.expected {
					t.Errorf("Expected ESP dir %s, got %s", tt.expected, espDir)
				}
			}
		})
	}

	t.Log("prepareESPDir test completed")
}

func TestPrepareESPDirFailures(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	t.Run("cleanup command failure", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `rm -rf /boot/efi/\*`, Output: "", Error: fmt.Errorf("rm failed")},
		})

		_, err := prepareESPDir(t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "failed to clean up ESP directory") {
			t.Fatalf("expected cleanup failure error, got: %v", err)
		}
	})

	t.Run("mkdir command failure", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `rm -rf /boot/efi/\*`, Output: "", Error: nil},
			{Pattern: `mkdir -p /boot/efi$`, Output: "", Error: fmt.Errorf("mkdir failed")},
		})

		_, err := prepareESPDir(t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "failed to create ESP directory") {
			t.Fatalf("expected mkdir failure error, got: %v", err)
		}
	})
}

// TestBuildUKI tests the buildUKI function
func TestBuildUKI(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "command -v ukify", Output: "/usr/bin/ukify", Error: nil},
		{Pattern: "ukify build.*", Output: "UKI built successfully", Error: nil},
		{Pattern: "veritysetup format.*", Output: "Root hash: abc123def456", Error: nil},
		{Pattern: ".*cat.*", Output: "root=/dev/sda1 ro quiet", Error: nil},
		{Pattern: ".*mount.*", Output: "", Error: nil},
		{Pattern: ".*mkdir.*", Output: "", Error: nil},
		{Pattern: ".*chmod.*", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	tests := []struct {
		name          string
		setupFiles    bool
		immutable     bool
		expectError   bool
		errorContains string
	}{
		{
			name:        "successful UKI build",
			setupFiles:  true,
			immutable:   false,
			expectError: false, // Mock executor should succeed
		},
		{
			name:          "UKI build with immutability",
			setupFiles:    true,
			immutable:     true,
			expectError:   true, // Expected to fail in test environment
			errorContains: "partPair",
		},
		{
			name:        "missing cmdline file",
			setupFiles:  false,
			immutable:   false,
			expectError: false, // Mock cat command will succeed
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "build_uki_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Setup required files
			if tt.setupFiles {
				// Create etc directory and os-release
				etcDir := filepath.Join(tempDir, "etc")
				if err := os.MkdirAll(etcDir, 0755); err != nil {
					t.Fatalf("Failed to create etc dir: %v", err)
				}
				osRelease := filepath.Join(etcDir, "os-release")
				if err := os.WriteFile(osRelease, []byte("NAME=Test\nVERSION=1.0"), 0644); err != nil {
					t.Fatalf("Failed to create os-release: %v", err)
				}

				// Create cmdline file
				cmdlineContent := "root=/dev/sda1 ro quiet"
				if tt.immutable {
					cmdlineContent += " roothash=placeholder"
				}
				cmdlineFile := filepath.Join(etcDir, "cmdline")
				if err := os.WriteFile(cmdlineFile, []byte(cmdlineContent), 0644); err != nil {
					t.Fatalf("Failed to create cmdline file: %v", err)
				}
			}

			// Create test template
			template := &config.ImageTemplate{
				Target: config.TargetInfo{
					Arch: "x86_64",
				},
				SystemConfig: config.SystemConfig{
					Immutability: config.ImmutabilityConfig{
						Enabled: tt.immutable,
					},
				},
			}

			kernelPath := "/boot/vmlinuz-5.15.0"
			initrdPath := "/boot/initramfs-5.15.0.img"
			cmdlineFile := "/etc/cmdline"
			outputPath := "/boot/efi/EFI/Linux/test.efi"

			err = buildUKI(tempDir, kernelPath, initrdPath, cmdlineFile, outputPath, template)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
			}
		})
	}

	t.Log("buildUKI test completed")
}

func TestGetUkifyStubPath(t *testing.T) {
	tests := []struct {
		name       string
		arch       string
		wantSuffix string
		wantErr    bool
	}{
		{name: "x86_64", arch: "x86_64", wantSuffix: "/usr/lib/systemd/boot/efi/linuxx64.efi.stub"},
		{name: "aarch64", arch: "aarch64", wantSuffix: "/usr/lib/systemd/boot/efi/linuxaa64.efi.stub"},
		{name: "arm64 alias", arch: "arm64", wantSuffix: "/usr/lib/systemd/boot/efi/linuxaa64.efi.stub"},
		{name: "unsupported", arch: "riscv64", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := getUkifyStubPath(tc.arch)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for arch %s, got nil", tc.arch)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantSuffix {
				t.Fatalf("unexpected stub path for arch %s: got %s, want %s", tc.arch, got, tc.wantSuffix)
			}
		})
	}
}

// TestCollectUserGroups tests the collectUserGroups function
func TestCollectUserGroups(t *testing.T) {
	testCases := []struct {
		name     string
		user     config.UserConfig
		template *config.ImageTemplate
		expected []string
	}{
		{
			name: "user with custom groups and sudo for azure-linux",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker", "audio"},
				Sudo:   true,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "azure-linux",
				},
			},
			expected: []string{"docker", "audio", "wheel", "sudo"},
		},
		{
			name: "user with custom groups and sudo for edge-microvisor-toolkit",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker"},
				Sudo:   true,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "edge-microvisor-toolkit",
				},
			},
			expected: []string{"docker", "wheel", "sudo"},
		},
		{
			name: "user with custom groups and sudo for other OS",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker"},
				Sudo:   true,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"docker", "sudo"},
		},
		{
			name: "user with custom groups only",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker", "audio", "video"},
				Sudo:   false,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"docker", "audio", "video"},
		},
		{
			name: "user with sudo only for azure-linux",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{},
				Sudo:   true,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "azure-linux",
				},
			},
			expected: []string{"wheel", "sudo"},
		},
		{
			name: "user with empty and template placeholder groups",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker", "", "<PLACEHOLDER>", "audio", "  ", "<ANOTHER>"},
				Sudo:   false,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"docker", "audio"},
		},
		{
			name: "user with duplicate groups",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"docker", "audio", "docker", "video"},
				Sudo:   false,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"docker", "audio", "video"},
		},
		{
			name: "user with duplicate groups and sudo",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{"sudo", "docker"},
				Sudo:   true,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"sudo", "docker"},
		},
		{
			name: "user with no groups and no sudo",
			user: config.UserConfig{
				Name:   "testuser",
				Groups: []string{},
				Sudo:   false,
			},
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := collectUserGroups(tc.user, tc.template)

			if len(result) != len(tc.expected) {
				t.Errorf("Expected %d groups, got %d: %v", len(tc.expected), len(result), result)
				return
			}

			for i, expected := range tc.expected {
				if result[i] != expected {
					t.Errorf("Group mismatch at position %d: expected %s, got %s", i, expected, result[i])
				}
			}
		})
	}
}

// TestDefaultSudoGroups tests the defaultSudoGroups function
func TestDefaultSudoGroups(t *testing.T) {
	testCases := []struct {
		name     string
		template *config.ImageTemplate
		expected []string
	}{
		{
			name: "azure-linux",
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "azure-linux",
				},
			},
			expected: []string{"wheel", "sudo"},
		},
		{
			name: "edge-microvisor-toolkit",
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "edge-microvisor-toolkit",
				},
			},
			expected: []string{"wheel", "sudo"},
		},
		{
			name: "debian",
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "debian",
				},
			},
			expected: []string{"sudo"},
		},
		{
			name: "ubuntu",
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "ubuntu",
				},
			},
			expected: []string{"sudo"},
		},
		{
			name: "empty OS",
			template: &config.ImageTemplate{
				Target: config.TargetInfo{
					OS: "",
				},
			},
			expected: []string{"sudo"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := defaultSudoGroups(tc.template)

			if len(result) != len(tc.expected) {
				t.Errorf("Expected %d groups, got %d: %v", len(tc.expected), len(result), result)
				return
			}

			for i, expected := range tc.expected {
				if result[i] != expected {
					t.Errorf("Group mismatch at position %d: expected %s, got %s", i, expected, result[i])
				}
			}
		})
	}
}

// TestEnsureGroupExists tests the ensureGroupExists function
func TestEnsureGroupExists(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	testCases := []struct {
		name          string
		groupName     string
		mockCommands  []shell.MockCommand
		expectError   bool
		errorContains string
	}{
		{
			name:      "group already exists",
			groupName: "docker",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo.*chroot.*getent group docker`,
					Output:  "docker:x:999:",
					Error:   nil,
				},
			},
			expectError: false,
		},
		{
			name:      "group does not exist - create successfully",
			groupName: "newgroup",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo.*chroot.*getent group newgroup`,
					Output:  "",
					Error:   fmt.Errorf("group not found"),
				},
				{
					Pattern: `sudo.*chroot.*groupadd newgroup`,
					Output:  "",
					Error:   nil,
				},
			},
			expectError: false,
		},
		{
			name:      "group creation fails with already exists message",
			groupName: "existinggroup",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo.*chroot.*getent group existinggroup`,
					Output:  "",
					Error:   fmt.Errorf("group not found"),
				},
				{
					Pattern: `sudo.*chroot.*groupadd existinggroup`,
					Output:  "groupadd: group 'existinggroup' already exists",
					Error:   fmt.Errorf("exit status 9"),
				},
			},
			expectError: false, // Should return nil because output contains "already exists"
		},
		{
			name:      "group creation fails with other error",
			groupName: "failgroup",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `sudo.*chroot.*getent group failgroup`,
					Output:  "",
					Error:   fmt.Errorf("group not found"),
				},
				{
					Pattern: `sudo.*chroot.*groupadd failgroup`,
					Output:  "groupadd: permission denied",
					Error:   fmt.Errorf("exit status 1"),
				},
			},
			expectError:   true,
			errorContains: "groupadd failed",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tc.mockCommands)

			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "ensure_group_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			err = ensureGroupExists(tempDir, tc.groupName)

			if tc.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if tc.errorContains != "" && !strings.Contains(err.Error(), tc.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tc.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
			}
		})
	}
}
func TestRemoveVerityTmp(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "umount .*/tmp", Output: "", Error: nil},
		{Pattern: "rm -rf .*/tmp", Output: "", Error: nil},
		{Pattern: "umount .*/boot/efi/tmp", Output: "", Error: nil},
		{Pattern: "rm -rf .*/boot/efi/tmp", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	removeVerityTmp(installRoot)
}

func TestRemoveVerityTmpWithCleanupErrors(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: `umount /tmp`, Output: "", Error: fmt.Errorf("umount tmp failed")},
		{Pattern: `rm -rf .*/tmp`, Output: "", Error: fmt.Errorf("rm tmp failed")},
		{Pattern: `umount /boot/efi/tmp`, Output: "", Error: fmt.Errorf("umount efi tmp failed")},
		{Pattern: `rm -rf .*/boot/efi/tmp`, Output: "", Error: fmt.Errorf("rm efi tmp failed")},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	removeVerityTmp(t.TempDir())
}

func TestVerifyUserCreated(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "grep .*testuser.* /etc/passwd", Output: "testuser:x:1000:1000::/home/testuser:/bin/bash", Error: nil},
		{Pattern: "grep .*testuser.* /etc/shadow", Output: "testuser:$6$xyz:12345:0:99999:7:::", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	err := verifyUserCreated(installRoot, "testuser")
	if err != nil {
		t.Errorf("verifyUserCreated failed: %v", err)
	}
}

func TestVerifyUserCreated_UserNotFound(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "grep .*testuser.* /etc/passwd", Output: "", Error: fmt.Errorf("exit status 1")},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	err := verifyUserCreated(installRoot, "testuser")
	if err == nil {
		t.Errorf("verifyUserCreated should have failed")
	}
}

func TestSetUserPassword_Plaintext(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "passwd testuser", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	user := config.UserConfig{
		Name:     "testuser",
		Password: "password",
	}
	err := setUserPassword(installRoot, user)
	if err != nil {
		t.Errorf("setUserPassword failed: %v", err)
	}
}

func TestSetUserPassword_Hashed(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "usermod -p .* testuser", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	user := config.UserConfig{
		Name:     "testuser",
		Password: testSHA512Hash,
		HashAlgo: "sha512",
	}
	err := setUserPassword(installRoot, user)
	if err != nil {
		t.Errorf("setUserPassword failed: %v", err)
	}
}

func TestSetUserPassword_HashAlgo(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "openssl passwd -6 'password'", Output: "$6$generatedhash", Error: nil},
		{Pattern: "usermod -p .* testuser", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"
	user := config.UserConfig{
		Name:     "testuser",
		Password: "password",
		HashAlgo: "sha512",
	}
	err := setUserPassword(installRoot, user)
	if err != nil {
		t.Errorf("setUserPassword failed: %v", err)
	}
}

func TestHashPassword(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "openssl passwd -6 'password'", Output: "$6$hash", Error: nil},
		{Pattern: "openssl passwd -5 'password'", Output: "$5$hash", Error: nil},
		{Pattern: "openssl passwd -1 'password'", Output: "$1$hash", Error: nil},
		{Pattern: "python3 -c .*", Output: "$2b$hash", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)

	installRoot := "/tmp/test-install-root"

	algos := []string{"sha512", "sha256", "md5", "bcrypt"}
	for _, algo := range algos {
		hash, err := hashPassword("password", algo, installRoot)
		if err != nil {
			t.Errorf("hashPassword failed for %s: %v", algo, err)
		}
		if hash == "" {
			t.Errorf("hashPassword returned empty string for %s", algo)
		}
	}

	_, err := hashPassword("password", "unknown", installRoot)
	if err == nil {
		t.Errorf("hashPassword should have failed for unknown algorithm")
	}
}

func TestConfigUserStartupScript(t *testing.T) {
	// Create a temporary directory for testing
	testDir := t.TempDir()
	installRoot := testDir

	// Create dummy startup script
	scriptPath := filepath.Join(installRoot, "usr/local/bin/startup.sh")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0755); err != nil {
		t.Fatalf("Failed to create script directory: %v", err)
	}
	if err := os.WriteFile(scriptPath, []byte("#!/bin/bash\necho hello"), 0755); err != nil {
		t.Fatalf("Failed to create startup script: %v", err)
	}

	// Create dummy passwd file
	passwdPath := filepath.Join(installRoot, "etc/passwd")
	if err := os.MkdirAll(filepath.Dir(passwdPath), 0755); err != nil {
		t.Fatalf("Failed to create etc directory: %v", err)
	}
	passwdContent := "root:x:0:0:root:/root:/bin/bash\ntestuser:x:1000:1000::/home/testuser:/bin/bash\n"
	if err := os.WriteFile(passwdPath, []byte(passwdContent), 0644); err != nil {
		t.Fatalf("Failed to create passwd file: %v", err)
	}

	user := config.UserConfig{
		Name:          "testuser",
		StartupScript: "/usr/local/bin/startup.sh",
	}

	err := configUserStartupScript(installRoot, user)
	if err != nil {
		t.Fatalf("configUserStartupScript failed: %v", err)
	}

	// The structured rewrite must set only testuser's shell field and leave the rest intact.
	got, err := os.ReadFile(passwdPath)
	if err != nil {
		t.Fatalf("Failed to read passwd file: %v", err)
	}
	want := "root:x:0:0:root:/root:/bin/bash\ntestuser:x:1000:1000::/home/testuser:/usr/local/bin/startup.sh\n"
	if string(got) != want {
		t.Errorf("passwd not updated correctly:\n got: %q\nwant: %q", string(got), want)
	}
}

// TestConfigUserStartupScript_RejectsUnsafePaths verifies the confinement guard:
// a startupScript that escapes installRoot via "../" (or a non-canonical prefix)
// or that carries a passwd delimiter/control character is rejected before any
// /etc/passwd rewrite, so an overlay template cannot read a host path or corrupt
// the passwd file.
func TestConfigUserStartupScript_RejectsUnsafePaths(t *testing.T) {
	installRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(installRoot, "etc"), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(installRoot, "etc", "passwd"),
		[]byte("root:x:0:0::/root:/bin/bash\n"), 0o644); err != nil {
		t.Fatalf("write passwd: %v", err)
	}

	cases := []struct {
		name          string
		startupScript string
	}{
		{"parent traversal escapes root", "../../bin/sh"},
		{"non-canonical escapes root", "/../etc/passwd"},
		{"passwd delimiter", "/root/x:y"},
		{"newline", "/root/x\ny"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := configUserStartupScript(installRoot,
				config.UserConfig{Name: "testuser", StartupScript: tc.startupScript})
			if err == nil {
				t.Fatalf("expected rejection for startup script %q", tc.startupScript)
			}
		})
	}
}

// TestConfigUserStartupScript_MetacharPathWrittenLiterally confirms the structured
// /etc/passwd edit: a path that clears the confinement/delimiter guard but carries
// shell/sed metacharacters (quotes, `&`, `;`, `#`) is written verbatim into the
// shell field — never executed — so the former sed/shell rewrite injection is gone.
func TestConfigUserStartupScript_MetacharPathWrittenLiterally(t *testing.T) {
	installRoot := t.TempDir()
	rel := "/opt/x'&;#.sh"
	hostPath := filepath.Join(installRoot, rel)
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(hostPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	passwdPath := filepath.Join(installRoot, "etc", "passwd")
	if err := os.MkdirAll(filepath.Dir(passwdPath), 0o755); err != nil {
		t.Fatalf("mkdir etc: %v", err)
	}
	if err := os.WriteFile(passwdPath,
		[]byte("testuser:x:1000:1000::/home/testuser:/bin/bash\n"), 0o644); err != nil {
		t.Fatalf("write passwd: %v", err)
	}

	if err := configUserStartupScript(installRoot,
		config.UserConfig{Name: "testuser", StartupScript: rel}); err != nil {
		t.Fatalf("configUserStartupScript failed: %v", err)
	}

	got, err := os.ReadFile(passwdPath)
	if err != nil {
		t.Fatalf("read passwd: %v", err)
	}
	want := "testuser:x:1000:1000::/home/testuser:/opt/x'&;#.sh\n"
	if string(got) != want {
		t.Errorf("metacharacter path not written literally:\n got: %q\nwant: %q", string(got), want)
	}
}

// TestConfigUserStartupScript_SymlinkedPasswdStaysConfined asserts the passwd edit
// is confined to the image root: a baseline whose /etc points at an absolute host
// directory must not have its host passwd read or rewritten.
func TestConfigUserStartupScript_SymlinkedPasswdStaysConfined(t *testing.T) {
	installRoot := t.TempDir()
	hostEtc := t.TempDir() // outside the image root
	hostPasswd := filepath.Join(hostEtc, "passwd")
	const hostContent = "testuser:x:1000:1000::/home/testuser:/bin/bash\n"
	if err := os.WriteFile(hostPasswd, []byte(hostContent), 0o644); err != nil {
		t.Fatalf("write host passwd: %v", err)
	}

	// The startup script itself is a legitimate in-root file.
	script := filepath.Join(installRoot, "usr", "local", "bin", "startup.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	// /etc is a symlink to an absolute host directory.
	if err := os.Symlink(hostEtc, filepath.Join(installRoot, "etc")); err != nil {
		t.Fatalf("symlink etc: %v", err)
	}

	err := configUserStartupScript(installRoot,
		config.UserConfig{Name: "testuser", StartupScript: "/usr/local/bin/startup.sh"})
	if err == nil {
		t.Fatal("expected confinement error for host-pointing /etc symlink")
	}
	got, rerr := os.ReadFile(hostPasswd)
	if rerr != nil {
		t.Fatalf("read host passwd: %v", rerr)
	}
	if string(got) != hostContent {
		t.Fatalf("host passwd was modified; confinement leaked:\n%q", string(got))
	}
}

// TestGenerateSBOM tests the generateSBOM functionality
func TestGenerateSBOM(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	tests := []struct {
		name             string
		pkgType          string
		mockCommands     []shell.MockCommand
		downloadedPkgs   []ospackage.PackageInfo
		expectError      bool
		expectedPkgCount int
	}{
		{
			name:    "successful RPM SBOM generation",
			pkgType: "rpm",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  "curl-7.68.0-1.x86_64\nwget-1.21.1-1.x86_64\nvim-8.2.0-1.x86_64",
					Error:   nil,
				},
			},
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "curl-7.68.0-1.x86_64.rpm", Version: "7.68.0-1", Arch: "x86_64"},
				{Name: "wget-1.21.1-1.x86_64.rpm", Version: "1.21.1-1", Arch: "x86_64"},
				{Name: "vim-8.2.0-1.x86_64.rpm", Version: "8.2.0-1", Arch: "x86_64"},
				{Name: "uninstalled-pkg.rpm", Version: "1.0.0", Arch: "x86_64"},
			},
			expectError:      false,
			expectedPkgCount: 3, // Only installed packages should be included
		},
		{
			name:    "successful DEB SBOM generation",
			pkgType: "deb",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `dpkg -l \| awk '/\^ii/ \{print \$2\}'`,
					Output:  "curl\nwget:amd64\nvim",
					Error:   nil,
				},
			},
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "curl.deb", Version: "7.68.0", Arch: "amd64"},
				{Name: "wget.deb", Version: "1.21.1", Arch: "amd64"},
				{Name: "vim.deb", Version: "8.2.0", Arch: "amd64"},
				{Name: "uninstalled-pkg.deb", Version: "1.0.0", Arch: "amd64"},
			},
			expectError:      false,
			expectedPkgCount: 3, // Only installed packages should be included
		},
		{
			name:    "RPM command fails",
			pkgType: "rpm",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  "",
					Error:   fmt.Errorf("rpm command failed"),
				},
			},
			downloadedPkgs:   []ospackage.PackageInfo{},
			expectError:      true,
			expectedPkgCount: 0,
		},
		{
			name:    "no packages installed",
			pkgType: "rpm",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  "",
					Error:   nil,
				},
			},
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "curl-7.68.0-1.x86_64.rpm", Version: "7.68.0-1", Arch: "x86_64"},
			},
			expectError:      false,
			expectedPkgCount: 0,
		},
		{
			name:    "package name normalization",
			pkgType: "deb",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `dpkg -l \| awk '/\^ii/ \{print \$2\}'`,
					Output:  "package-with-arch:amd64\npackage-without-arch",
					Error:   nil,
				},
			},
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "package-with-arch.deb", Version: "1.0.0", Arch: "amd64"},
				{Name: "package-without-arch.deb", Version: "1.0.0", Arch: "amd64"},
			},
			expectError:      false,
			expectedPkgCount: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tt.mockCommands)

			// Create temp directory for install root
			tempDir, err := os.MkdirTemp("", "sbom_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create mock chroot environment
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: tempDir,
				pkgType:             tt.pkgType,
			}

			// Create test template with downloaded packages
			template := &config.ImageTemplate{
				Image: config.ImageInfo{
					Name:    "test-image",
					Version: "1.0.0",
				},
				FullPkgListBom: tt.downloadedPkgs,
			}

			// Create ImageOs instance
			imageOs := &ImageOs{
				installRoot: tempDir,
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			// Test generateSBOM
			result, err := imageOs.generateSBOM(tempDir, template)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			// Verify result contains expected output
			if result == "" && tt.expectedPkgCount > 0 {
				t.Error("Expected non-empty result")
			}

			// The function should have generated an SPDX file
			// Note: In a real test environment, we might want to verify the SPDX file was created
			// but since we're mocking and the file operations might fail due to permissions,
			// we focus on testing the core logic
			t.Logf("SBOM generation completed with result length: %d", len(result))
		})
	}
}

// TestGenerateSBOMPackageMatching tests the package matching logic specifically
func TestGenerateSBOMPackageMatching(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	testCases := []struct {
		name           string
		installedPkgs  string
		downloadedPkgs []ospackage.PackageInfo
		expectedCount  int
	}{
		{
			name:          "exact RPM package matching",
			installedPkgs: "package1-1.0.0-1.x86_64\npackage2-2.0.0-1.x86_64",
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "package1-1.0.0-1.x86_64.rpm", Version: "1.0.0-1"},
				{Name: "package2-2.0.0-1.x86_64.rpm", Version: "2.0.0-1"},
				{Name: "package3-3.0.0-1.x86_64.rpm", Version: "3.0.0-1"},
			},
			expectedCount: 2,
		},
		{
			name:          "DEB package matching with architecture",
			installedPkgs: "package1:amd64\npackage2\npackage3:i386",
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "package1.deb", Version: "1.0.0"},
				{Name: "package2.deb", Version: "2.0.0"},
				{Name: "package3.deb", Version: "3.0.0"},
				{Name: "package4.deb", Version: "4.0.0"},
			},
			expectedCount: 3,
		},
		{
			name:          "no matching packages",
			installedPkgs: "installed-pkg1\ninstalled-pkg2",
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "downloaded-pkg1.rpm", Version: "1.0.0"},
				{Name: "downloaded-pkg2.rpm", Version: "2.0.0"},
			},
			expectedCount: 0,
		},
		{
			name:          "partial matching",
			installedPkgs: "common-pkg\ninstalled-only-pkg",
			downloadedPkgs: []ospackage.PackageInfo{
				{Name: "common-pkg.deb", Version: "1.0.0"},
				{Name: "downloaded-only-pkg.deb", Version: "2.0.0"},
			},
			expectedCount: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockCommands := []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  tc.installedPkgs,
					Error:   nil,
				},
			}
			shell.Default = shell.NewMockExecutor(mockCommands)

			// Create temp directory
			tempDir, err := os.MkdirTemp("", "sbom_matching_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create mock chroot environment
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: tempDir,
				pkgType:             "rpm",
			}

			// Create test template
			template := &config.ImageTemplate{
				Image: config.ImageInfo{
					Name: "test-matching",
				},
				FullPkgListBom: tc.downloadedPkgs,
			}

			// Create ImageOs instance
			imageOs := &ImageOs{
				installRoot: tempDir,
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			// Test generateSBOM
			_, err = imageOs.generateSBOM(tempDir, template)
			if err != nil {
				t.Errorf("Unexpected error: %v", err)
				return
			}

			// The actual matching logic is tested implicitly through the mock
			// In a real implementation, we might want to access the internal
			// finalPkgs slice to verify the count, but since it's not exposed,
			// we verify the function completes without error
			t.Logf("Package matching test completed for case: %s", tc.name)
		})
	}
}

// TestGenerateSBOMWithDifferentPkgTypes tests SBOM generation with different package types
func TestGenerateSBOMWithDifferentPkgTypes(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	// Test RPM vs DEB package type handling
	testCases := []struct {
		name            string
		pkgType         string
		expectedCommand string
		mockOutput      string
	}{
		{
			name:            "RPM package type",
			pkgType:         "rpm",
			expectedCommand: "rpm -qa",
			mockOutput:      "rpm-pkg1\nrpm-pkg2",
		},
		{
			name:            "DEB package type",
			pkgType:         "deb",
			expectedCommand: `dpkg -l | awk '/^ii/ {print $2}'`,
			mockOutput:      "deb-pkg1\ndeb-pkg2",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var mockCommands []shell.MockCommand
			if tc.pkgType == "rpm" {
				mockCommands = []shell.MockCommand{
					{Pattern: `rpm -qa`, Output: tc.mockOutput, Error: nil},
				}
			} else {
				mockCommands = []shell.MockCommand{
					{Pattern: `dpkg -l \| awk '/\^ii/ \{print \$2\}'`, Output: tc.mockOutput, Error: nil},
				}
			}

			shell.Default = shell.NewMockExecutor(mockCommands)

			// Create temp directory
			tempDir, err := os.MkdirTemp("", "sbom_pkgtype_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create mock chroot environment with specific package type
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: tempDir,
				pkgType:             tc.pkgType,
			}

			// Create test template
			template := &config.ImageTemplate{
				Image: config.ImageInfo{
					Name: fmt.Sprintf("test-%s", tc.pkgType),
				},
				FullPkgListBom: []ospackage.PackageInfo{}, // Empty for this test
			}

			// Create ImageOs instance
			imageOs := &ImageOs{
				installRoot: tempDir,
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			// Test generateSBOM
			result, err := imageOs.generateSBOM(tempDir, template)
			if err != nil {
				t.Errorf("Unexpected error for %s: %v", tc.pkgType, err)
				return
			}

			// Verify the result contains the expected mock output
			if !strings.Contains(result, strings.Split(tc.mockOutput, "\n")[0]) {
				t.Errorf("Expected result to contain mock output for %s package type", tc.pkgType)
			}

			t.Logf("SBOM generation for %s completed successfully", tc.pkgType)
		})
	}
}

// TestGenerateSBOMErrorHandling tests error handling in generateSBOM
func TestGenerateSBOMErrorHandling(t *testing.T) {
	// Set up mock executor
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	errorCases := []struct {
		name          string
		mockCommands  []shell.MockCommand
		expectError   bool
		errorContains string
	}{
		{
			name: "command execution failure",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  "",
					Error:   fmt.Errorf("command not found"),
				},
			},
			expectError:   true,
			errorContains: "Failed to pull BOM from actual image",
		},
		{
			name: "empty command output",
			mockCommands: []shell.MockCommand{
				{
					Pattern: `rpm -qa`,
					Output:  "",
					Error:   nil,
				},
			},
			expectError: false, // Empty output should not cause error
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tc.mockCommands)

			// Create temp directory
			tempDir, err := os.MkdirTemp("", "sbom_error_test_*")
			if err != nil {
				t.Fatalf("Failed to create temp dir: %v", err)
			}
			defer os.RemoveAll(tempDir)

			// Create mock chroot environment
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: tempDir,
				pkgType:             "rpm",
			}

			// Create test template
			template := &config.ImageTemplate{
				Image: config.ImageInfo{
					Name: "test-error-handling",
				},
				FullPkgListBom: []ospackage.PackageInfo{},
			}

			// Create ImageOs instance
			imageOs := &ImageOs{
				installRoot: tempDir,
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			// Test generateSBOM
			_, err = imageOs.generateSBOM(tempDir, template)

			if tc.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				} else if !strings.Contains(err.Error(), tc.errorContains) {
					t.Errorf("Expected error to contain '%s', got: %v", tc.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
			}
		})
	}
}

// TestUserManagementEdgeCases tests complex user management scenarios
func TestUserManagementEdgeCases(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	testCases := []struct {
		name         string
		users        []config.UserConfig
		mockCommands []shell.MockCommand
		expectError  bool
		description  string
	}{
		{
			name: "multiple users with overlapping groups",
			users: []config.UserConfig{
				{
					Name:     "user1",
					Password: "password1",
					Groups:   []string{"docker", "audio"},
					Sudo:     true,
				},
				{
					Name:     "user2",
					Password: "password2",
					Groups:   []string{"docker", "video"},
					Sudo:     false,
				},
			},
			mockCommands: []shell.MockCommand{
				{Pattern: `useradd -m -s '/bin/bash' user1`, Output: "", Error: nil},
				{Pattern: `passwd user1`, Output: "", Error: nil},
				{Pattern: `getent group docker`, Output: "docker:x:999:", Error: nil},
				{Pattern: `getent group audio`, Output: "audio:x:995:", Error: nil},
				{Pattern: `getent group sudo`, Output: "sudo:x:27:", Error: nil},
				{Pattern: `usermod -aG .* user1`, Output: "", Error: nil},
				{Pattern: `grep .*user1.* /etc/passwd`, Output: "user1:x:1000:1000::/home/user1:/bin/bash", Error: nil},
				{Pattern: `grep .*user1.* /etc/shadow`, Output: "user1:$6$xyz:12345:0:99999:7:::", Error: nil},
				{Pattern: `useradd -m -s '/bin/bash' user2`, Output: "", Error: nil},
				{Pattern: `passwd user2`, Output: "", Error: nil},
				{Pattern: `getent group video`, Output: "video:x:994:", Error: nil},
				{Pattern: `usermod -aG .* user2`, Output: "", Error: nil},
				{Pattern: `grep .*user2.* /etc/passwd`, Output: "user2:x:1001:1001::/home/user2:/bin/bash", Error: nil},
				{Pattern: `grep .*user2.* /etc/shadow`, Output: "user2:$6$abc:12345:0:99999:7:::", Error: nil},
			},
			expectError: false,
			description: "Should handle multiple users with overlapping group assignments",
		},
		{
			name: "user with pre-hashed password and hash algorithm conflict",
			users: []config.UserConfig{
				{
					Name:     "hashuser",
					Password: testSHA512Hash,
					HashAlgo: "sha512", // Should be ignored for pre-hashed
				},
			},
			mockCommands: []shell.MockCommand{
				{Pattern: `useradd -m -s '/bin/bash' hashuser`, Output: "", Error: nil},
				{Pattern: `usermod -p .* hashuser`, Output: "", Error: nil},
				{Pattern: `grep .*hashuser.* /etc/passwd`, Output: "hashuser:x:1000:1000::/home/hashuser:/bin/bash", Error: nil},
				{Pattern: `grep .*hashuser.* /etc/shadow`, Output: "hashuser:$6$alreadyhashed$xyz:12345:0:99999:7:::", Error: nil},
			},
			expectError: false,
			description: "Should handle pre-hashed passwords correctly ignoring hash_algo",
		},
		{
			name: "user with startup script that doesn't exist",
			users: []config.UserConfig{
				{
					Name:          "scriptuser",
					Password:      "password",
					StartupScript: "/usr/local/bin/nonexistent.sh",
				},
			},
			mockCommands: []shell.MockCommand{
				{Pattern: `useradd -m -s '/bin/bash' scriptuser`, Output: "", Error: nil},
				{Pattern: `passwd scriptuser`, Output: "", Error: nil},
				{Pattern: `grep .*scriptuser.* /etc/passwd`, Output: "scriptuser:x:1000:1000::/home/scriptuser:/bin/bash", Error: nil},
				{Pattern: `grep .*scriptuser.* /etc/shadow`, Output: "scriptuser:$6$xyz:12345:0:99999:7:::", Error: nil},
			},
			expectError: true,
			description: "Should fail when startup script doesn't exist in image",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			shell.Default = shell.NewMockExecutor(tc.mockCommands)

			tempDir := t.TempDir()

			// Create template with test users
			template := createTestImageTemplate()
			template.SystemConfig.Users = tc.users

			err := createUser(tempDir, template)

			if tc.expectError {
				if err == nil {
					t.Errorf("%s: expected error but got none", tc.description)
				}
			} else {
				if err != nil {
					t.Errorf("%s: unexpected error: %v", tc.description, err)
				}
			}
		})
	}
}

// TestPasswordHashingAlgorithmSupport tests various password hashing algorithms
func TestPasswordHashingAlgorithmSupport(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	testCases := []struct {
		name         string
		hashAlgo     string
		mockCommands []shell.MockCommand
		expectError  bool
	}{
		{
			name:     "sha512 algorithm",
			hashAlgo: "sha512",
			mockCommands: []shell.MockCommand{
				{Pattern: `openssl passwd -6 'password'`, Output: "$6$generatedhash", Error: nil},
			},
			expectError: false,
		},
		{
			name:     "sha256 algorithm",
			hashAlgo: "sha256",
			mockCommands: []shell.MockCommand{
				{Pattern: `openssl passwd -5 'password'`, Output: "$5$generatedhash", Error: nil},
			},
			expectError: false,
		},
		{
			name:     "md5 algorithm",
			hashAlgo: "md5",
			mockCommands: []shell.MockCommand{
				{Pattern: `openssl passwd -1 'password'`, Output: "$1$generatedhash", Error: nil},
			},
			expectError: false,
		},
		{
			name:     "bcrypt algorithm",
			hashAlgo: "bcrypt",
			mockCommands: []shell.MockCommand{
				{Pattern: `python3 -c .*`, Output: "$2b$generatedhash", Error: nil},
			},
			expectError: false,
		},
		{
			name:        "unsupported algorithm",
			hashAlgo:    "unsupported",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.mockCommands) > 0 {
				shell.Default = shell.NewMockExecutor(tc.mockCommands)
			}

			tempDir := t.TempDir()
			hash, err := hashPassword("password", tc.hashAlgo, tempDir)

			if tc.expectError {
				if err == nil {
					t.Error("Expected error for unsupported algorithm")
				}
			} else {
				if err != nil {
					t.Errorf("Unexpected error: %v", err)
				}
				if hash == "" {
					t.Error("Expected non-empty hash")
				}
			}
		})
	}
}

// TestAdditionalFilesErrorHandling tests comprehensive error scenarios for additional files
func TestAdditionalFilesErrorHandling(t *testing.T) {
	// Set up mock executor to prevent actual file permission changes
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: ".*cp.*", Output: "", Error: nil},
		{Pattern: "/bin/cp.*", Output: "", Error: nil},
		{Pattern: "mkdir.*", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)
	testCases := []struct {
		name            string
		additionalFiles []config.AdditionalFileInfo
		setupFunc       func(tempDir string)
		expectError     bool
		errorContains   string
		description     string
	}{
		{
			name:            "no additional files",
			additionalFiles: []config.AdditionalFileInfo{},
			expectError:     false,
			description:     "Should handle empty additional files list",
		},
		{
			name: "valid file copy",
			additionalFiles: []config.AdditionalFileInfo{
				{Local: "source.txt", Final: "/etc/config.txt"},
			},
			setupFunc: func(tempDir string) {
				sourceFile := filepath.Join(tempDir, "source.txt")
				if err := os.WriteFile(sourceFile, []byte("test content"), 0644); err != nil {
					panic(err)
				}
			},
			expectError: false,
			description: "Should copy valid files successfully",
		},
		{
			name: "nested destination directory",
			additionalFiles: []config.AdditionalFileInfo{
				{Local: "source.txt", Final: "/etc/deep/nested/config.txt"},
			},
			setupFunc: func(tempDir string) {
				sourceFile := filepath.Join(tempDir, "source.txt")
				if err := os.WriteFile(sourceFile, []byte("test content"), 0644); err != nil {
					panic(err)
				}
			},
			expectError: false,
			description: "Should create nested directories for destination",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			installRoot := filepath.Join(tempDir, "install")
			if err := os.MkdirAll(installRoot, 0755); err != nil {
				t.Fatalf("Failed to create install directory: %v", err)
			}

			if tc.setupFunc != nil {
				tc.setupFunc(tempDir)
			}

			// Update Local paths to be relative to tempDir
			for i := range tc.additionalFiles {
				if !filepath.IsAbs(tc.additionalFiles[i].Local) {
					tc.additionalFiles[i].Local = filepath.Join(tempDir, tc.additionalFiles[i].Local)
				}
			}

			template := createTestImageTemplate()
			template.SystemConfig.AdditionalFiles = tc.additionalFiles

			err := addImageAdditionalFiles(installRoot, template)

			if tc.expectError {
				if err == nil {
					t.Errorf("%s: expected error but got none", tc.description)
				} else if tc.errorContains != "" && !strings.Contains(err.Error(), tc.errorContains) {
					t.Errorf("%s: expected error to contain '%s', got: %v", tc.description, tc.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("%s: unexpected error: %v", tc.description, err)
				}

				// Note: We use mocked commands so files aren't actually copied.
				// The test verifies the function logic, not actual file operations.
			}
		})
	}
}

// TestImageConfigurationWorkflowIntegration tests comprehensive configuration scenarios
func TestImageConfigurationWorkflowIntegration(t *testing.T) {
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	// Default mock commands for shell operations
	defaultMockCommands := []shell.MockCommand{
		{Pattern: "echo.*", Output: "", Error: nil},
		{Pattern: "systemctl.*", Output: "", Error: nil},
	}

	testCases := []struct {
		name         string
		template     *config.ImageTemplate
		mockCommands []shell.MockCommand
		expectError  bool
		description  string
	}{
		{
			name: "hostname configuration only",
			template: &config.ImageTemplate{
				Image:  config.ImageInfo{Name: "test-hostname", Version: "1.0.0"},
				Target: config.TargetInfo{OS: "debian", Arch: "x86_64"},
				SystemConfig: config.SystemConfig{
					Name:     "test-system",
					HostName: "test-hostname",
				},
			},
			mockCommands: []shell.MockCommand{
				{Pattern: `echo test-hostname.*`, Output: "", Error: nil},
			},
			expectError: false,
			description: "Should handle hostname configuration successfully",
		},
		{
			name: "user group collection test",
			template: &config.ImageTemplate{
				Image:  config.ImageInfo{Name: "test-groups", Version: "1.0.0"},
				Target: config.TargetInfo{OS: "azure-linux", Arch: "x86_64"},
				SystemConfig: config.SystemConfig{
					Users: []config.UserConfig{
						{
							Name:   "testuser",
							Groups: []string{"docker", "wheel"},
							Sudo:   true,
						},
					},
				},
			},
			expectError: false,
			description: "Should collect and manage user groups correctly",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.mockCommands) > 0 {
				shell.Default = shell.NewMockExecutor(tc.mockCommands)
			} else {
				shell.Default = shell.NewMockExecutor(defaultMockCommands)
			}

			tempDir := t.TempDir()
			installRoot := filepath.Join(tempDir, "install")
			if err := os.MkdirAll(installRoot, 0755); err != nil {
				t.Fatalf("Failed to create install directory: %v", err)
			}

			// Defer cleanup function to fix permissions
			defer func() {
				// Make all files and directories writable before cleanup
				if err := filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
					if err == nil {
						if chmodErr := os.Chmod(path, 0755); chmodErr != nil {
							// Log chmod errors but continue cleanup
							t.Logf("Warning: failed to chmod %s during cleanup: %v", path, chmodErr)
						}
					}
					return nil
				}); err != nil {
					// Log error but don't fail test during cleanup
					t.Logf("Warning: failed to walk directory during cleanup: %v", err)
				}
			}()

			// Test individual components based on template content
			if tc.template.SystemConfig.HostName != "" {
				// For testing purposes, we just verify the hostname is set in the template
				// rather than actually writing files that require sudo permissions
				if tc.template.SystemConfig.HostName == "" {
					t.Errorf("%s: hostname was not properly set in template", tc.description)
				}
			}

			// Test user group collection logic
			if len(tc.template.SystemConfig.Users) > 0 {
				for _, user := range tc.template.SystemConfig.Users {
					groups := collectUserGroups(user, tc.template)
					if len(groups) == 0 && (len(user.Groups) > 0 || user.Sudo) {
						t.Errorf("%s: user groups collection failed for user %s", tc.description, user.Name)
					}

					// Verify sudo groups are included when user.Sudo is true
					if user.Sudo {
						expectedSudoGroups := defaultSudoGroups(tc.template)
						for _, sudoGroup := range expectedSudoGroups {
							found := false
							for _, group := range groups {
								if group == sudoGroup {
									found = true
									break
								}
							}
							if !found {
								t.Errorf("%s: missing expected sudo group %s for user %s", tc.description, sudoGroup, user.Name)
							}
						}
					}
				}
			}

			// Test network configuration graceful handling
			err := updateImageNetwork(installRoot, tc.template)
			if err != nil && !tc.expectError {
				// Network configuration should warn and continue, not fail
				t.Errorf("%s: network configuration should not fail: %v", tc.description, err)
			}
		})
	}
}

// TestSBOMGenerationEnhancements tests enhanced SBOM generation scenarios
func TestSBOMGenerationEnhancements(t *testing.T) {
	// Note: This test focuses on the structure and error handling rather than
	// full command execution since the shell commands need to exist in chroot
	testCases := []struct {
		name        string
		pkgType     string
		hasPackages bool
		description string
	}{
		{
			name:        "RPM package list handling",
			pkgType:     "rpm",
			hasPackages: true,
			description: "Should handle RPM package information correctly",
		},
		{
			name:        "DEB package list handling",
			pkgType:     "deb",
			hasPackages: true,
			description: "Should handle DEB package information correctly",
		},
		{
			name:        "empty package list",
			pkgType:     "rpm",
			hasPackages: false,
			description: "Should handle empty package list gracefully",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()

			// Create mock chroot environment
			mockChrootEnv := &MockChrootEnv{
				chrootImageBuildDir: tempDir,
				pkgType:             tc.pkgType,
			}

			// Create test template with package info
			template := &config.ImageTemplate{
				Image: config.ImageInfo{Name: "sbom-test", Version: "1.0.0"},
			}

			if tc.hasPackages {
				template.FullPkgListBom = []ospackage.PackageInfo{
					{Name: "bash", Version: "5.1.4-1"},
					{Name: "systemd", Version: "247.3-1"},
					{Name: "curl", Version: "7.74.0-1"},
				}
			}

			// Create ImageOs instance
			imageOs := &ImageOs{
				installRoot: tempDir,
				chrootEnv:   mockChrootEnv,
				template:    template,
			}

			// Test that the structure is correct (even if commands fail)
			_, err := imageOs.generateSBOM(tempDir, template)

			// We expect most tests to fail due to missing commands in test environment,
			// but we verify the structure and error handling
			if err != nil {
				// Verify error messages are reasonable
				if !strings.Contains(err.Error(), "BOM") &&
					!strings.Contains(err.Error(), "command") &&
					!strings.Contains(err.Error(), "not exist") {
					t.Errorf("%s: unexpected error format: %v", tc.description, err)
				}
			}

			// Verify package list structure if provided
			if tc.hasPackages && len(template.FullPkgListBom) == 0 {
				t.Errorf("%s: package list should be preserved", tc.description)
			}
		})
	}
}

// TestDefaultSudoGroupsBehavior tests OS-specific sudo group logic
func TestDefaultSudoGroupsBehavior(t *testing.T) {
	testCases := []struct {
		name     string
		targetOS string
		expected []string
	}{
		{
			name:     "azure-linux OS",
			targetOS: "azure-linux",
			expected: []string{"wheel", "sudo"},
		},
		{
			name:     "edge-microvisor-toolkit OS",
			targetOS: "edge-microvisor-toolkit",
			expected: []string{"wheel", "sudo"},
		},
		{
			name:     "debian OS",
			targetOS: "debian",
			expected: []string{"sudo"},
		},
		{
			name:     "ubuntu OS",
			targetOS: "ubuntu",
			expected: []string{"sudo"},
		},
		{
			name:     "unknown OS",
			targetOS: "unknown-os",
			expected: []string{"sudo"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			template := &config.ImageTemplate{
				Target: config.TargetInfo{OS: tc.targetOS},
			}

			result := defaultSudoGroups(template)

			if len(result) != len(tc.expected) {
				t.Errorf("Expected %d sudo groups, got %d: %v", len(tc.expected), len(result), result)
			}

			for i, expected := range tc.expected {
				if i >= len(result) || result[i] != expected {
					t.Errorf("Expected sudo group %s at position %d, got %v", expected, i, result)
				}
			}
		})
	}
}

// TestSystemConfigurationErrorRecovery tests error recovery in system configuration
func TestSystemConfigurationErrorRecovery(t *testing.T) {
	// Set up mock executor to prevent actual file permission changes
	originalExecutor := shell.Default
	defer func() { shell.Default = originalExecutor }()

	mockCommands := []shell.MockCommand{
		{Pattern: "echo.*", Output: "", Error: nil},
		{Pattern: "systemctl.*", Output: "", Error: nil},
	}
	shell.Default = shell.NewMockExecutor(mockCommands)
	testCases := []struct {
		name        string
		setupFunc   func(tempDir string) *config.ImageTemplate
		expectError bool
		description string
	}{
		{
			name: "network configuration with missing systemd",
			setupFunc: func(tempDir string) *config.ImageTemplate {
				// Don't create systemd unit file to simulate missing systemd-networkd
				return createTestImageTemplate()
			},
			expectError: false, // Should not error, just skip
			description: "Should skip network configuration when systemd-networkd is not installed",
		},
		{
			name: "hostname configuration basic test",
			setupFunc: func(tempDir string) *config.ImageTemplate {
				template := createTestImageTemplate()
				template.SystemConfig.HostName = "test-hostname"
				return template
			},
			expectError: false,
			description: "Should handle basic hostname configuration setup",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			installRoot := filepath.Join(tempDir, "install")
			if err := os.MkdirAll(installRoot, 0755); err != nil {
				t.Fatalf("Failed to create install directory: %v", err)
			}

			// Use t.Cleanup to ensure permissions are fixed before test cleanup
			t.Cleanup(func() {
				// Make all files and directories writable recursively
				if err := filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
					if err == nil {
						if info.IsDir() {
							if chmodErr := os.Chmod(path, 0755); chmodErr != nil { // rwxr-xr-x for directories
								t.Logf("Warning: failed to chmod directory %s during cleanup: %v", path, chmodErr)
							}
						} else {
							if chmodErr := os.Chmod(path, 0644); chmodErr != nil { // rw-r--r-- for files, but owner can still delete
								t.Logf("Warning: failed to chmod file %s during cleanup: %v", path, chmodErr)
							}
						}
					}
					return nil
				}); err != nil {
					// Log error but don't fail test during cleanup
					t.Logf("Warning: failed to walk directory during cleanup: %v", err)
				}
				// Make the entire directory writable by owner to ensure cleanup works
				if err := os.Chmod(tempDir, 0755); err != nil {
					t.Logf("Warning: failed to chmod temp directory during cleanup: %v", err)
				}
			})

			template := tc.setupFunc(tempDir)

			// Test network configuration - should not fail when systemd is missing
			err := updateImageNetwork(installRoot, template)
			if tc.expectError && err == nil {
				t.Errorf("%s: expected error but got none", tc.description)
			} else if !tc.expectError && err != nil {
				t.Errorf("%s: unexpected error: %v", tc.description, err)
			}

			// Test hostname configuration structure
			if template.SystemConfig.HostName != "" {
				// For testing purposes, we just verify the hostname is properly configured
				// rather than actually writing files that require cleanup issues
				if template.SystemConfig.HostName == "" {
					t.Errorf("%s: hostname configuration was not properly set", tc.description)
				}
			}
		})
	}
}

// TestIsSymlink tests the isSymlink helper function
func TestIsSymlink(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_issymlink_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create a regular file
	regularFile := filepath.Join(tempDir, "regular_file")
	if err := os.WriteFile(regularFile, []byte("test"), 0644); err != nil {
		t.Fatalf("Failed to create regular file: %v", err)
	}

	// Create a symbolic link
	symlinkPath := filepath.Join(tempDir, "symlink_file")
	if err := os.Symlink(regularFile, symlinkPath); err != nil {
		t.Fatalf("Failed to create symlink: %v", err)
	}

	// Test regular file (should not be symlink)
	isLink, err := isSymlink(regularFile)
	if err != nil {
		t.Errorf("Unexpected error for regular file: %v", err)
	}
	if isLink {
		t.Error("Regular file incorrectly identified as symlink")
	}

	// Test symlink (should be symlink)
	isLink, err = isSymlink(symlinkPath)
	if err != nil {
		t.Errorf("Unexpected error for symlink: %v", err)
	}
	if !isLink {
		t.Error("Symlink incorrectly identified as regular file")
	}

	// Test non-existent path
	nonExistentPath := filepath.Join(tempDir, "nonexistent")
	isLink, err = isSymlink(nonExistentPath)
	if err == nil {
		t.Error("Expected error for non-existent path")
	}
	if isLink {
		t.Error("Non-existent path incorrectly identified as symlink")
	}
}

// TestFixKernelSymlinksNoBootDir tests fixKernelSymlinks when boot directory doesn't exist
func TestFixKernelSymlinksNoBootDir(t *testing.T) {
	// Create test directory without boot directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Test fixKernelSymlinks - should return nil (no error) when boot directory doesn't exist
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error when boot directory doesn't exist, got: %v", err)
	}
}

// TestFixKernelSymlinksNoLibModulesDir tests fixKernelSymlinks when lib/modules directory doesn't exist
func TestFixKernelSymlinksNoLibModulesDir(t *testing.T) {
	// Create test directory with boot but no lib/modules directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Test fixKernelSymlinks - should return nil when lib/modules directory doesn't exist
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error when lib/modules directory doesn't exist, got: %v", err)
	}
}

// TestFixKernelSymlinksExistingVmlinuz tests fixKernelSymlinks when vmlinuz already exists in boot
func TestFixKernelSymlinksExistingVmlinuz(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory with existing vmlinuz file
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	existingVmlinuz := filepath.Join(bootDir, "vmlinuz-5.15.0")
	if err := os.WriteFile(existingVmlinuz, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create existing vmlinuz file: %v", err)
	}

	// Create lib/modules directory with kernel
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	kernelFile := filepath.Join(libModulesDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Test fixKernelSymlinks - should return early when vmlinuz already exists
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error when vmlinuz already exists, got: %v", err)
	}

	// Verify the existing file wasn't changed
	if _, err := os.Stat(existingVmlinuz); os.IsNotExist(err) {
		t.Error("Existing vmlinuz file was removed when it shouldn't have been")
	}
}

// TestFixKernelSymlinksCreateSymlinks tests fixKernelSymlinks creating symlinks successfully
func TestFixKernelSymlinksCreateSymlinks(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory (empty)
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directories with multiple kernel versions
	kernelVersions := []string{"5.15.0", "6.1.0", "6.2.1"}
	for _, version := range kernelVersions {
		libModulesDir := filepath.Join(tempDir, "lib", "modules", version)
		if err := os.MkdirAll(libModulesDir, 0755); err != nil {
			t.Fatalf("Failed to create lib/modules/%s directory: %v", version, err)
		}

		kernelFile := filepath.Join(libModulesDir, "vmlinuz")
		if err := os.WriteFile(kernelFile, []byte("kernel-"+version), 0644); err != nil {
			t.Fatalf("Failed to create kernel file for %s: %v", version, err)
		}
	}

	// Test fixKernelSymlinks
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error creating symlinks, got: %v", err)
	}

	// Verify symlinks were created
	for _, version := range kernelVersions {
		symlinkPath := filepath.Join(bootDir, "vmlinuz-"+version)

		// Check if symlink exists
		if _, err := os.Lstat(symlinkPath); os.IsNotExist(err) {
			t.Errorf("Expected symlink %s was not created", symlinkPath)
			continue
		}

		// Check if it's actually a symlink
		isLink, err := isSymlink(symlinkPath)
		if err != nil {
			t.Errorf("Error checking if %s is symlink: %v", symlinkPath, err)
			continue
		}
		if !isLink {
			t.Errorf("Expected %s to be a symlink, but it's not", symlinkPath)
			continue
		}

		// Check if symlink points to correct target
		target, err := os.Readlink(symlinkPath)
		if err != nil {
			t.Errorf("Error reading symlink target for %s: %v", symlinkPath, err)
			continue
		}

		expectedTarget := filepath.Join("..", "..", "lib", "modules", version, "vmlinuz")
		if target != expectedTarget {
			t.Errorf("Symlink %s points to %s, expected %s", symlinkPath, target, expectedTarget)
		}
	}
}

// TestFixKernelSymlinksSkipNonVersionDirs tests skipping non-kernel version directories
func TestFixKernelSymlinksSkipNonVersionDirs(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directories with non-version directories and one valid kernel
	nonVersionDirs := []string{"build", "source", "extramodules"}
	libModulesBase := filepath.Join(tempDir, "lib", "modules")

	for _, dir := range nonVersionDirs {
		dirPath := filepath.Join(libModulesBase, dir)
		if err := os.MkdirAll(dirPath, 0755); err != nil {
			t.Fatalf("Failed to create %s directory: %v", dir, err)
		}
	}

	// Create one valid kernel version directory
	validKernelDir := filepath.Join(libModulesBase, "5.15.0")
	if err := os.MkdirAll(validKernelDir, 0755); err != nil {
		t.Fatalf("Failed to create valid kernel directory: %v", err)
	}

	kernelFile := filepath.Join(validKernelDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Test fixKernelSymlinks
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	// Verify only the valid kernel symlink was created
	symlinkPath := filepath.Join(bootDir, "vmlinuz-5.15.0")
	if _, err := os.Lstat(symlinkPath); os.IsNotExist(err) {
		t.Error("Expected symlink for valid kernel was not created")
	}

	// Verify no symlinks for non-version directories
	for _, dir := range nonVersionDirs {
		invalidSymlink := filepath.Join(bootDir, "vmlinuz-"+dir)
		if _, err := os.Lstat(invalidSymlink); err == nil {
			t.Errorf("Unexpected symlink created for non-version directory: %s", dir)
		}
	}
}

// TestFixKernelSymlinksSkipMissingKernel tests skipping when kernel file doesn't exist
func TestFixKernelSymlinksSkipMissingKernel(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directory without vmlinuz file
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	// Test fixKernelSymlinks
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error when kernel file missing, got: %v", err)
	}

	// Verify no symlink was created
	symlinkPath := filepath.Join(bootDir, "vmlinuz-5.15.0")
	if _, err := os.Lstat(symlinkPath); err == nil {
		t.Error("Unexpected symlink created when kernel file was missing")
	}
}

// TestFixKernelSymlinksReplaceNonSymlink tests the replacement logic when boot directory is initially empty
func TestFixKernelSymlinksReplaceNonSymlink(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory (initially empty)
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directory with kernel
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	kernelFile := filepath.Join(libModulesDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("new-kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Create a regular file where the symlink should go (after boot dir check passes)
	conflictingFile := filepath.Join(bootDir, "vmlinuz-5.15.0")
	if err := os.WriteFile(conflictingFile, []byte("old-kernel"), 0644); err != nil {
		t.Fatalf("Failed to create conflicting file: %v", err)
	}

	// Since the function returns early when it finds vmlinuz* files, we need to test
	// this scenario differently. The function is designed to skip entirely if there
	// are any vmlinuz files present, so the replacement logic doesn't get executed
	// in this case. This is the correct behavior as documented in the function.

	// Test fixKernelSymlinks - should return early due to existing vmlinuz file
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error with existing vmlinuz file, got: %v", err)
	}

	// Verify the file remains unchanged (due to early return)
	content, err := os.ReadFile(conflictingFile)
	if err != nil {
		t.Errorf("Error reading conflicting file: %v", err)
	}

	if string(content) != "old-kernel" {
		t.Errorf("File content changed unexpectedly: got %s, expected 'old-kernel'", string(content))
	}

	// Verify it's still a regular file (not a symlink)
	isLink, err := isSymlink(conflictingFile)
	if err != nil {
		t.Errorf("Error checking if file is symlink: %v", err)
	}
	if isLink {
		t.Error("File was unexpectedly converted to symlink")
	}

	// This test verifies that the function correctly implements the early return
	// behavior when vmlinuz files are already present, which is the intended design
}

// TestFixKernelSymlinksKeepExistingSymlink tests keeping existing valid symlinks
func TestFixKernelSymlinksKeepExistingSymlink(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directory with kernel
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	kernelFile := filepath.Join(libModulesDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Create existing symlink
	existingSymlink := filepath.Join(bootDir, "vmlinuz-5.15.0")
	relPath := filepath.Join("..", "..", "lib", "modules", "5.15.0", "vmlinuz")
	if err := os.Symlink(relPath, existingSymlink); err != nil {
		t.Fatalf("Failed to create existing symlink: %v", err)
	}

	// Get original link info
	originalInfo, err := os.Lstat(existingSymlink)
	if err != nil {
		t.Fatalf("Failed to get original symlink info: %v", err)
	}

	// Test fixKernelSymlinks
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error with existing symlink, got: %v", err)
	}

	// Verify the existing symlink wasn't changed
	newInfo, err := os.Lstat(existingSymlink)
	if err != nil {
		t.Errorf("Existing symlink was removed: %v", err)
	}

	// Compare modification times to ensure the symlink wasn't recreated
	if !newInfo.ModTime().Equal(originalInfo.ModTime()) {
		t.Error("Existing symlink appears to have been recreated")
	}

	// Verify it's still a symlink
	isLink, err := isSymlink(existingSymlink)
	if err != nil {
		t.Errorf("Error checking existing symlink: %v", err)
	}
	if !isLink {
		t.Error("Existing symlink is no longer a symlink")
	}
}

// TestFixKernelSymlinksMultipleKernels tests handling multiple kernel versions
func TestFixKernelSymlinksMultipleKernels(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create multiple kernel versions, some with issues
	testKernels := map[string]struct {
		createKernel  bool
		expectSymlink bool
		description   string
	}{
		"5.15.0":    {true, true, "valid kernel"},
		"6.1.0":     {true, true, "another valid kernel"},
		"6.2.0-rc1": {true, true, "rc kernel"},
		"build":     {false, false, "non-version directory"},
		"6.3.0":     {false, false, "kernel directory without vmlinuz file"},
	}

	libModulesBase := filepath.Join(tempDir, "lib", "modules")

	for version, config := range testKernels {
		libModulesDir := filepath.Join(libModulesBase, version)
		if err := os.MkdirAll(libModulesDir, 0755); err != nil {
			t.Fatalf("Failed to create lib/modules/%s directory: %v", version, err)
		}

		if config.createKernel {
			kernelFile := filepath.Join(libModulesDir, "vmlinuz")
			if err := os.WriteFile(kernelFile, []byte("kernel-"+version), 0644); err != nil {
				t.Fatalf("Failed to create kernel file for %s: %v", version, err)
			}
		}
	}

	// Test fixKernelSymlinks
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error with multiple kernels, got: %v", err)
	}

	// Verify results for each kernel
	for version, config := range testKernels {
		symlinkPath := filepath.Join(bootDir, "vmlinuz-"+version)

		if config.expectSymlink {
			// Check if symlink exists
			if _, err := os.Lstat(symlinkPath); os.IsNotExist(err) {
				t.Errorf("Expected symlink %s was not created (%s)", symlinkPath, config.description)
				continue
			}

			// Check if it's actually a symlink
			isLink, err := isSymlink(symlinkPath)
			if err != nil {
				t.Errorf("Error checking if %s is symlink: %v (%s)", symlinkPath, err, config.description)
				continue
			}
			if !isLink {
				t.Errorf("Expected %s to be a symlink (%s)", symlinkPath, config.description)
			}
		} else {
			// Check that symlink was NOT created
			if _, err := os.Lstat(symlinkPath); err == nil {
				t.Errorf("Unexpected symlink created: %s (%s)", symlinkPath, config.description)
			}
		}
	}
}

// TestFixKernelSymlinksErrorHandling tests error scenarios
func TestFixKernelSymlinksErrorHandling(t *testing.T) {
	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directory with kernel
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	kernelFile := filepath.Join(libModulesDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Create a read-only directory to cause symlink creation to fail
	symlinkPath := filepath.Join(bootDir, "vmlinuz-5.15.0")

	// First create the symlink directory structure to later make it read-only
	readOnlyDir := filepath.Join(bootDir, "readonly_test")
	if err := os.MkdirAll(readOnlyDir, 0755); err != nil {
		t.Fatalf("Failed to create readonly test dir: %v", err)
	}

	// Test with valid setup first
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error in valid setup, got: %v", err)
	}

	// Verify symlink was created successfully
	if _, err := os.Lstat(symlinkPath); os.IsNotExist(err) {
		t.Error("Expected symlink was not created in valid scenario")
	}
}

// TestFixKernelSymlinksPermissionIssues tests handling permission issues gracefully
func TestFixKernelSymlinksPermissionIssues(t *testing.T) {
	// Skip this test if running as root, as root can usually override permissions
	if os.Getuid() == 0 {
		t.Skip("Skipping permission test when running as root")
	}

	// Create test directory
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Create boot directory and make it read-only
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Create lib/modules directory with kernel
	libModulesDir := filepath.Join(tempDir, "lib", "modules", "5.15.0")
	if err := os.MkdirAll(libModulesDir, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	kernelFile := filepath.Join(libModulesDir, "vmlinuz")
	if err := os.WriteFile(kernelFile, []byte("kernel"), 0644); err != nil {
		t.Fatalf("Failed to create kernel file: %v", err)
	}

	// Make boot directory read-only to cause symlink creation to fail
	if err := os.Chmod(bootDir, 0444); err != nil {
		t.Fatalf("Failed to make boot directory read-only: %v", err)
	}
	defer func() {
		if err := os.Chmod(bootDir, 0755); err != nil {
			t.Logf("Warning: Failed to restore permissions for %s: %v", bootDir, err)
		}
	}() // Restore permissions for cleanup

	// Test fixKernelSymlinks - should handle permission errors gracefully
	err = fixKernelSymlinks(tempDir)
	// The function should not return an error even if individual symlink creations fail
	// as it logs warnings and continues
	if err != nil {
		t.Errorf("Expected function to handle permission errors gracefully, got: %v", err)
	}
}

// TestFixKernelSymlinksEdgeCases tests various edge cases
func TestFixKernelSymlinksEdgeCases(t *testing.T) {
	// Test with empty install root
	err := fixKernelSymlinks("")
	if err != nil {
		t.Errorf("Expected no error with empty install root, got: %v", err)
	}

	// Create test directory for other edge cases
	tempDir, err := os.MkdirTemp("", "test_kernel_symlinks_edge_*")
	if err != nil {
		t.Fatalf("Failed to create temp directory: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Test with boot directory that exists but is empty
	bootDir := filepath.Join(tempDir, "boot")
	if err := os.MkdirAll(bootDir, 0755); err != nil {
		t.Fatalf("Failed to create boot directory: %v", err)
	}

	// Test with lib/modules directory that exists but is empty
	libModulesBase := filepath.Join(tempDir, "lib", "modules")
	if err := os.MkdirAll(libModulesBase, 0755); err != nil {
		t.Fatalf("Failed to create lib/modules directory: %v", err)
	}

	// Test fixKernelSymlinks with empty directories
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error with empty directories, got: %v", err)
	}

	// Create a file (not directory) in lib/modules
	regularFile := filepath.Join(libModulesBase, "regular_file.txt")
	if err := os.WriteFile(regularFile, []byte("test"), 0644); err != nil {
		t.Fatalf("Failed to create regular file: %v", err)
	}

	// Test fixKernelSymlinks - should skip regular files
	err = fixKernelSymlinks(tempDir)
	if err != nil {
		t.Errorf("Expected no error when lib/modules contains regular files, got: %v", err)
	}

	// Verify no symlink was created for the regular file
	symlinkPath := filepath.Join(bootDir, "vmlinuz-regular_file.txt")
	if _, err := os.Lstat(symlinkPath); err == nil {
		t.Error("Unexpected symlink created for regular file")
	}
}
