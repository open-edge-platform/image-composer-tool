package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/image/imageinspect"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// mkSBOMDir creates <root>/usr/share/sbom populated with the named files (name ->
// contents) and returns the root. It backs the baseline-SBOM discovery tests,
// which exercise the fix for the shadowing bug where a delta-only spdx_manifest
// was picked over the baseline's real inventory.
func mkSBOMDir(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	sbomDir := filepath.Join(root, "usr", "share", "sbom")
	if err := os.MkdirAll(sbomDir, 0o755); err != nil {
		t.Fatalf("mkdir sbom dir: %v", err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(sbomDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return root
}

func TestReadBaselineSBOM_ReadsTimestampedInventory(t *testing.T) {
	const wantName = "spdx_manifest_deb_ubuntu_20260101_120000.json"
	const wantBody = `{"packages":[{"name":"libc6"}]}`
	root := mkSBOMDir(t, map[string]string{wantName: wantBody})

	name, data, ok := readBaselineSBOM(root)
	if !ok {
		t.Fatalf("expected to find baseline SBOM")
	}
	if name != wantName {
		t.Errorf("name = %q, want %q", name, wantName)
	}
	if string(data) != wantBody {
		t.Errorf("data = %q, want %q", data, wantBody)
	}
}

func TestReadBaselineSBOM_AbsentWhenNoSBOMDir(t *testing.T) {
	root := t.TempDir() // no usr/share/sbom
	if _, _, ok := readBaselineSBOM(root); ok {
		t.Fatalf("expected no baseline SBOM when the directory is absent")
	}
}

func TestReadBaselineSBOM_AbsentWhenNoJSON(t *testing.T) {
	root := mkSBOMDir(t, map[string]string{"README.txt": "not json"})
	if _, _, ok := readBaselineSBOM(root); ok {
		t.Fatalf("expected no baseline SBOM when the directory holds no JSON")
	}
}

// TestReadBaselineSBOM_RejectsSymlinkedDirChain guards against an untrusted baseline
// that points /usr/share/sbom (an ancestor of the manifest file) at a host directory:
// the read must refuse before os.ReadDir would list that host dir and ingest an
// arbitrary host JSON into the emitted SBOM.
func TestReadBaselineSBOM_RejectsSymlinkedDirChain(t *testing.T) {
	// A host directory holding a JSON the attacker wants ingested.
	hostDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hostDir, "spdx_manifest.json"), []byte(`{"packages":[{"name":"host-secret"}]}`), 0o644); err != nil {
		t.Fatalf("write host json: %v", err)
	}
	// Baseline root whose usr/share/sbom is a symlink to the host dir.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "share"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(hostDir, filepath.Join(root, "usr", "share", "sbom")); err != nil {
		t.Fatalf("symlink sbom dir: %v", err)
	}
	if _, _, ok := readBaselineSBOM(root); ok {
		t.Fatal("must refuse to read the inherited SBOM through a symlinked directory chain")
	}
}

func TestPickBaselineSBOMName_PrefersSpdxManifestOverOtherJSON(t *testing.T) {
	// A create-mode timestamped manifest sits beside an unrelated JSON; the
	// spdx_manifest* file must win regardless of lexical order.
	root := mkSBOMDir(t, map[string]string{
		"aaa-other.json": "{}",
		"spdx_manifest_deb_ubuntu_20260101_120000.json": "{}",
	})
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	name, ok := pickBaselineSBOMName(entries)
	if !ok || name != "spdx_manifest_deb_ubuntu_20260101_120000.json" {
		t.Fatalf("pick = (%q,%v), want the spdx_manifest file", name, ok)
	}
}

// The overlay replaces the manifest it inherits under its own name, so it must only take a
// name the disk inspector accepts: otherwise `build --inspect` would miss the merged SBOM.
func TestPickBaselineSBOMName_OnlyTakesANameTheDiskInspectorAccepts(t *testing.T) {
	root := mkSBOMDir(t, map[string]string{
		"spdx_manifest_a build.json": "{}",
		"spdx_manifest_b;id.json":    "{}",
		"spdx_manifest_\u00e9.json":  "{}",
		"zzz-other.json":             "{}",
	})
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	name, ok := pickBaselineSBOMName(entries)
	if !ok || name != "zzz-other.json" {
		t.Fatalf("pick = (%q,%v), want the only name the inspector accepts", name, ok)
	}
	if !imageinspect.IsSBOMFileName(name) {
		t.Fatalf("%q is not accepted by the disk inspector", name)
	}
	// With none acceptable, there is no inherited manifest and the default name is used.
	only := mkSBOMDir(t, map[string]string{"spdx_manifest_a build.json": "{}"})
	entries, err = os.ReadDir(filepath.Join(only, "usr", "share", "sbom"))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if name, ok := pickBaselineSBOMName(entries); ok {
		t.Fatalf("pick = %q, want none", name)
	}
}

func TestPickBaselineSBOMName_DeterministicAmongSpdxManifests(t *testing.T) {
	// If multiple spdx_manifest* files exist, the pick is the lexicographically
	// smallest so the choice is stable across runs.
	root := mkSBOMDir(t, map[string]string{
		"spdx_manifest_b.json": "{}",
		"spdx_manifest_a.json": "{}",
	})
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	name, ok := pickBaselineSBOMName(entries)
	if !ok || name != "spdx_manifest_a.json" {
		t.Fatalf("pick = (%q,%v), want spdx_manifest_a.json", name, ok)
	}
}

func TestBaselineExternalSBOMPath(t *testing.T) {
	cases := []struct {
		name string
		tmpl *config.ImageTemplate
		want string
	}{
		{"nil template", nil, ""},
		{"nil baseline", &config.ImageTemplate{}, ""},
		{"nil source", &config.ImageTemplate{Baseline: &config.Baseline{}}, ""},
		{"unset sbomPath", &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{Path: "/b.raw"}}}, ""},
		{"trimmed sbomPath", &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{SBOMPath: "  /base.spdx.json  "}}}, "/base.spdx.json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := baselineExternalSBOMPath(c.tmpl); got != c.want {
				t.Errorf("baselineExternalSBOMPath = %q, want %q", got, c.want)
			}
		})
	}
}

