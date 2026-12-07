package irlx

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/rpmutils"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

func checkIRLXISOHostDependencies() error {
	for _, command := range []string{"rpm", "createrepo_c", "mkfs.fat", "mformat", "mcopy", "xorriso"} {
		found, err := shell.IsCommandExist(command, shell.HostPath)
		if err != nil {
			return fmt.Errorf("check %s: %w", command, err)
		}
		if !found {
			return fmt.Errorf("required host command %s not found", command)
		}
	}
	for _, command := range []string{"grub-mkimage", "grub2-mkimage"} {
		found, err := shell.IsCommandExist(command, shell.HostPath)
		if err != nil {
			return fmt.Errorf("check %s: %w", command, err)
		}
		if found {
			return nil
		}
	}
	return fmt.Errorf("required host command grub-mkimage or grub2-mkimage not found")
}

func checkIRLXRawHostDependencies(arch string) error {
	for _, command := range []string{"rpm", "createrepo_c", "mkfs.fat", "qemu-img"} {
		found, err := shell.IsCommandExist(command, shell.HostPath)
		if err != nil {
			return fmt.Errorf("check %s: %w", command, err)
		}
		if !found {
			return fmt.Errorf("required host command %s not found", command)
		}
	}
	if runtime.GOARCH == "amd64" && arch == "aarch64" {
		data, err := os.ReadFile("/proc/sys/fs/binfmt_misc/qemu-aarch64")
		if err != nil {
			return fmt.Errorf("cross-building aarch64 requires registered qemu-aarch64 binfmt: %w", err)
		}
		if !isFixedBinfmtEnabled(string(data)) {
			return fmt.Errorf("cross-building aarch64 requires enabled qemu-aarch64 binfmt with the F flag")
		}
	}
	return nil
}

func isFixedBinfmtEnabled(registration string) bool {
	lines := strings.Split(registration, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "enabled" {
		return false
	}
	for _, line := range lines[1:] {
		if flags, ok := strings.CutPrefix(line, "flags:"); ok {
			return strings.Contains(strings.TrimSpace(flags), "F")
		}
	}
	return false
}

func loadIRLXRepositories(dist, arch string) (rpmutils.RepoConfig, []config.PackageRepository, error) {
	configs, err := config.LoadProviderRepoConfig(OsName, dist, arch)
	if err != nil {
		return rpmutils.RepoConfig{}, nil, fmt.Errorf("load provider repository config: %w", err)
	}
	if len(configs) == 0 || configs[0].Name != "irlx-base" || !configs[0].Enabled {
		return rpmutils.RepoConfig{}, nil, fmt.Errorf("IRLx repository config must start with enabled irlx-base")
	}
	var repos []config.PackageRepository
	for _, cfg := range configs {
		if !cfg.Enabled {
			continue
		}
		repoURL := strings.ReplaceAll(cfg.BaseURL, "{arch}", arch)
		parsed, err := url.Parse(repoURL)
		if cfg.Type != "rpm" || cfg.Name == "" || cfg.Component == "" ||
			cfg.GPGCheck || cfg.RepoGPGCheck || cfg.GPGKey != "[trusted=yes]" || len(cfg.GPGKeys) != 0 ||
			err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
			strings.ContainsAny(repoURL, "{}$") {
			return rpmutils.RepoConfig{}, nil, fmt.Errorf("invalid or unsupported IRLx repository configuration %q", cfg.Name)
		}
		repos = append(repos, config.PackageRepository{Codename: cfg.Component, URL: repoURL, PKey: cfg.GPGKey})
	}

	root, err := filepath.Abs("..")
	if err != nil {
		return rpmutils.RepoConfig{}, nil, fmt.Errorf("resolve local RPM directory: %w", err)
	}
	base := repos[0]
	localRepos, err := localIRLXRepositories(root, arch)
	if err != nil {
		return rpmutils.RepoConfig{}, nil, err
	}
	extra := append(repos[1:], localRepos...)
	log.Warn("IRLx repositories and local RPMs are trusted; RPM signature verification is disabled")
	return rpmutils.RepoConfig{
		Name: base.Codename, Section: base.Codename, URL: base.URL,
		GPGKey: base.PKey, GPGCheck: false, Enabled: true,
	}, extra, nil
}

func localIRLXRepositories(root, arch string) ([]config.PackageRepository, error) {
	var repos []config.PackageRepository
	for _, rpmArch := range []string{arch, "noarch"} {
		dir := filepath.Join(root, "out", "RPMS", rpmArch)
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read local IRLx RPM directory: %w", err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".rpm") {
				repos = append(repos, config.PackageRepository{
					Codename: "irlx-local-" + rpmArch, Path: dir, PKey: "[trusted=yes]", Priority: 1000,
				})
				break
			}
		}
	}
	return repos, nil
}
