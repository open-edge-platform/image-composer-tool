// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"gopkg.in/yaml.v3"
)

func TestValidateImageName(t *testing.T) {
	cases := []struct {
		name string
		want bool // true = valid
	}{
		{"", true}, // empty means "not overridden"
		{"my-custom-name", true},
		{"MyImage123", true},
		{"a", true},
		{"-leading-dash", false},
		{"trailing-dash-", false},
		{"has space", false},
		{"has/slash", false},
		{"../evil", false},
		{"has.dot", false},
		{strings.Repeat("a", 65), false}, // over maxImageNameLen
		{strings.Repeat("a", 64), true},  // exactly at the cap
		{"café", false},                  // non-ASCII rejected by the pattern
	}
	for i, c := range cases {
		t.Run(fmt.Sprintf("%d_%q", i, c.name), func(t *testing.T) {
			err := ValidateImageName(c.name)
			if c.want && err != nil {
				t.Errorf("ValidateImageName(%q) = %v, want valid", c.name, err)
			}
			if !c.want && err == nil {
				t.Errorf("ValidateImageName(%q) = nil, want an error", c.name)
			}
		})
	}
}

func TestBuildDeltaDeterministicAndValid(t *testing.T) {
	parentImage := config.ImageInfo{Name: "robotics-jazzy-ubuntu24", Version: "24.04"}
	parentTarget := config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}
	sel := Selection{ImageName: "my-custom-name"}

	data1, err := buildDelta("robotics.yml", parentImage, parentTarget, sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}
	data2, err := buildDelta("robotics.yml", parentImage, parentTarget, sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta (second call): %v", err)
	}
	if string(data1) != string(data2) {
		t.Fatalf("buildDelta is not deterministic:\n--- first ---\n%s\n--- second ---\n%s", data1, data2)
	}

	var d deltaTemplate
	if err := yaml.Unmarshal(data1, &d); err != nil {
		t.Fatalf("generated delta does not parse: %v", err)
	}
	if d.Extends != "robotics.yml" {
		t.Errorf("extends = %q, want robotics.yml", d.Extends)
	}
	if d.Image.Name != "my-custom-name" {
		t.Errorf("image.name = %q, want my-custom-name", d.Image.Name)
	}
	if d.Image.Version != "24.04" {
		t.Errorf("image.version = %q, want the parent's 24.04", d.Image.Version)
	}
	if d.Target != parentTarget {
		t.Errorf("target = %+v, want the parent's target verbatim %+v", d.Target, parentTarget)
	}
}

// Without an override, the delta's image.name falls back to the parent's own
// name rather than emitting an empty override — image.name is schema-required
// on every template, so this must never produce an unresolvable name.
func TestBuildDeltaNoOverrideKeepsParentName(t *testing.T) {
	parentImage := config.ImageInfo{Name: "robotics-jazzy-ubuntu24", Version: "24.04"}
	parentTarget := config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	data, err := buildDelta("robotics.yml", parentImage, parentTarget, Selection{}, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}
	var d deltaTemplate
	if err := yaml.Unmarshal(data, &d); err != nil {
		t.Fatalf("generated delta does not parse: %v", err)
	}
	if d.Image.Name != parentImage.Name {
		t.Errorf("image.name = %q, want parent's name %q", d.Image.Name, parentImage.Name)
	}
}

func TestWriteDeltaWritesIntoTemplatesDirAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	s := &Service{cfg: Config{TemplatesDir: dir}}

	path, cleanup, err := s.writeDelta([]byte("extends: x.yml\n"))
	if err != nil {
		t.Fatalf("writeDelta: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("delta written to %q, want directly under TemplatesDir %q", path, dir)
	}
	if !strings.HasPrefix(filepath.Base(path), ".ict-adv-") {
		t.Errorf("delta filename %q is not server-generated (missing .ict-adv- prefix)", filepath.Base(path))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("delta file not written: %v", err)
	}

	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove the delta file: err=%v", err)
	}
}

// --- Compose() with the imageName override, exercising the full path used by
// the Review step ---

