package mount

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsBlockDevicePath(t *testing.T) {
	if isBlockDevicePath("/mnt/disk.iso") {
		t.Error("a path outside /dev was taken for a device")
	}
	if !isBlockDevicePath("/dev/loop-not-created-yet") {
		t.Error("a /dev path that does not exist yet must still be waited for")
	}
	if !isBlockDevicePath("/dev/null") {
		t.Error("a device node was not recognised")
	}

	// An ISO kept in a RAM-backed directory under /dev is a regular file.
	shm, err := os.MkdirTemp("/dev/shm", "ict-iso-")
	if err != nil {
		t.Skip("/dev/shm is not writable")
	}
	t.Cleanup(func() { os.RemoveAll(shm) })
	iso := filepath.Join(shm, "ubuntu.iso")
	if err := os.WriteFile(iso, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if isBlockDevicePath(iso) {
		t.Error("a regular file under /dev/shm was waited for as a block device")
	}
}
