package overlay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

// isoBuilderRig wires an ISOBuilder to fakes for everything that needs root or a
// real ISO, and records what the pipeline did.
type isoBuilderRig struct {
	t       *testing.T
	b       *ISOBuilder
	mounts  *fakeISOMounts
	calls   []string
	staged  map[string]string // staged file -> content, captured when the ISO is written
	removed []string          // packages the install stage was asked to remove
	failAt  string            // build stage that fails

	squashMode os.FileMode // root mode the layer was asked to be written with
	signer     *fakePoolSigner
	resolveDir string // the download directory the resolver was given
}

// fakePoolSigner stands in for the throwaway gpg key, so the builder's tests need no gpg.
type fakePoolSigner struct {
	discarded  bool
	discardErr error
}

const fakePublicKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nFAKE\n-----END PGP PUBLIC KEY BLOCK-----\n"

func (f *fakePoolSigner) signDetached(_, sig string) error {
	return os.WriteFile(sig, []byte("-----BEGIN PGP SIGNATURE-----\n\nFAKE\n-----END PGP SIGNATURE-----\n"), 0o644)
}
func (f *fakePoolSigner) publicKey() (string, error) { return fakePublicKey, nil }
func (f *fakePoolSigner) discard() error {
	if f.discardErr != nil {
		return f.discardErr
	}
	f.discarded = true
	return nil
}
func (f *fakePoolSigner) close() { _ = f.discard() }

func (r *isoBuilderRig) note(s string) { r.calls = append(r.calls, s) }

