package initrdmaker

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// unprivilegedExecutor runs the commands with sh and without sudo, so a test that
// copies files in a temporary directory neither needs privileges nor asks for a
// password.
type unprivilegedExecutor struct{}

func (unprivilegedExecutor) run(cmdStr string) (string, error) {
	out, err := exec.Command("sh", "-c", cmdStr).CombinedOutput()
	return string(out), err
}

func (e unprivilegedExecutor) ExecCmd(cmdStr string, _ bool, _ string, _ []string) (string, error) {
	return e.run(cmdStr)
}

func (e unprivilegedExecutor) ExecCmdSilent(cmdStr string, _ bool, _ string, _ []string) (string, error) {
	return e.run(cmdStr)
}

func (e unprivilegedExecutor) ExecCmdWithStream(cmdStr string, _ bool, _ string, _ []string) (string, error) {
	return e.run(cmdStr)
}

func (e unprivilegedExecutor) ExecCmdWithInput(_ string, cmdStr string, _ bool, _ string, _ []string) (string, error) {
	return e.run(cmdStr)
}

func (e unprivilegedExecutor) ExecCmdSilentWithInput(_ string, cmdStr string, _ bool, _ string, _ []string) (string, error) {
	return e.run(cmdStr)
}

func TestSyncingTheInitrdCacheCarriesTheOriginOfLocalPackages(t *testing.T) {
	orig := shell.Default
	shell.Default = unprivilegedExecutor{}
	t.Cleanup(func() { shell.Default = orig })
	src, dst := t.TempDir(), t.TempDir()
	for _, name := range []string{"dev_1.0_amd64.deb", "up_1.0_amd64.deb"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The developmental package is marked in the initrd cache.
	if err := os.WriteFile(debutils.LocalOriginMarkerPath(filepath.Join(src, "dev_1.0_amd64.deb")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// An earlier build left a marker for a name that is now an upstream package.
	if err := os.WriteFile(debutils.LocalOriginMarkerPath(filepath.Join(dst, "up_1.0_amd64.deb")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyCachedPackagesByType(src, dst, "deb"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(debutils.LocalOriginMarkerPath(filepath.Join(dst, "dev_1.0_amd64.deb"))); err != nil {
		t.Errorf("the developmental package lost its marker: %v", err)
	}
	if _, err := os.Lstat(debutils.LocalOriginMarkerPath(filepath.Join(dst, "up_1.0_amd64.deb"))); err == nil {
		t.Error("an upstream package kept the marker of an earlier developmental one")
	}
}
