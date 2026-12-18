package overlay

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// Seams, so the stage is unit-testable without a network or root.
var (
	additionalDownloadFn = network.DownloadVerifiedContext
	copyAdditionalDirFn  = mergeTree
	// removeLinkFn removes the link at a path of the image. It runs elevated like
	// the copy: the image's directories are often root's, and ICT may not be.
	removeLinkFn = func(p string) error {
		_, err := shell.ExecCmd("rm -f "+shell.QuoteArg(p), true, shell.HostPath, nil)
		return err
	}
	// makeParentsFn creates the missing directories of dir with the usual modes
	// whatever the umask of ICT or of sudo is, and leaves existing ones as they are.
	makeParentsFn = func(dir string) error {
		_, err := shell.ExecCmd("sh -c "+shell.QuoteArg("umask 022 && mkdir -p "+shell.QuoteArg(dir)), true, shell.HostPath, nil)
		return err
	}
)

// copyFlags keep the modes and replace a destination file instead of writing
// through it: a file that is already in the image may be a link, and its target
// could be a path of the host.
const copyFlags = "-p --remove-destination"

// downloadCopyFlags place a downloaded file with its mode and timestamps and without
// its owner: the scratch file belongs to the user ICT runs as, and cp -p would give
// that uid to a file in the image, where an account with the same uid could then
// write to it. Like copyFlags, they replace a destination file instead of writing
// through it.
const downloadCopyFlags = "--preserve=mode,timestamps --remove-destination"

// mergeTree merges the tree at src into the directory dst with cp, creating dst when
// it is missing. The copy does not depend on the umask of ICT or of sudo: dst itself
// is created under umask 022, and the tree is copied under umask 000, so a tree that
// was extracted with the right modes (0660, 0770) arrives with them. cp does not
// change the mode of a directory that is already in dst.
// It has the signature of file.CopyDir.
func mergeTree(src, dst, flags string, sudo bool) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	dst, err = filepath.Abs(dst)
	if err != nil {
		return err
	}
	script := fmt.Sprintf("umask 022 && mkdir -p %s && umask 000 && cp -r %s %s %s",
		shell.QuoteArg(dst), flags, shell.QuoteArg(src+"/."), shell.QuoteArg(dst))
	if _, err := shell.ExecCmd("sh -c "+shell.QuoteArg(script), sudo, shell.HostPath, nil); err != nil {
		return fmt.Errorf("merge %s into %s: %w", src, dst, err)
	}
	return nil
}

// copyTreeFlags are for merging an unpacked tree into the image. They do not use -p:
// it would also give the directories that are already in the image (/root, /tmp) the
// modes of the scratch tree. The unpacker sets the modes of the files it writes, so
// they come out right without it.
const copyTreeFlags = "--remove-destination"

// maxUnpackEntries bounds both the headers of an archive and the files, links and
// directories (the implicit parents too) that it creates. A variable, for tests.
var maxUnpackEntries = 200000

const maxUnpackFileSize = int64(2) << 30

// maxUnpackNameLen bounds the name of one entry, as Linux bounds a path. Walks over
// the parents of an entry are then short whatever the archive holds.
const maxUnpackNameLen = 4096

// maxUnpackCompressed bounds the compressed archive that is read. A gzip member can
// hold any number of empty blocks, which take input and produce nothing, so the
// decompressed budgets alone do not bound the work. A variable, for tests.
var maxUnpackCompressed = int64(2) << 30

// maxGzipMembers bounds the members of a concatenated gzip stream. Members that hold
// no data add no bytes and no entries to the unpack budgets, so they are counted.
var maxGzipMembers = 1024

// maxUnpackTotal bounds what one archive may unpack to in all. Members that are each
// below maxUnpackFileSize could otherwise fill the workspace between them.
var maxUnpackTotal = int64(8) << 30

