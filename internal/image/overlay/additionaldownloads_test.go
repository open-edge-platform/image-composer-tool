package overlay

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

type tarEntry struct {
	name, body, link string
	typ              byte
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		if typ == tar.TypeDir {
			hdr.Mode = 0o755
		}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeArchive(t *testing.T, entries []tarEntry) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, makeTarGz(t, entries), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var ucmArchive = []tarEntry{
	{name: "alsa-ucm-conf-1.2/", typ: tar.TypeDir},
	{name: "alsa-ucm-conf-1.2/README", body: "readme"},
	{name: "alsa-ucm-conf-1.2/ucm2/", typ: tar.TypeDir},
	{name: "alsa-ucm-conf-1.2/ucm2/nvl/nvl.conf", body: "conf"},
	{name: "alsa-ucm-conf-1.2/ucm2/nvl/alias.conf", typ: tar.TypeSymlink, link: "nvl.conf"},
}

func TestUnpackTarSelectsAMemberAndStripsComponents(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out")
	if err := unpackTar(writeArchive(t, ucmArchive), "alsa-ucm-conf-1.2/ucm2", 1, dst); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "ucm2", "nvl", "nvl.conf")); err != nil || string(data) != "conf" {
		t.Errorf("nvl.conf = %q, %v", data, err)
	}
	if link, err := os.Readlink(filepath.Join(dst, "ucm2", "nvl", "alias.conf")); err != nil || link != "nvl.conf" {
		t.Errorf("symlink = %q, %v", link, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "README")); !os.IsNotExist(err) {
		t.Errorf("a member outside unpack.path must not be extracted: %v", err)
	}
}

func TestUnpackTarWholeArchive(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out")
	if err := unpackTar(writeArchive(t, ucmArchive), "", 0, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "alsa-ucm-conf-1.2", "README")); err != nil {
		t.Errorf("README: %v", err)
	}
}

