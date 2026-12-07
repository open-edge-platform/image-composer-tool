package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// deltaCheckingExecutor records whether the generated delta was still readable
// while the build ran.
type deltaCheckingExecutor struct{ deltaReadable bool }

func (e *deltaCheckingExecutor) Name() string { return "test" }

func (e *deltaCheckingExecutor) Run(_ context.Context, h ExecutorHandle) (BuildStatus, []Artifact, error) {
	_, err := h.TemplateYAML()
	e.deltaReadable = err == nil
	return StatusSuccess, nil, nil
}

func (e *deltaCheckingExecutor) Cancel(context.Context, ExecutorHandle) error { return nil }

// blockingExecutor holds a build in Run until release is closed.
type blockingExecutor struct{ started, release chan struct{} }

func (e *blockingExecutor) Name() string { return "test" }

func (e *blockingExecutor) Run(context.Context, ExecutorHandle) (BuildStatus, []Artifact, error) {
	close(e.started)
	<-e.release
	return StatusSuccess, nil, nil
}

func (e *blockingExecutor) Cancel(context.Context, ExecutorHandle) error { return nil }

// yamlCapturingExecutor records the template a build dispatches.
type yamlCapturingExecutor struct{ yaml string }

func (e *yamlCapturingExecutor) Name() string { return "test" }

func (e *yamlCapturingExecutor) Run(_ context.Context, h ExecutorHandle) (BuildStatus, []Artifact, error) {
	y, err := h.TemplateYAML()
	e.yaml = y
	return StatusSuccess, nil, err
}

func (e *yamlCapturingExecutor) Cancel(context.Context, ExecutorHandle) error { return nil }

// StartBuild points TemplatePath at the redacted archive before the build runs;
// the worker must still be sent the real login.
func TestExecutorIsSentTheUnredactedTemplate(t *testing.T) {
	requireOpenssl(t)
	s := newTestService(t)
	sudoTemplate := `image:
  name: test-image
  version: "1.0"
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: iso
systemConfig:
  users:
    - name: admin
      sudo: true
`
	if err := os.WriteFile(filepath.Join(s.cfg.TemplatesDir, "robotics.yml"), []byte(sudoTemplate), 0o644); err != nil {
		t.Fatalf("writing template: %v", err)
	}
	ex := &yamlCapturingExecutor{}
	s.cfg.Executor = ex

	acc, err := s.StartBuild(BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		Credentials: []CredentialInput{{User: "admin", Password: strings.Repeat("x", 12)}},
	}})
	if err != nil {
		t.Fatalf("StartBuild: %v", err)
	}
	h, ok := s.Build(acc.BuildID)
	if !ok {
		t.Fatal("started build not found")
	}
	<-h.Done()

	if strings.Contains(ex.yaml, config.RedactedValue) {
		t.Errorf("the worker was sent the redacted archive:\n%s", ex.yaml)
	}
	if !strings.Contains(ex.yaml, "$6$") {
		t.Errorf("the worker was not sent the hashed password:\n%s", ex.yaml)
	}
}

// Shutdown must not cancel a farm or builder-container build: it is not a child
// of this process, so it keeps running after the server exits.
func TestShutdownLeavesExecutorBuildsRunning(t *testing.T) {
	s := newTestService(t)
	s.cfg.Executor = &deltaCheckingExecutor{}
	b := &build{ID: "farm", status: StatusRunning, done: make(chan struct{})}
	s.tracker.add(b)

	s.CloseBuildAdmission()
	s.CancelInFlightBuilds(time.Second)

	if got := b.snapshot().Status; got != StatusRunning {
		t.Fatalf("status = %q, want running", got)
	}
}

