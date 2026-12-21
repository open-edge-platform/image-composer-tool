package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func timeAfter(seconds int) <-chan time.Time { return time.After(time.Duration(seconds) * time.Second) }

// Tests of how the pool and the ISO-facing helpers treat names, links and special
// files that come from the ISO.

func helloDeb(t *testing.T, debDir string) poolDeb {
	t.Helper()
	p := filepath.Join(debDir, "hello_1.0_amd64.deb")
	if err := os.WriteFile(p, []byte("deb hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	return poolDeb{pkg: ResolvedPackage{Name: "hello", Version: "1.0", Arch: "amd64"}, path: p}
}

func TestIsoPoolReadsTheIndexOfTheTargetArchitecture(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists", "resolute")
	if err := os.Rename(filepath.Join(suite, "main", "binary-amd64"), filepath.Join(suite, "main", "binary-arm64")); err != nil {
		t.Fatal(err)
	}
	release := strings.ReplaceAll(testPoolRelease, "binary-amd64", "binary-arm64")
	if err := os.WriteFile(filepath.Join(suite, "Release"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	deb := helloDeb(t, debDir)

	if _, _, err := pool.add([]poolDeb{deb}); err == nil {
		t.Fatal("an amd64 pool must not be found on an arm64 ISO")
	}
	pool.arch = "arm64"
	debControlFn = func(string) (string, error) {
		return "Package: hello\nVersion: 1.0\nArchitecture: arm64\n", nil
	}
	deb.pkg.Arch = "arm64"
	if _, _, err := pool.add([]poolDeb{deb}); err != nil {
		t.Fatalf("arm64 pool: %v", err)
	}
	for _, rel := range []string{"dists/resolute/main/binary-arm64/Packages", "dists/resolute/main/binary-arm64/Packages.gz"} {
		if _, err := os.Stat(filepath.Join(pool.stage, rel)); err != nil {
			t.Errorf("%s was not staged: %v", rel, err)
		}
	}
}

func TestIsoPoolRefusesASuiteThatIsNotAPlainName(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	for _, suite := range []string{"../../iso/dists/resolute", "a/b", "..", ""} {
		pool.suite = suite
		if _, _, err := pool.add([]poolDeb{helloDeb(t, debDir)}); err == nil {
			t.Errorf("suite %q was accepted", suite)
		}
	}
	if entries, _ := os.ReadDir(pool.stage); len(entries) != 0 {
		t.Errorf("something was staged: %v", entries)
	}
	if _, err := poolSuite(t.TempDir(), "Suites: ../../x\n", "amd64"); err == nil {
		t.Error("poolSuite accepted a suite with separators")
	}
}

func TestWriteStagedStaysInsideTheStage(t *testing.T) {
	stage := t.TempDir()
	if err := writeStaged(stage, "../outside", []byte("x")); err == nil {
		t.Fatal("a path above the stage was written")
	}
	if err := writeStaged(stage, "a/b", []byte("x")); err != nil {
		t.Fatal(err)
	}
}

func TestIsoPoolDoesNotReadHostFilesThroughLinksOfTheISO(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	host := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(host, []byte("Package: leaked\nVersion: 1\nArchitecture: amd64\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(pool.isoRoot, "dists", "resolute", poolIndexRelPath)
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host, index); err != nil {
		t.Fatal(err)
	}
	_, _, err := pool.add([]poolDeb{helloDeb(t, debDir)})
	if err == nil {
		t.Fatal("an index that is a link to a host file was read")
	}
	if entries, _ := os.ReadDir(pool.stage); len(entries) != 0 {
		t.Errorf("something was staged: %v", entries)
	}
}

func TestIsoPoolChecksThePackageItSkips(t *testing.T) {
	fakeDebControl(t)
	bzipDeb := func(t *testing.T, debDir, content string) poolDeb {
		p := filepath.Join(debDir, "bzip2_1.0.8-6build2_amd64.deb")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return poolDeb{pkg: ResolvedPackage{Name: "bzip2", Version: "1.0.8-6build2", Arch: "amd64"}, path: p}
	}
	tests := []struct {
		name    string
		mutate  func(t *testing.T, pool *isoPool)
		want    string
		wantErr string
	}{
		{name: "the same bytes", mutate: func(*testing.T, *isoPool) {}},
		{name: "other bytes", mutate: func(t *testing.T, pool *isoPool) {
			putOnMedia(t, pool.isoRoot, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb", "repacked")
		}, wantErr: "differs"},
		{name: "file missing", mutate: func(t *testing.T, pool *isoPool) {
			if err := os.Remove(filepath.Join(pool.isoRoot, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb")); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "not on the media"},
		{name: "link to a host file", mutate: func(t *testing.T, pool *isoPool) {
			host := filepath.Join(t.TempDir(), "x.deb")
			if err := os.WriteFile(host, []byte("deb bzip2_1.0.8-6build2_amd64.deb"), 0o644); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(pool.isoRoot, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(host, link); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "cannot be checked against the download"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, debDir := poolFixture(t)
			tt.mutate(t, pool)
			_, skipped, err := pool.add([]poolDeb{bzipDeb(t, debDir, "deb bzip2_1.0.8-6build2_amd64.deb")})
			if tt.wantErr == "" {
				if err != nil || len(skipped) != 1 {
					t.Fatalf("skipped = %v, err = %v", skipped, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestIsoPoolRefusesAnISOThatShipsInRelease(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	putOnMedia(t, pool.isoRoot, "dists/resolute/InRelease", testPoolRelease)
	if _, _, err := pool.add([]poolDeb{helloDeb(t, debDir)}); err == nil || !strings.Contains(err.Error(), "InRelease") {
		t.Fatalf("err = %v, want InRelease named", err)
	}
}

func TestReadPoolIndexBoundsAPlainIndex(t *testing.T) {
	orig := maxPoolIndexSize
	maxPoolIndexSize = 16
	t.Cleanup(func() { maxPoolIndexSize = orig })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Packages"), []byte(strings.Repeat("x", 64)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readPoolIndex(dir, "Packages", true, true); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the size limit", err)
	}
}

func TestWriteFileInRootReplacesAFIFOInsteadOfOpeningIt(t *testing.T) {
	b, root := builderWithRoot(t)
	dir := filepath.Join(root, "etc", "apt", "trusted.gpg.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "ict-overlay-iso.asc")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- b.writeRootFile(isoTrustedKeyRel, []byte("key")) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-timeAfter(5):
		t.Fatal("the write blocked on the FIFO the layer holds at the destination")
	}
	fi, err := os.Lstat(fifo)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("destination = %v, %v, want a regular file", fi, err)
	}
	if got, _ := os.ReadFile(fifo); string(got) != "key" {
		t.Errorf("content = %q", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a temporary file was left behind: %v", entries)
	}
}

func TestWriteChecksumsDoesNotCopyHostFilesIntoTheISO(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.b.Postprocess(os.ErrClosed) })
	host := filepath.Join(t.TempDir(), "shadow")
	if err := os.WriteFile(host, []byte("root:$6$secret::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	md5 := filepath.Join(r.b.session.isoMount, isoMD5SumsRel)
	if err := os.Remove(md5); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host, md5); err != nil {
		t.Fatal(err)
	}
	if err := r.b.writeChecksums(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(r.b.stage, isoMD5SumsRel))
	if strings.Contains(string(got), "secret") {
		t.Fatalf("a host file was copied into the ISO's checksum list:\n%s", got)
	}
}