func TestUnpackTarRejectsUnsafeArchives(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		entries []tarEntry
		want    string
	}{
		{"parent traversal", []tarEntry{{name: "../evil", body: "x"}}, "outside the archive"},
		{"absolute path", []tarEntry{{name: "/etc/evil", body: "x"}}, "outside the archive"},
		{"absolute link", []tarEntry{{name: "d/l", typ: tar.TypeSymlink, link: "/etc/passwd"}}, "points outside"},
		{"escaping link", []tarEntry{{name: "d/l", typ: tar.TypeSymlink, link: "../../../etc/passwd"}}, "points outside"},
		{"hard link", []tarEntry{{name: "d/h", typ: tar.TypeLink, link: "d/x"}}, "unsupported type"},
		{"device", []tarEntry{{name: "d/dev", typ: tar.TypeChar}}, "unsupported type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := unpackTar(writeArchive(t, tt.entries), "", 0, filepath.Join(t.TempDir(), "out"))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func findFile(t *testing.T, root, name string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

func TestUnpackTarRefusesChainedLinkEscapes(t *testing.T) {
	t.Parallel()
	link := func(name, to string) tarEntry { return tarEntry{name: name, typ: tar.TypeSymlink, link: to} }
	tests := []struct {
		name    string
		entries []tarEntry
		want    string
	}{
		{"file written through a link chain", []tarEntry{
			link("a", "."), link("b1", "a/.."), link("b2", "b1/.."), link("b3", "b2/.."), link("b4", "b3/.."),
			{name: "b4/ict-evil", body: "x"},
		}, "through a symlink"},
		{"deep link written through an earlier link", []tarEntry{
			link("a/b", "."), link("a/b/b/b/b/c", "../../../../.."), {name: "a/c/ict-evil", body: "x"},
		}, "through a symlink"},
		{"a chain of links that climbs out when resolved", []tarEntry{
			link("a", "."), link("b1", "a/.."), link("b2", "b1/.."),
		}, "leads outside"},
		// Name by name this stays inside the tree; resolved, the ".." after the link
		// climbs out, to a path that does not exist on the host.
		{"a link through a link that climbs out to a missing path", []tarEntry{
			link("d1/d2/d3/d4/up", "../../../.."),
			link("escape", "d1/d2/d3/d4/up/../../../../etc/cron.d/backdoor"),
		}, "leads outside"},
		{"a link loop", []tarEntry{link("a", "b"), link("b", "a")}, "loop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dst := filepath.Join(root, "x", "y", "out")
			err := unpackTar(writeArchive(t, tt.entries), "", 0, dst)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if findFile(t, root, "ict-evil") {
				t.Error("a file was written outside the unpack directory")
			}
		})
	}
}

func TestUnpackTarReplacesALinkInsteadOfFollowingIt(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out")
	entries := []tarEntry{
		{name: "f", typ: tar.TypeSymlink, link: "g"},
		{name: "f", body: "data"},
		{name: "d", typ: tar.TypeSymlink, link: "f"},
		{name: "d", typ: tar.TypeDir},
	}
	if err := unpackTar(writeArchive(t, entries), "", 0, dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "f")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("f must be the regular file that replaced the link: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "g")); !os.IsNotExist(err) {
		t.Errorf("the write followed the link and created g: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "d")); err != nil || !fi.IsDir() {
		t.Errorf("d must be the directory that replaced the link: %v %v", fi, err)
	}
}

func TestUnpackTarFailsWhenNothingMatches(t *testing.T) {
	t.Parallel()
	err := unpackTar(writeArchive(t, ucmArchive), "no/such/dir", 0, filepath.Join(t.TempDir(), "out"))
	if err == nil || !strings.Contains(err.Error(), "nothing in the archive") {
		t.Fatalf("err = %v", err)
	}
}

func downloadTemplate(entries ...config.AdditionalFileInfo) *config.ImageTemplate {
	return &config.ImageTemplate{SystemConfig: config.SystemConfig{AdditionalFiles: entries}}
}

func installDownloadSeams(t *testing.T, content map[string][]byte) (*[]network.VerifiedDownload, *[][2]string) {
	t.Helper()
	withOverlaySBOMTempDir(t) // the scratch space is under config.TempDir()
	origDl, origFile, origDir := additionalDownloadFn, copyAdditionalFileFn, copyAdditionalDirFn
	t.Cleanup(func() { additionalDownloadFn, copyAdditionalFileFn, copyAdditionalDirFn = origDl, origFile, origDir })
	var specs []network.VerifiedDownload
	var copies [][2]string
	additionalDownloadFn = func(_ context.Context, d network.VerifiedDownload, dst string) error {
		specs = append(specs, d)
		data, ok := content[filepath.Base(dst)]
		if !ok {
			return errors.New("no such download")
		}
		return os.WriteFile(dst, data, 0o600)
	}
	copyAdditionalFileFn = func(src, dst, flags string, _ bool) error {
		if flags != downloadCopyFlags {
			return errors.New("a downloaded file must be copied without its owner")
		}
		if fi, err := os.Stat(src); err != nil || fi.Mode().Perm() != 0o644 {
			return errors.New("a downloaded file must be placed with mode 0644")
		}
		copies = append(copies, [2]string{"file", dst})
		return nil
	}
	copyAdditionalDirFn = func(src, dst, _ string, _ bool) error {
		if _, err := os.Stat(filepath.Join(src, "ucm2", "nvl", "nvl.conf")); err != nil {
			return err
		}
		copies = append(copies, [2]string{"dir", dst})
		return nil
	}
	return &specs, &copies
}

func TestRunOverlayAdditionalFilesPlacesDownloads(t *testing.T) {
	t.Setenv("ICT_TEST_GALAXY", "tok")
	specs, copies := installDownloadSeams(t, map[string][]byte{
		"sof.tplg":   []byte("topology"),
		"ucm.tar.gz": makeTarGz(t, ucmArchive),
		"early.tplg": []byte("e"),
	})
	root := t.TempDir()
	sha := strings.Repeat("a", 64)
	tmpl := downloadTemplate(
		config.AdditionalFileInfo{Final: "/lib/firmware/sof.tplg", Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/p/sof.tplg?ref=1", SHA256: sha, TokenEnv: "ICT_TEST_GALAXY"}}},
		config.AdditionalFileInfo{Final: "/usr/share/alsa", Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/ucm.tar.gz", SHA256: sha},
			Unpack:          &config.ArchiveUnpack{Path: "alsa-ucm-conf-1.2/ucm2", StripComponents: 1}}},
		config.AdditionalFileInfo{Final: "/etc/early.tplg", Stage: config.AdditionalFileStagePreInitramfs, Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/early.tplg", SHA256: sha}}},
	)

	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if len(*copies) != 2 || (*copies)[0] != [2]string{"file", filepath.Join(root, "lib/firmware/sof.tplg")} ||
		(*copies)[1] != [2]string{"dir", filepath.Join(root, "usr/share/alsa")} {
		t.Fatalf("copies = %v", *copies)
	}
	if (*specs)[0].Token != "tok" || len(*specs) != 2 {
		t.Errorf("specs = %+v", *specs)
	}
	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStagePreInitramfs); err != nil {
		t.Fatal(err)
	}
	if len(*copies) != 3 {
		t.Errorf("the pre-initramfs download was not placed: %v", *copies)
	}
}

func TestRunOverlayAdditionalFilesDownloadFailureNamesTheEntry(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{})
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/x", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/x", SHA256: strings.Repeat("a", 64)}}})
	err := RunOverlayAdditionalFiles(tmpl, t.TempDir(), config.AdditionalFileStageDefault)
	if err == nil || !strings.Contains(err.Error(), "/etc/x") {
		t.Fatalf("err = %v, want the entry's final path in it", err)
	}
}

func TestRunOverlayAdditionalFilesRejectsAnUnsafeDownloadDestination(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{"x": []byte("x")})
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/../../etc/x", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/x", SHA256: strings.Repeat("a", 64)}}})
	if err := RunOverlayAdditionalFiles(tmpl, t.TempDir(), config.AdditionalFileStageDefault); err == nil {
		t.Fatal("a destination that escapes the root must be rejected")
	}
}

func TestConfinedChrootDestFollowsInImageSymlinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	got, err := confinedChrootDest(root, "/lib/firmware/intel/x.tplg")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "usr", "lib", "firmware", "intel", "x.tplg"); got != want {
		t.Errorf("dest = %q, want %q", got, want)
	}
}

func TestConfinedChrootDestRefusesEscapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "evil")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "real"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	// An absolute link is re-rooted at the image root. When that target is not in the
	// image the link dangles there, but the host would follow it to a real directory:
	// the destination must be refused, not returned unresolved.
	if got, err := confinedChrootDest(root, "/evil/x"); err == nil {
		t.Errorf("a dangling link to a host directory was accepted: %q", got)
	}
	if got, err := confinedChrootDest(root, "/evil/sub/dir/x"); err == nil {
		t.Errorf("a dangling link above missing directories was accepted: %q", got)
	}
	// The final component is returned as it is, never followed: the caller replaces it.
	if got, err := confinedChrootDest(root, "/link"); err != nil || got != filepath.Join(root, "link") {
		t.Errorf("a final symlink must come back unresolved, got %q, %v", got, err)
	}
	if _, err := confinedChrootDest(root, "/../../etc/x"); err == nil {
		t.Error("a path that climbs out of the root must be refused")
	}
}