// checkAdditionalDownloads runs the cheap checks of every download of the template
// before the build starts, without fetching anything: the token variable is set (the
// usual mistake is sudo without -E) and the CA file can be read. The downloads are
// the additionalFiles ones and the pinned packages of packageRepositories. Otherwise
// they fail in a later stage, after the baseline is mounted and packages are
// resolved and removed.
func checkAdditionalDownloads(template *config.ImageTemplate) error {
	for _, f := range template.GetAdditionalFileDownloads() {
		d := f.Download
		if _, err := network.NewVerifiedDownload(d.URL, d.SHA256, d.TokenEnv, d.Headers, d.CACert); err != nil {
			return fmt.Errorf("additionalFiles %s: %w", f.Final, err)
		}
	}
	// A repository's downloads are fetched only to resolve requested packages: a
	// files-only overlay never reads them, so their token and CA are not needed.
	if len(overlayRequestedPackages(template)) == 0 {
		return nil
	}
	for _, repo := range template.PackageRepositories {
		for _, d := range repo.Downloads {
			if _, err := network.NewVerifiedDownload(d.URL, d.SHA256, d.TokenEnv, d.Headers, d.CACert); err != nil {
				return fmt.Errorf("packageRepositories %s: %w", repoLabel(repo), err)
			}
		}
	}
	return nil
}

// repoLabel names a package repository in an error message. A repository with no name
// gets a fixed label: its URL can carry credentials or a signed query.
func repoLabel(repo config.PackageRepository) string {
	if repo.Codename != "" {
		return repo.Codename
	}
	return "(unnamed repository)"
}

// copyAdditionalDownloads fetches the downloaded additionalFiles entries of one
// stage and places them in the root: a file at its final path, an unpacked archive
// in the directory at its final path. Every download is checked against its
// sha256 before anything is written into the root.
func copyAdditionalDownloads(template *config.ImageTemplate, rootMount, stage string) error {
	var entries []config.AdditionalFileInfo
	for _, f := range template.GetAdditionalFileDownloads() {
		if additionalFileStage(f) == stage {
			entries = append(entries, f)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	// The archive and its unpacked tree can be large: they go where the build keeps
	// its other temporary files, not in the system's /tmp.
	tempDir := config.TempDir()
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", tempDir, err)
	}
	work, err := os.MkdirTemp(tempDir, "ict-addfiles-*")
	if err != nil {
		return fmt.Errorf("create a temporary directory for downloads: %w", err)
	}
	defer os.RemoveAll(work)

	log.Infof("Overlay additional files: downloading %d %s file(s)", len(entries), stageLabel(stage))
	for i, f := range entries {
		scratch := filepath.Join(work, fmt.Sprintf("%d", i))
		if err := placeDownload(f, rootMount, scratch); err != nil {
			return fmt.Errorf("overlay additional files: %s: %w", f.Final, err)
		}
		// What is placed is in the image now; the archive and its tree must not
		// stay until the stage ends, or the scratch space adds up over the entries.
		if err := os.RemoveAll(scratch); err != nil {
			log.Warnf("Overlay additional files: remove %s: %v", scratch, err)
		}
	}
	return nil
}

// placeDownload fetches one entry into scratch and puts it in the root.
func placeDownload(f config.AdditionalFileInfo, rootMount, scratch string) error {
	dst, err := confinedChrootDest(rootMount, f.Final)
	if err != nil {
		return fmt.Errorf("unsafe destination: %w", err)
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return err
	}
	d := f.Download
	spec, err := network.NewVerifiedDownload(d.URL, d.SHA256, d.TokenEnv, d.Headers, d.CACert)
	if err != nil {
		return err
	}
	name, err := network.FilenameFromURL(d.URL)
	if err != nil {
		return fmt.Errorf("the download URL: %w", err)
	}
	archive := filepath.Join(scratch, name)
	if err := additionalDownloadFn(runctx.Context(), spec, archive); err != nil {
		return err
	}
	if d.Unpack == nil {
		// The scratch file is private (0600); a file placed in the image is not.
		if err := os.Chmod(archive, 0o644); err != nil {
			return err
		}
		// cp would put the file inside a directory that already has this name and
		// report success, leaving nothing at the destination.
		if fi, serr := os.Lstat(dst); serr == nil && fi.IsDir() {
			return fmt.Errorf("%s is a directory in the image; a downloaded file needs a file path", f.Final)
		}
		if _, ok, lerr := linkedDirectory(rootMount, f.Final, dst); lerr != nil {
			return lerr
		} else if ok {
			return fmt.Errorf("%s is a link to a directory in the image; a downloaded file needs a file path", f.Final)
		}
		// Only now, with the download verified, is anything in the image touched.
		if err := replaceFinalSymlink(dst); err != nil {
			return err
		}
		// cp would make the missing parents with the umask of the elevated shell.
		if err := makeParentsFn(filepath.Dir(dst)); err != nil {
			return fmt.Errorf("create the directory of %s: %w", f.Final, err)
		}
		return copyAdditionalFileFn(archive, dst, downloadCopyFlags, true)
	}
	link, err := isSymlink(dst)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", f.Final, err)
	}
	if link {
		return fmt.Errorf("%s is a symlink; an archive is unpacked into a directory, not through a link", f.Final)
	}
	tree := filepath.Join(scratch, "tree")
	if err := unpackTar(archive, d.Unpack.Path, d.Unpack.StripComponents, tree); err != nil {
		return err
	}
	return copyAdditionalDirFn(tree, dst, copyTreeFlags, true)
}