func newISOBuilderRig(t *testing.T) *isoBuilderRig {
	t.Helper()
	sandbox := sandboxDirs(t)
	seams := saveBuilderSeams()
	origSquash, origRepack, origControl, origResolve, origBoot, origVerify, origPreflight := isoSquashFn, isoRepackFn, debControlFn, isoResolveFn, isoBootFilesFn, poolVerifyFn, isoPreflightFn
	t.Cleanup(func() {
		seams.restore()
		isoSquashFn, isoRepackFn, debControlFn, isoResolveFn, isoBootFilesFn, poolVerifyFn, isoPreflightFn = origSquash, origRepack, origControl, origResolve, origBoot, origVerify, origPreflight
	})
	isoBootFilesFn = func(string) ([]string, error) { return []string{"isolinux/boot.cat"}, nil }

	origExists := hostCommandExistsFn
	hostCommandExistsFn = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { hostCommandExistsFn = origExists })

	r := &isoBuilderRig{t: t, staged: map[string]string{}, signer: &fakePoolSigner{}}
	origSigner := newPoolSignerFn
	newPoolSignerFn = func() (poolSignerAPI, error) { return r.signer, nil }
	t.Cleanup(func() { newPoolSignerFn = origSigner })
	r.mounts = &fakeISOMounts{files: desktopISOFiles(t)}
	installFakeISOMounts(t, r.mounts)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			writeFakeISOPool(t, dir)
		}
		return nil
	}

	isoPath := filepath.Join(sandbox, "ubuntu.iso")
	if err := os.WriteFile(isoPath, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl := &config.ImageTemplate{
		Image:        config.ImageInfo{Name: "nvl-iso", Version: "1.0"},
		Target:       config.TargetInfo{OS: "ubuntu", Dist: "ubuntu26", Arch: "x86_64", ImageType: "iso"},
		SystemConfig: config.SystemConfig{Name: "nvl-iso"},
		Baseline: &config.Baseline{
			Mode:   config.BaselineModeOverlay,
			Source: &config.BaselineSource{Path: isoPath, Format: config.BaselineFormatISO},
		},
		OverlayPolicy: &config.OverlayPolicy{
			PackageOperation: config.OverlayPackageOpAdditiveAndUpgrade,
			ReplaceKernel:    &config.ReplaceKernel{Package: "linux-image-*-intel"},
			KernelCmdline:    "quiet",
		},
	}
	b, err := NewISOBuilder(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	r.b = b
	r.installSeams(sandbox)
	return r
}

// writeFakeISOPool adds an apt pool and a checksum list to a mounted fake ISO.
func writeFakeISOPool(t *testing.T, dir string) {
	t.Helper()
	suite := filepath.Join(dir, "dists", "resolute")
	if err := os.MkdirAll(filepath.Join(suite, "main", "binary-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(suite, "Release"):             testPoolRelease,
		filepath.Join(suite, poolIndexRelPath):      testPoolIndex,
		filepath.Join(dir, "md5sum.txt"):            "d41d8cd98f00b204e9800998ecf8427e  ./.disk/info\n",
		filepath.Join(dir, "casper", "other.stuff"): "x",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *isoBuilderRig) installSeams(sandbox string) {
	t := r.t
	debDir := filepath.Join(sandbox, "debs")
	if err := os.MkdirAll(debDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := &ResolutionPlan{
		DownloadDir: debDir,
		Seed:        []string{"hello", "linux-image-*-intel"},
		ToInstall: []ResolvedPackage{
			{Name: "libgreet1", Version: "1", Arch: "amd64", URL: "http://r/libgreet1_1_amd64.deb"},
			{Name: "hello", Version: "2.10", Arch: "amd64", URL: "http://r/hello_2.10_amd64.deb"},
			{Name: "linux-image-7.3-intel", Version: "7.3.1", Arch: "amd64", URL: "http://r/linux-image-7.3-intel_7.3.1_amd64.deb"},
		},
	}
	for _, p := range plan.ToInstall {
		name, _ := artifactFileFor(p)
		if err := os.WriteFile(filepath.Join(debDir, name), []byte("deb "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	debControlFn = func(path string) (string, error) {
		name := strings.SplitN(filepath.Base(path), "_", 2)[0]
		for _, p := range plan.ToInstall {
			if p.Name == name {
				return "Package: " + name + "\nVersion: " + p.Version + "\nArchitecture: " + p.Arch + "\n", nil
			}
		}
		return "", fmt.Errorf("no planned package %q", name)
	}

	builderDetectFn = func(root string, _ config.TargetInfo) (*BaselineInfo, []BaselinePackage, error) {
		r.note("detect:" + filepath.Base(root))
		return &BaselineInfo{OS: "ubuntu", Version: "26.04", Arch: "x86_64", PackageManager: PackageManagerAPT, PackageType: pkgTypeDeb}, nil, nil
	}
	builderValidateUsersFn = func(*config.ImageTemplate, string) error { r.note("validateUsers"); return nil }
	isoResolveFn = func(_ *config.ImageTemplate, _ *BaselineInfo, _ []BaselinePackage, dir string) (*ResolutionPlan, error) {
		r.note("resolve")
		r.resolveDir = dir
		return plan, nil
	}
	isoPreflightFn = func(*BaselineInfo, []BaselinePackage, *ResolutionPlan, *config.OverlayPolicy) (*PreflightReport, error) {
		r.note("preflight")
		return &PreflightReport{ToRemove: []string{"linux-image-7.0.0-30-generic"}}, nil
	}
	builderPrintPlanFn = func(*PackageStats) {}
	builderInstallFn = func(_ *BaselineInfo, _ string, p *ResolutionPlan, rep *PreflightReport) (*InstallResult, error) {
		r.note("install")
		if len(p.ToInstall) != 0 {
			t.Errorf("the ISO overlay must only remove from the root, but was asked to install %d package(s)", len(p.ToInstall))
		}
		r.removed = rep.ToRemove
		return &InstallResult{}, r.stageErr("install")
	}
	builderCreateUsersFn = func(*config.ImageTemplate, string) error { r.note("users"); return nil }
	builderConfigureFn = func(*config.ImageTemplate, string) error { r.note("configure"); return r.stageErr("configure") }
	builderProxyFn = func(string, config.ProxyConfig) error { r.note("proxy"); return nil }
	builderAddFilesFn = func(_ *config.ImageTemplate, _ string, stage string) error { r.note("addFiles:" + stage); return nil }
	builderRegenBootFn = func(*config.ImageTemplate, *BaselineInfo, string, *InstallResult, *ResolutionPlan, bool) error {
		t.Error("the ISO overlay must not regenerate the boot files of the live root")
		return nil
	}
	builderGrubRegenFn = func(*config.ImageTemplate, *BaselineInfo, string) error {
		t.Error("the ISO overlay must not regenerate GRUB of the live root")
		return nil
	}
	builderResizeFn = func(*config.ImageTemplate, *Context, *Layout, *ResolutionPlan) error {
		t.Error("the ISO overlay has no disk to resize")
		return nil
	}
	builderSBOMFn = func(*config.ImageTemplate, *BaselineInfo, string, *ResolutionPlan, *PreflightReport, string) (*overlaySBOMArtifacts, error) {
		r.note("sbom")
		delta := filepath.Join(sandbox, "delta.json")
		if err := os.WriteFile(delta, []byte("{}"), 0o644); err != nil {
			return nil, err
		}
		return &overlaySBOMArtifacts{deltaPath: delta, completeIsDeltaOnly: true}, nil
	}
	isoSquashFn = func(src, dst string, rootMode os.FileMode) error {
		r.note("squash:" + filepath.Base(src))
		r.squashMode = rootMode
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, []byte("layer"), 0o644)
	}
	poolVerifyFn = func(*ISOBuilder) error { r.note("verifyPool"); return r.stageErr("verifyPool") }
	isoRepackFn = func(orig, tree, out string) error {
		r.note("repack")
		r.captureStage()
		return os.WriteFile(out, []byte("iso"), 0o644)
	}
}

func (r *isoBuilderRig) stageErr(stage string) error {
	if r.failAt == stage {
		return errors.New(stage + " failed")
	}
	return nil
}

// captureStage records the staged files before the workspace is cleaned up.
func (r *isoBuilderRig) captureStage() {
	err := filepath.Walk(r.b.stage, func(p string, info os.FileInfo, werr error) error {
		if werr != nil || info.IsDir() {
			return werr
		}
		rel, _ := filepath.Rel(r.b.stage, p)
		data, rerr := os.ReadFile(p)
		r.staged[filepath.ToSlash(rel)] = string(data)
		return rerr
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// A layer file name that the baseline already has is refused, not written over.
func TestISOBuilderRefusesALayerNameTheBaselineAlreadyHas(t *testing.T) {
	r := newISOBuilderRig(t)
	// The default layer name on the media, for either layer stack the catalog can pick.
	for _, f := range []string{"minimal.ict.squashfs", "minimal.en.ict.squashfs"} {
		r.mounts.files[f] = []byte("a layer of the baseline")
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err := r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "overlayPolicy.iso.layerName") {
		t.Fatalf("Postprocess = %v, want the layer name to be refused", err)
	}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "squash:") {
			t.Errorf("the layer was written over the baseline's file (%s)", c)
		}
	}
}

func TestISOBuilderBuildsAnISO(t *testing.T) {
	r := newISOBuilderRig(t)
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}

	wantCalls := []string{
		"detect:root", "validateUsers", "resolve", "preflight",
		"install", "users", "configure", "addFiles:pre-initramfs", "addFiles:",
		"sbom", "squash:upper", "verifyPool", "repack",
	}
	got := strings.Join(r.calls, ",")
	if got != strings.Join(wantCalls, ",") {
		t.Errorf("stage order = %s\nwant %s", got, strings.Join(wantCalls, ","))
	}
	// The layer's root is like the baseline's top layer root (the fake mount makes it
	// 0755), not the private mode of the upper directory.
	if r.squashMode != 0o755 {
		t.Errorf("layer root mode = %o, want 755", r.squashMode)
	}
	if len(r.removed) != 1 || r.removed[0] != "linux-image-7.0.0-30-generic" {
		t.Errorf("removed = %v, want the stock kernel passed to the removal", r.removed)
	}

	final := filepath.Join(filepath.Dir(b.emittedArtifact), "nvl-iso-1.0.iso")
	if b.emittedArtifact != final {
		t.Fatalf("artifact = %q, want %q", b.emittedArtifact, final)
	}
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("the ISO was not placed in the build directory: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(final, ".iso") + overlayDeltaSBOMSuffix); err != nil {
		t.Errorf("the delta SBOM sidecar is missing: %v", err)
	}

	r.checkStage(t)
	if len(r.mounts.mounts) != len(r.mounts.unmounts)+len(r.mounts.strictUnmounts) || len(r.mounts.active) != 0 || len(b.session.mounted) != 0 {
		t.Errorf("%d mounts but %d unmounts (%d strict), %d in effect, %d still tracked", len(r.mounts.mounts), len(r.mounts.unmounts), len(r.mounts.strictUnmounts), len(r.mounts.active), len(b.session.mounted))
	}
	if _, err := os.Stat(b.session.dir); !os.IsNotExist(err) {
		t.Errorf("the session workspace must be removed after a successful build: %v", err)
	}
}

// checkStage checks the files the overlay adds to the ISO.
func (r *isoBuilderRig) checkStage(t *testing.T) {
	t.Helper()
	for _, rel := range []string{
		"casper/minimal.en.ict.squashfs",
		"pool/main/h/hello/hello_2.10_amd64.deb",
		"pool/main/libg/libgreet1/libgreet1_1_amd64.deb",
		"pool/main/l/linux-image-7.3-intel/linux-image-7.3-intel_7.3.1_amd64.deb",
		"dists/resolute/Release",
		"dists/resolute/Release.gpg",
	} {
		if _, ok := r.staged[rel]; !ok {
			t.Errorf("%s was not staged; staged: %v", rel, keys(r.staged))
		}
	}
	// The index offers exactly the versions the plan pins, so the installer finds them.
	index := r.staged["dists/resolute/main/binary-amd64/Packages"]
	for _, want := range []string{"Package: hello\nVersion: 2.10\n", "Package: libgreet1\nVersion: 1\n", "Package: linux-image-7.3-intel\nVersion: 7.3.1\n"} {
		if !strings.Contains(index, want) {
			t.Errorf("the staged index lacks %q:\n%s", want, index)
		}
	}
	if !strings.HasPrefix(r.staged["dists/resolute/Release.gpg"], "-----BEGIN PGP SIGNATURE-----") {
		t.Errorf("Release.gpg must be an armored signature, got %q", r.staged["dists/resolute/Release.gpg"])
	}
	catalog := r.staged["casper/install-sources.yaml"]
	if !strings.Contains(catalog, "minimal.en.ict.squashfs") || !strings.Contains(catalog, "linux-image-7.3-intel") {
		t.Errorf("install-sources.yaml does not register the layer and the kernel:\n%s", catalog)
	}
	autoinstall := r.staged["autoinstall.yaml"]
	for _, want := range []string{"linux-image-7.3-intel", "hello=2.10"} {
		if !strings.Contains(autoinstall, want) {
			t.Errorf("autoinstall.yaml lacks %q:\n%s", want, autoinstall)
		}
	}
	if !strings.Contains(autoinstall, "interactive-sections:\n- '*'") && !strings.Contains(autoinstall, "interactive-sections:\n    - '*'") {
		t.Errorf("without installMode the installer must ask for every section, as the stock ISO does:\n%s", autoinstall)
	}
	if strings.Contains(autoinstall, "libgreet1") {
		t.Errorf("a dependency must not be pinned in autoinstall.yaml:\n%s", autoinstall)
	}
	md5s := r.staged["md5sum.txt"]
	for _, want := range []string{"./.disk/info", "./autoinstall.yaml", "./casper/minimal.en.ict.squashfs", "./dists/resolute/Release.gpg"} {
		if !strings.Contains(md5s, want) {
			t.Errorf("md5sum.txt lacks %s:\n%s", want, md5s)
		}
	}
	if strings.Contains(md5s, "md5sum.txt") {
		t.Errorf("md5sum.txt must not list itself:\n%s", md5s)
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestISOBuilderUnattendedInstallModeLeavesTheInstallerItsDefaults(t *testing.T) {
	r := newISOBuilderRig(t)
	r.b.template.OverlayPolicy.ISO = &config.OverlayISO{InstallMode: config.OverlayISOInstallModeUnattended}
	if err := r.b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}
	autoinstall := r.staged["autoinstall.yaml"]
	if !strings.Contains(autoinstall, "hello=2.10") {
		t.Errorf("autoinstall.yaml lacks the overlay's packages:\n%s", autoinstall)
	}
	if strings.Contains(autoinstall, "interactive-sections") {
		t.Errorf("an unattended ISO's autoinstall.yaml must not set interactive-sections:\n%s", autoinstall)
	}
}

func TestISOBuilderWritesTheGrubDropInAndTrustedSources(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	root := r.b.root()
	drop, err := os.ReadFile(filepath.Join(root, isoGrubDropInRel))
	if err != nil || !strings.Contains(string(drop), `GRUB_CMDLINE_LINUX="quiet"`) {
		t.Errorf("grub drop-in = %q, %v", drop, err)
	}
	// This ISO ships no cdrom.sources (like Ubuntu 24.04): its installer writes the
	// pool's source without a Signed-By, so the key goes to trusted.gpg.d, and no
	// cdrom.sources is invented (the installed system would keep a dangling source).
	key, err := os.ReadFile(filepath.Join(root, isoTrustedKeyRel))
	if err != nil || !strings.Contains(string(key), "BEGIN PGP PUBLIC KEY BLOCK") {
		t.Errorf("trusted key = %q, %v", key, err)
	}
	if _, err := os.Stat(filepath.Join(root, isoCdromSourcesRel)); !os.IsNotExist(err) {
		t.Errorf("cdrom.sources must not be created for an ISO that has none: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// An ISO that ships cdrom.sources (like Ubuntu 26.04) keeps trusting the pool
// through that file's Signed-By.
func TestISOBuilderReplacesTheSignedByOfTheISOsCdromSources(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main restricted\nSigned-By:\n old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(src)
	if err != nil || !strings.Contains(string(got), "BEGIN PGP PUBLIC KEY BLOCK") || strings.Contains(string(got), " old\n") || !strings.Contains(string(got), "Suites: resolute") {
		t.Errorf("cdrom.sources = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(r.b.root(), isoTrustedKeyRel)); !os.IsNotExist(err) {
		t.Errorf("the key must not also be trusted unscoped when cdrom.sources scopes it: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

func TestISOBuilderFailedBuildEmitsNothingAndReleasesTheMounts(t *testing.T) {
	r := newISOBuilderRig(t)
	r.failAt = "configure"
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	buildErr := b.Build()
	if buildErr == nil || !strings.Contains(buildErr.Error(), "configure failed") {
		t.Fatalf("Build error = %v", buildErr)
	}
	if err := b.Postprocess(buildErr); err != nil {
		t.Fatalf("Postprocess after a failed build = %v, want the cleanup to succeed", err)
	}
	for _, c := range r.calls {
		if c == "repack" || c == "sbom" {
			t.Errorf("%s ran after a failed build", c)
		}
	}
	if b.emittedArtifact != "" {
		t.Errorf("emitted %q after a failed build", b.emittedArtifact)
	}
	if len(b.session.mounted) != 0 {
		t.Errorf("mounts left: %v", b.session.mounted)
	}
}

func TestISOBuilderPostprocessSurfacesAnUnmountFailure(t *testing.T) {
	r := newISOBuilderRig(t)
	r.mounts.failUmnt = "/iso"
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	buildErr := errors.New("build broke")
	err := b.Postprocess(buildErr)
	if err == nil || !errors.Is(err, buildErr) || !strings.Contains(err.Error(), "cleanup failed") {
		t.Fatalf("err = %v, want the build error joined with the cleanup failure", err)
	}
	if _, statErr := os.Stat(b.session.dir); statErr != nil {
		t.Errorf("the workspace must be kept while something is still mounted in it: %v", statErr)
	}
}

func TestISOBuilderPreprocessUnwindsOnFailure(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return nil, errors.New("no such package")
	}
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "no such package") {
		t.Fatalf("err = %v", err)
	}
	if len(r.b.session.mounted) != 0 {
		t.Errorf("mounts left after a failed Preprocess: %v", r.b.session.mounted)
	}
	if err := r.b.Build(); err == nil {
		t.Error("Build must refuse to run after a failed Preprocess")
	}
}

func TestNewImageBuilderPicksByBaselineFormat(t *testing.T) {
	sandboxDirs(t)
	r := newISOBuilderRig(t)
	b, err := NewImageBuilder(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.(*ISOBuilder); !ok {
		t.Errorf("an ISO baseline got %T", b)
	}
	raw := *r.b.template
	rawBaseline := *raw.Baseline
	rawBaseline.Source = &config.BaselineSource{Path: "/some/base.raw"}
	raw.Baseline = &rawBaseline
	b, err = NewImageBuilder(&raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.(*Builder); !ok {
		t.Errorf("a raw baseline got %T", b)
	}
}

// A work directory the overlay mount cannot take is refused before the ISO is
// downloaded or mounted; found later, it would leave the mounts behind.
func TestISOBuilderRefusesAWorkDirTheMountCannotTakeBeforeMounting(t *testing.T) {
	r := newISOBuilderRig(t)
	r.b.stage = filepath.Join(filepath.Dir(r.b.stage), "iso stage")
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "cannot take") {
		t.Fatalf("err = %v, want the work directory refused", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("mounted before the check: %v", r.mounts.mounts)
	}
}

func TestISOBuilderRefusesAWorkspaceAnotherBuildHolds(t *testing.T) {
	r := newISOBuilderRig(t)
	unlock, err := lockWorkspace(r.b.workDir)
	if err != nil {
		t.Fatal(err)
	}
	err = r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "another build is using") {
		t.Fatalf("err = %v, want the busy workspace reported", err)
	}
	if len(r.mounts.mounts) != 0 || len(r.mounts.unmounts) != 0 {
		t.Errorf("the second build touched the first one's mounts: %v / %v", r.mounts.mounts, r.mounts.unmounts)
	}
	// The CLI still calls Postprocess after a failed Preprocess. The build that holds
	// the lock owns these directories; this one must not delete them.
	other := filepath.Join(r.b.stage, "other-build-file")
	if err := os.MkdirAll(r.b.stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatalf("Postprocess of a build that never started: %v", err)
	}
	if _, serr := os.Stat(other); serr != nil {
		t.Fatalf("Postprocess removed the workspace of the build that holds the lock: %v", serr)
	}
	unlock()

	// Once the other build is done the same builder can run, and ending it frees the
	// workspace again.
	if err := r.b.Preprocess(); err != nil {
		t.Fatalf("Preprocess after the lock was released: %v", err)
	}
	if _, err := lockWorkspace(r.b.workDir); err == nil {
		t.Fatal("the workspace must stay locked while the build runs")
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
	again, err := lockWorkspace(r.b.workDir)
	if err != nil {
		t.Fatalf("the workspace must be free after the build ends: %v", err)
	}
	again()
}

// previousBuild writes an earlier build's ISO and delta sidecar at the names this build
// publishes to, and returns their paths.
func previousBuild(t *testing.T, b *ISOBuilder) (isoPath, sidecar string) {
	t.Helper()
	buildDir, err := overlayImageBuildDir(b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("%s-%s", b.template.GetImageName(), overlayImageVersion(b.template, b.info))
	isoPath = filepath.Join(buildDir, base+".iso")
	sidecar = filepath.Join(buildDir, base+overlayDeltaSBOMSuffix)
	for _, f := range []string{isoPath, sidecar} {
		if err := os.WriteFile(f, []byte("previous build"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return isoPath, sidecar
}

// A teardown that fails after the ISO is written publishes nothing: the previous build of
// the same name and version stays as it was, and no temporary file is left.
func TestISOBuilderKeepsThePreviousBuildWhenTheTeardownFails(t *testing.T) {
	r := newISOBuilderRig(t)
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := b.Build(); err != nil {
		t.Fatal(err)
	}
	isoPath, sidecar := previousBuild(t, b)
	r.mounts.failUmnt = "/iso" // the ISO mount stays up through the emit and fails at the end
	err := b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "cleanup failed") {
		t.Fatalf("err = %v, want the teardown failure", err)
	}
	if b.emittedArtifact != "" {
		t.Errorf("reported %q as emitted although the build failed", b.emittedArtifact)
	}
	for _, p := range []string{isoPath, sidecar} {
		if got, rerr := os.ReadFile(p); rerr != nil || string(got) != "previous build" {
			t.Errorf("%s = %q, %v; the previous build must stay as it was", p, got, rerr)
		}
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(isoPath), ".ict-stage-*"))
	if len(left) != 0 {
		t.Errorf("staging directories left: %v", left)
	}
}

// A good teardown replaces the previous build, and a second call neither builds nor
// publishes again and leaves the published files alone.
func TestISOBuilderPublishesAfterTheTeardownAndOnlyOnce(t *testing.T) {
	r := newISOBuilderRig(t)
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := b.Build(); err != nil {
		t.Fatal(err)
	}
	isoPath, sidecar := previousBuild(t, b)
	if err := b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(isoPath); string(got) == "previous build" || b.emittedArtifact != isoPath {
		t.Fatalf("the ISO was not replaced (emitted %q, content %q)", b.emittedArtifact, got)
	}
	if got, _ := os.ReadFile(sidecar); string(got) == "previous build" {
		t.Error("the sidecar was not replaced")
	}
	repacks := 0
	for _, c := range r.calls {
		if c == "repack" {
			repacks++
		}
	}
	before, _ := os.ReadFile(isoPath)
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("a second Postprocess = %v, want it to do nothing", err)
	}
	after, rerr := os.ReadFile(isoPath)
	if rerr != nil || !bytes.Equal(before, after) {
		t.Errorf("the second call changed the published ISO (%v)", rerr)
	}
	again := 0
	for _, c := range r.calls {
		if c == "repack" {
			again++
		}
	}
	if again != repacks {
		t.Errorf("the ISO was written again (%d repacks, was %d)", again, repacks)
	}
}

// A call that retries the cleanup after a failed one does not build the ISO again.
func TestISOBuilderRetryAfterAFailedTeardownDoesNotEmitAgain(t *testing.T) {
	r := newISOBuilderRig(t)
	b := r.b
	if err := b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := b.Build(); err != nil {
		t.Fatal(err)
	}
	r.mounts.failUmnt = "/iso"
	if err := b.Postprocess(nil); err == nil {
		t.Fatal("want the teardown failure")
	}
	r.mounts.failUmnt = ""
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("the retry = %v, want the cleanup to finish", err)
	}
	if b.emittedArtifact != "" {
		t.Errorf("the retry published %q", b.emittedArtifact)
	}
}

func TestISOBuilderNamesMissingHostToolsBeforeTouchingTheISO(t *testing.T) {
	r := newISOBuilderRig(t)
	hostCommandExistsFn = func(cmd string, _ string) (bool, error) {
		return cmd != "mksquashfs" && cmd != "dpkg-scanpackages", nil
	}
	r.b.template.PackageRepositories = []config.PackageRepository{{Codename: "local", Path: "/srv/repo"}}
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "squashfs-tools") {
		t.Fatalf("err = %v, want the missing package named", err)
	}
	if strings.Contains(err.Error(), "xorriso") {
		t.Errorf("a tool that is installed was reported: %v", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("the ISO was mounted before the tools were checked: %v", r.mounts.mounts)
	}
}

func TestISOBuilderChecksDownloadTokensBeforeTouchingTheISO(t *testing.T) {
	r := newISOBuilderRig(t)
	os.Unsetenv("ICT_TEST_UNSET_TOKEN")
	r.b.template.SystemConfig.AdditionalFiles = []config.AdditionalFileInfo{{
		Final: "/etc/vendor.conf",
		Download: &config.AdditionalFileDownload{PackageDownload: config.PackageDownload{
			URL: "https://x.example.com/v.conf?sig=s3cret", SHA256: strings.Repeat("a", 64), TokenEnv: "ICT_TEST_UNSET_TOKEN"}},
	}}
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "ICT_TEST_UNSET_TOKEN") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want the unset variable named and no query", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("the ISO was mounted before the download settings were checked: %v", r.mounts.mounts)
	}
}

// The pool's private key is deleted as soon as it has signed and its public half is
// exported, before the ISO is published, and a key that cannot be deleted fails the build.
func TestISOBuilderDiscardsTheSigningKeyBeforePublishing(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if !r.signer.discarded {
		t.Error("the signing key was still there after the pool was signed")
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

func TestISOBuilderFailsWhenTheSigningKeyCannotBeDeleted(t *testing.T) {
	r := newISOBuilderRig(t)
	r.signer.discardErr = errors.New("device busy")
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "device busy") {
		t.Fatalf("err = %v, want the failed deletion reported", err)
	}
	// The key that could not be deleted is reported by the cleanup too, and kept so that
	// a later call tries again.
	if perr := r.b.Postprocess(err); perr == nil || !strings.Contains(perr.Error(), "device busy") {
		t.Fatalf("Postprocess = %v, want the key left behind reported", perr)
	}
	r.signer.discardErr = nil
	if err := r.b.Postprocess(err); err != nil {
		t.Fatalf("the retry of the cleanup: %v", err)
	}
	if !r.signer.discarded {
		t.Error("the key was not deleted by the retry")
	}
}

// An ISO baseline with a target that is not an ISO is refused as the template loader
// refuses it: the builder would emit an ISO regardless.
func TestNewISOBuilderRefusesATargetThatIsNotAnISO(t *testing.T) {
	r := newISOBuilderRig(t)
	tmpl := r.b.template
	tmpl.Target.ImageType = "raw"
	if _, err := NewISOBuilder(tmpl); err == nil || !strings.Contains(err.Error(), "target.imageType") {
		t.Fatalf("err = %v, want the target refused", err)
	}
}

// What an earlier build left mounted is unmounted before the baseline is acquired: the
// acquisition can replace the file it is mounted from.
func TestISOBuilderUnmountsStaleMountsBeforeAcquiringTheBaseline(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := os.MkdirAll(r.b.session.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(r.b.session.dir)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	origRead, origUmount, origDownload := readMountInfoFn, isoUmountFn, isoDownloadFn
	t.Cleanup(func() { readMountInfoFn, isoUmountFn, isoDownloadFn = origRead, origUmount, origDownload })
	stale := true
	readMountInfoFn = func() (string, error) {
		if stale {
			return "50 22 0:60 / " + real + "/iso ro - iso9660 /dev/loop1 ro\n", nil
		}
		return "", nil
	}
	isoUmountFn = func(string) error { order = append(order, "umount"); stale = false; return nil }
	iso := []byte("iso bytes")
	isoDownloadFn = func(_ context.Context, _, _, dst string) error {
		order = append(order, "download")
		return os.WriteFile(dst, iso, 0o644)
	}
	r.b.template.Baseline.Source = &config.BaselineSource{URL: "https://example.com/u.iso", Format: config.BaselineFormatISO, SHA256: sumHex("iso bytes")}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if len(order) < 2 || order[0] != "umount" || order[1] != "download" {
		t.Errorf("order = %v, want the stale mount released before the download", order)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A baseline in a directory the build clears would be deleted before it is mounted.
func TestISOBuilderRefusesABaselineInADirectoryItClears(t *testing.T) {
	for _, dir := range []string{"iso-stage", "iso-session", "iso-out"} {
		t.Run(dir, func(t *testing.T) {
			r := newISOBuilderRig(t)
			inside := filepath.Join(r.b.workDir, dir)
			if err := os.MkdirAll(inside, 0o755); err != nil {
				t.Fatal(err)
			}
			iso := filepath.Join(inside, "ubuntu.iso")
			if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.b.template.Baseline.Source.Path = iso
			err := r.b.Preprocess()
			if err == nil || !strings.Contains(err.Error(), "which the build clears") {
				t.Fatalf("err = %v, want the baseline refused", err)
			}
			if _, serr := os.Stat(iso); serr != nil {
				t.Errorf("the baseline was deleted: %v", serr)
			}
			if len(r.mounts.mounts) != 0 {
				t.Errorf("mounted: %v", r.mounts.mounts)
			}
		})
	}
}

// An overlay that adds no package leaves the pool as it is, signature included, even
// for an ISO whose pool this overlay could not extend.
func TestISOBuilderLeavesThePoolAloneWhenNoPackageIsAdded(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return &ResolutionPlan{}, nil
	}
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			return os.WriteFile(filepath.Join(dir, "dists", "resolute", "InRelease"), []byte("signed"), 0o644)
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatalf("a build that adds no package must not touch the pool: %v", err)
	}
	if r.b.pool.changed || r.b.pool.suite != "resolute" {
		t.Errorf("pool = %+v, want the suite kept and nothing changed", r.b.pool)
	}
	if r.signer.discarded {
		t.Error("a key was made although the pool did not change")
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// The version comes from the ISO's os-release when the template names none.
func TestISOBuilderRefusesAVersionThatIsAPath(t *testing.T) {
	r := newISOBuilderRig(t)
	r.b.template.Image.Version = ""
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.b.info.Version = "../../escape"
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err := r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "not one file name") {
		t.Fatalf("err = %v, want the file name refused", err)
	}
	buildDir, derr := overlayImageBuildDir(r.b.template)
	if derr != nil {
		t.Fatal(derr)
	}
	if _, serr := os.Stat(filepath.Join(buildDir, "..", "..", "escape.iso")); !os.IsNotExist(serr) {
		t.Errorf("something was written outside the build directory: %v", serr)
	}
}

func TestISOBuilderVersionWithAPlusIsKept(t *testing.T) {
	r := newISOBuilderRig(t)
	r.b.template.Image.Version = "26.04+build1"
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatalf("a version with a plus sign is a valid file name: %v", err)
	}
	if got := filepath.Base(r.b.emittedArtifact); got != "nvl-iso-26.04+build1.iso" {
		t.Errorf("emitted %q", got)
	}
}

// A previously emitted ISO used as the baseline, with the same name and version,
// would be replaced by the new one.
func TestISOBuilderRefusesToReplaceItsBaseline(t *testing.T) {
	r := newISOBuilderRig(t)
	buildDir, err := overlayImageBuildDir(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := filepath.Join(buildDir, "nvl-iso-1.0.iso")
	if err := os.WriteFile(prev, []byte("the baseline"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias.iso")
	if err := os.Symlink(prev, alias); err != nil {
		t.Fatal(err)
	}
	r.b.template.Baseline.Source.Path = alias
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err = r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "which is the baseline ISO") {
		t.Fatalf("err = %v, want the replacement refused", err)
	}
	if data, rerr := os.ReadFile(prev); rerr != nil || string(data) != "the baseline" {
		t.Errorf("the baseline was changed: %q, %v", data, rerr)
	}
}

// The mount reads the file that was opened; a file put in its place must not give
// the new ISO the other file's boot data.
func TestISOBuilderRefusesABaselineThatChangedDuringTheBuild(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	path := r.b.template.Baseline.Source.Path
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("another iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	err := r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "changed while it was being overlaid") {
		t.Fatalf("err = %v, want the changed baseline refused", err)
	}
}

// The archives are downloaded into a directory of the build, so another build that
// clears or refills the shared download directory cannot touch them.
func TestISOBuilderDownloadsIntoItsOwnDirectory(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if r.resolveDir != r.b.debsDir() {
		t.Fatalf("the resolver was given %q, want %q", r.resolveDir, r.b.debsDir())
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
}

// The SBOM documents are staged in the build's own workspace, published beside the ISO with
// their contents, and removed when the build is done with them, whether it succeeds or fails.
func TestISOBuilderStagesAndRemovesTheSBOMs(t *testing.T) {
	for name, failAt := range map[string]string{"success": "", "failure": "verifyPool"} {
		t.Run(name, func(t *testing.T) {
			r := newISOBuilderRig(t)
			// In debug mode the workspace is kept, so what the build itself removes is what is tested.
			prev := config.Global()
			debug := *prev
			debug.Logging.Level = "debug"
			config.SetGlobal(&debug)
			t.Cleanup(func() { config.SetGlobal(prev) })
			var stageDir string
			builderSBOMFn = func(_ *config.ImageTemplate, _ *BaselineInfo, _ string, _ *ResolutionPlan, _ *PreflightReport, parent string) (*overlaySBOMArtifacts, error) {
				if parent != r.b.sbomDir() {
					return nil, fmt.Errorf("staging parent = %q, want the build's workspace directory %q", parent, r.b.sbomDir())
				}
				stageDir = filepath.Join(parent, "overlay-sbom-x")
				if err := os.MkdirAll(stageDir, 0o700); err != nil {
					return nil, err
				}
				delta := filepath.Join(stageDir, overlayStagedDeltaName)
				complete := filepath.Join(stageDir, overlayStagedCompleteName)
				if err := os.WriteFile(delta, []byte(`{"delta":1}`), 0o644); err != nil {
					return nil, err
				}
				if err := os.WriteFile(complete, []byte(`{"complete":2}`), 0o644); err != nil {
					return nil, err
				}
				return &overlaySBOMArtifacts{deltaPath: delta, completePath: complete, stageDir: stageDir}, nil
			}
			r.failAt = failAt
			if err := r.b.Preprocess(); err != nil {
				t.Fatal(err)
			}
			if err := r.b.Build(); err != nil {
				t.Fatal(err)
			}
			err := r.b.Postprocess(nil)
			if (err != nil) != (failAt != "") || (failAt != "" && !strings.Contains(err.Error(), failAt+" failed")) {
				t.Fatalf("Postprocess = %v, want the failure of %q (none when empty)", err, failAt)
			}
			if stageDir == "" {
				t.Fatal("the SBOMs were never staged, so the removal proves nothing")
			}
			if filepath.Dir(stageDir) != r.b.sbomDir() {
				t.Errorf("staged in %s, want a directory of the build's workspace %s", stageDir, r.b.sbomDir())
			}
			if _, serr := os.Stat(stageDir); !os.IsNotExist(serr) {
				t.Errorf("the staged SBOMs were not removed: %v", serr)
			}
			if failAt != "" {
				return
			}
			base := strings.TrimSuffix(r.b.emittedArtifact, ".iso")
			for suffix, want := range map[string]string{overlayDeltaSBOMSuffix: `{"delta":1}`, overlayCompleteSBOMSuffix: `{"complete":2}`} {
				if data, rerr := os.ReadFile(base + suffix); rerr != nil || string(data) != want {
					t.Errorf("published %s = %q, %v; want %q", suffix, data, rerr, want)
				}
			}
		})
	}
}

func TestISOBuilderWorkspaceLock(t *testing.T) {
	work := filepath.Join(t.TempDir(), "overlay", "edge")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockWorkspace(work)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	// The lock does not take the name of a workspace: a build named "edge.lock" works.
	other := filepath.Join(filepath.Dir(work), "edge.lock")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatalf("a workspace named edge.lock cannot be created: %v", err)
	}
	unlock, err = lockWorkspace(other)
	if err != nil {
		t.Fatal(err)
	}
	unlock()

	// A link in place of the lock file is refused, not followed.
	lockPath := filepath.Join(filepath.Dir(work)+".locks", "edge.lock")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), lockPath); err != nil {
		t.Fatal(err)
	}
	if _, err := lockWorkspace(work); err == nil {
		t.Fatal("a lock file that is a link was followed")
	}
}

func TestISOBuilderReadsCdromSourcesWithALimit(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/apt/sources.list.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := readFileInRoot(root, isoCdromSourcesRel); got != "" || err != nil {
		t.Fatalf("a missing file = %q, %v, want the empty string", got, err)
	}
	big := strings.Repeat("x", maxISOSourcesFile+1)
	if err := os.WriteFile(filepath.Join(root, isoCdromSourcesRel), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readFileInRoot(root, isoCdromSourcesRel); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the oversized file refused", err)
	}
}

func TestISOBuilderChecksPackageRepositoryDownloadsBeforeTouchingTheISO(t *testing.T) {
	r := newISOBuilderRig(t)
	os.Unsetenv("ICT_TEST_UNSET_PKG_TOKEN")
	r.b.template.PackageRepositories = []config.PackageRepository{{
		Codename: "vendor",
		Downloads: []config.PackageDownload{{
			URL: "https://x.example.com/p.deb?sig=s3cret", SHA256: strings.Repeat("b", 64), TokenEnv: "ICT_TEST_UNSET_PKG_TOKEN"}},
	}}
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "ICT_TEST_UNSET_PKG_TOKEN") || !strings.Contains(err.Error(), "vendor") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want the unset variable and the repository named, and no query", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("the ISO was mounted before the download settings were checked: %v", r.mounts.mounts)
	}
}

// A local baseline in a directory the build clears is not deleted when its acquisition
// fails (a pinned checksum that does not match, say): nothing of the workspace is
// removed until the build owns it.
func TestISOBuilderDoesNotDeleteALocalBaselineWhenAcquiringItFails(t *testing.T) {
	r := newISOBuilderRig(t)
	inside := filepath.Join(r.b.workDir, "iso-stage")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(inside, "ubuntu.iso")
	if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.b.template.Baseline.Source.Path = iso
	r.b.template.Baseline.Source.SHA256 = strings.Repeat("0", 64)
	err := r.b.Preprocess()
	if err == nil {
		t.Fatal("Preprocess succeeded with a wrong checksum")
	}
	if perr := r.b.Postprocess(err); perr != nil {
		t.Fatal(perr)
	}
	if _, serr := os.Stat(iso); serr != nil {
		t.Errorf("the baseline was deleted: %v", serr)
	}
}

func TestISOBuilderWorkspaceLockResolvesLinks(t *testing.T) {
	root := t.TempDir()
	active := filepath.Join(root, "overlay", "active")
	if err := os.MkdirAll(active, 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockWorkspace(active)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	// The same directory reached through a linked parent shares the lock.
	if err := os.Symlink(filepath.Join(root, "overlay"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := lockWorkspace(filepath.Join(root, "alias", "active")); err == nil || !strings.Contains(err.Error(), "another build is using") {
		t.Fatalf("err = %v, want the lock shared through a linked parent", err)
	}
	// A workspace that is itself a link has a second name and is refused.
	if err := os.Symlink(active, filepath.Join(root, "overlay", "second")); err != nil {
		t.Fatal(err)
	}
	if _, err := lockWorkspace(filepath.Join(root, "overlay", "second")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("err = %v, want the linked workspace refused", err)
	}
}

// A builder that is used again takes the lock anew, and owns nothing of the workspace
// until it clears it: what an earlier attempt could remove is not removed by a later one.
func TestISOBuilderRetryDoesNotInheritTheCleanupOfAnEarlierAttempt(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return nil, errors.New("no such package")
	}
	if err := r.b.Preprocess(); err == nil {
		t.Fatal("Preprocess succeeded")
	}
	inside := filepath.Join(r.b.workDir, "iso-stage")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(inside, "ubuntu.iso")
	if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.b.template.Baseline.Source.Path = iso
	r.b.template.Baseline.Source.SHA256 = strings.Repeat("0", 64)
	if err := r.b.Preprocess(); err == nil {
		t.Fatal("the second Preprocess succeeded with a wrong checksum")
	}
	if _, err := os.Stat(iso); err != nil {
		t.Errorf("the baseline was deleted by the retry: %v", err)
	}
}

// A link in a managed directory is deleted by the reset even when it leads outside.
func TestISOBuilderRefusesABaselineThatIsALinkInADirectoryItClears(t *testing.T) {
	r := newISOBuilderRig(t)
	outside := r.b.template.Baseline.Source.Path
	inside := filepath.Join(r.b.workDir, "iso-stage")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(inside, "ubuntu.iso")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	r.b.template.Baseline.Source.Path = link
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "which the build clears") {
		t.Fatalf("err = %v, want the linked baseline refused", err)
	}
	if _, serr := os.Lstat(link); serr != nil {
		t.Errorf("the link was deleted: %v", serr)
	}
}

// The sidecars are written next to the ISO, and the baseline can be one of those files.
func TestISOBuilderRefusesASidecarThatIsTheBaseline(t *testing.T) {
	r := newISOBuilderRig(t)
	buildDir, err := overlayImageBuildDir(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	delta := filepath.Join(buildDir, "nvl-iso-1.0"+overlayDeltaSBOMSuffix)
	if err := os.Link(r.b.template.Baseline.Source.Path, delta); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err = r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "which is the baseline ISO") {
		t.Fatalf("err = %v, want the sidecar that is the baseline refused", err)
	}
	if data, _ := os.ReadFile(delta); string(data) != "iso" {
		t.Errorf("the baseline was changed through the sidecar: %q", data)
	}
}

// An overlay that adds no package does not need the pool's suite, which an ISO with no
// cdrom.sources and two suites does not name.
func TestISOBuilderFilesOnlyOverlayNeedsNoSuite(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return &ResolutionPlan{}, nil
	}
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			other := filepath.Join(dir, "dists", "resolute-updates")
			if err := os.MkdirAll(other, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(other, "Release"), []byte(testPoolRelease), 0o644)
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatalf("a build that adds no package must not need the pool's suite: %v", err)
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
}

// What was verified is what is mounted and repacked: a baseline identified while it was
// verified is held to that file, not to whatever is at the path when it is mounted.
func TestISOSessionKeepsTheIdentityOfTheVerifiedBaseline(t *testing.T) {
	dir := t.TempDir()
	verified := filepath.Join(dir, "verified.iso")
	other := filepath.Join(dir, "other.iso")
	for _, p := range []string{verified, other} {
		if err := os.WriteFile(p, []byte("iso"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(verified)
	if err != nil {
		t.Fatal(err)
	}
	s := newISOSession(filepath.Join(dir, "session"))
	s.isoStat = fi
	s.isoPath = other // the path now leads to another file
	if err := s.checkBaselineUnchanged(); err == nil {
		t.Fatal("a file other than the verified one was accepted")
	}
	s.isoPath = verified
	if err := s.checkBaselineUnchanged(); err != nil {
		t.Fatalf("the verified file was refused: %v", err)
	}
}

// The pool tools are needed only when packages are added to the pool.
func TestISOBuilderNeedsGnuPGOnlyToAddPackages(t *testing.T) {
	noPool := func(cmd, _ string) (bool, error) { return cmd != "gpg" && cmd != "dpkg-deb", nil }

	r := newISOBuilderRig(t)
	hostCommandExistsFn = noPool
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "dpkg") {
		t.Fatalf("err = %v, want dpkg named for an overlay that adds packages", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}
	// With dpkg-deb present but no gpg, the signing is what is missing.
	r = newISOBuilderRig(t)
	hostCommandExistsFn = func(cmd, _ string) (bool, error) { return cmd != "gpg", nil }
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	err = r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "gnupg") {
		t.Fatalf("err = %v, want gnupg named once the pool is signed", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}

	r = newISOBuilderRig(t)
	hostCommandExistsFn = noPool
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return &ResolutionPlan{}, nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatalf("an overlay that adds no package must not need gpg: %v", err)
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
}

// A retry downloads and verifies the ISO again; it must not be held to the identity of
// the file of the attempt before.
func TestISOBuilderRetryForgetsTheIdentityOfAnEarlierBaseline(t *testing.T) {
	r := newISOBuilderRig(t)
	stale, err := os.Stat(r.b.template.Baseline.Source.Path)
	if err != nil {
		t.Fatal(err)
	}
	r.b.session.isoStat = stale
	other := filepath.Join(t.TempDir(), "other.iso")
	if err := os.WriteFile(other, []byte("another file"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.b.template.Baseline.Source.Path = other
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatalf("the new baseline was held to the identity of the earlier one: %v", err)
	}
}

// A comment-only cdrom.sources has no source to carry the key, so the key is trusted
// through trusted.gpg.d like an absent file.
func TestISOBuilderTrustsTheKeyWhenCdromSourcesHasOnlyComments(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("# nothing here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.b.root(), isoTrustedKeyRel)); err != nil {
		t.Errorf("the key was not installed: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A correct pin makes the build work on a copy, but the original is still the file the
// reset would delete when it lies in a directory the build clears.
func TestISOBuilderRefusesAPinnedBaselineInADirectoryItClears(t *testing.T) {
	r := newISOBuilderRig(t)
	inside := filepath.Join(r.b.workDir, "iso-stage")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(inside, "ubuntu.iso")
	if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("iso"))
	r.b.template.Baseline.Source.Path = iso
	r.b.template.Baseline.Source.SHA256 = hex.EncodeToString(sum[:])
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "which the build clears") {
		t.Fatalf("err = %v, want the original refused", err)
	}
	if _, serr := os.Stat(iso); serr != nil {
		t.Errorf("the original was deleted: %v", serr)
	}
}

// With a pinned baseline the build works on a copy; an output that is the original
// file is refused too.
func TestISOBuilderRefusesToReplaceThePinnedOriginal(t *testing.T) {
	r := newISOBuilderRig(t)
	buildDir, err := overlayImageBuildDir(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	prev := filepath.Join(buildDir, "nvl-iso-1.0.iso")
	if err := os.WriteFile(prev, []byte("the baseline"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("the baseline"))
	r.b.template.Baseline.Source.Path = prev
	r.b.template.Baseline.Source.SHA256 = hex.EncodeToString(sum[:])
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if r.b.session.isoPath == prev {
		t.Fatal("the build did not work on a copy")
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err = r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "which is the baseline ISO") {
		t.Fatalf("err = %v, want the replacement of the original refused", err)
	}
	if data, rerr := os.ReadFile(prev); rerr != nil || string(data) != "the baseline" {
		t.Errorf("the original was changed: %q, %v", data, rerr)
	}
}

// A repository with only packages: is indexed in a local repository too; the tool is
// checked where the resolver prepares it.
func TestCheckLocalRepositoryToolsCoversAPackagesOnlyRepository(t *testing.T) {
	orig := hostCommandExistsFn
	hostCommandExistsFn = func(cmd string, _ string) (bool, error) { return cmd != "dpkg-scanpackages", nil }
	t.Cleanup(func() { hostCommandExistsFn = orig })
	local := []config.PackageRepository{{Codename: "local", Packages: []string{"https://example.com/p.deb"}}}
	if err := checkLocalRepositoryTools(local); err == nil || !strings.Contains(err.Error(), "dpkg-dev") {
		t.Fatalf("err = %v, want dpkg-dev named", err)
	}
	// A repository that is only a URL needs no index of ours.
	if err := checkLocalRepositoryTools([]config.PackageRepository{{Codename: "r", URL: "https://example.com/apt"}}); err != nil {
		t.Errorf("a remote repository was refused: %v", err)
	}
}

// The original of a pinned baseline can be rotated away once the copy is made.
func TestISOBuilderPublishesWhenThePinnedOriginalWasMovedAway(t *testing.T) {
	r := newISOBuilderRig(t)
	sum := sha256.Sum256([]byte("iso"))
	r.b.template.Baseline.Source.SHA256 = hex.EncodeToString(sum[:])
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(r.b.template.Baseline.Source.Path); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatalf("a moved original must not fail the publication: %v", err)
	}
}

// The work directory is where root works: a parent others can write to is refused.
func TestISOBuilderRefusesAWorkDirectoryOthersCanChange(t *testing.T) {
	r := newISOBuilderRig(t)
	parent := filepath.Dir(r.b.workDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "can be written by other users") {
		t.Fatalf("err = %v, want the writable parent refused", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("mounted: %v", r.mounts.mounts)
	}
}

// Packages go to main; a media source that does not offer it would leave them unused.
func TestISOBuilderRefusesAMediaSourceThatDoesNotOfferMain(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "lists only the components restricted") {
		t.Fatalf("err = %v, want the missing component reported", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}
}

// The ISO is announced when its mounts are released, not before: a teardown that fails
// takes the ISO away again.
func TestISOBuilderAnnouncesTheISOOnlyAfterTeardown(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	logged := captureOverlayLog(t)
	orig := isoUmountFn
	isoUmountFn = func(string) error { return errors.New("target is busy") }
	t.Cleanup(func() { isoUmountFn = orig })
	if err := r.b.Postprocess(nil); err == nil {
		t.Fatal("a failed teardown was not reported")
	}
	if out := logged(); strings.Contains(out, "Overlay build complete") {
		t.Errorf("the ISO was announced although its teardown failed:\n%s", out)
	}
}

// With a good teardown the ISO is announced.
func TestISOBuilderAnnouncesTheISOWhenTeardownSucceeds(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	logged := captureOverlayLog(t)
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
	if out := logged(); !strings.Contains(out, "Overlay build complete") {
		t.Errorf("the ISO was not announced:\n%s", out)
	}
}

// A suite name that is a link to the re-signed suite is served by the re-signed Release,
// so the source keeps it with the new key.
func TestISOBuilderKeepsASuiteAliasWithTheResignedKey(t *testing.T) {
	r := newISOBuilderRig(t)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			return os.Symlink("resolute", filepath.Join(dir, "dists", "stable"))
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("Types: deb\nURIs: file:///cdrom\nSuites: resolute stable\nComponents: main\nSigned-By: /old.gpg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(src)
	stanzas := splitDeb822(string(got))
	if len(stanzas) != 1 || strings.Join(deb822Field(stanzas[0], "Suites"), " ") != "resolute stable" || strings.Contains(string(got), "/old.gpg") {
		t.Errorf("cdrom.sources = %q, want one stanza for resolute and stable with the new key", got)
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
}

// A media source for another architecture says nothing about the build's: with none for
// the target the suite is not taken from it, and the build stops.
func TestISOBuilderRefusesWhenNoMediaSourceIsForTheArchitecture(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\nArchitectures: arm64\n")
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "no enabled media source for the architecture amd64") {
		t.Fatalf("err = %v, want the missing source reported", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}
}

// An entry for another architecture listed first does not decide the suite.
func TestISOBuilderTakesTheSuiteFromTheSourceOfItsArchitecture(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, "Types: deb\nURIs: file:///cdrom\nSuites: noble\nComponents: main\nArchitectures: arm64\n\n"+
		"Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nArchitectures: amd64\n")
	if err := r.b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// main offered through a source of an alias directory counts as offered.
func TestISOBuilderCountsAComponentOfferedThroughAnAlias(t *testing.T) {
	r := newISOBuilderRig(t)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			return os.Symlink("resolute", filepath.Join(dir, "dists", "stable"))
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n\n"+
		"Types: deb\nURIs: file:///cdrom\nSuites: stable\nComponents: main\n")
	if err := r.b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A link in a directory the build clears is deleted by the reset wherever it sits in the
// chain to the ISO, not only when it is the path given or the final file.
func TestISOBuilderRefusesABaselineReachedThroughALinkInTheWorkspace(t *testing.T) {
	r := newISOBuilderRig(t)
	real := filepath.Join(filepath.Dir(r.b.workDir), "real.iso")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.b.stage, 0o755); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(r.b.stage, "hop.iso")
	if err := os.Symlink(real, hop); err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(t.TempDir(), "outer.iso")
	if err := os.Symlink(hop, outer); err != nil {
		t.Fatal(err)
	}
	err := r.b.checkBaselineOutsideWorkspace(outer)
	if err == nil || !strings.Contains(err.Error(), "which the build clears") {
		t.Fatalf("err = %v, want the link in the workspace refused", err)
	}
}

// Two suite directories whose Release files are hard links are two suites, not aliases.
func TestISOBuilderDoesNotTakeHardLinkedReleaseFilesForAnAlias(t *testing.T) {
	r := newISOBuilderRig(t)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			other := filepath.Join(dir, "dists", "resolute-updates")
			if err := os.MkdirAll(other, 0o755); err != nil {
				return err
			}
			return os.Link(filepath.Join(dir, "dists", "resolute", "Release"), filepath.Join(other, "Release"))
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("Types: deb\nURIs: file:///cdrom\nSuites: resolute resolute-updates\nComponents: main\nSigned-By: /old.gpg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(src)
	stanzas := splitDeb822(string(got))
	if len(stanzas) != 2 || !strings.Contains(strings.Join(stanzas[1], "\n"), "/old.gpg") {
		t.Errorf("resolute-updates must keep its own key in a stanza of its own:\n%s", got)
	}
	if err := r.b.Postprocess(errors.New("stop")); err != nil {
		t.Fatal(err)
	}
}

func (r *isoBuilderRig) writeSources(t *testing.T, content string) {
	t.Helper()
	src := filepath.Join(r.b.root(), isoCdromSourcesRel)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A link in a parent directory of the path counts as well: the reset deletes it, and the
// ISO would not be there to mount.
func TestISOBuilderRefusesABaselineReachedThroughADirectoryLinkInTheWorkspace(t *testing.T) {
	r := newISOBuilderRig(t)
	elsewhere := filepath.Join(filepath.Dir(r.b.workDir), "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "u.iso"), []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.b.stage, 0o755); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(r.b.stage, "dir")
	if err := os.Symlink(elsewhere, dirLink); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dirLink, alias); err != nil {
		t.Fatal(err)
	}
	err := r.b.checkBaselineOutsideWorkspace(filepath.Join(alias, "u.iso"))
	if err == nil || !strings.Contains(err.Error(), "which the build clears") {
		t.Fatalf("err = %v, want the directory link in the workspace refused", err)
	}
}

// Sources for deb-src only make the installer read no pool: packages added to it would
// not be found.
func TestISOBuilderRefusesSourcesWithoutABinaryMediaSource(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, "Types: deb-src\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\n")
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "no enabled binary media source") {
		t.Fatalf("err = %v, want the missing binary source reported", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}
}

// A name that is not one plain name is refused when the builder is made, as it is when a
// template is loaded: the layer file is written by root under the staging directory.
func TestNewISOBuilderRefusesALayerNameThatIsAPath(t *testing.T) {
	r := newISOBuilderRig(t)
	tmpl := r.b.template
	tmpl.OverlayPolicy.ISO = &config.OverlayISO{LayerName: "../../etc/x"}
	if _, err := NewISOBuilder(tmpl); err == nil || !strings.Contains(err.Error(), "layerName") {
		t.Fatalf("err = %v, want the layer name refused", err)
	}
}

// After a failed Preprocess whose cleanup also failed, the builder still holds the
// workspace and its mounts: another attempt is refused until the cleanup can finish,
// so it cannot mount a second ISO over the first.
func TestISOBuilderRetryWaitsForTheCleanupOfAFailedAttempt(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return nil, errors.New("no such package")
	}
	orig := isoUmountFn
	isoUmountFn = func(string) error { return errors.New("target is busy") }
	t.Cleanup(func() { isoUmountFn = orig })
	if err := r.b.Preprocess(); err == nil {
		t.Fatal("Preprocess succeeded")
	}
	mounted := len(r.mounts.mounts)
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "cleanup of the earlier attempt") {
		t.Fatalf("err = %v, want the retry refused while the cleanup is pending", err)
	}
	if len(r.mounts.mounts) != mounted {
		t.Errorf("the retry mounted again: %v", r.mounts.mounts)
	}
}

// A files-only overlay does not need cdrom.sources: one that cannot be read does not stop it.
func TestISOBuilderFilesOnlyOverlayIgnoresUnreadableSources(t *testing.T) {
	r := newISOBuilderRig(t)
	isoResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage, string) (*ResolutionPlan, error) {
		return &ResolutionPlan{DownloadDir: t.TempDir()}, nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, strings.Repeat("# filler\n", maxISOSourcesFile/9+10))
	if err := r.b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// The tool that indexes a local repository is not a precondition of the build: an overlay
// whose packages are all on the ISO already never prepares the repository.
func TestISOBuilderPreflightNeedsNoLocalRepositoryTool(t *testing.T) {
	r := newISOBuilderRig(t)
	hostCommandExistsFn = func(cmd string, _ string) (bool, error) { return cmd != "dpkg-scanpackages", nil }
	tmpl := r.b.template
	tmpl.PackageRepositories = []config.PackageRepository{{Codename: "local", Path: "/srv/repo"}}
	if err := checkISOHostTools(tmpl); err != nil {
		t.Fatalf("the preflight needs dpkg-scanpackages: %v", err)
	}
}

// apt requires Components for a suite name: a source without them offers nothing.
func TestISOBuilderRefusesANamedSuiteWithoutComponents(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	r.writeSources(t, "Types: deb\nURIs: file:///cdrom\nSuites: resolute\n")
	err := r.b.Build()
	if err == nil || !strings.Contains(err.Error(), "lists no Components") {
		t.Fatalf("err = %v, want the missing Components reported", err)
	}
	if err := r.b.Postprocess(err); err != nil {
		t.Fatal(err)
	}
}

// An exact repository path (a suite ending in /) is not an alias of the suite of dists/.
func TestISOBuilderSameSuiteIgnoresAnExactPath(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	same := r.b.sameSuite("resolute")
	if !same("resolute") {
		t.Error("a suite is not its own alias")
	}
	if same("resolute/") {
		t.Error("resolute/ is an exact path, not the suite")
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A template built in code gets the loader's validation: options an ISO ignores are refused.
func TestNewISOBuilderRefusesOptionsAnISOIgnores(t *testing.T) {
	r := newISOBuilderRig(t)
	dkms := r.b.template
	dkms.SystemConfig.Dkms.Enabled = true
	if _, err := NewISOBuilder(dkms); err == nil || !strings.Contains(err.Error(), "dkms") {
		t.Fatalf("err = %v, want dkms refused", err)
	}
	dkms.SystemConfig.Dkms.Enabled = false
	dkms.Disk.MaxSize = "10G"
	if _, err := NewISOBuilder(dkms); err == nil || !strings.Contains(err.Error(), "maxSize") {
		t.Fatalf("err = %v, want disk.maxSize refused", err)
	}
}

// A file that is replaced keeps its restrictive mode: cdrom.sources can hold credentials.
func TestWriteFileInRootKeepsTheModeOfTheFileItReplaces(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := filepath.Join(root, "etc", "apt", "sources.list.d", "cdrom.sources")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileInRoot(root, "etc/apt/sources.list.d/cdrom.sources", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600 kept", fi.Mode().Perm(), err)
	}
	// A file that was not there gets the usual mode.
	if err := writeFileInRoot(root, "etc/new.conf", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(root, "etc/new.conf")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode of a new file = %v, %v", fi.Mode().Perm(), err)
	}
}

// The check that an overlay ISO template is one comes first, and the loader's whole
// baseline validation follows.
func TestValidateISOOverlayRefusesWhatTheLoaderRefuses(t *testing.T) {
	r := newISOBuilderRig(t)
	var nilTmpl *config.ImageTemplate
	if err := nilTmpl.ValidateISOOverlay(); err == nil {
		t.Error("a nil template was accepted")
	}
	raw := *r.b.template
	rawBaseline := *raw.Baseline
	rawBaseline.Source = &config.BaselineSource{Path: "/x.raw", Format: config.BaselineFormatRaw}
	raw.Baseline = &rawBaseline
	if err := raw.ValidateISOOverlay(); err == nil {
		t.Error("a raw baseline was accepted")
	}
	bad := *r.b.template
	policy := *bad.OverlayPolicy
	policy.KernelCmdline = "quiet\nGRUB_X=$(reboot)"
	bad.OverlayPolicy = &policy
	if err := bad.ValidateISOOverlay(); err == nil {
		t.Error("a kernel command line the loader refuses was accepted")
	}
}

// A link in the image is followed for the mode, and replaced, not written through.
func TestWriteFileInRootKeepsTheModeOfALinkedFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "etc", "apt", "sources.list.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "etc", "apt", "real.sources")
	if err := os.WriteFile(real, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "cdrom.sources")
	if err := os.Symlink("../real.sources", link); err != nil {
		t.Fatal(err)
	}
	if err := writeFileInRoot(root, "etc/apt/sources.list.d/cdrom.sources", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("replacement = %v, %v; want a regular file of mode 0600", fi.Mode(), err)
	}
	if data, _ := os.ReadFile(real); string(data) != "secret" {
		t.Errorf("the link target was written through: %q", data)
	}
}

// An output that is a link on the way to the baseline is refused: replacing it would break
// the path to the ISO.
func TestISOBuilderRefusesAnOutputThatIsALinkOnThePathToTheBaseline(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(realDir, "u.iso")
	if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	sbomLink := filepath.Join(dir, "out.complete.sbom")
	if err := os.Symlink(realDir, sbomLink); err != nil {
		t.Fatal(err)
	}
	if err := checkOutputsNotOnPathTo(filepath.Join(sbomLink, "u.iso"), []string{filepath.Join(dir, "out.iso"), sbomLink}); err == nil || !strings.Contains(err.Error(), "on the path to the baseline") {
		t.Fatalf("err = %v, want the output on the path refused", err)
	}
	if err := checkOutputsNotOnPathTo(iso, []string{filepath.Join(dir, "out.iso"), sbomLink}); err != nil {
		t.Errorf("an output off the path was refused: %v", err)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

func TestOfferedComponents(t *testing.T) {
	t.Parallel()
	if got := offeredComponents("", nil, false, false); strings.Join(got, " ") != "main restricted" {
		t.Errorf("no cdrom.sources: %v, want main and restricted", got)
	}
	if got := offeredComponents("# only a comment\n", nil, false, false); strings.Join(got, " ") != "main restricted" {
		t.Errorf("a comment-only file: %v", got)
	}
	src := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main universe\n"
	if got := offeredComponents(src, []string{"main", "universe"}, true, false); strings.Join(got, " ") != "main universe" {
		t.Errorf("listed components: %v", got)
	}
	if got := offeredComponents(src, nil, true, true); got != nil {
		t.Errorf("a source with no Components offers all: %v", got)
	}
}

// The placeholder path of a repository without packages is no local repository.
func TestCheckLocalRepositoryToolsIgnoresThePlaceholderPath(t *testing.T) {
	orig := hostCommandExistsFn
	hostCommandExistsFn = func(string, string) (bool, error) { return false, nil }
	t.Cleanup(func() { hostCommandExistsFn = orig })
	if err := checkLocalRepositoryTools([]config.PackageRepository{{Codename: "r", URL: "https://example.com/apt", Path: "<PATH>"}}); err != nil {
		t.Errorf("the placeholder was taken for a local repository: %v", err)
	}
	if err := checkLocalRepositoryTools([]config.PackageRepository{{Codename: "r", Path: "<PATH>", Packages: []string{"https://example.com/p.deb"}}}); err == nil {
		t.Error("a placeholder path with packages needs the tool")
	}
}

func TestClassifySuiteDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dists := filepath.Join(root, "dists")
	if err := os.MkdirAll(filepath.Join(dists, "resolute"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"rel":     "resolute",
		"abs":     "/cdrom/dists/resolute",
		"host":    "/etc",
		"escapes": "../elsewhere/resolute",
	} {
		if err := os.Symlink(target, filepath.Join(dists, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"resolute", "rel", "abs"} {
		if got, err := classifySuiteDir(root, name); err != nil || got != "resolute" {
			t.Errorf("classifySuiteDir(%s) = %q, %v; want resolute", name, got, err)
		}
	}
	if err := os.Symlink("missing/../resolute", filepath.Join(dists, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host", "escapes", "dangling"} {
		if _, err := classifySuiteDir(root, name); err == nil {
			t.Errorf("classifySuiteDir(%s) classified a link that leaves the media", name)
		}
	}
}

// A suite alias that is an absolute link into /cdrom counts as the suite; a link that leaves
// the media stops the build, since the sources naming it cannot be told apart.
func TestISOBuilderClassifiesSuiteAliasesWithTheMediaAtCdrom(t *testing.T) {
	for name, tt := range map[string]struct{ target, wantErr string }{
		"absolute into /cdrom": {"/cdrom/dists/resolute", ""},
		"leaves the media":     {"/etc", "cannot be matched"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newISOBuilderRig(t)
			populate := isoMountFn
			isoMountFn = func(target, dir, flags string) error {
				if err := populate(target, dir, flags); err != nil {
					return err
				}
				if strings.Contains(flags, "iso9660") {
					return os.Symlink(tt.target, filepath.Join(dir, "dists", "stable"))
				}
				return nil
			}
			if err := r.b.Preprocess(); err != nil {
				t.Fatal(err)
			}
			r.writeSources(t, "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\n\nTypes: deb\nURIs: file:///cdrom\nSuites: stable\nComponents: main\n")
			err := r.b.Build()
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Build: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if perr := r.b.Postprocess(err); perr != nil {
				t.Fatal(perr)
			}
		})
	}
}

// The message of a missing local-repository tool does not blame an ISO overlay: a disk
// overlay reaches it too.
func TestCheckLocalRepositoryToolsMessageIsFormatNeutral(t *testing.T) {
	orig := hostCommandExistsFn
	hostCommandExistsFn = func(string, string) (bool, error) { return false, nil }
	t.Cleanup(func() { hostCommandExistsFn = orig })
	err := checkLocalRepositoryTools([]config.PackageRepository{{Codename: "l", Path: "/srv/repo"}})
	if err == nil || strings.Contains(err.Error(), "ISO") || !strings.Contains(err.Error(), "dpkg-dev") {
		t.Fatalf("err = %v", err)
	}
}

// md5sum.txt may list a staged file under another name (dists/stable/Release for
// dists/resolute/Release): that entry would keep the old digest, so it is dropped.
func TestISOBuilderDropsMD5EntriesThatAreAliasesOfStagedFiles(t *testing.T) {
	r := newISOBuilderRig(t)
	populate := isoMountFn
	isoMountFn = func(target, dir, flags string) error {
		if err := populate(target, dir, flags); err != nil {
			return err
		}
		if strings.Contains(flags, "iso9660") {
			return os.Symlink("resolute", filepath.Join(dir, "dists", "stable"))
		}
		return nil
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	md5 := filepath.Join(r.b.session.isoMount, isoMD5SumsRel)
	if err := os.WriteFile(md5, []byte("aaa  ./dists/resolute/Release\nbbb  ./dists/stable/Release\nccc  ./casper/vmlinuz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.writeChecksums(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(r.b.stage, isoMD5SumsRel))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "dists/stable/Release") || strings.Contains(string(got), "bbb") {
		t.Errorf("the stale alias entry stays:\n%s", got)
	}
	if !strings.Contains(string(got), "dists/resolute/Release") || !strings.Contains(string(got), "casper/vmlinuz") {
		t.Errorf("md5sum.txt lost entries that are valid:\n%s", got)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A name that passes through a staged file on its way to somewhere else is an alias too:
// dists/stable/Release leads through dists/resolute/Release, which is a link to a shared
// file that the overlay replaces with a regular file.
func TestAliasesOfStagedCountsEveryNameOnTheWalk(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	root := r.b.session.isoMount
	if err := os.MkdirAll(filepath.Join(root, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shared", "Release"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(root, "dists", "resolute", "Release")
	_ = os.Remove(rel)
	if err := os.Symlink("../../shared/Release", rel); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("resolute", filepath.Join(root, "dists", "stable")); err != nil {
		t.Fatal(err)
	}
	sums := []byte("aaa  ./dists/stable/Release\nbbb  ./casper/vmlinuz\n")
	got := r.b.aliasesOfStaged(sums, []string{"dists/resolute/Release"})
	if len(got) != 1 || got[0] != "dists/stable/Release" {
		t.Errorf("aliases = %v, want [dists/stable/Release]", got)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A name in md5sum.txt that is another way to reach a boot image xorriso patches keeps the
// old digest too, so it is dropped with the image's own entry.
func TestISOBuilderDropsMD5EntriesThatAreAliasesOfBootFiles(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	root := r.b.session.isoMount
	if err := os.MkdirAll(filepath.Join(root, "casper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "casper", "boot.img"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("casper/boot.img", filepath.Join(root, "alias.img")); err != nil {
		t.Fatal(err)
	}
	sums := []byte("aaa  ./alias.img\nbbb  ./casper/vmlinuz\n")
	got := r.b.aliasesOfStaged(sums, []string{"casper/boot.img"})
	if len(got) != 1 || got[0] != "alias.img" {
		t.Errorf("aliases = %v, want [alias.img]", got)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// The build stages in a directory of its own: an earlier file that happens to carry what
// used to be a temporary name (here from another image) is neither overwritten nor
// removed, whether the build succeeds or fails.
func TestISOBuilderStagingDoesNotTouchFilesWithSimilarNames(t *testing.T) {
	for _, fail := range []bool{false, true} {
		r := newISOBuilderRig(t)
		buildDir, err := overlayImageBuildDir(r.b.template)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(buildDir, 0o755); err != nil {
			t.Fatal(err)
		}
		other := []string{".ict-new-nvl-iso-1.0.iso", ".ict-old-nvl-iso-1.0.iso", ".ict-old-nvl-iso-1.0" + overlayDeltaSBOMSuffix}
		for _, n := range other {
			if err := os.WriteFile(filepath.Join(buildDir, n), []byte("other image"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.b.Preprocess(); err != nil {
			t.Fatal(err)
		}
		if err := r.b.Build(); err != nil {
			t.Fatal(err)
		}
		if fail {
			r.mounts.failUmnt = "/iso"
		}
		if err := r.b.Postprocess(nil); (err != nil) != fail {
			t.Fatalf("fail=%v: Postprocess = %v", fail, err)
		}
		for _, n := range other {
			if data, _ := os.ReadFile(filepath.Join(buildDir, n)); string(data) != "other image" {
				t.Errorf("fail=%v: %s = %q, want it left as it was", fail, n, data)
			}
		}
	}
}

// The files are published under the workspace lock: another build cannot start in the
// workspace, and write the same temporary names, until they are in place.
func TestISOBuilderPublishesUnderTheWorkspaceLock(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	var published, lockedWhile int
	renameFn = func(a, b string) error {
		if strings.Contains(a, ".ict-stage-") {
			published++
			if unlock, err := lockWorkspace(r.b.workDir); err != nil {
				lockedWhile++
			} else {
				unlock()
			}
		}
		return orig(a, b)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
	if published == 0 || lockedWhile != published {
		t.Errorf("%d of %d renames ran under the lock", lockedWhile, published)
	}
	again, err := lockWorkspace(r.b.workDir)
	if err != nil {
		t.Fatalf("the lock must be free after the build: %v", err)
	}
	again()
}

// stagedFixture writes a previous build in a directory and a staged one in its staging
// directory.
func stagedFixture(t *testing.T) (*stagedOutputs, string) {
	t.Helper()
	dir := t.TempDir()
	stage := filepath.Join(dir, ".ict-stage-x")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, stagingOwnerMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := &stagedOutputs{buildDir: dir, base: "img-1", dir: stage,
		final: filepath.Join(dir, "img-1.iso"), sidecars: []string{overlayDeltaSBOMSuffix}}
	for path, content := range map[string]string{
		filepath.Join(dir, "img-1.iso"):                    "old iso",
		filepath.Join(dir, "img-1"+overlayDeltaSBOMSuffix): "old delta",
		filepath.Join(stage, "new.iso"):                    "new iso",
		filepath.Join(stage, "new"+overlayDeltaSBOMSuffix): "new delta",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return st, dir
}

func readAll(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = string(data)
	}
	return out
}

// A rename that fails part way puts the earlier files back: the previous build is whole.
func TestPublishRestoresThePreviousBuildWhenARenameFails(t *testing.T) {
	st, dir := stagedFixture(t)
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error {
		if filepath.Base(a) == "new.iso" { // the last step, after the sidecar was replaced
			return errors.New("disk full")
		}
		return orig(a, b)
	}
	if err := st.publish(); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v, want the rename failure", err)
	}
	got := readAll(t, dir)
	if len(got) != 2 || got["img-1.iso"] != "old iso" || got["img-1"+overlayDeltaSBOMSuffix] != "old delta" {
		t.Errorf("directory = %v, want only the previous build", got)
	}
}

// A final name that is not a regular file stops the publication before anything changes.
func TestPublishRefusesAFinalNameThatIsNotAFile(t *testing.T) {
	st, dir := stagedFixture(t)
	if err := os.Remove(filepath.Join(dir, "img-1"+overlayDeltaSBOMSuffix)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "img-1"+overlayDeltaSBOMSuffix), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.publish(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v, want the directory refused", err)
	}
	if got := readAll(t, dir); got["img-1.iso"] != "old iso" || len(got) != 2 {
		t.Errorf("directory = %v, want the previous ISO untouched and the staged files removed", got)
	}
}

// A build cancelled after the ISO was staged publishes nothing.
func TestPublishStopsWhenTheBuildIsCancelled(t *testing.T) {
	st, dir := stagedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer runctx.SetContext(ctx)()
	if err := st.publish(); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	if got := readAll(t, dir); len(got) != 2 || got["img-1.iso"] != "old iso" {
		t.Errorf("directory = %v, want the previous build and no staged file", got)
	}
}

// A successful publication replaces the previous build and leaves no backup.
func TestPublishReplacesThePreviousBuild(t *testing.T) {
	st, dir := stagedFixture(t)
	if err := st.publish(); err != nil {
		t.Fatal(err)
	}
	got := readAll(t, dir)
	if len(got) != 2 || got["img-1.iso"] != "new iso" || got["img-1"+overlayDeltaSBOMSuffix] != "new delta" {
		t.Errorf("directory = %v", got)
	}
}

// When the previous build cannot be put back, the staging directory that holds its files is
// kept and named, and a later build leaves it alone.
func TestPublishKeepsTheBackupsWhenTheRestoreFails(t *testing.T) {
	st, dir := stagedFixture(t)
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	renameFn = func(a, b string) error {
		switch filepath.Base(a) {
		case "new.iso", "old.iso":
			return errors.New("io error")
		}
		return orig(a, b)
	}
	err := st.publish()
	if err == nil || !strings.Contains(err.Error(), "could not be restored") || !strings.Contains(err.Error(), st.dir) {
		t.Fatalf("err = %v, want the failed restore and the kept directory named", err)
	}
	if data, rerr := os.ReadFile(filepath.Join(st.dir, "old.iso")); rerr != nil || string(data) != "old iso" {
		t.Errorf("the previous ISO is gone from the kept directory: %q, %v", data, rerr)
	}
	reclaimStaging(dir)
	if _, serr := os.Stat(st.dir); serr != nil {
		t.Errorf("a directory marked to be kept was reclaimed: %v", serr)
	}
}

// A staging directory left by a killed build is removed by the next build; a file or link
// with a similar name is not.
func TestReclaimStagingRemovesAbandonedDirectories(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{".ict-stage-a", ".ict-stage-b"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"new.iso", stagingOwnerMarker} {
			if err := os.WriteFile(filepath.Join(dir, d, f), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".ict-stage-b", stagingKeepMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".ict-stage-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	reclaimStaging(dir)
	got := readAll(t, dir)
	if _, ok := got[".ict-stage-a"]; ok {
		t.Error("an abandoned staging directory was kept")
	}
	if _, ok := got[".ict-stage-b"]; !ok {
		t.Error("a directory marked to be kept was removed")
	}
	if _, ok := got[".ict-stage-file"]; !ok {
		t.Error("a plain file was removed")
	}
}

// The directory is marked before the first file of the previous build is moved, so that a
// build killed in the middle of a publication leaves it for recovery.
func TestPublishMarksTheDirectoryBeforeMovingAnything(t *testing.T) {
	st, dir := stagedFixture(t)
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	var marked, renames int
	renameFn = func(a, b string) error {
		renames++
		if _, err := os.Lstat(filepath.Join(st.dir, stagingKeepMarker)); err == nil {
			marked++
		}
		return orig(a, b)
	}
	if err := st.publish(); err != nil {
		t.Fatal(err)
	}
	if renames == 0 || marked != renames {
		t.Errorf("%d of %d renames ran with the marker in place", marked, renames)
	}
	if got := readAll(t, dir); len(got) != 2 {
		t.Errorf("directory = %v, want the staging directory gone after a good publication", got)
	}
}

// A rebuild without a base SBOM removes the stale complete sidecar before it replaces the
// ISO, so the ISO is always the last file to change.
func TestPublishReplacesTheISOLast(t *testing.T) {
	st, _ := stagedFixture(t)
	st.clearComplete = true
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	var order []string
	renameFn = func(a, b string) error {
		if filepath.Base(a) == "new.iso" {
			order = append(order, "iso")
		}
		if strings.HasSuffix(filepath.Base(a), overlayCompleteSBOMSuffix) {
			order = append(order, "complete")
		}
		return orig(a, b)
	}
	if err := st.publish(); err != nil {
		t.Fatal(err)
	}
	if n := len(order); n < 2 || order[n-1] != "iso" {
		t.Errorf("order = %v, want the ISO last", order)
	}
}

// A directory that only has a staging name is not the build's: one without the owner marker,
// or with a file the build never writes there (a baseline ISO or its SBOM, say), is left alone.
func TestReclaimStagingLeavesDirectoriesItDoesNotOwn(t *testing.T) {
	dir := t.TempDir()
	mk := func(d string, files ...string) {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, d, f), []byte("keep me"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk(".ict-stage-saved", "input.iso")                       // no owner marker
	mk(".ict-stage-mixed", stagingOwnerMarker, "archive.iso") // a file the build never writes
	mk(".ict-stage-mine", stagingOwnerMarker, "new.iso")      // the build's own
	reclaimStaging(dir)
	got := readAll(t, dir)
	if _, ok := got[".ict-stage-saved"]; !ok {
		t.Error("a directory without the owner marker was removed")
	}
	if _, ok := got[".ict-stage-mixed"]; !ok {
		t.Error("a directory with a foreign file was removed")
	}
	if _, ok := got[".ict-stage-mine"]; ok {
		t.Error("the build's own abandoned directory was kept")
	}
}

// An earlier build's new.iso can be the baseline of this one. Its directory looks abandoned
// and owned, but the build reads the ISO, so it stays, whether the template names the file
// directly or through a link.
func TestReclaimStagingKeepsTheDirectoryOfTheBaseline(t *testing.T) {
	dir := t.TempDir()
	mk := func(d string) string {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{stagingOwnerMarker, "new.iso"} {
			if err := os.WriteFile(filepath.Join(dir, d, f), []byte("baseline"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, d, "new.iso")
	}
	direct := mk(".ict-stage-direct")
	linked := mk(".ict-stage-linked")
	mk(".ict-stage-other")
	link := filepath.Join(t.TempDir(), "baseline.iso")
	if err := os.Symlink(linked, link); err != nil {
		t.Fatal(err)
	}
	reclaimStaging(dir, direct, link)
	got := readAll(t, dir)
	for _, d := range []string{".ict-stage-direct", ".ict-stage-linked"} {
		if _, ok := got[d]; !ok {
			t.Errorf("%s holds the baseline and was removed", d)
		}
	}
	if _, ok := got[".ict-stage-other"]; ok {
		t.Error("an abandoned directory that holds no input was kept")
	}
}

// A second system config whose build directory is a link to this one has a workspace lock of
// its own, so the output directory is locked as well: until the files are published it cannot
// reclaim, stage or publish there.
func TestISOBuilderLocksTheOutputDirectoryThroughALink(t *testing.T) {
	r := newISOBuilderRig(t)
	buildDir, err := overlayImageBuildDir(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "other-config")
	if err := os.Symlink(buildDir, alias); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	orig := renameFn
	t.Cleanup(func() { renameFn = orig })
	var published, blocked int
	renameFn = func(a, b string) error {
		if strings.Contains(a, ".ict-stage-") {
			published++
			real, err := filepath.EvalSymlinks(alias)
			if err != nil {
				t.Error(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if unlock, err := lockFileIn(ctx, real, outputLockName); err != nil {
				blocked++
			} else {
				unlock()
			}
		}
		return orig(a, b)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
	if published == 0 || blocked != published {
		t.Errorf("published %d files, another config was kept out for %d of them", published, blocked)
	}
	// Once the build is over the directory can be locked again.
	unlock, err := lockFileIn(context.Background(), buildDir, outputLockName)
	if err != nil {
		t.Fatalf("the output lock was not released: %v", err)
	}
	unlock()
}

// The baseline's SBOM can be named by a relative path through a relative link; the
// directory it leads to is still found.
func TestReclaimStagingKeepsTheDirectoryOfARelativeInput(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "out")
	stage := filepath.Join(dir, ".ict-stage-dead")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{stagingOwnerMarker, "new.delta.spdx.json"} {
		if err := os.WriteFile(filepath.Join(stage, f), []byte("sbom"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("out", ".ict-stage-dead"), filepath.Join(root, "saved")); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	reclaimStaging(dir, filepath.Join("saved", "new.delta.spdx.json"))
	if _, err := os.Stat(filepath.Join(stage, "new.delta.spdx.json")); err != nil {
		t.Errorf("the SBOM the build reads was removed: %v", err)
	}
}

// An output directory that is a link to a place outside the work directory is refused, and
// nothing is written there: the build runs as root.
func TestISOBuilderRefusesAnOutputDirectoryOutsideTheWorkDirectory(t *testing.T) {
	r := newISOBuilderRig(t)
	buildDir, err := overlayImageBuildDir(r.b.template)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(buildDir), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, buildDir); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	err = r.b.Postprocess(nil)
	if err == nil || !strings.Contains(err.Error(), "outside the work directory") {
		t.Fatalf("Postprocess = %v, want the output directory to be refused", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("%d files were written outside the work directory", len(entries))
	}
}

// A work directory of "/" contains every path: the prefix is not built as "//".
func TestCheckOutputDirConfinedAllowsTheRootAsWorkDirectory(t *testing.T) {
	prev := config.Global()
	cfg := *prev
	cfg.WorkDir = "/"
	config.SetGlobal(&cfg)
	t.Cleanup(func() { config.SetGlobal(prev) })
	if err := checkOutputDirConfined("/ubuntu-ubuntu26-x86_64/imagebuild/x"); err != nil {
		t.Errorf("a directory under / was refused: %v", err)
	}
}

// A work directory that is itself reached through a link is fine: both sides are resolved.
func TestCheckOutputDirConfinedAllowsALinkedWorkDirectory(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "work")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	prev := config.Global()
	cfg := *prev
	cfg.WorkDir = link
	config.SetGlobal(&cfg)
	t.Cleanup(func() { config.SetGlobal(prev) })
	if err := checkOutputDirConfined(filepath.Join(link, "provider", "imagebuild", "x")); err != nil {
		t.Errorf("a directory in a linked work directory was refused: %v", err)
	}
}

// What a move across file systems leaves in the staging directory (its lock, and the scratch
// directory of a copy that was cut short) does not make the directory foreign.
func TestReclaimStagingRemovesWhatAnInterruptedMoveLeft(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, ".ict-stage-x")
	scratch := filepath.Join(stage, ".ict-move-0123456789abcdef")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		filepath.Join(stage, stagingOwnerMarker), filepath.Join(stage, moveLockName),
		filepath.Join(scratch, moveScratchMarker), filepath.Join(scratch, "file"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reclaimStaging(dir)
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Errorf("the abandoned directory with a move's leftovers was kept: %v", err)
	}
	// A foreign file in the scratch directory still makes the directory foreign.
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(stage, stagingOwnerMarker), filepath.Join(scratch, "mine.iso")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reclaimStaging(dir)
	if _, err := os.Stat(filepath.Join(scratch, "mine.iso")); err != nil {
		t.Errorf("a foreign file in the scratch directory was deleted: %v", err)
	}
}