func TestPlaceDownloadReplacesAFinalSymlinkWithoutFollowingIt(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{"sof.ri": []byte("firmware")})
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "host-file")
	if err := os.WriteFile(outside, []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib", "fw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	// Ubuntu's own link, here pointing at an absolute host path.
	link := filepath.Join(root, "usr", "lib", "fw", "sof.ri")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/lib/fw/sof.ri", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/sof.ri", SHA256: strings.Repeat("a", 64)}}})

	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the link was not removed before the copy: %v", err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "host" {
		t.Errorf("the link target was touched: %q", data)
	}
}

func TestPlaceDownloadLeavesTheLinkWhenTheDownloadFails(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{})
	root := t.TempDir()
	link := filepath.Join(root, "f")
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/f", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/f", SHA256: strings.Repeat("a", 64)}}})
	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err == nil {
		t.Fatal("the failing download must fail the stage")
	}
	if isLink, _ := isSymlink(link); !isLink {
		t.Error("nothing in the image may change before the download is verified")
	}
}

func TestPlaceDownloadRefusesToUnpackThroughASymlink(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{"ucm.tar.gz": makeTarGz(t, ucmArchive)})
	root := t.TempDir()
	if err := os.Symlink("/etc", filepath.Join(root, "alsa")); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/alsa", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/ucm.tar.gz", SHA256: strings.Repeat("a", 64)},
		Unpack:          &config.ArchiveUnpack{Path: "alsa-ucm-conf-1.2/ucm2", StripComponents: 1}}})
	err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want a refusal to unpack through a link", err)
	}
}

func TestPlaceDownloadRefusesAFileOverADirectory(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{"f.bin": []byte("x")})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/f"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/f", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/f.bin", SHA256: strings.Repeat("a", 64)}}})
	err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault)
	if err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("err = %v, want a refusal to place a file over a directory", err)
	}
}

func TestPlaceDownloadCopiesWithoutWritingThroughExistingFiles(t *testing.T) {
	withOverlaySBOMTempDir(t) // the scratch space is under config.TempDir()
	origFile, origDir := copyAdditionalFileFn, copyAdditionalDirFn
	t.Cleanup(func() { copyAdditionalFileFn, copyAdditionalDirFn = origFile, origDir })
	var flags []string
	copyAdditionalFileFn = func(_, _, f string, _ bool) error { flags = append(flags, f); return nil }
	copyAdditionalDirFn = func(_, _, f string, _ bool) error { flags = append(flags, f); return nil }
	origDl := additionalDownloadFn
	t.Cleanup(func() { additionalDownloadFn = origDl })
	additionalDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		if strings.HasSuffix(dst, ".tar.gz") {
			return os.WriteFile(dst, makeTarGz(t, ucmArchive), 0o600)
		}
		return os.WriteFile(dst, []byte("x"), 0o600)
	}
	sha := strings.Repeat("a", 64)
	tmpl := downloadTemplate(
		config.AdditionalFileInfo{Final: "/etc/f", Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/f", SHA256: sha}}},
		config.AdditionalFileInfo{Final: "/usr/share/d", Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/d.tar.gz", SHA256: sha},
			Unpack:          &config.ArchiveUnpack{}}},
	)
	if err := RunOverlayAdditionalFiles(tmpl, t.TempDir(), config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if len(flags) != 2 {
		t.Fatalf("copies = %v", flags)
	}
	for _, f := range flags {
		if !strings.Contains(f, "--remove-destination") {
			t.Errorf("flags %q: an existing file in the image (possibly a link) must be replaced, not written through", f)
		}
	}
}

