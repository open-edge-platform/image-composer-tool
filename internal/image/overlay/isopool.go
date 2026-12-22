package overlay

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// The Ubuntu installer ships a package pool on the media: an apt repository under
// /pool and /dists that the installer (and, on 26.04, the installed system's
// cdrom.sources) uses to install the kernel and other packages without a network.
// An ISO overlay in pool mode adds its resolved packages to that repository. Only
// the packages and the metadata that changes are written, into a staging tree that
// is merged over the ISO when the new ISO is built.

const (
	poolComponent = "main"
	// poolDefaultArch is the architecture of the pool index an isoPool reads when it
	// is given none.
	poolDefaultArch = "amd64"
	// poolIndexRelPath is the index of the default architecture, relative to the suite.
	poolIndexRelPath = poolComponent + "/binary-" + poolDefaultArch + "/Packages"
)

// debControlFn reads a deb's control file; it is a seam so pool staging is
// unit-testable without dpkg-deb.
var debControlFn = debControl

// poolDeb is one package to add to the pool.
type poolDeb struct {
	pkg  ResolvedPackage
	path string // the downloaded .deb on the host
}

// isoPool stages additions to an ISO's package pool.
type isoPool struct {
	isoRoot string // the mounted ISO, read for the existing metadata
	stage   string // staging tree the changes are written to
	suite   string // the apt suite the pool serves, e.g. resolute
	arch    string // the deb architecture of the pool index, e.g. amd64 or arm64; amd64 when empty

	// components are the components the media's enabled binary sources offer for the
	// suite; nil means all. A package found in another one is not installable offline,
	// so it is not counted as already there.
	components []string

	// beforeStage, when set, runs once before the first archive is staged: the checks
	// that are needed only when the pool changes (that the host tools are there).
	beforeStage func() error

	// release is the suite's Release text (or InRelease), read once; haveRelease tells
	// whether there was one to read.
	release     string
	haveRelease bool
	releaseRead bool
}

// indexRel is the Packages index the overlay extends, relative to the suite.
func (p *isoPool) indexRel() string {
	return poolComponent + "/binary-" + p.archOrDefault() + "/Packages"
}

// archOrDefault is the architecture of the pool index, amd64 when none was given.
func (p *isoPool) archOrDefault() string {
	if p.arch == "" {
		return poolDefaultArch
	}
	return p.arch
}

// check refuses a pool whose suite or architecture could name a path other than a
// plain directory: both come from the ISO or the target and are joined into paths.
func (p *isoPool) check() error {
	if !aptSuitePattern.MatchString(p.suite) {
		return fmt.Errorf("the ISO's apt suite %q is not a plain suite name", p.suite)
	}
	if p.arch != "" && !aptSuitePattern.MatchString(p.arch) {
		return fmt.Errorf("the architecture %q is not a plain name", p.arch)
	}
	return nil
}

// poolDebsFromPlan pairs every package the plan installs with its downloaded file.
func poolDebsFromPlan(plan *ResolutionPlan) ([]poolDeb, error) {
	items, err := planInstalls(plan)
	if err != nil {
		return nil, err
	}
	out := make([]poolDeb, 0, len(items))
	for _, it := range items {
		out = append(out, poolDeb{pkg: it.pkg, path: filepath.Join(plan.DownloadDir, it.artifact)})
	}
	return out, nil
}

