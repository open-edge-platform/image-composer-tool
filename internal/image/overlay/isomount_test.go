package overlay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

type isoMountCall struct{ target, dir, flags string }

// fakeISOMounts replaces the mount seams. Mounting the ISO populates the mount
// point with a casper directory holding files, so the session can read the
// installer's catalog without root. failOn names a substring of a mount target whose mount
// fails (matched against the mount target).
type fakeISOMounts struct {
	files    map[string][]byte // casper file name -> content
	mounts   []isoMountCall
	unmounts []string
	failOn   string
	effectOn string // a mount of a target with this substring takes effect and still returns an error
	failUmnt string

	active          map[string]bool // mount points with a mount in effect
	strictUnmounts  []string
	failStrictUmnt  string
	lazyUnmountsRan int
}

func installFakeISOMounts(t *testing.T, f *fakeISOMounts) {
	t.Helper()
	f.active = map[string]bool{}
	origMount, origUmount, origStrict := isoMountFn, isoUmountFn, isoStrictUmountFn
	t.Cleanup(func() { isoMountFn, isoUmountFn, isoStrictUmountFn = origMount, origUmount, origStrict })
	isoMountFn = func(target, dir, flags string) error {
		if f.failOn != "" && strings.Contains(target, f.failOn) {
			return errors.New("mount refused")
		}
		if strings.Contains(flags, "iso9660") {
			casper := filepath.Join(dir, isoCasperDir)
			if err := os.MkdirAll(casper, 0o700); err != nil {
				return err
			}
			for name, content := range f.files {
				if err := os.WriteFile(filepath.Join(casper, name), content, 0o600); err != nil {
					return err
				}
			}
		}
		if strings.Contains(flags, "squashfs") {
			// The root of a squashfs layer, as the mount shows it.
			if err := os.Chmod(dir, 0o755); err != nil {
				return err
			}
		}
		f.mounts = append(f.mounts, isoMountCall{target, dir, flags})
		f.active[dir] = true
		if f.effectOn != "" && strings.Contains(target, f.effectOn) {
			return errors.New("interrupted after the mount took effect")
		}
		return nil
	}
	// Like the real one, an unmount of something that is not mounted does nothing.
	isoUmountFn = func(dir string) error {
		if !f.active[dir] {
			return nil
		}
		if f.failUmnt != "" && strings.HasSuffix(dir, f.failUmnt) {
			return errors.New("target is busy")
		}
		delete(f.active, dir)
		f.unmounts = append(f.unmounts, dir)
		f.lazyUnmountsRan++
		return nil
	}
	isoStrictUmountFn = func(dir string) error {
		if !f.active[dir] {
			return nil
		}
		if f.failStrictUmnt != "" && strings.HasSuffix(dir, f.failStrictUmnt) {
			return errors.New("target is busy")
		}
		delete(f.active, dir)
		f.strictUnmounts = append(f.strictUnmounts, dir)
		return nil
	}
}

