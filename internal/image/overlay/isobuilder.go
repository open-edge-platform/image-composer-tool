package overlay

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/display"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// ImageBuilder is the overlay build lifecycle the providers drive: Preprocess opens
// the baseline and resolves the packages, Build applies the overlay, Postprocess
// writes the artifact and always releases everything it opened.
type ImageBuilder interface {
	Preprocess() error
	Build() error
	Postprocess(buildErr error) error
	Timings() []StageTiming
}

// NewImageBuilder returns the builder for the template's baseline: the ISO builder
// for an installer ISO baseline, the disk image builder otherwise.
func NewImageBuilder(template *config.ImageTemplate) (ImageBuilder, error) {
	if template != nil && template.IsISOOverlay() {
		return NewISOBuilder(template)
	}
	return NewBuilder(template)
}

// Seams over the impure tools, so the build orchestration is unit-testable.
var (
	// isoResolveFn resolves the packages and downloads them into the directory given.
	isoResolveFn = ResolveOverlayPackagesInto
	isoSquashFn  = squashLayer
	isoRepackFn  = repackISO
)

// ISOBuilder overlays an installer ISO and writes an ISO. The ISO's root filesystem
// layers are mounted read-only under an overlayfs, the usual overlay stages run
// against that root, and what they change becomes one more squashfs layer that the
// installer is told to use. Packages are not installed into the layer: they go into
// the ISO's package pool, from where the installer installs them offline.
type ISOBuilder struct {
	template *config.ImageTemplate
	workDir  string
	stage    string // files to add to the ISO, laid out as in the ISO
	session  *isoSession
	signer   poolSignerAPI

	info     *BaselineInfo
	baseline []BaselinePackage
	plan     *ResolutionPlan
	report   *PreflightReport
	pool     poolOutcome
	// layerPackages are the plan packages installed in the overlay layer (the approved
	// downgrades and what they need); the installer finds them installed already.
	layerPackages []ResolvedPackage

	unlock func() // releases the workspace lock; nil when it is not held

	// aliasErr is the first suite link that could not be classified: the sources that
	// name it cannot be told apart from the suite, so the build stops.
	aliasErr error

	// cleanupArmed is set when the build is about to clear its workspace. Until then
	// release only lets go of the lock: what is in the directories was not made by
	// this build, and a baseline given by path can be one of the files in them.
	cleanupArmed bool

	// originalISO is the local ISO the template names, whether or not the build works
	// on a copy of it.
	originalISO string

	preprocessed    bool
	built           bool
	emittedArtifact string
	// emitStarted is set when the ISO has been written once: Postprocess then only retries
	// the cleanup, and never builds or publishes a second time.
	emitStarted bool
	timings     []StageTiming
}

// poolOutcome records what the pool stage did, for the layer and autoinstall stages.
type poolOutcome struct {
	suite   string
	changed bool
}

// NewISOBuilder constructs the builder for a template whose baseline is an ISO.
func NewISOBuilder(template *config.ImageTemplate) (*ISOBuilder, error) {
	ing, err := NewIngestor(template)
	if err != nil {
		return nil, err
	}
	if !template.IsISOOverlay() {
		return nil, fmt.Errorf("template does not overlay an ISO (baseline.source.format is not %q)", config.BaselineFormatISO)
	}
	// A template that did not come through the YAML loader has not been validated: the
	// same rules apply here (the target, the unsupported options, the layer name that is
	// joined into a file name root writes).
	if err := template.ValidateISOOverlay(); err != nil {
		return nil, err
	}
	session := newISOSession(filepath.Join(ing.workDir, "iso-session"))
	session.wantSource = template.ISOSource()
	return &ISOBuilder{
		template: template,
		workDir:  ing.workDir,
		stage:    filepath.Join(ing.workDir, "iso-stage"),
		session:  session,
	}, nil
}

func (b *ISOBuilder) timeStage(stage string, fn func() error) error {
	start := nowFn()
	err := fn()
	b.timings = append(b.timings, StageTiming{Stage: stage, Duration: nowFn().Sub(start)})
	return err
}

// Timings returns the per-stage durations recorded so far, in execution order.
func (b *ISOBuilder) Timings() []StageTiming {
	return append([]StageTiming(nil), b.timings...)
}

func (b *ISOBuilder) root() string { return b.session.rootMount }

// Preprocess opens the ISO, inspects its root filesystem and resolves and checks
// the packages to add.
func (b *ISOBuilder) Preprocess() (err error) {
	if b.preprocessed {
		return fmt.Errorf("overlay build: Preprocess already ran")
	}
	// The ISO overlay mounts the ISO and works in root-owned trees (the overlay's work
	// directory, the layers' files) from the tool's own process, so it has to run as
	// root. Found mid-build, a plain user would fail with the mounts still up.
	if geteuidFn() != 0 {
		return fmt.Errorf("overlay preprocess: an ISO overlay build must run as root; run it as: sudo -E image-composer-tool build <template>")
	}
	// What can be checked without the ISO is checked first: a missing tool or token
	// should not be found after the baseline is downloaded and mounted.
	if err := checkISOHostTools(b.template); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	if err := checkAdditionalDownloads(b.template); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	// The overlay mount cannot take some characters in a path (a space, for one).
	// Found after the ISO is mounted, that would leave the mounts behind.
	if err := checkOverlayDirs(b.workDir, b.session.dir, b.stage); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	// The work directory is where root mounts, removes and writes: every directory of its
	// path must be one that only root and the user running the build can change.
	if err := mkdirAllTrusted(b.workDir, 0o700); err != nil {
		return fmt.Errorf("overlay preprocess: create the work directory %s: %w", b.workDir, err)
	}
	if err := checkTrustedChain(b.workDir); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	// An earlier attempt whose cleanup failed still holds the workspace, with its mounts.
	// Finish that first: a new attempt would mount over it, and unmounting the new ISO
	// before the repack would follow.
	if b.unlock != nil {
		if rerr := b.release(nil); rerr != nil {
			return fmt.Errorf("overlay preprocess: the cleanup of the earlier attempt is not finished; call Postprocess or fix: %w", rerr)
		}
	}
	// Two builds of the same target and system configuration share one workspace, and
	// the second would unmount and delete the first one's mounts as stale ones.
	if b.unlock == nil {
		unlock, lerr := lockWorkspace(b.workDir)
		if lerr != nil {
			return fmt.Errorf("overlay preprocess: %w", lerr)
		}
		b.unlock = unlock
		// A new hold of the lock owns nothing yet: what is in the directories now was
		// not made by this attempt, whatever an earlier attempt of this builder did.
		b.cleanupArmed = false
	}
	defer func() {
		if err != nil {
			if rerr := b.release(nil); rerr != nil {
				log.Warnf("ISO overlay: release after a failed Preprocess: %v", rerr)
			}
		}
	}()
	// A killed build can have left its ISO mounted from the cache. The acquisition below
	// replaces or prunes cached files, so what is mounted comes first; the workspace is
	// not deleted here, only unmounted. The lock is held, so any such mount is stale.
	if err = unmountStale(b.managedDirs()...); err != nil {
		return fmt.Errorf("overlay preprocess: unmount what an earlier build left: %w", err)
	}
	var isoPath string
	if err = b.timeStage("Acquire Baseline ISO", func() error {
		b.session.isoStat = nil // an earlier attempt's identity is not this one's
		// A pinned local ISO is copied into the workspace while it is verified, and the
		// copy is used. An unpinned local ISO is used in place: it is identified before
		// and after it is looked at, and what is mounted and repacked later is held to
		// that file.
		var before os.FileInfo
		given := b.template.Baseline.Source.Path
		b.originalISO = ""
		if given != "" {
			// The file the template names is checked before a copy of it is taken: the
			// copy may be fine while the original is in a directory the build clears.
			abs, aerr := filepath.Abs(given)
			if aerr != nil {
				return aerr
			}
			if cerr := b.checkBaselineOutsideWorkspace(abs); cerr != nil && !errors.Is(cerr, fs.ErrNotExist) {
				return cerr
			}
			b.originalISO = abs
			before, _ = os.Stat(given)
		}
		var aerr error
		isoPath, aerr = acquireISO(b.template.Baseline.Source, filepath.Join(b.workDir, "download"))
		if aerr != nil || before == nil {
			return aerr
		}
		if abs, _ := filepath.Abs(given); isoPath != abs {
			return nil // the copy is the build's own
		}
		after, serr := os.Stat(isoPath)
		if serr != nil || !sameFileIdentity(before, after) {
			return fmt.Errorf("the baseline ISO %s changed while it was being checked; build again", isoPath)
		}
		b.session.isoStat = before
		return nil
	}); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	if err = b.checkBaselineOutsideWorkspace(isoPath); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	if err = b.timeStage("Mount Baseline ISO", func() error {
		b.cleanupArmed = true
		if rerr := b.resetWorkspace(); rerr != nil {
			return rerr
		}
		return b.session.open(isoPath)
	}); err != nil {
		return fmt.Errorf("overlay preprocess: %w", err)
	}
	return b.resolve()
}

