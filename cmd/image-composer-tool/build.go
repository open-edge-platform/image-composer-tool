package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/cache"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/image/isomaker"
	"github.com/open-edge-platform/image-composer-tool/internal/oepinstaller"
	"github.com/open-edge-platform/image-composer-tool/internal/provider"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/azl"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/debian13"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/elxr"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/emt"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/rcd"
	"github.com/open-edge-platform/image-composer-tool/internal/provider/ubuntu"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/display"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
	"github.com/spf13/cobra"
)

// postProcessCleanupBudget bounds how long p.PostProcess (which is itself the
// build's cleanup — CleanupChrootEnv + gpg-agent stop) may take when the
// parent ctx has already been cancelled by a signal. Long enough to cover
// escalating umount across ~7 mounts plus losetup detach on ~5 partitions
// on the worst-observed path.
const postProcessCleanupBudget = 2 * time.Minute

// workspaceDirForResidualHint returns the configured work directory as a
// hint for the "check for leftovers here" line printed after a cancel. It is
// intentionally best-effort — when config resolution fails (very unusual,
// since the build has already progressed past initConfig) we return the
// literal string "<work-dir>" so the message is still readable.
func workspaceDirForResidualHint() string {
	if dir, err := config.WorkDir(); err == nil {
		return dir
	}
	return "<work-dir>"
}

// defaultWorkers is the default number of concurrent download workers from config
var defaultWorkers = config.DefaultGlobalConfig().Workers

// Build command flags
var (
	workers            int    = defaultWorkers
	cacheDir           string = "" // Empty means use config file value
	workDir            string = "" // Empty means use config file value
	dotFile            string = "" // Generate a dot file for the dependency graph
	systemPackagesOnly bool   = false
	noCache            bool   = false // --no-cache: build from scratch in fresh, unique cache/workspace dirs

	// Overlay-mode flags.
	inspectImage  bool   = false // --inspect: write a post-build inspection report to an artifact file (default off)
	cveCheck      bool   = false // --cve-check: enable CVE analysis from the CLI
	baselineImage string = ""    // --baseline-image: override baseline.source.path from the template

	// Composition override flags; each overrides the matching template field.
	diskStrategy string
	hostname     string
	httpProxy    string
	httpsProxy   string
	ftpProxy     string
	noProxy      string
	sshKeyFlags  []string // --ssh-authorized-key USER=FILE, repeatable
	// --replace-additional-file FINAL=FILE, repeatable
	replaceAdditionalFileFlags []string

	oepTokenFile string // --oep-installer-token-file: GitHub token for systemConfig.oepInstaller downloads
)

