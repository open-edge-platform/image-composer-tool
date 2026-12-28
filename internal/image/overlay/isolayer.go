package overlay

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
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

// isMediaURI reports whether a source URI is the root of the installer's media:
// /cdrom, where the installer mounts it, or a cdrom: URI. Another local repository
// (file:///srv/repo), and a repository below the root (file:///cdrom/vendor, which
// has its own dists/), is not the media's pool.
func isMediaURI(u string) bool {
	// apt reads file:/cdrom and file:///cdrom alike.
	switch u {
	case "file:///cdrom", "file:///cdrom/", "file:/cdrom", "file:/cdrom/":
		return true
	}
	// cdrom:[label]/path: the path after the label is a repository below the root.
	if rest, ok := strings.CutPrefix(u, "cdrom:"); ok {
		_, after, found := strings.Cut(rest, "]")
		return found && (after == "" || after == "/")
	}
	return false
}

// hasDeb822Source reports whether a deb822 file has a stanza with a field, as
// opposed to being empty or only comments.
func hasDeb822Source(content string) bool {
	for _, stanza := range splitDeb822(content) {
		if deb822HasFields(stanza) {
			return true
		}
	}
	return false
}

// hasBinaryType reports whether a stanza's Types include deb (a stanza with no Types
// field is taken to).
func hasBinaryType(stanza []string) bool {
	types := deb822Field(stanza, "Types")
	return len(types) == 0 || slices.Contains(types, "deb")
}

// isMediaSource reports whether a stanza is an enabled source on the install media.
func isMediaSource(stanza []string) bool {
	// apt reads these as false: no, false, 0 and off (and the true ones likewise).
	if en := deb822Field(stanza, "Enabled"); len(en) > 0 {
		switch strings.ToLower(en[0]) {
		case "no", "false", "0", "off":
			return false
		}
	}
	for _, u := range deb822Field(stanza, "URIs") {
		if isMediaURI(u) {
			return true
		}
	}
	return false
}

// enablesArch reports whether a stanza makes apt read the index of the architecture:
// Architectures names them (all of the system's when absent), and Architectures-Add and
// Architectures-Remove change that list.
func enablesArch(stanza []string, arch string) bool {
	archs := deb822Field(stanza, "Architectures")
	on := len(archs) == 0 || slices.Contains(archs, arch)
	if slices.Contains(deb822Field(stanza, "Architectures-Add"), arch) {
		on = true
	}
	if slices.Contains(deb822Field(stanza, "Architectures-Remove"), arch) {
		on = false
	}
	return on
}

// hasSourceEntries reports whether the sources file has any entry besides comments.
func hasSourceEntries(content string) bool {
	for _, stanza := range splitDeb822(content) {
		if deb822HasFields(stanza) {
			return true
		}
	}
	return false
}

// listsSuite reports whether the stanza lists the suite or a name that leads to the
// same directory: a source for an alias exposes the same indexes.
func listsSuite(stanza []string, suite string, sameRelease func(string) bool) bool {
	for _, s := range deb822Field(stanza, "Suites") {
		// A suite ending in / is an exact repository path, not a directory of dists/, so
		// it is never an alias of the suite.
		if s == suite || (sameRelease != nil && !strings.HasSuffix(s, "/") && sameRelease(s)) {
			return true
		}
	}
	return false
}

// namedSuiteWithoutComponents reports whether an enabled binary media source for the
// suite and architecture names a suite of dists/ and lists no Components: apt requires
// them there, and only the exact path of a repository (ending in /) goes without.
func namedSuiteWithoutComponents(sources, suite, arch string, sameRelease func(string) bool) bool {
	if strings.HasSuffix(suite, "/") {
		return false
	}
	for _, stanza := range splitDeb822(sources) {
		if deb822HasFields(stanza) && isMediaSource(stanza) && hasBinaryType(stanza) && listsSuite(stanza, suite, sameRelease) &&
			enablesArch(stanza, arch) && len(deb822Field(stanza, "Components")) == 0 {
			return true
		}
	}
	return false
}

