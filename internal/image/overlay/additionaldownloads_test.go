package overlay

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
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