func TestUnpackTarStopsAnArchiveThatUnpacksPastTheTotalLimit(t *testing.T) {
	orig := maxUnpackTotal
	maxUnpackTotal = 1000
	t.Cleanup(func() { maxUnpackTotal = orig })
	// Each member is far below the per-file limit; together they pass the total.
	archive := makeTarGz(t, []tarEntry{
		{name: "a", body: strings.Repeat("a", 600), typ: tar.TypeReg},
		{name: "b", body: strings.Repeat("b", 600), typ: tar.TypeReg},
	})
	path := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := os.WriteFile(path, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	err := unpackTar(path, "", 0, filepath.Join(t.TempDir(), "out"))
	if err == nil || !strings.Contains(err.Error(), "more than 1000 bytes") {
		t.Fatalf("err = %v, want the total limit", err)
	}
}

func TestPlaceDownloadPassesTheBuildContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer runctx.SetContext(ctx)()
	cancel()
	orig := additionalDownloadFn
	t.Cleanup(func() { additionalDownloadFn = orig })
	additionalDownloadFn = func(got context.Context, _ network.VerifiedDownload, _ string) error { return got.Err() }
	f := config.AdditionalFileInfo{Final: "/etc/f", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/f", SHA256: strings.Repeat("a", 64)}}}
	err := placeDownload(f, t.TempDir(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("err = %v, want the cancelled build context to reach the download", err)
	}
}

func TestUnpackTarSkipsAPaxGlobalHeader(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// The header `git archive` and GitHub tarballs begin with.
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123abcd"}}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "repo-1/file.conf", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("hi"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	// Strip 0 and no path: the settings under which the header used to be refused.
	if err := unpackTar(archive, "", 0, dst); err != nil {
		t.Fatalf("a tarball with a pax global header was refused: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "repo-1", "file.conf")); string(got) != "hi" {
		t.Errorf("file = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "pax_global_header")); !os.IsNotExist(err) {
		t.Error("the header must not be written as a file")
	}
}

func TestResolveWithinFollowsLinksInsideTheTree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../b", filepath.Join(root, "a", "b", "up")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a/b/up/..", filepath.Join(root, "ok")); err != nil {
		t.Fatal(err)
	}
	if err := resolveWithin(root, "ok"); err != nil {
		t.Errorf("a link that stays inside the tree: %v", err)
	}
	if err := resolveWithin(root, "missing/../.."); err == nil {
		t.Error("a path that climbs above the root through a missing name must be refused")
	}
}

// The destination of a directory unpack is merged with cp, which must refuse to go
// through a link of the image: that is what keeps a link in an untrusted baseline
// from sending the copy to the build host. The test pins that behavior of cp.
func TestCpDoesNotMergeADirectoryThroughALink(t *testing.T) {
	cp, err := exec.LookPath("cp")
	if err != nil {
		t.Skip("cp is not available")
	}
	dir := t.TempDir()
	host := filepath.Join(dir, "host")
	for _, d := range []string{host, filepath.Join(dir, "root", "share"), filepath.Join(dir, "tree", "ucm2")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "tree", "ucm2", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host, filepath.Join(dir, "root", "share", "ucm2")); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command(cp, "-r", "-p", "--remove-destination", filepath.Join(dir, "tree")+"/.", filepath.Join(dir, "root", "share")).Run()
	if entries, _ := os.ReadDir(host); len(entries) != 0 {
		t.Fatalf("cp wrote through a link of the image into %s: %v", host, entries)
	}
}

func TestUnpackTarStopsAGzipStreamThatDecompressesPastTheLimit(t *testing.T) {
	orig := maxUnpackTotal
	maxUnpackTotal = 1000
	t.Cleanup(func() { maxUnpackTotal = orig })
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// A member that is not selected is skipped, but still read.
	big := make([]byte, file.ArchiveStreamSlack+4096)
	if err := tw.WriteHeader(&tar.Header{Name: "skipped/big", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(big))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(big); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	archive := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	err := unpackTar(archive, "wanted", 0, filepath.Join(t.TempDir(), "out"))
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the stream limit", err)
	}
}

func TestUnpackTarFailsOnATruncatedOrCorruptGzipStream(t *testing.T) {
	t.Parallel()
	good := makeTarGz(t, ucmArchive)
	corrupt := append([]byte(nil), good...)
	corrupt[len(corrupt)-8] ^= 0xff // the CRC-32 in the gzip trailer
	for name, data := range map[string][]byte{"checksum": corrupt, "missing trailer": good[:len(good)-8]} {
		p := filepath.Join(t.TempDir(), "a.tar.gz")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := unpackTar(p, "", 0, filepath.Join(t.TempDir(), "out")); err == nil {
			t.Errorf("%s: a damaged gzip stream was accepted", name)
		}
	}
}

func TestUnpackTarAcceptsADestinationWrittenWithATrailingSlash(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	done := make(chan error, 1)
	go func() { done <- unpackTar(writeArchive(t, ucmArchive), "", 0, "./") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("unpackTar did not finish with the destination ./")
	}
	if _, err := os.Stat(filepath.Join(dir, "alsa-ucm-conf-1.2", "README")); err != nil {
		t.Errorf("README: %v", err)
	}
}

func TestUnpackTarWantsAnEmptyDestinationThatIsNotALink(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	victim := filepath.Join(outside, "payload")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dst, "sub")); err != nil {
		t.Fatal(err)
	}
	archive := writeArchive(t, []tarEntry{{name: "sub/payload", body: "overwritten"}})
	if err := unpackTar(archive, "", 0, dst); err == nil {
		t.Error("a destination that already holds files was accepted")
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep" {
		t.Errorf("a file outside the destination was written through a link: %q", data)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := unpackTar(archive, "", 0, link); err == nil {
		t.Error("a destination that is a link was accepted")
	}
}

func TestUnpackTarCountsTheParentDirectoriesItCreates(t *testing.T) {
	orig := maxUnpackEntries
	maxUnpackEntries = 100
	t.Cleanup(func() { maxUnpackEntries = orig })
	// Ten files, each under its own 20-level path: few headers, many directories.
	var entries []tarEntry
	for i := 0; i < 10; i++ {
		entries = append(entries, tarEntry{name: fmt.Sprintf("p%d/%s/f", i, strings.Repeat("d/", 20)), body: "x"})
	}
	err := unpackTar(writeArchive(t, entries), "", 0, filepath.Join(t.TempDir(), "out"))
	if err == nil || !strings.Contains(err.Error(), "files and directories") {
		t.Fatalf("err = %v, want the budget of created entries to be enforced", err)
	}
	if err := unpackTar(writeArchive(t, ucmArchive), "", 0, filepath.Join(t.TempDir(), "ok")); err != nil {
		t.Errorf("a small archive must still unpack: %v", err)
	}
}

func TestUnpackTarBoundsAPlainTarTooAndKeepsModesWhateverTheUmask(t *testing.T) {
	origTotal := maxUnpackTotal
	maxUnpackTotal = 1 << 20
	t.Cleanup(func() { maxUnpackTotal = origTotal })
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "d/run", Typeflag: tar.TypeReg, Mode: 0o755, Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("x"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "a.tar")
	f, err := os.Create(plain)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(buf.Bytes())
	// A trailer after the end marker, longer than the stream may be.
	if _, err := io.CopyN(f, zeroReader{}, 1<<20+file.ArchiveStreamSlack+1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	dst := filepath.Join(t.TempDir(), "out")
	if err := unpackTar(plain, "", 0, dst); err == nil {
		t.Error("a plain tar with a trailer past the limit was accepted")
	}

	// The same entries without the trailer, extracted under a restrictive umask.
	small := filepath.Join(t.TempDir(), "b.tar")
	if err := os.WriteFile(small, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	ok := filepath.Join(t.TempDir(), "ok")
	if err := unpackTar(small, "", 0, ok); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(ok, "d")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("directory mode: %v, %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(ok, "d", "run")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("file mode: %v, %v", fi, err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestUnpackTarCountsALeadingDotAsAComponentLikeGNUTar(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out")
	arc := writeArchive(t, []tarEntry{
		{name: "./README", body: "r"},
		{name: "./pkg/file", body: "f"},
	})
	if err := unpackTar(arc, "", 1, dst); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"README", "pkg/file"} {
		if _, err := os.Stat(filepath.Join(dst, want)); err != nil {
			t.Errorf("%s: %v", want, err)
		}
	}
	// A dot inside the name is a component too, and many of them cost no more than
	// their length.
	dst = filepath.Join(t.TempDir(), "out")
	arc = writeArchive(t, []tarEntry{
		{name: "top/./README", body: "r"},
		{name: strings.Repeat("./", 2000) + "f", body: "f"},
	})
	if err := unpackTar(arc, "", 2, dst); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"README", "f"} {
		if _, err := os.Stat(filepath.Join(dst, want)); err != nil {
			t.Errorf("%s: %v", want, err)
		}
	}
	// Without a leading dot the first element is dropped as before.
	dst = filepath.Join(t.TempDir(), "out")
	if err := unpackTar(writeArchive(t, []tarEntry{{name: "top/file", body: "f"}}), "", 1, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "file")); err != nil {
		t.Errorf("file: %v", err)
	}
}

