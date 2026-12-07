package irlx

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/open-edge-platform/image-composer-tool/internal/chroot"
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/image/isomaker"
	"github.com/open-edge-platform/image-composer-tool/internal/image/rawmaker"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/rpmutils"
	"github.com/open-edge-platform/image-composer-tool/internal/provider"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/display"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
)

const OsName = "intel-linux"

var log = logger.Logger()

type IRLX struct {
	chrootEnv chroot.ChrootEnvInterface
	repoCfg   rpmutils.RepoConfig
	gzHref    string
	extraRepo []config.PackageRepository
}

func Register(targetOS, dist, arch string) error {
	env, err := chroot.NewChrootEnv(targetOS, dist, arch)
	if err != nil {
		return fmt.Errorf("creating IRLx chroot environment: %w", err)
	}
	provider.Register(&IRLX{chrootEnv: env}, dist, arch)
	return nil
}

func (p *IRLX) Name(dist, arch string) string {
	return system.GetProviderId(OsName, dist, arch)
}

func (p *IRLX) Init(dist, arch string) error {
	cfg, repos, err := loadIRLXRepositories(dist, arch)
	if err != nil {
		return fmt.Errorf("loading IRLx repositories: %w", err)
	}
	href, err := rpmutils.FetchPrimaryURL(cfg.URL + "/repodata/repomd.xml")
	if err != nil {
		return fmt.Errorf("fetching IRLx primary metadata: %w", err)
	}
	p.repoCfg, p.extraRepo, p.gzHref = cfg, repos, href
	if err := os.MkdirAll(config.TempDir(), 0700); err != nil {
		return fmt.Errorf("creating IRLx temporary directory: %w", err)
	}
	return nil
}

func (p *IRLX) PreProcess(template *config.ImageTemplate) error {
	if template == nil {
		return fmt.Errorf("template cannot be nil")
	}
	var err error
	switch template.Target.ImageType {
	case "iso":
		err = checkIRLXISOHostDependencies()
	case "raw":
		err = checkIRLXRawHostDependencies(template.Target.Arch)
	default:
		return fmt.Errorf("unsupported IRLx image type: %s", template.Target.ImageType)
	}
	if err != nil {
		return fmt.Errorf("checking IRLx host dependencies: %w", err)
	}
	template.PackageRepositories = append(template.PackageRepositories, p.extraRepo...)
	template.StartDownloadImagePkgsTimer()
	err = p.downloadImagePkgs(template)
	template.FinishDownloadImagePkgsTimer()
	if err != nil {
		return fmt.Errorf("downloading IRLx packages: %w", err)
	}
	if env, ok := p.chrootEnv.(interface{ SetBuildTemplate(*config.ImageTemplate) }); ok {
		env.SetBuildTemplate(template)
	}
	if err := p.chrootEnv.InitChrootEnv(template.Target.OS, template.Target.Dist, template.Target.Arch); err != nil {
		return fmt.Errorf("initializing IRLx chroot: %w", err)
	}
	return nil
}

func (p *IRLX) downloadImagePkgs(template *config.ImageTemplate) error {
	if err := p.chrootEnv.UpdateSystemPkgs(template); err != nil {
		return fmt.Errorf("updating system packages: %w", err)
	}
	cacheDir, err := config.CacheDir()
	if err != nil {
		return fmt.Errorf("getting cache directory: %w", err)
	}
	pkgCache := filepath.Join(cacheDir, "pkgCache", p.Name(template.Target.Dist, template.Target.Arch))
	rpmutils.RepoCfg, rpmutils.GzHref, rpmutils.Dist = p.repoCfg, p.gzHref, template.Target.Dist
	rpmutils.UserRepo = template.GetPackageRepositories()
	rpmutils.ConfigureKernelSelection(template.GetKernelPackages(), template.GetKernel().Version)
	defer rpmutils.ConfigureKernelSelection(nil, "")
	list, bom, err := rpmutils.DownloadPackagesComplete(template.GetPackages(), pkgCache, template.DotFilePath,
		template.GetPackageSourceMap(), template.DotSystemOnly)
	if err != nil {
		return fmt.Errorf("resolving and downloading RPMs: %w", err)
	}
	template.FullPkgList, template.FullPkgListBom = list, bom
	return nil
}

func (p *IRLX) BuildImage(template *config.ImageTemplate) error {
	if template == nil {
		return fmt.Errorf("template cannot be nil")
	}
	switch template.Target.ImageType {
	case "iso":
		return p.buildISO(template)
	case "raw":
		return p.buildRaw(template)
	default:
		return fmt.Errorf("unsupported IRLx image type: %s", template.Target.ImageType)
	}
}

func (p *IRLX) buildISO(template *config.ImageTemplate) error {
	maker, err := isomaker.NewIsoMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("creating IRLx ISO maker: %w", err)
	}
	if err := maker.Init(); err != nil {
		return fmt.Errorf("initializing IRLx ISO maker: %w", err)
	}
	if err := maker.BuildIsoImage(); err != nil {
		return fmt.Errorf("building IRLx ISO: %w", err)
	}
	display.PrintImageDirectorySummary(maker.ImageBuildDir, "ISO")
	return nil
}

func (p *IRLX) buildRaw(template *config.ImageTemplate) error {
	maker, err := rawmaker.NewRawMaker(p.chrootEnv, template)
	if err != nil {
		return fmt.Errorf("creating IRLx raw maker: %w", err)
	}
	if err := maker.Init(); err != nil {
		return fmt.Errorf("initializing IRLx raw maker: %w", err)
	}
	if err := maker.BuildRawImage(); err != nil {
		return fmt.Errorf("building IRLx raw image: %w", err)
	}
	display.PrintImageDirectorySummary(maker.ImageBuildDir, "RAW")
	return nil
}

func (p *IRLX) PostProcess(template *config.ImageTemplate, buildErr error) error {
	if err := p.chrootEnv.CleanupChrootEnv(template.Target.OS, template.Target.Dist, template.Target.Arch); err != nil {
		return fmt.Errorf("cleaning up IRLx chroot: %w", err)
	}
	return buildErr
}