func TestComposeWithImageNameOverride(t *testing.T) {
	s := newTestService(t)

	res, err := s.Compose(Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "my-custom-name",
	})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if res.Summary.ImageName != "my-custom-name" {
		t.Errorf("summary.ImageName = %q, want my-custom-name", res.Summary.ImageName)
	}
	if !strings.Contains(res.YAML, "my-custom-name") {
		t.Errorf("resolved YAML does not reflect the override:\n%s", res.YAML)
	}
	// The curated parent's own name must never appear as the resolved name —
	// i.e. the override actually took effect rather than being ignored.
	if strings.Contains(res.YAML, "name: test-image\n") {
		t.Errorf("resolved YAML still carries the parent's unoverridden name:\n%s", res.YAML)
	}

	assertNoLeakedDeltas(t, s.cfg.TemplatesDir)
}

func TestComposeInvalidImageNameOverride(t *testing.T) {
	s := newTestService(t)

	_, err := s.Compose(Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "-leading-dash",
	})
	code, _ := assertServiceError(t, err, http.StatusBadRequest)
	if code != "BAD_REQUEST" {
		t.Errorf("code = %q, want BAD_REQUEST", code)
	}

	assertNoLeakedDeltas(t, s.cfg.TemplatesDir)
}

// The load-bearing equivalence check from the design: with no override,
// Compose's YAML must be exactly what resolving the curated template directly
// (the same functions `resolve --full` uses) would produce.
func TestComposeNoOverrideMatchesDirectResolve(t *testing.T) {
	s := newTestService(t)

	res, err := s.Compose(Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
	})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}

	curatedPath := filepath.Join(s.cfg.TemplatesDir, "robotics.yml")
	merged, err := config.LoadAndMergeTemplate(curatedPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate: %v", err)
	}
	want, err := config.MarshalTemplateYAML(config.RedactSensitiveData(merged))
	if err != nil {
		t.Fatalf("MarshalTemplateYAML: %v", err)
	}

	if res.YAML != string(want) {
		t.Fatalf("compose YAML diverges from direct resolve --full equivalent:\n--- compose ---\n%s\n--- direct ---\n%s", res.YAML, want)
	}

	assertNoLeakedDeltas(t, s.cfg.TemplatesDir)
}

// --- resolveBuildTemplate with an override ---

func TestResolveBuildTemplateWithImageNameOverride(t *testing.T) {
	s := newTestService(t)
	wd := t.TempDir()

	path, name, _, _, err := s.resolveBuildTemplate(&BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "my-custom-name",
	}}, wd)
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}
	// Display name stays the curated parent's — history/build-details show what
	// the user chose, not the generated delta's server-side filename.
	if name != "robotics.yml" {
		t.Errorf("name = %q, want robotics.yml (display name unaffected by the override)", name)
	}
	// The build must run the generated delta, not the curated file directly.
	if filepath.Dir(path) != s.cfg.TemplatesDir || filepath.Base(path) == "robotics.yml" {
		t.Errorf("path = %q, want a generated delta under TemplatesDir", path)
	}
	defer os.Remove(path)

	merged, err := config.LoadAndMergeTemplate(path)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate(delta): %v", err)
	}
	if merged.Image.Name != "my-custom-name" {
		t.Errorf("merged image.name = %q, want my-custom-name", merged.Image.Name)
	}
}

func TestResolveBuildTemplateInvalidImageNameOverride(t *testing.T) {
	s := newTestService(t)
	wd := t.TempDir()

	_, _, _, _, err := s.resolveBuildTemplate(&BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "-leading-dash",
	}}, wd)
	if err == nil {
		t.Fatal("expected an error for an invalid image name override")
	}

	assertNoLeakedDeltas(t, s.cfg.TemplatesDir)
}

func TestResolveBuildTemplateKeepsDeltaUntilBuildFinishes(t *testing.T) {
	s := newTestService(t)
	wd := t.TempDir()
	request := &BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "custom-robotics-image",
	}}

	deltaPath, _, _, _, err := s.resolveBuildTemplate(request, wd)
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}
	if _, err := os.Stat(deltaPath); err != nil {
		t.Fatalf("generated delta missing after resolveBuildTemplate returned: %v", err)
	}

	build := &build{RootDir: t.TempDir(), DeltaPath: deltaPath}
	build.finish(StatusCancelled, nil, "cancel watchdog timed out")
	if _, err := os.Stat(deltaPath); err != nil {
		t.Fatalf("watchdog terminal transition removed delta before child exit: %v", err)
	}

	build.archiveAndCleanupDelta()
	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Fatalf("generated delta still exists after build cleanup: err=%v", err)
	}
}