// outDir is where the new ISO is written before it is moved to the build directory.
func (b *ISOBuilder) outDir() string { return filepath.Join(b.workDir, "iso-out") }

// sbomDir is where the SBOM documents of this build are staged, in the locked workspace.
func (b *ISOBuilder) sbomDir() string { return filepath.Join(b.workDir, "iso-sbom") }

// debsDir holds the build's own copy of the package archives it adds to the pool.
func (b *ISOBuilder) debsDir() string { return filepath.Join(b.workDir, "iso-debs") }

// managedDirs are the directories of the workspace the build clears and removes.
func (b *ISOBuilder) managedDirs() []string {
	return []string{b.session.dir, b.stage, b.outDir(), b.sbomDir(), b.debsDir()}
}

// checkBaselineOutsideWorkspace refuses a baseline ISO that lies in a directory the
// build clears: the reset would delete it before it is mounted.
func (b *ISOBuilder) checkBaselineOutsideWorkspace(isoPath string) error {
	real, err := filepath.EvalSymlinks(isoPath)
	if err != nil {
		return fmt.Errorf("resolve the baseline ISO %s: %w", isoPath, err)
	}
	// The path as given counts too, with its parent directories resolved: a link in
	// a managed directory is deleted by the reset even when it leads outside.
	given := []string{real}
	// Every link on the way counts too, not only the first and the last: the reset
	// deletes a link in a managed directory wherever it sits in the chain.
	for _, hop := range symlinkHops(isoPath) {
		given = append(given, hop)
		if parent, perr := filepath.EvalSymlinks(filepath.Dir(hop)); perr == nil {
			given = append(given, filepath.Join(parent, filepath.Base(hop)))
		}
	}
	for _, d := range b.managedDirs() {
		candidates := []string{d}
		if abs, aerr := filepath.Abs(d); aerr == nil {
			candidates = append(candidates, abs)
			if r, rerr := filepath.EvalSymlinks(abs); rerr == nil {
				candidates = append(candidates, r)
			}
		}
		for _, c := range candidates {
			for _, p := range given {
				if p == c || strings.HasPrefix(p, strings.TrimSuffix(c, "/")+"/") {
					return fmt.Errorf("the baseline ISO %s is in %s, which the build clears; move the ISO somewhere else", isoPath, c)
				}
			}
		}
	}
	return nil
}

// symlinkHops returns every link met on the way to the file p names, each at its own
// place (the path to it with the links before it resolved), and the paths the links
// lead to. The path is walked component by component: a link in a parent directory
// counts as much as one in the last name, since the reset deletes a link wherever it is.
func symlinkHops(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return []string{p}
	}
	hops := []string{abs}
	cur := string(filepath.Separator)
	rest := strings.Split(strings.Trim(abs, "/"), "/")
	for steps := 0; len(rest) > 0 && steps < 255; steps++ {
		part := rest[0]
		rest = rest[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		fi, err := os.Lstat(next)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		hops = append(hops, next)
		target, err := os.Readlink(next)
		if err != nil {
			break
		}
		if filepath.IsAbs(target) {
			cur = string(filepath.Separator)
		}
		rest = append(strings.Split(strings.Trim(target, "/"), "/"), rest...)
	}
	return hops
}

// resetWorkspace removes what an earlier build left behind. It must run before
// anything is mounted, and it unmounts what a killed build left mounted first:
// removing a tree through a live mount would delete real files.
func (b *ISOBuilder) resetWorkspace() error {
	dirs := b.managedDirs()
	if err := unmountStale(dirs...); err != nil {
		return fmt.Errorf("clear the workspace: %w", err)
	}
	for _, d := range dirs {
		if err := os.RemoveAll(d); err != nil {
			return fmt.Errorf("clear the workspace %s: %w", d, err)
		}
	}
	return os.MkdirAll(b.stage, 0o700)
}

// resolve inspects the baseline root and plans the packages, with the same checks
// as an image overlay.
func (b *ISOBuilder) resolve() error {
	steps := []struct {
		name string
		run  func() error
	}{
		{"Inspect Baseline", func() (err error) {
			b.info, b.baseline, err = builderDetectFn(b.root(), b.template.Target)
			return err
		}},
		{"Validate Users", func() error { return builderValidateUsersFn(b.template, b.root()) }},
		{"Resolve Packages", func() (err error) {
			// The archives are downloaded into a directory of this build: the shared
			// one is cleared by the next overlay build of the same distribution, and
			// could hold another build's file under the name of one this build verified.
			if err = os.MkdirAll(b.debsDir(), 0o700); err != nil {
				return err
			}
			b.plan, err = isoResolveFn(b.template, b.info, b.baseline, b.debsDir())
			return err
		}},
		{"Preflight", func() (err error) {
			b.report, err = isoPreflightFn(b.info, b.baseline, b.plan, b.template.OverlayPolicy)
			return err
		}},
	}
	for _, s := range steps {
		if err := b.timeStage(s.name, s.run); err != nil {
			return fmt.Errorf("overlay preprocess: %s: %w", strings.ToLower(s.name), err)
		}
	}
	builderPrintPlanFn(ComputePackageStats(b.baseline, b.plan, b.report))
	b.preprocessed = true
	return nil
}

// Build applies the overlay to the ISO's root filesystem and stages the packages
// for the ISO's pool. Nothing is installed into the root: packages are only
// removed from it (a replaced kernel), and added through the pool.
func (b *ISOBuilder) Build() error {
	if !b.preprocessed {
		return fmt.Errorf("overlay build: Build called before a successful Preprocess")
	}
	if b.built {
		return fmt.Errorf("overlay build: Build already ran")
	}
	stages := []struct {
		name string
		run  func() error
	}{
		{"Remove Baseline Packages", b.removeBaselinePackages},
		{"Users", func() error { return builderCreateUsersFn(b.template, b.root()) }},
		{"Configurations", func() error { return builderConfigureFn(b.template, b.root()) }},
		{"Additional Files (pre-initramfs)", func() error {
			return builderAddFilesFn(b.template, b.root(), config.AdditionalFileStagePreInitramfs)
		}},
		{"Additional Files", func() error {
			return builderAddFilesFn(b.template, b.root(), config.AdditionalFileStageDefault)
		}},
		// The proxy follows, so it never reaches the build-time commands.
		{"Kernel Modules", b.kernelModules},
		{"Proxy", b.configureProxy},
		{"Stage Package Pool", b.stagePool},
		{"Boot Settings", b.writeBootSettings},
	}
	for _, s := range stages {
		if err := b.timeStage(s.name, s.run); err != nil {
			return fmt.Errorf("overlay build: %s: %w", strings.ToLower(s.name), err)
		}
	}
	b.built = true
	return nil
}