// mediaComponents returns the components the enabled binary media sources of
// cdrom.sources list for the suite and architecture, and whether there is such a
// source. A source with no Components field (a suite path) is taken to list them all.
func mediaComponents(sources, suite, arch string, sameRelease func(string) bool) (components []string, found, all bool) {
	for _, stanza := range splitDeb822(sources) {
		if !deb822HasFields(stanza) || !isMediaSource(stanza) || !hasBinaryType(stanza) || !listsSuite(stanza, suite, sameRelease) || !enablesArch(stanza, arch) {
			continue
		}
		found = true
		c := deb822Field(stanza, "Components")
		if len(c) == 0 {
			all = true
		}
		components = append(components, c...)
	}
	return components, found, all
}

// cdromSourcesWithKey returns the apt sources of the ISO's pool, as the ISO ships
// them, with the Signed-By key of the pool's source replaced by key. The pool's source
// is the enabled stanza for the media (a file: or cdrom: URI) that lists the suite the
// overlay re-signs. A Signed-By applies to a whole stanza, so a stanza that lists other
// suites too is split in two: the re-signed suite takes the new key and the others keep
// their own. A stanza that mixes the media with another URI cannot be scoped, and is an
// error. Every other stanza and field is kept. When no stanza is the pool's the key
// cannot be scoped, and that is an error: rewriting every source would break the ones
// the overlay did not re-sign.
func cdromSourcesWithKey(existing, key, suite string, sameRelease func(string) bool) (string, error) {
	signedBy := "Signed-By:\n" + indentKey(key)
	stanzasOf := splitDeb822(existing)
	// A stanza is the pool's when it lists the suite or a name that leads to its Release
	// file: both are read from the file that is re-signed.
	isPool := func(stanza []string) bool {
		return isMediaSource(stanza) && listsSuite(stanza, suite, sameRelease)
	}
	anyPool := false
	for _, stanza := range stanzasOf {
		if deb822HasFields(stanza) && isPool(stanza) {
			anyPool = true
		}
	}
	if !anyPool && hasDeb822Source(existing) {
		return "", fmt.Errorf("no source of cdrom.sources is the installer media (file:///cdrom) for the suite %q, so the pool's key cannot be set for it alone", suite)
	}
	var stanzas []string
	for _, stanza := range stanzasOf {
		if !deb822HasFields(stanza) {
			stanzas = append(stanzas, strings.Join(stanza, "\n")) // a comment between stanzas
			continue
		}
		if !isPool(stanza) {
			stanzas = append(stanzas, strings.Join(stanza, "\n"))
			continue
		}
		var others []string
		for _, u := range deb822Field(stanza, "URIs") {
			if !isMediaURI(u) {
				// The URI is not quoted: it can carry credentials.
				return "", fmt.Errorf("a source of cdrom.sources lists the media and another repository in one stanza, so the pool's key cannot be set for the media alone")
			}
		}
		// A suite name that leads to the same Release file (stable, an alias of the
		// suite) is served by the re-signed file, and takes the new key with it.
		ownSuites := []string{}
		for _, s := range deb822Field(stanza, "Suites") {
			if s == suite || (sameRelease != nil && sameRelease(s)) {
				ownSuites = append(ownSuites, s)
			} else {
				others = append(others, s)
			}
		}
		own := stanza
		if len(others) > 0 {
			own = setDeb822Field(stanza, "Suites", ownSuites)
		}
		stanzas = append(stanzas, strings.Join(withoutField(own, "Signed-By"), "\n")+"\n"+strings.TrimRight(signedBy, "\n"))
		if len(others) > 0 {
			stanzas = append(stanzas, strings.Join(setDeb822Field(stanza, "Suites", others), "\n"))
		}
	}
	return strings.Join(stanzas, "\n\n") + "\n", nil
}

