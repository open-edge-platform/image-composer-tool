package overlay

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

// The installer installs the packages named in autoinstall.yaml from the media's
// pool alone, one at a time, and stops with "Something went wrong" when apt cannot.
// Without a check the first sign of a missing dependency is an install that has
// already run for twenty minutes. So before the ISO is written, the installer's
// apt step is tried against the new pool in a throwaway root, in simulation: the
// ISO's layers with the new layer on top, and the ISO plus the staged pool at /cdrom.

// Seams over the impure steps, so the stage is unit-testable.
var (
	poolVerifyFn = (*ISOBuilder).verifyPool
	// isoChrootFn runs a command in the throwaway root.
	isoChrootFn = func(root, cmd string) (string, error) {
		return shell.ExecCmd(cmd, true, root, []string{"DEBIAN_FRONTEND=noninteractive", "LANG=C"})
	}
)

const (
	verifyAptDir   = "etc/apt/ict-verify"
	verifyListsDir = "var/lib/apt/ict-verify-lists"

	// aptOnlyCdrom makes apt use the pool alone, like the installer, and keeps it from
	// locking or caching anything.
	aptOnlyCdrom = "apt-get -y -o Dir::Etc::SourceList=/dev/null -o Dir::Etc::SourceParts=/" + verifyAptDir +
		" -o Dir::State::Lists=/" + verifyListsDir + " -o APT::Sandbox::User=root -o Debug::NoLocking=1" +
		" -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache="

	// maxReportedPins bounds the packages named in the error.
	maxReportedPins = 8
)

// verifyPool fails the build when the packages autoinstall.yaml names cannot all be
// installed from the pool.
func (b *ISOBuilder) verifyPool() error {
	kernel, packages := poolInstallSet(b.template, b.plan, b.report)
	nativeArch := packagingArch(b.info.Arch, b.info.PackageManager)
	// The installer installs the file's packages in the order it lists them: a baseline's own
	// packages first, kept by the merge, then the overlay's. They are verified in that order.
	packages, baseline, err := emittedPackages(b.stage, packages, nativeArch)
	if err != nil {
		return err
	}
	pins := packages
	if kernel != "" {
		pins = append([]string{kernel}, packages...)
	}
	if len(pins) == 0 {
		// Nothing is requested, so the installer installs nothing from the pool. That is only
		// right when the layer already installed every approved package: any other one would
		// be in the SBOM and not in the image.
		if missing := withoutPackages(b.plan.ToInstall, b.layerPackages); len(missing) > 0 {
			return emptyTransactionError(missing)
		}
		return nil
	}
	tree, err := b.session.mountMergedTree(b.stage)
	if err != nil {
		return err
	}
	layer := filepath.Join(b.stage, isoCasperDir, overlayLayerFile(b.session.stackBase, b.template.ISOLayerName()))
	root, release, err := b.session.mountScratchRoot(layer, tree)
	if err != nil {
		return fmt.Errorf("verify the package pool: %w", err)
	}
	// The packages the layer installed are in the root already, at the planned version:
	// apt does not install them again, and what it does with them is still checked.
	problem := checkInstallableAfter(root, b.pool.suite, pins, baseline, withoutPackages(b.plan.ToInstall, b.layerPackages), b.layerPackages, nativeArch)
	if rerr := release(); rerr != nil {
		return errors.Join(problem, fmt.Errorf("verify the package pool: cleanup: %w", rerr))
	}
	return problem
}

// emptyTransactionError names the approved packages that no request of autoinstall.yaml
// installs.
func emptyTransactionError(missing []ResolvedPackage) error {
	names := make([]string, 0, maxReportedPins)
	for i, rp := range missing {
		if i == maxReportedPins {
			names = append(names, fmt.Sprintf("... and %d more", len(missing)-maxReportedPins))
			break
		}
		names = append(names, rp.Name+" "+rp.Version)
	}
	return fmt.Errorf("the plan installs %d package(s) but autoinstall.yaml asks the installer for none of them, so the installed ISO would lack them:\n  %s",
		len(missing), strings.Join(names, "\n  "))
}

