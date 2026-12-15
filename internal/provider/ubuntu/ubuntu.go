package ubuntu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/chroot"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/image/fitmaker"
	"github.com/open-edge-platform/image-composer-tool/internal/image/initrdmaker"
	"github.com/open-edge-platform/image-composer-tool/internal/image/isomaker"
	"github.com/open-edge-platform/image-composer-tool/internal/image/overlay"
	"github.com/open-edge-platform/image-composer-tool/internal/image/rawmaker"
	"github.com/open-edge-platform/image-composer-tool/internal/image/wsl2maker"
	"github.com/open-edge-platform/image-composer-tool/internal/oepinstaller"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
	"github.com/open-edge-platform/image-composer-tool/internal/provider"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/display"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
)

// DEB: https://deb.debian.org/debian/dists/bookworm/main/binary-amd64/Packages.gz
// DEB Download Path: https://deb.debian.org/debian/pool/main/0/0ad/0ad_0.0.26-3_amd64.deb
const (
	OsName = "ubuntu"
)

var log = logger.Logger()

// ubuntu implements provider.Provider
type ubuntu struct {
	repoCfgs  []debutils.RepoConfig
	chrootEnv chroot.ChrootEnvInterface
	// overlayBuilder holds the overlay-mode build lifecycle when the template is
	// in overlay mode. It is created in PreProcess and reused across BuildImage and
	// PostProcess so the single baseline mount spans all three phases. It is nil for
	// ordinary create-mode builds, which take the unchanged maker path.
	overlayBuilder *overlay.Builder
}

func Register(targetOs, targetDist, targetArch string) error {
	chrootEnv, err := chroot.NewChrootEnv(targetOs, targetDist, targetArch)
	if err != nil {
		return fmt.Errorf("failed to inject chroot dependency: %w", err)
	}
	provider.Register(&ubuntu{
		chrootEnv: chrootEnv,
	}, targetDist, targetArch)

	return nil
}

// Name returns the unique name of the provider
func (p *ubuntu) Name(dist, arch string) string {
	return system.GetProviderId(OsName, dist, arch)
}

// SupportsOverlay implements provider.OverlayCapable: every Ubuntu target routes
// overlay-mode templates through the overlay pipeline (see overlayPreProcess,
// overlayBuildImage and overlayPostProcess).
func (p *ubuntu) SupportsOverlay(_, _ string) bool {
	return true
}

// Init will initialize the provider, fetching repo configuration
func (p *ubuntu) Init(dist, arch string) error {

	//todo: need to correct of how to get the arch once finalized
	if arch == "x86_64" {
		arch = "amd64"
	}
	if arch == "aarch64" {
		arch = "arm64"
	}

	cfgs, err := loadRepoConfig(dist, "", arch)
	if err != nil {
		log.Errorf("Parsing repo config failed: %v", err)
		return err
	}
	p.repoCfgs = cfgs

	log.Infof("Initialized ubuntu provider with %d repositories", len(cfgs))
	for i, cfg := range cfgs {
		log.Infof("Repository %d: name=%s, package list url=%s, package download url=%s",
			i+1, cfg.Name, cfg.PkgList, cfg.PkgPrefix)
	}
	return nil
}