// withoutField returns the lines of a stanza without the field name and its
// continuation lines. A comment line is not a field, and does not end the one before
// it: apt ignores it, also in the middle of a multi-line value.
func withoutField(stanza []string, name string) []string {
	var kept []string
	skipping := false
	for _, line := range stanza {
		if line != "" && line[0] != ' ' && line[0] != '\t' && line[0] != '#' {
			skipping = len(line) > len(name) && strings.EqualFold(line[:len(name)+1], name+":")
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	return kept
}

// setDeb822Field returns the stanza with the field name given the values, in the
// place of the field, or at the end when the stanza has none.
func setDeb822Field(stanza []string, name string, values []string) []string {
	var out []string
	skipping, done := false, false
	for _, line := range stanza {
		if line != "" && line[0] != ' ' && line[0] != '\t' && line[0] != '#' {
			skipping = len(line) > len(name) && strings.EqualFold(line[:len(name)+1], name+":")
			if skipping && !done {
				out = append(out, name+": "+strings.Join(values, " "))
				done = true
			}
		}
		if !skipping {
			out = append(out, line)
		}
	}
	if !done {
		out = append(out, name+": "+strings.Join(values, " "))
	}
	return out
}

// deb822Field returns the whitespace-separated values of a field of a stanza,
// including the continuation lines of a folded value. Comment lines are ignored.
func deb822Field(stanza []string, name string) []string {
	var out []string
	in := false
	for _, line := range stanza {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			k, rest, ok := strings.Cut(line, ":")
			in = ok && strings.EqualFold(strings.TrimSpace(k), name)
			if in {
				out = append(out, strings.Fields(rest)...)
			}
			continue
		}
		if in {
			out = append(out, strings.Fields(line)...)
		}
	}
	return out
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
	suite, _ := mediaSuite(content, "")
	return suite
}

// mediaSuite returns the suite of the enabled binary media source for the
// architecture; an empty arch accepts any. otherArch reports that the file has media
// sources, but none for the architecture: the suite cannot then be taken from another
// entry, which the installer would not read for this build.
func mediaSuite(content, arch string) (suite string, otherArch bool) {
	stanzas := splitDeb822(content)
	// The suite of the media's own source: another source (a network one listed first)
	// names suites of its own, and the pool serves the one the media has.
	// Only a binary source: a deb-src stanza has no binary index to stage packages in.
	for _, stanza := range stanzas {
		suites := namedSuites(deb822Field(stanza, "Suites"))
		if len(suites) == 0 || !isMediaSource(stanza) || !hasBinaryType(stanza) {
			continue
		}
		if arch != "" && !enablesArch(stanza, arch) {
			otherArch = true
			continue
		}
		return suites[0], false
	}
	if otherArch {
		return "", true
	}
	// Without a recognisable media source, the first suite there is.
	for _, stanza := range stanzas {
		if suites := namedSuites(deb822Field(stanza, "Suites")); len(suites) > 0 {
			return suites[0], false
		}
	}
	return "", false
}

// namedSuites drops the exact repository paths (ending in /): they are not a directory
// of dists/, so there is no pool of the overlay's to extend in them.
func namedSuites(suites []string) []string {
	var named []string
	for _, s := range suites {
		if !strings.HasSuffix(s, "/") {
			named = append(named, s)
		}
	}
	return named
}

// poolSuite finds the apt suite of the ISO's pool: the one its cdrom.sources names,
// else the only suite under dists/.
func poolSuite(isoRoot, cdromSources, arch string) (string, error) {
	s, otherArch := mediaSuite(cdromSources, arch)
	if otherArch {
		return "", fmt.Errorf("the ISO's cdrom.sources has no enabled media source for the architecture %s", arch)
	}
	if s != "" {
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
// settings it finds. With interactive set, every section is marked interactive, so the
// installer asks for what the file does not give and still installs the source, kernel
// and packages named. Without it the installer applies its defaults to every section the
// file does not set, a whole-disk erase included.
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

// mergeAutoinstall sets the overlay's source, kernel and packages in the /autoinstall.yaml
// the baseline ISO carries and keeps everything else in it (identity, storage,
// late-commands, interactive-sections, comments), so an unattended baseline stays
// unattended. The overlay's source id replaces the baseline's (its other source settings
// stay); a kernel package replaces the baseline's kernel choice (the installer takes a
// package or a flavour, not both); the overlay's packages are added to the baseline's list,
// replacing an entry of the same package, and so is an entry for any other package the overlay
// requested (requested, which also holds the ones the source already has). A baseline entry
// for a package the replacement removes (removed) is dropped, so it cannot bring it back. Settings nested under a top-level "autoinstall"
// mapping are merged inside it.
func mergeAutoinstall(base []byte, sourceID, kernelPkg string, packages, requested, removed []string, nativeArch string, interactive bool) ([]byte, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(base))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("read the ISO's autoinstall.yaml: %w", err)
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("the ISO's autoinstall.yaml must hold exactly one YAML document")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the ISO's autoinstall.yaml is not a mapping of settings")
	}
	// With a repeated key, an alias or a merge key the installer could read another value
	// than the node the overlay edits, so such a file is refused.
	if err := rejectDuplicateKeys(&doc, "the ISO's autoinstall.yaml"); err != nil {
		return nil, err
	}
	if err := rejectAliasesAndMergeKeys(&doc); err != nil {
		return nil, err
	}
	root := doc.Content[0]
	// Ubuntu 24.04 and later also accept the settings under a top-level "autoinstall" key.
	if inner := autoinstallKey(root, "autoinstall"); inner != nil {
		if inner.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("the ISO's autoinstall.yaml has an \"autoinstall\" value (line %d) that is not a mapping of settings", inner.Line)
		}
		root = inner
	}
	if autoinstallKey(root, "version") == nil {
		autoinstallSet(root, "version", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"})
	}
	source := autoinstallMapping(root, "source")
	autoinstallSet(source, "id", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: sourceID})
	if kernelPkg != "" {
		kernel := autoinstallMapping(root, "kernel")
		autoinstallDelete(kernel, "flavor")
		autoinstallSet(kernel, "package", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: kernelPkg})
	}
	if interactive {
		if err := askForEverySection(root); err != nil {
			return nil, err
		}
	}
	// The kernel is installed separately, so a baseline entry for the kernel package is
	// dropped like one for an overlay package.
	list := autoinstallKey(root, "packages")
	if list != nil && list.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("the ISO's autoinstall.yaml has packages that are not a list")
	}
	if len(packages) > 0 || ((kernelPkg != "" || len(requested) > 0 || len(removed) > 0) && list != nil) {
		if list == nil {
			list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			autoinstallSet(root, "packages", list)
		}
		added := map[string]bool{}
		for _, pkg := range packages {
			added[autoinstallPackageIdentity(pkg, nativeArch)] = true
		}
		if kernelPkg != "" {
			added[autoinstallPackageIdentity(kernelPkg, nativeArch)] = true
		}
		for _, name := range requested {
			added[autoinstallPackageIdentity(name, nativeArch)] = true
		}
		gone := map[string]bool{}
		for _, name := range removed {
			gone[name] = true
		}
		kept := list.Content[:0:0]
		for _, entry := range list.Content {
			identity := autoinstallPackageIdentity(entry.Value, nativeArch)
			if entry.Kind == yaml.ScalarNode && (added[identity] || gone[strings.SplitN(identity, ":", 2)[0]]) {
				continue
			}
			kept = append(kept, entry)
		}
		for _, pkg := range packages {
			kept = append(kept, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: pkg})
		}
		list.Content = kept
	}
	var out strings.Builder
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("encode autoinstall.yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode autoinstall.yaml: %w", err)
	}
	return []byte(out.String()), nil
}