func TestReadExternalBaseSBOM(t *testing.T) {
	dir := t.TempDir()

	present := filepath.Join(dir, "base.json")
	if err := os.WriteFile(present, []byte(`{"packages":[]}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("write empty: %v", err)
	}

	if data, ok := readExternalBaseSBOM(present); !ok || string(data) != `{"packages":[]}` {
		t.Errorf("present: got (%q,%v), want the file contents and true", data, ok)
	}
	if _, ok := readExternalBaseSBOM(empty); ok {
		t.Error("empty file must report ok=false")
	}
	if _, ok := readExternalBaseSBOM(filepath.Join(dir, "missing.json")); ok {
		t.Error("absent file must report ok=false")
	}
}

// spdxNames parses an SPDX document's bytes and returns the package names it lists.
func spdxNames(t *testing.T, data []byte) []string {
	t.Helper()
	var doc struct {
		Packages []struct {
			Name string `json:"name"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse spdx: %v", err)
	}
	names := make([]string, 0, len(doc.Packages))
	for _, p := range doc.Packages {
		names = append(names, p.Name)
	}
	return names
}

// TestResolveOverlayBaseSBOM_ExternalWins verifies that when baseline.source.sbomPath
// is set and readable, its bytes are chosen as the merge base — while the output
// name still tracks the inherited SBOM so the merged doc replaces it in place.
func TestResolveOverlayBaseSBOM_ExternalWins(t *testing.T) {
	const inheritedName = "spdx_manifest_base.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"bash"}]}`})

	extPath := filepath.Join(t.TempDir(), "external.spdx.json")
	if err := os.WriteFile(extPath, []byte(`{"packages":[{"name":"libc6"}]}`), 0o644); err != nil {
		t.Fatalf("write external: %v", err)
	}
	tmpl := &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{SBOMPath: extPath}}}

	base := resolveOverlayBaseSBOM(tmpl, root)
	if !base.found {
		t.Fatal("expected a base SBOM to be found")
	}
	if !base.fromExternal {
		t.Error("expected the external SBOM to win")
	}
	if base.name != inheritedName {
		t.Errorf("output name = %q, want inherited name %q (replace in place)", base.name, inheritedName)
	}
	if got := spdxNames(t, base.data); len(got) != 1 || got[0] != "libc6" {
		t.Errorf("base SBOM = %v, want the external one [libc6]", got)
	}
	// The inherited bytes are retained as a fallback even when the external base won.
	if got := spdxNames(t, base.inheritedData); len(got) != 1 || got[0] != "bash" {
		t.Errorf("inherited fallback = %v, want [bash]", got)
	}
}

// TestResolveOverlayBaseSBOM_FallsBackToInheritedWhenExternalMissing verifies that a
// set-but-unreadable external path does not error and falls back to the inherited SBOM.
func TestResolveOverlayBaseSBOM_FallsBackToInheritedWhenExternalMissing(t *testing.T) {
	const inheritedName = "spdx_manifest_base.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"bash"}]}`})

	tmpl := &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{SBOMPath: filepath.Join(t.TempDir(), "missing.json")}}}

	base := resolveOverlayBaseSBOM(tmpl, root)
	if !base.found {
		t.Fatal("expected fallback to the inherited SBOM")
	}
	if base.fromExternal {
		t.Error("an unreadable external path must not be treated as the external base")
	}
	if base.name != inheritedName {
		t.Errorf("output name = %q, want %q", base.name, inheritedName)
	}
	if got := spdxNames(t, base.data); len(got) != 1 || got[0] != "bash" {
		t.Errorf("base SBOM = %v, want the inherited one [bash]", got)
	}
}

// TestResolveOverlayBaseSBOM_NoBaseAvailable verifies that with no external field and
// no inherited SBOM, found is false and the default filename is returned (delta-only).
func TestResolveOverlayBaseSBOM_NoBaseAvailable(t *testing.T) {
	root := t.TempDir() // no usr/share/sbom
	tmpl := &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{Path: "/b.raw"}}}

	base := resolveOverlayBaseSBOM(tmpl, root)
	if base.found {
		t.Error("expected no base SBOM available")
	}
	if base.name != manifest.DefaultSPDXFile {
		t.Errorf("output name = %q, want default %q", base.name, manifest.DefaultSPDXFile)
	}
}

// TestResolveOverlayBaseSBOM_BackwardCompatibleWhenFieldAbsent confirms that omitting
// the new field keeps the exact prior behavior: the inherited SBOM is used as-is.
func TestResolveOverlayBaseSBOM_BackwardCompatibleWhenFieldAbsent(t *testing.T) {
	const inheritedName = "spdx_manifest_base.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"bash"}]}`})

	tmpl := &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{Path: "/b.raw"}}}

	base := resolveOverlayBaseSBOM(tmpl, root)
	if !base.found || base.name != inheritedName {
		t.Fatalf("resolve = (%q,%v), want inherited %q,true", base.name, base.found, inheritedName)
	}
	if base.fromExternal {
		t.Error("no external field set, so fromExternal must be false")
	}
	if got := spdxNames(t, base.data); len(got) != 1 || got[0] != "bash" {
		t.Errorf("base SBOM = %v, want [bash]", got)
	}
}

// withOverlaySBOMTempDir points config.TempDir() at a per-test sandbox (so staged
// SBOMs land somewhere writable) and restores the global config and the mutable
// manifest.DefaultSPDXFile afterward.
func withOverlaySBOMTempDir(t *testing.T) {
	t.Helper()
	prev := config.Global()
	prevDefault := manifest.DefaultSPDXFile
	cfg := *prev
	cfg.TempDir = filepath.Join(t.TempDir(), "tmp")
	config.SetGlobal(&cfg)
	t.Cleanup(func() {
		config.SetGlobal(prev)
		manifest.DefaultSPDXFile = prevDefault
	})
}

// TestStageOverlaySBOMArtifacts_WritesDeltaAndCompleteWithBase verifies that with a
// base SBOM available, BOTH the delta (contributed only) and complete (base+delta)
// SBOM documents are staged, with the expected contents, and DefaultSPDXFile is set
// to the complete SBOM's name for the in-image embed.
func TestStageOverlaySBOMArtifacts_WritesDeltaAndCompleteWithBase(t *testing.T) {
	withOverlaySBOMTempDir(t)

	const inheritedName = "spdx_manifest_base.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"libc6","versionInfo":"2.39"}]}`})

	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	arts, err := stageOverlaySBOMArtifacts(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatalf("stageOverlaySBOMArtifacts: %v", err)
	}

	// Delta = only the contributed package.
	deltaData, err := os.ReadFile(arts.deltaPath)
	if err != nil {
		t.Fatalf("read delta: %v", err)
	}
	if got := spdxNames(t, deltaData); len(got) != 1 || got[0] != "tree" {
		t.Errorf("delta SBOM names = %v, want just [tree]", got)
	}

	// Complete = base (libc6) + delta (tree).
	completeData, err := os.ReadFile(arts.completePath)
	if err != nil {
		t.Fatalf("read complete: %v", err)
	}
	got := spdxNames(t, completeData)
	if !contains(got, "libc6") || !contains(got, "tree") {
		t.Errorf("complete SBOM names = %v, want both libc6 (base) and tree (delta)", got)
	}
	// A real base+delta union: the complete sidecar must be emitted (not skipped).
	if arts.completeIsDeltaOnly {
		t.Error("completeIsDeltaOnly must be false when a base SBOM was merged")
	}

	// The complete SBOM replaces the inherited file in place: it is embedded under that name.
	if arts.embedName != inheritedName {
		t.Errorf("embedName = %q, want %q", arts.embedName, inheritedName)
	}
}