// add copies the packages into the staging tree, appends their stanzas to the
// suite's Packages index, and refreshes the Release file's checksums. It returns
// the staging-relative paths of every file it wrote, and the packages skipped
// because the pool already carries that exact version.
func (p *isoPool) add(debs []poolDeb) (written, skipped []string, err error) {
	if err := p.check(); err != nil {
		return nil, nil, err
	}
	indexPath := path.Join("dists", p.suite, p.indexRel())
	// The index of main is read when the media offers it, or when a package has to be
	// added to it: a media that offers only another component and needs no change has
	// no use for it.
	var index []byte
	var hadPlain, indexRead bool
	readIndex := func() error {
		if indexRead {
			return nil
		}
		data, plain, err := p.readIndexOf(p.indexRel(), indexPath)
		if err != nil {
			return fmt.Errorf("read the pool index %s: %w", indexPath, err)
		}
		index, hadPlain, indexRead = data, plain, true
		return nil
	}
	have := map[string]poolEntry{}
	if p.offers(poolComponent) {
		if err := readIndex(); err != nil {
			return nil, nil, err
		}
		have = packagesInIndex(index)
	}
	// A package can already be in another component (restricted, say). It is found
	// there, so it is skipped or checked against the media and not added to main again.
	others, err := p.otherComponentPackages()
	if err != nil {
		return nil, nil, err
	}
	for k, e := range others {
		if _, ok := have[k]; !ok {
			have[k] = e
		}
	}

	var stanzas bytes.Buffer
	checked := false
	for _, d := range debs {
		key := packageKey(d.pkg.Name, d.pkg.Version, d.pkg.Arch)
		if entry, ok := have[key]; ok {
			// The ISO has this exact package. Skipping the download is right only when
			// the file on the media is that very archive; otherwise apt would install
			// other bytes than the ones the build checked, or none.
			if err := p.sameOnMedia(d, entry); err != nil {
				return nil, nil, err
			}
			skipped = append(skipped, d.pkg.Name+"="+d.pkg.Version)
			continue
		}
		// The checks of the media as a whole run once, before the first archive is staged:
		// the paths of the baseline's indexes do not change while the archives are staged.
		if !checked {
			if err := p.checkMedia(indexPath); err != nil {
				return nil, nil, err
			}
			checked = true
		}
		stanza, rel, serr := p.stagePackage(d)
		if serr != nil {
			return nil, nil, serr
		}
		stanzas.WriteString(stanza)
		written = append(written, rel)
	}
	if stanzas.Len() == 0 {
		return written, skipped, nil
	}
	if err := readIndex(); err != nil {
		return nil, nil, err
	}
	meta, err := p.writeIndex(index, stanzas.Bytes(), hadPlain)
	if err != nil {
		return nil, nil, err
	}
	return append(written, meta...), skipped, nil
}

// checkMedia makes the checks that apply once the index has to change.
func (p *isoPool) checkMedia(indexPath string) error {
	// apt prefers a signed InRelease over Release plus Release.gpg, so one left on
	// the media would describe the old index and be rejected. Stock Ubuntu media carry
	// none; one that does is not supported rather than built into a pool apt refuses.
	// It matters only once the index has to change: packages already on the media
	// as the verified archive need no change.
	// The new files are laid over the ISO's tree along the index's path. Over a link
	// (a suite alias such as stable, say) they would hide it, and the indexes this
	// does not rewrite would be gone from the new ISO. Checked first: the InRelease
	// below is looked at through the directories of that path.
	if err := p.checkNoLinksInIndexPath(indexPath); err != nil {
		return err
	}
	// Not followed: a link at InRelease is an InRelease too, whatever it leads to.
	if _, ierr := os.Lstat(filepath.Join(p.isoRoot, "dists", p.suite, "InRelease")); ierr == nil {
		return fmt.Errorf("the ISO carries dists/%s/InRelease, which this overlay would leave stale; it is not supported", p.suite)
	}
	if err := p.checkNoAliasOfRewrittenIndex(); err != nil {
		return err
	}
	if p.beforeStage != nil {
		if err := p.beforeStage(); err != nil {
			return err
		}
		p.beforeStage = nil
	}
	return nil
}

// otherComponentPackages lists the packages of the suite's components other than
// the one the overlay extends, for the architecture of the pool. A component without
// an index for it is skipped.
func (p *isoPool) otherComponentPackages() (map[string]poolEntry, error) {
	out := map[string]poolEntry{}
	// The suite directory itself can be a link into /cdrom: it is read where it leads.
	suiteRel, ok := canonicalMediaPath(p.isoRoot, path.Join("dists", p.suite))
	if !ok {
		return nil, fmt.Errorf("dists/%s of the ISO leads out of the media", p.suite)
	}
	entries, err := os.ReadDir(filepath.Join(p.isoRoot, filepath.FromSlash(suiteRel)))
	if err != nil {
		return nil, fmt.Errorf("read dists/%s: %w", p.suite, err)
	}
	for _, e := range entries {
		if e.Name() == poolComponent || !aptSuitePattern.MatchString(e.Name()) || !p.offers(e.Name()) {
			continue
		}
		// A component can be a link to another directory, which apt reads through, as the
		// installer does: with the media at /cdrom. A file such as Release is not a component.
		if !e.IsDir() {
			canonical, ok := canonicalMediaPath(p.isoRoot, path.Join("dists", p.suite, e.Name()))
			if !ok {
				continue
			}
			if fi, err := os.Lstat(filepath.Join(p.isoRoot, filepath.FromSlash(canonical))); err != nil || !fi.IsDir() {
				continue
			}
		}
		inSuite := path.Join(e.Name(), "binary-"+p.archOrDefault(), "Packages")
		rel := path.Join("dists", p.suite, inSuite)
		data, _, err := p.readIndexOf(inSuite, rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the pool index %s: %w", rel, err)
		}
		for k, v := range packagesInIndex(data) {
			out[k] = v
		}
	}
	return out, nil
}

