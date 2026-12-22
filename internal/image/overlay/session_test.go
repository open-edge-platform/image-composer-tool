package overlay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// builderSeams snapshots every Builder-stage seam so a test can restore them.
type builderSeams struct {
	acquire       func(*Ingestor) (*Context, error)
	mountLayout   func(*Inspector, string) (*Layout, func() error, error)
	detach        func(*Ingestor, *Context) error
	removeCopy    func(*Ingestor, *Context)
	detect        func(string, config.TargetInfo) (*BaselineInfo, []BaselinePackage, error)
	validateUsers func(*config.ImageTemplate, string) error
	resolve       func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage) (*ResolutionPlan, error)
	preflight     func(*BaselineInfo, []BaselinePackage, *ResolutionPlan, *config.OverlayPolicy) (*PreflightReport, error)
	printPlan     func(*PackageStats)
	install       func(*BaselineInfo, string, *ResolutionPlan, *PreflightReport) (*InstallResult, error)
	createUsers   func(*config.ImageTemplate, string) error
	proxy         func(string, config.ProxyConfig) error
	configure     func(*config.ImageTemplate, string) error
	postBoot      func(*config.ImageTemplate, string) error
	regenBoot     func(*config.ImageTemplate, *BaselineInfo, string, *InstallResult, *ResolutionPlan, bool) error
	grubRegen     func(*config.ImageTemplate, *BaselineInfo, string) error
	addFiles      func(*config.ImageTemplate, string, string) error
	resize        func(*config.ImageTemplate, *Context, *Layout, *ResolutionPlan) error
	sbom          func(*config.ImageTemplate, *BaselineInfo, string, *ResolutionPlan, *PreflightReport, string) (*overlaySBOMArtifacts, error)
	emit          func(*config.ImageTemplate, string, string, *overlaySBOMArtifacts) (string, error)
	inspect       func(string) error
	convert       func(string, *config.ImageTemplate) error
}

func saveBuilderSeams() builderSeams {
	return builderSeams{
		acquire: builderAcquire, mountLayout: builderMountLayout, detach: builderDetach,
		removeCopy: builderRemoveCopy,
		detect:     builderDetectFn, validateUsers: builderValidateUsersFn, resolve: builderResolveFn, preflight: builderPreflightFn,
		printPlan: builderPrintPlanFn,
		install:   builderInstallFn, createUsers: builderCreateUsersFn, configure: builderConfigureFn, postBoot: builderPostBootFn, regenBoot: builderRegenBootFn,
		grubRegen: builderGrubRegenFn, addFiles: builderAddFilesFn, resize: builderResizeFn,
		sbom: builderSBOMFn, emit: builderEmitFn, inspect: builderInspectFn,
		convert: builderConvertFn,
		proxy:   builderProxyFn,
	}
}

func (s builderSeams) restore() {
	builderAcquire, builderMountLayout, builderDetach = s.acquire, s.mountLayout, s.detach
	builderRemoveCopy = s.removeCopy
	builderDetectFn, builderResolveFn, builderPreflightFn = s.detect, s.resolve, s.preflight
	builderPrintPlanFn = s.printPlan
	builderValidateUsersFn, builderCreateUsersFn = s.validateUsers, s.createUsers
	builderInstallFn, builderConfigureFn, builderRegenBootFn, builderResizeFn = s.install, s.configure, s.regenBoot, s.resize
	builderGrubRegenFn = s.grubRegen
	builderAddFilesFn = s.addFiles
	builderSBOMFn, builderEmitFn, builderInspectFn = s.sbom, s.emit, s.inspect
	builderConvertFn = s.convert
	builderProxyFn = s.proxy
	builderPostBootFn = s.postBoot
}

// builderRecorder tracks calls through the seams and lets a test inject errors at
// any stage, so the phase ordering and the always-runs cleanup chain are testable
// without root, loops, or mounts.
type builderRecorder struct {
	calls        []string
	teardowns    int
	detaches     int
	removeCopies int

	acquireErr       error
	mountErr         error
	teardownErr      error
	detachErr        error
	detectErr        error
	validateUsersErr error
	resolveErr       error
	preflightErr     error
	packagePlan      *PackageStats
	installErr       error
	createUsersErr   error
	configureErr     error
	postBootErr      error
	regenErr         error
	grubRegenErr     error
	addFilesErr      error
	resizeErr        error
	sbomErr          error
	emitErr          error
	inspectErr       error
	convertErr       error

	report    *PreflightReport
	installed *InstallResult

	// emitSBOM captures the SBOM artifacts the emit seam received, so a test can
	// assert the SBOM stage's output is threaded through to emit.
	emitSBOM *overlaySBOMArtifacts
}

func (r *builderRecorder) note(name string) { r.calls = append(r.calls, name) }