// checkInstallable simulates the installation of pins in root, which has the pool at
// /cdrom, and names the packages apt cannot install. It then compares what apt would
// install with the approved plan: only the requested packages are pinned, so apt
// chooses the versions of their dependencies itself, and the pool also holds the ISO's
// original packages. It uses the pool's source the
// way the installed system will: the layer's cdrom.sources when it has one, else the
// source the installer itself writes (Ubuntu 24.04), which has no Signed-By and so
// relies on the key in trusted.gpg.d.
func checkInstallable(root, suite string, pins []string, approved []ResolvedPackage, nativeArch string) error {
	return checkInstallableAfter(root, suite, pins, nil, approved, nil, nativeArch)
}

// checkInstallableAfter is checkInstallable for pins of which baseline (a subset) are the
// packages the baseline ISO's own autoinstall.yaml asks for. The approved plan does not have
// them or what they pull in, so what apt installs for them alone is allowed when neither the
// plan nor the layer (the packages the layer already installed) names it; a package they name
// must still come at the planned version. The allowance is optional: it never makes a
// package a requirement of the completeness check.
func checkInstallableAfter(root, suite string, pins, baseline []string, approved, layer []ResolvedPackage, nativeArch string) error {
	sources, err := readFileInRoot(root, isoCdromSourcesRel)
	if err != nil {
		return err
	}
	// A file with no stanza (blank, or only comments) counts as none, as it does when the
	// pool is signed.
	// Only the media is read: the installer works offline, and a network source in the same
	// file would let apt pick versions the media does not have (or fail on ones it has).
	offline := offlineSources(sources)
	if hasDeb822Source(offline) {
		err = writeFileInRoot(root, verifyAptDir+"/cdrom.sources", []byte(offline))
	} else {
		err = writeFileInRoot(root, verifyAptDir+"/installer.list", []byte("deb [check-date=no] file:///cdrom "+suite+" main restricted\n"))
	}
	if err != nil {
		return err
	}
	if err := writeFileInRoot(root, verifyListsDir+"/partial/.keep", nil); err != nil {
		return err
	}
	if out, err := isoChrootFn(root, aptOnlyCdrom+" update"); err != nil {
		return fmt.Errorf("verify the package pool: apt cannot read the pool (its index or signature is wrong): %w%s", err, formatCommandOutput(out))
	}
	quoted := make([]string, len(pins))
	for i, p := range pins {
		quoted[i] = shell.QuoteArg(p)
	}
	var allowed []ResolvedPackage
	if len(baseline) > 0 {
		// The pins before the baseline's (the replacement kernel) are installed first, and
		// they can change what apt chooses for a baseline package, so they are part of every
		// simulation; what they pull in on their own is not an allowance.
		lead := 0
		if at := slices.Index(pins, baseline[0]); at > 0 {
			lead = at
		}
		var own []ResolvedPackage
		if lead > 0 {
			lout, lerr := isoChrootFn(root, aptOnlyCdrom+" -s install "+strings.Join(quoted[:lead], " "))
			if lerr != nil {
				return fmt.Errorf("the replacement kernel cannot be installed from the pool: %w%s", lerr, formatCommandOutput(lout))
			}
			own = baselineInstalls(lout, slices.Concat(approved, layer), nativeArch)
		}
		quotedBase := make([]string, len(baseline))
		for i, p := range baseline {
			quotedBase[i] = shell.QuoteArg(p)
		}
		// The installer installs them one after the other, and apt may choose another
		// alternative for a package than it does for the whole list, so every prefix counts.
		same := func(a, b ResolvedPackage) bool { return a.Name == b.Name && a.Version == b.Version && a.Arch == b.Arch }
		for i := 1; i <= len(baseline); i++ {
			bout, berr := isoChrootFn(root, aptOnlyCdrom+" -s install "+strings.Join(append(slices.Clone(quoted[:lead]), quotedBase[:i]...), " "))
			if berr != nil {
				return fmt.Errorf("the packages the ISO's own autoinstall.yaml asks for cannot be installed from the pool: %w%s", berr, formatCommandOutput(bout))
			}
			for _, rp := range baselineInstalls(bout, slices.Concat(approved, layer), nativeArch) {
				if !slices.ContainsFunc(own, func(o ResolvedPackage) bool { return same(o, rp) }) &&
					!slices.ContainsFunc(allowed, func(a ResolvedPackage) bool { return same(a, rp) }) {
					allowed = append(allowed, rp)
				}
			}
		}
	}
	out, err := isoChrootFn(root, aptOnlyCdrom+" -s install "+strings.Join(quoted, " "))
	if err == nil {
		if err := comparePlan(out, approved, allowed, nativeArch, true); err != nil {
			return err
		}
		return checkInstallOrder(root, pins, quoted, approved, allowed, nativeArch)
	}
	// Name the packages the installer would stop on: it installs them one by one.
	var failing []string
	for _, pin := range pins {
		pout, perr := isoChrootFn(root, aptOnlyCdrom+" -s install "+shell.QuoteArg(pin))
		if perr == nil {
			continue
		}
		reason := aptProblemLines(pout, 4)
		failing = append(failing, fmt.Sprintf("  %s\n      %s", pin, strings.Join(reason, "\n      ")))
	}
	var b strings.Builder
	b.WriteString("the package pool cannot install what the installer will ask for, so the installed ISO would stop part way (the installer works offline, from the media).")
	if len(failing) == 0 {
		fmt.Fprintf(&b, " Each package installs alone, but not together:\n      %s", strings.Join(aptProblemLines(out, 8), "\n      "))
	} else {
		b.WriteString(" The installer would stop at:\n")
		if len(failing) > maxReportedPins {
			fmt.Fprintf(&b, "%s\n  ... and %d more\n", strings.Join(failing[:maxReportedPins], "\n"), len(failing)-maxReportedPins)
		} else {
			b.WriteString(strings.Join(failing, "\n") + "\n")
		}
		b.WriteString("Add the packages they depend on to the template, or drop the packages that need them.")
	}
	return errors.New(b.String())
}

