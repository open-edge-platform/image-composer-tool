package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func builderWithRoot(t *testing.T) (*ISOBuilder, string) {
	t.Helper()
	root := t.TempDir()
	return &ISOBuilder{session: &isoSession{rootMount: root}}, root
}

func TestReadRootFileDoesNotFollowALinkOntoTheHost(t *testing.T) {
	t.Parallel()
	b, root := builderWithRoot(t)
	host := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(host, []byte("host data"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "etc", "apt", "sources.list.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// An absolute link in the (untrusted) image to a file that exists on the host only.
	if err := os.Symlink(host, filepath.Join(dir, "cdrom.sources")); err != nil {
		t.Fatal(err)
	}
	got, err := b.readRootFile(isoCdromSourcesRel)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "host data") {
		t.Fatalf("root read a host file through a link in the image: %q", got)
	}
}

func TestReadRootFileFollowsALinkInsideTheImage(t *testing.T) {
	t.Parallel()
	b, root := builderWithRoot(t)
	dir := filepath.Join(root, "etc", "apt", "sources.list.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "usr", "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr", "share", "real.sources"), []byte("Types: deb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An absolute link whose target is inside the image.
	if err := os.Symlink("/usr/share/real.sources", filepath.Join(dir, "cdrom.sources")); err != nil {
		t.Fatal(err)
	}
	got, err := b.readRootFile(isoCdromSourcesRel)
	if err != nil || got != "Types: deb\n" {
		t.Fatalf("got %q, %v; a link that stays in the image is fine", got, err)
	}
}

func TestReadRootFileOfAMissingFileIsEmpty(t *testing.T) {
	t.Parallel()
	b, _ := builderWithRoot(t)
	if got, err := b.readRootFile(isoCdromSourcesRel); err != nil || got != "" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestWriteRootFileReplacesALinkAndLeavesTheHostAlone(t *testing.T) {
	t.Parallel()
	b, root := builderWithRoot(t)
	host := filepath.Join(t.TempDir(), "host-file")
	if err := os.WriteFile(host, []byte("host data"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "etc", "default", "grub.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "99-ict-overlay.cfg")
	if err := os.Symlink(host, link); err != nil {
		t.Fatal(err)
	}
	if err := b.writeRootFile(isoGrubDropInRel, []byte("GRUB_DEFAULT=0\n")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(host); string(data) != "host data" {
		t.Errorf("root wrote through the link into a host file: %q", data)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the link must be replaced by a regular file: %v %v", fi, err)
	}
	if data, _ := os.ReadFile(link); string(data) != "GRUB_DEFAULT=0\n" {
		t.Errorf("content = %q", data)
	}
}

func TestWriteRootFileRefusesADirectoryLinkThatDoesNotResolveInTheImage(t *testing.T) {
	t.Parallel()
	b, root := builderWithRoot(t)
	hostDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	// /etc/default is a link to a directory that exists on the host but not in the image.
	if err := os.Symlink(hostDir, filepath.Join(root, "etc", "default")); err != nil {
		t.Fatal(err)
	}
	if err := b.writeRootFile(isoGrubDropInRel, []byte("x")); err == nil {
		t.Fatal("a directory link that dangles inside the image must be refused")
	}
	if entries, _ := os.ReadDir(hostDir); len(entries) != 0 {
		t.Errorf("root created files in a host directory: %v", entries)
	}
}