// walkMedia follows rel, a path of the media (slash-separated, no leading slash), one
// component at a time as the installer does, with the media at /cdrom. visited holds the
// path of every component examined, with the links before it resolved. absolute reports a
// path that cannot be followed on the media: a link on the way whose target is absolute: the installer reads that from its own root,
// where the media's files are not, so it does not lead where the builder would look.
func walkMedia(root, rel string) (visited []string, absolute bool) {
	visited, _, absolute = walkMediaTo(root, rel)
	return visited, absolute
}

// canonicalMediaPath returns where rel leads on the media, with every link resolved the
// way the installer does, and false for a path that leaves the media. Reading the
// canonical path, which holds no link, is how the builder reads what the installer reads.
func canonicalMediaPath(root, rel string) (string, bool) {
	_, final, abs := walkMediaTo(root, rel)
	return final, !abs
}

// walkMediaTo is walkMedia that also returns the path the walk ends at.
func walkMediaTo(root, rel string) (visited []string, final string, absolute bool) {
	cur := ""
	rest := strings.Split(rel, "/")
	for steps := 0; len(rest) > 0 && steps < 255; steps++ {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			// At the root of the media, .. leaves /cdrom: it does not lead to a file of the
			// media, so the walk ends there with the names it has examined.
			if cur == "" {
				return visited, "", true
			}
			cur = path.Dir(cur)
			if cur == "." {
				cur = ""
			}
			continue
		}
		next := path.Join(cur, part)
		visited = append(visited, next)
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(next)))
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			// A component that is missing, or is no directory, cannot be walked through:
			// the system stops there, whatever follows (missing/../x is not x, and
			// file.deb/ is not file.deb: a trailing slash needs a directory too).
			if (err != nil || !fi.IsDir()) && len(rest) > 0 {
				return visited, "", true
			}
			cur = next
			continue
		}
		target, err := os.Readlink(filepath.Join(root, filepath.FromSlash(next)))
		if err != nil {
			return visited, cur, false
		}
		target = filepath.ToSlash(target)
		if filepath.IsAbs(target) {
			// The media is at /cdrom in the installer, so a link into it leads to a file of
			// the media, walked component by component like any other path (dot components
			// are skipped, missing ones stop the walk); any other absolute link leads to
			// the installer's own files.
			inMedia, ok := strings.CutPrefix(target, "/cdrom/")
			if target == "/cdrom" {
				inMedia, ok = "", true
			}
			if !ok {
				return visited, cur, true
			}
			cur = ""
			rest = append(strings.Split(inMedia, "/"), rest...)
			continue
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return visited, cur, false
}

// checkNoAliasOfRewrittenIndex refuses a file of any suite of the media that goes through
// a file the overlay replaces: the new index would be served through it too, while the
// signed checksum of that suite keeps the old one, and apt rejects it; and a link to the
// replaced Release or Release.gpg would show apt a signature that no longer matches. Links
// of any depth count, and links inside a component directory; a path that only shares a
// file with a replaced one, without passing through its name, is not affected.
func (p *isoPool) checkNoAliasOfRewrittenIndex() error {
	indexRel := p.indexRel()
	own := path.Join("dists", p.suite)
	replaced := map[string]bool{
		path.Join(own, indexRel):       true,
		path.Join(own, indexRel+".gz"): true,
		path.Join(own, "Release"):      true,
		path.Join(own, "Release.gpg"):  true,
	}
	suites := []string{p.suite}
	if entries, err := os.ReadDir(filepath.Join(p.isoRoot, "dists")); err == nil {
		mine, merr := classifySuiteDir(p.isoRoot, p.suite)
		for _, e := range entries {
			if e.Name() == p.suite || !aptSuitePattern.MatchString(e.Name()) {
				continue
			}
			// A name that leads to the same directory is the suite itself.
			if other, oerr := classifySuiteDir(p.isoRoot, e.Name()); merr == nil && oerr == nil && other == mine {
				continue
			}
			suites = append(suites, e.Name())
		}
	}
	for _, name := range suites {
		if err := p.checkSuiteFiles(name, replaced); err != nil {
			return err
		}
	}
	return nil
}