func desktopISOFiles(t *testing.T) map[string][]byte {
	t.Helper()
	catalog, err := os.ReadFile(filepath.Join("testdata", "iso", "desktop-install-sources.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		"install-sources.yaml": catalog,
		"minimal.squashfs":     nil,
		"minimal.en.squashfs":  nil,
	}
}

// A template can build on a source other than the ISO's default one.
func TestISOSessionBuildsOnTheSourceTheTemplateNames(t *testing.T) {
	files := desktopISOFiles(t)
	for _, l := range []string{"minimal.standard", "minimal.standard.en"} {
		files[l+".squashfs"] = nil
	}
	f := &fakeISOMounts{files: files}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	s.wantSource = "ubuntu-desktop"

	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if s.source.ID != "ubuntu-desktop" || s.stackBase != "minimal.standard.en" {
		t.Fatalf("source %q, stack base %q; want the full desktop's standard variation on its English layer", s.source.ID, s.stackBase)
	}
	if len(s.layers) != 3 || s.layers[0] != "minimal.squashfs" || s.layers[2] != "minimal.standard.en.squashfs" {
		t.Fatalf("layers = %v", s.layers)
	}
	_ = s.teardown()
}

func TestISOSessionRefusesAnUnknownSource(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	s.wantSource = "nope"
	err := s.open("/data/ubuntu.iso")
	if err == nil || !strings.Contains(err.Error(), "ubuntu-desktop-minimal") {
		t.Fatalf("err = %v; it must name the sources the ISO offers", err)
	}
	if len(f.mounts) != len(f.unmounts) {
		t.Errorf("a failed open left mounts behind: %d mounts, %d unmounts", len(f.mounts), len(f.unmounts))
	}
}

func TestISOSessionOpenMountsStackAndTearsDownInReverse(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())

	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if s.stackBase != "minimal.en" || len(s.layers) != 2 || s.layers[1] != "minimal.en.squashfs" {
		t.Fatalf("stack = %q %v", s.stackBase, s.layers)
	}
	if len(f.mounts) != 4 {
		t.Fatalf("%d mounts, want the ISO, two layers and the overlay: %+v", len(f.mounts), f.mounts)
	}
	if f.mounts[0].target != "/data/ubuntu.iso" || !strings.Contains(f.mounts[0].flags, "ro") {
		t.Errorf("the ISO must be mounted read-only: %+v", f.mounts[0])
	}
	if !strings.HasSuffix(f.mounts[1].target, "casper/minimal.squashfs") || !strings.Contains(f.mounts[1].flags, "squashfs") {
		t.Errorf("first layer mount = %+v", f.mounts[1])
	}
	overlay := f.mounts[3]
	if overlay.dir != s.rootMount || !strings.Contains(overlay.flags, "upperdir="+s.upperDir) ||
		!strings.Contains(overlay.flags, "workdir="+s.overlayWD) {
		t.Errorf("overlay mount = %+v", overlay)
	}
	top, bottom := s.layerMountDir(1), s.layerMountDir(0)
	if !strings.Contains(overlay.flags, "lowerdir="+top+":"+bottom+",") {
		t.Errorf("overlay flags %q must list the highest layer first (%s before %s)", overlay.flags, top, bottom)
	}

	if err := s.teardown(); err != nil {
		t.Fatal(err)
	}
	want := []string{s.rootMount, s.layerMountDir(1), s.layerMountDir(0), s.isoMount}
	if strings.Join(f.unmounts, "|") != strings.Join(want, "|") {
		t.Fatalf("unmount order = %v, want %v", f.unmounts, want)
	}
	if err := s.teardown(); err != nil || len(f.unmounts) != 4 {
		t.Fatalf("a second teardown must be a no-op, got %v and %d unmounts", err, len(f.unmounts))
	}
}

func TestISOSessionOpenUnwindsOnFailure(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t), failOn: "minimal.en.squashfs"}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())

	err := s.open("/data/ubuntu.iso")
	if err == nil || !strings.Contains(err.Error(), "mount layer minimal.en.squashfs") {
		t.Fatalf("err = %v, want the failing layer named", err)
	}
	if len(f.unmounts) != 2 {
		t.Fatalf("unmounts = %v, want the ISO and the first layer released", f.unmounts)
	}
	if len(s.mounted) != 0 {
		t.Fatalf("mounted = %v, want none left", s.mounted)
	}
}

func TestISOSessionOpenRejectsAnISOWithoutACatalog(t *testing.T) {
	f := &fakeISOMounts{files: map[string][]byte{"vmlinuz": nil}}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())

	err := s.open("/data/other.iso")
	if err == nil || !strings.Contains(err.Error(), "not an Ubuntu installer ISO") {
		t.Fatalf("err = %v", err)
	}
	if len(f.unmounts) != 1 {
		t.Fatalf("the ISO must be unmounted again, got %v", f.unmounts)
	}
}

func TestISOSessionOpenRejectsAMissingLayer(t *testing.T) {
	files := desktopISOFiles(t)
	delete(files, "minimal.squashfs")
	f := &fakeISOMounts{files: files}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())

	err := s.open("/data/ubuntu.iso")
	if err == nil || !strings.Contains(err.Error(), "minimal.squashfs") {
		t.Fatalf("err = %v, want the missing layer named", err)
	}
}