// TestStageOverlaySBOMArtifacts_DeltaOnlyWhenNoBase verifies that with no base SBOM
// both files are still staged (the complete SBOM degrades to the delta content and
// the build does not fail), and that completeIsDeltaOnly is set so the caller skips
// the redundant build-dir complete sidecar.
func TestStageOverlaySBOMArtifacts_DeltaOnlyWhenNoBase(t *testing.T) {
	withOverlaySBOMTempDir(t)

	root := t.TempDir() // no usr/share/sbom -> no inherited base
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Type: "deb"}}}

	arts, err := stageOverlaySBOMArtifacts(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatalf("stageOverlaySBOMArtifacts: %v", err)
	}

	for _, p := range []string{arts.deltaPath, arts.completePath} {
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatalf("read %s: %v", p, rerr)
		}
		if got := spdxNames(t, data); len(got) != 1 || got[0] != "tree" {
			t.Errorf("%s names = %v, want just [tree]", filepath.Base(p), got)
		}
	}
	// With no base, the complete SBOM degraded to delta-only: the flag must be set so
	// the emit step skips the redundant complete sidecar.
	if !arts.completeIsDeltaOnly {
		t.Error("completeIsDeltaOnly must be true when no base SBOM is available")
	}
	// With no base, the complete SBOM uses the default name.
	if arts.embedName != manifest.DefaultSPDXFile {
		t.Errorf("embedName = %q, want the default %q", arts.embedName, manifest.DefaultSPDXFile)
	}
}

// TestEmitOverlayArtifact_SkipsCompleteSidecarWhenDeltaOnly verifies the emit step
// writes the delta sidecar but NOT the complete sidecar when the complete SBOM
// degraded to delta-only (no base SBOM), and still writes both when a real
// base+delta complete SBOM exists.
func TestEmitOverlayArtifact_SkipsCompleteSidecarWhenDeltaOnly(t *testing.T) {
	tests := []struct {
		name         string
		deltaOnly    bool
		wantComplete bool
	}{
		{"delta-only skips complete sidecar", true, false},
		{"real complete emits both", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Point WorkDir + TempDir at a per-test sandbox so the emit build dir and
			// staged files live somewhere writable.
			prev := config.Global()
			cfg := *prev
			sandbox := t.TempDir()
			cfg.WorkDir = filepath.Join(sandbox, "work")
			cfg.TempDir = filepath.Join(sandbox, "tmp")
			config.SetGlobal(&cfg)
			t.Cleanup(func() { config.SetGlobal(prev) })

			// Stage delta + complete SBOM files and a fake baseline copy to emit.
			staged := filepath.Join(sandbox, "staged")
			if err := os.MkdirAll(staged, 0o755); err != nil {
				t.Fatalf("mkdir staged: %v", err)
			}
			deltaPath := filepath.Join(staged, "delta.json")
			completePath := filepath.Join(staged, "complete.json")
			for _, p := range []string{deltaPath, completePath} {
				if err := os.WriteFile(p, []byte(`{"packages":[]}`), 0o644); err != nil {
					t.Fatalf("write %s: %v", p, err)
				}
			}
			copyPath := filepath.Join(sandbox, "baseline.raw")
			if err := os.WriteFile(copyPath, []byte("img"), 0o644); err != nil {
				t.Fatalf("write copy: %v", err)
			}

			tmpl := &config.ImageTemplate{
				Image:        config.ImageInfo{Name: "img", Version: "1.0"},
				Target:       config.TargetInfo{OS: "debian", Dist: "debian13", Arch: "x86_64"},
				SystemConfig: config.SystemConfig{Name: "overlay"},
			}
			sbom := &overlaySBOMArtifacts{deltaPath: deltaPath, completePath: completePath, completeIsDeltaOnly: tt.deltaOnly}

			artifact, err := emitOverlayArtifact(tmpl, copyPath, "1.0", sbom)
			if err != nil {
				t.Fatalf("emitOverlayArtifact: %v", err)
			}
			buildDir := filepath.Dir(artifact)

			// The delta sidecar is always emitted.
			if _, err := os.Stat(filepath.Join(buildDir, "img-1.0"+overlayDeltaSBOMSuffix)); err != nil {
				t.Errorf("delta sidecar must always be emitted: %v", err)
			}
			// The complete sidecar is emitted only when it is a real base+delta union.
			_, statErr := os.Stat(filepath.Join(buildDir, "img-1.0"+overlayCompleteSBOMSuffix))
			if tt.wantComplete && statErr != nil {
				t.Errorf("complete sidecar must be emitted for a real base+delta union: %v", statErr)
			}
			if !tt.wantComplete && !os.IsNotExist(statErr) {
				t.Errorf("complete sidecar must be skipped when delta-only (stat err = %v)", statErr)
			}
		})
	}
}

// sandboxDirs points WorkDir + TempDir at a per-test sandbox so the emit build dir
// and staged files live somewhere writable, restoring the global config after.
func sandboxDirs(t *testing.T) string {
	t.Helper()
	prev := config.Global()
	cfg := *prev
	sandbox := t.TempDir()
	cfg.WorkDir = filepath.Join(sandbox, "work")
	cfg.TempDir = filepath.Join(sandbox, "tmp")
	config.SetGlobal(&cfg)
	t.Cleanup(func() { config.SetGlobal(prev) })
	return sandbox
}

func overlayTestTemplate() *config.ImageTemplate {
	return &config.ImageTemplate{
		Image:        config.ImageInfo{Name: "img", Version: "1.0"},
		Target:       config.TargetInfo{OS: "debian", Dist: "debian13", Arch: "x86_64"},
		SystemConfig: config.SystemConfig{Name: "overlay"},
	}
}

