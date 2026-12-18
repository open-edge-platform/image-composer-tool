package overlay

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

// Files and file content an ISO overlay adds around the package pool: the apt
// source that trusts the re-signed pool, the GRUB settings, and the autoinstall
// document that tells the installer which kernel and packages to install from it.

const (
	isoCdromSourcesRel = "etc/apt/sources.list.d/cdrom.sources"
	// isoTrustedKeyRel is where the pool's public key goes on an ISO that ships no
	// cdrom.sources (Ubuntu 24.04). That installer writes its own source for the pool
	// without a Signed-By, so apt checks it against the keys in trusted.gpg.d.
	isoTrustedKeyRel  = "etc/apt/trusted.gpg.d/ict-overlay-iso.asc"
	isoGrubDropInRel  = "etc/default/grub.d/99-ict-overlay.cfg"
	isoAutoinstallRel = "autoinstall.yaml"
	isoMD5SumsRel     = "md5sum.txt"
)

// aptSuitePattern is a single apt suite name: it is joined into paths, so it must
// have no separator, and cannot be "." or "..".
var aptSuitePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// cdromSourcesWithKey returns the pool's apt source, as the ISO ships it, with its
// Signed-By key replaced by key. Every other field is kept.
func cdromSourcesWithKey(existing, key string) string {
	signedBy := "Signed-By:\n" + indentKey(key)
	var stanzas []string
	for _, stanza := range splitDeb822(existing) {
		if !deb822HasFields(stanza) {
			stanzas = append(stanzas, strings.Join(stanza, "\n")) // a comment between stanzas
			continue
		}
		var kept []string
		skipping := false
		for _, line := range stanza {
			// A comment line is not a field, and does not end the one before it: apt
			// ignores it, also in the middle of a multi-line Signed-By.
			if line != "" && line[0] != ' ' && line[0] != '\t' && line[0] != '#' {
				skipping = len(line) >= len("Signed-By:") && strings.EqualFold(line[:len("Signed-By:")], "Signed-By:")
			}
			if !skipping {
				kept = append(kept, line)
			}
		}
		stanzas = append(stanzas, strings.Join(kept, "\n")+"\n"+strings.TrimRight(signedBy, "\n"))
	}
	return strings.Join(stanzas, "\n\n") + "\n"
}

// splitDeb822 splits a deb822 file into its stanzas, which are separated by blank
// lines, each as its lines.
func splitDeb822(content string) [][]string {
	var stanzas [][]string
	var cur []string
	for _, line := range strings.Split(strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				stanzas = append(stanzas, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		stanzas = append(stanzas, cur)
	}
	return stanzas
}

// deb822HasFields reports whether a stanza has a field, and is not only comments.
func deb822HasFields(stanza []string) bool {
	for _, line := range stanza {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			return true
		}
	}
	return false
}

// indentKey formats an armored key as the continuation lines of a deb822 field: a
// leading space, and " ." for an empty line.
func indentKey(key string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(key, "\n"), "\n") {
		if strings.HasPrefix(line, "Version:") || strings.HasPrefix(line, "Comment:") {
			continue
		}
		if line == "" {
			b.WriteString(" .\n")
			continue
		}
		b.WriteString(" " + line + "\n")
	}
	return b.String()
}

// suiteFromCdromSources reads the Suites field of a cdrom.sources file.
func suiteFromCdromSources(content string) string {
	for _, stanza := range splitDeb822(content) {
		for i, line := range stanza {
			name, rest, ok := strings.Cut(line, ":")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "Suites") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				continue
			}
			if f := strings.Fields(rest); len(f) > 0 {
				return f[0]
			}
			// A folded value starts on a continuation line. Comment lines between are
			// ignored, as apt does, and the next field ends the search.
			for _, next := range stanza[i+1:] {
				if strings.HasPrefix(strings.TrimSpace(next), "#") {
					continue
				}
				if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break
				}
				if f := strings.Fields(next); len(f) > 0 {
					return f[0]
				}
			}
		}
	}
	return ""
}