// checkSuiteFiles walks the files of the suite directory name that apt reads (what its
// Release lists, and the Release files themselves) and refuses one that goes through a
// replaced file. The suite's own files that are replaced are not walked.
func (p *isoPool) checkSuiteFiles(name string, replaced map[string]bool) error {
	dir := path.Join("dists", name)
	files := []string{"Release", "Release.gpg", "InRelease"}
	// A suite can publish only the clear-signed InRelease; its checksum entries are the
	// same lines as the Release file's.
	for _, signed := range []string{"Release", "InRelease"} {
		// Read where the installer reads it: a link into /cdrom leads into the media.
		canonical, ok := canonicalMediaPath(p.isoRoot, path.Join(dir, signed))
		if !ok {
			continue
		}
		data, err := readConfinedFile(p.isoRoot, canonical, maxISORelease)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			// Its entries cannot be checked, so the suite cannot be told safe from stale.
			return fmt.Errorf("read dists/%s/%s of the ISO to check what it links to: %w", name, signed, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if m := releaseEntryPattern.FindStringSubmatch(line); m != nil {
				files = append(files, m[2])
			}
		}
	}
	seen := map[string]bool{}
	for _, f := range files {
		full := path.Join(dir, f)
		if seen[full] || (name == p.suite && replaced[full]) {
			continue
		}
		seen[full] = true
		visited, _ := walkMedia(p.isoRoot, full)
		for _, v := range visited {
			if replaced[v] {
				return fmt.Errorf("%s of the ISO leads through %s, which the overlay rewrites; the signed checksums of the suite would be stale for it", full, v)
			}
		}
	}
	return nil
}

// offers reports whether the media's sources make apt read the component's index.
func (p *isoPool) offers(component string) bool {
	return p.components == nil || slices.Contains(p.components, component)
}

// checkNoLinksInIndexPath refuses a link among the directories of the index's path
// on the media.
func (p *isoPool) checkNoLinksInIndexPath(indexPath string) error {
	return p.checkNoLinksIn(path.Dir(indexPath))
}

// checkNoLinksIn refuses a link among the directories of dir (a path of the ISO) on
// the media: files laid over a link would hide it.
func (p *isoPool) checkNoLinksIn(dir string) error {
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		if fi, err := os.Lstat(filepath.Join(p.isoRoot, filepath.FromSlash(cur))); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s of the ISO is a link; the pool cannot be extended through it", cur)
		}
	}
	return nil
}

// sameOnMedia checks that the file the ISO's index lists for a package is on the
// media and is the verified download.
func (p *isoPool) sameOnMedia(d poolDeb, entry poolEntry) error {
	name := d.pkg.Name + "=" + d.pkg.Version
	if entry.filename == "" {
		return fmt.Errorf("the ISO's pool index lists %s without a Filename, so it cannot be checked against the download", name)
	}
	// The file is read where the builder resolves it; the installer reads the same path
	// from /cdrom, and a link on the way that leads elsewhere there would show it other
	// bytes than the ones verified here.
	canonical, ok := canonicalMediaPath(p.isoRoot, entry.filename)
	if !ok {
		return fmt.Errorf("the ISO's pool lists %s at %s, which is reached through a link the installer reads from its own root; it cannot be checked against the download", name, entry.filename)
	}
	host, err := resolveInRoot(p.isoRoot, "/"+canonical)
	if err != nil {
		return fmt.Errorf("the ISO's pool lists %s, but its file %s is not on the media: %w", name, entry.filename, err)
	}
	_, onMedia, _, err := debChecksums(host)
	if err != nil {
		return err
	}
	_, downloaded, _, err := debChecksums(d.path)
	if err != nil {
		return err
	}
	if onMedia != downloaded {
		return fmt.Errorf("the ISO's pool already has %s, but its file %s differs from the package the build downloaded and verified", name, entry.filename)
	}
	return nil
}