// isSymlink reports whether p is a symlink. A path that is not there is not one; any
// other failure to look (a directory ICT may not search, say) is an error, because
// an unseen link could redirect the elevated copy.
func isSymlink(p string) (bool, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		if missing(err) {
			return false, nil
		}
		return false, err
	}
	return fi.Mode()&os.ModeSymlink != 0, nil
}

// missing reports whether err only says that nothing is at the path.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// linkedDirectory reports whether dst, the host path of the in-image path final, is a
// link that leads to a directory inside the image (on a merged-/usr Ubuntu, /lib), and
// returns the host path of that directory. A link whose target cannot be looked at
// (a directory ICT may not search) is an error, not "a link to a file": the caller
// would replace it, and the link may well lead to a directory.
func linkedDirectory(rootMount, final, dst string) (string, bool, error) {
	link, err := isSymlink(dst)
	if err != nil {
		return "", false, fmt.Errorf("inspect %s: %w", final, err)
	}
	if !link {
		return "", false, nil
	}
	host, fi, err := resolveInRootInfo(rootMount, final)
	if err != nil {
		if missing(err) {
			return "", false, nil // a dangling link: nothing to put a file in
		}
		return "", false, fmt.Errorf("resolve the link %s: %w", final, err)
	}
	return host, fi.IsDir(), nil
}

// checkResolvedOverlap refuses a stage in which a download and a local file end up in
// the same place once the links of the image are followed: /lib/fw.bin and
// /usr/lib/fw.bin are one file on a merged-/usr Ubuntu. Downloads are applied after
// the local files, so the one that wins would not be the one the template lists
// last. The template check compares only the spellings, as it has no image yet.
func checkResolvedOverlap(template *config.ImageTemplate, rootMount, stage string, locals []config.AdditionalFileInfo) error {
	for _, d := range template.GetAdditionalFileDownloads() {
		if additionalFileStage(d) != stage {
			continue
		}
		dd, err := confinedChrootDest(rootMount, d.Final)
		if err != nil {
			continue // placing the download reports it
		}
		for _, l := range locals {
			ld, err := confinedChrootDest(rootMount, l.Final)
			if err != nil {
				continue
			}
			dir, ok, err := linkedDirectory(rootMount, l.Final, ld)
			if err != nil {
				return err
			}
			if ok {
				ld = dir
			}
			for _, dest := range []string{ld, filepath.Join(ld, filepath.Base(l.Local))} {
				if dest == dd || (d.Download.Unpack != nil && within(dd, dest)) {
					return fmt.Errorf("additionalFiles %s (a download) and %s write the same place in the image, and downloads are applied after the local files of the stage; "+
						"give them different stages or different destinations", d.Final, l.Final)
				}
			}
		}
	}
	return nil
}

