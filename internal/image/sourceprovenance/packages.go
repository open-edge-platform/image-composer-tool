package sourceprovenance

import (
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

func Requested(template *config.ImageTemplate) bool {
	if template == nil {
		return false
	}
	if template.SourceProvenancePolicy != nil {
		return true
	}
	for _, binding := range template.SourceProvenanceRepositories {
		if binding.SourceProvenance.Enabled {
			return true
		}
	}
	for _, repo := range template.PackageRepositories {
		if repo.SourceProvenance != nil && repo.SourceProvenance.Enabled {
			return true
		}
	}
	return false
}

func ResolveFromPackageInfos(packages []ospackage.PackageInfo) []ResolvedPackage {
	resolved := make([]ResolvedPackage, 0, len(packages))
	for _, pkg := range packages {
		resolved = append(resolved, ResolvedPackage{
			Name: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
			BinaryRepositoryID: pkg.BinaryRepository.ID, BinaryRepositoryURL: pkg.BinaryRepository.URL,
			BinaryRepositorySuite: pkg.BinaryRepository.Suite, BinaryRepositoryComponent: pkg.BinaryRepository.Component,
			SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion, SourceRepository: pkg.SourceRepository,
			MappingStatus: pkg.SourceMappingStatus, SourceEvidence: pkg.SourceEvidence,
		})
	}
	return resolved
}

func InstalledPackageInfos(report Report, resolved []ospackage.PackageInfo) []ospackage.PackageInfo {
	byIdentity := make(map[string][]ospackage.PackageInfo, len(resolved))
	for _, pkg := range resolved {
		key := identityKey(pkg.Name, pkg.Version, pkg.Arch)
		byIdentity[key] = append(byIdentity[key], pkg)
	}
	packages := make([]ospackage.PackageInfo, 0, len(report.Packages))
	for _, pkg := range report.Packages {
		if pkg.Class == Removed || pkg.Class == ResolvedNotInstalled {
			continue
		}
		candidates := byIdentity[identityKey(pkg.Name, pkg.Version, pkg.Arch)]
		if len(candidates) == 1 && pkg.Class == ResolvedAndInstalled {
			packages = append(packages, candidates[0])
			continue
		}
		packages = append(packages, ospackage.PackageInfo{
			Name: pkg.Name, PkgName: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
			Type: "deb", SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion,
			SourceRepository: pkg.RepositoryID, SourceMappingStatus: pkg.MappingStatus,
			SourceEvidence: pkg.SourceEvidence, URL: "NOASSERTION", License: "NOASSERTION", Origin: "NOASSERTION",
		})
	}
	return packages
}