// poolSuite finds the apt suite of the ISO's pool: the one its cdrom.sources names,
// else the only suite under dists/.
func poolSuite(isoRoot, cdromSources string) (string, error) {
	if s := suiteFromCdromSources(cdromSources); s != "" {
		// The suite is joined into paths under the ISO and the staging tree.
		if !aptSuitePattern.MatchString(s) {
			return "", fmt.Errorf("the ISO's cdrom.sources names the suite %q, which is not a plain suite name", s)
		}
		return s, nil
	}
	// dists/stable and dists/unstable are links to the real suite; count suites only.
	dists, err := resolveInRootDir(isoRoot, "/dists")
	var entries []os.DirEntry
	if err == nil {
		entries, err = os.ReadDir(dists)
	}
	if err != nil {
		return "", fmt.Errorf("cannot tell which apt suite the ISO's pool serves: no cdrom.sources and no dists/: %w", err)
	}
	var suites []string
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() || !aptSuitePattern.MatchString(e.Name()) {
			continue
		}
		if _, serr := resolveInRoot(isoRoot, "/"+path.Join("dists", e.Name(), "Release")); serr == nil {
			suites = append(suites, e.Name())
		}
	}
	if len(suites) != 1 {
		return "", fmt.Errorf("cannot tell which apt suite the ISO's pool serves: no cdrom.sources and %d suites under dists/ (%s)", len(suites), strings.Join(suites, ", "))
	}
	return suites[0], nil
}