// replaceFinalSymlink makes room for a file at dst. Ubuntu ships some files as links
// (the SOF firmware, for one); the new file replaces the link, as `install` does. The
// copy must never write through it: an absolute link target would name a path on the
// host, not in the image.
func replaceFinalSymlink(dst string) error {
	link, err := isSymlink(dst)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dst, err)
	}
	if !link {
		return nil
	}
	if err := removeLinkFn(dst); err != nil {
		return fmt.Errorf("replace the symlink %s: %w", dst, err)
	}
	return nil
}

// unpackTar extracts a .tar, .tar.gz or .tgz into dstDir. Only the member selected
// by member (everything when empty) is extracted, with stripComponents leading
// elements dropped from each name. Names are confined under dstDir, and only
// directories, regular files and symlinks that stay inside dstDir are accepted;
// anything else (devices, hard links, absolute or escaping links) fails the build.
// No entry is ever written through a symlink the archive created, and every link is
// resolved on disk at the end, so a chain of links cannot lead out of dstDir.
func unpackTar(archive, member string, stripComponents int, dstDir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("open the archive: %w", err)
	}
	defer f.Close()
	var r io.Reader = f
	if lower := strings.ToLower(archive); strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".tgz") {
		gz, gerr := newGzipMembers(file.LimitedReader(f, maxUnpackCompressed, "the compressed archive"))
		if gerr != nil {
			return fmt.Errorf("read the archive: %w", gerr)
		}
		defer gz.Close()
		r = gz
	}
	// The tar reader skips the entries it is not asked for, and a small archive can
	// decompress to a huge stream of them, or carry a long trailer after its end
	// marker; the whole stream is bounded, compressed or not.
	r = file.LimitedReader(r, maxUnpackTotal+file.ArchiveStreamSlack, "the decompressed archive")
	dstDir = filepath.Clean(dstDir)
	if err := requireEmptyDir(dstDir); err != nil {
		return err
	}
	u := &unpacker{dstDir: dstDir, member: member, strip: stripComponents, links: map[string]bool{}, dirs: map[string]bool{}}
	tr := tar.NewReader(r)
	extracted := 0
	for n := 0; ; n++ {
		if n > maxUnpackEntries {
			return fmt.Errorf("the archive has more than %d entries", maxUnpackEntries)
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the archive: %w", err)
		}
		ok, err := u.entry(tr, hdr)
		if err != nil {
			return err
		}
		if ok {
			extracted++
		}
	}
	// The tar reader stops at its end marker, before gzip has verified its trailer;
	// reading on to the end makes a damaged or truncated stream fail. The stream is
	// bounded above, so what follows the marker cannot grow without limit.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("read the archive: %w", err)
	}
	if extracted == 0 {
		return fmt.Errorf("nothing in the archive matches unpack.path %q", member)
	}
	return u.checkLinks()
}

// gzipMembers reads a gzip stream of up to maxGzipMembers concatenated members, as
// gzip itself does, and fails on one that has more.
type gzipMembers struct {
	gz      *gzip.Reader
	br      *bufio.Reader
	members int
}

func newGzipMembers(r io.Reader) (*gzipMembers, error) {
	br := bufio.NewReader(r)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return nil, err
	}
	gz.Multistream(false)
	return &gzipMembers{gz: gz, br: br, members: 1}, nil
}

func (m *gzipMembers) Close() error { return m.gz.Close() }

func (m *gzipMembers) Read(p []byte) (int, error) {
	for {
		n, err := m.gz.Read(p)
		if !errors.Is(err, io.EOF) || n > 0 {
			if errors.Is(err, io.EOF) {
				err = nil // the end of this member is found on the next read
			}
			return n, err
		}
		// Another member is only counted once there is input for it.
		if _, err := m.br.Peek(1); err != nil {
			return 0, err // io.EOF here is the end of the stream
		}
		if m.members++; m.members > maxGzipMembers {
			return 0, fmt.Errorf("the gzip stream has more than %d members", maxGzipMembers)
		}
		if err := m.gz.Reset(m.br); err != nil {
			return 0, err
		}
		m.gz.Multistream(false)
	}
}