// TestEmitOverlayArtifact_DeltaSidecarFailureIsFatal asserts that a failure to
// write the delta SBOM sidecar (a GUARANTEED artifact) fails the emit AND removes
// the just-moved image, so a "successful" build never silently omits the delta or
// leaves a partial image in the output directory.
func TestEmitOverlayArtifact_DeltaSidecarFailureIsFatal(t *testing.T) {
	sandbox := sandboxDirs(t)

	// Complete SBOM is staged, but the delta source does NOT exist, so reading it to
	// emit the delta sidecar fails.
	staged := filepath.Join(sandbox, "staged")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatalf("mkdir staged: %v", err)
	}
	completePath := filepath.Join(staged, "complete.json")
	if err := os.WriteFile(completePath, []byte(`{"packages":[]}`), 0o644); err != nil {
		t.Fatalf("write complete: %v", err)
	}
	missingDelta := filepath.Join(staged, "does-not-exist-delta.json")

	copyPath := filepath.Join(sandbox, "baseline.raw")
	if err := os.WriteFile(copyPath, []byte("img"), 0o644); err != nil {
		t.Fatalf("write copy: %v", err)
	}

	sbom := &overlaySBOMArtifacts{deltaPath: missingDelta, completePath: completePath}
	artifact, err := emitOverlayArtifact(overlayTestTemplate(), copyPath, "1.0", sbom)
	if err == nil {
		t.Fatalf("a delta sidecar write failure must fail the emit, got artifact=%q nil err", artifact)
	}
	if !strings.Contains(err.Error(), "delta SBOM") {
		t.Errorf("error should name the delta SBOM sidecar, got %v", err)
	}
	// The moved image must not be left behind in the output build dir.
	buildDir, derr := overlayImageBuildDir(overlayTestTemplate())
	if derr != nil {
		t.Fatalf("overlayImageBuildDir: %v", derr)
	}
	if _, statErr := os.Stat(filepath.Join(buildDir, "img-1.0.raw")); statErr == nil {
		t.Error("the emitted image must be removed when the delta sidecar fails, but it is still present")
	}
}

// TestEmitOverlayArtifact_CompleteSidecarFailureIsFatal asserts that when a base
// SBOM is available (completeIsDeltaOnly=false) a failure to write the documented
// complete sidecar fails the emit AND rolls back the image and delta sidecar, so a
// "successful" build never omits a promised artifact or leaves a partial output.
func TestEmitOverlayArtifact_CompleteSidecarFailureIsFatal(t *testing.T) {
	sandbox := sandboxDirs(t)

	staged := filepath.Join(sandbox, "staged")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatalf("mkdir staged: %v", err)
	}
	deltaPath := filepath.Join(staged, "delta.json")
	if err := os.WriteFile(deltaPath, []byte(`{"packages":[]}`), 0o644); err != nil {
		t.Fatalf("write delta: %v", err)
	}
	// The complete source is absent, so its sidecar write fails. Because a base SBOM
	// was available (completeIsDeltaOnly stays false), this is fatal.
	missingComplete := filepath.Join(staged, "does-not-exist-complete.json")

	copyPath := filepath.Join(sandbox, "baseline.raw")
	if err := os.WriteFile(copyPath, []byte("img"), 0o644); err != nil {
		t.Fatalf("write copy: %v", err)
	}

	sbom := &overlaySBOMArtifacts{deltaPath: deltaPath, completePath: missingComplete}
	artifact, err := emitOverlayArtifact(overlayTestTemplate(), copyPath, "1.0", sbom)
	if err == nil {
		t.Fatalf("a complete sidecar write failure must fail the emit, got artifact=%q nil err", artifact)
	}
	if !strings.Contains(err.Error(), "complete SBOM") {
		t.Errorf("error should name the complete SBOM sidecar, got %v", err)
	}
	// The image and the delta sidecar must both be rolled back.
	buildDir, derr := overlayImageBuildDir(overlayTestTemplate())
	if derr != nil {
		t.Fatalf("overlayImageBuildDir: %v", derr)
	}
	if _, statErr := os.Stat(filepath.Join(buildDir, "img-1.0.raw")); statErr == nil {
		t.Error("the emitted image must be rolled back when the complete sidecar fails")
	}
	if _, statErr := os.Stat(filepath.Join(buildDir, "img-1.0"+overlayDeltaSBOMSuffix)); statErr == nil {
		t.Error("the delta sidecar must be rolled back when the complete sidecar fails")
	}
}

// TestEmitOverlayArtifact_RemovesStaleCompleteSidecarWhenDeltaOnly asserts that a
// rebuild of the same name/version with NO base SBOM (completeIsDeltaOnly=true)
// removes a stale complete sidecar left by an earlier build, so the output never
// retains a full-inventory document describing the previous image.
func TestEmitOverlayArtifact_RemovesStaleCompleteSidecarWhenDeltaOnly(t *testing.T) {
	sandbox := sandboxDirs(t)

	staged := filepath.Join(sandbox, "staged")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatalf("mkdir staged: %v", err)
	}
	deltaPath := filepath.Join(staged, "delta.json")
	completePath := filepath.Join(staged, "complete.json")
	for _, p := range []string{deltaPath, completePath} {
		if err := os.WriteFile(p, []byte(`{"packages":[]}`), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	copyPath := filepath.Join(sandbox, "baseline.raw")
	if err := os.WriteFile(copyPath, []byte("img"), 0o644); err != nil {
		t.Fatalf("write copy: %v", err)
	}

	// Pre-seed a stale complete sidecar in the build dir, as a prior base-backed build would.
	buildDir, derr := overlayImageBuildDir(overlayTestTemplate())
	if derr != nil {
		t.Fatalf("overlayImageBuildDir: %v", derr)
	}
	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		t.Fatalf("mkdir buildDir: %v", err)
	}
	staleComplete := filepath.Join(buildDir, "img-1.0"+overlayCompleteSBOMSuffix)
	if err := os.WriteFile(staleComplete, []byte(`{"packages":[{"name":"old"}]}`), 0o644); err != nil {
		t.Fatalf("seed stale complete: %v", err)
	}

	sbom := &overlaySBOMArtifacts{deltaPath: deltaPath, completePath: completePath, completeIsDeltaOnly: true}
	if _, err := emitOverlayArtifact(overlayTestTemplate(), copyPath, "1.0", sbom); err != nil {
		t.Fatalf("emitOverlayArtifact: %v", err)
	}
	if _, statErr := os.Stat(staleComplete); !os.IsNotExist(statErr) {
		t.Errorf("the stale complete sidecar must be removed on a delta-only rebuild, stat err = %v", statErr)
	}
}