// removeBaselinePackages removes the packages the preflight approved for removal
// (the replaced kernel family) from the root. Approved downgrades, with the new
// packages they need, are installed here too, because the installer cannot
// downgrade (see isodowngrade.go). The rest of the plan reaches the system through
// the pool.
func (b *ISOBuilder) removeBaselinePackages() error {
	set, err := downgradeInstallSet(b.plan, b.report, b.baseline, packagingArch(b.info.Arch, b.info.PackageManager))
	if err != nil {
		return err
	}
	if len(set) > 0 {
		log.Infof("ISO overlay: installing %d package(s) in the overlay layer because the installer cannot downgrade", len(set))
	}
	b.layerPackages = set
	layerPlan := *b.plan
	layerPlan.ToInstall = set
	_, err = builderInstallFn(b.info, b.root(), &layerPlan, b.report)
	return err
}

func (b *ISOBuilder) configureProxy() error {
	if b.template.SystemConfig.Proxy.IsEmpty() {
		return nil
	}
	return builderProxyFn(b.root(), b.template.SystemConfig.Proxy)
}

// stagePool adds the plan's packages to the ISO's pool in the staging tree, signs
// the changed index with a one-time key, and makes the root trust that key.
func (b *ISOBuilder) stagePool() error {
	if err := checkPoolRequests(b.plan); err != nil {
		return err
	}
	if err := checkPoolArchitectures(b.plan, packagingArch(b.info.Arch, b.info.PackageManager)); err != nil {
		return err
	}
	debs, err := poolDebsFromPlan(b.plan)
	if err != nil {
		return err
	}
	sources, err := b.readRootFile(isoCdromSourcesRel)
	if err != nil {
		// With nothing to add the sources are not used for more than naming the suite,
		// so a file that cannot be read is no reason to stop.
		if len(debs) > 0 {
			return err
		}
		log.Debugf("ISO overlay: no package to add, and cdrom.sources cannot be read: %v", err)
		sources = ""
	}
	arch := packagingArch(b.info.Arch, b.info.PackageManager)
	suite, err := poolSuite(b.session.isoMount, sources, arch)
	if err != nil {
		// With nothing to add the pool is not read, so a suite that cannot be told is
		// no reason to stop; it is only needed to stage packages.
		if len(debs) == 0 {
			log.Debugf("ISO overlay: no package to add, and the pool's suite is not identifiable: %v", err)
			return nil
		}
		return err
	}
	// The suite is kept for the later checks. With no archive to add the pool is left
	// as the ISO ships it, signature included.
	b.pool = poolOutcome{suite: suite}
	if len(debs) == 0 {
		return nil
	}
	pool := &isoPool{isoRoot: b.session.isoMount, stage: b.stage, suite: suite, arch: arch}
	// What the media's sources offer decides which index counts as the one the installer
	// reads, and whether a package can be added at all.
	components, found, all := mediaComponents(sources, suite, arch, b.sameSuite(suite))
	if b.aliasErr != nil {
		return fmt.Errorf("the ISO's media sources cannot be matched to the pool's suite: %w", b.aliasErr)
	}
	// A file that lists sources, but none for the media's binaries (deb-src only, say),
	// has the installer read no pool: the packages would not be found. A file with no
	// entry at all is the legacy layout, and is left to the suite found in dists/.
	if !found && hasSourceEntries(sources) {
		return fmt.Errorf("the ISO's cdrom.sources has no enabled binary media source for %s and %s, so the installer would not find the packages the overlay adds", suite, arch)
	}
	if namedSuiteWithoutComponents(sources, suite, arch, b.sameSuite(suite)) {
		return fmt.Errorf("the ISO's media source for %s lists no Components, which apt requires for a suite name, so the installer would not find the packages the overlay adds", suite)
	}
	pool.components = offeredComponents(sources, components, found, all)
	// Checked before the first archive is staged, not before the pool is read: an overlay
	// whose archives are all on the media already needs neither main nor dpkg-deb.
	pool.beforeStage = func() error {
		if err := b.checkMediaOffersMain(pool.components, suite); err != nil {
			return err
		}
		return checkHostTools(debControlTool)
	}
	written, skipped, err := pool.add(debs)
	if err != nil {
		return err
	}
	b.pool.changed = len(written) > 0
	log.Infof("ISO overlay: added %d file(s) to the ISO's package pool; %d package(s) already there", len(written), len(skipped))
	if !b.pool.changed {
		return nil
	}
	return b.signPool(sources)
}

// checkMediaOffersMain refuses to add packages to a pool whose media source does not
// offer the component they are added to: the installer would not find them.
func (b *ISOBuilder) checkMediaOffersMain(components []string, suite string) error {
	if components == nil || slices.Contains(components, poolComponent) {
		return nil
	}
	return fmt.Errorf("the ISO's media source for %s lists only the components %s, and the overlay adds packages to %s, which the installer would not use; build without packages or use an ISO that offers %s",
		suite, strings.Join(components, " "), poolComponent, poolComponent)
}

// sameSuite returns a test for the names that are an alias of the suite: a name whose
// directory under dists/ is the same one. Two directories whose Release files are hard
// links are still two suites, and the re-signed file replaces only one of them. A link is
// read as the installer reads it, with the media at /cdrom, never through the build
// host's paths; one that cannot be classified is recorded in aliasErr.
func (b *ISOBuilder) sameSuite(suite string) func(string) bool {
	return func(name string) bool {
		if strings.HasSuffix(name, "/") {
			return false // an exact repository path, not a directory of dists/
		}
		a, aerr := classifySuiteDir(b.session.isoMount, suite)
		o, oerr := classifySuiteDir(b.session.isoMount, name)
		if err := errors.Join(aerr, oerr); err != nil && b.aliasErr == nil {
			b.aliasErr = err
		}
		return aerr == nil && oerr == nil && a == o
	}
}

// classifySuiteDir returns the name of the directory of dists/ that the suite name leads
// to, following links the way the installer does: a relative link to a name of dists/, or
// an absolute one into /cdrom/dists/. A link that leads anywhere else cannot be classified.
func classifySuiteDir(isoRoot, name string) (string, error) {
	cur := name
	for i := 0; i < 16; i++ {
		p := filepath.Join(isoRoot, "dists", cur)
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		target, err := os.Readlink(p)
		if err != nil {
			return "", fmt.Errorf("read the link dists/%s of the ISO: %w", cur, err)
		}
		// Only a target that is already clean: cleaning "missing/../resolute" would turn a
		// link that leads nowhere into one that leads to resolute.
		target = filepath.ToSlash(target)
		if target != path.Clean(target) {
			return "", fmt.Errorf("dists/%s of the ISO is a link to %s, which is not a plain path", cur, target)
		}
		if filepath.IsAbs(target) {
			rest, ok := strings.CutPrefix(target, "/cdrom/dists/")
			if !ok {
				return "", fmt.Errorf("dists/%s of the ISO is a link to %s, which is not in the media", cur, target)
			}
			target = rest
		}
		if rest, ok := strings.CutPrefix(target, "../dists/"); ok {
			target = rest
		}
		if target == "." || strings.Contains(target, "/") || target == ".." {
			return "", fmt.Errorf("dists/%s of the ISO is a link to %s, which cannot be matched to a suite", cur, target)
		}
		cur = target
	}
	return "", fmt.Errorf("dists/%s of the ISO leads through too many links", name)
}