func (p *ubuntu) PreProcess(template *config.ImageTemplate) error {
	// Overlay mode takes a separate, baseline-driven pipeline that keeps a single
	// mount lifecycle open across preprocess and build; create mode falls through
	// to the unchanged package-download + chroot-init flow below.
	if template.IsOverlayMode() {
		return p.overlayPreProcess(template)
	}

	oepOutput, err := applyOEPInstaller(template)
	if err != nil {
		return err
	}
	// Apply the OEP Installer's apt preferences when resolving packages; PostProcess
	// clears them when the build ends.
	debutils.ConfigurePins(oepinstaller.Pins(oepOutput))

	// Generate apt sources file from packageRepositories
	if err := template.GenerateAptSourcesFromRepositories(); err != nil {
		return fmt.Errorf("failed to generate apt sources from repositories: %w", err)
	}

	if err := p.installHostDependency(); err != nil {
		return fmt.Errorf("failed to install host dependencies: %w", err)
	}

	template.StartDownloadImagePkgsTimer()
	if err := p.downloadImagePkgs(template); err != nil {
		template.FinishDownloadImagePkgsTimer()
		return fmt.Errorf("failed to download image packages: %w", err)
	}
	template.FinishDownloadImagePkgsTimer()
	if oepOutput != nil {
		if err := oepinstaller.CheckKernel(oepOutput, resolvedKernelImages(template.FullPkgListBom)); err != nil {
			return fmt.Errorf("systemConfig.oepInstaller: %w", err)
		}
	}
	if templateAwareChrootEnv, ok := p.chrootEnv.(interface{ SetBuildTemplate(*config.ImageTemplate) }); ok {
		templateAwareChrootEnv.SetBuildTemplate(template)
	}

	if err := p.chrootEnv.InitChrootEnv(template.Target.OS,
		template.Target.Dist, template.Target.Arch); err != nil {
		return fmt.Errorf("failed to initialize chroot environment: %w", err)
	}
	return nil
}

func (p *ubuntu) BuildImage(template *config.ImageTemplate) error {
	if template == nil {
		return fmt.Errorf("template cannot be nil")
	}

	if template.IsOverlayMode() {
		return p.overlayBuildImage(template)
	}

	log.Infof("Building image: %s", template.GetImageName())

	// Create makers with template when needed
	switch template.Target.ImageType {
	case "raw":
		return p.buildRawImage(template)
	case "img":
		return p.buildInitrdImage(template)
	case "fit":
		return p.buildFitImage(template)
	case "iso":
		return p.buildIsoImage(template)
	case "wsl2":
		return p.buildWslImage(template)
	default:
		return fmt.Errorf("unsupported image type: %s", template.Target.ImageType)
	}
}

func (p *ubuntu) buildWslImage(template *config.ImageTemplate) error {
	maker, err := wsl2maker.NewWSL2Maker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("failed to create WSL2 maker: %w", err)
	}
	if err := maker.Init(); err != nil {
		return fmt.Errorf("failed to initialize WSL2 maker: %w", err)
	}
	return maker.BuildWSL2Image()
}

func (p *ubuntu) buildRawImage(template *config.ImageTemplate) error {
	// Create RawMaker with template (dependency injection)
	rawMaker, err := rawmaker.NewRawMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("failed to create raw maker: %w", err)
	}

	// Use the maker
	if err := rawMaker.Init(); err != nil {
		return fmt.Errorf("failed to initialize raw maker: %w", err)
	}

	if err := rawMaker.BuildRawImage(); err != nil {
		return err
	}

	// Display summary after build completes (loop device detached, files accessible)
	// Construct the actual image build directory path (on host, not in chroot)
	globalWorkDir, err := config.WorkDir()
	if err != nil {
		return fmt.Errorf("failed to get work directory: %w", err)
	}
	providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
	imageBuildDir := filepath.Join(globalWorkDir, providerId, "imagebuild", template.GetSystemConfigName())

	displayImageArtifacts(imageBuildDir, "RAW")

	return nil
}

func (p *ubuntu) buildInitrdImage(template *config.ImageTemplate) error {
	// Create InitrdMaker with template (dependency injection)
	initrdMaker, err := initrdmaker.NewInitrdMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("failed to create initrd maker: %w", err)
	}

	// Use the maker
	if err := initrdMaker.Init(); err != nil {
		return fmt.Errorf("failed to initialize initrd image maker: %w", err)
	}
	if err := initrdMaker.BuildInitrdImage(); err != nil {
		return fmt.Errorf("failed to build initrd image: %w", err)
	}
	if err := initrdMaker.CleanInitrdRootfs(); err != nil {
		return fmt.Errorf("failed to clean initrd rootfs: %w", err)
	}

	globalWorkDir, err := config.WorkDir()
	if err != nil {
		return fmt.Errorf("failed to get work directory: %w", err)
	}
	providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
	imageBuildDir := filepath.Join(globalWorkDir, providerId, "imagebuild", template.GetSystemConfigName())

	displayImageArtifacts(imageBuildDir, "IMG")

	return nil
}