// installOverlayTestBuilder builds a Builder wired entirely to a recorder, so no
// real stage runs. It returns the builder and the recorder.
func installOverlayTestBuilder(t *testing.T, r *builderRecorder) *Builder {
	t.Helper()
	tmpl := &config.ImageTemplate{
		Image:  config.ImageInfo{Name: "img", Version: "1.0"},
		Target: config.TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "amd64"},
		Baseline: &config.Baseline{
			Mode:   config.BaselineModeOverlay,
			Source: &config.BaselineSource{Path: "/some/baseline.raw"},
		},
	}
	b := &Builder{template: tmpl, ingestor: &Ingestor{template: tmpl}, inspector: NewInspector("/wd")}

	builderAcquire = func(*Ingestor) (*Context, error) {
		r.note("acquire")
		if r.acquireErr != nil {
			return nil, r.acquireErr
		}
		return &Context{BaselineCopyPath: "/wd/baseline.raw", LoopDevPath: "/dev/loop0", Partitions: []string{"/dev/loop0p1"}}, nil
	}
	builderMountLayout = func(*Inspector, string) (*Layout, func() error, error) {
		r.note("mount")
		if r.mountErr != nil {
			return nil, nil, r.mountErr
		}
		teardown := func() error { r.teardowns++; return r.teardownErr }
		return &Layout{RootMount: "/wd/mnt/root", RootDevice: "/dev/loop0p2", RootFSType: "ext4", PartitionTable: partitionTableGPT}, teardown, nil
	}
	builderDetach = func(*Ingestor, *Context) error { r.detaches++; return r.detachErr }
	builderRemoveCopy = func(*Ingestor, *Context) { r.removeCopies++ }
	builderDetectFn = func(string, config.TargetInfo) (*BaselineInfo, []BaselinePackage, error) {
		r.note("detect")
		if r.detectErr != nil {
			return nil, nil, r.detectErr
		}
		return &BaselineInfo{OS: "ubuntu", Arch: "x86_64", PackageManager: PackageManagerAPT, PackageType: pkgTypeDeb, Version: "24.04"}, nil, nil
	}
	builderValidateUsersFn = func(*config.ImageTemplate, string) error {
		r.note("validateUsers")
		return r.validateUsersErr
	}
	builderResolveFn = func(*config.ImageTemplate, *BaselineInfo, []BaselinePackage) (*ResolutionPlan, error) {
		r.note("resolve")
		if r.resolveErr != nil {
			return nil, r.resolveErr
		}
		return &ResolutionPlan{ToInstall: []ResolvedPackage{{Name: "curl", URL: "https://r/curl.deb"}}}, nil
	}
	builderPreflightFn = func(*BaselineInfo, []BaselinePackage, *ResolutionPlan, *config.OverlayPolicy) (*PreflightReport, error) {
		r.note("preflight")
		if r.preflightErr != nil {
			return r.report, r.preflightErr
		}
		return &PreflightReport{Blocked: false}, nil
	}
	builderPrintPlanFn = func(stats *PackageStats) {
		r.note("packagePlan")
		r.packagePlan = stats
	}
	builderInstallFn = func(*BaselineInfo, string, *ResolutionPlan, *PreflightReport) (*InstallResult, error) {
		r.note("install")
		if r.installErr != nil {
			return nil, r.installErr
		}
		if r.installed != nil {
			return r.installed, nil
		}
		return &InstallResult{Installed: []string{"curl"}}, nil
	}
	builderCreateUsersFn = func(*config.ImageTemplate, string) error {
		r.note("users")
		return r.createUsersErr
	}
	builderConfigureFn = func(*config.ImageTemplate, string) error {
		r.note("configure")
		return r.configureErr
	}
	builderPostBootFn = func(*config.ImageTemplate, string) error {
		r.note("postBoot")
		return r.postBootErr
	}
	builderRegenBootFn = func(*config.ImageTemplate, *BaselineInfo, string, *InstallResult, *ResolutionPlan, bool) error {
		r.note("regenBoot")
		return r.regenErr
	}
	builderGrubRegenFn = func(*config.ImageTemplate, *BaselineInfo, string) error {
		r.note("grubRegen")
		return r.grubRegenErr
	}
	builderAddFilesFn = func(_ *config.ImageTemplate, _ string, stage string) error {
		if stage == config.AdditionalFileStageDefault {
			r.note("addFiles")
		} else {
			r.note("addFiles:" + stage)
		}
		return r.addFilesErr
	}
	builderResizeFn = func(*config.ImageTemplate, *Context, *Layout, *ResolutionPlan) error {
		r.note("resize")
		return r.resizeErr
	}
	builderSBOMFn = func(*config.ImageTemplate, *BaselineInfo, string, *ResolutionPlan, *PreflightReport, string) (*overlaySBOMArtifacts, error) {
		r.note("sbom")
		if r.sbomErr != nil {
			return nil, r.sbomErr
		}
		return &overlaySBOMArtifacts{deltaPath: "/tmp/delta.json", completePath: "/tmp/complete.json"}, nil
	}
	builderEmitFn = func(_ *config.ImageTemplate, _, version string, sbom *overlaySBOMArtifacts) (string, error) {
		r.note("emit:" + version)
		r.emitSBOM = sbom
		if r.emitErr != nil {
			return "", r.emitErr
		}
		return "/out/img-" + version + ".raw", nil
	}
	builderInspectFn = func(artifact string) error {
		r.note("inspect:" + artifact)
		return r.inspectErr
	}
	builderConvertFn = func(path string, _ *config.ImageTemplate) error {
		r.note("convert:" + path)
		return r.convertErr
	}
	return b
}

func TestBuilder_ProxyConfiguration(t *testing.T) {
	tests := []struct {
		name    string
		proxy   config.ProxyConfig
		wantErr bool
	}{
		{name: "unset"},
		{name: "configured", proxy: config.ProxyConfig{HTTPProxy: "http://proxy.example.com:3128"}},
		{name: "write failure", proxy: config.ProxyConfig{NoProxy: "localhost"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			defer saveBuilderSeams().restore()
			recorder := &builderRecorder{}
			builder := installOverlayTestBuilder(t, recorder)
			builder.template.SystemConfig.Proxy = test.proxy
			called := false
			writeErr := errors.New("proxy write failed")
			builderProxyFn = func(root string, proxy config.ProxyConfig) error {
				called = true
				if root != "/wd/mnt/root" || proxy != test.proxy {
					t.Errorf("proxy arguments = %q, %+v; want baseline root and %+v", root, proxy, test.proxy)
				}
				if got := recorder.calls[len(recorder.calls)-1]; got != "configure" {
					t.Errorf("stage before proxy = %q, want configure", got)
				}
				if test.wantErr {
					return writeErr
				}
				return nil
			}
			if err := builder.Preprocess(); err != nil {
				t.Fatalf("Preprocess: %v", err)
			}

			err := builder.Build()

			if test.wantErr && !errors.Is(err, writeErr) || !test.wantErr && err != nil {
				t.Errorf("Build error = %v, want proxy failure: %v", err, test.wantErr)
			}
			if called != !test.proxy.IsEmpty() {
				t.Errorf("proxy called = %v, want %v", called, !test.proxy.IsEmpty())
			}
			if test.wantErr && recorder.calls[len(recorder.calls)-1] != "configure" {
				t.Errorf("build continued after proxy failure: %v", recorder.calls)
			}
		})
	}
}

