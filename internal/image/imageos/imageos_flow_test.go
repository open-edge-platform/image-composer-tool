package imageos

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

func TestInstallRootfsRpmHappyPath(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `rpm --root`, Output: "", Error: nil},
		{Pattern: `rpm -qa`, Output: "pkg-a\npkg-b", Error: nil},
		{Pattern: `.*`, Output: "", Error: nil},
	})

	installRoot := t.TempDir()
	template := createTestImageTemplate()
	template.Target.OS = "redhat-compatible-distro"
	template.Target.ImageType = "raw"
	template.SystemConfig.Network.Backend = "netplan"
	template.FullPkgListBom = nil

	mockChroot := &MockChrootEnv{
		chrootImageBuildDir: installRoot,
		pkgType:             "rpm",
		chrootPath:          "/chroot/install",
		chrootRoot:          t.TempDir(),
	}

	imageOs := &ImageOs{
		installRoot: installRoot,
		chrootEnv:   mockChroot,
		template:    template,
	}

	gotRoot, versionInfo, err := imageOs.InstallRootfs()
	if err != nil {
		t.Fatalf("InstallRootfs() err = %v", err)
	}
	if gotRoot != installRoot {
		t.Errorf("InstallRootfs() root = %q, want %q", gotRoot, installRoot)
	}
	if versionInfo == "" {
		t.Error("InstallRootfs() expected non-empty version info from mock chroot release")
	}
}

func TestAddImageConfigs(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	installRoot := t.TempDir()
	template := &config.ImageTemplate{
		SystemConfig: config.SystemConfig{
			Configurations: []config.ConfigurationInfo{
				{Cmd: "echo configured"},
			},
		},
	}

	t.Run("no custom configs", func(t *testing.T) {
		empty := &config.ImageTemplate{}
		if err := addImageConfigs(installRoot, empty); err != nil {
			t.Fatalf("addImageConfigs empty: %v", err)
		}
	})

	t.Run("executes chroot command", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `chroot .*/bin/bash -c`, Output: "", Error: nil},
		})
		if err := addImageConfigs(installRoot, template); err != nil {
			t.Fatalf("addImageConfigs() err = %v", err)
		}
	})

	// A command can print secrets, so a successful one's output stays out of the
	// default INFO log.
	t.Run("successful output is logged at DEBUG only", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `chroot .*/bin/bash -c`, Output: "token=s3cret", Error: nil},
		})
		core, logs := observer.New(zap.DebugLevel)
		orig := log
		log = zap.New(core).Sugar()
		t.Cleanup(func() { log = orig })

		if err := addImageConfigs(installRoot, template); err != nil {
			t.Fatalf("addImageConfigs() err = %v", err)
		}
		logged := logs.FilterMessageSnippet("s3cret").All()
		if len(logged) == 0 {
			t.Fatal("command output was not logged at all")
		}
		for _, e := range logged {
			if e.Level != zap.DebugLevel {
				t.Errorf("command output logged at %s, want DEBUG: %q", e.Level, e.Message)
			}
		}
	})

	t.Run("command failure", func(t *testing.T) {
		shell.Default = shell.NewMockExecutor([]shell.MockCommand{
			{Pattern: `chroot`, Output: "", Error: os.ErrInvalid},
		})
		err := addImageConfigs(installRoot, template)
		if err == nil {
			t.Fatal("addImageConfigs() expected error")
		}
		if !strings.Contains(err.Error(), "echo configured") {
			t.Errorf("addImageConfigs() err = %v, want command in message", err)
		}
	})
}