// requireEmptyDir makes dir when it is missing and fails when it exists but is a
// link, is not a directory, or holds anything: an entry written below a link that
// was already there would leave the destination.
func requireEmptyDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("the unpack destination %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("the unpack destination %s is not empty", dir)
	}
	return nil
}

// unpacker holds the state of one extraction.
type unpacker struct {
	dstDir string
	member string
	strip  int
	// links are the paths of the symlinks created so far. The tree starts empty, so
	// they are the only links in it.
	links map[string]bool
	// total is the size of the files extracted so far.
	total int64
	// dirs are the directories created so far; the tree starts empty, so they are
	// all of them. objects counts them with the files and links created.
	dirs    map[string]bool
	objects int
}

// ensureDir creates dir and the parents it needs below the destination, and fails
// when that would take the extraction past maxUnpackEntries. The parents of an entry
// are counted too: a small archive can name files under many distinct deep paths.
// The directories get mode 0755 whatever the umask of the process is.
func (u *unpacker) ensureDir(dir string) error {
	var missing []string
	for d := dir; d != u.dstDir && within(u.dstDir, d) && !u.dirs[d]; d = filepath.Dir(d) {
		missing = append(missing, d)
	}
	if u.objects += len(missing); u.objects > maxUnpackEntries {
		return fmt.Errorf("the archive creates more than %d files and directories", maxUnpackEntries)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, d := range missing {
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
		u.dirs[d] = true
	}
	return nil
}

// addObject counts a file or a link.
func (u *unpacker) addObject() error {
	if u.objects++; u.objects > maxUnpackEntries {
		return fmt.Errorf("the archive creates more than %d files and directories", maxUnpackEntries)
	}
	return nil
}

// underLink reports whether p, or a directory above it inside dstDir, is a symlink
// the archive created. Writing there would follow the link.
func (u *unpacker) underLink(p string) bool {
	for d := p; d != u.dstDir && within(u.dstDir, d); d = filepath.Dir(d) {
		if u.links[d] {
			return true
		}
	}
	return false
}

// entry extracts one entry when it is selected, and reports whether it was.
func (u *unpacker) entry(tr *tar.Reader, hdr *tar.Header) (bool, error) {
	// `git archive` and GitHub tarballs begin with a pax global header, which holds
	// metadata (the commit id) and no file.
	if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
		return false, nil
	}
	if len(hdr.Name) > maxUnpackNameLen {
		return false, fmt.Errorf("an archive entry name is longer than %d bytes", maxUnpackNameLen)
	}
	name := path.Clean(hdr.Name)
	if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
		if name == "." {
			return false, nil
		}
		return false, fmt.Errorf("archive entry %q is outside the archive", hdr.Name)
	}
	if u.member != "" && name != u.member && !strings.HasPrefix(name, u.member+"/") {
		return false, nil
	}
	// As in GNU tar, the elements that are dropped are counted on the name as the
	// archive gives it: "." is a component like any other, so with stripComponents 1
	// "./pkg/file" becomes "pkg/file", and "top/./README" with 2 becomes "README".
	// Only empty elements (a doubled slash) are not counted.
	comps := strings.FieldsFunc(hdr.Name, func(r rune) bool { return r == '/' })
	if len(comps) <= u.strip {
		return false, nil
	}
	rel := path.Clean(strings.Join(comps[u.strip:], "/"))
	if rel == "." {
		return false, nil
	}
	target := filepath.Join(u.dstDir, filepath.FromSlash(rel))
	if !within(u.dstDir, target) {
		return false, fmt.Errorf("archive entry %q escapes the destination", hdr.Name)
	}
	if u.underLink(filepath.Dir(target)) {
		return false, fmt.Errorf("archive entry %q would be written through a symlink of the archive", hdr.Name)
	}
	// A later entry replaces an earlier one; a link is replaced, never followed.
	if u.links[target] {
		if err := os.Remove(target); err != nil {
			return false, err
		}
		delete(u.links, target)
		delete(u.dirs, target) // a link replaced a directory of that name
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		// A directory replaces a file of that name, as a file replaces a directory.
		if fi, err := os.Lstat(target); err == nil && !fi.IsDir() {
			if err := os.Remove(target); err != nil {
				return false, err
			}
		}
		if err := u.ensureDir(target); err != nil {
			return false, err
		}
		// The directory keeps its ordinary permission bits, except that the owner
		// always keeps rwx: a 0500 directory would stop the extraction writing into
		// it and the removal of the scratch tree. Directories the archive does not
		// list, only names files under, stay 0755.
		return true, os.Chmod(target, hdr.FileInfo().Mode().Perm()|0o700)
	case tar.TypeReg:
		if u.total += hdr.Size; u.total > maxUnpackTotal {
			return false, fmt.Errorf("the archive unpacks to more than %d bytes", maxUnpackTotal)
		}
		delete(u.dirs, target) // a file replaces a directory of that name
		if err := u.ensureDir(filepath.Dir(target)); err != nil {
			return false, err
		}
		if err := u.addObject(); err != nil {
			return false, err
		}
		return true, writeUnpacked(tr, hdr, target)
	case tar.TypeSymlink:
		delete(u.dirs, target) // a link replaces a directory of that name
		if err := u.ensureDir(filepath.Dir(target)); err != nil {
			return false, err
		}
		if err := u.addObject(); err != nil {
			return false, err
		}
		if err := writeUnpackedLink(hdr, target, u.dstDir); err != nil {
			return false, err
		}
		u.links[target] = true
		return true, nil
	default:
		return false, fmt.Errorf("archive entry %q has an unsupported type (only directories, files and links are allowed)", hdr.Name)
	}
}