func (p *ubuntu) buildFitImage(template *config.ImageTemplate) error {
	// Create FitMaker with template (dependency injection)
	fitMaker, err := fitmaker.NewFitMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("failed to create fit maker: %w", err)
	}

	// Use the maker
	if err := fitMaker.Init(); err != nil {
		return fmt.Errorf("failed to initialize fit image maker: %w", err)
	}
	if err := fitMaker.BuildFitImage(); err != nil {
		return fmt.Errorf("failed to build fit image: %w", err)
	}
	if err := fitMaker.CleanFitRootfs(); err != nil {
		return fmt.Errorf("failed to clean fit rootfs: %w", err)
	}

	globalWorkDir, err := config.WorkDir()
	if err != nil {
		return fmt.Errorf("failed to get work directory: %w", err)
	}
	providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
	imageBuildDir := filepath.Join(globalWorkDir, providerId, "imagebuild", template.GetSystemConfigName())

	displayImageArtifacts(imageBuildDir, "FIT")

	return nil
}

func (p *ubuntu) buildIsoImage(template *config.ImageTemplate) error {
	// Create IsoMaker with template (dependency injection)
	isoMaker, err := isomaker.NewIsoMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("failed to create iso maker: %w", err)
	}

	// Use the maker
	if err := isoMaker.Init(); err != nil {
		return fmt.Errorf("failed to initialize iso maker: %w", err)
	}

	if err := isoMaker.BuildIsoImage(); err != nil {
		return err
	}

	globalWorkDir, err := config.WorkDir()
	if err != nil {
		return fmt.Errorf("failed to get work directory: %w", err)
	}
	providerId := system.GetProviderId(template.Target.OS, template.Target.Dist, template.Target.Arch)
	imageBuildDir := filepath.Join(globalWorkDir, providerId, "imagebuild", template.GetSystemConfigName())

	displayImageArtifacts(imageBuildDir, "ISO")

	return nil
}

func (p *ubuntu) PostProcess(template *config.ImageTemplate, err error) error {
	// The pins are process-wide; they must not outlive the build that set them.
	defer debutils.ConfigurePins(nil)
	if template.IsOverlayMode() {
		return p.overlayPostProcess(template, err)
	}

	if err := p.chrootEnv.CleanupChrootEnv(template.Target.OS,
		template.Target.Dist, template.Target.Arch); err != nil {
		return fmt.Errorf("failed to cleanup chroot environment: %w", err)
	}
	return nil
}

// overlayPreProcess runs the overlay-mode preprocess phase: it creates the overlay
// Builder (which gates on overlay mode) and runs its Preprocess, which copies and
// mounts the baseline, inspects it, resolves the requested packages, and runs the
// preflight policy gate. The Builder is retained on the provider so BuildImage and
// PostProcess reuse the same open mount lifecycle.
func (p *ubuntu) overlayPreProcess(template *config.ImageTemplate) error {
	builder, err := overlay.NewBuilder(template)
	if err != nil {
		return fmt.Errorf("failed to create overlay builder: %w", err)
	}
	p.overlayBuilder = builder

	if err := builder.Preprocess(); err != nil {
		return fmt.Errorf("overlay pre-processing failed: %w", err)
	}
	return nil
}

// overlayBuildImage runs the overlay-mode build phase against the baseline mounted
// in preprocess: install the approved package plan, regenerate the initramfs for
// added packages (never the bootloader), and apply any grow-only resize.
func (p *ubuntu) overlayBuildImage(template *config.ImageTemplate) error {
	if p.overlayBuilder == nil {
		return fmt.Errorf("overlay build invoked without a preprocessed overlay builder")
	}
	log.Infof("Building overlay image: %s", template.GetImageName())
	if err := p.overlayBuilder.Build(); err != nil {
		return err
	}
	return nil
}