// grubDropIn renders the GRUB settings of overlayPolicy as a drop-in that
// grub-mkconfig sources after /etc/default/grub. It returns "" when the policy sets
// neither. The values were validated to hold no shell metacharacters.
func grubDropIn(policy *config.OverlayPolicy) string {
	if policy == nil || (policy.KernelCmdline == "" && policy.GrubDefault == "") {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Written by image-composer-tool for the ISO overlay.\n")
	if policy.KernelCmdline != "" {
		fmt.Fprintf(&b, "GRUB_CMDLINE_LINUX=\"%s\"\n", policy.KernelCmdline)
	}
	if policy.GrubDefault != "" {
		fmt.Fprintf(&b, "GRUB_DEFAULT=\"%s\"\n", policy.GrubDefault)
	}
	return b.String()
}

// autoinstallDoc is the part of the installer's autoinstall file an ISO overlay
// owns: which source to install, which kernel, and the packages to add from the
// pool.
type autoinstallDoc struct {
	Version  int                `yaml:"version"`
	Source   autoinstallSource  `yaml:"source"`
	Kernel   *autoinstallKernel `yaml:"kernel,omitempty"`
	Packages []string           `yaml:"packages,omitempty"`
	// Interactive makes the installer ask for every setting this file does not
	// give. See renderAutoinstall.
	Interactive []string `yaml:"interactive-sections,omitempty"`
}

type autoinstallSource struct {
	ID string `yaml:"id"`
}

type autoinstallKernel struct {
	Package string `yaml:"package"`
}

// renderAutoinstall writes /autoinstall.yaml. The live-server installer reads that
// file as a complete, unattended configuration and stops with "neither identity nor
// user-data provided" when it is partial; the desktop installer only takes the
// settings it finds. With interactive set (server sources), every section is marked
// interactive, so the server installer asks for what the file does not give, as the
// desktop installer does, and still installs the source, kernel and packages named.
func renderAutoinstall(sourceID, kernelPkg string, packages []string, interactive bool) ([]byte, error) {
	doc := autoinstallDoc{Version: 1, Source: autoinstallSource{ID: sourceID}, Packages: packages}
	if interactive {
		doc.Interactive = []string{"*"}
	}
	if kernelPkg != "" {
		doc.Kernel = &autoinstallKernel{Package: kernelPkg}
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode autoinstall.yaml: %w", err)
	}
	return out, nil
}

// poolInstallSet works out what the installer installs from the pool. kernel is
// the replacement kernel (the one the preflight chose): "name=version" when the
// kernel is being installed from the pool, so a pool that carries another version
// of it does not change which one is installed, and the plain name when the
// baseline already has it. packages are the requested packages as exact
// "name=version" pins, so the installer picks the version the overlay resolved even
// where the pool carries another. Dependencies are left to apt: the pool holds
// everything the plan needs.
func poolInstallSet(template *config.ImageTemplate, plan *ResolutionPlan, report *PreflightReport) (kernel string, packages []string) {
	if rk := template.OverlayPolicy; rk != nil && rk.ReplaceKernel != nil {
		// The preflight already chose the bootable kernel image the request names; a
		// glob such as "linux-*" also matches headers and tools packages, so matching
		// the request again could pick one of those.
		if report != nil && len(report.ReplacementKernels) == 1 {
			kernel = report.ReplacementKernels[0]
		} else {
			kernel = resolvedPackageName(strings.TrimSpace(rk.ReplaceKernel.Package), plan.ToInstall)
		}
	}
	kernelName := kernel
	// A package is one name and architecture: foo:amd64 and foo:i386 are two packages.
	type pkgKey struct{ name, arch string }
	seen := map[pkgKey]bool{}
	var picked []ResolvedPackage
	archsOf := map[string]int{}
	explicit := map[pkgKey]bool{} // requested with an architecture
	for _, token := range plan.Seed {
		matches := matchRequested(token, plan.ToInstall)
		if len(matches) == 0 {
			// A virtual name ("mail-transport-agent") is satisfied by the package the
			// resolver chose to provide it.
			matches = installedProviders(token, plan.ToInstall)
		}
		if len(matches) == 0 {
			// The resolver also takes a name for the versioned package that starts
			// with it ("python3" for python3.10).
			matches = dottedVariants(token, plan.ToInstall)
		}
		if len(matches) == 0 && !slices.Contains(plan.AlreadyPresent, requestedBaseName(PackageManagerAPT, token)) {
			// A request the baseline already satisfies stays in the seed but is not
			// installed again: nothing is missing.
			log.Warnf("ISO overlay: the requested package %q is not an installed package and %d installed packages provide it; the installer is not told to install it by name", token, len(providersOf(token, plan.ToInstall)))
		}
		for _, rp := range matches {
			key := pkgKey{rp.Name, rp.Arch}
			if rp.Name == kernelName {
				continue
			}
			// Every request counts, not only the first to match: "lib*" and
			// "libfoo:i386" both name libfoo's i386 build, and the second one is what
			// says the architecture has to be spelled out.
			if requestedArch(token) != "" {
				explicit[key] = true
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			archsOf[rp.Name]++
			picked = append(picked, rp)
		}
	}
	for _, rp := range picked {
		pin := rp.Name
		// apt needs the architecture to tell the pins apart, and to install a foreign
		// one that was asked for by it; any other pin keeps its plain form.
		if (archsOf[rp.Name] > 1 || explicit[pkgKey{rp.Name, rp.Arch}]) && rp.Arch != "" {
			pin += ":" + rp.Arch
		}
		packages = append(packages, pin+"="+rp.Version)
	}
	sort.Strings(packages)
	if kernelName != "" {
		for _, rp := range plan.ToInstall {
			if rp.Name == kernelName && rp.Version != "" {
				return kernelName + "=" + rp.Version, packages
			}
		}
	}
	return kernel, packages
}

// debArchPattern is a deb architecture name, which tells "foo:i386" from a version
// with an epoch ("foo=1:2.0").
var debArchPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// requestedArch is the architecture a request token names ("libfoo:i386"), or "".
func requestedArch(token string) string {
	parts := strings.Split(token, "_")
	// "libfoo:i386_1.2-1" pins a version after the architecture.
	if name, arch, ok := strings.Cut(parts[0], ":"); ok && !strings.Contains(name, "=") && debArchPattern.MatchString(arch) {
		return arch
	}
	// "libfoo_1.2-1_i386" is the name of the .deb file.
	if len(parts) == 3 && !strings.Contains(parts[0], ":") && debArchPattern.MatchString(parts[2]) {
		return parts[2]
	}
	return ""
}

// archWanted reports whether rp is of the architecture a request names ("" for any;
// an architecture "all" package belongs to every one).
func archWanted(rp ResolvedPackage, wantArch string) bool {
	return wantArch == "" || rp.Arch == "" || rp.Arch == "all" || rp.Arch == wantArch
}

// matchRequested returns the packages to install that a request token names: by
// name, or by glob when the token has wildcards.
func matchRequested(token string, toInstall []ResolvedPackage) []ResolvedPackage {
	base := requestedBaseName(PackageManagerAPT, token)
	// A request for foo:i386 names that architecture only (an arch "all" package
	// belongs to every one).
	wantArch := requestedArch(token)
	var out []ResolvedPackage
	for _, rp := range toInstall {
		if !archWanted(rp, wantArch) {
			continue
		}
		if rp.Name == base {
			out = append(out, rp)
		} else if strings.ContainsAny(base, "*?[") {
			if ok, err := path.Match(base, rp.Name); err == nil && ok {
				out = append(out, rp)
			}
		}
	}
	return out
}

// providersOf returns the packages to install that provide the virtual name a
// request token names.
func providersOf(token string, toInstall []ResolvedPackage) []ResolvedPackage {
	base := requestedBaseName(PackageManagerAPT, token)
	wantArch := requestedArch(token)
	var out []ResolvedPackage
	for _, rp := range toInstall {
		if !archWanted(rp, wantArch) {
			continue
		}
		for _, prov := range rp.Provides {
			if basePackageName(strings.TrimSpace(prov)) == base {
				out = append(out, rp)
				break
			}
		}
	}
	return out
}

// versionedSuffix is what follows the dot in a versioned variant such as python3.10.
var versionedSuffix = regexp.MustCompile(`^[0-9][0-9.]*$`)

// dottedVariants returns the package to install whose name is the requested name and
// a dotted version ("python3" -> "python3.10"), the fallback the dependency resolver
// applies when a request matches no package by name. It returns nothing when there
// is not exactly one such package.
func dottedVariants(token string, toInstall []ResolvedPackage) []ResolvedPackage {
	base := requestedBaseName(PackageManagerAPT, token)
	if strings.ContainsAny(base, "*?[") {
		return nil
	}
	wantArch := requestedArch(token)
	var out []ResolvedPackage
	for _, rp := range toInstall {
		if !archWanted(rp, wantArch) || !strings.HasPrefix(rp.Name, base+".") {
			continue
		}
		if versionedSuffix.MatchString(strings.TrimPrefix(rp.Name, base+".")) {
			out = append(out, rp)
		}
	}
	if len(out) != 1 {
		return nil
	}
	return out
}

// installedProviders returns the provider of a virtual request when exactly one
// package provides it. checkPoolRequests refuses a request with several, so none is
// chosen here for one that nothing provides either.
func installedProviders(token string, toInstall []ResolvedPackage) []ResolvedPackage {
	if out := providersOf(token, toInstall); len(out) == 1 {
		return out
	}
	return nil
}

// checkPoolRequests refuses a request that names no package of the plan and that
// several packages provide: the resolver picked one, but the plan does not say which,
// and the installer would be left to choose.
func checkPoolRequests(plan *ResolutionPlan) error {
	var ambiguous []string
	for _, token := range plan.Seed {
		if len(matchRequested(token, plan.ToInstall)) > 0 {
			continue
		}
		if p := providersOf(token, plan.ToInstall); len(p) > 1 {
			names := make([]string, len(p))
			for i, rp := range p {
				names[i] = rp.Name
			}
			sort.Strings(names)
			ambiguous = append(ambiguous, fmt.Sprintf("%s (provided by %s)", token, strings.Join(names, ", ")))
		}
	}
	if len(ambiguous) > 0 {
		return fmt.Errorf("the installer cannot be told which package to install for %s; request one of the providers by name", strings.Join(ambiguous, "; "))
	}
	return nil
}

// resolvedPackageName resolves a kernel package request (a name or glob) to the
// concrete package the plan installs, or "" when it is not being installed.
func resolvedPackageName(request string, toInstall []ResolvedPackage) string {
	matches := matchRequested(request, toInstall)
	if len(matches) == 0 {
		return ""
	}
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = m.Name
	}
	sort.Strings(names)
	return names[0]
}

// updateMD5Sums returns md5sum.txt updated for the staged files: an entry per file
// is replaced when the ISO lists it and appended when it does not. rels are the
// files' paths relative to stage. The installer's "check disc" and tools such as
// casper-md5check read this file, so it has to stay true to the media.
func updateMD5Sums(existing []byte, stage string, rels []string) ([]byte, error) {
	var lines []string
	for _, l := range strings.Split(string(existing), "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			lines = append(lines, l)
		}
	}
	index := map[string]int{}
	marker := map[int]byte{} // ' ' for a text entry, '*' for a binary one
	for i, l := range lines {
		// "<sum> <marker><name>": md5sum -b writes "*" where a text entry has a space.
		if sp := strings.IndexByte(l, ' '); sp > 0 && sp+2 <= len(l) && (l[sp+1] == ' ' || l[sp+1] == '*') {
			// "./casper/x" and "casper/x" name the same file.
			index[strings.TrimPrefix(l[sp+2:], "./")] = i
			marker[i] = l[sp+1]
		}
	}
	sort.Strings(rels)
	for _, rel := range rels {
		sum, err := fileMD5(filepath.Join(stage, rel))
		if err != nil {
			return nil, fmt.Errorf("checksum %s: %w", rel, err)
		}
		if i, ok := index[rel]; ok {
			lines[i] = sum + " " + string(marker[i]) + "./" + rel
		} else {
			lines = append(lines, sum+"  ./"+rel)
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// fileMD5 streams the file, so the layer and the pool debs are not held in memory.
func fileMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