func TestUnpackTarRefusesAnEntryNameThatIsTooLong(t *testing.T) {
	t.Parallel()
	arc := writeArchive(t, []tarEntry{{name: strings.Repeat("d/", 100000) + "f", body: "x"}})
	if err := unpackTar(arc, "", 0, filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Errorf("err = %v", err)
	}
}

func TestUnpackTarKeepsTheModeOfADirectoryThatReplacedALink(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dst := filepath.Join(t.TempDir(), "out")
	arc := writeArchive(t, []tarEntry{
		{name: "d/", typ: tar.TypeDir},
		{name: "d", typ: tar.TypeSymlink, link: "missing"},
		{name: "d/", typ: tar.TypeDir},
	})
	if err := unpackTar(arc, "", 0, dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "d")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Errorf("d: %v, %v", fi, err)
	}
}

func TestUnpackTarBoundsTheMembersOfAConcatenatedGzipStream(t *testing.T) {
	orig := maxGzipMembers
	maxGzipMembers = 8
	t.Cleanup(func() { maxGzipMembers = orig })
	empty := func() []byte {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		_ = gz.Close()
		return b.Bytes()
	}
	write := func(extra int) string {
		data := makeTarGz(t, []tarEntry{{name: "f", body: "x"}})
		for i := 0; i < extra; i++ {
			data = append(data, empty()...)
		}
		p := filepath.Join(t.TempDir(), "a.tar.gz")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := unpackTar(write(3), "", 0, filepath.Join(t.TempDir(), "ok")); err != nil {
		t.Errorf("a few members: %v", err)
	}
	// The limit itself is accepted: the tar member and seven empty ones are eight.
	if err := unpackTar(write(maxGzipMembers-1), "", 0, filepath.Join(t.TempDir(), "exact")); err != nil {
		t.Errorf("exactly %d members: %v", maxGzipMembers, err)
	}
	if err := unpackTar(write(maxGzipMembers), "", 0, filepath.Join(t.TempDir(), "over")); err == nil || !strings.Contains(err.Error(), "members") {
		t.Errorf("%d members: %v", maxGzipMembers+1, err)
	}
	if err := unpackTar(write(50), "", 0, filepath.Join(t.TempDir(), "many")); err == nil || !strings.Contains(err.Error(), "members") {
		t.Errorf("many members: %v", err)
	}
}

func TestUnpackTarBoundsTheCompressedInputOfOneGzipMember(t *testing.T) {
	orig := maxUnpackCompressed
	maxUnpackCompressed = 4096
	t.Cleanup(func() { maxUnpackCompressed = orig })
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("x"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	// Each flush ends the data in an empty block: input that decodes to nothing.
	for i := 0; i < 2000; i++ {
		if err := gz.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= 4096 {
		t.Fatalf("the test archive is only %d bytes", buf.Len())
	}
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unpackTar(p, "", 0, filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), "compressed archive") {
		t.Errorf("err = %v", err)
	}
}

func TestUnpackTarAcceptsADoubledSlashAfterADotAndLetsADirectoryReplaceAFile(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out")
	arc := writeArchive(t, []tarEntry{
		{name: ".//pkg/file", body: "f"},
		{name: "d", body: "was a file"},
		{name: "d/", typ: tar.TypeDir},
		{name: "d/f", body: "in the directory"},
	})
	if err := unpackTar(arc, "", 0, dst); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pkg/file", "d/f"} {
		if _, err := os.Stat(filepath.Join(dst, want)); err != nil {
			t.Errorf("%s: %v", want, err)
		}
	}
	if err := unpackTar(writeArchive(t, []tarEntry{{name: "/etc/x", body: "x"}}), "", 0, filepath.Join(t.TempDir(), "abs")); err == nil {
		t.Error("an absolute name was accepted")
	}
}

func TestUnpackTarKeepsOrdinaryPermissionBitsAndDropsTheSpecialOnes(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	write := func(hdr *tar.Header, body string) {
		t.Helper()
		hdr.Size = int64(len(body))
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	write(&tar.Header{Name: "private/", Typeflag: tar.TypeDir, Mode: 0o700}, "")
	write(&tar.Header{Name: "private/key", Typeflag: tar.TypeReg, Mode: 0o600}, "k")
	write(&tar.Header{Name: "shared/", Typeflag: tar.TypeDir, Mode: 0o750}, "")
	write(&tar.Header{Name: "shared/conf", Typeflag: tar.TypeReg, Mode: 0o640}, "c")
	// A directory without write permission for its owner still gets its files.
	write(&tar.Header{Name: "ro/", Typeflag: tar.TypeDir, Mode: 0o500}, "")
	write(&tar.Header{Name: "ro/f", Typeflag: tar.TypeReg, Mode: 0o444}, "r")
	// Setuid, setgid and sticky are dropped; the ordinary bits stay.
	write(&tar.Header{Name: "suid", Typeflag: tar.TypeReg, Mode: 0o4755}, "s")
	write(&tar.Header{Name: "sgid", Typeflag: tar.TypeReg, Mode: 0o2750}, "g")
	write(&tar.Header{Name: "tmp/", Typeflag: tar.TypeDir, Mode: 0o1777}, "")
	// A directory the archive only names files under stays 0755.
	write(&tar.Header{Name: "implied/f", Typeflag: tar.TypeReg, Mode: 0o644}, "i")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	arc := filepath.Join(t.TempDir(), "a.tar")
	if err := os.WriteFile(arc, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := unpackTar(arc, "", 0, dst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst, "ro"), 0o700) })
	want := map[string]os.FileMode{
		"private":     0o700 | os.ModeDir,
		"private/key": 0o600,
		"shared":      0o750 | os.ModeDir,
		"shared/conf": 0o640,
		"ro":          0o700 | os.ModeDir, // the owner keeps rwx
		"ro/f":        0o444,
		"suid":        0o755,
		"sgid":        0o750,
		"tmp":         0o777 | os.ModeDir,
		"implied":     0o755 | os.ModeDir,
		"implied/f":   0o644,
	}
	for name, mode := range want {
		fi, err := os.Lstat(filepath.Join(dst, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if fi.Mode() != mode {
			t.Errorf("%s: mode %v, want %v", name, fi.Mode(), mode)
		}
	}
}

func init() {
	// The image's links are removed and its directories made with sudo in a real
	// build; a test owns its tree.
	removeLinkFn = os.Remove
	makeParentsFn = func(dir string) error { return os.MkdirAll(dir, 0o755) }
}

func TestMergingAnUnpackedTreeKeepsTheModesOfDirectoriesThatAreInTheImage(t *testing.T) {
	withOverlaySBOMTempDir(t) // the scratch space is under config.TempDir()
	origDir, origDl := copyAdditionalDirFn, additionalDownloadFn
	t.Cleanup(func() { copyAdditionalDirFn, additionalDownloadFn = origDir, origDl })
	copyAdditionalDirFn = func(src, dst, flags string, _ bool) error { return mergeTree(src, dst, flags, false) }
	additionalDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		return os.WriteFile(dst, makeTarGz(t, []tarEntry{{name: "d/", typ: tar.TypeDir}, {name: "d/run.sh", body: "#!/bin/sh"}}), 0o600)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "etc", "d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/d.tar.gz", SHA256: strings.Repeat("a", 64)},
		Unpack:          &config.ArchiveUnpack{}}})
	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the mode of an existing directory changed: %v, %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "run.sh")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the unpacked file has the wrong mode: %v, %v", fi, err)
	}
}