func TestRunBuildFailedStartCleansDelta(t *testing.T) {
	s := newTestService(t)
	wd := t.TempDir()
	request := &BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "custom-robotics-image",
	}}
	deltaPath, _, _, _, err := s.resolveBuildTemplate(request, wd)
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}

	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatalf("creating work directory: %v", err)
	}
	build := &build{
		ID: "failed-start", RootDir: root, WorkDir: workDir, DeltaPath: deltaPath,
		status: StatusNotStarted, done: make(chan struct{}),
	}
	s.runBuild(build, filepath.Join(t.TempDir(), "missing-ict"), []string{"build"})

	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Fatalf("generated delta remains after failed cmd.Start: err=%v", err)
	}
}

// --- archiveAndCleanupDelta, exercised directly the way TestBuildArtifacts
// exercises finish() — no real exec.Command involved ---

func TestArchiveAndCleanupDeltaArchivesAndRemovesDelta(t *testing.T) {
	s := newTestService(t)
	curatedPath := filepath.Join(s.cfg.TemplatesDir, "robotics.yml")
	parent, err := config.LoadTemplate(curatedPath, false)
	if err != nil {
		t.Fatalf("LoadTemplate(parent): %v", err)
	}
	data, err := buildDelta("robotics.yml", parent.Image, parent.Target, Selection{ImageName: "my-custom-name"}, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}
	deltaPath, deltaCleanup, err := s.writeDelta(data)
	if err != nil {
		t.Fatalf("writeDelta: %v", err)
	}
	t.Cleanup(deltaCleanup) // no-op if archiveAndCleanupDelta already removed it

	root := t.TempDir()
	b := &build{ID: "b1", RootDir: root, DeltaPath: deltaPath, done: make(chan struct{})}
	b.archiveAndCleanupDelta()

	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Fatalf("delta file %q was not removed: err=%v", deltaPath, err)
	}
	archivePath := filepath.Join(root, "template.yml")
	archived, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("archived template not written: %v", err)
	}
	if !strings.Contains(string(archived), "my-custom-name") {
		t.Errorf("archived template does not reflect the override:\n%s", archived)
	}
	if b.TemplatePath != archivePath {
		t.Errorf("TemplatePath = %q, want repointed to the archived copy %q", b.TemplatePath, archivePath)
	}
}

// blockingFakeICT reports that it is running, then holds the build open until
// the test releases it — so assertions about a build that is still composing
// run against that actual state. Verbs are %[1]s (ready) and %[2]s (release).
const blockingFakeICT = `#!/bin/sh
echo running > "%[1]s"
while [ ! -f "%[2]s" ]; do sleep 0.05; done
exit 0
`