// checkInstallOrder checks what the installer does, which is to install the packages one
// after the other: when it reaches a package, the ones before it are installed, and apt
// chooses the dependencies of this one with that state. The steps are simulated as the
// installer's first i packages, for each i below the whole list (the whole list is the
// combined simulation already made), and each must select only what the plan approved.
// A dependency that the order lets apt meet with an unapproved version, because the
// package that pins the approved one comes later, is found here and not by the combined
// simulation.
func checkInstallOrder(root string, pins, quoted []string, approved, allowed []ResolvedPackage, nativeArch string) error {
	for i := 1; i < len(pins); i++ {
		out, err := isoChrootFn(root, aptOnlyCdrom+" -s install "+strings.Join(quoted[:i], " "))
		if err != nil {
			return fmt.Errorf("the installer installs the packages one after the other, and it would stop at %s:\n      %s",
				pins[i-1], strings.Join(aptProblemLines(out, 4), "\n      "))
		}
		if err := comparePlan(out, approved, allowed, nativeArch, false); err != nil {
			return fmt.Errorf("the installer installs the packages one after the other, and at %s (after %d before it):\n%w", pins[i-1], i-1, err)
		}
	}
	return nil
}

// offlineSources returns the deb822 sources with only their media URIs: a stanza with
// none is dropped, and one that lists the media and other repositories keeps the media
// (its other settings stay, so the trust of the media source is the one the installer uses).
func offlineSources(content string) string {
	var out []string
	for _, stanza := range splitDeb822(content) {
		if !deb822HasFields(stanza) {
			continue
		}
		uris := deb822Field(stanza, "URIs")
		var media []string
		for _, u := range uris {
			if isMediaURI(u) {
				media = append(media, u)
			}
		}
		if len(media) == 0 {
			continue
		}
		if len(media) != len(uris) {
			stanza = setDeb822Field(stanza, "URIs", media)
		}
		out = append(out, strings.Join(stanza, "\n"))
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n\n") + "\n"
}

// The lines of `apt-get -s install` that change a package.
var (
	aptInstLine = regexp.MustCompile(`^Inst (\S+)(?: \[[^\]]*\])? \((\S+)[ )]`)
	// With APT::Get::Purge set, apt prints a removal as Purg.
	aptRemvLine = regexp.MustCompile(`^(?:Remv|Purg) (\S+)`)
	// The architecture of the version stanza ("... [amd64])"), which is the architecture of
	// the archive apt would install; the name suffix is printed for foreign ones only.
	aptStanzaArch = regexp.MustCompile(`\[([^\]\s]+)\]\)`)
)

// checkAgainstPlan compares the packages apt would install or remove, read from the
// output of a simulated install, with the packages the overlay approved. A package
// the plan does not have, a version that is not the planned one, an approved package
// apt would not install, and any removal or purge are reported, because the preflight
// checked the plan and the SBOM describes it, not what apt would choose on its own.
func checkAgainstPlan(out string, approved []ResolvedPackage, nativeArch string) error {
	return compareToPlan(out, approved, nativeArch, true)
}

// compareToPlan is checkAgainstPlan; complete also requires every approved package to be
// installed, which only the whole transaction does.
func compareToPlan(out string, approved []ResolvedPackage, nativeArch string, complete bool) error {
	return comparePlan(out, approved, nil, nativeArch, complete)
}

// comparePlan is compareToPlan with allowed packages: apt may install them (at their version
// and architecture) although the plan does not name them, and none of them is required.
func comparePlan(out string, approved, allowed []ResolvedPackage, nativeArch string, complete bool) error {
	planned := map[string][]string{}
	plannedArch := map[string][]string{} // name:version -> architectures
	for _, rp := range slices.Concat(approved, allowed) {
		planned[rp.Name] = append(planned[rp.Name], rp.Version)
		plannedArch[rp.Name+"|"+rp.Version] = append(plannedArch[rp.Name+"|"+rp.Version], rp.Arch)
	}
	var diffs []string
	installs := 0
	seen := map[string][]string{} // name|version -> architectures apt would install
	for _, line := range strings.Split(out, "\n") {
		if m := aptInstLine.FindStringSubmatch(line); m != nil {
			installs++
			name, arch, foreign := strings.Cut(m[1], ":") // a foreign architecture prints name:arch
			if sm := aptStanzaArch.FindStringSubmatch(line); sm != nil {
				arch = sm[1] // what the archive is, all included
			} else if !foreign {
				arch = nativeArch // an older apt prints no architecture for a native one
			}
			seen[name+"|"+m[2]] = append(seen[name+"|"+m[2]], arch)
			versions, known := planned[name]
			switch {
			case !known:
				diffs = append(diffs, fmt.Sprintf("  %s %s: apt would install it, the plan does not have it", m[1], m[2]))
			case !containsString(versions, m[2]):
				diffs = append(diffs, fmt.Sprintf("  %s: apt would install %s, the plan has %s", m[1], m[2], strings.Join(versions, ", ")))
			case arch != "" && archMismatch(plannedArch[name+"|"+m[2]], arch):
				diffs = append(diffs, fmt.Sprintf("  %s %s: apt would install it for %s, the plan has it for %s", name, m[2], arch, strings.Join(plannedArch[name+"|"+m[2]], ", ")))
			}
		} else if m := aptRemvLine.FindStringSubmatch(line); m != nil {
			diffs = append(diffs, fmt.Sprintf("  %s: apt would remove it, the plan removes nothing at install time", m[1]))
		}
	}
	// Every approved package has to be installed too: the SBOM lists the plan, and apt can
	// meet a dependency another way (an alternative that is already there).
	for _, rp := range approved {
		if !complete {
			break
		}
		archs := seen[rp.Name+"|"+rp.Version]
		if len(archs) == 0 || (rp.Arch != "" && !containsString(archs, rp.Arch) && !containsString(archs, "")) {
			label := rp.Name + " " + rp.Version
			if rp.Arch != "" {
				label += " (" + rp.Arch + ")"
			}
			diffs = append(diffs, fmt.Sprintf("  %s: the plan installs it, apt would not", label))
		}
	}
	if len(diffs) == 0 {
		log.Infof("ISO overlay: the pool check found apt installing %d package(s), all as the approved plan has them", installs)
		return nil
	}
	more := ""
	if len(diffs) > maxReportedPins {
		more = fmt.Sprintf("\n  ... and %d more", len(diffs)-maxReportedPins)
		diffs = diffs[:maxReportedPins]
	}
	return fmt.Errorf("the installer would not install what the overlay approved. It names only the requested packages, and apt chooses the rest from the pool, which also holds the ISO's own packages:\n%s%s\n"+
		"Request these packages with an exact version in the template, or drop the packages that need them", strings.Join(diffs, "\n"), more)
}

// archMismatch reports whether none of the planned architectures is arch, compared
// exactly (all is an architecture like any other). A plan entry with no architecture
// recorded matches.
func archMismatch(planned []string, arch string) bool {
	for _, a := range planned {
		if a == "" || a == arch {
			return false
		}
	}
	return true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// aptProblemLines picks the lines of apt's output that say why a package cannot be
// installed.
func aptProblemLines(out string, max int) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "E:") || strings.Contains(t, "Depends:") || strings.Contains(t, "Breaks:") ||
			strings.Contains(t, "Conflicts:") || strings.Contains(t, "not installable") || strings.Contains(t, "unmet dependencies") {
			lines = append(lines, t)
			if len(lines) == max {
				break
			}
		}
	}
	if len(lines) == 0 {
		lines = []string{"apt gave no reason"}
	}
	return lines
}