// createBuildCommand creates the build subcommand
func createBuildCommand() *cobra.Command {
	buildCmd := &cobra.Command{
		Use:   "build [flags] TEMPLATE_FILE",
		Short: "Build a Linux distribution image",
		Long: `Build a Linux distribution image based on the specified image template file.
The template file must be in YAML format following the image template schema.`,
		Args:              cobra.ExactArgs(1),
		RunE:              executeBuild,
		ValidArgsFunction: templateFileCompletion,
	}

	// Add flags
	buildCmd.Flags().IntVarP(&workers, "workers", "w", defaultWorkers,
		"Number of concurrent download workers, overrides config file value")
	buildCmd.Flags().StringVarP(&cacheDir, "cache-dir", "d", "",
		"Package cache directory")
	buildCmd.Flags().StringVar(&workDir, "work-dir", "",
		"Working directory for builds")
	buildCmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Enable verbose output")
	buildCmd.Flags().StringVarP(&dotFile, "dotfile", "f", "", "Generate a dot file for the dependency graph")
	buildCmd.Flags().BoolVar(&systemPackagesOnly, "system-packages-only", false, "When generating a dot graph, only include roots from SystemConfig.Packages")
	buildCmd.Flags().BoolVar(&noCache, "no-cache", false,
		"Build from scratch using fresh, unique cache and workspace directories that are removed after the build (the final image is copied to the configured workspace)")

	// Overlay-mode flags. --inspect defaults off; when set, the post-build
	// inspection report is written to an artifact file next to the emitted image
	// (same base name as the image artifact with a .inspect.txt extension), not
	// the console.
	buildCmd.Flags().BoolVar(&inspectImage, "inspect", false,
		"Write a post-build inspection report (partition layout, filesystem, bootloader, SBOM) of the overlay image to a .inspect.txt file alongside the emitted image in the build artifacts directory (default off; nothing is written and console output is unchanged when unset)")
	buildCmd.Flags().BoolVar(&cveCheck, "cve-check", false, "Enable CVE analysis of the built image")
	buildCmd.Flags().StringVar(&baselineImage, "baseline-image", "", "Override baseline.source.path from the template (overlay mode)")

	// Composition overrides for interactive use.
	buildCmd.Flags().StringVar(&diskStrategy, "disk-strategy", "",
		"Override disk.selectionPolicy.strategy (first, largest, fastest)")
	buildCmd.Flags().StringVar(&hostname, "hostname", "", "Override systemConfig.hostname")
	buildCmd.Flags().StringVar(&httpProxy, "http-proxy", "", "Override systemConfig.proxy.httpProxy")
	buildCmd.Flags().StringVar(&httpsProxy, "https-proxy", "", "Override systemConfig.proxy.httpsProxy")
	buildCmd.Flags().StringVar(&ftpProxy, "ftp-proxy", "", "Override systemConfig.proxy.ftpProxy")
	buildCmd.Flags().StringVar(&noProxy, "no-proxy", "", "Override systemConfig.proxy.noProxy (comma-separated)")
	buildCmd.Flags().StringArrayVar(&sshKeyFlags, "ssh-authorized-key", nil,
		"Add SSH public keys from FILE for an existing template user, as USER=FILE (repeatable)")
	buildCmd.Flags().StringArrayVar(&replaceAdditionalFileFlags, "replace-additional-file", nil,
		"Replace the host file of the systemConfig.additionalFiles entry installed at FINAL, as FINAL=FILE (repeatable). Does not add files")
	buildCmd.Flags().StringVar(&oepTokenFile, strings.TrimPrefix(oepinstaller.TokenFileFlag, "--"), "",
		"Read the GitHub token for systemConfig.oepInstaller downloads from FILE; takes precedence over "+
			oepinstaller.TokenEnv+", "+oepinstaller.TokenFileEnv+" and oep_installer.token_file")

	return buildCmd
}

