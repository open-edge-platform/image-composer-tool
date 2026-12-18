package debutils

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

func fakeVerifiedDownload(t *testing.T, content map[string]string, seen *[]network.VerifiedDownload) {
	t.Helper()
	orig := verifiedDownloadFn
	t.Cleanup(func() { verifiedDownloadFn = orig })
	verifiedDownloadFn = func(_ context.Context, d network.VerifiedDownload, dst string) error {
		*seen = append(*seen, d)
		// Created exclusively, like the real downloader: a name used twice must fail here too.
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(content[filepath.Base(dst)])
		return err
	}
}

func TestPrepareLocalDownloadsAddsADebWithItsTokenAndHeaders(t *testing.T) {
	t.Setenv("ICT_TEST_TOKEN", "tok")
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"dev_1_amd64.deb": "deb"}, &seen)
	repo := t.TempDir()

	err := PrepareLocalDownloads(repo, []config.PackageDownload{{
		URL: "https://api.example.com/contents/dev_1_amd64.deb?ref=abc", SHA256: strings.Repeat("a", 64),
		TokenEnv: "ICT_TEST_TOKEN", Headers: map[string]string{"Accept": "application/vnd.github.raw"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Token != "tok" || seen[0].Headers["Accept"] == "" || seen[0].SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("download spec = %+v", seen)
	}
	if _, err := os.Stat(filepath.Join(repo, "dev_1_amd64.deb")); err != nil {
		t.Errorf("the deb was not added to the repository: %v", err)
	}
}

func TestPrepareLocalDownloadsFailsWithoutTheTokenVariable(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, nil, &seen)
	os.Unsetenv("ICT_TEST_TOKEN_UNSET")
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{
		URL: "https://x.example.com/a.deb?secret=1", SHA256: strings.Repeat("a", 64), TokenEnv: "ICT_TEST_TOKEN_UNSET",
	}})
	if err == nil || !strings.Contains(err.Error(), "ICT_TEST_TOKEN_UNSET") || !strings.Contains(err.Error(), "sudo -E") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret=1") {
		t.Errorf("a query string must not be in the message: %v", err)
	}
	if len(seen) != 0 {
		t.Error("no request may be made without the token")
	}
}

func tarGzOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestPrepareLocalDownloadsRejectsAnArchiveWithoutDebs(t *testing.T) {
	var seen []network.VerifiedDownload
	// A well-formed archive that holds no package.
	fakeVerifiedDownload(t, map[string]string{"x.tar.gz": tarGzOf(t, map[string]string{"README": "no packages here"})}, &seen)
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/x.tar.gz", SHA256: strings.Repeat("b", 64)}})
	if err == nil || !strings.Contains(err.Error(), "no .deb files") {
		t.Fatalf("err = %v, want the archive without packages to be refused", err)
	}
}

func TestPrepareLocalDownloadsRejectsAFileThatIsNotADeb(t *testing.T) {
	var seen []network.VerifiedDownload
	// Neither a .deb nor an archive: nothing is added, and the build must say so
	// instead of carrying on with a repository that lacks the package.
	fakeVerifiedDownload(t, map[string]string{"notes.txt": "hello"}, &seen)
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/notes.txt", SHA256: strings.Repeat("b", 64)}})
	if err == nil {
		t.Fatal("a download that adds no package must fail the build")
	}
}

func TestPrepareLocalDownloadsRejectsAnUnreadableArchive(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"x.tar.gz": "not a tar"}, &seen)
	if err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/x.tar.gz", SHA256: strings.Repeat("b", 64)}}); err == nil {
		t.Fatal("want an error for an archive that cannot be read")
	}
}

func TestPrepareLocalDownloadsReadsTheCACert(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"a.deb": "d"}, &seen)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, []byte("PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/a.deb", SHA256: strings.Repeat("c", 64), CACert: ca}}); err != nil {
		t.Fatal(err)
	}
	if string(seen[0].CACertPEM) != "PEM" {
		t.Errorf("CACertPEM = %q", seen[0].CACertPEM)
	}
	if err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/a.deb", SHA256: strings.Repeat("c", 64), CACert: "/nonexistent/ca.pem"}}); err == nil {
		t.Error("a missing caCert file must fail")
	}
}