func TestISOSessionRejectsWorkDirsTheOverlayCannotTake(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(filepath.Join(t.TempDir(), "a,b"))

	err := s.open("/data/ubuntu.iso")
	if err == nil || !strings.Contains(err.Error(), "work directory") {
		t.Fatalf("err = %v", err)
	}
	for _, m := range f.mounts {
		if strings.Contains(m.flags, "overlay") {
			t.Fatalf("the overlay must not be mounted with a corrupt option string: %+v", m)
		}
	}
}

func TestISOSessionTeardownRetriesAFailedUnmount(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}

	f.failUmnt = "/root"
	err := s.teardown()
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("err = %v, want the unmount failure reported", err)
	}
	if len(s.mounted) != 1 || s.mounted[0] != s.rootMount {
		t.Fatalf("mounted = %v, want only the busy overlay kept", s.mounted)
	}

	f.failUmnt = ""
	if err := s.teardown(); err != nil || len(s.mounted) != 0 {
		t.Fatalf("retry = %v, mounted = %v", err, s.mounted)
	}
}

func TestISOSessionIsUnmountedByTheCancelHandler(t *testing.T) {
	// Not parallel: it binds the process-wide cleanup coordinator.
	c := runctx.New()
	runctx.Set(c)
	t.Cleanup(runctx.Clear)
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 1 {
		t.Fatalf("%d cleanup(s) registered, want one for the whole session", c.Len())
	}
	// A signal arrives mid-build: the coordinator runs, and the normal path never does.
	if residual := c.Run(context.Background()); len(residual) != 0 {
		t.Fatalf("cleanup failed: %v", residual)
	}
	want := []string{s.rootMount, s.layerMountDir(1), s.layerMountDir(0), s.isoMount}
	if strings.Join(f.unmounts, "|") != strings.Join(want, "|") {
		t.Fatalf("the cancel handler unmounted %v, want %v", f.unmounts, want)
	}
}

func TestISOSessionTeardownRemovesItsCancelRegistration(t *testing.T) {
	c := runctx.New()
	runctx.Set(c)
	t.Cleanup(runctx.Clear)
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if err := s.teardown(); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 0 {
		t.Errorf("%d cleanup(s) still registered after a clean teardown", c.Len())
	}
	// A failed unmount keeps the registration, so the cancel handler can still retry.
	f2 := &fakeISOMounts{files: desktopISOFiles(t), failUmnt: "/iso"}
	installFakeISOMounts(t, f2)
	s2 := newISOSession(t.TempDir())
	if err := s2.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if err := s2.teardown(); err == nil {
		t.Fatal("the busy unmount must be reported")
	}
	if c.Len() != 1 {
		t.Errorf("a session with a mount left must stay registered, have %d", c.Len())
	}
}

// openedISOSession returns a session whose ISO and first layer are in place, with
// the mount seams faked.
func openedISOSession(t *testing.T) (*isoSession, *fakeISOMounts) {
	t.Helper()
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func TestScratchRootUnwindsWhenAMountFailsAfterAnotherSucceeded(t *testing.T) {
	s, f := openedISOSession(t)
	newLayer := filepath.Join(s.dir, "new.squashfs")
	if err := os.WriteFile(newLayer, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(s.mounted)
	f.failOn = "overlay" // the scratch root's overlay mount; the layers mount first
	_, release, err := s.mountScratchRoot(newLayer, s.isoMount)
	if err == nil || !strings.Contains(err.Error(), "mount the overlay root") {
		t.Fatalf("err = %v, want the failed mount reported", err)
	}
	if release != nil {
		t.Error("a failed scratch root must not hand out a release function")
	}
	if len(s.mounted) != before {
		t.Errorf("mounted = %v, want the scratch mounts released", s.mounted[before:])
	}
}

func TestScratchRootNeverBindsThroughACdromLink(t *testing.T) {
	s, f := openedISOSession(t)
	newLayer := filepath.Join(s.dir, "new.squashfs")
	if err := os.WriteFile(newLayer, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hostDir := t.TempDir()
	// The overlay mount of the scratch root is what holds /cdrom, so the fake puts
	// the layer's link there when that mount is made.
	inner := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := inner(target, dir, flags); err != nil {
			return err
		}
		if target == "overlay" && strings.HasSuffix(dir, "/verify/root") {
			return os.Symlink(hostDir, filepath.Join(dir, "cdrom"))
		}
		return nil
	}
	root, release, err := s.mountScratchRoot(newLayer, s.isoMount)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Errorf("release the scratch root: %v", err)
		}
	}()
	bind := f.mounts[len(f.mounts)-1]
	if bind.dir != filepath.Join(root, "cdrom") || !strings.Contains(bind.flags, "bind") {
		t.Fatalf("last mount = %+v, want the bind at /cdrom", bind)
	}
	if fi, err := os.Lstat(bind.dir); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		t.Errorf("the bind target must be a real directory, got %v, %v", fi, err)
	}
	if entries, _ := os.ReadDir(hostDir); len(entries) != 0 {
		t.Errorf("something was created in the host directory the link named: %v", entries)
	}
}