// overlayPostProcess runs the overlay-mode postprocess phase: generate the SBOM,
// emit the final RAW artifact, and ALWAYS unmount/detach the baseline. buildErr is
// threaded in so a failed build still triggers the full cleanup chain. When
// preprocess never created a builder (it failed early), there is nothing to clean.
func (p *ubuntu) overlayPostProcess(template *config.ImageTemplate, buildErr error) error {
	if p.overlayBuilder == nil {
		return nil
	}
	// Clear the retained builder once postprocess has run (success or failure) so it
	// cannot be accidentally reused across builds and its retained state (paths,
	// plan, report, mount lifecycle) can be garbage-collected promptly.
	builder := p.overlayBuilder
	defer func() { p.overlayBuilder = nil }()
	if err := builder.Postprocess(buildErr); err != nil {
		return fmt.Errorf("overlay post-processing failed: %w", err)
	}

	// The overlay pipeline does not run through the create-mode maker/chroot stages
	// that populate the template build timers, so print the overlay's own per-stage
	// timing table. Only on a clean build — a failed run's partial timings would be
	// misleading. The generic build-timing table (all zeros for overlay) is skipped
	// upstream in the same success path.
	if buildErr == nil {
		printOverlayTiming(builder.Timings())
	}
	return nil
}

// printOverlayTiming renders the overlay Builder's per-stage timings as a timing
// table. It is a no-op when no stages were recorded.
func printOverlayTiming(timings []overlay.StageTiming) {
	if len(timings) == 0 {
		return
	}
	rows := make([]display.TimingRow, 0, len(timings))
	for _, t := range timings {
		rows = append(rows, display.TimingRow{Stage: t.Stage, Duration: t.Duration})
	}
	display.PrintTimingTable("Overlay Build Timings", rows)
}

func (p *ubuntu) installHostDependency() error {
	var dependencyInfo = map[string]string{
		"mmdebstrap":        "mmdebstrap",             // For the chroot env build
		"arch-test":         "arch-test",              // Required by mmdebstrap for foreign-architecture bootstrap
		"qemu-user":         system.QemuUserPackage(), // For cross-architecture binary execution support (qemu-user-binfmt on Ubuntu 26.04+)
		"update-binfmts":    "binfmt-support",         // For registering qemu-user with the kernel
		"mkfs.fat":          "dosfstools",             // For the FAT32 boot partition creation
		"mformat":           "mtools",                 // For writing files to FAT32 partition
		"xorriso":           "xorriso",                // For ISO image creation
		"qemu-img":          "qemu-utils",             // For image file format conversion
		"ukify":             "systemd-ukify",          // For the UKI image creation
		"grub-mkimage":      "grub-common",            // For ISO image UEFI Grub binary creation
		"veritysetup":       "cryptsetup",             // For the veritysetup command
		"sbsign":            "sbsigntool",             // For the UKI image creation
		"ubuntu-keyring":    "ubuntu-keyring",         // For Ubuntu repository GPG keys
		"bootctl":           "systemd-boot-efi",       // For bootctl on Ubuntu hosts
		"dpkg-scanpackages": "dpkg-dev",               // For DEB repository metadata creation
	}
	hostPkgManager, err := system.GetHostOsPkgManager()
	if err != nil {
		return fmt.Errorf("failed to get host package manager: %w", err)
	}

	pkgListRefreshAttempted := false
	for cmd, pkg := range dependencyInfo {
		cmdExist, err := shell.IsCommandExist(cmd, shell.HostPath)
		if err != nil {
			return fmt.Errorf("failed to check command %s existence: %w", cmd, err)
		}
		if !cmdExist {
			if hostPkgManager == "apt" && !pkgListRefreshAttempted {
				// A stale package list makes apt request files the mirrors no longer serve (404).
				if output, err := shell.ExecCmdWithStream(hostPkgManager+" update", true, shell.HostPath, nil); err != nil {
					log.Warnf("failed to refresh the host package list: %v\n%s", err, output)
				}
				pkgListRefreshAttempted = true
			}
			cmdStr := fmt.Sprintf("%s install -y %s", hostPkgManager, pkg)
			if output, err := shell.ExecCmdWithStream(cmdStr, true, shell.HostPath, nil); err != nil {
				log.Errorf("%s output while installing host dependency %s:\n%s", hostPkgManager, pkg, output)
				return fmt.Errorf("failed to install host dependency %s: %w", pkg, err)
			}
			log.Debugf("Installed host dependency: %s", pkg)
		} else {
			log.Debugf("Host dependency %s is already installed", pkg)
		}
	}
	return nil
}

