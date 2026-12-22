package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildRootIsAWritableOverlayOnTheOverlayRootAndIsReleased(t *testing.T) {
	s, f := openedISOSession(t)
	before := len(f.mounts)
	root, release, err := s.mountBuildRoot()
	if err != nil {
		t.Fatal(err)
	}
	m := f.mounts[before]
	if m.dir != root || !strings.Contains(m.flags, "lowerdir="+s.rootMount+",") {
		t.Fatalf("mount = %+v, want an overlay at %s whose only lower is the overlay root %s", m, root, s.rootMount)
	}
	// The overlay root's own upper directory must not be the build root's: nothing
	// written in the build root may reach the layer.
	if strings.Contains(m.flags, "upperdir="+s.upperDir+",") {
		t.Errorf("the build root writes to the overlay root's upper directory: %s", m.flags)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "build")); !os.IsNotExist(err) {
		t.Errorf("the build directory is still there after release: %v", err)
	}
}

func TestBuildRootUnwindsWhenTheMountFails(t *testing.T) {
	s, f := openedISOSession(t)
	before := len(s.mounted)
	f.failOn = "overlay"
	_, release, err := s.mountBuildRoot()
	if err == nil || !strings.Contains(err.Error(), "mount the overlay root") {
		t.Fatalf("err = %v, want the failed mount reported", err)
	}
	if release != nil {
		t.Error("a failed build root must not hand out a release function")
	}
	if len(s.mounted) != before {
		t.Errorf("mounted = %v, want the build root's mounts released", s.mounted[before:])
	}
	if _, err := os.Stat(filepath.Join(s.dir, "build")); !os.IsNotExist(err) {
		t.Errorf("the build directory is still there after the failure: %v", err)
	}
}

// collectFixture lays out a build root and an overlay root that both keep /lib as a
// link to usr/lib, as the Ubuntu images do, so a path is resolved through it.
func collectFixture(t *testing.T) (buildRoot, root string) {
	t.Helper()
	old := copyAdditionalDirFn
	copyAdditionalDirFn = func(src, dst, flags string, _ bool) error { return mergeTree(src, dst, flags, false) }
	t.Cleanup(func() { copyAdditionalDirFn = old })
	buildRoot, root = t.TempDir(), t.TempDir()
	for _, r := range []string{buildRoot, root} {
		if err := os.MkdirAll(filepath.Join(r, "usr/lib/modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("usr/lib", filepath.Join(r, "lib")); err != nil {
			t.Fatal(err)
		}
	}
	return buildRoot, root
}

// collectBoth stages the directories out of the build root and merges them into the
// overlay root, as the build does around the release of the build root.
func collectBoth(t *testing.T, buildRoot, root string, dirs []string) ([]string, error) {
	t.Helper()
	stage := filepath.Join(t.TempDir(), "stage")
	copied, err := stageFromBuildRoot(buildRoot, stage, dirs)
	if err != nil {
		return copied, err
	}
	err = mergeStaged(stage, root, copied)
	if _, serr := os.Stat(stage); !os.IsNotExist(serr) {
		t.Errorf("the stage directory is still there after the merge: %v", serr)
	}
	return copied, err
}

func writeTestFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectCopiesTheDirectoriesTheBuildMadeAndSkipsTheOthers(t *testing.T) {
	buildRoot, root := collectFixture(t)
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/updates/dkms/a.ko"), "module")
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/kernel/stock.ko"), "stock")
	writeTestFile(t, filepath.Join(root, "usr/lib/modules/k1/updates/old.ko"), "old")

	copied, err := collectBoth(t, buildRoot, root, []string{"/lib/modules/k1/updates", "/lib/modules/k1/extra"})
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != 1 || copied[0] != "/lib/modules/k1/updates" {
		t.Fatalf("copied = %v, want only the directory the build made", copied)
	}
	if got, err := os.ReadFile(filepath.Join(root, "usr/lib/modules/k1/updates/dkms/a.ko")); err != nil || string(got) != "module" {
		t.Errorf("the module was not copied through the /lib link: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/lib/modules/k1/updates/old.ko")); err != nil {
		t.Errorf("a file already in the directory was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/lib/modules/k1/kernel/stock.ko")); err == nil {
		t.Error("a directory that was not asked for was copied")
	}
}

func TestCollectRefusesAPathThatIsNotAnImageDirectory(t *testing.T) {
	buildRoot, root := collectFixture(t)
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/updates"), "a file")
	for _, p := range []string{"lib/modules", "/lib/modules/../..", "/", "/lib//modules"} {
		if _, err := collectBoth(t, buildRoot, root, []string{p}); err == nil {
			t.Errorf("collect %q: want an error", p)
		}
	}
	if _, err := collectBoth(t, buildRoot, root, []string{"/lib/modules/k1/updates"}); err == nil ||
		!strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a file: err = %v, want it refused as not a directory", err)
	}
}