// checkLinks resolves every symlink of the unpacked tree and refuses one that leads
// out of the tree. The check at creation time is lexical; a chain such as a -> . and
// b -> a/.. looks harmless name by name but climbs out when resolved.
func (u *unpacker) checkLinks() error {
	return filepath.WalkDir(u.dstDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		rel, rerr := filepath.Rel(u.dstDir, p)
		if rerr != nil {
			return rerr
		}
		if err := resolveWithin(u.dstDir, rel); err != nil {
			return fmt.Errorf("archive link %q %w", rel, err)
		}
		return nil
	})
}

// maxLinkHops bounds the links followed while resolving one path.
const maxLinkHops = 40

// resolveWithin follows the links of rel, a path inside root, one component at a
// time and fails when the result would leave root: an absolute link, a ".." at the
// top, or a loop. It never asks the host's filesystem to resolve a path outside
// root, and a path that does not exist (yet) is walked on lexically, so a ".." after
// a missing name cannot climb above root unnoticed. Unlike resolveInRootInfo, which
// clamps an escape at the root and fails on a missing name, this refuses the escape
// and tolerates the missing name, because it checks links that are about to be made.
func resolveWithin(root, rel string) error {
	queue := strings.Split(filepath.ToSlash(rel), "/")
	var cur []string
	// gone[i] is true when cur[i] does not exist in the tree. A ".." after such a
	// name cannot be followed lexically: the image may hold a link of that name
	// that the merge would step through.
	var gone []bool
	hops := 0
	for len(queue) > 0 {
		comp := queue[0]
		queue = queue[1:]
		switch comp {
		case "", ".":
			continue
		case "..":
			if len(cur) == 0 {
				return fmt.Errorf("leads outside the unpacked directory")
			}
			if gone[len(gone)-1] {
				return fmt.Errorf("goes up from %q, which is not in the unpacked directory", cur[len(cur)-1])
			}
			cur, gone = cur[:len(cur)-1], gone[:len(gone)-1]
			continue
		}
		cur = append(cur, comp)
		gone = append(gone, false)
		fi, err := os.Lstat(filepath.Join(append([]string{root}, cur...)...))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				gone[len(gone)-1] = true
				continue
			}
			return fmt.Errorf("cannot be resolved: %w", err)
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if hops++; hops > maxLinkHops {
			return fmt.Errorf("is part of a link loop")
		}
		target, err := os.Readlink(filepath.Join(append([]string{root}, cur...)...))
		if err != nil {
			return fmt.Errorf("cannot be read: %w", err)
		}
		if path.IsAbs(target) {
			return fmt.Errorf("is absolute and leads outside the unpacked directory")
		}
		cur, gone = cur[:len(cur)-1], gone[:len(gone)-1]
		queue = append(strings.Split(target, "/"), queue...)
	}
	return nil
}