// signPool signs the staged Release file and writes the apt source that trusts it.
func (b *ISOBuilder) signPool(existingSources string) error {
	if err := checkHostTools(signingTool); err != nil {
		return err
	}
	signer, err := newPoolSignerFn()
	if err != nil {
		return err
	}
	b.signer = signer
	release := filepath.Join(b.stage, "dists", b.pool.suite, "Release")
	if err := signer.signDetached(release, release+".gpg"); err != nil {
		return err
	}
	key, err := signer.publicKey()
	if err != nil {
		return err
	}
	// The private half is deleted now, before anything is published: no later failure
	// or kill can leave a key in the temp directory that signs for the trusted key.
	if err := signer.discard(); err != nil {
		return err
	}
	// An ISO that ships cdrom.sources (26.04) has the installed system's apt trust the
	// pool through that file's Signed-By. One that ships none (24.04) has its
	// installer write the pool's source itself, without a Signed-By, so the key is
	// trusted through trusted.gpg.d instead.
	if !hasDeb822Source(existingSources) {
		return b.writeRootFile(isoTrustedKeyRel, []byte(key))
	}
	sources, err := cdromSourcesWithKey(existingSources, key, b.pool.suite, b.sameSuite(b.pool.suite))
	if err != nil {
		return err
	}
	if b.aliasErr != nil {
		return fmt.Errorf("the ISO's media sources cannot be matched to the pool's suite: %w", b.aliasErr)
	}
	return b.writeRootFile(isoCdromSourcesRel, []byte(sources))
}

// readRootFile returns the content of a file of the image, or "" when it is not
// there. The path is resolved inside the image: the ISO is not trusted, and a link
// in it must not make root read a file of the host.
func (b *ISOBuilder) readRootFile(rel string) (string, error) { return readFileInRoot(b.root(), rel) }

// writeRootFile writes a file of the image. Links above it are resolved inside the
// image, and a link at the file itself is replaced, never followed: root's write
// must not land on a path of the host.
func (b *ISOBuilder) writeRootFile(rel string, content []byte) error {
	return writeFileInRoot(b.root(), rel, content)
}

// readFileInRoot returns "" for a file that is not there. A path that leaves the
// image, a file that is not a regular one and one larger than maxISOSourcesFile are
// errors: the image is not trusted, and its size is not bounded.
func readFileInRoot(root, rel string) (string, error) {
	data, err := readConfinedFile(root, rel, maxISOSourcesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", rel, err)
	}
	return string(data), nil
}

func writeFileInRoot(root, rel string, content []byte) error {
	dst, err := confinedChrootDest(root, "/"+rel)
	if err != nil {
		return fmt.Errorf("write %s: %w", rel, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
	}
	// A file that is replaced keeps its access restrictions: cdrom.sources can be mode
	// 0600 to protect credentials of a repository, and must not become readable by all.
	// Write permission of group and others is never kept.
	// The mode is that of the file whose contents were read: a link inside the image is
	// followed for that, though the link itself is replaced, not written through.
	perm := os.FileMode(0o644)
	if _, fi, serr := resolveInRootInfo(root, "/"+rel); serr == nil && fi.Mode().IsRegular() {
		perm = fi.Mode().Perm() &^ 0o022
	} else if fi, lerr := os.Lstat(dst); lerr == nil && fi.Mode().IsRegular() {
		perm = fi.Mode().Perm() &^ 0o022
	}
	// The content goes to a new file beside the destination and is renamed over it.
	// Whatever the layer holds at the name (a link, a FIFO that would block a write, a
	// device node that would send root's write to a host device) is replaced, never opened.
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".ict-write-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", rel, err)
	}
	_, werr := tmp.Write(content)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), perm)); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", rel, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", rel, err)
	}
	return nil
}

// writeBootSettings writes the template's kernel command line and default boot
// entry as a GRUB drop-in, which the installed system's grub-mkconfig reads.
func (b *ISOBuilder) writeBootSettings() error {
	content := grubDropIn(b.template.OverlayPolicy)
	if content == "" {
		return nil
	}
	return b.writeRootFile(isoGrubDropInRel, []byte(content))
}

// Postprocess writes the ISO when the build succeeded, and always releases the
// mounts and the signing key. The ISO and its sidecars are written beside their final
// names first and published only once the teardown has succeeded, so a failed teardown
// leaves the output directory, and the previous build in it, as it was. It builds once:
// a second call only retries the cleanup.
func (b *ISOBuilder) Postprocess(buildErr error) (err error) {
	var staged *stagedOutputs
	published, publishRan := false, false
	defer func() {
		// The ISO is published inside the release, under the workspace lock, once the
		// mounts are gone; a release that fails first publishes nothing.
		var pubErr error
		cerr := b.release(func() error {
			if staged == nil || err != nil {
				return nil
			}
			publishRan = true
			if pubErr = staged.publish(); pubErr == nil {
				published = true
			}
			return nil
		})
		// A publication that ran has removed what it left, under the lock.
		if staged != nil && !publishRan {
			staged.discard()
		}
		if staged != nil {
			staged.finish()
		}
		if pubErr != nil && err == nil {
			err = fmt.Errorf("overlay postprocess: failed to emit the ISO: %w", pubErr)
		}
		if published && cerr == nil {
			b.emittedArtifact = staged.final
		}
		switch {
		case cerr == nil:
		case err != nil:
			log.Warnf("ISO overlay postprocess: cleanup failed (masked by an earlier error): %v", cerr)
		case buildErr != nil:
			err = errors.Join(buildErr, fmt.Errorf("overlay postprocess: cleanup failed: %w", cerr))
		default:
			err = fmt.Errorf("overlay postprocess: cleanup failed: %w", cerr)
		}
		// The ISO is reported once it is published, after the mounts are released.
		if err == nil && published && cerr == nil {
			log.Infof("Overlay build complete: emitted %s", b.emittedArtifact)
			display.PrintImageDirectorySummary(filepath.Dir(b.emittedArtifact), "ISO")
		}
	}()
	if buildErr != nil || !b.built || b.emitStarted {
		return nil
	}
	b.emitStarted = true
	staged, err = b.emit()
	return err
}

// emit builds the layer, the catalog, the autoinstall file and the ISO, and places
// the ISO and its SBOMs in the build directory.
func (b *ISOBuilder) emit() (*stagedOutputs, error) {
	if b.template.InspectEnabled {
		log.Warnf("ISO overlay: --inspect is not supported for an ISO; no inspection report is written")
	}
	var sbom *overlaySBOMArtifacts
	if err := b.timeStage("Generate SBOM", func() (serr error) {
		sbom, serr = builderSBOMFn(b.template, b.info, b.root(), b.plan, b.report, b.sbomDir())
		return serr
	}); err != nil {
		return nil, fmt.Errorf("overlay postprocess: SBOM generation failed: %w", err)
	}
	// The staged documents are private to this build; they are placed with the outputs below
	// and not needed after that, on success or on failure.
	defer sbom.release()
	if err := b.timeStage("Build Overlay Layer", b.buildLayer); err != nil {
		return nil, fmt.Errorf("overlay postprocess: %w", err)
	}
	if err := b.timeStage("Verify Package Pool", func() error { return poolVerifyFn(b) }); err != nil {
		return nil, fmt.Errorf("overlay postprocess: %w", err)
	}
	out := filepath.Join(b.outDir(), "overlay.iso")
	if err := b.timeStage("Write ISO", func() error { return b.writeISO(out) }); err != nil {
		return nil, fmt.Errorf("overlay postprocess: %w", err)
	}
	var staged *stagedOutputs
	err := b.timeStage("Emit Artifact", func() error {
		var serr error
		staged, serr = b.stageOutputs(out, sbom)
		if serr != nil {
			return fmt.Errorf("overlay postprocess: failed to emit the ISO: %w", serr)
		}
		return nil
	})
	return staged, err
}

