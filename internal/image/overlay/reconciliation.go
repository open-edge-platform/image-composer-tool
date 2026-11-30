package overlay

import (
	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/image/sourceprovenance"
)

type ReconciliationClass = sourceprovenance.InventoryClass

const (
	ReconciliationResolvedAndInstalled = sourceprovenance.ResolvedAndInstalled
	ReconciliationResolvedNotInstalled = sourceprovenance.ResolvedNotInstalled
	ReconciliationBaselineRetained     = sourceprovenance.BaselineRetained
	ReconciliationScriptInstalled      = sourceprovenance.ScriptInstalled
	ReconciliationRemoved              = sourceprovenance.Removed
	ReconciliationOriginUnknown        = sourceprovenance.OriginUnknown
)

type ReconciledPackage = sourceprovenance.Package

type FinalInventoryReport = sourceprovenance.Report

type SourceProvenancePolicyReport = sourceprovenance.PolicyReport

// ReconcileFinalInventory compares exact name, version, and architecture identities.
// Plan matches establish overlay origin; baseline matches establish retained origin;
// unmatched final packages are script/local additions with an origin coverage gap.
func ReconcileFinalInventory(baseline, final []BaselinePackage, plan *ResolutionPlan) FinalInventoryReport {
	baselinePackages := make([]sourceprovenance.InstalledPackage, 0, len(baseline))
	for _, pkg := range baseline {
		baselinePackages = append(baselinePackages, sourceprovenance.InstalledPackage{
			Name: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
			SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion, Installed: pkg.Installed,
		})
	}
	finalPackages := make([]sourceprovenance.InstalledPackage, 0, len(final))
	for _, pkg := range final {
		finalPackages = append(finalPackages, sourceprovenance.InstalledPackage{
			Name: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
			SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion, Installed: pkg.Installed,
		})
	}
	var resolvedPackages []sourceprovenance.ResolvedPackage
	if plan != nil {
		resolvedPackages = make([]sourceprovenance.ResolvedPackage, 0, len(plan.ToInstall))
		for _, pkg := range plan.ToInstall {
			resolvedPackages = append(resolvedPackages, sourceprovenance.ResolvedPackage{
				Name: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
				BinaryRepositoryID: pkg.BinaryRepository.ID, BinaryRepositoryURL: pkg.BinaryRepository.URL,
				BinaryRepositorySuite: pkg.BinaryRepository.Suite, BinaryRepositoryComponent: pkg.BinaryRepository.Component,
				SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion,
				SourceRepository: pkg.SourceRepository, MappingStatus: pkg.SourceMappingStatus,
				SourceEvidence: pkg.SourceEvidence,
			})
		}
	}
	return sourceprovenance.Reconcile(baselinePackages, finalPackages, resolvedPackages)
}

func EvaluateSourceProvenancePolicy(policy *config.SourceProvenancePolicy, report FinalInventoryReport) (SourceProvenancePolicyReport, error) {
	return sourceprovenance.EvaluatePolicy(policy, report)
}