func (p *ubuntu) downloadImagePkgs(template *config.ImageTemplate) error {
	if err := p.chrootEnv.UpdateSystemPkgs(template); err != nil {
		return fmt.Errorf("failed to update system packages: %w", err)
	}
	pkgList := template.GetPackages()
	pkgSources := template.GetPackageSourceMap()
	providerId := p.Name(template.Target.Dist, template.Target.Arch)
	globalCache, err := config.CacheDir()
	if err != nil {
		return fmt.Errorf("failed to get global cache dir: %w", err)
	}
	pkgCacheDir := filepath.Join(globalCache, "pkgCache", providerId)

	// Configure multiple repositories
	if len(p.repoCfgs) == 0 {
		return fmt.Errorf("no repository configurations available")
	}

	// Get user repositories from template
	userRepos := template.GetPackageRepositories()

	// Build user repository configurations and add them to the list
	arch := p.repoCfgs[0].Arch
	userRepoList := buildUserRepoList(userRepos)

	// Build user repo configs and add to the provider repos
	if len(userRepoList) > 0 {
		userRepoCfgs, err := debutils.BuildRepoConfigs(userRepoList, arch)
		if err != nil {
			log.Warnf("Failed to build user repo configs: %v", err)
		} else {
			p.repoCfgs = append(p.repoCfgs, userRepoCfgs...)
			log.Infof("Added %d user repositories to configuration", len(userRepoCfgs))
		}
	}

	// Set up all repositories for debutils
	debutils.RepoCfgs = p.repoCfgs

	// Set up primary repository for backward compatibility with existing code
	primaryRepo := p.repoCfgs[0]
	debutils.RepoCfg = primaryRepo
	debutils.GzHref = primaryRepo.PkgList
	debutils.Architecture = primaryRepo.Arch
	debutils.UserRepo = userRepos

	log.Infof("Configured %d repositories for package download", len(p.repoCfgs))
	for i, cfg := range p.repoCfgs {
		log.Infof("Repository %d: name=%s, package list url=%s, package download url=%s, priority=%d",
			i+1, cfg.Name, cfg.PkgList, cfg.PkgPrefix, cfg.Priority)
	}

	debutils.ConfigureKernelSelection(template.GetKernelPackages(), template.GetKernel().Version)
	defer debutils.ConfigureKernelSelection(nil, "")

	fullPkgList, fullPkgListBom, err := debutils.DownloadPackagesComplete(pkgList, pkgCacheDir, template.DotFilePath, pkgSources, template.DotSystemOnly)
	if err != nil {
		return fmt.Errorf("failed to download packages: %w", err)
	}
	template.FullPkgList = fullPkgList
	template.FullPkgListBom = fullPkgListBom
	// Narrow a kernel glob to the concrete package selected during download so the
	// install step (including an installer ISO's separate process) installs only it.
	template.ResolvedKernelPackages = debutils.ExpandKernelInstallNames(template.GetKernelPackages(), debutils.SelectedKernelPackages())
	// Pin "name_version*" requests (from the OEP Installer) to the version selected,
	// so the install step installs exactly that version.
	template.SystemConfig.Packages = debutils.PinVersionPrefixRequests(template.SystemConfig.Packages, fullPkgListBom)

	return nil
}

// addOEPInstallerFirstBoot downloads the CLI, the template's or the one out
// was generated with, and adds the first-boot installation that runs it. The
// template's section is completed from out first, so the first boot and the
// template the image carries name exactly what was installed.
func addOEPInstallerFirstBoot(template *config.ImageTemplate, out *oepinstaller.Output) error {
	resolved, cli, err := oepinstaller.Resolve(template.SystemConfig.OEPInstaller, out)
	if err != nil {
		return err
	}
	template.SystemConfig.OEPInstaller = resolved
	if err := os.MkdirAll(config.TempDir(), 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", config.TempDir(), err)
	}
	workDir, err := os.MkdirTemp(config.TempDir(), "oep-installer-*")
	if err != nil {
		return fmt.Errorf("creating a work directory: %w", err)
	}
	return oepinstaller.AddFirstBoot(template, cli, workDir)
}