// buildLayer turns the overlay's changes into a squashfs layer and stages it with
// the installer's catalog, the autoinstall file and the checksums.
func (b *ISOBuilder) buildLayer() error {
	// The layer's root takes the mode of the baseline's top layer root. Read it while
	// the layers are mounted: the upper directory is private scratch space, and the
	// layer must not inherit its mode.
	top, err := os.Stat(b.session.layerMountDir(len(b.session.layers) - 1))
	if err != nil {
		return fmt.Errorf("read the root of the baseline's top layer: %w", err)
	}
	if err := b.session.releaseRoot(); err != nil {
		return fmt.Errorf("release the overlay root before reading its changes: %w", err)
	}

	layerName := b.template.ISOLayerName()
	layerFile := overlayLayerFile(b.session.stackBase, layerName)
	// The catalog tells layers apart by source id, not by file name: a name already on the
	// media would be replaced by the repack, and the installer may still use that layer.
	if _, err := os.Lstat(filepath.Join(b.session.isoMount, isoCasperDir, layerFile)); err == nil {
		return fmt.Errorf("the baseline ISO already has %s/%s; set another overlayPolicy.iso.layerName", isoCasperDir, layerFile)
	}
	if err := isoSquashFn(b.session.upperDir, filepath.Join(b.stage, isoCasperDir, layerFile), top.Mode().Perm()); err != nil {
		return err
	}
	kernel, packages := poolInstallSet(b.template, b.plan, b.report)
	catalog, err := b.session.catalog.addOverlaySource(b.session.source, layerFile, layerName, kernel)
	if err != nil {
		return err
	}
	if err := writeStaged(b.stage, isoCasperDir+"/install-sources.yaml", catalog); err != nil {
		return err
	}
	sourceID := b.session.source.ID + "-" + layerName
	autoinstall, err := b.autoinstallFile(sourceID, kernel, packages)
	if err != nil {
		return err
	}
	if err := writeStaged(b.stage, isoAutoinstallRel, autoinstall); err != nil {
		return err
	}
	return b.writeChecksums()
}

// autoinstallFile is the /autoinstall.yaml of the output ISO. A baseline that has one keeps
// its settings (an unattended installer stays unattended) and gets the overlay's source,
// kernel and packages added; otherwise the overlay writes its own.
func (b *ISOBuilder) autoinstallFile(sourceID, kernel string, packages []string) ([]byte, error) {
	base, err := readConfinedFile(b.session.isoMount, isoAutoinstallRel, maxISOAutoinstallFile)
	if errors.Is(err, fs.ErrNotExist) {
		// A link to a file that is not there reads as a missing file; the entry itself says
		// whether the ISO has one.
		if _, lerr := os.Lstat(filepath.Join(b.session.isoMount, isoAutoinstallRel)); lerr == nil {
			return nil, fmt.Errorf("read the ISO's /%s: it is a link to a file that is not on the media", isoAutoinstallRel)
		}
	}
	switch {
	case err == nil && len(bytes.TrimSpace(base)) > 0:
		log.Infof("ISO overlay: the ISO has /%s; its settings are kept and the overlay's source, kernel and packages are added", isoAutoinstallRel)
		nativeArch := ""
		if b.info != nil {
			nativeArch = packagingArch(b.info.Arch, b.info.PackageManager)
		}
		var requested, removed []string
		if b.plan != nil {
			requested = requestedIdentities(b.plan, b.baseline)
		}
		if b.report != nil {
			removed = b.report.ApprovedRemovals
		}
		// The baseline's own settings stay as its author chose unless the template says "interactive".
		return mergeAutoinstall(base, sourceID, kernel, packages, requested, removed, nativeArch,
			b.template.ISOInstallMode() == config.OverlayISOInstallModeInteractive)
	case err == nil || errors.Is(err, fs.ErrNotExist):
		// Without an autoinstall file the stock installer asks for everything. The file the overlay
		// writes would turn that into the installer's defaults, so it asks for every section unless
		// the template says "unattended".
		unattended := b.template.ISOInstallMode() == config.OverlayISOInstallModeUnattended
		if unattended {
			log.Warnf("ISO overlay: the ISO has no /%s and installMode is unattended, so the installer applies its defaults to every setting the overlay's file does not give; a live-server installer stops on this file (it needs identity or user-data), so use unattended only with a desktop ISO or an ISO whose own /%s sets them", isoAutoinstallRel, isoAutoinstallRel)
		}
		return renderAutoinstall(sourceID, kernel, packages, !unattended)
	default:
		return nil, fmt.Errorf("read the ISO's /%s: %w", isoAutoinstallRel, err)
	}
}

// requestedIdentities are the packages the template requests, as autoinstall entries
// ("name", or "name:arch" for a package of a foreign architecture that a request names),
// whether or not the source already has them. It uses all the original requests: the
// resolver's seed leaves out the ones the source already has. Each request is matched
// the way the overlay's own packages are (by name or wildcard, else the one package that
// provides it, else the one dotted variant such as python3.10), against the resolved
// closure and the source's installed packages. Dependencies are not requests.
func requestedIdentities(plan *ResolutionPlan, baseline []BaselinePackage) []string {
	// A package in both the closure and the source is one candidate, not two: the
	// single-match fallbacks would otherwise refuse it.
	type nameArch struct{ name, arch string }
	seen := map[nameArch]bool{}
	var have []ResolvedPackage
	add := func(rp ResolvedPackage) {
		if k := (nameArch{rp.Name, rp.Arch}); !seen[k] {
			seen[k] = true
			have = append(have, rp)
		}
	}
	// What the overlay installs is described by the repository's metadata; a package it
	// leaves as it is, by the source's own (the repository copy can be another version
	// with other Provides).
	for _, rp := range plan.ToInstall {
		add(rp)
	}
	for _, bp := range baseline {
		if bp.Installed {
			add(ResolvedPackage{Name: bp.Name, Arch: bp.Arch, Provides: bp.Provides})
		}
	}
	for _, rp := range plan.Closure {
		add(rp)
	}
	var out []string
	for _, token := range plan.Requested {
		matches := matchRequested(token, have)
		if len(matches) == 0 {
			matches = providersOf(token, have)
		}
		if len(matches) == 0 {
			matches = dottedVariants(token, have)
		}
		// The request's own name stays too: a baseline entry for the same virtual or
		// unversioned name must give way to the overlay's concrete pin.
		base, arch := requestedBaseName(PackageManagerAPT, token), requestedArch(token)
		if !strings.ContainsAny(base, "*?[") {
			if arch != "" {
				out = append(out, base+":"+arch)
			} else {
				out = append(out, base)
			}
		}
		// Each match keeps its own architecture; the merge treats the native one and
		// "all" as the plain name.
		for _, rp := range matches {
			if rp.Arch != "" && rp.Arch != "all" {
				out = append(out, rp.Name+":"+rp.Arch)
			} else {
				out = append(out, rp.Name)
			}
		}
	}
	return out
}

// writeChecksums brings md5sum.txt up to date for every staged file.
func (b *ISOBuilder) writeChecksums() error {
	var rels []string
	err := filepath.WalkDir(b.stage, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		rel, rerr := filepath.Rel(b.stage, p)
		if rerr == nil && rel != isoMD5SumsRel {
			rels = append(rels, filepath.ToSlash(rel))
		}
		return rerr
	})
	if err != nil {
		return fmt.Errorf("list the staged files: %w", err)
	}
	// Read inside the ISO: a link there must not make root copy a host file's lines
	// into the new ISO.
	existing, err := readConfinedFile(b.session.isoMount, isoMD5SumsRel, maxISOChecksumFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // an ISO without md5sum.txt has nothing to keep true
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", isoMD5SumsRel, err)
	}
	sums, err := updateMD5Sums(existing, b.stage, rels)
	if err != nil {
		return err
	}
	// xorriso writes the boot catalog and patches the boot images when it repacks, so a
	// digest taken now would not match the new ISO: the media check would fail on them.
	bootFiles, err := isoBootFilesFn(b.session.isoPath)
	if err != nil {
		return err
	}
	sums = dropMD5Entries(sums, bootFiles)
	// A name that is another way to reach a staged file (dists/stable/Release for
	// dists/resolute/Release) now leads to the new bytes but keeps the old digest.
	sums = dropMD5Entries(sums, b.aliasesOfStaged(sums, append(slices.Clone(rels), bootFiles...)))
	return writeStaged(b.stage, isoMD5SumsRel, sums)
}