func TestCollectNeverWritesThroughALinkOfTheOverlayRoot(t *testing.T) {
	buildRoot, root := collectFixture(t)
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/updates/dkms/a.ko"), "module")
	// The directory in the overlay root is a link to an absolute path. Written through,
	// the copy would land in this host directory.
	hostDst := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr/lib/modules/k1"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "usr/lib/modules/k1/updates")
	if err := os.Symlink(hostDst, link); err != nil {
		t.Fatal(err)
	}
	if _, err := collectBoth(t, buildRoot, root, []string{"/lib/modules/k1/updates"}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(hostDst); len(entries) != 0 {
		t.Errorf("a host directory was written through a link of the overlay root: %v", entries)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.IsDir() {
		t.Errorf("the link must be replaced by a directory, got %v, %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(link, "dkms/a.ko")); err != nil {
		t.Errorf("the module was not copied into the overlay root: %v", err)
	}
}

func TestCollectMergesIntoALinkThatLeadsToADirectoryOfTheImage(t *testing.T) {
	buildRoot, root := collectFixture(t)
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/updates/dkms/a.ko"), "module")
	if err := os.MkdirAll(filepath.Join(root, "usr/lib/modules/k1/real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "usr/lib/modules/k1/updates")); err != nil {
		t.Fatal(err)
	}
	if _, err := collectBoth(t, buildRoot, root, []string{"/lib/modules/k1/updates"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/lib/modules/k1/real/dkms/a.ko")); err != nil {
		t.Errorf("the module was not merged into the directory the link leads to: %v", err)
	}
}

func TestStageLeavesTheOverlayRootUntouched(t *testing.T) {
	buildRoot, root := collectFixture(t)
	writeTestFile(t, filepath.Join(buildRoot, "usr/lib/modules/k1/updates/dkms/a.ko"), "module")
	stage := filepath.Join(t.TempDir(), "stage")
	if _, err := stageFromBuildRoot(buildRoot, stage, []string{"/lib/modules/k1/updates"}); err != nil {
		t.Fatal(err)
	}
	// The overlay root is the lower layer of the mounted build root, so it must not
	// change until the build root is released.
	if _, err := os.Stat(filepath.Join(root, "usr/lib/modules/k1")); err == nil {
		t.Error("the overlay root was written while the build root could still be mounted")
	}
	if _, err := os.Stat(filepath.Join(stage, "lib/modules/k1/updates/dkms/a.ko")); err != nil {
		t.Errorf("the module is not in the stage: %v", err)
	}
}

func TestReleaseKeepsADirectoryThatIsStillMounted(t *testing.T) {
	s, f := openedISOSession(t)
	_, release, err := s.mountBuildRoot()
	if err != nil {
		t.Fatal(err)
	}
	// A teardown that unmounted the earlier mounts and could not unmount the build
	// root: the build root is no longer where it was in the session's list.
	s.mu.Lock()
	s.mounted = s.mounted[len(s.mounted)-1:]
	s.mu.Unlock()
	f.failUmnt = "/build/root"
	if err := release(); err == nil {
		t.Fatal("release must report the mount it could not unmount")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "build")); err != nil {
		t.Errorf("the build directory was removed while it was still mounted: %v", err)
	}
	// Once the unmount works, a second release finishes the job.
	f.failUmnt = ""
	if err := release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "build")); !os.IsNotExist(err) {
		t.Errorf("the build directory is still there after a clean release: %v", err)
	}
}

func TestCollectRefusesOverlappingPathsBeforeAnyCopy(t *testing.T) {
	for _, dirs := range [][]string{
		{"/out", "/out/link"},
		{"/out/link", "/out"},
		{"/out", "/out"},
	} {
		buildRoot, root := collectFixture(t)
		writeTestFile(t, filepath.Join(buildRoot, "out/link/x"), "x")
		stage := filepath.Join(t.TempDir(), "stage")
		if _, err := stageFromBuildRoot(buildRoot, stage, dirs); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Errorf("stage %v: err = %v, want an overlap error", dirs, err)
		}
		if _, err := os.Lstat(stage); !os.IsNotExist(err) {
			t.Errorf("stage %v: the stage directory exists, so a copy ran before the check", dirs)
		}
		if err := mergeStaged(stage, root, dirs); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Errorf("merge %v: err = %v, want an overlap error", dirs, err)
		}
	}
	// Sibling names that only share a prefix are not an overlap.
	if err := checkCollectPaths([]string{"/out", "/outer"}); err != nil {
		t.Errorf("/out and /outer: %v", err)
	}
}
