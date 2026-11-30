package sourceprovenance

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
)

type InventoryClass string

const (
	ResolvedAndInstalled InventoryClass = "resolved-and-installed"
	ResolvedNotInstalled InventoryClass = "resolved-not-installed"
	BaselineRetained     InventoryClass = "baseline-retained"
	ScriptInstalled      InventoryClass = "script-installed"
	Removed              InventoryClass = "removed"
	OriginUnknown        InventoryClass = "origin-unknown"
)

type InstalledPackage struct {
	Name          string
	Version       string
	Arch          string
	MultiArch     string
	SourceName    string
	SourceVersion string
	Installed     bool
}

type ResolvedPackage struct {
	Name                      string
	Version                   string
	Arch                      string
	MultiArch                 string
	SourceName                string
	SourceVersion             string
	BinaryRepositoryID        string
	BinaryRepositoryURL       string
	BinaryRepositorySuite     string
	BinaryRepositoryComponent string
	SourceRepository          string
	MappingStatus             string
	SourceEvidence            *ospackage.SourceEvidence
}

type Package struct {
	Name                      string
	Version                   string
	Arch                      string
	MultiArch                 string
	SourceName                string
	SourceVersion             string
	RepositoryID              string
	BinaryRepositoryID        string
	BinaryRepositoryURL       string
	BinaryRepositorySuite     string
	BinaryRepositoryComponent string
	MappingStatus             string
	SourceEvidence            *ospackage.SourceEvidence
	Class                     InventoryClass
	CoverageGap               bool
}

type Report struct {
	Packages []Package
}

type PolicyReport struct {
	Mode       string
	Failures   []string
	Absent     []string
	Unresolved []string
}

func (pkg Package) HasVerifiedSource() bool {
	evidence := pkg.SourceEvidence
	return pkg.Class == ResolvedAndInstalled && !pkg.CoverageGap &&
		pkg.MappingStatus == manifest.ProvenanceStatusResolved && pkg.SourceName != "" && pkg.SourceVersion != "" &&
		evidence != nil && pkg.RepositoryID != "" && pkg.RepositoryID == evidence.RepositoryID &&
		len(evidence.ReleaseDigest) == 64 && len(evidence.IndexDigest) == 64 && evidence.SigningKeyFingerprint != "" &&
		len(evidence.Artifacts) > 0
}

func Reconcile(baseline, final []InstalledPackage, resolved []ResolvedPackage) Report {
	baselineByIdentity := indexInstalled(baseline)
	finalByIdentity := indexInstalled(final)
	resolvedByIdentity := indexResolved(resolved)

	report := Report{}
	for key, packages := range finalByIdentity {
		for _, installed := range packages {
			if !installed.Installed {
				continue
			}
			pkg := Package{
				Name: installed.Name, Version: installed.Version, Arch: installed.Arch, MultiArch: installed.MultiArch,
				SourceName: installed.SourceName, SourceVersion: installed.SourceVersion,
			}
			matches := resolvedByIdentity[key]
			switch {
			case len(matches) > 1:
				pkg.Class = OriginUnknown
				pkg.MappingStatus = manifest.ProvenanceStatusContradictory
				pkg.CoverageGap = true
			case len(matches) == 1:
				pkg.Class = ResolvedAndInstalled
				applyResolved(&pkg, matches[0])
			case len(baselineByIdentity[key]) > 0:
				pkg.Class = BaselineRetained
			default:
				pkg.Class = ScriptInstalled
				pkg.CoverageGap = true
			}
			report.Packages = append(report.Packages, pkg)
		}
	}

	for key, packageMatches := range resolvedByIdentity {
		if len(finalByIdentity[key]) > 0 || len(packageMatches) == 0 {
			continue
		}
		for _, resolvedPackage := range packageMatches {
			pkg := Package{Class: ResolvedNotInstalled, CoverageGap: true}
			applyResolved(&pkg, resolvedPackage)
			report.Packages = append(report.Packages, pkg)
		}
	}

	for key, packageMatches := range baselineByIdentity {
		if len(finalByIdentity[key]) > 0 {
			continue
		}
		for _, baselinePackage := range packageMatches {
			report.Packages = append(report.Packages, Package{
				Name: baselinePackage.Name, Version: baselinePackage.Version, Arch: baselinePackage.Arch,
				MultiArch: baselinePackage.MultiArch, SourceName: baselinePackage.SourceName,
				SourceVersion: baselinePackage.SourceVersion, Class: Removed,
			})
		}
	}

	sortReport(report.Packages)
	return report
}