// withoutPackages returns all without the packages of drop (the same name, version and
// architecture).
func withoutPackages(all, drop []ResolvedPackage) []ResolvedPackage {
	if len(drop) == 0 {
		return all
	}
	type key struct{ name, version, arch string }
	gone := map[key]bool{}
	for _, rp := range drop {
		gone[key{rp.Name, rp.Version, rp.Arch}] = true
	}
	out := make([]ResolvedPackage, 0, len(all))
	for _, rp := range all {
		if !gone[key{rp.Name, rp.Version, rp.Arch}] {
			out = append(out, rp)
		}
	}
	return out
}

// emittedPackages returns the packages of the staged autoinstall.yaml in the order the
// installer installs them, and those of them that the baseline ISO's own file asked for
// (the ones that are not in overlay). Without a staged file it returns overlay as it is; a file
// that cannot be read or decoded is an error. The file is the one the build wrote, which can be
// larger than the baseline's size limit once the overlay's settings are added, so it is read
// without that limit.
func emittedPackages(stage string, overlay []string, nativeArch string) (all, baseline []string, err error) {
	data, err := os.ReadFile(filepath.Join(stage, isoAutoinstallRel))
	if errors.Is(err, fs.ErrNotExist) {
		return overlay, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("verify the package pool: read the staged %s: %w", isoAutoinstallRel, err)
	}
	// The same scope mergeAutoinstall edits, selected before anything is decoded: the nested
	// mapping when there is one, the top level otherwise.
	var top map[string]yaml.Node
	if err := yaml.Unmarshal(data, &top); err != nil {
		return nil, nil, fmt.Errorf("verify the package pool: decode the staged %s: %w", isoAutoinstallRel, err)
	}
	scope := top
	if inner, ok := top["autoinstall"]; ok && inner.Kind == yaml.MappingNode {
		scope = nil
		if err := inner.Decode(&scope); err != nil {
			return nil, nil, fmt.Errorf("verify the package pool: decode the staged %s: %w", isoAutoinstallRel, err)
		}
	}
	if list, ok := scope["packages"]; ok {
		if err := list.Decode(&all); err != nil {
			return nil, nil, fmt.Errorf("verify the package pool: decode the packages of the staged %s: %w", isoAutoinstallRel, err)
		}
	}
	own := map[string]bool{}
	for _, p := range overlay {
		own[autoinstallPackageIdentity(p, nativeArch)] = true
	}
	for _, p := range all {
		if !own[autoinstallPackageIdentity(p, nativeArch)] {
			baseline = append(baseline, p)
		}
	}
	return all, baseline, nil
}

// baselineInstalls lists what apt would install in out (a simulation of the baseline's
// packages) that the plan does not name, so it can be allowed in the comparison. A package
// is named by its name and architecture: a plan entry without one names any, and an "all"
// package replaces the installed instance of any architecture (archReplaces).
func baselineInstalls(out string, plan []ResolvedPackage, nativeArch string) []ResolvedPackage {
	var extra []ResolvedPackage
	for _, line := range strings.Split(out, "\n") {
		m := aptInstLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name, arch, foreign := strings.Cut(m[1], ":")
		if sm := aptStanzaArch.FindStringSubmatch(line); sm != nil {
			arch = sm[1]
		} else if !foreign {
			arch = nativeArch
		}
		if !slices.ContainsFunc(plan, func(rp ResolvedPackage) bool {
			return rp.Name == name && archReplaces(arch, rp.Arch)
		}) {
			extra = append(extra, ResolvedPackage{Name: name, Version: m[2], Arch: arch})
		}
	}
	return extra
}