// TestStartBuildArchivesMergedTemplateImmediately is the regression guard for
// an artifact-column bug: a build that is still composing (no terminal status
// yet) showed the raw `.ict-adv-*.yml` delta stub instead of the merged
// template, because TemplatePath pointed at the delta from StartBuild until
// finish() archived it. StartBuild must repoint TemplatePath at the merged,
// redacted archive before returning, so the artifact is correct for the
// entire build — including while it's still running.
func TestStartBuildArchivesMergedTemplateImmediately(t *testing.T) {
	s := newTestService(t)

	// newTestService builds with /bin/true, which exits before the assertions
	// below can run: archiveAndCleanupDelta would already have removed the
	// delta, and the terminal re-archive would overlap the read of the archive.
	// Hold the child open instead, so "still composing" is a real state here
	// rather than something the scheduler decides.
	sync := t.TempDir()
	readyPath := filepath.Join(sync, "running")
	releasePath := filepath.Join(sync, "release")
	releaseBuild := func() { _ = os.WriteFile(releasePath, nil, 0o600) }
	// Release on every exit path, including a failed assertion — otherwise the
	// child spins and the deferred wait below never returns.
	t.Cleanup(releaseBuild)

	ictBin := filepath.Join(t.TempDir(), "fake-ict")
	script := fmt.Sprintf(blockingFakeICT, readyPath, releasePath)
	if err := os.WriteFile(ictBin, []byte(script), 0o755); err != nil {
		t.Fatalf("writing fake ICT: %v", err)
	}
	s.cfg.ICTBinary = ictBin

	acc, err := s.StartBuild(BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "custom-robotics-image",
	}})
	if err != nil {
		t.Fatalf("StartBuild: %v", err)
	}

	b, ok := s.getBuild(acc.BuildID)
	if !ok {
		t.Fatalf("build %s not tracked", acc.BuildID)
	}

	// Wait until the child is up and blocked, so a child that failed to spawn
	// (and so cleaned up its delta on the error path) can't pass as a build
	// that is still composing.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake build never started")
		}
		time.Sleep(20 * time.Millisecond)
	}

	snap := b.snapshot()

	archivePath := filepath.Join(b.RootDir, "template.yml")
	if snap.TemplatePath != archivePath {
		t.Errorf("TemplatePath = %q immediately after StartBuild, want already repointed to the merged archive %q",
			snap.TemplatePath, archivePath)
	}
	archived, err := os.ReadFile(snap.TemplatePath)
	if err != nil {
		t.Fatalf("reading archived template: %v", err)
	}
	if !strings.Contains(string(archived), "custom-robotics-image") {
		t.Errorf("archived template does not reflect the override:\n%s", archived)
	}

	// The delta itself must still be on disk, untouched, since the real child
	// process hasn't confirmed exit yet — only finish() is allowed to remove it.
	if _, err := os.Stat(b.DeltaPath); err != nil {
		t.Errorf("delta file missing before build finished: %v", err)
	}

	// Let the child exit and wait for the build to conclude, so the terminal
	// re-archive and delta cleanup are done before the test tears its temp
	// directories down. runBuild frees the build slot on its way out.
	releaseBuild()
	<-b.done
}

// assertNoLeakedDeltas fails the test if any generated delta file remains in
// dir — the invariant every override path must uphold regardless of success
// or failure.
func assertNoLeakedDeltas(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".ict-adv-*.yml"))
	if err != nil {
		t.Fatalf("glob for leaked deltas: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("leaked delta file(s) in TemplatesDir: %v", matches)
	}
}

func TestComposeTemplateYAMLOnlyWhenAuthoring(t *testing.T) {
	s := newTestService(t)
	sel := Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso"}

	res, err := s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if res.TemplateYAML != "" {
		t.Errorf("TemplateYAML sent without the authoring capability:\n%s", res.TemplateYAML)
	}

	s.cfg.Authoring = true
	res, err = s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if res.TemplateYAML != minimalTemplate {
		t.Errorf("TemplateYAML = %q, want the file as written", res.TemplateYAML)
	}
}

func TestComposeOpenedTemplate(t *testing.T) {
	s := newTestService(t)
	sel := Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso"}
	opened := strings.Replace(minimalTemplate, "name: test-image", "name: opened-image", 1) + "# my edits\n"
	if opened == minimalTemplate+"# my edits\n" {
		t.Fatal("test template has no image name to change")
	}
	sel.TemplateYAML = opened

	if _, err := s.Compose(sel); err == nil || !strings.Contains(err.Error(), "authoring") {
		t.Fatalf("Compose without the authoring capability: err = %v, want it refused", err)
	}

	s.cfg.Authoring = true
	res, err := s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if res.Template != "robotics.yml" {
		t.Errorf("Template = %q, want the matched curated template", res.Template)
	}
	if res.TemplateYAML != opened {
		t.Errorf("TemplateYAML = %q, want the opened text", res.TemplateYAML)
	}
	if res.Summary.ImageName != "opened-image" {
		t.Errorf("summary image name = %q, want the opened template's", res.Summary.ImageName)
	}

	// Overrides apply on top of the opened template.
	sel.Packages = []string{"htop"}
	res, err = s.Compose(sel)
	if err != nil {
		t.Fatalf("Compose with a package: %v", err)
	}
	if !strings.Contains(res.YAML, "htop") || !strings.Contains(res.YAML, "opened-image") {
		t.Errorf("resolved YAML lacks the opened template or the override:\n%s", res.YAML)
	}
	assertNoLeakedDeltas(t, s.cfg.TemplatesDir)
	if leftovers, _ := filepath.Glob(filepath.Join(s.cfg.TemplatesDir, ".ict-open-*")); len(leftovers) > 0 {
		t.Errorf("opened template files left behind: %v", leftovers)
	}

	sel.TemplateYAML = "extends: robotics.yml\n"
	if _, err := s.Compose(sel); err == nil || !strings.Contains(err.Error(), "extends") {
		t.Errorf("Compose of a template with extends: err = %v, want it refused", err)
	}
}