// askForEverySection sets interactive-sections to "*" in the baseline's file, so the
// installer asks for what the file does not give. A list the baseline has is replaced.
func askForEverySection(root *yaml.Node) error {
	if list := autoinstallKey(root, "interactive-sections"); list != nil && list.Kind != yaml.SequenceNode {
		return fmt.Errorf("the ISO's autoinstall.yaml has interactive-sections (line %d) that is not a list", list.Line)
	}
	autoinstallSet(root, "interactive-sections", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq",
		Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "*"}}})
	return nil
}

// autoinstallPackageIdentity is the package an entry ("name", "name=version",
// "name:arch=version", "name/release") names: "hello", "hello:amd64" and "hello/resolute"
// are one package on an amd64 ISO, and so is "hello:all" for an architecture-independent one.
func autoinstallPackageIdentity(entry, nativeArch string) string {
	name, _, _ := strings.Cut(entry, "=")
	name, _, _ = strings.Cut(name, "/")
	base, arch, hasArch := strings.Cut(name, ":")
	if !hasArch || arch == nativeArch || arch == "all" {
		return base
	}
	return name
}

// rejectAliasesAndMergeKeys fails when the tree uses a YAML alias or a merge key.
func rejectAliasesAndMergeKeys(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("the ISO's autoinstall.yaml uses a YAML alias (line %d); the overlay cannot edit it safely. Write the values out in the file", n.Line)
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Tag == "!!merge" {
				return fmt.Errorf("the ISO's autoinstall.yaml uses a YAML merge key (line %d); the overlay cannot edit it safely. Write the values out in the file", n.Content[i].Line)
			}
		}
	}
	for _, c := range n.Content {
		if err := rejectAliasesAndMergeKeys(c); err != nil {
			return err
		}
	}
	return nil
}