func writeUnpacked(tr *tar.Reader, hdr *tar.Header, target string) error {
	if hdr.Size > maxUnpackFileSize {
		return fmt.Errorf("archive entry %q is larger than %d bytes", hdr.Name, maxUnpackFileSize)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	// The ordinary permission bits of the archive are kept (a 0600 file stays 0600);
	// Perm() drops setuid, setgid and sticky.
	mode := hdr.FileInfo().Mode().Perm()
	// A repeated name replaces the earlier file. O_EXCL makes the create refuse to
	// follow a symlink that is somehow already there.
	if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replace %s: %w", target, err)
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", target, err)
	}
	// The create is subject to the umask; the mode is a property of the file.
	if err := out.Chmod(mode); err != nil {
		out.Close()
		return fmt.Errorf("set the mode of %s: %w", target, err)
	}
	if _, err := io.Copy(out, io.LimitReader(tr, maxUnpackFileSize)); err != nil {
		out.Close()
		return fmt.Errorf("extract %q: %w", hdr.Name, err)
	}
	return out.Close()
}

func writeUnpackedLink(hdr *tar.Header, target, dstDir string) error {
	if path.IsAbs(hdr.Linkname) || !within(dstDir, filepath.Join(filepath.Dir(target), filepath.FromSlash(hdr.Linkname))) {
		return fmt.Errorf("archive link %q points outside the unpacked directory", hdr.Name)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	_ = os.Remove(target)
	return os.Symlink(hdr.Linkname, target)
}

// within reports whether target is dir or below it.
func within(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// confinedChrootDest returns the host path for the in-image path final, following
// the symlinks the image itself uses (on a merged-/usr Ubuntu, /lib is a link to
// usr/lib) but never leaving rootMount. A ".." in final that would climb out of the
// root is rejected. The final component is returned as it is, even when it is a
// symlink: the caller decides what to do with it and must not write through it.
func confinedChrootDest(rootMount, final string) (string, error) {
	if _, err := safeChrootDest(rootMount, final); err != nil {
		return "", err
	}
	parts := strings.Split(strings.Trim(path.Clean("/"+final), "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		host, err := resolveInRootDir(rootMount, "/"+strings.Join(parts[:i], "/"))
		if err != nil {
			if missing(err) {
				continue
			}
			// Not finding a directory is expected; failing to look is not, and a
			// directory that cannot be seen could be a link out of the image.
			return "", fmt.Errorf("%s: %w", final, err)
		}
		// The part of the path that did not resolve must hold no link either: a
		// dangling absolute link, for one, names a host path that root's mkdir and cp
		// would follow. The final component is left to the caller.
		cur := host
		for _, part := range parts[i : len(parts)-1] {
			cur = filepath.Join(cur, part)
			fi, lerr := os.Lstat(cur)
			if lerr != nil {
				if missing(lerr) {
					break // not there yet: nothing below it to follow
				}
				return "", fmt.Errorf("%s: %w", final, lerr)
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("%s: %s is a symlink that does not resolve inside the image", final, strings.TrimPrefix(cur, filepath.Clean(rootMount)))
			}
		}
		dst := filepath.Join(append([]string{host}, parts[i:]...)...)
		if !within(rootMount, dst) {
			return "", fmt.Errorf("%s resolves outside the image root", final)
		}
		return dst, nil
	}
	return "", fmt.Errorf("cannot resolve %s inside the image root", final)
}