func TestLayerPathStaysInsideTheISO(t *testing.T) {
	s := newISOSession(t.TempDir())
	casper := filepath.Join(s.isoMount, isoCasperDir)
	if err := os.MkdirAll(casper, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(casper, "minimal.squashfs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hostFile := filepath.Join(t.TempDir(), "host.squashfs")
	if err := os.WriteFile(hostFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostFile, filepath.Join(casper, "linked.squashfs")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.layerPath("minimal.squashfs"); err != nil || got != filepath.Join(casper, "minimal.squashfs") {
		t.Fatalf("layerPath = %q, %v", got, err)
	}
	for _, name := range []string{"../../../etc/passwd", "sub/minimal.squashfs", "..", "", "linked.squashfs"} {
		if got, err := s.layerPath(name); err == nil {
			t.Errorf("layerPath(%q) = %q, want a refusal: it leads outside the ISO", name, got)
		}
	}
}

func TestISOSessionChecksTheWorkspaceBeforeMountingAnything(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	for _, name := range []string{"with space", "tab\there", "a,b"} {
		s := newISOSession(filepath.Join(t.TempDir(), name))
		if err := s.open("/data/ubuntu.iso"); err == nil || !strings.Contains(err.Error(), "work directory") {
			t.Fatalf("%q: err = %v", name, err)
		}
	}
	if len(f.mounts) != 0 {
		t.Fatalf("%d mount(s) were made before the workspace was refused: %+v", len(f.mounts), f.mounts)
	}
}

func TestISOSessionUpperDirectoryIsLikeTheTopLayersRoot(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	dir := t.TempDir()
	s := newISOSession(dir)
	if err := s.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	// The overlay root takes its mode from the upper directory: 0700 would stop a
	// program that dropped its privileges from reaching anything below "/".
	if fi, err := os.Stat(s.upperDir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("upper directory: %v, %v; want the 0755 of the layer's root", fi, err)
	}
	// The work directory and the workspace stay private.
	if fi, err := os.Stat(s.overlayWD); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("work directory: %v, %v", fi, err)
	}
	_ = s.teardown()

	// An upper directory that exists keeps its mode.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "upper"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir2, "upper"), 0o750); err != nil {
		t.Fatal(err)
	}
	s2 := newISOSession(dir2)
	if err := s2.open("/data/ubuntu.iso"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(s2.upperDir); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("an existing upper directory was changed: %v, %v", fi, err)
	}
	_ = s2.teardown()
}

func TestISOSessionRecordsTheCanonicalWorkspacePath(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, real)
	if err != nil {
		t.Skip("no relative path to the temp directory")
	}
	for name, dir := range map[string]string{"link": link, "relative": rel} {
		f := &fakeISOMounts{files: desktopISOFiles(t)}
		installFakeISOMounts(t, f)
		s := newISOSession(dir)
		if err := s.open("/data/ubuntu.iso"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// The mount table lists real, absolute paths; teardown compares with them.
		for _, m := range f.mounts {
			if !strings.HasPrefix(m.dir, real+"/") {
				t.Errorf("%s: mounted at %s, want a path under %s", name, m.dir, real)
			}
		}
		if err := s.teardown(); err != nil || len(f.unmounts) != 4 {
			t.Errorf("%s: teardown = %v, %d unmounts", name, err, len(f.unmounts))
		}
		_ = os.RemoveAll(filepath.Join(real, "iso"))
	}
}

func TestReleasingTheRootNeverUnmountsLazily(t *testing.T) {
	s, f := openedISOSession(t)
	if err := s.releaseRoot(); err != nil {
		t.Fatal(err)
	}
	if f.lazyUnmountsRan != 0 {
		t.Errorf("%d lazy unmount(s) ran while the root was released", f.lazyUnmountsRan)
	}
	want := []string{s.rootMount, s.layerMountDir(1), s.layerMountDir(0)}
	if strings.Join(f.strictUnmounts, "|") != strings.Join(want, "|") {
		t.Errorf("strict unmounts = %v, want %v", f.strictUnmounts, want)
	}
	if len(s.mounted) != 1 || s.mounted[0] != s.isoMount {
		t.Errorf("mounted = %v, want only the ISO", s.mounted)
	}
}

func TestAnOverlayThatStaysBusyIsReportedAndKept(t *testing.T) {
	s, f := openedISOSession(t)
	f.failStrictUmnt = "/root"
	err := s.releaseRoot()
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("err = %v, want the busy mount reported", err)
	}
	if !slicesContains(s.mounted, s.rootMount) {
		t.Errorf("mounted = %v, the busy overlay must be kept", s.mounted)
	}
	if f.lazyUnmountsRan != 0 {
		t.Error("a busy mount was unmounted lazily instead")
	}
}