// autoinstallKey returns the value of key in the mapping m, or nil.
func autoinstallKey(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// autoinstallSet sets key in the mapping m to val.
func autoinstallSet(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, val)
}

// autoinstallDelete removes key from the mapping m.
func autoinstallDelete(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// autoinstallMapping returns the mapping under key in m, creating it when needed.
func autoinstallMapping(m *yaml.Node, key string) *yaml.Node {
	if v := autoinstallKey(m, key); v != nil && v.Kind == yaml.MappingNode {
		return v
	}
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	autoinstallSet(m, key, v)
	return v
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

// checkPoolArchitectures refuses a package of an architecture other than the ISO's own. The
// pool index is the native one, and nothing in the build enables a foreign architecture in
// the installed system (dpkg and apt do), so apt would not use such a package even when a
// request names it ("libfoo:i386"). Architecture-independent packages ("all") are fine.
func checkPoolArchitectures(plan *ResolutionPlan, native string) error {
	var bad []string
	for _, rp := range plan.ToInstall {
		if rp.Arch != "" && rp.Arch != "all" && rp.Arch != native {
			bad = append(bad, rp.Name+":"+rp.Arch)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("the plan installs %s, which are not of the ISO's architecture %s; an ISO overlay installs packages of %s and of architecture all only, because the installed system is not set up for another architecture", strings.Join(bad, ", "), native, native)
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

// dropMD5Entries removes the lines of md5sum.txt that name one of the files.
func dropMD5Entries(sums []byte, files []string) []byte {
	if len(files) == 0 {
		return sums
	}
	drop := map[string]bool{}
	for _, f := range files {
		drop[strings.TrimPrefix(strings.TrimLeft(f, "/"), "./")] = true
	}
	var kept []string
	for _, l := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		if sp := strings.IndexByte(l, ' '); sp > 0 && sp+2 <= len(l) && drop[strings.TrimPrefix(l[sp+2:], "./")] {
			continue
		}
		kept = append(kept, l)
	}
	return []byte(strings.Join(kept, "\n") + "\n")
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