// executeBuild handles the build command execution logic
func executeBuild(cmd *cobra.Command, args []string) error {
	// Parse command-line flags and override global config
	// Note: We update the global singleton with any overrides
	if cmd.Flags().Changed("workers") {
		currentConfig := config.Global()
		currentConfig.Workers = workers
		config.SetGlobal(currentConfig)
	}
	if cmd.Flags().Changed("cache-dir") {
		currentConfig := config.Global()
		currentConfig.CacheDir = cacheDir
		config.SetGlobal(currentConfig)
	}
	if cmd.Flags().Changed("work-dir") {
		currentConfig := config.Global()
		currentConfig.WorkDir = workDir
		config.SetGlobal(currentConfig)
	}
	oepinstaller.SetTokenFile(oepTokenFile)

	// When --no-cache is set, run the build in fresh, unique cache and workspace
	// directories so nothing is reused from previous builds, then remove them once the
	// build finishes. The final image is copied back to the configured workspace.
	var isolated *cache.Isolated
	if noCache {
		if cmd.Flags().Changed("cache-dir") || cmd.Flags().Changed("work-dir") {
			return fmt.Errorf("--no-cache cannot be combined with --cache-dir or --work-dir")
		}
		// Resolve absolute cache/work paths for the isolated setup — SetupIsolated
		// needs absolute paths to place the unique dirs adjacent to them. Keep the
		// raw (possibly relative) singleton values separately so the restore below
		// puts the singleton back exactly as the user configured it.
		resolvedCacheDir, err := config.CacheDir()
		if err != nil {
			return fmt.Errorf("resolving cache directory: %w", err)
		}
		resolvedWorkDir, err := config.WorkDir()
		if err != nil {
			return fmt.Errorf("resolving work directory: %w", err)
		}
		createdIsolated, cleanup, setupErr := cache.SetupIsolated(resolvedCacheDir, resolvedWorkDir)
		if setupErr != nil {
			return fmt.Errorf("setting up --no-cache directories: %w", setupErr)
		}
		// Point the build at the isolated directories via the config singleton (the same
		// mechanism --cache-dir/--work-dir use); restore the raw configured strings during
		// cleanup so a config file using relative paths is not silently converted to
		// absolute paths, and later code in this process never consults the removed dirs.
		currentConfig := config.Global()
		rawCacheDir, rawWorkDir := currentConfig.CacheDir, currentConfig.WorkDir
		currentConfig.CacheDir = createdIsolated.CacheDir
		currentConfig.WorkDir = createdIsolated.WorkDir
		config.SetGlobal(currentConfig)
		defer func() {
			restoredConfig := config.Global()
			restoredConfig.CacheDir = rawCacheDir
			restoredConfig.WorkDir = rawWorkDir
			config.SetGlobal(restoredConfig)
			cleanup()
		}()
		isolated = createdIsolated
	}

	// Wire the build to the ambient cancellation context (installed by main
	// via signal.NotifyContext). The shell layer's four spawn sites now use
	// this ctx to (a) put every child bash/sudo/tool in its own process group
	// and (b) SIGTERM the whole group on cancel — this is what turns Ctrl+C
	// from a leak-generator into cooperative teardown.
	//
	// cmd.Context() returns nil when the command is constructed for a unit
	// test rather than dispatched via Execute/ExecuteContext; fall back to
	// context.Background() so those tests don't panic on <-ctx.Done().
	parentCtx := cmd.Context()
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	// Derive a cancellable child ctx and bind it to the shell and run-scoped
	// layers so every spawned command (and pure-Go HTTP path such as
	// pkgfetcher's parallel downloads, which otherwise wedge the process after
	// SIGINT because http.Client.Get doesn't observe ctx) observes a signal
	// cancel. cancelCtx on return is plain context hygiene — no goroutine
	// depends on it.
	ctx, cancelCtx := context.WithCancel(parentCtx)
	defer cancelCtx()
	restoreShellCtx := shell.SetContext(ctx)
	defer restoreShellCtx()
	restoreRunCtx := runctx.SetContext(ctx)
	defer restoreRunCtx()

	// Install a per-build cleanup coordinator. Resources acquired during
	// PreProcess/BuildImage (chroot mounts, loop devices) register an
	// idempotent teardown here. On the normal unwind each resource is torn
	// down and unregistered by its own defer / PostProcess; the coordinator is
	// a synchronous backstop that reaps anything the structured unwind missed
	// (chiefly a signal-cancelled build's leaked mounts/loops).
	coord := runctx.New()
	runctx.Set(coord)
	defer runctx.Clear()

	// Backstop cleanup runs on return via defer, so it executes on the SAME
	// goroutine as the unwind — after PostProcess and every BuildImage-internal
	// loop-detach defer, but before the --no-cache workspace-removal defer
	// (registered earlier, so LIFO runs it later; loops are detached before
	// their backing files are deleted). Running it inline rather than from a
	// goroutine racing the unwind is what guarantees the coordinator and
	// PostProcess never operate on the same mount/loop concurrently: no
	// double-teardown log noise, and an accurate residual report.
	//
	// It fires only when a signal cancelled the build (parentCtx.Err() != nil).
	// On a normal build PostProcess + the loop-detach defers already reaped
	// everything and CleanupChrootEnv's coordinator entry is intentionally left
	// registered, so running it would just repeat that idempotent work — skip
	// it. coord.Run itself is idempotent, so pairing this with PostProcess's
	// own CleanupChrootEnv on the cancel path is safe: the second call no-ops.
	defer func() {
		if parentCtx.Err() == nil {
			return // normal-return path — structured unwind already reaped everything
		}
		log := logger.Logger()
		log.Warnf("build cancelled by signal (%v), running backstop cleanup", parentCtx.Err())
		residual := coord.Run(context.Background())
		if len(residual) == 0 {
			log.Infof("cleanup complete")
			return
		}
		log.Errorf("residual cleanup issues (%d):", len(residual))
		for _, item := range residual {
			log.Errorf("  - %s", item)
		}
		log.Warnf("some resources may still be held; consider running "+
			"'mount | grep %s' and 'losetup -l' to identify leftovers",
			workspaceDirForResidualHint())
	}()

	var buildErr error
	log := logger.Logger()

	// Check if template file is provided as first positional argument
	if len(args) < 1 {
		return fmt.Errorf("no template file provided, usage: image-composer-tool build [flags] TEMPLATE_FILE")
	}
	templateFile := args[0]

	// get start time
	startTime := time.Now()

	// Load user template and merge with default configuration
	template, err := config.LoadAndMergeTemplate(templateFile)
	if err != nil {
		return fmt.Errorf("loading and merging template: %v", err)
	}
	template.DotSystemOnly = systemPackagesOnly

	// Apply overlay-mode CLI flags onto the loaded template. CLI values take
	// precedence over template values.
	if err := applyOverlayFlagOverrides(cmd, template); err != nil {
		return err
	}
	if err := applyCompositionFlagOverrides(cmd, template); err != nil {
		return err
	}

	// assign start time to storage
	template.StartBuildTimeline(startTime)

	if dotFile != "" {
		dotFilePath, err := filepath.Abs(dotFile)
		if err != nil {
			return fmt.Errorf("resolving dotfile path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(dotFilePath), 0755); err != nil {
			return fmt.Errorf("preparing dotfile directory: %w", err)
		}
		template.DotFilePath = dotFilePath
		log.Infof("Dependency graph will be written to %s", dotFilePath)
	}

	// For ISO builds, validate prerequisites (e.g., live-installer binary)
	// before starting expensive provider init and package downloads.
	if template.Target.ImageType == "iso" {
		if err := validateISOInputs(template); err != nil {
			return fmt.Errorf("ISO prerequisites check failed: %w", err)
		}
	}

	p, err := initProvider(template.Target.OS, template.Target.Dist, template.Target.Arch)
	if err != nil {
		buildErr = fmt.Errorf("initializing provider failed: %v", err)
		goto post
	}

	// Reject an overlay-mode template on a create-only provider before any work
	// starts. A provider without an overlay branch would silently fall through to
	// the create-mode pipeline, and template merging has already stripped the
	// create-mode default package set from an overlay template (the baseline is
	// expected to supply it) — so the build would either fail deep inside the
	// image-assembly stages or emit an image missing its base toolchain, with the
	// baseline never read at all. Fail here with an actionable message instead.
	if template.IsOverlayMode() &&
		!provider.SupportsOverlay(p, template.Target.Dist, template.Target.Arch) {
		buildErr = fmt.Errorf("overlay mode (baseline.mode: %q) is not supported for target %s/%s/%s: "+
			"this provider only supports create-mode builds; remove the baseline and overlayPolicy "+
			"sections to build from scratch, or target a provider with overlay support",
			config.BaselineModeOverlay, template.Target.OS, template.Target.Dist, template.Target.Arch)
		goto post
	}

	if err := p.PreProcess(template); err != nil {
		buildErr = fmt.Errorf("pre-processing failed: %v", err)
		goto post
	}

	template.StartPureImageBuildTimer()
	if err := p.BuildImage(template); err != nil {
		buildErr = fmt.Errorf("image build failed: %v", err)
		goto post
	}

post:

	if p != nil {
		// PostProcess is itself the build's cleanup: CleanupChrootEnv + gpg-agent
		// stop + repo-config restore. Running it under a cancelled parent ctx
		// would defeat the purpose — every shell.ExecCmd inside PostProcess would
		// fail-fast with context.Canceled.
		//
		// Bind a detached, timeout-only ctx ONLY on the signal-cancel path so
		// cleanup still completes when the ambient ctx is already dead. On a
		// normal build the ambient ctx is live, so PostProcess runs under it with
		// NO artificial cap: some providers (overlay) do their heavy artifact
		// conversion and compression inside PostProcess, and a multi-GB image can
		// legitimately take far longer than postProcessCleanupBudget — capping it
		// there would SIGTERM the compressor mid-stream and fail an otherwise
		// successful build.
		var postErr error
		if parentCtx.Err() != nil {
			postCtx, postCancel := context.WithTimeout(context.Background(), postProcessCleanupBudget)
			restorePostShell := shell.SetContext(postCtx)
			restorePostRun := runctx.SetContext(postCtx)
			postErr = p.PostProcess(template, buildErr)
			restorePostRun()
			restorePostShell()
			postCancel()
		} else {
			postErr = p.PostProcess(template, buildErr)
		}
		// Some providers' PostProcess (azl, emt, rcd) return the exact buildErr value
		// they were handed back to the caller once cleanup succeeded. Relabelling that
		// as "post-processing failed" would misattribute the original build failure to
		// cleanup, so suppress only that passthrough. The comparison is by identity,
		// NOT errors.Is: overlay.Builder.Postprocess returns errors.Join(buildErr,
		// cleanupErr) when cleanup fails after a failed build, and errors.Is would walk
		// that joined tree, match buildErr and silently drop the cleanup failure —
		// hiding a leaked mount/loop device. Identity matches the passthrough exactly
		// while still surfacing any error the provider added to buildErr.
		if postErr != nil && postErr != buildErr { //nolint:errorlint // identity is intentional; see above
			// In --no-cache mode the deferred cleanup would otherwise remove the unique
			// workspace on return, discarding a successfully built image. Preserve it so
			// the image (and any state needed for recovery) survives a PostProcess failure.
			if isolated != nil {
				isolated.KeepWorkspace()
			}
			return fmt.Errorf("post-processing failed: %w", postErr)
		}
	}

	// Surface signal cancellation as a distinct error so main can map it to
	// the conventional exit code (130). Return AFTER PostProcess so any
	// remaining registered cleanup — the deferred coordinator backstop and the
	// isolated --no-cache workspace cleanup defer — still run on the way out.
	if parentCtx.Err() != nil {
		return fmt.Errorf("build cancelled: %w", parentCtx.Err())
	}

	if buildErr == nil {
		// For --no-cache, copy the freshly built image out of the temporary workspace before
		// reporting success: a copy-out failure is a build failure and must not be logged as a
		// completed build. The deferred cleanup removes the temporary workspace on return.
		if isolated != nil {
			providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
			if err := isolated.PreserveOutput(providerId, template.GetSystemConfigName()); err != nil {
				isolated.KeepWorkspace()
				return fmt.Errorf("preserving --no-cache build output: %w", err)
			}
		}

		// The build ran as root, so the output directory and image/SBOM inside it are
		// owned by root:root and unreadable to the user who invoked `sudo`. Hand ownership
		// of the artifact directory (and the path leading to it) back to that user so they
		// can read/remove their own build output without root. This targets only the final
		// artifact tree — the sibling chroot trees stay root-owned. Best-effort: a chown
		// failure is logged but does not fail an otherwise successful build.
		//
		// In --no-cache mode the artifacts were just copied into the configured workspace
		// (originalWorkDir); chown that copy, not the temporary workspace that cleanup removes.
		chownWorkDir, workDirErr := config.WorkDir()
		if isolated != nil {
			chownWorkDir, workDirErr = isolated.OutputWorkDir(), nil
		}
		if workDirErr != nil {
			log.Warnf("skipping artifact ownership restore: resolving work directory: %v", workDirErr)
		} else {
			providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
			imageBuildDir := filepath.Join(chownWorkDir, providerId, "imagebuild", template.GetSystemConfigName())
			if err := system.ChownArtifactsToSudoUser(chownWorkDir, imageBuildDir); err != nil {
				log.Warnf("could not fully restore build artifact ownership to invoking user: %v", err)
			}
		}

		// Also hand back the temp directory, which the root build populated with GPG
		// keys and decompressed metadata — inert scratch the user should be able to
		// delete without root. Unlike the workspace it holds no extracted rootfs, so a
		// full recursive chown is safe. The cache directory is intentionally LEFT
		// root-owned: it persists across builds for reuse, and later root builds would
		// recreate root-owned files inside it anyway.
		//
		// This runs in --no-cache mode too: SetupIsolated only makes the cache and
		// workspace unique, not config.TempDir(), so a root --no-cache build still
		// populates the shared temp dir and its cleanup does not remove it. Skipping the
		// chown there would strand root-owned temp content the user cannot delete.
		//
		// config.TempDir() returns the configured temp dir (default ./tmp) as-is, or the
		// system temp dir when temp_dir is left empty; ChownDirTreeToSudoUser refuses the
		// latter, so an empty temp_dir safely no-ops rather than chowning /tmp. Resolve to
		// an absolute path for that guard to apply.
		tempDirPath, err := filepath.Abs(config.TempDir())
		if err != nil {
			log.Warnf("skipping temp ownership restore: resolving temp directory: %v", err)
		} else if err := system.ChownDirTreeToSudoUser(tempDirPath); err != nil {
			log.Warnf("could not fully restore temp directory ownership to invoking user: %v", err)
		}

		log.Info("image build completed successfully")
		template.MarkBuildFinished()
		// Overlay builds do not run through the create-mode stages that populate the
		// build timers, so the create-mode timing table would be all zeros; the
		// overlay provider prints its own per-stage table in postprocess instead.
		if !template.IsOverlayMode() {
			displayImageBuildTiming(template.Target.ImageType, template)
		}
	} else {
		// Avoid logging the full error chain to prevent potential leakage of sensitive data.
		// Log only the error type/category to aid debugging without exposing sensitive details.
		log.Errorf("image build failed (error type: %T)", buildErr)
	}

	return buildErr
}

// applyOverlayFlagOverrides applies the overlay-mode CLI flags onto the loaded
// template. CLI values take precedence over template values. The inspection
// toggle has no YAML representation (it is a yaml:"-" field), so the CLI is its
// only source; --baseline-image overrides baseline.source.path.
func applyOverlayFlagOverrides(cmd *cobra.Command, template *config.ImageTemplate) error {
	// Inspection defaults off; --inspect opts in to writing the report to an
	// artifact file (never to the console).
	template.InspectEnabled = inspectImage

	// --cve-check is accepted by the parser (so it appears in --help and stays a
	// stable CLI surface) but the CVE analysis engine does not exist yet. Fail
	// clearly rather than silently ignoring the flag, until that engine lands.
	if cveCheck {
		return fmt.Errorf("--cve-check is not yet implemented")
	}

	// --baseline-image overrides baseline.source.path. Enforce overlay mode
	// explicitly (not just non-nil source) to match the flag's documented behavior.
	// Clearing URL keeps the "exactly one of path/url" invariant that
	// BaselineSource.Validate enforces (NewIngestor re-validates downstream).
	if cmd.Flags().Changed("baseline-image") {
		if !template.IsOverlayMode() {
			return fmt.Errorf("--baseline-image requires an overlay-mode template (baseline.mode must be %q)", config.BaselineModeOverlay)
		}
		// IsOverlayMode only guarantees Baseline is non-nil; the normal load path
		// also validates Source != nil, but a programmatically-built template may
		// omit it. Materialize an empty source so the override can't panic.
		if template.Baseline.Source == nil {
			template.Baseline.Source = &config.BaselineSource{}
		}
		template.Baseline.Source.Path = baselineImage
		template.Baseline.Source.URL = ""
		if err := template.Baseline.Source.Validate(); err != nil {
			return fmt.Errorf("invalid --baseline-image override: %w", err)
		}
		logger.Logger().Infof("Overriding baseline image path with %s", baselineImage)
	}
	return nil
}

// proxyFlagOverride returns a pointer to value only when the flag was set on
// the command line, so an explicit empty value (for example an empty --no-proxy)
// can clear a template setting while an unset flag leaves it alone.
func proxyFlagOverride(cmd *cobra.Command, name string, value *string) *string {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	v := *value
	return &v
}

// applyCompositionFlagOverrides applies the composition override flags. CLI
// values take precedence over template values; unset flags change nothing.
func applyCompositionFlagOverrides(cmd *cobra.Command, template *config.ImageTemplate) error {
	overrides := config.CompositionOverrides{
		DiskStrategy: diskStrategy,
		Hostname:     hostname,
		Proxy: config.ProxyOverrides{
			HTTPProxy:  proxyFlagOverride(cmd, "http-proxy", &httpProxy),
			HTTPSProxy: proxyFlagOverride(cmd, "https-proxy", &httpsProxy),
			FTPProxy:   proxyFlagOverride(cmd, "ftp-proxy", &ftpProxy),
			NoProxy:    proxyFlagOverride(cmd, "no-proxy", &noProxy),
		},
	}
	for _, flag := range sshKeyFlags {
		user, file, ok := strings.Cut(flag, "=")
		if !ok || user == "" || file == "" {
			return fmt.Errorf("invalid --ssh-authorized-key %q: expected USER=FILE", flag)
		}
		overrides.SSHKeys = append(overrides.SSHKeys, config.SSHKeyOverride{User: user, File: file})
	}
	for _, flag := range replaceAdditionalFileFlags {
		final, file, ok := strings.Cut(flag, "=")
		if !ok || final == "" || file == "" {
			return fmt.Errorf("invalid --replace-additional-file %q: expected FINAL=FILE", flag)
		}
		overrides.AdditionalFileReplacements = append(overrides.AdditionalFileReplacements,
			config.AdditionalFileReplacement{Final: final, Local: file})
	}
	if err := template.ApplyCompositionOverrides(overrides); err != nil {
		return fmt.Errorf("invalid command-line override: %w", err)
	}
	return nil
}

func displayImageBuildTiming(imageType string, template *config.ImageTemplate) {
	startToDownloadImagePkgsDuration := template.GetDurationStartToDownloadImagePkgs()
	chrootPkgDownloadDuration := template.GetChrootPkgDownloadDuration()
	downloadImagePkgsToPureBuildDuration := template.GetDurationDownloadImagePkgsToPureBuild()
	pureImageBuildDuration := template.GetPureImageBuildDuration()
	downloadImagePkgsDuration := template.GetDownloadImagePkgsDuration()
	convertImageDuration := template.GetConvertImageDuration()
	convertImageFileToFinishDuration := template.GetDurationConvertImageFileToFinish()
	display.PrintImageBuildingTiming(
		imageType,
		startToDownloadImagePkgsDuration,
		downloadImagePkgsDuration,
		chrootPkgDownloadDuration,
		downloadImagePkgsToPureBuildDuration,
		pureImageBuildDuration,
		convertImageDuration,
		convertImageFileToFinishDuration,
	)
}

// initProvider is the seam executeBuild resolves its provider through. It points
// at InitProvider in production; tests substitute a fake so the phases that run
// before any provider work — notably the overlay-capability gate — are
// exercisable without the network and disk I/O the real Init performs.
var initProvider = InitProvider

func InitProvider(os, dist, arch string) (provider.Provider, error) {
	var p provider.Provider
	switch os {
	case azl.OsName:
		if err := azl.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering azl provider failed: %v", err)
		}
	case debian13.OsName:
		if err := debian13.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering debian13 provider failed: %v", err)
		}
	case emt.OsName:
		if err := emt.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering emt provider failed: %v", err)
		}
	case elxr.OsName:
		if err := elxr.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering elxr provider failed: %v", err)
		}
	case ubuntu.OsName:
		if err := ubuntu.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering ubuntu provider failed: %v", err)
		}
	case rcd.OsName:
		if err := rcd.Register(os, dist, arch); err != nil {
			return nil, fmt.Errorf("registering rcd provider failed: %v", err)
		}
	default:
		return nil, fmt.Errorf("unsupported provider: %s", os)
	}
	providerId := system.GetProviderId(os, dist, arch)
	p, ok := provider.Get(providerId)
	if !ok {
		return nil, fmt.Errorf("provider not found for %s %s %s", os, dist, arch)
	}
	return p, p.Init(dist, arch)
}

// templateFileCompletion helps with suggesting YAML files for template file argument
func templateFileCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return []string{"*.yml", "*.yaml"}, cobra.ShellCompDirectiveFilterFileExt
}

// validateISOInputs checks what an ISO build needs before it starts. An ISO overlay
// reuses the baseline ISO's own installer, so it has no live-installer or initrd to
// check; the files its template names still have to exist, or they would be dropped
// with only a warning.
func validateISOInputs(template *config.ImageTemplate) error {
	if template.IsISOOverlay() {
		return isomaker.ValidateAdditionalFiles(template)
	}
	return isomaker.ValidateISOPrerequisites(template)
}
