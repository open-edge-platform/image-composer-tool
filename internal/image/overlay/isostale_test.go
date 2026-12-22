package overlay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleMountInfo = `22 1 8:1 / / rw - ext4 /dev/sda1 rw
40 22 7:0 / /work/b/iso-session/iso ro - iso9660 /dev/loop0 ro
41 22 7:1 / /work/b/iso-session/layers/00 ro - squashfs /dev/loop1 ro
42 22 0:50 / /work/b/iso-session/root rw - overlay overlay rw
43 22 0:51 / /work/b/iso-session/with\040space rw - tmpfs tmpfs rw
44 22 0:52 / /work/b/iso-session-other rw - tmpfs tmpfs rw
45 22 0:53 / /work/b rw - tmpfs tmpfs rw
`

func TestMountsUnderListsLongestPathsFirstAndOnlyThisDirectory(t *testing.T) {
	t.Parallel()
	got := mountsUnder(sampleMountInfo, "/work/b/iso-session")
	want := []string{"/work/b/iso-session/with space", "/work/b/iso-session/layers/00", "/work/b/iso-session/root", "/work/b/iso-session/iso"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("mounts = %q, want %q (a sibling named iso-session-other and the parent /work/b must not match)", got, want)
	}
}

// stubStaleMounts replaces the mount table and the unmount with a table the test
// controls. snapshots are returned by successive reads (the last one repeats);
// release names the mount points the fake unmount actually releases.
func stubStaleMounts(t *testing.T, snapshots []string, readErrAt int, release func(mp string) bool) *[]string {
	t.Helper()
	origRead, origUmount := readMountInfoFn, isoUmountFn
	t.Cleanup(func() { readMountInfoFn, isoUmountFn = origRead, origUmount })
	reads := 0
	var unmounted []string
	readMountInfoFn = func() (string, error) {
		reads++
		if reads == readErrAt {
			return "", errors.New("no /proc")
		}
		i := reads - 1
		if i >= len(snapshots) {
			i = len(snapshots) - 1
		}
		return snapshots[i], nil
	}
	isoUmountFn = func(mp string) error {
		unmounted = append(unmounted, mp)
		if release != nil && !release(mp) {
			return errors.New("target is busy")
		}
		return nil
	}
	return &unmounted
}

func TestUnmountStale(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table := func(mps ...string) string {
		out := "22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"
		for i, mp := range mps {
			out += fmt.Sprintf("%d 22 7:%d / %s rw - squashfs /dev/loop%d ro\n", 40+i, i, strings.ReplaceAll(mp, " ", `\040`), i)
		}
		return out
	}
	iso, layer, root := real+"/iso", real+"/layers/00", real+"/root"
	all := table(iso, layer, root)

	tests := []struct {
		name      string
		snapshots []string
		readErrAt int
		release   func(string) bool
		wantErr   string
		wantUmnt  []string
	}{
		{name: "nothing mounted", snapshots: []string{table()}},
		{name: "mounts of other directories are left alone", snapshots: []string{table("/elsewhere/iso")}},
		{name: "mounts are released deepest first", snapshots: []string{all, table()}, wantUmnt: []string{layer, root, iso}},
		{name: "the mount table cannot be read", snapshots: []string{all}, readErrAt: 1, wantErr: "read the mount table"},
		{name: "the mount table cannot be read after the unmounts", snapshots: []string{all, table()}, readErrAt: 2, wantErr: "read the mount table", wantUmnt: []string{layer, root, iso}},
		{name: "a mount that stays blocks the deletion", snapshots: []string{all, table(root)}, release: func(mp string) bool { return mp != root }, wantErr: "Nothing was deleted", wantUmnt: []string{layer, root, iso}},
		{name: "an unmount that reports success but leaves the mount blocks it too", snapshots: []string{all, table(iso)}, wantErr: iso, wantUmnt: []string{layer, root, iso}},
		{name: "a mount point with a space", snapshots: []string{table(real + "/with space"), table()}, wantUmnt: []string{real + "/with space"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unmounted := stubStaleMounts(t, tt.snapshots, tt.readErrAt, tt.release)
			err := unmountStale(real)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("err = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			if tt.wantUmnt != nil {
				// Mounts at the same depth may come in either order.
				if len(*unmounted) != len(tt.wantUmnt) || (*unmounted)[0] != tt.wantUmnt[0] {
					t.Errorf("unmounted %v, want %v", *unmounted, tt.wantUmnt)
				}
			} else if len(*unmounted) != 0 {
				t.Errorf("unmounted %v, want nothing", *unmounted)
			}
		})
	}
}

func TestUnmountStaleFindsMountsOfARelativeDirectory(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, real)
	if err != nil {
		t.Skip("no relative path to the temp directory")
	}
	table := "40 22 7:0 / " + real + "/iso ro - iso9660 /dev/loop0 ro\n"
	unmounted := stubStaleMounts(t, []string{table, ""}, 0, nil)
	if err := unmountStale(rel); err != nil {
		t.Fatal(err)
	}
	if len(*unmounted) != 1 || (*unmounted)[0] != real+"/iso" {
		t.Errorf("unmounted %v, the mount below the real path was missed", *unmounted)
	}
}