// TestAssertNoSymlinkInChrootPath verifies the SBOM-embed symlink guard: a
// destination whose ancestor or final component is a symlink inside the (untrusted)
// baseline mount is rejected, while a plain-directory chain and a not-yet-existing
// tail are accepted.
func TestAssertNoSymlinkInChrootPath(t *testing.T) {
	root := t.TempDir()
	rel := "usr/share/sbom/spdx_manifest.json"

	// 1. Fully absent chain: nothing to traverse -> OK (cp -p / mkdir -p will create it).
	if err := assertNoSymlinkInChrootPath(root, rel); err != nil {
		t.Errorf("absent destination chain must be allowed, got %v", err)
	}

	// 2. Real directory chain with the file present and not a symlink -> OK.
	realDir := filepath.Join(root, "usr", "share", "sbom")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "spdx_manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := assertNoSymlinkInChrootPath(root, rel); err != nil {
		t.Errorf("plain directory+file chain must be allowed, got %v", err)
	}

	// 3. A symlinked ANCESTOR (usr/share -> /etc) must be rejected before traversal.
	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root2, "usr"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("/etc", filepath.Join(root2, "usr", "share")); err != nil {
		t.Fatalf("symlink ancestor: %v", err)
	}
	if err := assertNoSymlinkInChrootPath(root2, rel); err == nil {
		t.Error("a symlinked ancestor directory must be rejected")
	}

	// 4. A symlinked TARGET file (pointing at a host path) must be rejected.
	root3 := t.TempDir()
	dir3 := filepath.Join(root3, "usr", "share", "sbom")
	if err := os.MkdirAll(dir3, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir3, "spdx_manifest.json")); err != nil {
		t.Fatalf("symlink target: %v", err)
	}
	if err := assertNoSymlinkInChrootPath(root3, rel); err == nil {
		t.Error("a symlinked target file must be rejected")
	}
}