// stagePackage copies one deb into the pool tree and returns its Packages stanza
// and its staging-relative path.
func (p *isoPool) stagePackage(d poolDeb) (stanza, rel string, err error) {
	control, err := debControlFn(d.path)
	if err != nil {
		return "", "", err
	}
	if err := checkDebMatchesPlan(control, d.pkg, p.archOrDefault()); err != nil {
		return "", "", fmt.Errorf("%s: %w", filepath.Base(d.path), err)
	}
	md5sum, sha, size, err := debChecksums(d.path)
	if err != nil {
		return "", "", err
	}
	if !poolPackageName.MatchString(d.pkg.Name) {
		return "", "", fmt.Errorf("the package name %q is not a valid Debian package name", d.pkg.Name)
	}
	file := filepath.Base(d.path)
	rel = poolPath(d.pkg.Name, file)
	// A file name carries no epoch, so another version of the package can have the
	// name of a file the media (or this build) already has; writing it there would
	// replace the bytes the existing index entry describes.
	if p.poolFileExists(rel) {
		file = sha[:12] + "_" + file
		rel = poolPath(d.pkg.Name, file)
		// The distinct name can be taken as well (by a file the index does not list,
		// say): the copy would replace it in the new ISO, so it is refused.
		if p.poolFileExists(rel) {
			return "", "", fmt.Errorf("the ISO's pool already has the files %s and %s, so %s=%s cannot be added without replacing one of them",
				poolPath(d.pkg.Name, filepath.Base(d.path)), rel, d.pkg.Name, d.pkg.Version)
		}
	}
	// The archive goes to the same directory of the new ISO as the one it is listed in;
	// a link there on the media would be hidden, with the files the index lists.
	if err := p.checkNoLinksIn(path.Dir(rel)); err != nil {
		return "", "", err
	}
	dst := filepath.Join(p.stage, rel)
	if !within(p.stage, dst) {
		return "", "", fmt.Errorf("%s would be written outside the staging directory", rel)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", "", fmt.Errorf("create the pool directory for %s: %w", d.pkg.Name, err)
	}
	if err := copyLocalFile(d.path, dst); err != nil {
		return "", "", fmt.Errorf("copy %s into the pool: %w", filepath.Base(d.path), err)
	}
	return packagesStanza(control, rel, size, md5sum, sha), rel, nil
}

// checkDebMatchesPlan refuses a deb whose control file names another package, version or
// architecture than the plan: the index is built from the control file, but the installer is
// asked for the planned package, so it would not find it or would install another one.
func checkDebMatchesPlan(control string, pkg ResolvedPackage, poolArch string) error {
	fields := map[string]string{}
	for _, line := range strings.Split(control, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if name, value, ok := strings.Cut(line, ":"); ok {
			fields[strings.ToLower(name)] = strings.TrimSpace(value)
		}
	}
	if got := fields["package"]; got != pkg.Name {
		return fmt.Errorf("the archive is for package %q, but the plan asks for %q", got, pkg.Name)
	}
	if got := fields["version"]; got != pkg.Version {
		return fmt.Errorf("the archive of %s is version %q, but the plan asks for %q", pkg.Name, got, pkg.Version)
	}
	got := fields["architecture"]
	if pkg.Arch != "" && got != pkg.Arch {
		return fmt.Errorf("the archive of %s is for architecture %q, but the plan asks for %q", pkg.Name, got, pkg.Arch)
	}
	if got != "all" && got != poolArch {
		return fmt.Errorf("the archive of %s is for architecture %q, but the pool serves %q", pkg.Name, got, poolArch)
	}
	return nil
}

// poolPackageName is a Debian package name.
var poolPackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)

