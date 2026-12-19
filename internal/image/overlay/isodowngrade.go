package overlay

import (
	"fmt"
	"sort"
	"strings"
)

// The installer installs the pool's packages on top of the layers, and it will not
// replace a package with an older version. A package the preflight approved as a
// downgrade (overlayPolicy.allowDowngrade) is therefore installed in the overlay
// layer, where the existing deb install step downgrades it in place and audits the
// dependencies of the packages around it. Everything else still goes through the
// pool.

// downgradeInstallSet returns the packages to install in the layer: the approved
// downgrades and the plan packages that have to move with them, so that dpkg can
// configure everything it unpacks and the audit of the whole database passes. The
// selection is worked out on the database as the layer will leave it, with the selected
// packages replaced by their planned versions, until it stops growing:
//
//   - a dependency of a selected package that this database does not satisfy is met by the
//     plan's packages that satisfy it (the first alternative the plan can supply);
//   - a package kept from the baseline whose dependency was met before and no longer is,
//     because a selected package replaced what met it, is replaced by its planned version
//     or, when the plan has none for it, gets its dependency met from the plan too;
//   - a package a selected package breaks or conflicts with (a versioned Breaks, on the
//     package or on what it provides), and a baseline package that breaks a selected one,
//     is replaced by its planned version when that clears the conflict;
//   - the other architectures of a Multi-Arch: same package follow a selected instance.
//
// A dependency the baseline still satisfies is left to the pool, even when the plan
// upgrades that package: pulling an upgrade into the layer without the packages that move
// in step with it would break them. Packages are identified by name and architecture, and
// an "all" package is replaced by the same name in any architecture and the other way
// round, as dpkg does. The result keeps the plan's order; the deb install step retries in
// passes, so it does not have to be dependency order.
func downgradeInstallSet(plan *ResolutionPlan, report *PreflightReport, baseline []BaselinePackage, nativeArch string) ([]ResolvedPackage, error) {
	if plan == nil || report == nil {
		return nil, nil
	}
	planned := map[layerKey]ResolvedPackage{}
	byName := map[string][]layerKey{}
	for _, rp := range plan.ToInstall {
		k := layerKey{rp.Name, rp.Arch}
		planned[k] = rp
		byName[rp.Name] = append(byName[rp.Name], k)
	}
	inSet := map[layerKey]bool{}
	for _, a := range report.Actions {
		if a.Type != ActionDowngrade {
			continue
		}
		for _, k := range byName[a.Package] {
			if a.Arch == "" || a.Arch == k.arch {
				inSet[k] = true
			}
		}
	}
	if len(inSet) == 0 {
		return nil, nil
	}

	// What the layer's dpkg sees is the baseline without the packages being removed
	// (the replaced kernel family): a dependency only they satisfy is unmet, and the
	// plan's provider has to come along.
	gone := map[string]bool{}
	for _, name := range report.ToRemove {
		gone[name] = true
	}
	for _, name := range report.ApprovedRemovals {
		gone[name] = true
	}
	remaining := make([]BaselinePackage, 0, len(baseline))
	for _, b := range baseline {
		if !gone[b.Name] && b.Installed {
			remaining = append(remaining, b)
		}
	}
	before := retainedPackageIndex(remaining)

	// The plan's packages as the dependency check sees them, so that a dependency is
	// matched on version, architecture and provided capability.
	record := func(rp ResolvedPackage) BaselinePackage {
		return BaselinePackage{
			Name: rp.Name, Version: rp.Version, Arch: rp.Arch, Provides: rp.Provides, Installed: true,
			MultiArch: rp.MultiArch, ProvidedRelations: parseDebProvidedRelations(strings.Join(rp.ProvidesVer, ",")),
		}
	}
	candidates := make([]BaselinePackage, 0, len(plan.ToInstall))
	for _, rp := range plan.ToInstall {
		candidates = append(candidates, record(rp))
	}
	// The planned package that replaces an installed one: the same architecture, or an
	// "all" package on either side.
	plannedFor := func(b BaselinePackage) (layerKey, bool) {
		var found layerKey
		ok := false
		for _, k := range byName[b.Name] {
			if k.arch == b.Arch {
				return k, true
			}
			if archReplaces(k.arch, b.Arch) && !ok {
				found, ok = k, true
			}
		}
		return found, ok
	}

	// The database after the layer: the selected packages at their planned versions.
	after := func() map[string][]BaselinePackage {
		var recs []BaselinePackage
		for _, b := range remaining {
			replaced := false
			for k := range inSet {
				if k.name == b.Name && archReplaces(k.arch, b.Arch) {
					replaced = true
					break
				}
			}
			if !replaced {
				recs = append(recs, b)
			}
		}
		for k := range inSet {
			recs = append(recs, record(planned[k]))
		}
		return retainedPackageIndex(recs)
	}

	// The metadata of a planned package, read once when it is first needed.
	edges := map[layerKey][]ArtifactDependency{}
	conflicts := map[layerKey][]ArtifactConflict{}
	loaded := map[layerKey]bool{}
	meta := func(k layerKey) error {
		if loaded[k] {
			return nil
		}
		loaded[k] = true
		one := *plan
		one.ToInstall = []ResolvedPackage{planned[k]}
		deps, err := readLayerDependencies(PackageManagerAPT, &one)
		if err != nil {
			return fmt.Errorf("read the dependencies of the downgraded packages: %w", err)
		}
		for _, d := range deps {
			if d.Package == k.name {
				edges[k] = append(edges[k], d)
			}
		}
		cons, err := readLayerConflicts(PackageManagerAPT, &one)
		if err != nil {
			return fmt.Errorf("read the conflicts of the downgraded packages: %w", err)
		}
		for _, c := range cons {
			if c.Package == k.name {
				conflicts[k] = append(conflicts[k], c)
			}
		}
		return nil
	}

	for changed := true; changed; {
		changed = false
		add := func(k layerKey) {
			if !inSet[k] {
				inSet[k] = true
				changed = true
			}
		}
		current := after()
		// meet adds the plan's packages that satisfy a dependency the database does not.
		meet := func(owner BaselinePackage, edge ArtifactDependency) {
			if retainedRequirementSatisfied(owner, edge, current, nativeArch) {
				return
			}
			// "a (>= 2) | b" is met by the first alternative the plan can supply: the
			// packages that would not satisfy it (a version below 2) stay out.
			for _, alt := range edge.Alternatives {
				single := ArtifactDependency{Package: edge.Package, Alternatives: []DependencyAlternative{alt}}
				var satisfying []layerKey
				for _, cand := range candidates {
					if retainedRequirementSatisfied(owner, single, retainedPackageIndex([]BaselinePackage{cand}), nativeArch) {
						satisfying = append(satisfying, layerKey{cand.Name, cand.Arch})
					}
				}
				if len(satisfying) == 0 {
					continue
				}
				for _, p := range satisfying {
					add(p)
				}
				return
			}
		}
		// offenders lists what a versioned Breaks or Conflicts of k hits: packages of the
		// database that are, or provide with a version, the named capability in the range.
		offenders := func(c ArtifactConflict, self layerKey) []BaselinePackage {
			if c.Conflicts.Constraint == nil {
				return nil
			}
			var hit []BaselinePackage
			for _, pkgs := range current {
				for _, x := range pkgs {
					if (layerKey{x.Name, x.Arch}) == self || !conflictArchApplies(c.Conflicts.Arch, x.Arch, nativeArch) {
						continue
					}
					if capabilityInRange(x, c.Conflicts.Name, c.Conflicts.Constraint) {
						hit = append(hit, x)
					}
				}
			}
			return hit
		}

		for _, k := range sortedLayerKeys(inSet) {
			if err := meta(k); err != nil {
				return nil, err
			}
			owner := record(planned[k])
			for _, edge := range edges[k] {
				meet(owner, edge)
			}
			// The other architectures of a Multi-Arch: same package have to be at the
			// same version as the selected instance.
			for _, b := range remaining {
				if b.Name != k.name || b.Arch == k.arch || b.Arch == "all" || k.arch == "all" || b.Arch == "" || k.arch == "" {
					continue
				}
				if b.MultiArch != "same" && planned[k].MultiArch != "same" {
					continue
				}
				if other, ok := planned[layerKey{b.Name, b.Arch}]; ok && other.Version != b.Version {
					add(layerKey{b.Name, b.Arch})
				}
			}
			// What a Breaks or Conflicts of the selected package hits is replaced when the
			// planned version is outside the range.
			for _, c := range conflicts[k] {
				for _, x := range offenders(c, k) {
					xk, ok := plannedFor(x)
					if !ok || inSet[xk] {
						continue
					}
					if !capabilityInRange(record(planned[xk]), c.Conflicts.Name, c.Conflicts.Constraint) {
						add(xk)
					}
				}
			}
		}

		// A package kept from the baseline can break or be broken by the selection.
		for _, q := range remaining {
			qk, hasPlanned := plannedFor(q)
			if hasPlanned && inSet[qk] {
				continue
			}
			// Its dependency that the selection stopped satisfying: replaced by the planned
			// version when there is one, else met from the plan.
			for _, req := range q.Requirements {
				if !retainedRequirementSatisfied(q, req, before, nativeArch) || retainedRequirementSatisfied(q, req, current, nativeArch) {
					continue
				}
				if hasPlanned {
					add(qk)
					break
				}
				meet(q, req)
			}
			if !hasPlanned || inSet[qk] {
				continue
			}
			// Its Breaks or Conflicts against a selected package, which the planned version
			// of the package may no longer declare.
			if err := meta(qk); err != nil {
				return nil, err
			}
			for _, c := range q.Conflicts {
				if c.Conflicts.Constraint == nil {
					continue
				}
				for _, k := range sortedLayerKeys(inSet) {
					if conflictHits(c, record(planned[k]), nativeArch) && !declaresHit(conflicts[qk], c, record(planned[k]), nativeArch) {
						add(qk)
					}
				}
			}
		}
	}

	var out []ResolvedPackage
	for _, rp := range plan.ToInstall {
		if inSet[layerKey{rp.Name, rp.Arch}] {
			out = append(out, rp)
		}
	}
	return out, nil
}