func slicesContains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestAMountThatTookEffectButReturnedAnErrorIsUnmounted(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t), effectOn: "minimal.en.squashfs"}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err == nil {
		t.Fatal("the interrupted mount was not reported")
	}
	if len(f.active) != 0 {
		t.Fatalf("mounts left in effect after the failed open: %v", f.active)
	}
}

func TestACatalogPathWithThousandsOfDotsIsRefusedWithoutExpandingIt(t *testing.T) {
	dots := strings.Repeat("a.", 30000) + "a"
	catalog := "sources:\n- id: x\n  type: fsimage-layered\n  path: " + dots + ".squashfs\n"
	f := &fakeISOMounts{files: map[string][]byte{"install-sources.yaml": []byte(catalog)}}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := s.open("/data/ubuntu.iso")
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("a layer that is not on the ISO was accepted")
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 256<<20 {
		t.Errorf("the refusal allocated %d MiB", used>>20)
	}
}

func TestALayerStackThatIsTooDeepIsRefused(t *testing.T) {
	name := strings.TrimSuffix(strings.Repeat("a.", maxISOLayerDepth+1), ".")
	catalog := "sources:\n- id: x\n  type: fsimage-layered\n  path: " + name + ".squashfs\n"
	f := &fakeISOMounts{files: map[string][]byte{"install-sources.yaml": []byte(catalog), name + ".squashfs": nil}}
	installFakeISOMounts(t, f)
	s := newISOSession(t.TempDir())
	if err := s.open("/data/ubuntu.iso"); err == nil || !strings.Contains(err.Error(), "levels") {
		t.Fatalf("err = %v", err)
	}
}

func TestISOSessionRefusesAMountPointThatIsALink(t *testing.T) {
	for _, link := range []string{"iso", "root", "layers"} {
		t.Run(link, func(t *testing.T) {
			f := &fakeISOMounts{files: desktopISOFiles(t)}
			installFakeISOMounts(t, f)
			dir := t.TempDir()
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
			s := newISOSession(dir)
			err := s.open("/data/ubuntu.iso")
			if err == nil || !strings.Contains(err.Error(), "is a link to") {
				t.Fatalf("err = %v, want the linked mount point refused", err)
			}
			for _, m := range f.mounts {
				if strings.HasPrefix(m.dir, outside) {
					t.Errorf("mounted at %s, outside the workspace", m.dir)
				}
			}
			if len(f.active) != 0 {
				t.Errorf("mounts left in effect: %v", f.active)
			}
		})
	}
}