// The default stage runs the commands that carry no stage, in order, and leaves the
// post-bootloader ones for postBootloaderImageConfig, which runs only those. A command with an unknown
// stage is an error, never silently skipped.
func TestConfigurationStages(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	cmds := []config.ConfigurationInfo{
		{Cmd: "echo first"},
		{Cmd: "echo late", Stage: config.ConfigurationStagePostBootloader},
		{Cmd: "echo second", Stage: config.ConfigurationStageDefault},
	}
	template := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: cmds}}
	ran := func(rec *recordingExecutor) string { return strings.Join(rec.cmds, "\n") }

	t.Run("default stage skips post-bootloader commands, keeps order", func(t *testing.T) {
		rec := &recordingExecutor{}
		shell.Default = rec
		if err := addImageConfigs(t.TempDir(), template); err != nil {
			t.Fatalf("addImageConfigs() err = %v", err)
		}
		got := ran(rec)
		if strings.Contains(got, "late") {
			t.Errorf("post-bootloader command ran in the default stage:\n%s", got)
		}
		if len(rec.cmds) != 2 || !strings.Contains(rec.cmds[0], "first") || !strings.Contains(rec.cmds[1], "second") {
			t.Errorf("default stage ran %v, want [first second] in order", rec.cmds)
		}
	})

	t.Run("post-bootloader stage runs only the post-bootloader commands", func(t *testing.T) {
		rec := &recordingExecutor{}
		shell.Default = rec
		if err := postBootloaderImageConfig(t.TempDir(), template); err != nil {
			t.Fatalf("postBootloaderImageConfig() err = %v", err)
		}
		if len(rec.cmds) != 1 || !strings.Contains(rec.cmds[0], "late") {
			t.Errorf("post-bootloader stage ran %v, want only the late command", rec.cmds)
		}
	})

	t.Run("no post-bootloader commands is a no-op", func(t *testing.T) {
		rec := &recordingExecutor{}
		shell.Default = rec
		plain := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: []config.ConfigurationInfo{{Cmd: "echo x"}}}}
		if err := postBootloaderImageConfig(t.TempDir(), plain); err != nil {
			t.Fatalf("postBootloaderImageConfig() err = %v", err)
		}
		if len(rec.cmds) != 0 {
			t.Errorf("ran %v, want nothing", rec.cmds)
		}
	})

	t.Run("unknown stage is an error", func(t *testing.T) {
		rec := &recordingExecutor{}
		shell.Default = rec
		bad := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: []config.ConfigurationInfo{{Cmd: "echo x", Stage: "post-boot"}}}}
		for name, run := range map[string]func() error{
			"default":         func() error { return addImageConfigs(t.TempDir(), bad) },
			"post-bootloader": func() error { return postBootloaderImageConfig(t.TempDir(), bad) },
		} {
			err := run()
			if err == nil || !strings.Contains(err.Error(), "unknown configurations stage") {
				t.Errorf("%s stage: err = %v, want an unknown-stage error", name, err)
			}
		}
		if len(rec.cmds) != 0 {
			t.Errorf("a command with an unknown stage ran: %v", rec.cmds)
		}
	})
}

// recordingExecutor captures the exact command string handed to ExecCmd,
// bypassing shell.MockExecutor's pattern matching so a test can assert the
// literal built command rather than just that some pattern matched it.
// TestConfigurationErrorNamesCommand checks a failed command's error carries
// its name, when it has one, and the command itself.
func TestConfigurationErrorNamesCommand(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })
	shell.Default = &recordingExecutor{onCmd: func(string) error { return fmt.Errorf("exit status 1") }}

	cases := []struct {
		info config.ConfigurationInfo
		want []string
	}{
		{config.ConfigurationInfo{Name: "ROS 2 setup", Cmd: "false"}, []string{`configuration "ROS 2 setup"`, "false"}},
		{config.ConfigurationInfo{Cmd: "false"}, []string{"custom configuration cmd false"}},
	}
	for _, tc := range cases {
		template := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: []config.ConfigurationInfo{tc.info}}}
		err := addImageConfigs(t.TempDir(), template)
		if err == nil {
			t.Fatalf("addImageConfigs(%+v) succeeded, want the command's failure", tc.info)
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("error %q lacks %q", err, w)
			}
		}
	}
}

type recordingExecutor struct {
	cmds []string
	// onCmd, when set, is called with each command before it is recorded and may fail it.
	onCmd func(cmdStr string) error
}

func (r *recordingExecutor) ExecCmd(cmdStr string, _ bool, _ string, _ []string) (string, error) {
	if r.onCmd != nil {
		if err := r.onCmd(cmdStr); err != nil {
			return "", err
		}
	}
	r.cmds = append(r.cmds, cmdStr)
	return "", nil
}