func TestResolveBuildTemplateOpenedTemplate(t *testing.T) {
	s := newTestService(t)
	opened := strings.Replace(minimalTemplate, "name: test-image", "name: opened-image", 1)
	sel := Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso", TemplateYAML: opened}

	if _, _, _, _, err := s.resolveBuildTemplate(&BuildRequest{Compose: &sel}, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "authoring") {
		t.Fatalf("build of an opened template without the authoring capability: err = %v, want it refused", err)
	}
	s.cfg.Authoring = true

	// Built directly: the opened file is the template, kept until the build
	// is over and then removed.
	path, name, retry, openedPath, err := s.resolveBuildTemplate(&BuildRequest{Compose: &sel}, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}
	if path != openedPath || name != "robotics.yml" {
		t.Errorf("path = %q, name = %q; want the opened file %q under the matched name", path, name, openedPath)
	}
	if data, _ := os.ReadFile(path); string(data) != opened {
		t.Errorf("built template = %q, want the opened text", data)
	}
	if retry == nil || retry.Compose == nil || retry.Compose.TemplateYAML != opened {
		t.Errorf("retry does not carry the opened template: %+v", retry)
	}
	b := &build{RootDir: t.TempDir(), DeltaPath: path, OpenedPath: openedPath}
	b.archiveAndCleanupDelta()
	if _, err := os.Stat(openedPath); !os.IsNotExist(err) {
		t.Errorf("opened template still exists after the build: %v", err)
	}

	// With a login supplied, a delta extends the opened file; both go when
	// the build is over.
	withLogin := sel
	withLogin.NewUsers = []NewUserInput{{User: "dev", Password: "s3cret-Passw0rd", Sudo: true}}
	path, _, _, openedPath, err = s.resolveBuildTemplate(&BuildRequest{Compose: &withLogin}, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate with a login: %v", err)
	}
	if path == openedPath {
		t.Fatal("a build with a login should run a delta, not the opened file directly")
	}
	merged, err := config.LoadAndMergeTemplate(path)
	if err != nil {
		t.Fatalf("resolving the build's delta: %v", err)
	}
	if merged.Image.Name != "opened-image" {
		t.Errorf("delta's image name = %q, want it inherited from the opened template", merged.Image.Name)
	}
	b = &build{RootDir: t.TempDir(), DeltaPath: path, OpenedPath: openedPath}
	b.archiveAndCleanupDelta()
	for _, p := range []string{path, openedPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists after the build: %v", p, err)
		}
	}

	// A refused build leaves nothing behind.
	bad := sel
	bad.Packages = []string{"not a valid package name!"}
	if _, _, _, _, err := s.resolveBuildTemplate(&BuildRequest{Compose: &bad}, t.TempDir()); err == nil {
		t.Fatal("expected an invalid package to be refused")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(s.cfg.TemplatesDir, ".ict-*")); len(leftovers) > 0 {
		t.Errorf("files left behind: %v", leftovers)
	}
}

// TestComposeOpenedTemplateAccounts checks credentials and new users against
// the opened template, the one the delta extends, not the curated one.
func TestComposeOpenedTemplateAccounts(t *testing.T) {
	s := newTestService(t)
	s.cfg.Authoring = true
	opened := minimalTemplate + "systemConfig:\n  name: sys\n  users:\n    - name: bob\n      password: \"$6$salt$hash\"\n"
	sel := Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso", TemplateYAML: opened}

	sel.Credentials = []CredentialInput{{User: "bob", SSHAuthorizedKey: testPubKey}}
	if _, err := s.Compose(sel); err != nil {
		t.Errorf("credentials for an account only the opened template declares: %v", err)
	}

	sel.Credentials = nil
	sel.NewUsers = []NewUserInput{{User: "bob", Password: "secret"}}
	if _, err := s.Compose(sel); err == nil {
		t.Error("a new user named after an account the opened template declares was accepted")
	}
}