// aliasesOfStaged returns the names in md5sum.txt, other than the staged files themselves,
// that lead to one of the staged files through links of the media.
func (b *ISOBuilder) aliasesOfStaged(sums []byte, staged []string) []string {
	isStaged := map[string]bool{}
	for _, r := range staged {
		isStaged[r] = true
	}
	var aliases []string
	for _, l := range strings.Split(string(sums), "\n") {
		sp := strings.IndexByte(l, ' ')
		if sp <= 0 || sp+2 > len(l) {
			continue
		}
		name := strings.TrimPrefix(l[sp+2:], "./")
		if isStaged[name] {
			continue
		}
		// Every name the walk passes through counts, not only where it ends: a link that
		// the overlay replaces with a regular file changes what this name leads to.
		visited, _ := walkMedia(b.session.isoMount, name)
		for _, v := range visited {
			if v != name && isStaged[v] {
				aliases = append(aliases, name)
				break
			}
		}
	}
	return aliases
}

// writeISO writes the new ISO to out from the original's files and the staged ones.
func (b *ISOBuilder) writeISO(out string) error {
	// iso-out was cleared with the rest of the workspace, after its mounts were checked.
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(out), err)
	}
	if err := b.session.checkBaselineUnchanged(); err != nil {
		return err
	}
	tree, err := b.session.mountMergedTree(b.stage)
	if err != nil {
		return err
	}
	return isoRepackFn(b.session.isoPath, tree, out)
}

// stagedOutputs are the ISO and its SBOM sidecars, written in a staging directory of this
// build inside the build directory, until they are published.
type stagedOutputs struct {
	buildDir, base, dir, final string
	sidecars                   []string // suffixes written
	clearComplete              bool     // no complete sidecar: an earlier build's is stale
	unlockOutput               func()   // lets go of the output directory's lock
}

// checkOutputDirConfined refuses an output directory whose real place, with every link on the
// way resolved, is outside the work directory. Only the part that exists can be resolved, so
// the check is made on the deepest existing directory on the way to dir.
func checkOutputDirConfined(dir string) error {
	workDir, err := config.WorkDir()
	if err != nil {
		return fmt.Errorf("resolve the work directory: %w", err)
	}
	realWork, err := filepath.EvalSymlinks(workDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // nothing exists yet, so no link can lead out of it
	}
	if err != nil {
		return fmt.Errorf("resolve the work directory %s: %w", workDir, err)
	}
	existing := dir
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("check the image build directory %s: %w", dir, err)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return nil
		}
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return fmt.Errorf("resolve the image build directory %s: %w", existing, err)
	}
	if rel, err := filepath.Rel(realWork, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("the image build directory %s leads to %s, outside the work directory %s; use the work directory setting to put the output elsewhere", dir, real, realWork)
	}
	return nil
}

// outputLockName is the lock file of an output directory. It is taken on the directory's
// real path, so that two system configs whose build directories are links to one directory
// still exclude each other from reclaiming, staging and publishing in it.
const outputLockName = ".ict-output.lock"

// finish lets go of the output directory's lock, once; it is the last thing a build does
// with its staged files.
func (s *stagedOutputs) finish() {
	if s.unlockOutput != nil {
		s.unlockOutput()
		s.unlockOutput = nil
	}
}

// stageOutputs moves the ISO into the build directory and writes the SBOM sidecars,
// under temporary names. Nothing at the final names changes until publish.
func (b *ISOBuilder) stageOutputs(out string, sbom *overlaySBOMArtifacts) (*stagedOutputs, error) {
	buildDir, err := overlayImageBuildDir(b.template)
	if err != nil {
		return nil, err
	}
	// The build runs as root and publishes, replaces and removes files in this directory: it
	// must be inside the work directory, not somewhere a link on its way leads to.
	if err := checkOutputDirConfined(buildDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		return nil, fmt.Errorf("create the image build directory %s: %w", buildDir, err)
	}
	// The workspace lock is per system config, and a build directory can be reached by
	// more than one name, so the output directory has a lock of its own, kept until the
	// outputs are published or dropped.
	realDir, err := filepath.EvalSymlinks(buildDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the image build directory %s: %w", buildDir, err)
	}
	if err := checkOutputDirConfined(realDir); err != nil {
		return nil, err
	}
	unlock, err := lockFileIn(runctx.Context(), realDir, outputLockName)
	if err != nil {
		return nil, err
	}
	// Staging and publishing go through the real directory that was checked and locked, not the
	// name, which a link could be pointed elsewhere while the lock was waited for.
	st, err := b.stageIn(realDir, out, sbom)
	if err != nil {
		unlock()
		return nil, err
	}
	st.unlockOutput = unlock
	return st, nil
}

// stageIn does the work of stageOutputs under the output directory's lock.
func (b *ISOBuilder) stageIn(buildDir, out string, sbom *overlaySBOMArtifacts) (*stagedOutputs, error) {
	base := fmt.Sprintf("%s-%s", b.template.GetImageName(), overlayImageVersion(b.template, b.info))
	// The version can come from the ISO's os-release, so it must not carry a path.
	if base == "." || base == ".." || strings.ContainsAny(base, "/\\\x00") {
		return nil, fmt.Errorf("the ISO's file name %q is not one file name: set image.version in the template", base)
	}
	final := filepath.Join(buildDir, base+".iso")
	if err := b.checkOutputsAreNotBaseline(final, filepath.Join(buildDir, base+overlayDeltaSBOMSuffix), filepath.Join(buildDir, base+overlayCompleteSBOMSuffix)); err != nil {
		return nil, err
	}
	protected := []string{b.session.isoPath, b.originalISO}
	if ext := baselineExternalSBOMPath(b.template); ext != "" {
		protected = append(protected, ext)
	}
	reclaimStaging(buildDir, protected...)
	// The staged files and the set-aside copies live in a directory made for this build
	// alone, beside the outputs (one file system, so the renames are atomic). No other
	// build, and no output of another image, can share a name with them.
	dir, err := os.MkdirTemp(buildDir, ".ict-stage-")
	if err != nil {
		return nil, fmt.Errorf("create a staging directory in %s: %w", buildDir, err)
	}
	st := &stagedOutputs{buildDir: buildDir, base: base, dir: dir, final: final}
	if err := os.WriteFile(filepath.Join(dir, stagingOwnerMarker), []byte("staging directory of an ISO overlay build\n"), 0o600); err != nil {
		st.discard()
		return nil, fmt.Errorf("mark the staging directory %s: %w", dir, err)
	}
	tmpISO := filepath.Join(dir, "new.iso")
	if err := moveFile(out, tmpISO); err != nil {
		st.discard()
		return nil, fmt.Errorf("move %s to %s: %w", out, tmpISO, err)
	}
	if err := emitOverlaySBOMs(dir, "new", tmpISO, sbom); err != nil {
		st.discard()
		return nil, err
	}
	if sbom != nil {
		st.sidecars = append(st.sidecars, overlayDeltaSBOMSuffix)
		if sbom.completeIsDeltaOnly {
			st.clearComplete = true
		} else {
			st.sidecars = append(st.sidecars, overlayCompleteSBOMSuffix)
		}
	}
	return st, nil
}

// stagingKeepMarker marks a staging directory that must not be reclaimed: a publication
// has begun in it, so it may hold the only copy of a previous build's file.
const stagingKeepMarker = "KEEP"

// stagingOwnerMarker is written when the build creates its staging directory. Only a
// directory that carries it, and holds nothing but the files the build writes there, is the
// build's to delete.
const stagingOwnerMarker = "OWNER"