func TestBuilder_ProxyWritesBaselineFiles(t *testing.T) {
	defer saveBuilderSeams().restore()
	builder := installOverlayTestBuilder(t, &builderRecorder{})
	builder.template.SystemConfig.Proxy = config.ProxyConfig{
		HTTPProxy: "http://proxy.example.com:3128", NoProxy: "mirror.example.com",
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/environment"), []byte("PATH=/usr/bin\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := builder.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	builder.layout.RootMount = root

	if err := builder.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}

	for name, expected := range map[string][]string{
		"etc/environment": {"PATH=/usr/bin", "http_proxy=\"http://proxy.example.com:3128\"",
			"HTTP_PROXY=\"http://proxy.example.com:3128\""},
		"etc/apt/apt.conf.d/95ict-proxy": {"Acquire::http::Proxy \"http://proxy.example.com:3128\";",
			"Acquire::https::Proxy::mirror.example.com \"DIRECT\";"},
		"etc/systemd/system.conf.d/90-ict-proxy.conf": {"DefaultEnvironment=", "NO_PROXY=mirror.example.com"},
	} {
		content, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("reading baseline %s: %v", name, err)
		}
		for _, value := range expected {
			if !strings.Contains(string(content), value) {
				t.Errorf("baseline %s = %q, want %q", name, content, value)
			}
		}
	}
}

func TestBuilder_NoProxyOnlyRemovesExistingAPTProxy(t *testing.T) {
	defer saveBuilderSeams().restore()
	builder := installOverlayTestBuilder(t, &builderRecorder{})
	builder.template.SystemConfig.Proxy = config.ProxyConfig{NoProxy: "localhost"}
	root := t.TempDir()
	aptDir := filepath.Join(root, "etc/apt/apt.conf.d")
	if err := os.MkdirAll(aptDir, 0755); err != nil {
		t.Fatal(err)
	}
	ownedAPT := filepath.Join(aptDir, "95ict-proxy")
	if err := os.WriteFile(ownedAPT, []byte("Acquire::http::Proxy \"http://old:3128\";\n"+
		`Acquire::http::Proxy::localhost "DIRECT";`), 0644); err != nil {
		t.Fatal(err)
	}
	otherAPT := filepath.Join(aptDir, "90other-proxy")
	if err := os.WriteFile(otherAPT, []byte(`Acquire::http::Proxy "http://other:3128";`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := builder.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	builder.layout.RootMount = root

	if err := builder.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}

	if _, err := os.Stat(ownedAPT); !os.IsNotExist(err) {
		t.Errorf("ICT-owned APT proxy fragment should be removed, stat error = %v", err)
	}
	if got, err := os.ReadFile(otherAPT); err != nil {
		t.Fatalf("reading unrelated APT proxy fragment: %v", err)
	} else if string(got) != `Acquire::http::Proxy "http://other:3128";` {
		t.Errorf("unrelated APT proxy fragment = %q, want it unchanged", got)
	}
}

// withPostBootloaderCommand adds one stage: post-bootloader command to the test template.
func withPostBootloaderCommand(b *Builder) {
	b.template.SystemConfig.Configurations = []config.ConfigurationInfo{
		{Cmd: "echo default"},
		{Cmd: "/opt/vendor/install.sh", Stage: config.ConfigurationStagePostBootloader},
	}
}

// TestBuilder_PostBootloaderStageRunsAfterGrubRegeneration checks the post-bootloader
// commands run after boot and GRUB regeneration and the additional files, and that the
// deployment-site proxy is written after them, not before.
func TestBuilder_PostBootloaderStageRunsAfterGrubRegeneration(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)
	withPostBootloaderCommand(b)
	b.template.SystemConfig.Proxy = config.ProxyConfig{HTTPProxy: "http://proxy.example.com:3128"}
	builderProxyFn = func(string, config.ProxyConfig) error { r.note("proxy"); return nil }

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}

	want := []string{"resize", "install", "users", "configure", "addFiles:pre-initramfs", "regenBoot", "grubRegen", "addFiles", "postBoot", "proxy"}
	got := r.calls[indexOf(r.calls, "resize"):]
	if !equalStrings(got, want) {
		t.Errorf("stage order = %v, want %v", got, want)
	}
	var stages []string
	for _, ts := range b.Timings() {
		stages = append(stages, ts.Stage)
	}
	if indexOf(stages, "Post-Bootloader Configurations") != indexOf(stages, "Additional Files")+1 || stages[len(stages)-1] != "Proxy" {
		t.Errorf("timing stages = %v, want Post-Bootloader Configurations right after Additional Files, then Proxy", stages)
	}
}

// TestBuilder_PostBootloaderStageAbsentKeepsOrder checks a template with only default-stage
// commands does not get the extra stage, and keeps writing the proxy right after Configurations.
func TestBuilder_PostBootloaderStageAbsentKeepsOrder(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)
	b.template.SystemConfig.Configurations = []config.ConfigurationInfo{{Cmd: "echo default"}}
	b.template.SystemConfig.Proxy = config.ProxyConfig{HTTPProxy: "http://proxy.example.com:3128"}
	builderProxyFn = func(string, config.ProxyConfig) error { r.note("proxy"); return nil }

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if indexOf(r.calls, "postBoot") != -1 {
		t.Errorf("post-bootloader stage ran without a command in that stage: %v", r.calls)
	}
	if i := indexOf(r.calls, "configure"); r.calls[i+1] != "proxy" {
		t.Errorf("proxy must follow configure, got %v", r.calls)
	}
}