func TestADirectoryThatCannotBeInspectedIsNotTakenForMissing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can inspect any directory")
	}
	t.Parallel()
	root := t.TempDir()
	hidden := filepath.Join(root, "etc", "hidden")
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "etc"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "etc"), 0o755) })
	if _, err := confinedChrootDest(root, "/etc/hidden/f"); err == nil {
		t.Error("a destination below a directory that cannot be searched must be refused")
	}
	if link, err := isSymlink(filepath.Join(hidden, "f")); err == nil || link {
		t.Errorf("isSymlink = %v, %v; a path that cannot be inspected is an error", link, err)
	}
	if link, err := isSymlink(filepath.Join(root, "etc", "none")); err == nil || link {
		t.Errorf("isSymlink below an unreadable directory = %v, %v; want an error", link, err)
	}
	if link, err := isSymlink(filepath.Join(root, "nothing")); err != nil || link {
		t.Errorf("a missing path is no link and no error: %v, %v", link, err)
	}
}

func TestExistingLinksAreRemovedThroughTheElevatedSeam(t *testing.T) {
	orig := removeLinkFn
	t.Cleanup(func() { removeLinkFn = orig })
	var removed []string
	removeLinkFn = func(p string) error { removed = append(removed, p); return os.Remove(p) }
	dir := t.TempDir()
	link := filepath.Join(dir, "f")
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Fatal(err)
	}
	if err := replaceFinalSymlink(link); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != link {
		t.Errorf("removed = %v", removed)
	}
}