// stagingOwns reports whether dir is a staging directory of this build: the owner marker is
// a regular file and every entry is a regular file the build writes there.
func stagingOwns(dir string) bool {
	if fi, err := os.Lstat(filepath.Join(dir, stagingOwnerMarker)); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	allowed := map[string]bool{stagingOwnerMarker: true, stagingKeepMarker: true}
	for _, prefix := range []string{"new", "old"} {
		for _, suffix := range []string{".iso", overlayDeltaSBOMSuffix, overlayCompleteSBOMSuffix} {
			allowed[prefix+suffix] = true
		}
	}
	for _, e := range entries {
		switch {
		case allowed[e.Name()] && e.Type().IsRegular():
		case e.Name() == moveLockName && e.Type().IsRegular():
			// What moveFile leaves when the ISO crosses file systems: its lock and, after a
			// kill in the middle of the copy, its scratch directory.
		case strings.HasPrefix(e.Name(), ".ict-move-") && e.IsDir() && isMoveScratch(filepath.Join(dir, e.Name())):
		default:
			return false
		}
	}
	return true
}

// isMoveScratch reports whether dir holds only the files moveFile writes in its scratch
// directory.
func isMoveScratch(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if (e.Name() != moveScratchMarker && e.Name() != "file") || !e.Type().IsRegular() {
			return false
		}
	}
	return true
}

// reclaimStaging removes the staging directories that earlier builds left in the build
// directory (a build killed after staging). It runs under the workspace lock, which every
// build of this output directory holds while it stages and publishes, so none of them is in
// use. A directory marked to be kept stays, and so does anything the build cannot show is
// its own: a name that merely looks like a staging directory is never deleted. A directory
// that holds a file this build reads (the baseline ISO or its SBOM, named directly or
// through a link) stays too: an earlier build's new.iso can be the baseline of this one.
func reclaimStaging(buildDir string, inputs ...string) {
	entries, err := os.ReadDir(buildDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), ".ict-stage-") {
			continue
		}
		dir := filepath.Join(buildDir, e.Name())
		if !stagingOwns(dir) {
			continue
		}
		if holdsInput(dir, inputs) {
			log.Warnf("ISO overlay: %s holds a file this build reads; it is kept", dir)
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, stagingKeepMarker)); err == nil {
			log.Warnf("ISO overlay: %s holds files of a previous build that a publication did not finish with; it is kept", dir)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			log.Warnf("ISO overlay: could not remove the abandoned staging directory %s: %v", dir, err)
		}
	}
}