// poolFileExists reports whether the ISO or the staging tree already has the file rel.
// The name counts as taken when anything is there, a link included: the copy would
// replace it in the new ISO, whatever it leads to.
func (p *isoPool) poolFileExists(rel string) bool {
	if _, err := os.Lstat(filepath.Join(p.stage, rel)); err == nil {
		return true
	}
	// The directory is resolved as the installer does; the file name itself is not.
	dir, ok := canonicalMediaPath(p.isoRoot, path.Dir(rel))
	if !ok {
		return false // the directory leads away; checkNoLinksIn refuses it with a reason
	}
	_, err := os.Lstat(filepath.Join(p.isoRoot, filepath.FromSlash(dir), path.Base(rel)))
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// maxPoolIndexSize caps an index read from the ISO, compressed or not.
var maxPoolIndexSize = 1 << 30

// suiteRelease returns the text of the suite's InRelease, which apt prefers, or of its
// Release when there is none, read where the installer reads it. It reports false when neither
// can be read.
func (p *isoPool) suiteRelease() (string, bool) {
	if p.releaseRead {
		return p.release, p.haveRelease
	}
	p.releaseRead = true
	for _, name := range []string{"InRelease", "Release"} {
		canonical, ok := canonicalMediaPath(p.isoRoot, path.Join("dists", p.suite, name))
		if !ok {
			continue
		}
		if data, err := readConfinedFile(p.isoRoot, canonical, maxISORelease); err == nil {
			p.release, p.haveRelease = string(data), true
			break
		}
	}
	return p.release, p.haveRelease
}

// readIndexOf reads the index inSuite (a path below the suite directory) found at rel on
// the media. apt reads only the forms the suite's metadata lists, so only those are read:
// a plain index that is on the media but unlisted is not what the installer sees. An index
// that is listed only in a form the overlay does not read (xz, say) is an error, and one
// that is not listed at all is not there. A suite with no readable Release or InRelease is
// read as before, plain first.
func (p *isoPool) readIndexOf(inSuite, rel string) ([]byte, bool, error) {
	allowPlain, allowGz := true, true
	if release, ok := p.suiteRelease(); ok {
		allowPlain, allowGz = releaseLists(release, inSuite), releaseLists(release, inSuite+".gz")
		if !allowPlain && !allowGz {
			if other := otherIndexForms(release, inSuite); other != "" {
				return nil, false, fmt.Errorf("the suite lists %s only as %s, a form the overlay does not read", inSuite, other)
			}
			return nil, false, fmt.Errorf("the suite does not list %s: %w", inSuite, fs.ErrNotExist)
		}
	}
	return readPoolIndex(p.isoRoot, rel, allowPlain, allowGz)
}

// otherIndexForms names a form of the index (Packages.xz, Packages.diff/Index, ...) the
// Release lists, or "" when it lists none.
func otherIndexForms(release, indexRel string) string {
	for _, line := range strings.Split(release, "\n") {
		if m := releaseEntryPattern.FindStringSubmatch(line); m != nil && strings.HasPrefix(m[2], indexRel+".") {
			return m[2]
		}
	}
	return ""
}

// readPoolIndex reads the Packages index rel of the ISO mounted at root, links resolved
// inside the ISO. Ubuntu 26.04 media carry both the plain file and its gzip; 24.04
// media carry only the gzip. It reports whether the plain file exists, so the overlay
// keeps the same set of files.
func readPoolIndex(root, rel string, allowPlain, allowGz bool) (index []byte, hadPlain bool, err error) {
	// The index is read where the installer reads it: links resolved with the media at
	// /cdrom. The plain file and the gzip are two files, and either is enough: the one
	// the Release file does not advertise may be a path that leads nowhere.
	notThere := fmt.Errorf("%s is not a file of the media: %w", rel, fs.ErrNotExist)
	if plainRel, ok := canonicalMediaPath(root, rel); ok && allowPlain {
		data, rerr := readConfinedFile(root, plainRel, int64(maxPoolIndexSize))
		if rerr == nil {
			return data, true, nil
		}
		if !errors.Is(rerr, fs.ErrNotExist) {
			return nil, false, rerr
		}
		notThere = rerr
	}
	gzRel, ok := canonicalMediaPath(root, rel+".gz")
	if !ok || !allowGz {
		return nil, false, notThere
	}
	host, gzErr := resolveInRoot(root, "/"+gzRel)
	if gzErr != nil {
		return nil, false, notThere
	}
	f, gzErr := os.Open(host)
	if gzErr != nil {
		return nil, false, notThere
	}
	defer f.Close()
	zr, gzErr := gzip.NewReader(f)
	if gzErr != nil {
		return nil, false, fmt.Errorf("read %s.gz: %w", rel, gzErr)
	}
	defer zr.Close()
	data, gzErr := io.ReadAll(io.LimitReader(zr, int64(maxPoolIndexSize)+1))
	if gzErr != nil {
		return nil, false, fmt.Errorf("read %s.gz: %w", rel, gzErr)
	}
	if len(data) > maxPoolIndexSize {
		return nil, false, fmt.Errorf("%s.gz is larger than %d bytes uncompressed", rel, maxPoolIndexSize)
	}
	return data, false, nil
}

// writeIndex writes the extended Packages index (only when the ISO has the plain
// file) and its gzip, then the Release file with refreshed checksums, and returns
// their staging-relative paths.
func (p *isoPool) writeIndex(index, stanzas []byte, writePlain bool) ([]string, error) {
	merged := append(bytes.TrimRight(index, "\n"), '\n', '\n')
	merged = append(merged, stanzas...)
	var gz bytes.Buffer
	zw, err := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(merged); err != nil {
		return nil, fmt.Errorf("compress the pool index: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("compress the pool index: %w", err)
	}

	suiteDir := filepath.Join("dists", p.suite)
	releaseRel, ok := canonicalMediaPath(p.isoRoot, path.Join("dists", p.suite, "Release"))
	if !ok {
		return nil, fmt.Errorf("read the pool Release file: dists/%s/Release leads out of the media", p.suite)
	}
	release, err := readConfinedFile(p.isoRoot, releaseRel, maxISORelease)
	if err != nil {
		return nil, fmt.Errorf("read the pool Release file: %w", err)
	}
	// The Release file lists the plain index even on media that do not carry it
	// (24.04); its entry is refreshed too, so none is left stale.
	indexRel := p.indexRel()
	hashes := map[string][]byte{indexRel + ".gz": gz.Bytes()}
	if writePlain || releaseLists(string(release), indexRel) {
		hashes[indexRel] = merged
	}
	newRelease, err := updateReleaseHashes(string(release), hashes)
	if err != nil {
		return nil, err
	}
	// Only the gzip and the plain index are rewritten. An xz, bz2 or pdiff index the
	// Release file also lists would describe the old package list, and apt prefers
	// them to the gzip: they are no longer listed, so apt uses the new files.
	newRelease = dropStaleIndexVariants(newRelease, indexRel)
	files := map[string][]byte{
		filepath.Join(suiteDir, indexRel+".gz"): gz.Bytes(),
		filepath.Join(suiteDir, "Release"):      []byte(newRelease),
	}
	if writePlain {
		files[filepath.Join(suiteDir, indexRel)] = merged
	}
	rels := make([]string, 0, len(files))
	for rel, data := range files {
		if err := writeStaged(p.stage, rel, data); err != nil {
			return nil, err
		}
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	return rels, nil
}

// writeStaged writes data to rel under stage, creating directories.
func writeStaged(stage, rel string, data []byte) error {
	dst := filepath.Join(stage, rel)
	if !within(stage, dst) {
		return fmt.Errorf("%s would be written outside the staging directory", rel)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", rel, err)
	}
	return nil
}

// debControl returns the control file of a deb.
func debControl(debPath string) (string, error) {
	out, err := shell.ExecCmd("dpkg-deb -f "+shell.QuoteArg(debPath), false, shell.HostPath, nil)
	if err != nil {
		return "", fmt.Errorf("read the control file of %s: %w", filepath.Base(debPath), err)
	}
	return out, nil
}

// debChecksums returns the MD5, SHA-256 and size of a file.
func debChecksums(file string) (md5hex, sha256hex string, size int64, err error) {
	f, err := os.Open(file)
	if err != nil {
		return "", "", 0, fmt.Errorf("read %s: %w", filepath.Base(file), err)
	}
	defer f.Close()
	// MD5 is only the legacy "MD5sum" field of a Packages stanza, not a trust anchor.
	m, s := md5.New(), sha256.New()
	size, err = io.Copy(io.MultiWriter(m, s), f)
	if err != nil {
		return "", "", 0, fmt.Errorf("read %s: %w", filepath.Base(file), err)
	}
	return hex.EncodeToString(m.Sum(nil)), hex.EncodeToString(s.Sum(nil)), size, nil
}

var packagesStanzaOwnFields = map[string]bool{"filename": true, "size": true, "md5sum": true, "sha1": true, "sha256": true, "sha512": true}

// packagesStanza turns a deb's control file into a Packages index stanza: the
// control fields, minus any the index owns, plus where the file is and how to
// check it. The stanza ends with a blank line.
func packagesStanza(control, filename string, size int64, md5hex, sha256hex string) string {
	var b strings.Builder
	skipping := false
	for _, line := range strings.Split(strings.TrimRight(control, "\n"), "\n") {
		if line == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			name, _, _ := strings.Cut(line, ":")
			skipping = packagesStanzaOwnFields[strings.ToLower(name)]
		}
		if !skipping {
			b.WriteString(line + "\n")
		}
	}
	fmt.Fprintf(&b, "Filename: %s\nSize: %d\nMD5sum: %s\nSHA256: %s\n\n", filename, size, md5hex, sha256hex)
	return b.String()
}

func packageKey(name, version, arch string) string { return name + "|" + version + "|" + arch }

// poolEntry is what an index says about one package file.
type poolEntry struct{ filename string }

// packagesInIndex lists the name, version and architecture of every stanza, with
// the file each names.
func packagesInIndex(index []byte) map[string]poolEntry {
	out := map[string]poolEntry{}
	for _, stanza := range strings.Split(string(index), "\n\n") {
		var name, version, arch, filename string
		for _, line := range strings.Split(stanza, "\n") {
			switch {
			case strings.HasPrefix(line, "Filename: "):
				filename = strings.TrimSpace(line[len("Filename: "):])
			case strings.HasPrefix(line, "Package: "):
				name = strings.TrimSpace(line[len("Package: "):])
			case strings.HasPrefix(line, "Version: "):
				version = strings.TrimSpace(line[len("Version: "):])
			case strings.HasPrefix(line, "Architecture: "):
				arch = strings.TrimSpace(line[len("Architecture: "):])
			}
		}
		if name != "" {
			out[packageKey(name, version, arch)] = poolEntry{filename: filename}
		}
	}
	return out
}

// poolPath is where a package file goes in the pool: pool/main/<prefix>/<name>/,
// with the prefix the first letter, or "lib" and the letter for library names,
// as in an Ubuntu archive.
func poolPath(name, file string) string {
	prefix := name[:1]
	if strings.HasPrefix(name, "lib") && len(name) > 3 {
		prefix = name[:4]
	}
	return filepath.ToSlash(filepath.Join("pool", poolComponent, prefix, name, file))
}

// releaseHashFields maps a Release checksum block to its hash. The legacy MD5 and
// SHA-1 blocks are refreshed only so they do not go stale beside the SHA-256 one.
var releaseHashFields = map[string]func() hash.Hash{
	"MD5Sum": md5.New,
	"SHA1":   sha1.New,
	"SHA256": sha256.New,
	"SHA512": sha512.New,
}

var releaseEntryPattern = regexp.MustCompile(`^ ([0-9a-f]+) +[0-9]+ (\S+)$`)

// releaseLists reports whether a checksum block of the Release file has an entry
// for path.
func releaseLists(release, path string) bool {
	for _, line := range strings.Split(release, "\n") {
		if m := releaseEntryPattern.FindStringSubmatch(line); m != nil && m[2] == path {
			return true
		}
	}
	return false
}

// dropStaleIndexVariants removes from every checksum block of a Release file the
// entries of the index's other forms (Packages.xz, Packages.bz2, Packages.diff/...),
// which this overlay does not regenerate. The plain index and its gzip are kept.
func dropStaleIndexVariants(release, indexRel string) string {
	lines := strings.Split(release, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if m := releaseEntryPattern.FindStringSubmatch(line); m != nil &&
			strings.HasPrefix(m[2], indexRel+".") && m[2] != indexRel+".gz" {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// updateReleaseHashes rewrites, in every checksum block of a Release file, the
// entries of the given index files (keyed by their path relative to the suite).
// Each file must appear in at least one block, or apt would reject the new index.
func updateReleaseHashes(release string, files map[string][]byte) (string, error) {
	lines := strings.Split(release, "\n")
	var newHash func() hash.Hash
	seen := map[string]bool{}
	for i, line := range lines {
		if line != "" && line[0] != ' ' {
			field, _, _ := strings.Cut(line, ":")
			newHash = releaseHashFields[field]
			continue
		}
		m := releaseEntryPattern.FindStringSubmatch(line)
		if newHash == nil || m == nil {
			continue
		}
		data, ok := files[m[2]]
		if !ok {
			continue
		}
		h := newHash()
		h.Write(data)
		lines[i] = fmt.Sprintf(" %s %16d %s", hex.EncodeToString(h.Sum(nil)), len(data), m[2])
		seen[m[2]] = true
	}
	for path := range files {
		if !seen[path] {
			return "", fmt.Errorf("the pool Release file does not list %s", path)
		}
	}
	return strings.Join(lines, "\n"), nil
}