// archReplaces reports whether a package of architecture newArch replaces an installed
// one of oldArch: the same architecture, or an "all" package on either side (the rule of
// retained.go).
func archReplaces(newArch, oldArch string) bool {
	return newArch == "" || oldArch == "" || newArch == "all" || oldArch == "all" || newArch == oldArch
}

// conflictArchApplies reports whether a Breaks or Conflicts naming the architecture
// target hits a package of architecture arch: with no qualifier or "any" it hits all.
func conflictArchApplies(target, arch, nativeArch string) bool {
	switch target {
	case "", "any":
		return true
	case "native":
		return arch == nativeArch
	}
	return arch == target
}

// capabilityInRange reports whether pkg is, or provides with an exact version, the
// capability name at a version the constraint accepts. dpkg does not apply a versioned
// Breaks to an unversioned Provides.
func capabilityInRange(pkg BaselinePackage, name string, constraint *VersionConstraint) bool {
	if pkg.Name == name && retainedVersionSatisfied(constraint, pkg.Version) {
		return true
	}
	provided := pkg.ProvidedRelations
	if provided == nil {
		provided = parseDebProvidedRelations(strings.Join(pkg.Provides, ","))
	}
	for _, p := range provided {
		if p.Name == name && p.Constraint != nil && p.Constraint.Op == "=" && retainedVersionSatisfied(constraint, p.Constraint.Ver) {
			return true
		}
	}
	return false
}

// conflictHits reports whether the conflict c, declared by another package, hits pkg.
func conflictHits(c ArtifactConflict, pkg BaselinePackage, nativeArch string) bool {
	return c.Conflicts.Constraint != nil && conflictArchApplies(c.Conflicts.Arch, pkg.Arch, nativeArch) &&
		capabilityInRange(pkg, c.Conflicts.Name, c.Conflicts.Constraint)
}

// declaresHit reports whether the conflicts of a planned package still contain a
// declaration like c (the same target capability) that hits pkg.
func declaresHit(declared []ArtifactConflict, c ArtifactConflict, pkg BaselinePackage, nativeArch string) bool {
	for _, d := range declared {
		if d.Conflicts.Name == c.Conflicts.Name && conflictHits(d, pkg, nativeArch) {
			return true
		}
	}
	return false
}

// layerKey identifies a package of the plan: the same name can be planned for two
// architectures, and they are different packages.
type layerKey struct{ name, arch string }

func sortedLayerKeys(set map[layerKey]bool) []layerKey {
	keys := make([]layerKey, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].name != keys[j].name {
			return keys[i].name < keys[j].name
		}
		return keys[i].arch < keys[j].arch
	})
	return keys
}