func TestPrepareLocalDownloadsKeepsTwoURLsWithTheSameFileName(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"pkg.tar.gz": tarGzOf(t, map[string]string{"a_1_amd64.deb": "a"})}, &seen)
	repo := t.TempDir()
	// Both URLs end in pkg.tar.gz: the second must not fail on the file the first left.
	err := PrepareLocalDownloads(repo, []config.PackageDownload{
		{URL: "https://a.example.com/pkg.tar.gz", SHA256: strings.Repeat("a", 64)},
		{URL: "https://b.example.com/pkg.tar.gz", SHA256: strings.Repeat("b", 64)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("downloads = %d, want 2", len(seen))
	}
}

func TestPrepareLocalDownloadsNeverWritesThroughALinkInTheRepository(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{
		"a_1_amd64.deb": "from the deb download",
		"x.tar.gz":      tarGzOf(t, map[string]string{"sub/b_1_amd64.deb": "from the archive"}),
	}, &seen)
	repo, outside := t.TempDir(), filepath.Join(t.TempDir(), "host-file")
	if err := os.WriteFile(outside, []byte("host data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A shared repository directory that already holds links named like the packages.
	for _, name := range []string{"a_1_amd64.deb", "b_1_amd64.deb"} {
		if err := os.Symlink(outside, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	err := PrepareLocalDownloads(repo, []config.PackageDownload{
		{URL: "https://x.example.com/a_1_amd64.deb", SHA256: strings.Repeat("a", 64)},
		{URL: "https://x.example.com/x.tar.gz", SHA256: strings.Repeat("b", 64)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "host data" {
		t.Fatalf("a file outside the repository was overwritten: %q", data)
	}
	for name, want := range map[string]string{"a_1_amd64.deb": "from the deb download", "b_1_amd64.deb": "from the archive"} {
		got, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestPrepareLocalDownloadsStopsAnArchiveThatExpandsPastTheLimit(t *testing.T) {
	var seen []network.VerifiedDownload
	// Each member is small; together they pass the limit.
	fakeVerifiedDownload(t, map[string]string{"x.tar.gz": tarGzOf(t, map[string]string{
		"a_1_amd64.deb": strings.Repeat("a", 600), "b_1_amd64.deb": strings.Repeat("b", 600),
	})}, &seen)
	orig := maxImportedArchiveBytes
	maxImportedArchiveBytes = 1000
	t.Cleanup(func() { maxImportedArchiveBytes = orig })
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/x.tar.gz", SHA256: strings.Repeat("b", 64)}})
	if err == nil || !strings.Contains(err.Error(), "expands to more than 1000 bytes") {
		t.Fatalf("err = %v, want the expansion limit", err)
	}
}

func TestPrepareLocalDownloadsKeepsExistingPackagesWhenAnArchiveFails(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"x.tar.gz": tarGzOf(t, map[string]string{
		"a_1_amd64.deb": strings.Repeat("n", 600), "b_1_amd64.deb": strings.Repeat("n", 600),
	})}, &seen)
	orig := maxImportedArchiveBytes
	maxImportedArchiveBytes = 1000
	t.Cleanup(func() { maxImportedArchiveBytes = orig })
	repo := t.TempDir()
	for _, name := range []string{"a_1_amd64.deb", "b_1_amd64.deb"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := PrepareLocalDownloads(repo, []config.PackageDownload{{URL: "https://x.example.com/x.tar.gz", SHA256: strings.Repeat("b", 64)}})
	if err == nil {
		t.Fatal("want the expansion limit error")
	}
	entries, _ := os.ReadDir(repo)
	if len(entries) != 2 {
		t.Errorf("the failed import left extra files in the repository: %v", entries)
	}
	for _, name := range []string{"a_1_amd64.deb", "b_1_amd64.deb"} {
		if got, _ := os.ReadFile(filepath.Join(repo, name)); string(got) != "original" {
			t.Errorf("%s = %q, want the package that was there before", name, got)
		}
	}
}

func TestPrepareLocalDownloadsPassesTheBuildContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer runctx.SetContext(ctx)()
	orig := verifiedDownloadFn
	t.Cleanup(func() { verifiedDownloadFn = orig })
	cancel()
	verifiedDownloadFn = func(got context.Context, _ network.VerifiedDownload, _ string) error { return got.Err() }
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/a.deb", SHA256: strings.Repeat("a", 64)}})
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v, want the cancelled build context to reach the download", err)
	}
}

func TestPrepareLocalDownloadsErrorsHideURLSecrets(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, nil, &seen)
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{{URL: "https://x.example.com/?token=s3cret", SHA256: strings.Repeat("a", 64)}})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want an error without the query", err)
	}
}

// Downloads for a repository that names its own directory go into a copy of it.
func TestCopyRepoForDownloadsLeavesTheUsersDirectoryAlone(t *testing.T) {
	var seen []network.VerifiedDownload
	fakeVerifiedDownload(t, map[string]string{"a_1_amd64.deb": "downloaded"}, &seen)
	user := t.TempDir()
	if err := os.WriteFile(filepath.Join(user, "mine_1_amd64.deb"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp, err := copyRepoForDownloads(user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	if err := PrepareLocalDownloads(tmp, []config.PackageDownload{{URL: "https://x.example.com/a_1_amd64.deb", SHA256: strings.Repeat("a", 64)}}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(user); len(entries) != 1 {
		t.Errorf("the user's directory was written to: %v", entries)
	}
	for _, name := range []string{"mine_1_amd64.deb", "a_1_amd64.deb"} {
		if _, err := os.Stat(filepath.Join(tmp, name)); err != nil {
			t.Errorf("%s missing from the copy: %v", name, err)
		}
	}
}

// A link named *.deb is not a package; it must not become an empty file, or replace
// the real package it points at.
func TestExtractDebsSkipsEntriesThatAreNotRegularFiles(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "a_1_amd64.deb", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("real")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "a_latest_amd64.deb", Typeflag: tar.TypeSymlink, Linkname: "a_1_amd64.deb"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	n, err := extractDebsFromTarReader(tar.NewReader(&buf), repo, newImportBudget(), nil)
	if err != nil || n != 1 {
		t.Fatalf("extracted %d, %v; want only the regular file", n, err)
	}
	if _, err := os.Lstat(filepath.Join(repo, "a_latest_amd64.deb")); err == nil {
		t.Error("the link was extracted")
	}
}

// Skipped members still have to be read: a small archive can decompress to a huge one.
func TestImportStopsAGzipStreamThatDecompressesPastTheLimit(t *testing.T) {
	orig := maxImportedArchiveBytes
	maxImportedArchiveBytes = 1000
	t.Cleanup(func() { maxImportedArchiveBytes = orig })
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// A member that is not a package, larger than the limit and the slack together.
	big := make([]byte, file.ArchiveStreamSlack+4096)
	if err := tw.WriteHeader(&tar.Header{Name: "README", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(big))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(big); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	src := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := importOnlineFileToRepo(src, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the stream limit", err)
	}
}

func TestACachedLocalPackageThatDiffersFromTheRepositoryIsFetchedAgain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pool/main/dev_1.0_amd64.deb" {
			_, _ = w.Write([]byte("new bytes"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	orig := LocalUserRepoCfgs
	LocalUserRepoCfgs = []RepoConfig{{PkgPrefix: srv.URL}}
	t.Cleanup(func() { LocalUserRepoCfgs = orig })

	cache := t.TempDir()
	cached := filepath.Join(cache, "dev_1.0_amd64.deb")
	if err := os.WriteFile(cached, []byte("old bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(cache, "x_1_amd64.deb")
	if err := os.WriteFile(other, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("new bytes"))
	checks := []ospackage.Checksum{{Algorithm: "SHA256", Value: hex.EncodeToString(sum[:])}}
	pkg := ospackage.PackageInfo{Name: "dev", URL: srv.URL + "/pool/main/dev_1.0_amd64.deb", Checksums: checks}
	// A package of another repository, and a local one that is not cached, are left alone.
	remote := ospackage.PackageInfo{Name: "x", URL: "https://example.com/pool/x_1_amd64.deb", Checksums: checks}
	missing := ospackage.PackageInfo{Name: "m", URL: srv.URL + "/pool/main/m_1_amd64.deb", Checksums: checks}
	if err := refreshLocalPackagesInCache(context.Background(), []ospackage.PackageInfo{remote, missing, pkg}, cache); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(cached); string(data) != "new bytes" {
		t.Errorf("the cached package was not fetched again: %q", data)
	}
	if data, _ := os.ReadFile(other); string(data) != "keep" {
		t.Errorf("another cached package changed: %q", data)
	}
	if _, err := os.Stat(filepath.Join(cache, "m_1_amd64.deb")); err == nil {
		t.Error("a package that was not cached must not be added")
	}
}

func TestAnArchiveMemberNamedWithAnUpperCaseSuffixIsImportedAsDeb(t *testing.T) {
	repo := t.TempDir()
	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(archive, []byte(tarGzOf(t, map[string]string{"pkg/A_1_amd64.DEB": "bytes"})), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := importOnlineFileToRepo(archive, repo); err != nil || n != 1 {
		t.Fatalf("imported %d, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "A_1_amd64.deb")); err != nil {
		t.Errorf("the package is not in the repository under a .deb name: %v", err)
	}
	single := filepath.Join(t.TempDir(), "B_1_amd64.DEB")
	if err := os.WriteFile(single, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := importOnlineFileToRepo(single, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "B_1_amd64.deb")); err != nil {
		t.Errorf("a .DEB download was not normalized: %v", err)
	}
}

func TestAGNUSparseMemberIsAPackageMemberButALinkIsNot(t *testing.T) {
	for flag, want := range map[byte]bool{
		tar.TypeReg: true, tar.TypeGNUSparse: true,
		tar.TypeSymlink: false, tar.TypeLink: false, tar.TypeChar: false, tar.TypeBlock: false, tar.TypeDir: false, tar.TypeFifo: false,
	} {
		if got := isPackageMember(flag); got != want {
			t.Errorf("typeflag %q: %v, want %v", flag, got, want)
		}
	}
}

func TestImportRefusesATarGzWhoseGzipTrailerIsCorrupt(t *testing.T) {
	data := []byte(tarGzOf(t, map[string]string{"a_1_amd64.deb": "new"}))
	data[len(data)-8] ^= 0xff // the CRC-32 of the gzip trailer
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "a_1_amd64.deb"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := importOnlineFileToRepo(bad, repo); err == nil {
		t.Fatal("an archive with a corrupt gzip trailer was accepted")
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "a_1_amd64.deb")); string(got) != "old" {
		t.Errorf("the repository's package was replaced: %q", got)
	}
}

func TestAnImportStagesARepeatedNameOnceAndBoundsTheCount(t *testing.T) {
	orig := maxStagedPackages
	maxStagedPackages = 3
	t.Cleanup(func() { maxStagedPackages = orig })
	build := func(names ...string) *tar.Reader {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for i, n := range names {
			body := fmt.Sprintf("v%d", i)
			if err := tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
				t.Fatal(err)
			}
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		return tar.NewReader(&buf)
	}
	repo := t.TempDir()
	// The same name four times is one staged file, and the last member wins.
	if n, err := extractDebsFromTarReader(build("a_1_amd64.deb", "a_1_amd64.deb", "a_1_amd64.deb", "a_1_amd64.deb"), repo, newImportBudget(), nil); err != nil || n != 4 {
		t.Fatalf("repeated name: %d, %v", n, err)
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "a_1_amd64.deb")); string(got) != "v3" {
		t.Errorf("a_1_amd64.deb = %q, want the last member", got)
	}
	if left, _ := filepath.Glob(filepath.Join(repo, ".import-*")); len(left) != 0 {
		t.Errorf("staging files left: %v", left)
	}
	// Four different names are over the limit of three, and nothing is left behind.
	repo = t.TempDir()
	if _, err := extractDebsFromTarReader(build("a_1_amd64.deb", "b_1_amd64.deb", "c_1_amd64.deb", "d_1_amd64.deb"), repo, newImportBudget(), nil); err == nil {
		t.Fatal("more packages than the limit were accepted")
	}
	if left, _ := os.ReadDir(repo); len(left) != 0 {
		t.Errorf("files left after the refusal: %v", left)
	}
}

func TestEachDownloadsScratchIsRemovedOnceItIsImportedAndLivesUnderTheTempDir(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "build-tmp")
	prev := config.Global()
	cfg := *prev
	cfg.TempDir = tmp
	config.SetGlobal(&cfg)
	t.Cleanup(func() { config.SetGlobal(prev) })
	orig := verifiedDownloadFn
	t.Cleanup(func() { verifiedDownloadFn = orig })
	var scratches []string
	verifiedDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		// The earlier download is already gone when the next one starts.
		for _, s := range scratches {
			if _, err := os.Stat(s); err == nil {
				t.Errorf("the scratch %s of an imported download is still there", s)
			}
		}
		scratches = append(scratches, filepath.Dir(dst))
		if !strings.HasPrefix(dst, tmp+string(filepath.Separator)) {
			t.Errorf("the download went to %s, want a path under %s", dst, tmp)
		}
		return os.WriteFile(dst, []byte("deb"), 0o600)
	}
	sha := strings.Repeat("a", 64)
	err := PrepareLocalDownloads(t.TempDir(), []config.PackageDownload{
		{URL: "https://x.example.com/a_1_amd64.deb", SHA256: sha},
		{URL: "https://x.example.com/b_1_amd64.deb", SHA256: sha},
	})
	if err != nil || len(scratches) != 2 {
		t.Fatalf("err = %v, scratches = %v", err, scratches)
	}
}

func TestACachedLocalPackageThatCannotBeRemovedIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove any file")
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	orig := LocalUserRepoCfgs
	LocalUserRepoCfgs = []RepoConfig{{PkgPrefix: srv.URL}}
	t.Cleanup(func() { LocalUserRepoCfgs = orig })
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, "dev_1.0_amd64.deb"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("new"))
	pkg := ospackage.PackageInfo{Name: "dev", URL: srv.URL + "/pool/main/dev_1.0_amd64.deb",
		Checksums: []ospackage.Checksum{{Algorithm: "SHA256", Value: hex.EncodeToString(sum[:])}}}
	// The marker is written first; once the directory is read-only the file cannot go.
	if err := os.WriteFile(localOriginMarker(filepath.Join(cache, "dev_1.0_amd64.deb")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cache, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cache, 0o755) })
	if err := refreshLocalPackagesInCache(context.Background(), []ospackage.PackageInfo{pkg}, cache); err == nil {
		t.Error("a stale cached package that could not be removed was accepted")
	}
}

func TestACachedLocalFileIsDroppedWhenTheSelectionMovesBackToAnUpstreamPackage(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	orig := LocalUserRepoCfgs
	LocalUserRepoCfgs = []RepoConfig{{PkgPrefix: srv.URL}}
	t.Cleanup(func() { LocalUserRepoCfgs = orig })
	cache := t.TempDir()
	cached := filepath.Join(cache, "dev_1.0_amd64.deb")
	if err := os.WriteFile(cached, []byte("developmental"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("developmental"))
	checks := []ospackage.Checksum{{Algorithm: "SHA256", Value: hex.EncodeToString(sum[:])}}
	local := ospackage.PackageInfo{Name: "dev", URL: srv.URL + "/pool/main/dev_1.0_amd64.deb", Checksums: checks}
	upstream := ospackage.PackageInfo{Name: "dev", URL: "https://archive.example.com/pool/dev_1.0_amd64.deb"}
	// A build that selects the local package marks the cached file.
	if err := refreshLocalPackagesInCache(context.Background(), []ospackage.PackageInfo{local}, cache); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("the matching cached file must stay: %v", err)
	}
	// A later build, without the download, selects the upstream file of the same name.
	if err := refreshLocalPackagesInCache(context.Background(), []ospackage.PackageInfo{upstream}, cache); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cached); err == nil {
		t.Error("the developmental file stayed in the cache for an upstream package")
	}
	if _, err := os.Stat(localOriginMarker(cached)); err == nil {
		t.Error("the marker stayed")
	}
}

func TestACacheHitGivesALocalPackageItsResolvedRecord(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	orig := LocalUserRepoCfgs
	LocalUserRepoCfgs = []RepoConfig{{PkgPrefix: srv.URL}}
	t.Cleanup(func() { LocalUserRepoCfgs = orig })
	files := []string{"dev_1.0_amd64.deb", "x_1_amd64.deb"}
	fromDisk := []ospackage.PackageInfo{{Name: "dev", Version: "1.0"}, {Name: "x", Version: "1", Checksums: []ospackage.Checksum{{Algorithm: "SHA256", Value: "disk"}}}}
	resolved := []ospackage.PackageInfo{
		{Name: "dev", Version: "1.0", URL: srv.URL + "/pool/main/dev_1.0_amd64.deb", Checksums: []ospackage.Checksum{{Algorithm: "SHA256", Value: "pinned"}}},
		{Name: "x", Version: "1", URL: "https://archive.example.com/pool/x_1_amd64.deb"},
	}
	got := withResolvedLocalRecords(files, fromDisk, resolved)
	if len(got[0].Checksums) != 1 || got[0].Checksums[0].Value != "pinned" || got[0].URL == "" {
		t.Errorf("the local package kept its disk record: %+v", got[0])
	}
	if got[1].Checksums[0].Value != "disk" {
		t.Errorf("an upstream package's record changed: %+v", got[1])
	}
}

// buildTestDeb builds a minimal .deb with dpkg-deb, or skips the test without it.
func buildTestDeb(t *testing.T, name, version string) string {
	t.Helper()
	for _, tool := range []string{"dpkg-deb", "dpkg-scanpackages"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(filepath.Join(root, "DEBIAN"), 0o755); err != nil {
		t.Fatal(err)
	}
	control := fmt.Sprintf("Package: %s\nVersion: %s\nArchitecture: amd64\nMaintainer: t <t@example.com>\nDescription: test\n", name, version)
	if err := os.WriteFile(filepath.Join(root, "DEBIAN", "control"), []byte(control), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), fmt.Sprintf("%s_%s_amd64.deb", name, version))
	if o, err := exec.Command("dpkg-deb", "--build", "-Zgzip", root, out).CombinedOutput(); err != nil {
		t.Skipf("dpkg-deb: %v: %s", err, o)
	}
	return out
}

// retryHarness runs downloadPackagesComplete against one pinned local repository on a
// cold cache (which forces the retry after a cache clear) and counts how often the
// repository is prepared.
type retryHarness struct {
	prepared int
	cache    string
}

func newRetryHarness(t *testing.T, afterPrepare func()) *retryHarness {
	t.Helper()
	deb := buildTestDeb(t, "devpkg", "1.0")
	h := &retryHarness{cache: filepath.Join(t.TempDir(), "cache")}
	origUser, origArch, origCfgs, origBase, origDl := UserRepo, Architecture, LocalUserRepoCfgs, basePackagesFn, verifiedDownloadFn
	t.Cleanup(func() {
		UserRepo, Architecture, LocalUserRepoCfgs, basePackagesFn, verifiedDownloadFn = origUser, origArch, origCfgs, origBase, origDl
	})
	Architecture = "amd64"
	UserRepo = []config.PackageRepository{{Codename: "dev", Downloads: []config.PackageDownload{{URL: "https://x.example.com/devpkg_1.0_amd64.deb", SHA256: strings.Repeat("a", 64)}}}}
	basePackagesFn = func() ([]ospackage.PackageInfo, error) { return nil, nil }
	verifiedDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		h.prepared++
		data, err := os.ReadFile(deb)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
		if afterPrepare != nil {
			afterPrepare()
		}
		return nil
	}
	return h
}

func (h *retryHarness) serverGone(t *testing.T) bool {
	t.Helper()
	if len(LocalUserRepoCfgs) == 0 {
		t.Fatal("no local repository was configured")
	}
	resp, err := http.Get(LocalUserRepoCfgs[len(LocalUserRepoCfgs)-1].PkgPrefix + "/")
	if err == nil {
		resp.Body.Close()
	}
	return err != nil
}

func TestAColdCacheRetryReusesThePreparedLocalRepositoryAndCleansItUp(t *testing.T) {
	h := newRetryHarness(t, nil)
	names, infos, err := downloadPackagesComplete([]string{"devpkg"}, h.cache, "", nil, false, false)
	if err != nil {
		t.Fatalf("downloadPackagesComplete: %v", err)
	}
	if h.prepared != 1 {
		t.Errorf("the pinned downloads were fetched %d times, want once across the retry", h.prepared)
	}
	if len(names) != 1 || len(infos) != 1 {
		t.Errorf("names = %v, infos = %v", names, infos)
	}
	if _, err := os.Stat(filepath.Join(h.cache, "devpkg_1.0_amd64.deb")); err != nil {
		t.Errorf("the package was not fetched from the repository during the retry: %v", err)
	}
	if !h.serverGone(t) {
		t.Error("the repository server is still running after the call")
	}
}

func TestAFailedRetryStillCleansUpThePreparedLocalRepository(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer runctx.SetContext(ctx)()
	h := newRetryHarness(t, nil)
	// The build is cancelled when the cache is checked, which is after the repository
	// is fully prepared and the packages are resolved, so the fetch of the retry fails.
	origCheck := isDebPackageCacheOutdatedFunc
	isDebPackageCacheOutdatedFunc = func(files []string, dir string) (bool, []string, []string, error) {
		cancel()
		return origCheck(files, dir)
	}
	t.Cleanup(func() { isDebPackageCacheOutdatedFunc = origCheck })
	if _, _, err := downloadPackagesComplete([]string{"devpkg"}, h.cache, "", nil, false, false); err == nil {
		t.Fatal("a cancelled build did not fail")
	}
	if h.prepared != 1 {
		t.Errorf("the pinned downloads were fetched %d times, want once", h.prepared)
	}
	if !h.serverGone(t) {
		t.Error("the repository server is still running after the failure")
	}
}

func TestPreparedLocalReposAreSharedByTheCallsThatGetThemAndClosedOnce(t *testing.T) {
	h := newRetryHarness(t, nil)
	local, err := PrepareLocalRepos()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // two passes of an overlay resolution
		if _, _, err := DownloadPackagesCompleteWith([]string{"devpkg"}, h.cache, "", nil, false, local); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		if h.serverGone(t) {
			t.Fatalf("the repository was closed after pass %d", i)
		}
	}
	if h.prepared != 1 {
		t.Errorf("the pinned downloads were fetched %d times for two passes", h.prepared)
	}
	local.Close()
	local.Close() // safe to repeat
	if !h.serverGone(t) {
		t.Error("the repository server is still running after Close")
	}
}

func TestTheLocalOriginMarkerIsNeverWrittenThroughALink(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	orig := LocalUserRepoCfgs
	LocalUserRepoCfgs = []RepoConfig{{PkgPrefix: srv.URL}}
	t.Cleanup(func() { LocalUserRepoCfgs = orig })
	cache := t.TempDir()
	victim := filepath.Join(t.TempDir(), "host-file")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := localOriginMarker(filepath.Join(cache, "dev_1.0_amd64.deb"))
	if err := os.Symlink(victim, marker); err != nil {
		t.Fatal(err)
	}
	pkg := ospackage.PackageInfo{Name: "dev", URL: srv.URL + "/pool/main/dev_1.0_amd64.deb"}
	if err := refreshLocalPackagesInCache(context.Background(), []ospackage.PackageInfo{pkg}, cache); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep me" {
		t.Errorf("the link's target was written: %q", got)
	}
	if fi, err := os.Lstat(marker); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("the marker must be a file of its own: %v, %v", fi, err)
	}
}

func TestADanglingCachedPackageIsReplacedNotTakenForACacheHit(t *testing.T) {
	h := newRetryHarness(t, nil)
	if err := os.MkdirAll(h.cache, 0o755); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(h.cache, "devpkg_1.0_amd64.deb")
	if err := os.Symlink(filepath.Join(h.cache, "removed.deb"), cached); err != nil {
		t.Fatal(err)
	}
	if _, _, err := downloadPackagesComplete([]string{"devpkg"}, h.cache, "", nil, false, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(cached); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the dangling link is still there: %v, %v", fi, err)
	}
	if _, err := os.ReadFile(cached); err != nil {
		t.Errorf("the cached package cannot be read: %v", err)
	}
}

func TestTheLocalOriginMarkerFitsForAPackageNameAtTheFilesystemLimit(t *testing.T) {
	name := strings.Repeat("a", 250) + ".deb" // 254 bytes
	cached := filepath.Join(t.TempDir(), name)
	m, err := createRepoFile(localOriginMarker(cached), 0o644)
	if err != nil {
		t.Fatalf("the marker of a %d-byte package name cannot be created: %v", len(name), err)
	}
	m.Close()
	if localOriginMarker(cached) == localOriginMarker(cached+"x") {
		t.Error("two package names share a marker")
	}
}

func TestTheProvidersShareOneSetOfLocalReposAcrossTheImageAndChrootDownloads(t *testing.T) {
	h := newRetryHarness(t, nil)
	BeginLocalRepoReuse()
	for i, cache := range []string{h.cache, filepath.Join(filepath.Dir(h.cache), "chroot-cache")} {
		if _, _, err := downloadPackagesComplete([]string{"devpkg"}, cache, "", nil, false, false); err != nil {
			t.Fatalf("download %d: %v", i, err)
		}
		if h.serverGone(t) {
			t.Fatalf("the repository was closed after download %d", i)
		}
	}
	if h.prepared != 1 {
		t.Errorf("the pinned downloads were fetched %d times for two downloads", h.prepared)
	}
	EndLocalRepoReuse()
	if !h.serverGone(t) {
		t.Error("the repository server is still running after EndLocalRepoReuse")
	}
	// Without it, every download prepares its own.
	if _, _, err := downloadPackagesComplete([]string{"devpkg"}, filepath.Join(filepath.Dir(h.cache), "c3"), "", nil, false, false); err != nil {
		t.Fatal(err)
	}
	if h.prepared != 2 {
		t.Errorf("fetched %d times, want one more after the reuse ended", h.prepared)
	}
}

func TestADirectoryAtACachedPackageNameIsNeverTakenForACacheHit(t *testing.T) {
	h := newRetryHarness(t, nil)
	cached := filepath.Join(h.cache, "devpkg_1.0_amd64.deb")
	if err := os.MkdirAll(cached, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cached, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory with content is not removed, and the build fails.
	if _, _, err := downloadPackagesComplete([]string{"devpkg"}, h.cache, "", nil, false, false); err == nil {
		t.Fatal("a directory at the package's cache name was accepted")
	}
	if _, err := os.Stat(filepath.Join(cached, "keep")); err != nil {
		t.Errorf("the directory's content was removed: %v", err)
	}
	// An empty one is replaced by the package.
	if err := os.Remove(filepath.Join(cached, "keep")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := downloadPackagesComplete([]string{"devpkg"}, h.cache, "", nil, false, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(cached); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the package was not fetched over the empty directory: %v, %v", fi, err)
	}
}