func TestReadBaselineSBOM_IgnoresANamedPipe(t *testing.T) {
	root := mkSBOMDir(t, nil)
	sbomDir := filepath.Join(root, "usr", "share", "sbom")
	if err := syscall.Mkfifo(filepath.Join(sbomDir, "spdx_manifest_a.json"), 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	// Each read has a time limit: a regression that opens the pipe would block for ever.
	read := func() (string, bool) {
		t.Helper()
		type result struct {
			name string
			ok   bool
		}
		done := make(chan result, 1)
		go func() {
			name, _, ok := readBaselineSBOM(root)
			done <- result{name, ok}
		}()
		select {
		case r := <-done:
			return r.name, r.ok
		case <-time.After(5 * time.Second):
			t.Fatalf("reading the baseline SBOM blocked on a named pipe")
			return "", false
		}
	}
	// No name either: a name that is kept would send the embed step to the pipe.
	if name, ok := read(); ok || name != "" {
		t.Fatalf("a named pipe was taken as the baseline SBOM: %q, %v", name, ok)
	}
	// A regular file next to the pipe is still found, and so when a link that sorts first
	// points at it: the link resolves, so only skipping it can pass.
	regular := filepath.Join(sbomDir, "spdx_manifest_b.json")
	if err := os.WriteFile(regular, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(regular, filepath.Join(sbomDir, "spdx_manifest_0.json")); err != nil {
		t.Fatal(err)
	}
	if name, ok := read(); !ok || name != "spdx_manifest_b.json" {
		t.Errorf("readBaselineSBOM = %q, %v; want the regular file", name, ok)
	}
}

func TestAssertRegularOrAbsent(t *testing.T) {
	root := t.TempDir()
	if err := assertRegularOrAbsent(root, "usr/share/sbom/new.json"); err != nil {
		t.Errorf("an absent destination was refused: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "usr", "share", "sbom"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr", "share", "sbom", "file.json"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := assertRegularOrAbsent(root, "usr/share/sbom/file.json"); err != nil {
		t.Errorf("a regular file was refused: %v", err)
	}
	// A lookup that fails for another reason than a missing name is not "absent".
	if err := assertRegularOrAbsent(root, "usr/share/sbom/file.json/x"); err == nil {
		t.Error("a lookup error was taken for an absent destination")
	}
	// A hard link is refused: the copy would change the file at its other paths too.
	if err := os.Link(filepath.Join(root, "usr", "share", "sbom", "file.json"), filepath.Join(root, "other.json")); err != nil {
		t.Fatal(err)
	}
	if err := assertRegularOrAbsent(root, "usr/share/sbom/file.json"); err == nil {
		t.Error("a file with another hard link was accepted as the destination")
	}
	if err := syscall.Mkfifo(filepath.Join(root, "usr", "share", "sbom", "pipe.json"), 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	if err := assertRegularOrAbsent(root, "usr/share/sbom/pipe.json"); err == nil {
		t.Error("a named pipe was accepted as the destination")
	}
}

// The embed stops when the baseline has a directory where the SBOM would be written; the
// shell mock refuses every command, so a missing check fails the test and runs no sudo.
func TestGenerateOverlaySBOM_RefusesANonRegularEmbedDestination(t *testing.T) {
	withOverlaySBOMTempDir(t)
	origExecutor := shell.Default
	t.Cleanup(func() { shell.Default = origExecutor })
	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `.*`, Error: errors.New("mock: no command may run")},
	})

	root := mkSBOMDir(t, nil)
	tmpl := &config.ImageTemplate{}
	dst := filepath.Join(root, "usr", "share", "sbom", resolveOverlayBaseSBOM(tmpl, root).name)
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	_, err := generateOverlaySBOM(tmpl, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("generateOverlaySBOM = %v, want the destination to be refused as not a regular file", err)
	}
	// The refused build leaves no staging directory behind.
	left, lerr := os.ReadDir(config.TempDir())
	if lerr != nil {
		t.Fatal(lerr)
	}
	for _, e := range left {
		if strings.HasPrefix(e.Name(), "overlay-sbom-") {
			t.Errorf("staging directory left after a refused embed: %s", e.Name())
		}
	}
}

// The destination named after a nondefault inherited manifest is checked, not only the default
// name: a second hard link to that file stops the build before anything is copied.
func TestGenerateOverlaySBOM_RefusesAHardLinkedNondefaultInheritedManifest(t *testing.T) {
	withOverlaySBOMTempDir(t)
	origExecutor := shell.Default
	t.Cleanup(func() { shell.Default = origExecutor })
	shell.Default = shell.NewMockExecutor([]shell.MockCommand{
		{Pattern: `.*`, Error: errors.New("mock: no command may run")},
	})

	const name = "spdx_manifest_custom_name.json"
	root := mkSBOMDir(t, map[string]string{name: `{"packages":[{"name":"bash"}]}`})
	dir := filepath.Join(root, "usr", "share", "sbom")
	if err := os.Link(filepath.Join(dir, name), filepath.Join(root, "other-path.json")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	_, err := generateOverlaySBOM(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Fatalf("generateOverlaySBOM = %v, want the hard-linked destination refused", err)
	}
}

// The staged files are written into a directory of the build, under names of our own: a
// named pipe or a file another build left in the shared temp directory under the baseline's
// name is neither written to nor waited for, and two stagings do not share a file.
func TestStageOverlaySBOMArtifacts_StagesInAPrivateDirectory(t *testing.T) {
	withOverlaySBOMTempDir(t)
	// The longest name a file system takes: the staged names do not derive from it.
	name := "spdx_manifest_" + strings.Repeat("x", 255-len("spdx_manifest_")-len(".json")) + ".json"
	root := mkSBOMDir(t, map[string]string{name: `{"packages":[{"name":"bash"}]}`})
	if err := os.MkdirAll(config.TempDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(config.TempDir(), name)
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	other := filepath.Join(config.TempDir(), "another-build.json")
	if err := os.WriteFile(other, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	stage := func() *overlaySBOMArtifacts {
		t.Helper()
		type result struct {
			arts *overlaySBOMArtifacts
			err  error
		}
		done := make(chan result, 1)
		go func() {
			arts, err := stageOverlaySBOMArtifacts(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
			done <- result{arts, err}
		}()
		select {
		case r := <-done:
			if r.err != nil {
				t.Fatal(r.err)
			}
			return r.arts
		case <-time.After(5 * time.Second):
			t.Fatal("staging blocked on the named pipe in the temp directory")
			return nil
		}
	}
	first, second := stage(), stage()
	t.Cleanup(first.release)
	t.Cleanup(second.release)

	if first.stageDir == second.stageDir || first.completePath == second.completePath {
		t.Errorf("two stagings share %s", first.stageDir)
	}
	if first.embedName != name {
		t.Errorf("embedName = %q, want the inherited %q", first.embedName, name)
	}
	if filepath.Base(first.deltaPath) != overlayStagedDeltaName || filepath.Base(first.completePath) != overlayStagedCompleteName {
		t.Errorf("staged as %q and %q, want the fixed names %q and %q", filepath.Base(first.deltaPath), filepath.Base(first.completePath), overlayStagedDeltaName, overlayStagedCompleteName)
	}
	if fi, err := os.Stat(first.stageDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("staging directory: %v, %v; want mode 700", fi, err)
	}
	for _, p := range []string{first.deltaPath, first.completePath} {
		if filepath.Dir(p) != first.stageDir {
			t.Errorf("%s is outside the staging directory %s", p, first.stageDir)
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("staged file is missing: %v", err)
		}
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "not ours" {
		t.Errorf("a file of the shared temp directory was changed: %q, %v", data, err)
	}
	if fi, err := os.Lstat(pipe); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("the named pipe in the temp directory was replaced: %v, %v", fi, err)
	}

	dir := first.stageDir
	first.release()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the staging directory is still there after release: %v", err)
	}
	first.release() // twice is fine
	(*overlaySBOMArtifacts)(nil).release()
}

// copyRecorder answers every command with success and keeps the command lines.
type copyRecorder struct {
	shell.Executor // unused methods panic if ever called
	cmds           []string
}

func (c *copyRecorder) ExecCmd(cmd string, _ bool, _ string, _ []string) (string, error) {
	c.cmds = append(c.cmds, cmd)
	return "", nil
}

// The complete document (baseline and overlay packages) is what is copied into the image, from
// the private staging directory and to the exact path of a nondefault inherited manifest; the
// delta is not, and the shared default SBOM name is left alone.
func TestGenerateOverlaySBOM_EmbedsTheCompleteDocumentUnderTheInheritedName(t *testing.T) {
	withOverlaySBOMTempDir(t)
	rec := &copyRecorder{}
	stubShell(t, rec)

	const inheritedName = "spdx_manifest_custom_name.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"libc6","versionInfo":"2.39"}]}`})
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	defaultName := manifest.DefaultSPDXFile
	arts, err := generateOverlaySBOM(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(arts.release)
	if manifest.DefaultSPDXFile != defaultName {
		t.Errorf("the shared default SBOM name was changed to %q", manifest.DefaultSPDXFile)
	}
	if arts.completeIsDeltaOnly {
		t.Error("the complete SBOM is marked as the delta only")
	}
	data, err := os.ReadFile(arts.completePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(spdxNames(t, data), ","); !strings.Contains(got, "libc6") || !strings.Contains(got, "tree") {
		t.Errorf("the staged complete SBOM holds %s, want the baseline's and the overlay's packages", got)
	}
	dst := filepath.Join(root, "usr", "share", "sbom", inheritedName)
	copies := 0
	for _, c := range rec.cmds {
		if !strings.HasPrefix(c, "cp ") {
			continue
		}
		copies++
		if !strings.Contains(c, shell.QuoteArg(arts.completePath)) || !strings.HasSuffix(c, " "+shell.QuoteArg(dst)) {
			t.Errorf("copy %q, want the staged complete document copied to %s", c, dst)
		}
		if strings.Contains(c, shell.QuoteArg(arts.deltaPath)) {
			t.Errorf("the delta was copied into the image: %q", c)
		}
	}
	if copies != 1 {
		t.Errorf("%d copies among %q, want exactly one", copies, rec.cmds)
	}
}

// A link where the staging directory is to be made is refused, not followed.
func TestStageOverlaySBOMArtifacts_RefusesALinkedStagingParent(t *testing.T) {
	withOverlaySBOMTempDir(t)
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "linked-temp")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	root := mkSBOMDir(t, nil)
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	// A trailing slash must not hide the link.
	for _, parent := range []string{link, link + "/"} {
		_, err := stageOverlaySBOMArtifacts(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, parent)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("stageOverlaySBOMArtifacts(%q) = %v, want the linked parent refused", parent, err)
		}
		entries, rerr := os.ReadDir(target)
		if rerr != nil {
			t.Fatalf("read the link's target: %v", rerr)
		}
		if len(entries) != 0 {
			t.Errorf("files were made through the link %q: %v", parent, entries)
		}
	}
}

// With no inherited and no external SBOM, the delta-only inventory is still copied into the
// image, under the default name, so that the image has a manifest.
func TestGenerateOverlaySBOM_EmbedsTheDeltaOnlyInventoryWhenThereIsNoBase(t *testing.T) {
	withOverlaySBOMTempDir(t)
	rec := &copyRecorder{}
	stubShell(t, rec)

	root := t.TempDir() // no usr/share/sbom
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	arts, err := generateOverlaySBOM(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(arts.release)
	if !arts.completeIsDeltaOnly {
		t.Error("completeIsDeltaOnly must be true when there is no base SBOM")
	}
	if arts.embedName != manifest.DefaultSPDXFile {
		t.Errorf("embedName = %q, want the default %q", arts.embedName, manifest.DefaultSPDXFile)
	}
	data, err := os.ReadFile(arts.completePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := spdxNames(t, data); len(got) != 1 || got[0] != "tree" {
		t.Errorf("the staged inventory holds %v, want only the overlay's [tree]", got)
	}
	dst := filepath.Join(root, "usr", "share", "sbom", manifest.DefaultSPDXFile)
	copies := 0
	for _, c := range rec.cmds {
		if !strings.HasPrefix(c, "cp ") {
			continue
		}
		copies++
		if !strings.Contains(c, shell.QuoteArg(arts.completePath)) || !strings.HasSuffix(c, " "+shell.QuoteArg(dst)) {
			t.Errorf("copy %q, want the staged inventory copied to %s", c, dst)
		}
	}
	if copies != 1 {
		t.Errorf("%d copies among %q, want exactly one", copies, rec.cmds)
	}
}

// untypedEntry is a directory entry whose listing gave no file type, as some file systems do.
type untypedEntry struct{ os.DirEntry }

func (untypedEntry) Type() os.FileMode { return 0 }

// An entry with no type from the listing is judged by its real mode, so a pipe does not
// hide the regular file after it.
func TestPickBaselineSBOMName_JudgesAnUntypedEntryByItsMode(t *testing.T) {
	root := mkSBOMDir(t, map[string]string{"spdx_manifest_b.json": "{}"})
	dir := filepath.Join(root, "usr", "share", "sbom")
	if err := syscall.Mkfifo(filepath.Join(dir, "spdx_manifest_a.json"), 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		entries[i] = untypedEntry{entries[i]}
	}
	if name, ok := pickBaselineSBOMName(entries); !ok || name != "spdx_manifest_b.json" {
		t.Errorf("pickBaselineSBOMName = %q, %v; want the regular file", name, ok)
	}
}

// The read judges the open file, not the name it was listed under: a pipe or a link that is
// there when the file is opened is refused without blocking.
func TestReadRegularFileNoFollow(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "a.json")
	if err := os.WriteFile(regular, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := readRegularFileNoFollow(regular, 1<<20); err != nil || string(data) != "{}" {
		t.Errorf("regular file: %q, %v", data, err)
	}
	if _, err := readRegularFileNoFollow(regular, 1); err == nil {
		t.Error("a file over the limit was read")
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegularFileNoFollow(link, 1<<20); err == nil {
		t.Error("a link was read")
	}
	pipe := filepath.Join(dir, "pipe.json")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readRegularFileNoFollow(pipe, 1<<20)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a named pipe was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read blocked on a named pipe")
	}
}

// A manifest over the size limit is not read, but it keeps its name: the new inventory
// replaces it in place instead of being embedded beside it under the default name.
func TestResolveOverlayBaseSBOM_KeepsTheNameOfAnOversizedManifest(t *testing.T) {
	orig := maxBaselineSBOMFile
	maxBaselineSBOMFile = 8
	t.Cleanup(func() { maxBaselineSBOMFile = orig })
	const name = "spdx_manifest_custom_name.json"
	root := mkSBOMDir(t, map[string]string{name: `{"packages":[{"name":"libc6"}]}`})

	base := resolveOverlayBaseSBOM(&config.ImageTemplate{}, root)
	if base.found || base.data != nil {
		t.Errorf("an oversized manifest was used: found=%v, %d bytes", base.found, len(base.data))
	}
	if base.name != name {
		t.Errorf("name = %q, want %q so that the manifest is replaced in place", base.name, name)
	}
}

// With an oversized inherited SBOM and a valid external base, the complete SBOM is still
// written under the inherited name, holds the external and the overlay packages, and is not
// the delta only.
func TestStageOverlaySBOMArtifacts_OversizedInheritedWithExternalBase(t *testing.T) {
	withOverlaySBOMTempDir(t)
	orig := maxBaselineSBOMFile
	maxBaselineSBOMFile = 8
	t.Cleanup(func() { maxBaselineSBOMFile = orig })

	const inheritedName = "spdx_manifest_custom_name.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"bash"}]}`})
	extPath := filepath.Join(t.TempDir(), "external.spdx.json")
	if err := os.WriteFile(extPath, []byte(`{"packages":[{"name":"libc6","versionInfo":"2.39"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl := &config.ImageTemplate{Baseline: &config.Baseline{Source: &config.BaselineSource{SBOMPath: extPath}}}
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	arts, err := stageOverlaySBOMArtifacts(tmpl, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if arts.completeIsDeltaOnly {
		t.Error("the complete SBOM is marked as the delta only")
	}
	if arts.embedName != inheritedName {
		t.Errorf("complete SBOM name in the image = %q, want the inherited %q", arts.embedName, inheritedName)
	}
	data, err := os.ReadFile(arts.completePath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(spdxNames(t, data), ",")
	if !strings.Contains(got, "libc6") || !strings.Contains(got, "tree") || strings.Contains(got, "bash") {
		t.Errorf("complete SBOM packages = %s, want the external base and the overlay's, not the oversized one", got)
	}
}

// With an oversized inherited manifest and no external base, the embed replaces the manifest
// under its own name, and the document holds only the overlay's packages and is marked as the
// delta only, so it is not published as a complete inventory.
func TestGenerateOverlaySBOM_OversizedInheritedWithoutExternalBase(t *testing.T) {
	withOverlaySBOMTempDir(t)
	orig := maxBaselineSBOMFile
	maxBaselineSBOMFile = 8
	t.Cleanup(func() { maxBaselineSBOMFile = orig })
	rec := &copyRecorder{}
	stubShell(t, rec)

	const inheritedName = "spdx_manifest_custom_name.json"
	root := mkSBOMDir(t, map[string]string{inheritedName: `{"packages":[{"name":"bash"}]}`})
	plan := &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "tree", Version: "2.1.1", Arch: "amd64", Type: "deb"}}}

	defaultName := manifest.DefaultSPDXFile
	arts, err := generateOverlaySBOM(&config.ImageTemplate{}, &BaselineInfo{PackageType: "deb"}, root, plan, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(arts.release)
	if manifest.DefaultSPDXFile != defaultName {
		t.Errorf("the shared default SBOM name was changed to %q", manifest.DefaultSPDXFile)
	}
	if !arts.completeIsDeltaOnly {
		t.Error("completeIsDeltaOnly must be true: the oversized inventory was not merged")
	}
	if arts.embedName != inheritedName {
		t.Errorf("complete SBOM name in the image = %q, want the inherited %q", arts.embedName, inheritedName)
	}
	data, err := os.ReadFile(arts.completePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := spdxNames(t, data); len(got) != 1 || got[0] != "tree" {
		t.Errorf("complete SBOM packages = %v, want only the overlay's [tree]", got)
	}
	dst := filepath.Join(root, "usr", "share", "sbom", inheritedName)
	found := false
	for _, c := range rec.cmds {
		if strings.HasPrefix(c, "cp ") && strings.Contains(c, shell.QuoteArg(arts.completePath)) && strings.HasSuffix(c, " "+shell.QuoteArg(dst)) {
			found = true
		}
	}
	if !found {
		t.Errorf("no copy to %s among %q", dst, rec.cmds)
	}
}

// stallingReader returns (0, nil) once before every byte after the first four.
type stallingReader struct {
	data    string
	pos     int
	stalled bool
}

func (r *stallingReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	if r.pos >= 4 && !r.stalled {
		r.stalled = true
		return 0, nil
	}
	n := copy(p[:1], r.data[r.pos:])
	r.pos += n
	return n, nil
}

// A file that shrank or grew after its size was checked is refused as a size change, not
// returned as a short inventory.
func TestReadExactSize(t *testing.T) {
	got, err := readExactSize(strings.NewReader("abcd"), 4, "f")
	if err != nil || string(got) != "abcd" {
		t.Errorf("exact size: %q, %v", got, err)
	}
	if _, err := readExactSize(strings.NewReader("ab"), 4, "f"); !errors.Is(err, errBaselineFileSize) {
		t.Errorf("shrunk file: err = %v, want errBaselineFileSize", err)
	}
	if _, err := readExactSize(strings.NewReader(""), 4, "f"); !errors.Is(err, errBaselineFileSize) {
		t.Errorf("emptied file: err = %v, want errBaselineFileSize", err)
	}
	if _, err := readExactSize(strings.NewReader("abcde"), 4, "f"); !errors.Is(err, errBaselineFileSize) {
		t.Errorf("grown file: err = %v, want errBaselineFileSize", err)
	}
	// An I/O error after the expected bytes is returned, not taken as EOF.
	if got, err := readExactSize(io.MultiReader(strings.NewReader("abcd"), iotest.ErrReader(syscall.EIO)), 4, "f"); !errors.Is(err, syscall.EIO) || got != nil {
		t.Errorf("I/O error after the expected bytes: %q, %v; want no data and EIO", got, err)
	}
	// A reader may return (0, nil) before more data: the prefix is not taken as the whole file.
	if _, err := readExactSize(&stallingReader{data: "abcde"}, 4, "f"); !errors.Is(err, errBaselineFileSize) {
		t.Errorf("reader that stalls before the extra byte: err = %v, want errBaselineFileSize", err)
	}
	// A zero-size regular file reads as empty.
	if got, err := readExactSize(strings.NewReader(""), 0, "f"); err != nil || len(got) != 0 {
		t.Errorf("empty file: %q, %v", got, err)
	}
}

// A name with a control character is not taken as the SBOM, so it never reaches a log or an
// error; a regular file beside it is still found.
func TestPickBaselineSBOMName_SkipsANameWithAControlCharacter(t *testing.T) {
	root := mkSBOMDir(t, map[string]string{
		"spdx_manifest_a\n[fake log line].json": "{}",
		"spdx_manifest_b.json":                  "{}",
	})
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := pickBaselineSBOMName(entries); !ok || name != "spdx_manifest_b.json" {
		t.Errorf("pickBaselineSBOMName = %q, %v; want the name without the control character", name, ok)
	}
}

// Linux file names can be any bytes: one that is not valid UTF-8 is skipped as well.
func TestPickBaselineSBOMName_SkipsANameThatIsNotUTF8(t *testing.T) {
	root := mkSBOMDir(t, map[string]string{
		"spdx_manifest_a\xff.json": "{}",
		"spdx_manifest_b.json":     "{}",
	})
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := pickBaselineSBOMName(entries); !ok || name != "spdx_manifest_b.json" {
		t.Errorf("pickBaselineSBOMName = %q, %v; want the valid name", name, ok)
	}
}

// countingEntry counts the metadata lookups made on a directory entry.
type countingEntry struct {
	os.DirEntry
	n *int
}

func (c countingEntry) Info() (os.FileInfo, error) {
	*c.n++
	return c.DirEntry.Info()
}

// Once the best candidate is a regular spdx_manifest file, entries that cannot beat it are not
// looked up at all.
func TestPickBaselineSBOMName_DoesNotLookUpEntriesThatCannotWin(t *testing.T) {
	files := map[string]string{"spdx_manifest_a.json": "{}"}
	for i := 0; i < 50; i++ {
		files[fmt.Sprintf("other_%02d.json", i)] = "{}"
		files[fmt.Sprintf("spdx_manifest_z%02d.json", i)] = "{}"
	}
	root := mkSBOMDir(t, files)
	entries, err := os.ReadDir(filepath.Join(root, "usr", "share", "sbom"))
	if err != nil {
		t.Fatal(err)
	}
	lookups := 0
	for i := range entries {
		entries[i] = countingEntry{entries[i], &lookups}
	}
	if name, ok := pickBaselineSBOMName(entries); !ok || name != "spdx_manifest_a.json" {
		t.Fatalf("pickBaselineSBOMName = %q, %v", name, ok)
	}
	// "other_*" sorts first and is a fallback, which a preferred name replaces; after
	// spdx_manifest_a only a lookup of the first fallback and of that one file is needed.
	if lookups > 2 {
		t.Errorf("%d metadata lookups for 101 candidates, want at most 2", lookups)
	}
}