// The template download must be the YAML compose returned for the selection,
// which the UI logs before starting the build, from the moment the build starts.
func TestTemplateDownloadMatchesComposeYAML(t *testing.T) {
	base := Selection{Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso"}
	withOverride := base
	withOverride.ImageName = "custom-robotics-image"
	for name, sel := range map[string]Selection{"curated template": base, "with an override": withOverride} {
		t.Run(name, func(t *testing.T) {
			s := newTestService(t)
			ex := &blockingExecutor{started: make(chan struct{}), release: make(chan struct{})}
			s.cfg.Executor = ex
			composed, err := s.Compose(sel)
			if err != nil {
				t.Fatalf("Compose: %v", err)
			}
			accepted, err := s.StartBuild(BuildRequest{Compose: &sel})
			if err != nil {
				t.Fatalf("StartBuild: %v", err)
			}
			h, ok := s.Build(accepted.BuildID)
			if !ok {
				t.Fatal("started build not found")
			}
			download := func(when string) {
				t.Helper()
				path, _, err := h.TemplateFile()
				if err != nil {
					t.Fatalf("TemplateFile %s: %v", when, err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("reading the template %s: %v", when, err)
				}
				if string(data) != composed.YAML {
					t.Errorf("download %s differs from the compose YAML:\n%s\nwant:\n%s", when, data, composed.YAML)
				}
			}
			<-ex.started
			download("while the build runs")
			close(ex.release)
			<-h.Done()
			download("after the build")
		})
	}
}

// An executor build with an override must not leave its generated delta (which
// can carry a password hash) in the templates directory once it ends.
func TestRunViaExecutorArchivesAndRemovesDelta(t *testing.T) {
	s := newTestService(t)
	request := &BuildRequest{Compose: &Selection{
		Vertical: "robotics", SKU: "amr", Platform: "wcl", OS: "ubuntu24", ImageType: "iso",
		ImageName: "custom-robotics-image",
	}}
	deltaPath, _, _, err := s.resolveBuildTemplate(request, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBuildTemplate: %v", err)
	}
	ex := &deltaCheckingExecutor{}
	s.cfg.Executor = ex
	root := t.TempDir()
	b := &build{
		ID: "executor-delta", RootDir: root, WorkDir: t.TempDir(),
		TemplatePath: deltaPath, DeltaPath: deltaPath,
		status: StatusNotStarted, done: make(chan struct{}),
	}

	s.runViaExecutor(b)

	if !ex.deltaReadable {
		t.Errorf("the delta was not readable while the executor ran")
	}
	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Errorf("generated delta remains after the executor build: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "template.yml")); err != nil {
		t.Errorf("resolved template was not archived: %v", err)
	}
}

// A remote worker receives one file and has to build exactly this host's
// template: the delta's parent and its host-relative provisioning paths must
// survive the trip.
func TestSelfContainedDeltaFoldsParentAndRelativizesPaths(t *testing.T) {
	root := t.TempDir()
	keyDir := filepath.Join(root, "additionalfiles", "base-platform")
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "admin.pub"), []byte("# no keys\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	parent := minimalTemplate + `systemConfig:
  name: parent-system
  packages:
    - parent-only-package
  users:
    - name: admin
      sudo: true
      sshAuthorizedKeysFiles:
        - additionalfiles/base-platform/admin.pub
`
	if err := os.MkdirAll(filepath.Join(root, "ubuntu24"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ubuntu24", "parent.yml"), []byte(parent), 0o644); err != nil {
		t.Fatal(err)
	}

	sel := Selection{Credentials: []CredentialInput{{User: "admin", Password: "$6$salt$hash"}}}
	delta, err := buildDelta("ubuntu24/parent.yml",
		config.ImageInfo{Name: "img", Version: "1.0"},
		config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"},
		sel, nil, nil)
	if err != nil {
		t.Fatalf("buildDelta: %v", err)
	}
	deltaPath := filepath.Join(root, ".ict-adv-test.yml")
	if err := os.WriteFile(deltaPath, delta, 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := selfContainedDelta(deltaPath)
	if err != nil {
		t.Fatalf("selfContainedDelta: %v", err)
	}
	for _, want := range []string{"parent-only-package", "$6$salt$hash", "- additionalfiles/base-platform/admin.pub"} {
		if !strings.Contains(out, want) {
			t.Errorf("folded template lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "extends:") {
		t.Errorf("folded template still extends a parent:\n%s", out)
	}
	if strings.Contains(out, `: ""`) {
		t.Errorf("folded template carries empty values:\n%s", out)
	}
	if strings.Contains(out, root) {
		t.Errorf("folded template leaks this host's path %s:\n%s", root, out)
	}

	// The result must load on its own, as the worker will load it.
	selfContained := filepath.Join(t.TempDir(), "_ict_qa_active.yml")
	if err := os.WriteFile(selfContained, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadTemplate(selfContained, false); err != nil {
		t.Fatalf("folded template does not load standalone: %v", err)
	}
}