func (r *recordingExecutor) ExecCmdSilent(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return r.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func (r *recordingExecutor) ExecCmdWithStream(cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return r.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func (r *recordingExecutor) ExecCmdWithInput(_ string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return r.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

func (r *recordingExecutor) ExecCmdSilentWithInput(_ string, cmdStr string, sudo bool, chrootPath string, envVal []string) (string, error) {
	return r.ExecCmd(cmdStr, sudo, chrootPath, envVal)
}

// TestAddImageConfigs_PreservesMultilineScriptWithMetacharacters is a
// regression test for using strconv.Quote instead of shell.QuoteArg to embed
// configInfo.Cmd: strconv.Quote both lets bash prematurely expand
// $(...)/backticks/$var while parsing the outer chroot command, and does not
// survive the script's real newlines round-tripping through the allowlist
// verifier. TestAddImageConfigs's broad `chroot .*/bin/bash -c` mock pattern
// would still pass even if this reverted to strconv.Quote, so this asserts
// the exact opaque argument built instead.
func TestAddImageConfigs_PreservesMultilineScriptWithMetacharacters(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	rec := &recordingExecutor{}
	shell.Default = rec

	installRoot := "/wd/mnt/root"
	script := "set -e\nif [ -z \"$(cmd)\" ]; then\n  echo `oops`\nfi"
	template := &config.ImageTemplate{
		SystemConfig: config.SystemConfig{
			Configurations: []config.ConfigurationInfo{{Cmd: script}},
		},
	}

	if err := addImageConfigs(installRoot, template); err != nil {
		t.Fatalf("addImageConfigs() err = %v", err)
	}

	if len(rec.cmds) != 1 {
		t.Fatalf("expected 1 chroot command, got %d: %v", len(rec.cmds), rec.cmds)
	}
	want := fmt.Sprintf("chroot %s /bin/bash -c %s", shell.QuoteArg(installRoot), shell.QuoteArg(script))
	if rec.cmds[0] != want {
		t.Errorf("chroot command = %q, want exact opaque argument %q", rec.cmds[0], want)
	}
}

func TestUpdateRootfsConfigMinimal(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `.*`, Output: "", Error: nil},
	})

	installRoot := t.TempDir()
	template := createTestImageTemplate()
	template.SystemConfig.HostName = "test-host"
	template.SystemConfig.Network.Backend = "netplan"

	if err := updateRootfsConfig(installRoot, template); err != nil {
		t.Fatalf("updateRootfsConfig() err = %v", err)
	}
}

func TestInstalledPackageNamesAsSBOMMetadataDirect(t *testing.T) {
	t.Parallel()

	imageOs := &ImageOs{}
	got := imageOs.installedPackageNamesAsSBOMMetadata(
		[]string{"", "curl:amd64", "vim"},
		"deb",
	)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Name != "curl" || got[0].Type != "deb" {
		t.Errorf("first pkg = %+v", got[0])
	}
	if got[1].Name != "vim" {
		t.Errorf("second pkg name = %q", got[1].Name)
	}
}

func TestInstallImagePkgsDebSpecialPackages(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `apt-get update`, Output: "", Error: nil},
		{Pattern: `apt-get install`, Output: "EFI Boot variable not set", Error: fmt.Errorf("apt failed")},
		{Pattern: `dpkg-divert`, Output: "", Error: fmt.Errorf("divert unavailable")},
		{Pattern: `.*`, Output: "", Error: nil},
	})

	testDir := t.TempDir()
	installRoot := filepath.Join(testDir, "install-root")
	if err := os.MkdirAll(filepath.Join(installRoot, "etc", "apt", "sources.list.d"), 0755); err != nil {
		t.Fatalf("mkdir apt: %v", err)
	}
	apparmorParser := filepath.Join(installRoot, "usr", "sbin", "apparmor_parser")
	if err := os.MkdirAll(filepath.Dir(apparmorParser), 0755); err != nil {
		t.Fatalf("mkdir sbin: %v", err)
	}
	// The real uname is in place, so a failed dpkg-divert leaves the image intact.
	if err := os.MkdirAll(filepath.Join(installRoot, "usr", "bin"), 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(installRoot, "usr", "bin", "uname"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write uname: %v", err)
	}
	if err := os.WriteFile(apparmorParser, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write apparmor_parser: %v", err)
	}

	configDir := filepath.Join(testDir, "config", "chrootenvconfigs")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	localListPath := filepath.Join(configDir, "local.list")
	if err := os.WriteFile(localListPath, []byte("deb file:///repo bookworm main\n"), 0644); err != nil {
		t.Fatalf("write local.list: %v", err)
	}

	template := createTestImageTemplate()
	template.Target.OS = "ubuntu"
	template.SystemConfig.Packages = []string{"apparmor", "curl"}
	template.BootloaderPkgList = []string{"systemd-boot"}

	mockChroot := &cleanupCountMockChrootEnv{
		MockChrootEnv: MockChrootEnv{
			pkgType:    "deb",
			chrootPath: installRoot,
		},
		targetConfigDir: filepath.Join(testDir, "config"),
		cacheDir:        filepath.Join(testDir, "cache"),
	}

	imageOs := &ImageOs{
		installRoot: installRoot,
		chrootEnv:   mockChroot,
		template:    template,
	}

	if err := imageOs.installImagePkgs(installRoot, template); err != nil {
		t.Fatalf("installImagePkgs: %v", err)
	}
	if mockChroot.umountCalls != 1 {
		t.Fatalf("umount calls = %d, want 1", mockChroot.umountCalls)
	}
}