func TestBuilder_PostBootloaderFailureStopsBuild(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{postBootErr: errors.New("install.sh failed")}
	b := installOverlayTestBuilder(t, r)
	withPostBootloaderCommand(b)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); !errors.Is(err, r.postBootErr) {
		t.Fatalf("Build error = %v, want the post-bootloader failure", err)
	}
	if r.calls[len(r.calls)-1] != "postBoot" {
		t.Errorf("build continued after the post-bootloader failure: %v", r.calls)
	}
}

func indexOf(list []string, want string) int {
	for i, v := range list {
		if v == want {
			return i
		}
	}
	return -1
}

func TestBuilder_HappyPathOrdersStagesAndCleansUp(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if r.packagePlan == nil || len(r.packagePlan.Added) != 1 || r.packagePlan.Added[0].Name != "curl" {
		t.Errorf("pre-build package plan = %+v, want curl listed as added", r.packagePlan)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}

	// This test template leaves InspectEnabled at its zero value (false), so
	// inspection is skipped and conversion runs directly after emit. (The CLI
	// defaults --inspect off; see TestBuilder_InspectRunsAfterEmitWhenEnabled.)
	// The pre-initramfs additionalFiles pass runs BEFORE regenBoot; the default
	// pass runs after grubRegen, as before.
	want := []string{"acquire", "mount", "detect", "validateUsers", "resolve", "preflight", "packagePlan", "resize", "install", "users", "configure", "addFiles:pre-initramfs", "regenBoot", "grubRegen", "addFiles", "sbom", "emit:1.0", "convert:/out/img-1.0.raw"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order = %v, want %v", r.calls, want)
	}
	// Single mount lifecycle: one teardown, one detach, exactly once each.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
	// On success the copy is moved out by emit, so it must NOT also be removed.
	if r.removeCopies != 0 {
		t.Errorf("workspace copy must not be removed on the success path (emit moves it): removeCopies=%d", r.removeCopies)
	}
	// A fully successful build records one timing row per pipeline stage, in
	// execution order, so the caller can render an overlay timing table.
	wantStages := []string{
		"Acquire & Mount Baseline", "Inspect Baseline", "Validate Users", "Resolve Packages", "Preflight",
		"Resize", "Install Packages", "Users", "Configurations", "Additional Files (pre-initramfs)", "Boot Regeneration", "GRUB Regeneration", "Additional Files", "Generate SBOM", "Emit Artifact", "Convert Artifacts",
	}
	gotStages := make([]string, 0, len(b.Timings()))
	for _, ts := range b.Timings() {
		gotStages = append(gotStages, ts.Stage)
	}
	if !equalStrings(gotStages, wantStages) {
		t.Errorf("timing stages = %v, want %v", gotStages, wantStages)
	}
}

// TestBuilder_EmitReceivesBothSBOMArtifacts confirms the SBOM stage's output (the
// delta and complete SBOM paths) is threaded through to the emit stage, so both
// SBOM sidecars can be written beside the artifact.
func TestBuilder_EmitReceivesBothSBOMArtifacts(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}

	if r.emitSBOM == nil {
		t.Fatal("emit did not receive SBOM artifacts from the SBOM stage")
	}
	if r.emitSBOM.deltaPath == "" || r.emitSBOM.completePath == "" {
		t.Errorf("emit received incomplete SBOM artifacts: %+v", r.emitSBOM)
	}
}

func TestBuilder_InspectRunsAfterEmitWhenEnabled(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)
	b.template.InspectEnabled = true

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}

	// Inspection runs immediately after emit, against the emitted RAW artifact,
	// and conversion follows it (a request that omits raw would delete the RAW,
	// so the RAW inspection must happen first).
	want := []string{"acquire", "mount", "detect", "validateUsers", "resolve", "preflight", "packagePlan", "resize", "install", "users", "configure", "addFiles:pre-initramfs", "regenBoot", "grubRegen", "addFiles", "sbom", "emit:1.0", "inspect:/out/img-1.0.raw", "convert:/out/img-1.0.raw"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order = %v, want %v", r.calls, want)
	}
	// The timing table gains an "Inspect Image" row after "Emit Artifact", then a
	// "Convert Artifacts" row as the final stage.
	gotStages := make([]string, 0, len(b.Timings()))
	for _, ts := range b.Timings() {
		gotStages = append(gotStages, ts.Stage)
	}
	if len(gotStages) < 2 || gotStages[len(gotStages)-2] != "Inspect Image" || gotStages[len(gotStages)-1] != "Convert Artifacts" {
		t.Errorf("expected final timing stages to be 'Inspect Image' then 'Convert Artifacts', got %v", gotStages)
	}
}

func TestBuilder_InspectSkippedWhenDisabled(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)
	b.template.InspectEnabled = false

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}

	for _, c := range r.calls {
		if strings.HasPrefix(c, "inspect:") {
			t.Errorf("inspect must not run when InspectEnabled=false; calls=%v", r.calls)
		}
	}
}