// applyOEPInstaller imports the OEP Installer's published package
// requirements into the template, or returns nil when the template has no
// systemConfig.oepInstaller section. The caller checks the kernel after the
// packages are resolved, because a meta-package selects the kernel image.
func applyOEPInstaller(template *config.ImageTemplate) (*oepinstaller.Output, error) {
	o := template.SystemConfig.OEPInstaller
	if o.IsEmpty() {
		return nil, nil
	}
	out, err := oepinstaller.Load(o)
	if err != nil {
		return nil, fmt.Errorf("systemConfig.oepInstaller: %w", err)
	}
	if err := oepinstaller.Apply(template, out); err != nil {
		return nil, fmt.Errorf("systemConfig.oepInstaller: %w", err)
	}
	if err := addOEPInstallerFirstBoot(template, out); err != nil {
		return nil, fmt.Errorf("systemConfig.oepInstaller: %w", err)
	}
	return out, nil
}

// resolvedKernelImages returns the names of the kernel images among the
// resolved packages, including those that only a kernel meta-package pulls in.
func resolvedKernelImages(resolved []ospackage.PackageInfo) []string {
	var images []string
	for _, pi := range resolved {
		if oepinstaller.IsKernelImage(pi.Name) {
			images = append(images, pi.Name)
		}
	}
	return images
}

// buildUserRepoList converts user-defined package repositories from the image
// template into debutils.Repository entries. Placeholder repositories (empty
// URL or "<URL>") are skipped.
func buildUserRepoList(userRepos []config.PackageRepository) []debutils.Repository {
	var repos []debutils.Repository
	for _, userRepo := range userRepos {
		if userRepo.URL == "<URL>" || userRepo.URL == "" {
			continue
		}
		baseURL := strings.TrimPrefix(strings.TrimPrefix(userRepo.URL, "http://"), "https://")
		repos = append(repos, debutils.Repository{
			ID:            fmt.Sprintf("user-%s", baseURL),
			Codename:      userRepo.Codename,
			URL:           userRepo.URL,
			PKey:          userRepo.PKey,
			Component:     userRepo.Component,
			Priority:      userRepo.Priority,
			AllowPackages: userRepo.AllowPackages,
		})
	}
	return repos
}

func loadRepoConfig(dist, repoUrl string, arch string) ([]debutils.RepoConfig, error) {
	var repoConfigs []debutils.RepoConfig

	// Load provider repo config using the centralized config function
	providerConfigs, err := config.LoadProviderRepoConfig(OsName, dist, arch)
	if err != nil {
		return repoConfigs, fmt.Errorf("failed to load provider repo config: %w", err)
	}

	repoList := make([]debutils.Repository, len(providerConfigs))
	repoGroup := "ubuntu"

	// Convert each ProviderRepoConfig to debutils.RepoConfig
	for i, providerConfig := range providerConfigs {
		// Convert ProviderRepoConfig to debutils.RepoConfig using the unified conversion method
		repoType, name, _, gpgKey, component, _, _, _, _, baseURL, _, _, _ := providerConfig.ToRepoConfigData(arch)

		// Verify this is a DEB repository
		if repoType != "deb" {
			log.Warnf("Skipping non-DEB repository: %s (type: %s)", name, repoType)
			continue
		}

		// Ubuntu base repositories default to priority 500 (standard APT priority)
		repoList[i] = debutils.Repository{
			ID:        fmt.Sprintf("%s%d", repoGroup, i+1),
			Codename:  name,
			URL:       baseURL,
			PKey:      gpgKey,
			Component: component,
			Priority:  500, // Default APT priority for standard repositories
		}
	}

	repoConfigs, err = debutils.BuildRepoConfigs(repoList, arch)
	if err != nil {
		return nil, fmt.Errorf("building user repo configs failed: %w", err)
	}

	if len(repoConfigs) == 0 {
		return repoConfigs, fmt.Errorf("no valid DEB repositories found")
	}

	return repoConfigs, nil
}

// displayImageArtifacts displays all image artifacts in the build directory
func displayImageArtifacts(imageBuildDir, imageType string) {
	display.PrintImageDirectorySummary(
		imageBuildDir,
		imageType,
	)
}