// holdsInput reports whether any of the input paths, at any link on the way to it or at
// the file it finally names, lies inside dir (itself or as the directory's real path).
func holdsInput(dir string, inputs []string) bool {
	roots := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		roots = append(roots, real)
	}
	for _, in := range inputs {
		if in == "" {
			continue
		}
		// EvalSymlinks keeps a relative path relative, and the roots are absolute.
		abs, err := filepath.Abs(in)
		if err != nil {
			abs = in
		}
		paths := symlinkHops(abs)
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			paths = append(paths, real)
		}
		for _, p := range paths {
			for _, r := range roots {
				if p == r || strings.HasPrefix(p, r+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// publish renames the staged files to their final names, the ISO last, as one step: a
// file already at a final name is set aside first and put back if a later rename fails,
// so a failure leaves the previous build whole. It refuses to start when the build was
// cancelled, and when a final name is something other than a regular file.
func (s *stagedOutputs) publish() error {
	if err := runctx.Context().Err(); err != nil {
		s.discard()
		return fmt.Errorf("publish %s: %w", s.final, err)
	}
	// The ISO is the last file to change: a build stopped before it leaves the previous ISO
	// with its own sidecars, never a new ISO beside an old inventory.
	suffixes := append([]string(nil), s.sidecars...)
	if s.clearComplete {
		suffixes = append(suffixes, overlayCompleteSBOMSuffix)
	}
	suffixes = append(suffixes, ".iso")
	for _, suffix := range suffixes {
		if fi, err := os.Lstat(filepath.Join(s.buildDir, s.base+suffix)); err == nil && !fi.Mode().IsRegular() {
			s.discard()
			return fmt.Errorf("%s is not a regular file; remove it or choose another image name", filepath.Join(s.buildDir, s.base+suffix))
		}
	}
	// From here a file of the previous build may be moved into the staging directory, so a
	// kill before the end must not let a later build reclaim it.
	if err := os.WriteFile(filepath.Join(s.dir, stagingKeepMarker), []byte("a publication began here; the previous build's files may be in this directory as old.*\n"), 0o600); err != nil {
		s.discard()
		return fmt.Errorf("mark the staging directory %s: %w", s.dir, err)
	}
	type step struct {
		final, backup string
		hadOld        bool
	}
	var done []step
	// undo puts the files that were replaced back. When that fails the staging directory,
	// which then holds the only copy of a previous file, is kept and named.
	undo := func(cause error) error {
		var rerrs []error
		for i := len(done) - 1; i >= 0; i-- {
			st := done[i]
			var err error
			if st.hadOld {
				err = renameFn(st.backup, st.final)
			} else {
				err = os.Remove(st.final)
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				rerrs = append(rerrs, err)
			}
		}
		if len(rerrs) == 0 {
			s.discard()
			return cause
		}
		return errors.Join(cause, fmt.Errorf("the previous build could not be restored; its files are kept in %s: %w", s.dir, errors.Join(rerrs...)))
	}
	for _, suffix := range suffixes {
		st := step{final: filepath.Join(s.buildDir, s.base+suffix), backup: filepath.Join(s.dir, "old"+suffix)}
		if err := renameFn(st.final, st.backup); err == nil {
			st.hadOld = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return undo(err)
		}
		done = append(done, st)
		if suffix == overlayCompleteSBOMSuffix && s.clearComplete {
			// A rebuild that now has no base SBOM must not leave an earlier build's complete
			// sidecar claiming a full inventory: it only moves aside.
			continue
		}
		if err := renameFn(filepath.Join(s.dir, "new"+suffix), st.final); err != nil {
			return undo(err)
		}
	}
	s.discard() // the set-aside copies, and whatever is left of the staged files
	return nil
}

// discard removes the staging directory: the staged files not yet published and the
// copies set aside. It is the build's own directory, so nothing else is touched.
func (s *stagedOutputs) discard() { _ = os.RemoveAll(s.dir) }

// checkOutputsAreNotBaseline refuses an output path (the ISO or one of its SBOM
// sidecars) that is the baseline ISO, also through a link: publishing there would
// replace or truncate the input, and a later failure would delete it. The baseline
// can have any name, and can share a file with an old sidecar.
func (b *ISOBuilder) checkOutputsAreNotBaseline(outputs ...string) error {
	inputs := []string{b.session.isoPath}
	if b.originalISO != "" {
		inputs = append(inputs, b.originalISO)
	}
	for _, input := range inputs {
		in, err := os.Stat(input)
		if errors.Is(err, fs.ErrNotExist) && input == b.originalISO && input != b.session.isoPath {
			continue // the original was moved away; the build works on its copy
		}
		if err != nil {
			return fmt.Errorf("check the baseline ISO %s: %w", input, err)
		}
		for _, p := range outputs {
			out, err := os.Stat(p)
			if err != nil {
				continue // nothing is there yet
			}
			if os.SameFile(in, out) {
				return fmt.Errorf("the build would write to %s, which is the baseline ISO; set another image.name or image.version, or move the baseline", p)
			}
		}
		// An output path that is a link on the way to the baseline (a directory link,
		// say) is not the baseline file, but replacing it would break the path to it.
		if err := checkOutputsNotOnPathTo(input, outputs); err != nil {
			return err
		}
	}
	return nil
}

// checkOutputsNotOnPathTo refuses an output that is a link on the way to input.
func checkOutputsNotOnPathTo(input string, outputs []string) error {
	hops := symlinkHops(input)
	for _, p := range outputs {
		forms := []string{p}
		if abs, err := filepath.Abs(p); err == nil {
			forms = append(forms, abs)
			if parent, perr := filepath.EvalSymlinks(filepath.Dir(abs)); perr == nil {
				forms = append(forms, filepath.Join(parent, filepath.Base(abs)))
			}
		}
		for _, hop := range hops {
			for _, f := range forms {
				if hop == f {
					return fmt.Errorf("the build would write to %s, which is on the path to the baseline ISO %s; set another image.name or image.version, or move the baseline", p, input)
				}
			}
		}
	}
	return nil
}

// release unmounts everything, deletes the signing key, and removes the workspace
// unless debugging keeps it. The workspace is only removed once nothing is mounted
// in it: removing it through a live mount would delete the mounted files.
//
// It only acts on a workspace this builder holds the lock of. A build that never got
// the lock (another build is running in the workspace) owns nothing, and removing
// the directories would delete the other build's files. The lock is kept when the
// cleanup fails, so that a later call, with the same ownership, can finish it.
func (b *ISOBuilder) release(beforeUnlock func() error) error {
	// The key is deleted first, and kept when that fails so that a later call tries again;
	// the failure is returned with any other cleanup error, not only logged.
	var keyErr error
	if b.signer != nil {
		if err := b.signer.discard(); err != nil {
			keyErr = err
		} else {
			b.signer = nil
		}
	}
	return errors.Join(keyErr, b.releaseWorkspace(beforeUnlock))
}

// releaseWorkspace unmounts the session and clears the workspace, as release describes.
// beforeUnlock, when set, runs once that has succeeded and still under the lock: the
// ISO is published there, so that no other build can touch the output meanwhile.
func (b *ISOBuilder) releaseWorkspace(beforeUnlock func() error) error {
	if b.unlock == nil {
		return nil
	}
	if err := b.session.teardown(); err != nil {
		return err
	}
	if config.IsDebugMode() || !b.cleanupArmed {
		return b.unlockAfter(beforeUnlock)
	}
	dirs := b.managedDirs()
	// A mount this session did not make (left by a killed build, and not removed
	// because unmounting it failed) would make the delete run through it.
	if err := unmountStale(dirs...); err != nil {
		return err
	}
	var errs []error
	for _, d := range dirs {
		if err := os.RemoveAll(d); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", d, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	// The lock is let go last, once the mounts are gone and the workspace is removed:
	// until then another build must not start in it.
	return b.unlockAfter(beforeUnlock)
}

// unlockAfter runs the hook, then lets go of the workspace lock whatever the hook returned.
func (b *ISOBuilder) unlockAfter(beforeUnlock func() error) error {
	var err error
	if beforeUnlock != nil {
		err = beforeUnlock()
	}
	b.unlock()
	b.unlock = nil
	return err
}

// geteuidFn is the seam over the effective user id.
var geteuidFn = os.Geteuid

// hostCommandExistsFn is the seam over the host's command lookup.
var hostCommandExistsFn = shell.IsCommandExist

// hostTool is a host program the ISO overlay runs, and the package that has it.
type hostTool struct{ cmd, pkg string }

// The overlay pipeline does not install host dependencies as a create-mode build
// does, so a missing one is reported at the start instead.
var (
	// isoImageTools are always needed: they read the ISO's boot setup, write the new
	// ISO and build the overlay layer.
	isoImageTools = []hostTool{{"xorriso", "xorriso"}, {"mksquashfs", "squashfs-tools"}}
	// The pool's tools are checked where they are first needed: dpkg-deb, which reads the
	// control files, before the first archive is staged, and gpg when the index is signed.
	// An overlay whose archives are all on the ISO already needs neither.
	debControlTool = []hostTool{{"dpkg-deb", "dpkg"}}
	signingTool    = []hostTool{{"gpg", "gnupg"}}
	// localRepoTools index a local repository, which packageRepositories downloads use.
	localRepoTools = []hostTool{{"dpkg-scanpackages", "dpkg-dev"}}
)

// checkISOHostTools fails, naming the packages to install, when a tool is missing: the
// tools of every ISO build.
func checkISOHostTools(template *config.ImageTemplate) error {
	tools := append([]hostTool(nil), isoImageTools...)
	// The tool that indexes a local repository is checked where the resolver prepares
	// one (checkLocalRepositoryTools): an overlay whose packages are all on the ISO
	// already never gets there.
	return checkHostTools(tools)
}

// legacyMediaComponents are the components of the source line the installer writes for
// the media's pool when the ISO ships no cdrom.sources (24.04).
var legacyMediaComponents = []string{"main", "restricted"}

// offeredComponents is the list of components the installer reads from the media's pool,
// nil for all of them. components, found and all are what mediaComponents found in the
// ISO's cdrom.sources. Without a cdrom.sources the installer writes the pool's source
// itself and enables main and restricted only: a package of another component is not found.
func offeredComponents(sources string, components []string, found, all bool) []string {
	switch {
	case found && !all:
		return components
	case !hasSourceEntries(sources):
		return legacyMediaComponents
	}
	return nil
}

// checkLocalRepositoryTools fails, naming the package to install, when the template has
// a local repository and the tool that indexes it is missing.
func checkLocalRepositoryTools(repos []config.PackageRepository) error {
	for _, repo := range repos {
		// The placeholder path of a repository without packages or downloads is skipped
		// by the resolver, as an empty one is: nothing is indexed for it.
		if (repo.Path != "" && repo.Path != "<PATH>") || len(repo.Downloads) > 0 || len(repo.Packages) > 0 {
			return checkToolsFor("a local package repository", localRepoTools)
		}
	}
	return nil
}

func checkHostTools(tools []hostTool) error {
	return checkToolsFor("the ISO overlay", tools)
}

// checkToolsFor fails, naming the packages to install, when a tool is missing. subject
// says what needs them.
func checkToolsFor(subject string, tools []hostTool) error {
	var missing []string
	for _, t := range tools {
		ok, err := hostCommandExistsFn(t.cmd, shell.HostPath)
		if err != nil {
			return fmt.Errorf("check for %s: %w", t.cmd, err)
		}
		if !ok {
			missing = append(missing, fmt.Sprintf("%s (package %s)", t.cmd, t.pkg))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s needs host tools that are not installed: %s; install them and build again", subject, strings.Join(missing, ", "))
	}
	return nil
}

// lockWorkspace takes an exclusive lock on the build workspace workDir, in a file of
// a directory beside the workspaces (the workspace itself is deleted and recreated). It fails at once when
// another build holds the lock; the kernel drops the lock if this process dies, so
// a killed build leaves nothing to clear.
func lockWorkspace(workDir string) (unlock func(), err error) {
	// The lock files have a directory of their own: a file beside the workspaces would
	// take the name of a valid workspace ("edge.lock").
	// The lock is named by the real location of the workspace: the cleanup follows links
	// in the parent directories, and two names for one directory must share one lock.
	// The workspace itself is not a link, which would give it a second name.
	clean := filepath.Clean(workDir)
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return nil, fmt.Errorf("create the directory of the workspace: %w", err)
	}
	if fi, lerr := os.Lstat(clean); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("the work directory %s is a symbolic link; use the directory itself", workDir)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		return nil, fmt.Errorf("resolve the work directory %s: %w", workDir, err)
	}
	lockPath := filepath.Join(parent+".locks", filepath.Base(clean)+".lock")
	// Another user able to replace the lock file would let two builds lock different
	// files for one workspace.
	if err := preparePrivateDir(filepath.Dir(lockPath)); err != nil {
		return nil, fmt.Errorf("the directory of the workspace lock: %w", err)
	}
	// Not followed and not blocking on a FIFO: a link would let the reset remove the
	// inode the lock is held on, and a second build would lock another one.
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the workspace lock %s: %w", lockPath, err)
	}
	if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("the workspace lock %s is not a regular file", lockPath)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another build is using the work directory %s (lock %s); wait for it to finish, or build with a different systemConfig name", workDir, lockPath)
		}
		return nil, fmt.Errorf("lock the workspace %s: %w", lockPath, err)
	}
	return func() { f.Close() }, nil
}