func TestUpdateInitramfsEMT(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `dracut`, Output: "", Error: nil},
	})

	template := createTestImageTemplate()
	template.Target.OS = "edge-microvisor-toolkit"

	if err := updateInitramfs(t.TempDir(), "6.8.0", template); err != nil {
		t.Fatalf("updateInitramfs EMT: %v", err)
	}
}

func TestWireFDEBootMissingCmdline(t *testing.T) {
	setWireFDEBootTestShell(t, "uuid-1")

	template := fdeTestTemplateManual()
	err := wireFDEBoot(t.TempDir(), map[string]string{"rootfs": "/dev/mapper/rootfs"}, template)
	if err == nil || !strings.Contains(err.Error(), "failed to read cmdline") {
		t.Fatalf("wireFDEBoot err = %v", err)
	}
}

func TestGetImageVersionInfoFromChrootRelease(t *testing.T) {
	mockChroot := &MockChrootEnv{}
	imageOs := &ImageOs{
		installRoot: t.TempDir(),
		chrootEnv:   mockChroot,
		template:    createTestImageTemplate(),
	}

	version, err := imageOs.getImageVersionInfo(imageOs.installRoot, imageOs.template)
	if err != nil {
		t.Fatalf("getImageVersionInfo: %v", err)
	}
	if version != "1.0" {
		t.Errorf("version = %q, want 1.0", version)
	}
}

func TestCloseLuksError(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `cryptsetup close`, Output: "", Error: fmt.Errorf("close failed")},
	})

	if err := closeLuks("missing"); err == nil {
		t.Fatal("expected closeLuks error")
	}
}

func TestUpdateInitramfsDracutFailure(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `dracut`, Output: "dracut failed", Error: fmt.Errorf("dracut error")},
	})

	template := createTestImageTemplate()
	err := updateInitramfs(t.TempDir(), "6.8.0", template)
	if err == nil {
		t.Fatal("expected dracut failure")
	}
	if !strings.Contains(err.Error(), "failed to update initramfs") {
		t.Errorf("err = %v", err)
	}
}

func TestGetUkifyStubPathUnsupportedArch(t *testing.T) {
	t.Parallel()

	if _, err := getUkifyStubPath("riscv64"); err == nil {
		t.Fatal("expected unsupported architecture error")
	}
}

func TestGetUkifyStubPathCandidates(t *testing.T) {
	t.Parallel()

	candidates, err := getUkifyStubPathCandidates("x86_64")
	if err != nil {
		t.Fatalf("getUkifyStubPathCandidates: %v", err)
	}
	if len(candidates) != 2 || !strings.HasSuffix(candidates[1], ".signed") {
		t.Errorf("candidates = %v", candidates)
	}
}

func TestUpdateInitramfsFDE(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `dracut`, Output: "", Error: nil},
	})

	template := createTestImageTemplate()
	template.SystemConfig.FDE = config.FDEConfig{Enabled: true}

	if err := updateInitramfs(t.TempDir(), "6.8.0", template); err != nil {
		t.Fatalf("updateInitramfs FDE: %v", err)
	}
}

func TestUpdateInitramfsImmutabilityAndAutoUnlock(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `dracut`, Output: "", Error: nil},
	})

	template := createTestImageTemplate()
	template.SystemConfig.Immutability.Enabled = true
	template.SystemConfig.FDE = config.FDEConfig{Enabled: true, Unlock: "auto"}

	if err := updateInitramfs(t.TempDir(), "6.8.0", template); err != nil {
		t.Fatalf("updateInitramfs immutability: %v", err)
	}
}

func TestInstallImagePkgsUnsupportedType(t *testing.T) {
	imageOs := &ImageOs{
		installRoot: t.TempDir(),
		chrootEnv:   &MockChrootEnv{pkgType: "apk"},
		template:    createTestImageTemplate(),
	}
	if err := imageOs.installImagePkgs(imageOs.installRoot, imageOs.template); err == nil {
		t.Fatal("expected unsupported package type error")
	}
}

