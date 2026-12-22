package overlay

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

const testPoolRelease = `Origin: Ubuntu
Label: Ubuntu
Suite: resolute
Codename: resolute
Architectures: amd64
Components: main restricted
SHA256:
 0000000000000000000000000000000000000000000000000000000000000000           125415 main/binary-amd64/Packages
 1111111111111111111111111111111111111111111111111111111111111111            31972 main/binary-amd64/Packages.gz
 2222222222222222222222222222222222222222222222222222222222222222           100074 restricted/binary-amd64/Packages
`

const testPoolIndex = `Package: bzip2
Version: 1.0.8-6build2
Architecture: amd64
Filename: pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb
Size: 40000
SHA256: aaaa

`

func hexSHA256(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func TestPackagesStanza(t *testing.T) {
	t.Parallel()
	control := "Package: hello\nVersion: 2.10-5\nSize: 1\nSHA256: stale\nDescription: greets\n a long\n description\nFilename: old\n"
	got := packagesStanza(control, "pool/main/h/hello/hello.deb", 26068, "md5v", "shav")
	want := "Package: hello\nVersion: 2.10-5\nDescription: greets\n a long\n description\n" +
		"Filename: pool/main/h/hello/hello.deb\nSize: 26068\nMD5sum: md5v\nSHA256: shav\n\n"
	if got != want {
		t.Fatalf("stanza =\n%q\nwant\n%q", got, want)
	}
}

func TestPoolPath(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"hello":         "pool/main/h/hello/x.deb",
		"libva2":        "pool/main/libv/libva2/x.deb",
		"lib":           "pool/main/l/lib/x.deb",
		"linux-image-7": "pool/main/l/linux-image-7/x.deb",
	} {
		if got := poolPath(name, "x.deb"); got != want {
			t.Errorf("poolPath(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPackagesInIndex(t *testing.T) {
	t.Parallel()
	have := packagesInIndex([]byte(testPoolIndex + "Package: other\nVersion: 1\nArchitecture: all\n\n"))
	_, hasBzip := have[packageKey("bzip2", "1.0.8-6build2", "amd64")]
	_, hasOther := have[packageKey("other", "1", "all")]
	if !hasBzip || !hasOther {
		t.Fatalf("index not parsed: %v", have)
	}
	if _, ok := have[packageKey("bzip2", "2", "amd64")]; ok {
		t.Fatal("a different version must not match")
	}
	if got := have[packageKey("bzip2", "1.0.8-6build2", "amd64")].filename; got != "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb" {
		t.Errorf("filename = %q", got)
	}
}

func TestUpdateReleaseHashes(t *testing.T) {
	t.Parallel()
	packages, gz := []byte("new packages"), []byte("new gz")
	got, err := updateReleaseHashes(testPoolRelease, map[string][]byte{
		poolIndexRelPath:         packages,
		poolIndexRelPath + ".gz": gz,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, " "+hexSHA256(packages)+"               12 main/binary-amd64/Packages\n") {
		t.Errorf("Packages entry not refreshed:\n%s", got)
	}
	if !strings.Contains(got, " "+hexSHA256(gz)+"                6 main/binary-amd64/Packages.gz\n") {
		t.Errorf("Packages.gz entry not refreshed:\n%s", got)
	}
	if !strings.Contains(got, "2222222222222222222222222222222222222222222222222222222222222222           100074 restricted/binary-amd64/Packages") {
		t.Error("an index the overlay does not touch must be left alone")
	}
	if !strings.HasPrefix(got, "Origin: Ubuntu\n") || !strings.HasSuffix(got, "\n") {
		t.Error("the Release header and trailing newline must be preserved")
	}
}

func TestUpdateReleaseHashesRefreshesEveryChecksumBlock(t *testing.T) {
	t.Parallel()
	release := "Origin: Ubuntu\nMD5Sum:\n " + strings.Repeat("0", 32) + " 5 main/binary-amd64/Packages\n" +
		"SHA512:\n " + strings.Repeat("0", 128) + " 5 main/binary-amd64/Packages\n"
	got, err := updateReleaseHashes(release, map[string][]byte{poolIndexRelPath: []byte("abc")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, strings.Repeat("0", 32)) {
		t.Fatalf("a stale checksum block survived:\n%s", got)
	}
	if !strings.Contains(got, "900150983cd24fb0d6963f7d28e17f72") { // md5("abc")
		t.Errorf("MD5Sum block not refreshed:\n%s", got)
	}
}

func TestUpdateReleaseHashesRejectsAnUnlistedIndex(t *testing.T) {
	t.Parallel()
	_, err := updateReleaseHashes("Origin: x\nSHA256:\n "+strings.Repeat("0", 64)+" 5 other\n",
		map[string][]byte{poolIndexRelPath: []byte("x")})
	if err == nil || !strings.Contains(err.Error(), poolIndexRelPath) {
		t.Fatalf("err = %v, want the unlisted index named", err)
	}
}

// poolFixture builds a fake mounted ISO with a one-package pool.
func poolFixture(t *testing.T) (*isoPool, string) {
	t.Helper()
	iso, stage := t.TempDir(), t.TempDir()
	suite := filepath.Join(iso, "dists", "resolute")
	if err := os.MkdirAll(filepath.Join(suite, "main", "binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "Release"), []byte(testPoolRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, poolIndexRelPath), []byte(testPoolIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, iso, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb", "deb bzip2_1.0.8-6build2_amd64.deb")
	return &isoPool{isoRoot: iso, stage: stage, suite: "resolute"}, t.TempDir()
}

// putOnMedia writes a file of the fake ISO.
func putOnMedia(t *testing.T, iso, rel, content string) {
	t.Helper()
	p := filepath.Join(iso, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeDebControl(t *testing.T) {
	t.Helper()
	orig := debControlFn
	t.Cleanup(func() { debControlFn = orig })
	// The control file says what the file name does: name_version_architecture.deb.
	debControlFn = func(path string) (string, error) {
		parts := strings.SplitN(strings.TrimSuffix(filepath.Base(path), ".deb"), "_", 3)
		if len(parts) != 3 {
			return "", fmt.Errorf("fake deb %q is not named name_version_architecture.deb", path)
		}
		return "Package: " + parts[0] + "\nVersion: " + parts[1] + "\nArchitecture: " + parts[2] + "\nDescription: test\n", nil
	}
}

func TestIsoPoolAdd(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	hello := filepath.Join(debDir, "hello_1.0_amd64.deb")
	bzip := filepath.Join(debDir, "bzip2_1.0.8-6build2_amd64.deb")
	for _, p := range []string{hello, bzip} {
		if err := os.WriteFile(p, []byte("deb "+filepath.Base(p)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	debs := []poolDeb{
		{pkg: ResolvedPackage{Name: "hello", Version: "1.0", Arch: "amd64"}, path: hello},
		{pkg: ResolvedPackage{Name: "bzip2", Version: "1.0.8-6build2", Arch: "amd64"}, path: bzip},
	}

	written, skipped, err := pool.add(debs)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || skipped[0] != "bzip2=1.0.8-6build2" {
		t.Fatalf("skipped = %v, want the package the pool already has", skipped)
	}
	wantFiles := []string{
		"pool/main/h/hello/hello_1.0_amd64.deb",
		"dists/resolute/Release",
		"dists/resolute/main/binary-amd64/Packages",
		"dists/resolute/main/binary-amd64/Packages.gz",
	}
	for _, rel := range wantFiles {
		if _, err := os.Stat(filepath.Join(pool.stage, rel)); err != nil {
			t.Errorf("%s was not staged: %v", rel, err)
		}
	}
	if len(written) != len(wantFiles) {
		t.Errorf("written = %v", written)
	}

	index, err := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/main/binary-amd64/Packages"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(index), "Package: bzip2") || !strings.Contains(string(index), "Package: hello") {
		t.Fatalf("index must keep the old stanza and add the new one:\n%s", index)
	}
	if !strings.Contains(string(index), "Filename: pool/main/h/hello/hello_1.0_amd64.deb") {
		t.Errorf("new stanza has no Filename:\n%s", index)
	}

	gzData, err := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/main/binary-amd64/Packages.gz"))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Equal(plain, index) {
		t.Error("Packages.gz must decompress to Packages")
	}

	release, _ := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/Release"))
	if !strings.Contains(string(release), hexSHA256(index)) || !strings.Contains(string(release), hexSHA256(gzData)) {
		t.Errorf("Release does not carry the checksums of the new indexes:\n%s", release)
	}
}

// A file name carries no epoch: another version of a package the media has can have
// the very name of the media's file, and must not take its place.
func TestIsoPoolAddDoesNotReplaceAFileOfTheMedia(t *testing.T) {
	fakeDebControl(t)
	debControlFn = func(string) (string, error) {
		return "Package: bzip2\nVersion: 1:1.0.8-6build2\nArchitecture: amd64\n", nil
	}
	pool, debDir := poolFixture(t)
	bzip := filepath.Join(debDir, "bzip2_1.0.8-6build2_amd64.deb")
	if err := os.WriteFile(bzip, []byte("another build"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := pool.add([]poolDeb{{pkg: ResolvedPackage{Name: "bzip2", Version: "1:1.0.8-6build2", Arch: "amd64"}, path: bzip}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pool.stage, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb")); err == nil {
		t.Error("the media's file name was reused in the staging tree")
	}
	matches, _ := filepath.Glob(filepath.Join(pool.stage, "pool/main/b/bzip2/*_bzip2_1.0.8-6build2_amd64.deb"))
	if len(matches) != 1 {
		t.Fatalf("staged files = %v, want one with a distinct name", matches)
	}
	index, _ := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/main/binary-amd64/Packages"))
	if !strings.Contains(string(index), "Filename: pool/main/b/bzip2/"+filepath.Base(matches[0])) {
		t.Errorf("the stanza does not name the new file:\n%s", index)
	}
}

func TestIsoPoolAddRefusesAnInvalidPackageName(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	deb := filepath.Join(debDir, "x_1.0_amd64.deb")
	if err := os.WriteFile(deb, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "../../etc", "Bad Name"} {
		if _, _, err := pool.add([]poolDeb{{pkg: ResolvedPackage{Name: name, Version: "1", Arch: "amd64"}, path: deb}}); err == nil {
			t.Errorf("package name %q was accepted", name)
		}
	}
}

func TestIsoPoolAddWithNothingNewWritesNothing(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	bzip := filepath.Join(debDir, "bzip2_1.0.8-6build2_amd64.deb")
	if err := os.WriteFile(bzip, []byte("deb bzip2_1.0.8-6build2_amd64.deb"), 0o644); err != nil {
		t.Fatal(err)
	}
	written, skipped, err := pool.add([]poolDeb{{pkg: ResolvedPackage{Name: "bzip2", Version: "1.0.8-6build2", Arch: "amd64"}, path: bzip}})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("written = %v, skipped = %v, err = %v", written, skipped, err)
	}
	if entries, _ := os.ReadDir(pool.stage); len(entries) != 0 {
		t.Fatalf("the staging tree must stay empty, has %d entries", len(entries))
	}
}

func TestIsoPoolAddFailsWithoutAnIndex(t *testing.T) {
	pool := &isoPool{isoRoot: t.TempDir(), stage: t.TempDir(), suite: "resolute"}
	if _, _, err := pool.add(nil); err == nil || !strings.Contains(err.Error(), "pool index") {
		t.Fatalf("err = %v", err)
	}
}

func TestPoolSignerSignsAndExportsAKey(t *testing.T) {
	if ok, err := shell.IsCommandExist("gpg", shell.HostPath); err != nil || !ok {
		t.Skip("gpg is not installed")
	}
	s, err := newPoolSigner()
	if err != nil {
		t.Fatal(err)
	}
	home := s.home
	defer func() {
		s.close()
		if _, statErr := os.Stat(home); !os.IsNotExist(statErr) {
			t.Error("close must delete the key directory")
		}
	}()

	dir := t.TempDir()
	release := filepath.Join(dir, "Release")
	if err := os.WriteFile(release, []byte("Origin: test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sig := filepath.Join(dir, "Release.gpg")
	if err := s.signDetached(release, sig); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(sig)
	if !strings.HasPrefix(string(data), "-----BEGIN PGP SIGNATURE-----") {
		t.Fatalf("the signature must be ASCII-armored for apt, got %q", data[:min(len(data), 40)])
	}
	if _, err := shell.ExecCmd("gpg --homedir "+shell.QuoteArg(home)+" --verify "+shell.QuoteArg(sig)+" "+shell.QuoteArg(release),
		false, shell.HostPath, nil); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
	key, err := s.publicKey()
	if err != nil || !strings.Contains(key, "BEGIN PGP PUBLIC KEY BLOCK") {
		t.Fatalf("publicKey = %q, %v", key, err)
	}
}

// gzipOnlyPoolFixture is an Ubuntu 24.04 style pool: the Packages index exists only
// as Packages.gz, though the Release file lists both.
func gzipOnlyPoolFixture(t *testing.T, release string) (*isoPool, string) {
	t.Helper()
	pool, debDir := poolFixture(t)
	dir := filepath.Join(pool.isoRoot, "dists", "resolute", "main", "binary-amd64")
	if err := os.Remove(filepath.Join(dir, "Packages")); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(testPoolIndex))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Packages.gz"), gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if release != "" {
		if err := os.WriteFile(filepath.Join(pool.isoRoot, "dists", "resolute", "Release"), []byte(release), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return pool, debDir
}

func addHello(t *testing.T, pool *isoPool, debDir string) {
	t.Helper()
	hello := filepath.Join(debDir, "hello_1.0_amd64.deb")
	if err := os.WriteFile(hello, []byte("deb hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pool.add([]poolDeb{{pkg: ResolvedPackage{Name: "hello", Version: "1.0", Arch: "amd64"}, path: hello}}); err != nil {
		t.Fatal(err)
	}
}

func TestIsoPoolAddKeepsAGzipOnlyIndexGzipOnly(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := gzipOnlyPoolFixture(t, "")
	addHello(t, pool, debDir)

	idx := filepath.Join(pool.stage, "dists/resolute/main/binary-amd64")
	if _, err := os.Stat(filepath.Join(idx, "Packages")); !os.IsNotExist(err) {
		t.Errorf("the plain Packages must not be created on media that do not carry it: %v", err)
	}
	gzData, err := os.ReadFile(filepath.Join(idx, "Packages.gz"))
	if err != nil {
		t.Fatalf("Packages.gz was not staged: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !strings.Contains(string(plain), "Package: bzip2") || !strings.Contains(string(plain), "Package: hello") {
		t.Fatalf("the index must keep the old stanza and add the new one:\n%s", plain)
	}
	// Release lists the plain file too; its entry must not be left stale.
	release, _ := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/Release"))
	if !strings.Contains(string(release), hexSHA256(plain)) || !strings.Contains(string(release), hexSHA256(gzData)) {
		t.Errorf("Release does not carry the checksums of the new index:\n%s", release)
	}
	if strings.Contains(string(release), strings.Repeat("0", 64)) {
		t.Errorf("the plain Packages entry in Release is stale:\n%s", release)
	}
}

func TestIsoPoolAddWhenReleaseListsOnlyTheGzip(t *testing.T) {
	fakeDebControl(t)
	release := "Origin: Ubuntu\nSuite: resolute\nSHA256:\n " + strings.Repeat("1", 64) + " 31972 main/binary-amd64/Packages.gz\n"
	pool, debDir := gzipOnlyPoolFixture(t, release)
	addHello(t, pool, debDir)
	got, _ := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/Release"))
	if strings.Contains(string(got), "main/binary-amd64/Packages\n") {
		t.Errorf("an entry the Release did not have must not be added:\n%s", got)
	}
	if strings.Contains(string(got), strings.Repeat("1", 64)) {
		t.Errorf("the Packages.gz entry is stale:\n%s", got)
	}
}

func TestReadPoolIndexRejectsABrokenGzip(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Packages.gz"), []byte("not gzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readPoolIndex(dir, "Packages", true, true); err == nil {
		t.Fatal("a broken Packages.gz must be an error")
	}
	if _, _, err := readPoolIndex(dir, "nothing/Packages", true, true); err == nil {
		t.Fatal("a missing index must be an error")
	}
}

func TestPoolDebsFromPlanPairsEachPackageWithItsDownloadedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, f := range []string{"a_1_amd64.deb", "b_2_amd64.deb"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("deb"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := &ResolutionPlan{
		DownloadDir: dir,
		ToInstall: []ResolvedPackage{
			{Name: "b", Version: "2", URL: "https://example.test/pool/b_2_amd64.deb"},
			{Name: "a", Version: "1", URL: "https://example.test/pool/a_1_amd64.deb"},
		},
	}
	debs, err := poolDebsFromPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(debs) != 2 || debs[0].pkg.Name != "b" || debs[0].path != filepath.Join(dir, "b_2_amd64.deb") || debs[1].path != filepath.Join(dir, "a_1_amd64.deb") {
		t.Fatalf("debs = %+v, want the plan's order with each file's path", debs)
	}

	// A package whose file was not downloaded stops the build.
	plan.ToInstall = append(plan.ToInstall, ResolvedPackage{Name: "c", Version: "3", URL: "https://example.test/pool/c_3_amd64.deb"})
	if _, err := poolDebsFromPlan(plan); err == nil {
		t.Fatal("a missing downloaded file was accepted")
	}
	if debs, err := poolDebsFromPlan(&ResolutionPlan{}); err != nil || len(debs) != 0 {
		t.Fatalf("an empty plan gave %v, %v", debs, err)
	}
}

// writeDeb writes a downloaded deb and returns the poolDeb for it.
func writeDeb(t *testing.T, dir, name, version, content string) poolDeb {
	t.Helper()
	p := filepath.Join(dir, name+"_"+version+"_amd64.deb")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return poolDeb{pkg: ResolvedPackage{Name: name, Version: version, Arch: "amd64"}, path: p}
}

// A package the media lists is skipped only when its file is the verified download.
func TestIsoPoolAddRefusesAMediaFileThatIsNotTheDownload(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	d := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "not the bytes on the media")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("err = %v, want the differing archive refused", err)
	}
	// The same bytes are skipped.
	d = writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, skipped, err := pool.add([]poolDeb{d}); err != nil || len(skipped) != 1 {
		t.Fatalf("skipped = %v, err = %v", skipped, err)
	}
}

func TestIsoPoolAddRefusesAListedPackageWhoseFileIsMissing(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.Remove(filepath.Join(pool.isoRoot, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "not on the media") {
		t.Fatalf("err = %v", err)
	}
}

func TestIsoPoolAddRefusesAListedPackageWithoutAFilename(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	index := strings.Replace(testPoolIndex, "Filename: pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb\n", "", 1)
	if err := os.WriteFile(filepath.Join(pool.isoRoot, "dists/resolute", poolIndexRelPath), []byte(index), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "without a Filename") {
		t.Fatalf("err = %v", err)
	}
}

// When both the file name and the distinct name are taken on the media, the new
// package cannot be added without replacing one of them.
func TestIsoPoolAddRefusesWhenTheDistinctNameIsTakenToo(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	d := writeDeb(t, debDir, "hello", "1.0", "a new build")
	_, sha, _, err := debChecksums(d.path)
	if err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/main/h/hello/"+filepath.Base(d.path), "an unindexed file")
	putOnMedia(t, pool.isoRoot, "pool/main/h/hello/"+sha[:12]+"_"+filepath.Base(d.path), "another unindexed file")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "without replacing") {
		t.Fatalf("err = %v, want the taken name refused", err)
	}
	if entries, _ := os.ReadDir(pool.stage); len(entries) != 0 {
		t.Errorf("something was staged: %v", entries)
	}
}

// An index in another component lists packages too.
func TestIsoPoolAddFindsAPackageInAnotherComponent(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	restricted := filepath.Join(pool.isoRoot, "dists/resolute/restricted/binary-amd64")
	if err := os.MkdirAll(restricted, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(restricted, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")

	same := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")
	written, skipped, err := pool.add([]poolDeb{same})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the package skipped, not added to main again", written, skipped, err)
	}
	differs := writeDeb(t, debDir, "nvidia-thing", "2.0", "other bytes")
	if _, _, err := pool.add([]poolDeb{differs}); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("err = %v, want the differing archive of the other component refused", err)
	}
}

// apt prefers xz to gzip and uses pdiffs; the Release file must not keep describing
// the old package list through them.
func TestIsoPoolAddDropsTheIndexFormsItDoesNotRewrite(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	release := testPoolRelease + ` 3333333333333333333333333333333333333333333333333333333333333333            20000 main/binary-amd64/Packages.xz
 4444444444444444444444444444444444444444444444444444444444444444              500 main/binary-amd64/Packages.diff/Index
 5555555555555555555555555555555555555555555555555555555555555555            10000 restricted/binary-amd64/Packages.xz
`
	if err := os.WriteFile(filepath.Join(pool.isoRoot, "dists/resolute/Release"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	if _, _, err := pool.add([]poolDeb{d}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(pool.stage, "dists/resolute/Release"))
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"main/binary-amd64/Packages.xz", "main/binary-amd64/Packages.diff/Index"} {
		if strings.Contains(string(got), gone) {
			t.Errorf("Release still lists %s:\n%s", gone, got)
		}
	}
	for _, kept := range []string{"main/binary-amd64/Packages\n", "main/binary-amd64/Packages.gz", "restricted/binary-amd64/Packages.xz"} {
		if !strings.Contains(string(got), kept) {
			t.Errorf("Release lost %q:\n%s", kept, got)
		}
	}
}

// An InRelease on the media matters only when the index has to change: a package that
// is already there as the verified archive needs no change.
func TestIsoPoolAddAcceptsAnInReleaseWhenNothingIsStaged(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.WriteFile(filepath.Join(pool.isoRoot, "dists/resolute/InRelease"), []byte(testPoolRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	same := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, skipped, err := pool.add([]poolDeb{same}); err != nil || len(skipped) != 1 {
		t.Fatalf("skipped = %v, err = %v; want the identical archive skipped", skipped, err)
	}
	fresh := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	if _, _, err := pool.add([]poolDeb{fresh}); err == nil || !strings.Contains(err.Error(), "InRelease") {
		t.Fatalf("err = %v, want the InRelease refused once the index must change", err)
	}
}

// A suite alias (stable) is a link on the media; new files laid at its path would hide it.
func TestIsoPoolAddRefusesASuiteThatIsALink(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	dists := filepath.Join(pool.isoRoot, "dists")
	if err := os.Rename(filepath.Join(dists, "resolute"), filepath.Join(dists, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dists, "resolute")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Fatalf("err = %v, want the linked suite refused", err)
	}
}

// A link at any directory of the index's path would be hidden by the new files.
func TestIsoPoolAddRefusesALinkAtAnyDirectoryOfTheIndexPath(t *testing.T) {
	for _, linked := range []string{"dists", "dists/resolute/main", "dists/resolute/main/binary-amd64"} {
		t.Run(linked, func(t *testing.T) {
			fakeDebControl(t)
			pool, debDir := poolFixture(t)
			real := filepath.Join(pool.isoRoot, linked)
			moved := real + "-real"
			if err := os.Rename(real, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(moved), real); err != nil {
				t.Fatal(err)
			}
			d := writeDeb(t, debDir, "hello", "1.0", "deb hello")
			if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "is a link") {
				t.Fatalf("err = %v, want the link at %s refused", err, linked)
			}
		})
	}
}

// The tools that staging needs are checked only when something is staged.
func TestIsoPoolAddRunsTheStagingCheckOnlyWhenSomethingIsStaged(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	calls := 0
	pool.beforeStage = func() error { calls++; return nil }
	same := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, _, err := pool.add([]poolDeb{same}); err != nil || calls != 0 {
		t.Fatalf("calls = %d, err = %v; want no check when every archive is on the media", calls, err)
	}
	fresh := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	if _, _, err := pool.add([]poolDeb{fresh}); err != nil || calls != 1 {
		t.Fatalf("calls = %d, err = %v; want one check before the first archive", calls, err)
	}
	pool2, debDir2 := poolFixture(t)
	pool2.beforeStage = func() error { return errors.New("dpkg-deb is missing") }
	if _, _, err := pool2.add([]poolDeb{writeDeb(t, debDir2, "hello", "1.0", "deb hello")}); err == nil || !strings.Contains(err.Error(), "dpkg-deb") {
		t.Fatalf("err = %v, want the failed check to stop the staging", err)
	}
	if entries, _ := os.ReadDir(pool2.stage); len(entries) != 0 {
		t.Errorf("something was staged: %v", entries)
	}
}

// Archives go to the directory the index lists them in; a link there would be hidden.
func TestIsoPoolAddRefusesALinkInTheArchiveDirectory(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	hdir := filepath.Join(pool.isoRoot, "pool/main/h")
	if err := os.MkdirAll(filepath.Dir(hdir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hdir+"-real", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("h-real", hdir); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Fatalf("err = %v, want the linked archive directory refused", err)
	}
}

// A package found only in a component the media's sources do not offer is not installable
// offline, so it is not taken for being there already.
func TestIsoPoolAddDoesNotCountAComponentTheMediaDoesNotOffer(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	restricted := filepath.Join(pool.isoRoot, "dists/resolute/restricted/binary-amd64")
	if err := os.MkdirAll(restricted, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(restricted, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")
	d := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")

	pool.components = []string{"main"} // the media's source reads main only
	written, skipped, err := pool.add([]poolDeb{d})
	if err != nil || len(skipped) != 0 || len(written) == 0 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the package staged in main", written, skipped, err)
	}
}

func TestIsoPoolAddDoesNotCountMainWhenTheMediaDoesNotOfferIt(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	pool.components = []string{"restricted"}
	same := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	_, skipped, err := pool.add([]poolDeb{same})
	if err != nil || len(skipped) != 0 {
		t.Fatalf("skipped = %v, err = %v; the package of main is not installable when main is not offered", skipped, err)
	}
}

// A media that offers only restricted needs no index of main when every archive is
// already on it.
func TestIsoPoolAddNeedsNoMainIndexWhenNothingIsStaged(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.RemoveAll(filepath.Join(pool.isoRoot, "dists/resolute/main")); err != nil {
		t.Fatal(err)
	}
	restricted := filepath.Join(pool.isoRoot, "dists/resolute/restricted/binary-amd64")
	if err := os.MkdirAll(restricted, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(restricted, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")
	d := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")

	pool.components = []string{"restricted"}
	written, skipped, err := pool.add([]poolDeb{d})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the archive skipped without reading main", written, skipped, err)
	}
}

// A component that is a link to another directory of the media is read through for
// the packages it carries.
func TestIsoPoolAddFollowsAComponentLink(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.RemoveAll(filepath.Join(pool.isoRoot, "dists/resolute/main")); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(pool.isoRoot, "dists/resolute/restricted-real/binary-amd64")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(real, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("restricted-real", filepath.Join(pool.isoRoot, "dists/resolute/restricted")); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")
	d := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")

	pool.components = []string{"restricted"}
	written, skipped, err := pool.add([]poolDeb{d})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the archive found through the link", written, skipped, err)
	}
}

// A component that links to main would serve the rewritten index with the old checksum.
func TestIsoPoolAddRefusesAComponentThatLinksToMain(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.Symlink("main", filepath.Join(pool.isoRoot, "dists/resolute/restricted")); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(pool.isoRoot, "dists/resolute/Release")
	data, err := os.ReadFile(release)
	if err != nil {
		t.Fatal(err)
	}
	// Release lists the index through the link, as it does on media that ship one.
	if err := os.WriteFile(release, append(data, []byte("SHA256:\n 00 0 restricted/binary-amd64/Packages\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("err = %v, want the alias of main refused", err)
	}
}

// An alias reached through more than one link, or a link inside a component directory, is
// found by what Release lists, not by the names of the components.
func TestIsoPoolAddRefusesAnIndexOfReleaseThatLeadsToTheRewrittenOne(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	if err := os.MkdirAll(filepath.Join(suite, "restricted"), 0o755); err != nil {
		t.Fatal(err)
	}
	// restricted/binary-amd64 -> ../main/binary-amd64, and a second link in front of it.
	if err := os.Symlink("../main/binary-amd64", filepath.Join(suite, "restricted", "binary-amd64")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("restricted", filepath.Join(suite, "multiverse")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(suite, "Release"))
	if err != nil {
		t.Fatal(err)
	}
	extra := "SHA256:\n 00 0 multiverse/binary-amd64/Packages\n"
	if err := os.WriteFile(filepath.Join(suite, "Release"), append(data, []byte(extra)...), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("err = %v, want the alias refused", err)
	}
}

// The installer reads an absolute link from its own root, not from the media: an index
// behind one lists nothing that is installable offline, so its packages are staged.
func TestIsoPoolAddDoesNotCountAnIndexBehindAnAbsoluteLink(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	real := filepath.Join(t.TempDir(), "Packages")
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(real, []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(pool.isoRoot, "dists/resolute/restricted/binary-amd64")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "Packages")); err != nil {
		t.Fatal(err)
	}
	putOnMedia(t, pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")
	d := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")
	written, skipped, err := pool.add([]poolDeb{d})
	if err != nil || len(skipped) != 0 || len(written) == 0 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the package staged", written, skipped, err)
	}
}

// Two listed indexes that share a file, without either passing through the name the overlay
// replaces, are not affected by replacing it.
func TestIsoPoolAddAllowsIndexesThatOnlyShareAFile(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	shared := filepath.Join(suite, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(suite, "main/binary-amd64/Packages"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "Packages"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(suite, "main/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../shared/Packages", filepath.Join(suite, "main/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(suite, "restricted/binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../shared/Packages", filepath.Join(suite, "restricted/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	rel, err := os.ReadFile(filepath.Join(suite, "Release"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "Release"), append(rel, []byte("SHA256:\n 00 0 restricted/binary-amd64/Packages\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err != nil && strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("an index that only shares the file was refused: %v", err)
	}
}

func TestWalkMedia(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "a", "rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(root, "a", "abs")); err != nil {
		t.Fatal(err)
	}
	visited, abs := walkMedia(root, "a/rel/x")
	if abs || strings.Join(visited, " ") != "a a/rel a/real a/real/x" {
		t.Errorf("visited = %v, abs = %v", visited, abs)
	}
	if _, abs := walkMedia(root, "a/abs/x"); !abs {
		t.Error("an absolute link was not reported")
	}
}

// An absolute link into /cdrom leads to a file of the media, and is followed; any other
// absolute link is not.
func TestWalkMediaFollowsAbsoluteLinksIntoCdrom(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dists", "s", "main"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/s/main", filepath.Join(root, "dists", "s", "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/s/missing/../main", filepath.Join(root, "dists", "s", "unclean")); err != nil {
		t.Fatal(err)
	}
	visited, abs := walkMedia(root, "dists/s/alias/x")
	if abs || !slices.Contains(visited, "dists/s/main/x") {
		t.Errorf("visited = %v, abs = %v; want the link followed into the media", visited, abs)
	}
	if _, abs := walkMedia(root, "dists/s/unclean/x"); !abs {
		t.Error("a link that is not a plain path was followed")
	}
}

func TestIsoPoolAddRefusesAnIndexLinkedThroughCdrom(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	if err := os.MkdirAll(filepath.Join(suite, "restricted/binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/resolute/main/binary-amd64/Packages", filepath.Join(suite, "restricted/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	rel, _ := os.ReadFile(filepath.Join(suite, "Release"))
	if err := os.WriteFile(filepath.Join(suite, "Release"), append(rel, []byte("SHA256:\n 00 0 restricted/binary-amd64/Packages\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("err = %v, want the alias refused", err)
	}
}

// Another suite of the media that goes through a replaced file is refused too: its own
// signed checksums would be stale for it.
func TestIsoPoolAddRefusesAnotherSuiteThatLinksToTheRewrittenIndex(t *testing.T) {
	fakeDebControl(t)
	for name, setup := range map[string]func(t *testing.T, other, suite string){
		"index": func(t *testing.T, other, suite string) {
			if err := os.MkdirAll(filepath.Join(other, "main/binary-amd64"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../../../resolute/main/binary-amd64/Packages", filepath.Join(other, "main/binary-amd64/Packages")); err != nil {
				t.Fatal(err)
			}
			rel := "Origin: x\nSHA256:\n 00 0 main/binary-amd64/Packages\n"
			if err := os.WriteFile(filepath.Join(other, "Release"), []byte(rel), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"release": func(t *testing.T, other, suite string) {
			if err := os.Symlink("../resolute/Release", filepath.Join(other, "Release")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, debDir := poolFixture(t)
			suite := filepath.Join(pool.isoRoot, "dists/resolute")
			other := filepath.Join(pool.isoRoot, "dists/resolute-updates")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			setup(t, other, suite)
			d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
			if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
				t.Fatalf("err = %v, want the other suite's link refused", err)
			}
		})
	}
}

// A package whose file is behind an absolute link cannot be checked against the download.
func TestIsoPoolAddRefusesAnArchiveBehindAnAbsoluteLink(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	real := filepath.Join(t.TempDir(), "bzip2.deb")
	if err := os.WriteFile(real, []byte("deb bzip2_1.0.8-6build2_amd64.deb"), 0o644); err != nil {
		t.Fatal(err)
	}
	onMedia := filepath.Join(pool.isoRoot, "pool/main/b/bzip2/bzip2_1.0.8-6build2_amd64.deb")
	if err := os.Remove(onMedia); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, onMedia); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "bzip2", "1.0.8-6build2", "deb bzip2_1.0.8-6build2_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "installer reads from its own root") {
		t.Fatalf("err = %v, want the archive refused", err)
	}
}

// An InRelease that is a link is an InRelease: it is not followed to see whether it leads
// anywhere.
func TestIsoPoolAddRefusesAnInReleaseThatIsALink(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.Symlink("/cdrom/dists/resolute/Release", filepath.Join(pool.isoRoot, "dists/resolute/InRelease")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "InRelease") {
		t.Fatalf("err = %v, want the InRelease refused", err)
	}
}

// A link into /cdrom is read where the installer reads it: both the index and the archive
// behind one are those of the media.
func TestIsoPoolAddReadsThroughLinksIntoCdrom(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	if err := os.RemoveAll(filepath.Join(suite, "main")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(suite, "restricted-real/binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(suite, "restricted-real/binary-amd64/Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(suite, "restricted"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/resolute/restricted-real/binary-amd64", filepath.Join(suite, "restricted/binary-amd64")); err != nil {
		t.Fatal(err)
	}
	// The archive is behind a link into /cdrom as well.
	putOnMedia(t, pool.isoRoot, "pool/real/nvidia-thing_2.0_amd64.deb", "deb nvidia-thing_2.0_amd64.deb")
	if err := os.MkdirAll(filepath.Join(pool.isoRoot, "pool/restricted/n/nvidia-thing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/pool/real/nvidia-thing_2.0_amd64.deb", filepath.Join(pool.isoRoot, "pool/restricted/n/nvidia-thing/nvidia-thing_2.0_amd64.deb")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "nvidia-thing", "2.0", "deb nvidia-thing_2.0_amd64.deb")
	pool.components = []string{"restricted"}
	written, skipped, err := pool.add([]poolDeb{d})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("written = %v, skipped = %v, err = %v; want the package found through the links", written, skipped, err)
	}
}

// A suite that publishes only a clear-signed InRelease is scanned through the entries of
// that file.
func TestIsoPoolAddScansTheInReleaseOfAnotherSuite(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	other := filepath.Join(pool.isoRoot, "dists/resolute-updates")
	if err := os.MkdirAll(filepath.Join(other, "main/binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../resolute/main/binary-amd64/Packages", filepath.Join(other, "main/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	signed := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nOrigin: x\nSHA256:\n 00 0 main/binary-amd64/Packages\n-----BEGIN PGP SIGNATURE-----\n\nFAKE\n-----END PGP SIGNATURE-----\n"
	if err := os.WriteFile(filepath.Join(other, "InRelease"), []byte(signed), 0o644); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("err = %v, want the link of the other suite refused", err)
	}
}

// A path through a component that is missing leads nowhere: missing/../x is not x.
func TestCanonicalMediaPathStopsAtAMissingComponent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dists"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dists", "real.deb"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plain"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := canonicalMediaPath(root, "dists/real.deb"); !ok || got != "dists/real.deb" {
		t.Errorf("plain path = %q, %v", got, ok)
	}
	if got, ok := canonicalMediaPath(root, "dists/missing/../real.deb"); ok {
		t.Errorf("a path through a missing component was accepted as %q", got)
	}
	if got, ok := canonicalMediaPath(root, "plain/../dists/real.deb"); ok {
		t.Errorf("a path through a file was accepted as %q", got)
	}
	visited, _ := walkMedia(root, "dists/missing/../real.deb")
	if !slices.Contains(visited, "dists") {
		t.Errorf("visited = %v, want the names examined before the break", visited)
	}
}

// The plain index and the gzip are two files: a path that leads nowhere for the form that
// is not used must not hide the other.
func TestReadPoolIndexTriesPlainAndGzipIndependently(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Packages"), []byte("Package: a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/missing", filepath.Join(root, "Packages.gz")); err != nil {
		t.Fatal(err)
	}
	data, plain, err := readPoolIndex(root, "Packages", true, true)
	if err != nil || !plain || string(data) != "Package: a\n" {
		t.Fatalf("plain index with a bad gzip link: %q %v %v", data, plain, err)
	}

	gzRoot := t.TempDir()
	if err := os.Symlink("/etc/missing", filepath.Join(gzRoot, "Packages")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("Package: b\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gzRoot, "Packages.gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	data, plain, err = readPoolIndex(gzRoot, "Packages", true, true)
	if err != nil || plain || string(data) != "Package: b\n" {
		t.Fatalf("gzip index with a bad plain link: %q %v %v", data, plain, err)
	}
	if _, _, err := readPoolIndex(t.TempDir(), "Packages", true, true); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no index: err = %v, want ErrNotExist", err)
	}
}

// Another suite whose Release file is a link into /cdrom is read where it leads, so the
// entries it lists are checked for aliases of the rewritten files.
func TestCheckSuiteFilesReadsAReleaseLinkedThroughCdrom(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	other := filepath.Join(pool.isoRoot, "dists/other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pool.isoRoot, "dists/shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The Release that "other" publishes lists main/binary-amd64/Packages, which is a link
	// to the index the overlay rewrites.
	shared := "SHA256:\n 00 0 main/binary-amd64/Packages\n"
	if err := os.WriteFile(filepath.Join(pool.isoRoot, "dists/shared/Release"), []byte(shared), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/shared/Release", filepath.Join(other, "Release")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(other, "main/binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/resolute/main/binary-amd64/Packages", filepath.Join(other, "main/binary-amd64/Packages")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "which the overlay rewrites") {
		t.Fatalf("err = %v, want the alias refused", err)
	}
}

// A component that is a link into /cdrom leads to a directory of the media, and its index
// is read, as apt reads it.
func TestOtherComponentPackagesFollowsAComponentLinkedThroughCdrom(t *testing.T) {
	pool, _ := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	real := filepath.Join(suite, "universe/binary-amd64")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/universe/n/nvidia-thing/nvidia-thing_2.0_amd64.deb\n\n"
	if err := os.WriteFile(filepath.Join(real, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/resolute/universe", filepath.Join(suite, "restricted")); err != nil {
		t.Fatal(err)
	}
	pool.components = []string{"restricted"}
	got, err := pool.otherComponentPackages()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[packageKey("nvidia-thing", "2.0", "amd64")]; !ok {
		t.Errorf("packages = %v, want nvidia-thing from the linked component", got)
	}
}

// At the root of the media, .. leaves /cdrom: such a path leads to no file of the media.
func TestCanonicalMediaPathRefusesDotDotAtTheRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../x", "a/../../x"} {
		if got, ok := canonicalMediaPath(root, rel); ok {
			t.Errorf("%s was accepted as %q", rel, got)
		}
	}
	if got, ok := canonicalMediaPath(root, "a/../x"); !ok || got != "x" {
		t.Errorf("a/../x = %q, %v", got, ok)
	}
}

// The suite's Release says which index forms exist for apt: a plain file it does not list
// is not read.
func TestReadIndexOfReadsOnlyTheFormsTheReleaseLists(t *testing.T) {
	pool, _ := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("Package: from-gz\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "main/binary-amd64/Packages"), []byte("Package: unlisted-plain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "main/binary-amd64/Packages.gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	release := "SHA256:\n " + strings.Repeat("0", 64) + " 1 main/binary-amd64/Packages.gz\n"
	if err := os.WriteFile(filepath.Join(suite, "Release"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	data, plain, err := pool.readIndexOf("main/binary-amd64/Packages", "dists/resolute/main/binary-amd64/Packages")
	if err != nil || plain || string(data) != "Package: from-gz\n" {
		t.Fatalf("read %q plain=%v err=%v, want the listed gzip", data, plain, err)
	}
}

// A Release file of another suite that exists but cannot be read stops the build: what it
// links to cannot be checked.
func TestIsoPoolAddRefusesAnUnreadableReleaseOfAnotherSuite(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	if err := os.MkdirAll(filepath.Join(pool.isoRoot, "dists/other/Release"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	if _, _, err := pool.add([]poolDeb{d}); err == nil || !strings.Contains(err.Error(), "dists/other/Release") {
		t.Fatalf("err = %v, want the unreadable Release named", err)
	}
}

// apt prefers InRelease to Release: the index forms it lists decide what is read.
func TestReadIndexOfPrefersInRelease(t *testing.T) {
	pool, _ := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("Package: from-gz\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "main/binary-amd64/Packages.gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	// Release lists the plain index; InRelease lists only the gzip.
	inRelease := "SHA256:\n " + strings.Repeat("0", 64) + " 1 main/binary-amd64/Packages.gz\n"
	if err := os.WriteFile(filepath.Join(suite, "InRelease"), []byte(inRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	data, plain, err := pool.readIndexOf("main/binary-amd64/Packages", "dists/resolute/main/binary-amd64/Packages")
	if err != nil || plain || string(data) != "Package: from-gz\n" {
		t.Fatalf("read %q plain=%v err=%v, want the gzip InRelease lists", data, plain, err)
	}
}

// An index the suite does not list is not there, and one listed only as xz is an error
// that says so, rather than a leftover plain file being read.
func TestReadIndexOfWithoutAListedForm(t *testing.T) {
	pool, _ := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	release := "SHA256:\n " + strings.Repeat("0", 64) + " 1 main/binary-amd64/Packages.xz\n"
	if err := os.WriteFile(filepath.Join(suite, "Release"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := pool.readIndexOf("main/binary-amd64/Packages", "dists/resolute/main/binary-amd64/Packages")
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "Packages.xz") {
		t.Errorf("xz only: err = %v", err)
	}
	_, _, err = pool.readIndexOf("universe/binary-amd64/Packages", "dists/resolute/universe/binary-amd64/Packages")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("unlisted: err = %v, want ErrNotExist", err)
	}
}

// A link to a path with a trailing slash needs a directory, and /cdrom/./x is x.
func TestWalkMediaTrailingSlashAndDotComponents(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dists", "r", "main"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.deb"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"slash": "a.deb/", "dot": "a.deb/.", "ok": "/cdrom/./dists/r/./main", "missing": "/cdrom/dists/x/../r"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"slash", "dot", "missing"} {
		if got, ok := canonicalMediaPath(root, name); ok {
			t.Errorf("%s was accepted as %q", name, got)
		}
	}
	if got, ok := canonicalMediaPath(root, "ok"); !ok || got != "dists/r/main" {
		t.Errorf("ok = %q, %v", got, ok)
	}
}

// A package file name taken by a link into /cdrom is taken: the link is not followed.
func TestPoolFileExistsCountsALink(t *testing.T) {
	pool, _ := poolFixture(t)
	dir := filepath.Join(pool.isoRoot, "pool/main/h/hello")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/pool/main/elsewhere.deb", filepath.Join(dir, "hello_1.0_amd64.deb")); err != nil {
		t.Fatal(err)
	}
	if !pool.poolFileExists("pool/main/h/hello/hello_1.0_amd64.deb") {
		t.Error("a link at the name was not counted as taken")
	}
	if pool.poolFileExists("pool/main/h/hello/hello_2.0_amd64.deb") {
		t.Error("a free name was counted as taken")
	}
}

// The suite directory can itself be a link into /cdrom: its components are found.
func TestOtherComponentPackagesFollowsASuiteLinkedThroughCdrom(t *testing.T) {
	pool, _ := poolFixture(t)
	dists := filepath.Join(pool.isoRoot, "dists")
	real := filepath.Join(dists, "resolute", "restricted/binary-amd64")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	stanza := "Package: nvidia-thing\nVersion: 2.0\nArchitecture: amd64\nFilename: pool/restricted/n/x.deb\n\n"
	if err := os.WriteFile(filepath.Join(real, "Packages"), []byte(stanza), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/dists/resolute", filepath.Join(dists, "stable")); err != nil {
		t.Fatal(err)
	}
	pool.suite = "stable"
	got, err := pool.otherComponentPackages()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[packageKey("nvidia-thing", "2.0", "amd64")]; !ok {
		t.Errorf("packages = %v, want the linked suite's components read", got)
	}
}

// A Release file that is a link into /cdrom is read where it leads when the index is
// rewritten, not under a path inside the mounted ISO.
func TestIsoPoolAddRewritesAReleaseLinkedThroughCdrom(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	suite := filepath.Join(pool.isoRoot, "dists/resolute")
	if err := os.MkdirAll(filepath.Join(pool.isoRoot, "metadata"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(suite, "Release"), filepath.Join(pool.isoRoot, "metadata/Release")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/cdrom/metadata/Release", filepath.Join(suite, "Release")); err != nil {
		t.Fatal(err)
	}
	d := writeDeb(t, debDir, "hello", "2.10", "deb hello_2.10_amd64.deb")
	written, _, err := pool.add([]poolDeb{d})
	if err != nil || len(written) == 0 {
		t.Fatalf("written = %v, err = %v", written, err)
	}
}

func TestCheckDebMatchesPlan(t *testing.T) {
	pkg := ResolvedPackage{Name: "hello", Version: "1:2.10-1", Arch: "amd64"}
	tests := []struct {
		name    string
		control string
		pkg     ResolvedPackage
		pool    string
		want    string // part of the error; empty for none
	}{
		{"matching", "Package: hello\nVersion: 1:2.10-1\nArchitecture: amd64\n", pkg, "amd64", ""},
		{"field names are not case sensitive", "package: hello\nversion: 1:2.10-1\narchitecture: amd64\n", pkg, "amd64", ""},
		{"a field of a continuation line is not a field", "Description: x\n Package: other\nPackage: hello\nVersion: 1:2.10-1\nArchitecture: amd64\n", pkg, "amd64", ""},
		{"architecture all", "Package: hello\nVersion: 1:2.10-1\nArchitecture: all\n", ResolvedPackage{Name: "hello", Version: "1:2.10-1", Arch: "all"}, "amd64", ""},
		{"no planned architecture", "Package: hello\nVersion: 1:2.10-1\nArchitecture: amd64\n", ResolvedPackage{Name: "hello", Version: "1:2.10-1"}, "amd64", ""},
		{"another name", "Package: goodbye\nVersion: 1:2.10-1\nArchitecture: amd64\n", pkg, "amd64", "package"},
		{"another version", "Package: hello\nVersion: 2.10-1\nArchitecture: amd64\n", pkg, "amd64", "version"},
		{"another architecture", "Package: hello\nVersion: 1:2.10-1\nArchitecture: arm64\n", pkg, "amd64", "architecture"},
		{"no planned architecture, foreign deb", "Package: hello\nVersion: 1:2.10-1\nArchitecture: arm64\n", ResolvedPackage{Name: "hello", Version: "1:2.10-1"}, "amd64", "pool serves"},
		{"no fields", "", pkg, "amd64", "package"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkDebMatchesPlan(tt.control, tt.pkg, tt.pool)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one about the %s", err, tt.want)
			}
		})
	}
}

// An archive that is not the planned package is refused before anything is staged, so the
// index never offers metadata the installer's request does not match.
func TestIsoPoolAddRefusesAnArchiveThatIsNotThePlannedPackage(t *testing.T) {
	fakeDebControl(t)
	pool, debDir := poolFixture(t)
	d := writeDeb(t, debDir, "hello", "1.0", "deb hello")
	d.pkg.Version = "2.0" // the plan asks for another version than the archive has
	_, _, err := pool.add([]poolDeb{d})
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("add = %v, want the version mismatch to be refused", err)
	}
	if _, serr := os.Stat(filepath.Join(pool.stage, "pool")); !os.IsNotExist(serr) {
		t.Errorf("a package was staged: %v", serr)
	}
}