func TestEachDownloadsScratchIsRemovedOnceItIsPlaced(t *testing.T) {
	withOverlaySBOMTempDir(t) // the scratch space is under config.TempDir()
	origDl, origFile := additionalDownloadFn, copyAdditionalFileFn
	t.Cleanup(func() { additionalDownloadFn, copyAdditionalFileFn = origDl, origFile })
	copyAdditionalFileFn = func(_, _, _ string, _ bool) error { return nil }
	var scratches []string
	additionalDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		scratches = append(scratches, filepath.Dir(dst))
		for _, earlier := range scratches[:len(scratches)-1] {
			if _, err := os.Stat(earlier); err == nil {
				t.Errorf("the scratch of an earlier download is still there: %s", earlier)
			}
		}
		return os.WriteFile(dst, []byte("x"), 0o600)
	}
	sha := strings.Repeat("a", 64)
	tmpl := downloadTemplate(
		config.AdditionalFileInfo{Final: "/etc/a", Download: &config.AdditionalFileDownload{PackageDownload: config.PackageDownload{URL: "https://x.example.com/a", SHA256: sha}}},
		config.AdditionalFileInfo{Final: "/etc/b", Download: &config.AdditionalFileDownload{PackageDownload: config.PackageDownload{URL: "https://x.example.com/b", SHA256: sha}}},
	)
	if err := RunOverlayAdditionalFiles(tmpl, t.TempDir(), config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if len(scratches) != 2 {
		t.Fatalf("scratches = %v", scratches)
	}
}

func TestALinkThatGoesUpFromAMissingNameIsRefused(t *testing.T) {
	t.Parallel()
	archive := writeArchive(t, []tarEntry{{name: "escape", typ: tar.TypeSymlink, link: "anchor/.."}})
	if err := unpackTar(archive, "", 0, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Error("a link that steps up from a name that is not in the archive was accepted")
	}
	ok := writeArchive(t, []tarEntry{{name: "d/", typ: tar.TypeDir}, {name: "d/l", typ: tar.TypeSymlink, link: "../d"}})
	if err := unpackTar(ok, "", 0, filepath.Join(t.TempDir(), "out")); err != nil {
		t.Errorf("a link that goes up from a directory of the archive must be accepted: %v", err)
	}
}

func TestADownloadOnlyPreInitramfsBuildForcesBootRegeneration(t *testing.T) {
	t.Parallel()
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/x", Stage: config.AdditionalFileStagePreInitramfs, Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/x", SHA256: strings.Repeat("a", 64)}}})
	if !(&Builder{template: tmpl}).hasPreInitramfsAdditionalFiles() {
		t.Error("a pre-initramfs download must count")
	}
	tmpl.SystemConfig.AdditionalFiles[0].Stage = ""
	if (&Builder{template: tmpl}).hasPreInitramfsAdditionalFiles() {
		t.Error("a download of the default stage must not count")
	}
}

func TestMergingATreeDoesNotDependOnTheUmaskOfTheProcess(t *testing.T) {
	src := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(filepath.Join(src, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "d", "run"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "d", "data"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Group write is kept too: a 022 mask during the copy would strip it.
	if err := os.MkdirAll(filepath.Join(src, "group"), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "group", "data"), []byte("x"), 0o660); err != nil {
		t.Fatal(err)
	}
	// Private modes are carried into the image as they are.
	if err := os.MkdirAll(filepath.Join(src, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "private", "key"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{src: 0o755, filepath.Join(src, "d"): 0o755,
		filepath.Join(src, "d", "run"): 0o755, filepath.Join(src, "d", "data"): 0o644,
		filepath.Join(src, "group"): 0o770, filepath.Join(src, "group", "data"): 0o660,
		filepath.Join(src, "private"): 0o700, filepath.Join(src, "private", "key"): 0o600} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dst := filepath.Join(t.TempDir(), "image")
	if err := mergeTree(src, dst, copyTreeFlags, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"d": 0o755, "d/run": 0o755, "d/data": 0o644, "private": 0o700, "private/key": 0o600,
		"group": 0o770, "group/data": 0o660} {
		if fi, err := os.Stat(filepath.Join(dst, name)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want %v", name, fi, err, want)
		}
	}
}

func TestPreprocessChecksTheDownloadsBeforeAnythingElse(t *testing.T) {
	t.Setenv("ICT_TEST_MISSING_TOKEN", "")
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/x", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/x", SHA256: strings.Repeat("a", 64), TokenEnv: "ICT_TEST_MISSING_TOKEN"}}})
	err := (&Builder{template: tmpl}).Preprocess()
	if err == nil || !strings.Contains(err.Error(), "ICT_TEST_MISSING_TOKEN") {
		t.Fatalf("err = %v, want the unset token variable named before the build starts", err)
	}
}

func TestDownloadsUseTheConfiguredTempDirForScratch(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{})
	var scratch string
	additionalDownloadFn = func(_ context.Context, _ network.VerifiedDownload, dst string) error {
		scratch = dst
		return errors.New("stop here")
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/x", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/x", SHA256: strings.Repeat("a", 64)}}})
	_ = RunOverlayAdditionalFiles(tmpl, t.TempDir(), config.AdditionalFileStageDefault)
	if want := config.TempDir(); !strings.HasPrefix(scratch, want+string(filepath.Separator)) {
		t.Errorf("the download went to %q, want a path under %q", scratch, want)
	}
}

func TestADownloadedFileGetsItsMissingParentsFromTheUmaskIndependentSeam(t *testing.T) {
	_, copies := installDownloadSeams(t, map[string][]byte{"data": []byte("d")})
	var made []string
	orig := makeParentsFn
	t.Cleanup(func() { makeParentsFn = orig })
	makeParentsFn = func(dir string) error { made = append(made, dir); return nil }
	root := t.TempDir()
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/usr/share/newapp/data", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/data", SHA256: strings.Repeat("a", 64)}}})
	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if len(made) != 1 || made[0] != filepath.Join(root, "usr/share/newapp") || len(*copies) != 1 {
		t.Errorf("parents made = %v, copies = %v", made, *copies)
	}
}

