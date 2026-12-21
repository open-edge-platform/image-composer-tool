package overlay

import (
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

func overlayConfigTemplate(cmds ...string) *config.ImageTemplate {
	cfgs := make([]config.ConfigurationInfo, 0, len(cmds))
	for _, c := range cmds {
		cfgs = append(cfgs, config.ConfigurationInfo{Cmd: c})
	}
	return &config.ImageTemplate{
		SystemConfig: config.SystemConfig{Configurations: cfgs},
	}
}

func TestRunOverlayConfigurations_NoConfigsIsNoOp(t *testing.T) {
	// No configurations: must return nil WITHOUT touching the mount seams, so a
	// build that does not use the feature never pays the mount/unmount cost. A
	// panic in the (unset here) real mountSysfs would fail this test.
	if err := RunOverlayConfigurations(overlayConfigTemplate(), "/wd/mnt/root"); err != nil {
		t.Fatalf("expected no-op for empty configurations, got %v", err)
	}
}

func TestRunOverlayConfigurations_Validation(t *testing.T) {
	if err := RunOverlayConfigurations(nil, "/wd/mnt/root"); err == nil {
		t.Error("expected error for nil template")
	}
	if err := RunOverlayConfigurations(overlayConfigTemplate("echo hi"), "   "); err == nil {
		t.Error("expected error for empty root mount")
	}
}

func TestRunOverlayConfigurations_RunsCommandsInChroot(t *testing.T) {
	origMount, origUmount := mountSysfs, umountSysfs
	origExec := configExecFn
	defer func() {
		mountSysfs, umountSysfs = origMount, origUmount
		configExecFn = origExec
	}()

	var mounted, umounted int
	mountSysfs = func(string) error { mounted++; return nil }
	umountSysfs = func(string) error { umounted++; return nil }

	var gotCmds []string
	configExecFn = func(cmdStr string, _ bool, _ string, _ []string) (string, error) {
		gotCmds = append(gotCmds, cmdStr)
		return "", nil
	}

	tmpl := overlayConfigTemplate("wget https://x/y.deb", "dpkg -i y.deb || true")
	if err := RunOverlayConfigurations(tmpl, "/wd/mnt/root"); err != nil {
		t.Fatalf("RunOverlayConfigurations: %v", err)
	}

	if mounted != 1 || umounted != 1 {
		t.Errorf("sysfs mount/unmount = %d/%d, want 1/1", mounted, umounted)
	}
	if len(gotCmds) != 2 {
		t.Fatalf("expected 2 chroot commands, got %d: %v", len(gotCmds), gotCmds)
	}
	// Each command must be wrapped as `chroot <root> /bin/bash -c "<cmd>"` with the
	// root single-quoted, so the whole user command reaches bash opaquely (shell
	// operators like `||` survive) and a metacharacter-bearing root stays one arg.
	for i, want := range []string{"wget https://x/y.deb", "dpkg -i y.deb || true"} {
		if !strings.HasPrefix(gotCmds[i], "chroot '/wd/mnt/root' /bin/bash -c ") {
			t.Errorf("cmd %d not chroot-wrapped: %q", i, gotCmds[i])
		}
		if !strings.Contains(gotCmds[i], want) {
			t.Errorf("cmd %d = %q, want it to carry %q", i, gotCmds[i], want)
		}
	}
}

// TestRunOverlayConfigurations_PreservesMultilineScript is a regression test
// for using strconv.Quote (Go string-literal escaping) instead of
// shell.QuoteArg (POSIX single-quote wrapping) to embed configInfo.Cmd: the
// former both lets bash prematurely expand $(...)/backticks/$var inside the
// script while parsing the outer command, and does not survive the script's
// real newlines round-tripping through the allowlist verifier. A multi-line
// script must reach the chroot command with its newlines intact.
func TestRunOverlayConfigurations_PreservesMultilineScript(t *testing.T) {
	origMount, origUmount := mountSysfs, umountSysfs
	origExec := configExecFn
	defer func() {
		mountSysfs, umountSysfs = origMount, origUmount
		configExecFn = origExec
	}()

	mountSysfs = func(string) error { return nil }
	umountSysfs = func(string) error { return nil }

	var gotCmds []string
	configExecFn = func(cmdStr string, _ bool, _ string, _ []string) (string, error) {
		gotCmds = append(gotCmds, cmdStr)
		return "", nil
	}

	// configInfo.Cmd is TrimSpace'd before quoting, so assert against the
	// trimmed shape rather than any leading/trailing whitespace.
	script := "set -e\nif [ -z \"$X\" ]; then\n  echo empty\nfi"
	tmpl := overlayConfigTemplate(script + "\n")
	if err := RunOverlayConfigurations(tmpl, "/wd/mnt/root"); err != nil {
		t.Fatalf("RunOverlayConfigurations: %v", err)
	}

	if len(gotCmds) != 1 {
		t.Fatalf("expected 1 chroot command, got %d: %v", len(gotCmds), gotCmds)
	}
	if !strings.Contains(gotCmds[0], script) {
		t.Errorf("chroot command did not carry the script with newlines intact:\ngot:    %q\nwanted to contain: %q", gotCmds[0], script)
	}
}

func TestRunOverlayConfigurations_UnmountsOnCommandFailure(t *testing.T) {
	origMount, origUmount := mountSysfs, umountSysfs
	origExec := configExecFn
	defer func() {
		mountSysfs, umountSysfs = origMount, origUmount
		configExecFn = origExec
	}()

	mountSysfs = func(string) error { return nil }
	var umounted int
	umountSysfs = func(string) error { umounted++; return nil }
	configExecFn = func(string, bool, string, []string) (string, error) {
		return "boom", errCommandFailedForTest
	}

	err := RunOverlayConfigurations(overlayConfigTemplate("false"), "/wd/mnt/root")
	if err == nil {
		t.Fatal("expected command failure to propagate")
	}
	// The pseudo-filesystems must be unmounted even when a command fails.
	if umounted != 1 {
		t.Errorf("expected sysfs unmount on failure, got %d", umounted)
	}
}

func TestRunOverlayConfigurations_ErrorNamesCommand(t *testing.T) {
	origMount, origUmount := mountSysfs, umountSysfs
	origExec := configExecFn
	defer func() {
		mountSysfs, umountSysfs = origMount, origUmount
		configExecFn = origExec
	}()
	mountSysfs = func(string) error { return nil }
	umountSysfs = func(string) error { return nil }
	configExecFn = func(string, bool, string, []string) (string, error) { return "", errCommandFailedForTest }

	tmpl := overlayConfigTemplate("false")
	tmpl.SystemConfig.Configurations[0].Name = "ROS 2 setup"
	err := RunOverlayConfigurations(tmpl, "/wd/mnt/root")
	if err == nil || !strings.Contains(err.Error(), `configuration "ROS 2 setup"`) || !strings.Contains(err.Error(), `"false"`) {
		t.Errorf("error = %v, want the command's name and the command", err)
	}
}

var errCommandFailedForTest = &configTestError{"command failed"}

type configTestError struct{ msg string }

func (e *configTestError) Error() string { return e.msg }

// TestRunOverlayConfigurations_StagesRunSeparately checks the default pass skips
// stage: post-bootloader commands, the post-bootloader pass runs only those, and
// each pass keeps template order.
func TestRunOverlayConfigurations_StagesRunSeparately(t *testing.T) {
	origMount, origUmount := mountSysfs, umountSysfs
	origExec := configExecFn
	defer func() {
		mountSysfs, umountSysfs = origMount, origUmount
		configExecFn = origExec
	}()
	mountSysfs = func(string) error { return nil }
	umountSysfs = func(string) error { return nil }

	var gotCmds []string
	configExecFn = func(cmdStr string, _ bool, _ string, _ []string) (string, error) {
		gotCmds = append(gotCmds, cmdStr)
		return "", nil
	}

	tmpl := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: []config.ConfigurationInfo{
		{Cmd: "default-1"},
		{Cmd: "post-1", Stage: config.ConfigurationStagePostBootloader},
		{Cmd: "default-2"},
		{Cmd: "post-2", Stage: config.ConfigurationStagePostBootloader},
	}}}

	run := func(fn func(*config.ImageTemplate, string) error) []string {
		gotCmds = nil
		if err := fn(tmpl, "/wd/mnt/root"); err != nil {
			t.Fatalf("run: %v", err)
		}
		return gotCmds
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("ran %d commands %v, want %v", len(got), got, want)
		}
		for i := range want {
			if !strings.Contains(got[i], want[i]) {
				t.Errorf("command %d = %q, want it to carry %q", i, got[i], want[i])
			}
		}
	}
	check(run(RunOverlayConfigurations), "default-1", "default-2")
	check(run(RunOverlayPostBootloaderConfigurations), "post-1", "post-2")
}

func TestRunOverlayConfigurations_PostBootloaderNoCommandsIsNoOp(t *testing.T) {
	// Only default-stage commands: the post-bootloader pass must not mount anything.
	if err := RunOverlayPostBootloaderConfigurations(overlayConfigTemplate("echo hi"), "/wd/mnt/root"); err != nil {
		t.Fatalf("expected a no-op, got %v", err)
	}
}

func TestRunOverlayConfigurations_UnknownStageFails(t *testing.T) {
	tmpl := &config.ImageTemplate{SystemConfig: config.SystemConfig{Configurations: []config.ConfigurationInfo{
		{Cmd: "echo hi", Stage: "post-boot"},
	}}}
	if err := RunOverlayConfigurations(tmpl, "/wd/mnt/root"); err == nil {
		t.Error("an unknown stage must fail instead of being skipped")
	}
}