func applyResolved(pkg *Package, resolved ResolvedPackage) {
	pkg.Name = resolved.Name
	pkg.Version = resolved.Version
	pkg.Arch = resolved.Arch
	pkg.MultiArch = resolved.MultiArch
	pkg.SourceName = resolved.SourceName
	pkg.SourceVersion = resolved.SourceVersion
	pkg.RepositoryID = resolved.SourceRepository
	pkg.BinaryRepositoryID = resolved.BinaryRepositoryID
	pkg.BinaryRepositoryURL = resolved.BinaryRepositoryURL
	pkg.BinaryRepositorySuite = resolved.BinaryRepositorySuite
	pkg.BinaryRepositoryComponent = resolved.BinaryRepositoryComponent
	pkg.MappingStatus = resolved.MappingStatus
	pkg.SourceEvidence = resolved.SourceEvidence
}

func indexInstalled(packages []InstalledPackage) map[string][]InstalledPackage {
	byIdentity := make(map[string][]InstalledPackage, len(packages))
	for _, pkg := range packages {
		byIdentity[identityKey(pkg.Name, pkg.Version, pkg.Arch)] = append(
			byIdentity[identityKey(pkg.Name, pkg.Version, pkg.Arch)], pkg,
		)
	}
	return byIdentity
}

func indexResolved(packages []ResolvedPackage) map[string][]ResolvedPackage {
	byIdentity := make(map[string][]ResolvedPackage, len(packages))
	for _, pkg := range packages {
		byIdentity[identityKey(pkg.Name, pkg.Version, pkg.Arch)] = append(
			byIdentity[identityKey(pkg.Name, pkg.Version, pkg.Arch)], pkg,
		)
	}
	return byIdentity
}

func identityKey(name, version, arch string) string {
	return name + "\x00" + version + "\x00" + arch
}

func sortReport(packages []Package) {
	sort.Slice(packages, func(i, j int) bool {
		left, right := packages[i], packages[j]
		if left.Class != right.Class {
			return left.Class < right.Class
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		if left.Arch != right.Arch {
			return left.Arch < right.Arch
		}
		if left.Version != right.Version {
			return left.Version < right.Version
		}
		return left.BinaryRepositoryID < right.BinaryRepositoryID
	})
}

func EvaluatePolicy(policy *config.SourceProvenancePolicy, report Report) (PolicyReport, error) {
	result := PolicyReport{Mode: "advisory"}
	if policy == nil {
		return result, nil
	}
	result.Mode = policy.Mode

	for _, pkg := range report.Packages {
		if pkg.Class == Removed || pkg.Class == ResolvedNotInstalled {
			continue
		}
		if !pkg.HasVerifiedSource() {
			result.Unresolved = append(result.Unresolved, packageLabel(pkg))
		}
	}

	switch policy.Mode {
	case "advisory":
		return result, nil
	case "strict-all":
		result.Failures = append(result.Failures, result.Unresolved...)
		if len(result.Failures) > 0 {
			return result, fmt.Errorf("strict-all source provenance unresolved for %d package(s)", len(result.Failures))
		}
		return result, nil
	case "strict-critical":
		return evaluateCritical(policy, report, result)
	default:
		return result, fmt.Errorf("unsupported source provenance policy mode %q", policy.Mode)
	}
}

func evaluateCritical(policy *config.SourceProvenancePolicy, report Report, result PolicyReport) (PolicyReport, error) {
	for _, selector := range policy.CriticalPackages {
		matched := false
		for _, pkg := range report.Packages {
			if pkg.Class == Removed || pkg.Class == ResolvedNotInstalled || !matchesSelector(selector, pkg.Name) {
				continue
			}
			matched = true
			if !pkg.HasVerifiedSource() {
				result.Failures = append(result.Failures, packageLabel(pkg))
			}
		}
		if !matched {
			result.Absent = append(result.Absent, selector)
		}
	}
	if len(result.Failures) > 0 {
		return result, fmt.Errorf("strict-critical source provenance unresolved for %d package(s)", len(result.Failures))
	}
	return result, nil
}

func matchesSelector(selector, name string) bool {
	matched, err := path.Match(strings.TrimSpace(selector), name)
	return err == nil && matched
}

func packageLabel(pkg Package) string {
	return pkg.Name + "@" + pkg.Version + ":" + pkg.Arch
}

func (report Report) OriginUnknownGap() bool {
	for _, pkg := range report.Packages {
		if pkg.CoverageGap && (pkg.Class == ScriptInstalled || pkg.Class == OriginUnknown) {
			return true
		}
	}
	return false
}