func TestISOSessionRefusesAnUpperOrWorkDirectoryThatIsALink(t *testing.T) {
	for _, name := range []string{"upper", "work"} {
		t.Run(name, func(t *testing.T) {
			f := &fakeISOMounts{files: desktopISOFiles(t)}
			installFakeISOMounts(t, f)
			dir := t.TempDir()
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			s := newISOSession(dir)
			err := s.open("/data/ubuntu.iso")
			if err == nil || !strings.Contains(err.Error(), "is a link to") {
				t.Fatalf("err = %v, want the linked %s directory refused", err, name)
			}
			for _, m := range f.mounts {
				if m.dir == s.rootMount {
					t.Errorf("the overlay was mounted over a %s directory that leads outside the workspace", name)
				}
			}
			if len(f.active) != 0 {
				t.Errorf("mounts left in effect: %v", f.active)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("the session wrote into the linked directory: %v", entries)
			}
		})
	}
}

func TestMountMergedTreeLaysTheStageOverTheISOOnce(t *testing.T) {
	s, f := openedISOSession(t)
	stage := t.TempDir()
	tree, err := s.mountMergedTree(stage)
	if err != nil {
		t.Fatal(err)
	}
	if tree != filepath.Join(s.dir, "tree") {
		t.Fatalf("tree = %s", tree)
	}
	last := f.mounts[len(f.mounts)-1]
	if last.dir != tree || !strings.Contains(last.flags, "lowerdir="+stage+":"+s.isoMount) || strings.Contains(last.flags, "upperdir") {
		t.Fatalf("last mount = %+v, want a read-only overlay with the stage above the ISO", last)
	}
	// The pool check and the ISO write share one view.
	n := len(f.mounts)
	again, err := s.mountMergedTree(stage)
	if err != nil || again != tree || len(f.mounts) != n {
		t.Fatalf("second call = %s, %v, %d new mount(s); want the same tree and no mount", again, err, len(f.mounts)-n)
	}
	// Teardown releases it with the rest, and it is mounted again afterwards.
	if err := s.teardown(); err != nil || len(f.active) != 0 {
		t.Fatalf("teardown = %v, mounts left: %v", err, f.active)
	}
	if s.treeMount != "" {
		t.Errorf("treeMount = %q after teardown", s.treeMount)
	}
}

func TestMountMergedTreeRefusesAStageTheOverlayCannotTake(t *testing.T) {
	s, f := openedISOSession(t)
	n := len(f.mounts)
	if _, err := s.mountMergedTree(filepath.Join(t.TempDir(), "a,b")); err == nil {
		t.Fatal("a stage with a comma was accepted")
	}
	if len(f.mounts) != n {
		t.Errorf("a mount was made for a refused stage: %+v", f.mounts[n:])
	}
}

// A link above a mount point that does not exist yet must be refused before the
// missing directories are created: creating them would write into the link's target
// as root.
func TestISOSessionCreatesNothingBehindALinkedParentDirectory(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "layers")); err != nil {
		t.Fatal(err)
	}
	s := newISOSession(dir)
	err := s.open("/data/ubuntu.iso")
	if err == nil || !strings.Contains(err.Error(), "is a link to") {
		t.Fatalf("err = %v, want the linked layers directory refused", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("a directory was created behind the link: %v", entries)
	}
	if len(f.active) != 0 {
		t.Errorf("mounts left in effect: %v", f.active)
	}
}

func TestISOSessionRefusesAMountPointDirectoryThatIsAFile(t *testing.T) {
	f := &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, f)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "layers"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newISOSession(dir)
	if err := s.open("/data/ubuntu.iso"); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("err = %v", err)
	}
}

// The new layer is laid in a casper/ directory of its own; over a link it would hide the
// link and the layers the catalog names.
func TestISOSessionRefusesALinkedCasperDirectory(t *testing.T) {
	s := newISOSession(filepath.Join(t.TempDir(), "session"))
	s.isoMount = t.TempDir()
	if err := os.MkdirAll(filepath.Join(s.isoMount, "real-casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real-casper", filepath.Join(s.isoMount, isoCasperDir)); err != nil {
		t.Fatal(err)
	}
	if err := s.selectStack(); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Fatalf("err = %v, want the linked casper directory refused", err)
	}
}