// A link in place of a directory of the workspace could lead the root-run unmount
// to mounts that are not the build's.
func TestUnmountStaleRefusesALinkedDirectory(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	table := "40 22 7:0 / " + real + "/iso ro - iso9660 /dev/loop0 ro\n"
	unmounted := stubStaleMounts(t, []string{table, ""}, 0, nil)
	if err := unmountStale(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("err = %v, want the linked directory refused", err)
	}
	if len(*unmounted) != 0 {
		t.Errorf("unmounted %v, want nothing", *unmounted)
	}
}

func TestMountsUnderKeepsANoBreakSpaceInTheName(t *testing.T) {
	t.Parallel()
	nbsp := "/work/b/iso-session/a\u00a0b"
	info := "50 22 0:60 / " + nbsp + " rw - tmpfs tmpfs rw\n"
	got := mountsUnder(info, "/work/b/iso-session")
	if len(got) != 1 || got[0] != nbsp {
		t.Fatalf("mounts = %q, want the whole name %q", got, nbsp)
	}
}

// stubMountTable serves the given mount tables in turn (the last one repeats) and
// records the unmounts, all of which succeed.
func stubMountTable(t *testing.T, tables ...string) *[]string {
	t.Helper()
	return stubStaleMounts(t, tables, 0, nil)
}

func TestResetWorkspaceUnmountsStaleMountsBeforeDeleting(t *testing.T) {
	work := t.TempDir()
	b := &ISOBuilder{workDir: work, stage: filepath.Join(work, "iso-stage"), session: newISOSession(filepath.Join(work, "iso-session"))}
	if err := os.MkdirAll(b.session.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	stale := "40 22 7:0 / " + real + "/iso-session/iso ro - iso9660 /dev/loop0 ro\n"
	unmounted := stubMountTable(t, stale, "") // still mounted at the first look, gone at the second
	if err := b.resetWorkspace(); err != nil {
		t.Fatal(err)
	}
	if len(*unmounted) != 1 || (*unmounted)[0] != real+"/iso-session/iso" {
		t.Errorf("unmounted = %v", *unmounted)
	}
	if _, err := os.Stat(b.stage); err != nil {
		t.Errorf("the staging directory was not recreated: %v", err)
	}
}

func TestResetWorkspaceDeletesNothingWhileAMountRemains(t *testing.T) {
	work := t.TempDir()
	b := &ISOBuilder{workDir: work, stage: filepath.Join(work, "iso-stage"), session: newISOSession(filepath.Join(work, "iso-session"))}
	canary := filepath.Join(b.session.dir, "iso", "real-file")
	if err := os.MkdirAll(filepath.Dir(canary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canary, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	stale := "40 22 7:0 / " + real + "/iso-session/iso ro - iso9660 /dev/loop0 ro\n"
	stubMountTable(t, stale) // the unmount "succeeds" but the mount is still in the table
	isoUmountFn = func(string) error { return errors.New("target is busy") }
	err := b.resetWorkspace()
	if err == nil || !strings.Contains(err.Error(), "Nothing was deleted") {
		t.Fatalf("err = %v, want a refusal that names the mounts", err)
	}
	if _, serr := os.Stat(canary); serr != nil {
		t.Errorf("a file below a live mount was deleted: %v", serr)
	}
}

func TestResetWorkspaceWithNoMountsClearsTheOldTree(t *testing.T) {
	work := t.TempDir()
	b := &ISOBuilder{workDir: work, stage: filepath.Join(work, "iso-stage"), session: newISOSession(filepath.Join(work, "iso-session"))}
	old := filepath.Join(b.stage, "old")
	if err := os.MkdirAll(b.stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stubMountTable(t, sampleMountInfo)
	if err := b.resetWorkspace(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old staging tree survived: %v", err)
	}
}

// The directory the new ISO is written to is checked for mounts with the others, before
// anything is deleted.
func TestResetWorkspaceUnmountsStaleMountsInTheOutputDirectory(t *testing.T) {
	work := t.TempDir()
	b := &ISOBuilder{workDir: work, stage: filepath.Join(work, "iso-stage"), session: newISOSession(filepath.Join(work, "iso-session"))}
	if err := os.MkdirAll(b.outDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	stale := "40 22 7:0 / " + real + "/iso-out/tree ro - iso9660 /dev/loop0 ro\n"
	unmounted := stubMountTable(t, stale, "")
	if err := b.resetWorkspace(); err != nil {
		t.Fatal(err)
	}
	if len(*unmounted) != 1 || (*unmounted)[0] != real+"/iso-out/tree" {
		t.Errorf("unmounted = %v, want the mount of iso-out", *unmounted)
	}
}

// The unmount asks the mount table in the form the stale-mount scan reads, so a mount
// point with a space in its name is found and is not taken for absent.
func TestStrictUmountSeesAMountPointWithASpace(t *testing.T) {
	orig := readMountInfoFn
	t.Cleanup(func() { readMountInfoFn = orig })
	readMountInfoFn = func() (string, error) { return "50 22 0:60 / /work/my\\040dir/iso ro - iso9660 /dev/loop1 ro\n", nil }
	// Not mounted: nothing to do, and no umount is run.
	if err := strictUmount("/work/other dir/iso"); err != nil {
		t.Fatalf("a path that is not mounted: %v", err)
	}
	got := mountsUnder("50 22 0:60 / /work/my\\040dir/iso ro - iso9660 /dev/loop1 ro\n", "/work/my dir/iso")
	if len(got) != 1 || got[0] != "/work/my dir/iso" {
		t.Fatalf("the scan reads %q", got)
	}
}