func TestIsNonMountablePartitionSwap(t *testing.T) {
	t.Parallel()

	part := config.PartitionInfo{MountPoint: "", FsType: "linux-swap"}
	if !isNonMountablePartition(part) {
		t.Error("swap partition should be non-mountable")
	}
}

func TestInstallInitrdRpmHappyPath(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `rpm --root`, Output: "", Error: nil},
		{Pattern: `.*`, Output: "", Error: nil},
	})

	installRoot := t.TempDir()
	template := createTestImageTemplate()
	template.Target.OS = "redhat-compatible-distro"
	template.SystemConfig.Network.Backend = "netplan"

	mockChroot := &MockChrootEnv{
		chrootImageBuildDir: installRoot,
		pkgType:             "rpm",
		chrootPath:          "/chroot/install",
		chrootRoot:          t.TempDir(),
	}

	imageOs := &ImageOs{
		installRoot: installRoot,
		chrootEnv:   mockChroot,
		template:    template,
	}

	gotRoot, versionInfo, err := imageOs.InstallInitrd()
	if err != nil {
		t.Fatalf("InstallInitrd() err = %v", err)
	}
	if gotRoot != installRoot {
		t.Errorf("InstallInitrd() root = %q, want %q", gotRoot, installRoot)
	}
	if versionInfo == "" {
		t.Error("InstallInitrd() expected version info")
	}
}

func TestCopyBootloader(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	installRoot := t.TempDir()
	src := filepath.Join(installRoot, "src.efi")
	dst := filepath.Join(installRoot, "dst.efi")
	if err := os.WriteFile(src, []byte("efi"), 0644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `cp `, Output: "", Error: nil},
	})

	if err := copyBootloader(installRoot, src, dst); err != nil {
		t.Fatalf("copyBootloader: %v", err)
	}
}

func TestBuildImageUKISkipsNonSystemdBoot(t *testing.T) {
	template := createTestImageTemplate()
	template.SystemConfig.Bootloader = config.Bootloader{Provider: "grub"}
	if err := buildImageUKI(t.TempDir(), template); err != nil {
		t.Fatalf("buildImageUKI skip: %v", err)
	}
}

func TestPrepareInitramfsBinariesForDebInstall(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	installRoot := t.TempDir()
	binDir := filepath.Join(installRoot, "usr", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	binaryPath := filepath.Join(binDir, "dracut")
	if err := os.WriteFile(binaryPath, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write binary: %v", err)
	}

	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `dpkg-divert`, Output: "", Error: fmt.Errorf("divert unavailable")},
		{Pattern: `chmod`, Output: "", Error: nil},
	})

	backups, diverted := prepareInitramfsBinariesForDebInstall(
		installRoot,
		[]string{"/usr/bin/dracut"},
	)
	if len(diverted) != 0 {
		t.Errorf("diverted = %v", diverted)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v", backups)
	}
	restoreInitramfsBinariesAfterDebInstall(installRoot, backups, diverted)
}

// A rootfs or initrd build installs no bootloader, so a post-bootloader command is rejected there.
func TestCheckNoPostBootloaderStage(t *testing.T) {
	post := []config.ConfigurationInfo{{Cmd: "echo late", Stage: config.ConfigurationStagePostBootloader}}
	plain := []config.ConfigurationInfo{{Cmd: "echo early"}}
	tests := []struct {
		name    string
		cmds    []config.ConfigurationInfo
		wantErr bool
	}{
		{"post-bootloader command", post, true},
		{"default-stage commands only", plain, false},
		{"no commands", nil, false},
	}
	for _, tt := range tests {
		for _, kind := range []string{"rootfs", "initrd"} {
			t.Run(kind+" "+tt.name, func(t *testing.T) {
				template := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: tt.cmds}}
				err := checkNoPostBootloaderStage(template, kind)
				if (err != nil) != tt.wantErr {
					t.Fatalf("checkNoPostBootloaderStage() err = %v, wantErr %v", err, tt.wantErr)
				}
				if err != nil && !strings.Contains(err.Error(), kind) {
					t.Errorf("error %q does not name the %s build", err, kind)
				}
			})
		}
	}
}

// recordingImageBoot stands in for the bootloader installation and records when it runs.
type recordingImageBoot struct {
	steps *[]string
	err   error
}

