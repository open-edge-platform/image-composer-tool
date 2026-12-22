package overlay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// buildRootSetup: update-grub becomes a no-op (it fails on the overlayfs; dpkg-divert keeps an
// upgrade from restoring it), and dpkg keeps the template's files (nobody can answer its prompt).
const buildRootSetup = `set -e; echo force-confold > /etc/dpkg/dpkg.cfg.d/90-ict-build-root; for f in /usr/sbin/update-grub /usr/sbin/update-grub2 /usr/sbin/grub-mkconfig; do
dpkg-divert --local --rename --add "$f" >/dev/null
printf '#!/bin/sh\nexit 0\n' > "$f"; chmod 0755 "$f"
done`

// kernelReleases returns the kernels installed in buildRoot, sorted: the directories of
// /lib/modules that hold modules. One with only a headers link is not a kernel.
func kernelReleases(buildRoot string) ([]string, error) {
	dir, err := resolveInRootDir(buildRoot, "/lib/modules")
	if err != nil {
		if missing(err) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var releases []string
	for _, e := range entries {
		// Resolved inside the build root: a link in /lib/modules may be absolute, and
		// os.Stat would follow it on the host.
		if _, rerr := resolveInRootDir(buildRoot, "/lib/modules/"+e.Name()+"/kernel"); rerr == nil {
			releases = append(releases, e.Name())
		}
	}
	slices.Sort(releases)
	return releases, nil
}

// planWithout returns plan with the packages of skip left out.
func planWithout(plan ResolutionPlan, skip []ResolvedPackage) *ResolutionPlan {
	plan.ToInstall = slices.DeleteFunc(slices.Clone(plan.ToInstall), func(p ResolvedPackage) bool {
		return slices.ContainsFunc(skip, func(q ResolvedPackage) bool {
			return p.Name == q.Name && p.Version == q.Version && p.Arch == q.Arch
		})
	})
	return &plan
}

// kernelModules runs the stage: kernel-modules commands, once for each kernel, in a
// throwaway build root with the plan's packages installed. Only the files they leave in
// /lib/modules/<release>/extra are merged into the overlay root. The installer's depmod
// indexes them for the kernels it installs.
func (b *ISOBuilder) kernelModules() (err error) {
	var cmds []string
	for _, c := range b.template.GetConfigurationInfo() {
		if c.Stage == config.ConfigurationStageKernelModules {
			cmds = append(cmds, c.Cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	staging := filepath.Join(b.session.dir, "kernel-modules")
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()

	buildRoot, release, err := b.session.mountBuildRoot()
	if err != nil {
		return err
	}
	released := false
	defer func() {
		if !released {
			err = errors.Join(err, release())
		}
	}()

	if err = runChrootCommands(buildRoot, []string{buildRootSetup}); err != nil {
		return err
	}
	if _, err = builderInstallFn(b.info, buildRoot, planWithout(*b.plan, b.layerPackages), b.report); err != nil {
		return fmt.Errorf("install the packages in the build root: %w", err)
	}
	releases, err := kernelReleases(buildRoot)
	if err != nil {
		return err
	}
	if len(releases) == 0 {
		return fmt.Errorf("stage %q found no installed kernel: list the kernel package in the template", config.ConfigurationStageKernelModules)
	}
	log.Infof("ISO overlay: building kernel modules for %v", releases)
	// Each command runs once for each kernel; only its extra directory is kept.
	var scripts, dirs []string
	for _, rel := range releases {
		dirs = append(dirs, "/lib/modules/"+rel+"/extra")
		for _, c := range cmds {
			scripts = append(scripts, "export KERNEL_VERSION="+shell.QuoteArg(rel)+"\n"+c)
		}
	}
	if err = runChrootCommands(buildRoot, scripts); err != nil {
		return err
	}
	copied, err := stageFromBuildRoot(buildRoot, staging, dirs)
	if err != nil {
		return err
	}
	released = true
	if err = release(); err != nil {
		return err
	}
	if err = mergeStaged(staging, b.root(), copied); err != nil {
		return err
	}
	// A kernel the overlay root holds already (from a downgrade) gets no installer depmod.
	var depmods []string
	for _, rel := range releases {
		if _, rerr := resolveInRootDir(b.root(), "/lib/modules/"+rel+"/kernel"); rerr == nil {
			depmods = append(depmods, "depmod -a "+shell.QuoteArg(rel))
		}
	}
	return runChrootCommands(b.root(), depmods)
}