func TestBuilder_InspectFailureFailsPostprocess(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{inspectErr: errors.New("bad image")}
	b := installOverlayTestBuilder(t, r)
	b.template.InspectEnabled = true

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	err := b.Postprocess(nil)
	if err == nil {
		t.Fatal("expected Postprocess to fail when inspection fails")
	}
	if !strings.Contains(err.Error(), "image inspection failed") {
		t.Errorf("expected inspection failure to surface, got %v", err)
	}
	// Cleanup still ran exactly once despite the inspection failure.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

func TestBuilder_ConvertFailureFailsPostprocess(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{convertErr: errors.New("qemu-img failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	err := b.Postprocess(nil)
	if err == nil {
		t.Fatal("expected Postprocess to fail when artifact conversion fails")
	}
	if !strings.Contains(err.Error(), "failed to convert image artifact") {
		t.Errorf("expected conversion failure to surface, got %v", err)
	}
	// Cleanup still ran exactly once despite the conversion failure.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

func TestBuilder_ConfigureFailureStopsBuildBeforeBootRegen(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{configureErr: errors.New("wget failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	err := b.Build()
	if err == nil {
		t.Fatal("expected configuration failure to propagate from Build")
	}
	if !strings.Contains(err.Error(), "configuration commands failed") {
		t.Errorf("expected configuration failure to surface, got %v", err)
	}
	// Configurations run after install; a failure there must halt the build before
	// boot regeneration so a broken image is never carried into the artifact.
	want := []string{"acquire", "mount", "detect", "validateUsers", "resolve", "preflight", "packagePlan", "resize", "install", "users", "configure"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order on configure failure = %v, want %v", r.calls, want)
	}
	// Postprocess with the build error still tears the mount lifecycle down once.
	// On a clean cleanup it returns nil (the caller prioritizes the original
	// buildErr), so assert the teardown ran, not a Postprocess error.
	if perr := b.Postprocess(err); perr != nil {
		t.Fatalf("Postprocess with clean cleanup should return nil, got %v", perr)
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

// TestBuilder_ValidateUsersFailureStopsPreprocess confirms a requested user that
// already exists in the baseline (surfaced by the Validate Users stage) fails the
// build during Preprocess — before Resolve/Preflight and before any mutation
// (resize/install) — and that the mount lifecycle is unwound.
func TestBuilder_ValidateUsersFailureStopsPreprocess(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{validateUsersErr: errors.New("user \"root\" already exists in the baseline image")}
	b := installOverlayTestBuilder(t, r)

	err := b.Preprocess()
	if err == nil {
		t.Fatal("expected user validation failure to propagate from Preprocess")
	}
	if !strings.Contains(err.Error(), "user validation failed") {
		t.Errorf("expected user validation failure to surface, got %v", err)
	}
	// The guard runs right after Inspect Baseline and halts before Resolve/Preflight,
	// so no package resolution or image mutation happens.
	want := []string{"acquire", "mount", "detect", "validateUsers"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order on user validation failure = %v, want %v", r.calls, want)
	}
	// The partial mount/loop state is unwound immediately (Preprocess defers cleanup
	// on error), so nothing leaks.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

// TestBuilder_UsersFailureStopsBuildBeforeConfigure confirms a failure creating
// users halts the build before the configuration commands (and everything after),
// so a half-provisioned image is never carried into the artifact.
func TestBuilder_UsersFailureStopsBuildBeforeConfigure(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{createUsersErr: errors.New("useradd failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	err := b.Build()
	if err == nil {
		t.Fatal("expected user creation failure to propagate from Build")
	}
	if !strings.Contains(err.Error(), "user creation failed") {
		t.Errorf("expected user creation failure to surface, got %v", err)
	}
	// Users run after install and before configure; a failure there stops the build.
	want := []string{"acquire", "mount", "detect", "validateUsers", "resolve", "preflight", "packagePlan", "resize", "install", "users"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order on user creation failure = %v, want %v", r.calls, want)
	}
	if perr := b.Postprocess(err); perr != nil {
		t.Fatalf("Postprocess with clean cleanup should return nil, got %v", perr)
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

func TestBuilder_GrubRegenFailureStopsBuild(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{grubRegenErr: errors.New("update-grub failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	err := b.Build()
	if err == nil {
		t.Fatal("expected GRUB regeneration failure to propagate from Build")
	}
	if !strings.Contains(err.Error(), "GRUB regeneration failed") {
		t.Errorf("expected GRUB regeneration failure to surface, got %v", err)
	}
	// GRUB regen is the last build stage; a failure there must halt before b.built
	// is set, so no SBOM/emit runs and no image is produced.
	want := []string{"acquire", "mount", "detect", "validateUsers", "resolve", "preflight", "packagePlan", "resize", "install", "users", "configure", "addFiles:pre-initramfs", "regenBoot", "grubRegen"}
	if !equalStrings(r.calls, want) {
		t.Errorf("stage order on GRUB regen failure = %v, want %v", r.calls, want)
	}
	// Postprocess with the build error tears the mount lifecycle down once and, since
	// the build never completed, force-removes the workspace copy (it is never emitted).
	if perr := b.Postprocess(err); perr != nil {
		t.Fatalf("Postprocess with clean cleanup should return nil, got %v", perr)
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("teardown/detach = %d/%d, want 1/1", r.teardowns, r.detaches)
	}
}

func TestBuilder_TimingStopsAtFailedStage(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{installErr: errors.New("dpkg failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err == nil {
		t.Fatal("expected install failure to propagate")
	}
	// The failing stage is still recorded (timeStage times fn even on error), but no
	// later stage runs, so the table reflects exactly the pipeline that executed.
	got := make([]string, 0, len(b.Timings()))
	for _, ts := range b.Timings() {
		got = append(got, ts.Stage)
	}
	want := []string{
		"Acquire & Mount Baseline", "Inspect Baseline", "Validate Users", "Resolve Packages", "Preflight",
		"Resize", "Install Packages",
	}
	if !equalStrings(got, want) {
		t.Errorf("timing stages after install failure = %v, want %v", got, want)
	}
}

func TestBuilder_TimingsReturnsDefensiveCopy(t *testing.T) {
	b := &Builder{timings: []StageTiming{{Stage: "Acquire & Mount Baseline"}}}

	got := b.Timings()
	// Mutating the returned slice must not corrupt the Builder's internal state.
	got[0].Stage = "mutated"
	got = append(got, StageTiming{Stage: "appended"})
	_ = got

	if b.timings[0].Stage != "Acquire & Mount Baseline" {
		t.Errorf("Builder timings mutated via returned slice: got %q", b.timings[0].Stage)
	}
	if len(b.timings) != 1 {
		t.Errorf("Builder timings length changed via returned slice: got %d, want 1", len(b.timings))
	}
}

func TestBuilder_PreprocessFailureUnwindsImmediately(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{detectErr: errors.New("bad baseline")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err == nil {
		t.Fatal("expected detect failure to propagate")
	}
	// Mounts were established before detect, so they must be unwound at once.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("failed preprocess must unwind mounts: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
	// A later Postprocess must not double-clean.
	if err := b.Postprocess(errors.New("prior")); err != nil {
		t.Fatalf("Postprocess after failed preprocess: %v", err)
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("cleanup must be idempotent: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
}

func TestBuilder_AcquireFailureLeavesNothingToClean(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{acquireErr: errors.New("attach failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err == nil {
		t.Fatal("expected acquire failure")
	}
	// Nothing was mounted or attached yet (acquire itself failed), so neither
	// teardown nor detach should have run.
	if r.teardowns != 0 || r.detaches != 0 {
		t.Errorf("no cleanup expected when acquire fails: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
}

func TestBuilder_BlockedPreflightUnwinds(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{
		preflightErr: errors.New("blocked: downgrade"),
		report:       &PreflightReport{Blocked: true},
	}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err == nil {
		t.Fatal("expected blocked preflight to fail preprocess")
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("blocked preflight must unwind mounts: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
	// Build must refuse: preprocess never succeeded.
	if err := b.Build(); err == nil {
		t.Fatal("Build must refuse after a failed preprocess")
	}
}

func TestBuilder_BuildFailureStillCleansUpInPostprocess(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{installErr: errors.New("dpkg failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	buildErr := b.Build()
	if buildErr == nil {
		t.Fatal("expected install failure to propagate")
	}
	// Build failure must NOT tear down (mounts span into postprocess).
	if r.teardowns != 0 || r.detaches != 0 {
		t.Errorf("build failure must not clean up early: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
	// Postprocess with the build error: no finalize, but full cleanup.
	if err := b.Postprocess(buildErr); err != nil {
		t.Fatalf("Postprocess: %v", err)
	}
	for _, c := range r.calls {
		if c == "sbom" || strings.HasPrefix(c, "emit") {
			t.Errorf("finalization stage %q must not run on a failed build", c)
		}
	}
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("failed build must still clean up in postprocess: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
	// A failed build never emits, so the workspace baseline copy would otherwise
	// accumulate; it must be removed once the loop device is released.
	if r.removeCopies != 1 {
		t.Errorf("failed build must remove the orphaned workspace copy: removeCopies=%d, want 1", r.removeCopies)
	}
}

// TestBuilder_FailedBuildWithDetachFailureRetainsCopy asserts that when the build
// failed AND the loop device could not be detached, the workspace copy is retained
// rather than removed: the still-attached loop device references the backing file,
// so unlinking it would hinder recovery.
func TestBuilder_FailedBuildWithDetachFailureRetainsCopy(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{installErr: errors.New("dpkg failed"), detachErr: errors.New("device busy")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	buildErr := b.Build()
	if buildErr == nil {
		t.Fatal("expected install failure to propagate")
	}
	if err := b.Postprocess(buildErr); err == nil {
		t.Fatal("expected detach failure to surface from Postprocess")
	}
	// Detach failed, so the loop path is retained and the copy must NOT be removed.
	if r.removeCopies != 0 {
		t.Errorf("copy must be retained when detach fails (leaked device references it): removeCopies=%d", r.removeCopies)
	}
}

func TestBuilder_BuildBeforePreprocessRefused(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{}
	b := installOverlayTestBuilder(t, r)
	if err := b.Build(); err == nil {
		t.Fatal("Build before Preprocess must be refused")
	}
}

func TestBuilder_EmitFailureSurfacesButStillCleansUp(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{emitErr: errors.New("disk full")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := b.Postprocess(nil); err == nil {
		t.Fatal("expected emit failure to surface")
	}
	// Emit runs after the explicit pre-emit cleanup, so teardown/detach already ran
	// once; the deferred cleanup must not run them a second time.
	if r.teardowns != 1 || r.detaches != 1 {
		t.Errorf("cleanup must be exactly once even when emit fails: teardown=%d detach=%d", r.teardowns, r.detaches)
	}
	// Emit failed, so the copy was never moved out; with the loop device already
	// released by the pre-emit cleanup, the orphaned copy must be removed.
	if r.removeCopies != 1 {
		t.Errorf("emit failure must remove the never-emitted workspace copy: removeCopies=%d, want 1", r.removeCopies)
	}
}

func TestBuilder_DetachFailureSurfacesFromPostprocess(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{detachErr: errors.New("losetup -d failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	// On the otherwise-successful path the pre-emit cleanupOnce detaches; a detach
	// failure there must abort the emit and surface as the Postprocess error rather
	// than being silently swallowed (a leaked loop device).
	err := b.Postprocess(nil)
	if err == nil {
		t.Fatal("expected detach failure to surface from Postprocess")
	}
	if !strings.Contains(err.Error(), "losetup -d failed") {
		t.Errorf("Postprocess error = %v, want it to wrap the detach failure", err)
	}
	// Emit must not have run: the pre-emit release failed.
	for _, c := range r.calls {
		if strings.HasPrefix(c, "emit") {
			t.Errorf("emit must not run when pre-emit detach fails; calls=%v", r.calls)
		}
	}
}

// TestBuilder_PostprocessSurfacesCleanupErrorOnFailedBuild asserts that when the
// build already failed, Postprocess still runs the cleanup chain AND surfaces a
// cleanup (unmount/detach) failure rather than swallowing it — otherwise a leaked
// mount or loop device could pass unnoticed on the failure path. It further asserts
// the ORIGINAL build failure is preserved (joined) alongside the cleanup failure, so
// build.go — which prioritizes the PostProcess error over the buildErr it passed in
// — does not drop the root cause when reporting a "post-processing failed" error.
func TestBuilder_PostprocessSurfacesCleanupErrorOnFailedBuild(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{detachErr: errors.New("losetup -d failed")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	// Simulate a prior build failure threaded into Postprocess.
	buildErr := errors.New("prior build failure")
	err := b.Postprocess(buildErr)
	if err == nil {
		t.Fatal("expected cleanup failure to surface from Postprocess on the failed-build path")
	}
	if !strings.Contains(err.Error(), "losetup -d failed") {
		t.Errorf("Postprocess error = %v, want it to wrap the detach failure", err)
	}
	// The original build failure must be preserved (joined), not masked by the
	// cleanup error, so callers see both the root cause and the leak details.
	if !errors.Is(err, buildErr) {
		t.Errorf("Postprocess error = %v, want it to also wrap the original build failure %v", err, buildErr)
	}
	// Finalization must not run on a failed build.
	for _, c := range r.calls {
		if c == "sbom" || strings.HasPrefix(c, "emit") {
			t.Errorf("finalization stage %q must not run on a failed build", c)
		}
	}
}

// TestBuilder_DetachFailureRetainsLoopForRetry asserts that a failed detach does
// NOT clear the loop path, so a subsequent cleanup retries the detach (rather than
// treating a leaked loop device as released after the first failure).
func TestBuilder_DetachFailureRetainsLoopForRetry(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{detachErr: errors.New("device busy")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	if err := b.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	// Success path: pre-emit cleanupOnce detaches (fails), aborting the emit; the
	// deferred cleanupOnce then RETRIES the detach because the loop path was
	// retained. Two detach attempts prove the retry is not short-circuited.
	if err := b.Postprocess(nil); err == nil {
		t.Fatal("expected detach failure to surface from Postprocess")
	}
	if r.detaches != 2 {
		t.Errorf("detach attempts = %d, want 2 (a failed detach must be retried, not skipped)", r.detaches)
	}
	// A later successful detach clears the path and stops retrying.
	r.detachErr = nil
	if err := b.cleanupOnce(); err != nil {
		t.Fatalf("cleanupOnce after clearing detachErr: %v", err)
	}
	if r.detaches != 3 {
		t.Errorf("detach attempts = %d, want 3 (retry once more, then succeed)", r.detaches)
	}
	if err := b.cleanupOnce(); err != nil {
		t.Fatalf("cleanupOnce after success: %v", err)
	}
	if r.detaches != 3 {
		t.Errorf("detach attempts = %d, want 3 (no detach after a successful release)", r.detaches)
	}
}

// TestBuilder_UnmountFailureRetainsTeardownForRetry asserts that a failed mount
// teardown does NOT discard the teardown closure, so a subsequent cleanup retries
// the unmount (rather than treating a still-mounted layout as released after the
// first failure — which would leak the mount, mirroring the loop-detach retry
// contract). It also confirms a later successful teardown stops the retries.
func TestBuilder_UnmountFailureRetainsTeardownForRetry(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{teardownErr: errors.New("target is busy")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	// First cleanup: teardown fails and is retained; detach still runs.
	if err := b.cleanupOnce(); err == nil {
		t.Fatal("expected the unmount failure to surface")
	}
	if r.teardowns != 1 {
		t.Errorf("teardown attempts = %d, want 1", r.teardowns)
	}
	// Second cleanup RETRIES the teardown because it was retained after the failure.
	if err := b.cleanupOnce(); err == nil {
		t.Fatal("expected the retained unmount to be retried and fail again")
	}
	if r.teardowns != 2 {
		t.Errorf("teardown attempts = %d, want 2 (a failed unmount must be retried, not skipped)", r.teardowns)
	}
	// A later successful teardown clears it and stops retrying.
	r.teardownErr = nil
	if err := b.cleanupOnce(); err != nil {
		t.Fatalf("cleanupOnce after clearing teardownErr: %v", err)
	}
	if r.teardowns != 3 {
		t.Errorf("teardown attempts = %d, want 3 (retry once more, then succeed)", r.teardowns)
	}
	if err := b.cleanupOnce(); err != nil {
		t.Fatalf("cleanupOnce after success: %v", err)
	}
	if r.teardowns != 3 {
		t.Errorf("teardown attempts = %d, want 3 (no unmount after a successful release)", r.teardowns)
	}
}

// TestBuilder_RetainsWorkspaceCopyWhenMountOutlivesLoop asserts the workspace
// baseline copy is NOT force-removed on an unsuccessful build when a mount is still
// live, even if the loop device released. A failed unmount followed by a successful
// `losetup -d` clears LoopDevPath while the mount stays active; unlinking the
// backing file then would leave a live mount over a deleted file. The copy must be
// retained (removeCopies==0) until BOTH the loop and all mounts are released.
func TestBuilder_RetainsWorkspaceCopyWhenMountOutlivesLoop(t *testing.T) {
	defer saveBuilderSeams().restore()
	// Build fails (so the path is "unsuccessful"); unmount fails but detach succeeds,
	// so LoopDevPath clears while mountTeardown is retained.
	r := &builderRecorder{installErr: errors.New("boom"), teardownErr: errors.New("target is busy")}
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	buildErr := b.Build()
	if buildErr == nil {
		t.Fatal("expected the build to fail")
	}
	_ = b.Postprocess(buildErr)

	// Loop released (detach succeeded) but the mount is still live (teardown failed),
	// so the copy must be retained despite the unsuccessful build.
	if r.removeCopies != 0 {
		t.Errorf("workspace copy must be retained while a mount is still live, got removeCopies=%d", r.removeCopies)
	}
}

// TestBuilder_RemovesWorkspaceCopyWhenFullyReleased is the counterpart: on an
// unsuccessful build where BOTH the loop and all mounts released cleanly, the
// orphaned workspace copy IS force-removed exactly once.
func TestBuilder_RemovesWorkspaceCopyWhenFullyReleased(t *testing.T) {
	defer saveBuilderSeams().restore()
	r := &builderRecorder{installErr: errors.New("boom")} // clean teardown + detach
	b := installOverlayTestBuilder(t, r)

	if err := b.Preprocess(); err != nil {
		t.Fatalf("Preprocess: %v", err)
	}
	buildErr := b.Build()
	if buildErr == nil {
		t.Fatal("expected the build to fail")
	}
	_ = b.Postprocess(buildErr)

	if r.removeCopies != 1 {
		t.Errorf("workspace copy must be force-removed once when fully released, got removeCopies=%d", r.removeCopies)
	}
}

func TestBuilder_ImageVersionPrefersTemplateThenBaseline(t *testing.T) {
	b := &Builder{template: &config.ImageTemplate{Image: config.ImageInfo{Version: "2.5"}}}
	if got := b.imageVersion(); got != "2.5" {
		t.Errorf("version = %q, want template 2.5", got)
	}
	b.template.Image.Version = ""
	b.info = &BaselineInfo{Version: "24.04"}
	if got := b.imageVersion(); got != "24.04" {
		t.Errorf("version = %q, want baseline 24.04", got)
	}
	b.info = nil
	if got := b.imageVersion(); got != "overlay" {
		t.Errorf("version = %q, want fallback overlay", got)
	}
}

func TestNewBuilder_RejectsCreateMode(t *testing.T) {
	if _, err := NewBuilder(&config.ImageTemplate{}); err == nil {
		t.Fatal("expected NewBuilder to reject a non-overlay template")
	}
}

func TestOverlayArtifactTypeLabel(t *testing.T) {
	tests := []struct {
		name      string
		artifacts []config.ArtifactInfo
		want      string
	}{
		{"no artifacts defaults to RAW", nil, "RAW"},
		{"empty slice defaults to RAW", []config.ArtifactInfo{}, "RAW"},
		{"only raw", []config.ArtifactInfo{{Type: "raw"}}, "RAW"},
		{"single qcow2 uppercased", []config.ArtifactInfo{{Type: "qcow2"}}, "QCOW2"},
		{"multiple types joined in order", []config.ArtifactInfo{{Type: "qcow2"}, {Type: "raw"}}, "QCOW2, RAW"},
		{"empty type entries skipped", []config.ArtifactInfo{{Type: ""}, {Type: "vhd"}}, "VHD"},
		{"all empty type entries default to RAW", []config.ArtifactInfo{{Type: ""}, {Type: ""}}, "RAW"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpl := &config.ImageTemplate{Disk: config.DiskConfig{Artifacts: tt.artifacts}}
			if got := overlayArtifactTypeLabel(tmpl); got != tt.want {
				t.Errorf("overlayArtifactTypeLabel() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOverlayInspectReportPath(t *testing.T) {
	tests := []struct {
		name     string
		artifact string
		want     string
	}{
		{"raw image", "/wd/ubuntu/imagebuild/overlay/myimage-1.0.raw", "/wd/ubuntu/imagebuild/overlay/myimage-1.0" + overlayInspectReportSuffix},
		{"qcow2 image", "/out/img.qcow2", "/out/img" + overlayInspectReportSuffix},
		{"no extension", "/out/img", "/out/img" + overlayInspectReportSuffix},
		{"dotted name keeps all but final ext", "/out/img-24.04.raw", "/out/img-24.04" + overlayInspectReportSuffix},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := overlayInspectReportPath(tt.artifact); got != tt.want {
				t.Errorf("overlayInspectReportPath(%q) = %q, want %q", tt.artifact, got, tt.want)
			}
		})
	}
}

// TestInspectOverlayArtifact_EmptyPath confirms the inspection reporter rejects an
// empty artifact path up front rather than attempting to inspect or write.
func TestInspectOverlayArtifact_EmptyPath(t *testing.T) {
	if err := inspectOverlayArtifact("   "); err == nil {
		t.Fatal("expected error for empty artifact path, got nil")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The staged SBOM documents of a disk overlay are handed to emit, and their directory is removed
// afterwards, whether the emit succeeds or fails.
func TestBuilder_PostprocessRemovesTheStagedSBOMs(t *testing.T) {
	for name, emitErr := range map[string]error{"success": nil, "failure": errors.New("emit failed")} {
		t.Run(name, func(t *testing.T) {
			defer saveBuilderSeams().restore()
			r := &builderRecorder{emitErr: emitErr}
			b := installOverlayTestBuilder(t, r)

			stageDir := filepath.Join(t.TempDir(), "overlay-sbom-x")
			builderSBOMFn = func(*config.ImageTemplate, *BaselineInfo, string, *ResolutionPlan, *PreflightReport, string) (*overlaySBOMArtifacts, error) {
				if err := os.MkdirAll(stageDir, 0o700); err != nil {
					return nil, err
				}
				delta := filepath.Join(stageDir, overlayStagedDeltaName)
				if err := os.WriteFile(delta, []byte("{}"), 0o644); err != nil {
					return nil, err
				}
				return &overlaySBOMArtifacts{deltaPath: delta, stageDir: stageDir}, nil
			}
			emitted := ""
			inner := builderEmitFn
			builderEmitFn = func(tmpl *config.ImageTemplate, copyPath, version string, sbom *overlaySBOMArtifacts) (string, error) {
				// emit can still read what was staged
				if data, err := os.ReadFile(sbom.deltaPath); err != nil || string(data) != "{}" {
					t.Errorf("emit cannot read the staged SBOM: %q, %v", data, err)
				}
				emitted = sbom.deltaPath
				return inner(tmpl, copyPath, version, sbom)
			}

			if err := b.Preprocess(); err != nil {
				t.Fatal(err)
			}
			if err := b.Build(); err != nil {
				t.Fatal(err)
			}
			err := b.Postprocess(nil)
			if (err != nil) != (emitErr != nil) {
				t.Fatalf("Postprocess = %v, emit error = %v", err, emitErr)
			}
			if emitted == "" {
				t.Fatal("emit never ran")
			}
			if _, serr := os.Stat(stageDir); !os.IsNotExist(serr) {
				t.Errorf("the staged SBOMs were not removed: %v", serr)
			}
		})
	}
}