func (b *recordingImageBoot) InstallImageBoot(string, map[string]string, *config.ImageTemplate, string) error {
	*b.steps = append(*b.steps, "bootloader")
	return b.err
}

// TestInstallBootAndSBOM_Order guards the stage's contract in the real flow: the bootloader is
// installed first, then the post-bootloader commands run without the deployment-site proxy, then
// the proxy is written, then the SBOM is generated. A late command that fails stops the flow
// before the proxy and the SBOM.
func TestInstallBootAndSBOM_Order(t *testing.T) {
	originalExecutor := shell.Default
	t.Cleanup(func() { shell.Default = originalExecutor })

	setup := func(t *testing.T, lateCmd string, bootErr error) (*ImageOs, *[]string, func() bool) {
		t.Helper()
		installRoot := t.TempDir()
		proxyWritten := func() bool {
			_, err := os.Stat(filepath.Join(installRoot, "etc", "environment"))
			return err == nil
		}
		var steps []string
		shell.Default = &recordingExecutor{onCmd: func(cmdStr string) error {
			switch {
			case strings.Contains(cmdStr, "late-command"):
				steps = append(steps, fmt.Sprintf("post-bootloader command (proxy written: %v)", proxyWritten()))
				if lateCmd != "" {
					return fmt.Errorf("%s", lateCmd)
				}
			case strings.Contains(cmdStr, "rpm -qa"):
				steps = append(steps, fmt.Sprintf("sbom (proxy written: %v)", proxyWritten()))
			}
			return nil
		}}

		template := createTestImageTemplate()
		template.Target.OS = "redhat-compatible-distro"
		template.Target.ImageType = "raw"
		template.FullPkgListBom = nil
		template.SystemConfig.Proxy = config.ProxyConfig{HTTPProxy: "http://proxy.example.com:3128"}
		template.SystemConfig.Configurations = []config.ConfigurationInfo{
			{Cmd: "echo default"},
			{Cmd: "echo late-command", Stage: config.ConfigurationStagePostBootloader},
		}
		imageOs := &ImageOs{
			installRoot: installRoot,
			template:    template,
			chrootEnv:   &MockChrootEnv{chrootImageBuildDir: installRoot, pkgType: "rpm", chrootPath: "/chroot/install", chrootRoot: t.TempDir()},
			imageBoot:   &recordingImageBoot{steps: &steps, err: bootErr},
		}
		return imageOs, &steps, proxyWritten
	}

	t.Run("bootloader, post-bootloader commands, proxy, SBOM", func(t *testing.T) {
		imageOs, steps, proxyWritten := setup(t, "", nil)
		if _, err := imageOs.installBootAndSBOM(map[string]string{}, "rpm"); err != nil {
			t.Fatalf("installBootAndSBOM() err = %v", err)
		}
		want := []string{"bootloader", "post-bootloader command (proxy written: false)", "sbom (proxy written: true)"}
		if strings.Join(*steps, "\n") != strings.Join(want, "\n") {
			t.Errorf("steps = %q, want %q", *steps, want)
		}
		if !proxyWritten() {
			t.Error("the deployment-site proxy was not written")
		}
	})

	t.Run("a failing post-bootloader command stops before the proxy and the SBOM", func(t *testing.T) {
		imageOs, steps, proxyWritten := setup(t, "install failed", nil)
		_, err := imageOs.installBootAndSBOM(map[string]string{}, "rpm")
		if err == nil || !strings.Contains(err.Error(), "install failed") {
			t.Fatalf("installBootAndSBOM() err = %v, want the command failure", err)
		}
		want := []string{"bootloader", "post-bootloader command (proxy written: false)"}
		if strings.Join(*steps, "\n") != strings.Join(want, "\n") {
			t.Errorf("steps = %q, want %q", *steps, want)
		}
		if proxyWritten() {
			t.Error("the proxy was written although a post-bootloader command failed")
		}
	})

	t.Run("a bootloader failure runs no post-bootloader command", func(t *testing.T) {
		imageOs, steps, _ := setup(t, "", fmt.Errorf("grub failed"))
		if _, err := imageOs.installBootAndSBOM(map[string]string{}, "rpm"); err == nil {
			t.Fatal("installBootAndSBOM() err = nil, want the bootloader failure")
		}
		if len(*steps) != 1 || (*steps)[0] != "bootloader" {
			t.Errorf("steps = %q, want only the bootloader", *steps)
		}
	})
}