// mergedUsrRoot is a root whose /lib is a link to usr/lib, as on Ubuntu.
func mergedUsrRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestALocalFileWhoseFinalIsALinkToADirectoryGoesInsideTheDirectory(t *testing.T) {
	root := mergedUsrRoot(t)
	var dst string
	orig := copyAdditionalFileFn
	t.Cleanup(func() { copyAdditionalFileFn = orig })
	copyAdditionalFileFn = func(_, d, _ string, _ bool) error { dst = d; return nil }
	src := filepath.Join(t.TempDir(), "fw.bin")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(config.AdditionalFileInfo{Local: src, Final: "/lib"})
	if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "usr", "lib"); dst != want {
		t.Errorf("copied to %q, want the directory %q", dst, want)
	}
	if fi, err := os.Lstat(filepath.Join(root, "lib")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the /lib link must stay: %v, %v", fi, err)
	}
}

func TestADownloadedFileIsNotPlacedOverALinkToADirectory(t *testing.T) {
	installDownloadSeams(t, map[string][]byte{"lib": []byte("x")})
	root := mergedUsrRoot(t)
	tmpl := downloadTemplate(config.AdditionalFileInfo{Final: "/lib", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/lib", SHA256: strings.Repeat("a", 64)}}})
	err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault)
	if err == nil || !strings.Contains(err.Error(), "link to a directory") {
		t.Fatalf("err = %v", err)
	}
	if fi, lerr := os.Lstat(filepath.Join(root, "lib")); lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the /lib link was replaced: %v, %v", fi, lerr)
	}
}

func TestALocalFileAndADownloadThatMeetThroughALinkAreRefused(t *testing.T) {
	_, copies := installDownloadSeams(t, map[string][]byte{"fw.bin": []byte("x")})
	root := mergedUsrRoot(t)
	src := filepath.Join(t.TempDir(), "fw.bin")
	if err := os.WriteFile(src, []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl := downloadTemplate(
		config.AdditionalFileInfo{Final: "/usr/lib/fw.bin", Download: &config.AdditionalFileDownload{
			PackageDownload: config.PackageDownload{URL: "https://x.example.com/fw.bin", SHA256: strings.Repeat("a", 64)}}},
		config.AdditionalFileInfo{Local: src, Final: "/lib/fw.bin"},
	)
	err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault)
	if err == nil || !strings.Contains(err.Error(), "same place") {
		t.Fatalf("err = %v", err)
	}
	if len(*copies) != 0 {
		t.Errorf("something was copied before the refusal: %v", *copies)
	}
}

func TestALinkWhoseTargetCannotBeInspectedIsNotReplaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search any directory")
	}
	installDownloadSeams(t, map[string][]byte{"app": []byte("x")})
	root := t.TempDir()
	for _, d := range []string{"etc", "locked/app"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../locked/app", filepath.Join(root, "etc", "app")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked"), 0o755) })
	src := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(src, []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	local := downloadTemplate(config.AdditionalFileInfo{Local: src, Final: "/etc/app"})
	download := downloadTemplate(config.AdditionalFileInfo{Final: "/etc/app", Download: &config.AdditionalFileDownload{
		PackageDownload: config.PackageDownload{URL: "https://x.example.com/app", SHA256: strings.Repeat("a", 64)}}})
	for name, tmpl := range map[string]*config.ImageTemplate{"local": local, "download": download} {
		if err := RunOverlayAdditionalFiles(tmpl, root, config.AdditionalFileStageDefault); err == nil {
			t.Errorf("%s: placement went ahead over a link that cannot be inspected", name)
		}
		if fi, err := os.Lstat(filepath.Join(root, "etc", "app")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: the link was replaced: %v, %v", name, fi, err)
		}
	}
}

// A repository with no name must not be named by its URL, which can carry credentials.
func TestCheckAdditionalDownloadsDoesNotPrintTheURLOfAnUnnamedRepository(t *testing.T) {
	os.Unsetenv("ICT_TEST_UNSET_REPO_TOKEN")
	tmpl := &config.ImageTemplate{SystemConfig: config.SystemConfig{Packages: []string{"hello"}}, PackageRepositories: []config.PackageRepository{{
		URL: "https://user:s3cret@repo.example.com/apt?sig=abc",
		Downloads: []config.PackageDownload{{
			URL: "https://x.example.com/p.deb", SHA256: strings.Repeat("a", 64), TokenEnv: "ICT_TEST_UNSET_REPO_TOKEN"}},
	}}}
	err := checkAdditionalDownloads(tmpl)
	if err == nil || !strings.Contains(err.Error(), "ICT_TEST_UNSET_REPO_TOKEN") {
		t.Fatalf("err = %v, want the unset variable named", err)
	}
	if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "repo.example.com") || strings.Contains(err.Error(), "sig=") {
		t.Errorf("the error prints the repository URL: %v", err)
	}
}

// A repository's downloads are fetched only for requested packages: a files-only overlay
// does not need their token.
func TestCheckAdditionalDownloadsSkipsRepositoriesWhenNoPackageIsRequested(t *testing.T) {
	os.Unsetenv("ICT_TEST_UNSET_REPO_TOKEN")
	tmpl := &config.ImageTemplate{PackageRepositories: []config.PackageRepository{{
		Codename: "local",
		Downloads: []config.PackageDownload{{
			URL: "https://x.example.com/p.deb", SHA256: strings.Repeat("a", 64), TokenEnv: "ICT_TEST_UNSET_REPO_TOKEN"}},
	}}}
	if err := checkAdditionalDownloads(tmpl); err != nil {
		t.Fatalf("a files-only overlay was refused: %v", err)
	}
}
