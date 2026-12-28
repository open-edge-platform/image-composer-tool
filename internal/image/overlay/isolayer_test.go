package overlay

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gopkg.in/yaml.v3"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
)

const testArmoredKey = `-----BEGIN PGP PUBLIC KEY BLOCK-----
Comment: test

mDMEawmMbhYJKwYBBAHaRw8BAQdA
=Prdy
-----END PGP PUBLIC KEY BLOCK-----
`

const canonicalCdromSources = `Types: deb
URIs: file:///cdrom
Suites: resolute
Components: main restricted
Check-Date: no
Signed-By:
 -----BEGIN PGP PUBLIC KEY BLOCK-----
 .
 mDMEao6BrBYJKwYBBAHaRw8B
 =Prdy
 -----END PGP PUBLIC KEY BLOCK-----
`

func TestCdromSourcesWithKeyReplacesOnlyTheKey(t *testing.T) {
	t.Parallel()
	got, err := cdromSourcesWithKey(canonicalCdromSources, testArmoredKey, "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"Types: deb\n", "URIs: file:///cdrom\n", "Suites: resolute\n", "Components: main restricted\n", "Check-Date: no\n"} {
		if !strings.Contains(got, keep) {
			t.Errorf("field %q was lost:\n%s", keep, got)
		}
	}
	if strings.Contains(got, "mDMEao6BrBYJ") {
		t.Errorf("the old key survived:\n%s", got)
	}
	if !strings.Contains(got, " mDMEawmMbhYJKwYBBAHaRw8BAQdA\n") || !strings.HasSuffix(got, " -----END PGP PUBLIC KEY BLOCK-----\n") {
		t.Errorf("the new key is missing or malformed:\n%s", got)
	}
	if strings.Count(got, "Signed-By:") != 1 {
		t.Errorf("want exactly one Signed-By field:\n%s", got)
	}
	if !strings.Contains(got, " .\n") {
		t.Errorf("the blank line in the armored key must be written as ' .':\n%s", got)
	}
	if strings.Contains(got, "Comment:") {
		t.Errorf("armor headers must be dropped from an inline key:\n%s", got)
	}
}

func TestCdromSourcesWithKeyKeepsFieldsAfterTheKey(t *testing.T) {
	t.Parallel()
	existing := "Types: deb\nSigned-By:\n -----BEGIN-----\n old\n -----END-----\nURIs: file:///cdrom\nSuites: resolute\n"
	got, err := cdromSourcesWithKey(existing, testArmoredKey, "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "URIs: file:///cdrom\n") || strings.Contains(got, " old\n") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestPoolSuite(t *testing.T) {
	t.Parallel()
	iso := t.TempDir()
	if got, err := poolSuite(iso, canonicalCdromSources, ""); err != nil || got != "resolute" {
		t.Fatalf("from cdrom.sources: %q, %v", got, err)
	}
	if _, err := poolSuite(iso, "", ""); err == nil {
		t.Fatal("no cdrom.sources and no dists must be an error")
	}
	for _, s := range []string{"noble"} {
		if err := os.MkdirAll(filepath.Join(iso, "dists", s), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(iso, "dists", s, "Release"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := poolSuite(iso, "", ""); err != nil || got != "noble" {
		t.Fatalf("from dists: %q, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(iso, "dists", "resolute"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(iso, "dists", "resolute", "Release"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := poolSuite(iso, "", ""); err == nil {
		t.Fatal("two suites and no cdrom.sources is ambiguous and must be an error")
	}
}

func TestPoolSuiteIgnoresTheStableAndUnstableLinks(t *testing.T) {
	t.Parallel()
	iso := t.TempDir()
	if err := os.MkdirAll(filepath.Join(iso, "dists", "resolute"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(iso, "dists", "resolute", "Release"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// A real Ubuntu pool carries these two links to the suite.
	for _, link := range []string{"stable", "unstable"} {
		if err := os.Symlink("resolute", filepath.Join(iso, "dists", link)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := poolSuite(iso, "", ""); err != nil || got != "resolute" {
		t.Fatalf("poolSuite = %q, %v; the links are not extra suites", got, err)
	}
}

func TestGrubDropIn(t *testing.T) {
	t.Parallel()
	if got := grubDropIn(nil); got != "" {
		t.Errorf("nil policy = %q", got)
	}
	if got := grubDropIn(&config.OverlayPolicy{}); got != "" {
		t.Errorf("empty policy = %q", got)
	}
	got := grubDropIn(&config.OverlayPolicy{KernelCmdline: "quiet xe.max_vfs=7", GrubDefault: "Advanced options for Ubuntu>Ubuntu, with Linux 7.3-intel"})
	for _, want := range []string{`GRUB_CMDLINE_LINUX="quiet xe.max_vfs=7"` + "\n", `GRUB_DEFAULT="Advanced options for Ubuntu>Ubuntu, with Linux 7.3-intel"` + "\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	only := grubDropIn(&config.OverlayPolicy{GrubDefault: "0"})
	if strings.Contains(only, "GRUB_CMDLINE_LINUX") {
		t.Errorf("a setting the policy does not set must not be written:\n%s", only)
	}
}

func TestRenderAutoinstall(t *testing.T) {
	t.Parallel()
	out, err := renderAutoinstall("ubuntu-desktop-minimal-nvl", "linux-image-7.3-intel", []string{"a=1", "b=2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int
		Source  struct{ ID string }
		Kernel  struct{ Package string }
		Pkgs    []string `yaml:"packages"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 || doc.Source.ID != "ubuntu-desktop-minimal-nvl" || doc.Kernel.Package != "linux-image-7.3-intel" || len(doc.Pkgs) != 2 {
		t.Fatalf("doc = %+v\n%s", doc, out)
	}
	noKernel, err := renderAutoinstall("s", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(noKernel), "kernel") || strings.Contains(string(noKernel), "packages") {
		t.Fatalf("empty sections must be omitted:\n%s", noKernel)
	}
	// The desktop installer takes a partial file as it is.
	if strings.Contains(string(out), "interactive-sections") {
		t.Fatalf("a desktop autoinstall must not set interactive-sections:\n%s", out)
	}
}

// The live-server installer rejects a partial autoinstall file ("neither identity
// nor user-data provided") unless the sections are interactive.
func TestRenderAutoinstallServerIsInteractive(t *testing.T) {
	t.Parallel()
	out, err := renderAutoinstall("ubuntu-server-ict", "linux-image-7.3-intel", []string{"hello=2.10-5build1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Interactive []string `yaml:"interactive-sections"`
		Source      struct{ ID string }
		Pkgs        []string `yaml:"packages"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Interactive) != 1 || doc.Interactive[0] != "*" || doc.Source.ID != "ubuntu-server-ict" || len(doc.Pkgs) != 1 {
		t.Fatalf("doc = %+v\n%s", doc, out)
	}
}

func installPlan() *ResolutionPlan {
	return &ResolutionPlan{
		Seed: []string{"hello", "build-essential_12.12ubuntu2", "libva*", "linux-image-*-intel", "linux-headers-7.3-intel", "gone"},
		ToInstall: []ResolvedPackage{
			{Name: "hello", Version: "2.10-5build1"},
			{Name: "build-essential", Version: "12.12ubuntu2"},
			{Name: "libva2", Version: "2.24.1"},
			{Name: "libva-drm2", Version: "2.24.1"},
			{Name: "linux-image-7.3-intel", Version: "261014t080608z-resolute1"},
			{Name: "linux-headers-7.3-intel", Version: "261014t080608z-resolute1"},
			{Name: "libdependency1", Version: "9"}, // a dependency, not requested
		},
	}
}

func TestPoolInstallSet(t *testing.T) {
	t.Parallel()
	template := &config.ImageTemplate{OverlayPolicy: &config.OverlayPolicy{
		ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-*-intel"},
	}}
	kernel, pkgs := poolInstallSet(template, installPlan(), nil)
	if kernel != "linux-image-7.3-intel=261014t080608z-resolute1" {
		t.Errorf("kernel = %q, want the glob resolved to the concrete package, pinned to its version", kernel)
	}
	want := []string{
		"build-essential=12.12ubuntu2",
		"hello=2.10-5build1",
		"libva-drm2=2.24.1",
		"libva2=2.24.1",
		"linux-headers-7.3-intel=261014t080608z-resolute1",
	}
	if strings.Join(pkgs, ",") != strings.Join(want, ",") {
		t.Errorf("packages = %v, want %v (sorted pins, the kernel and dependencies left out)", pkgs, want)
	}
}

func TestPoolInstallSetWithoutAKernelSwap(t *testing.T) {
	t.Parallel()
	kernel, pkgs := poolInstallSet(&config.ImageTemplate{}, installPlan(), nil)
	if kernel != "" {
		t.Errorf("kernel = %q, want none", kernel)
	}
	found := false
	for _, p := range pkgs {
		found = found || strings.HasPrefix(p, "linux-image-7.3-intel=")
	}
	if !found {
		t.Errorf("without replaceKernel the kernel package is an ordinary requested package: %v", pkgs)
	}
}

func TestUpdateMD5Sums(t *testing.T) {
	t.Parallel()
	stage := t.TempDir()
	for rel, content := range map[string]string{"casper/install-sources.yaml": "new catalog", "autoinstall.yaml": "ai"} {
		if err := os.MkdirAll(filepath.Join(stage, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	existing := "d41d8cd98f00b204e9800998ecf8427e  ./.disk/base_installable\n" +
		"00000000000000000000000000000000  ./casper/install-sources.yaml\n"
	out, err := updateMD5Sums([]byte(existing), stage, []string{"casper/install-sources.yaml", "autoinstall.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	sum := func(s string) string { m := md5.Sum([]byte(s)); return hex.EncodeToString(m[:]) }
	want := "d41d8cd98f00b204e9800998ecf8427e  ./.disk/base_installable\n" +
		sum("new catalog") + "  ./casper/install-sources.yaml\n" +
		sum("ai") + "  ./autoinstall.yaml\n"
	if string(out) != want {
		t.Fatalf("md5sum.txt =\n%s\nwant\n%s", out, want)
	}
	if _, err := updateMD5Sums([]byte(existing), stage, []string{"missing"}); err == nil {
		t.Fatal("a file that was not staged must be an error")
	}
}

// A replacement kernel the baseline already has is not in the install set, but the
// catalog and autoinstall must still name it.
func TestPoolInstallSetNamesAReplacementKernelTheBaselineAlreadyHas(t *testing.T) {
	t.Parallel()
	template := &config.ImageTemplate{OverlayPolicy: &config.OverlayPolicy{
		ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-7.0.0-30-generic"},
	}}
	plan := &ResolutionPlan{}
	if kernel, _ := poolInstallSet(template, plan, nil); kernel != "" {
		t.Fatalf("kernel = %q without a report, want none", kernel)
	}
	report := &PreflightReport{ReplacementKernels: []string{"linux-image-7.0.0-30-generic"}}
	if kernel, _ := poolInstallSet(template, plan, report); kernel != "linux-image-7.0.0-30-generic" {
		t.Errorf("kernel = %q, want the preflight's replacement kernel", kernel)
	}
	ambiguous := &PreflightReport{ReplacementKernels: []string{"a", "b"}}
	if kernel, _ := poolInstallSet(template, plan, ambiguous); kernel != "" {
		t.Errorf("kernel = %q, want none when the preflight found several", kernel)
	}
}

// A glob such as "linux-*" matches the headers and tools too, and the one that sorts
// first is not the bootable kernel the preflight chose.
func TestPoolInstallSetUsesThePreflightKernelWhenTheGlobMatchesMore(t *testing.T) {
	t.Parallel()
	template := &config.ImageTemplate{OverlayPolicy: &config.OverlayPolicy{
		ReplaceKernel: &config.ReplaceKernel{Package: "linux-*-7.3-intel"},
	}}
	plan := &ResolutionPlan{
		Seed: []string{"linux-*-7.3-intel"},
		ToInstall: []ResolvedPackage{
			{Name: "linux-headers-7.3-intel", Version: "1"},
			{Name: "linux-image-7.3-intel", Version: "1"},
		},
	}
	report := &PreflightReport{ReplacementKernels: []string{"linux-image-7.3-intel"}}
	if kernel, _ := poolInstallSet(template, plan, report); kernel != "linux-image-7.3-intel=1" {
		t.Errorf("kernel = %q, want the bootable kernel image, not the headers", kernel)
	}
}

// A request for a virtual name is installed by the package that provides it.
func TestPoolInstallSetPinsTheProviderOfAVirtualRequest(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Seed: []string{"mail-transport-agent", "editor"},
		ToInstall: []ResolvedPackage{
			{Name: "postfix", Version: "3.9", Provides: []string{"mail-transport-agent"}},
			{Name: "nano", Version: "8", Provides: []string{"editor"}},
			{Name: "vim-tiny", Version: "9", Provides: []string{"editor"}},
		},
	}
	_, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil)
	// "editor" has two providers: nothing is guessed for it.
	if strings.Join(pkgs, ",") != "postfix=3.9" {
		t.Errorf("packages = %v, want only the single provider's pin", pkgs)
	}
}

func TestUpdateMD5SumsReplacesAnEntryWrittenWithoutThePrefix(t *testing.T) {
	t.Parallel()
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "a.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := updateMD5Sums([]byte("00000000000000000000000000000000  a.txt\n"), stage, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(out), "a.txt"); got != 1 {
		t.Fatalf("md5sum.txt has %d entries for a.txt, want one:\n%s", got, out)
	}
	if strings.Contains(string(out), "00000000000000000000000000000000") {
		t.Fatalf("the stale checksum was kept:\n%s", out)
	}
}

func TestCheckPoolRequestsRefusesAVirtualRequestWithSeveralProviders(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Seed: []string{"mail-transport-agent", "editor"},
		ToInstall: []ResolvedPackage{
			{Name: "postfix", Provides: []string{"mail-transport-agent"}},
			{Name: "nano", Provides: []string{"editor"}},
			{Name: "vim-tiny", Provides: []string{"editor"}},
		},
	}
	err := checkPoolRequests(plan)
	if err == nil || !strings.Contains(err.Error(), "editor (provided by nano, vim-tiny)") || strings.Contains(err.Error(), "mail-transport-agent") {
		t.Fatalf("err = %v, want only the ambiguous request named", err)
	}
	plan.Seed = []string{"mail-transport-agent"}
	if err := checkPoolRequests(plan); err != nil {
		t.Errorf("one provider is not ambiguous: %v", err)
	}
}

func TestRequestedArchIgnoresAVersionPin(t *testing.T) {
	t.Parallel()
	for token, want := range map[string]string{"libfoo:i386_1.2-1": "i386", "libfoo:i386": "i386", "libfoo_1:2.0": "", "libfoo": ""} {
		if got := requestedArch(token); got != want {
			t.Errorf("requestedArch(%q) = %q, want %q", token, got, want)
		}
	}
}

func TestPoolInstallSetKeepsEachArchitectureOfAPackage(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Seed: []string{"libfoo:amd64", "libfoo:i386", "hello"},
		ToInstall: []ResolvedPackage{
			{Name: "libfoo", Version: "1.0", Arch: "amd64"},
			{Name: "libfoo", Version: "1.0", Arch: "i386"},
			{Name: "hello", Version: "2", Arch: "amd64"},
		},
	}
	_, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil)
	want := "hello=2,libfoo:amd64=1.0,libfoo:i386=1.0"
	if strings.Join(pkgs, ",") != want {
		t.Fatalf("pins = %v, want %s", pkgs, want)
	}
	// A request for one architecture names only that one.
	plan.Seed = []string{"libfoo:i386"}
	if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); strings.Join(pkgs, ",") != "libfoo:i386=1.0" {
		t.Fatalf("pins = %v, want the i386 package only, named with its architecture", pkgs)
	}
}

// With several stanzas the blank line between them has to survive. Only the pool's
// stanza gets the build's key: another source has its own signature.
func TestCdromSourcesWithKeyKeepsEveryStanza(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: cdrom:[x]/\nSuites: resolute\nSigned-By:\n OLD\n KEY\n\n# another source\n\nTypes: deb\nURIs: file:///other\nSuites: other\nsigned-by: /usr/share/keyrings/x.gpg\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "OLD") {
		t.Errorf("the pool's old Signed-By was kept:\n%s", got)
	}
	if !strings.Contains(got, "signed-by: /usr/share/keyrings/x.gpg") {
		t.Errorf("the other source's Signed-By was replaced:\n%s", got)
	}
	if n := strings.Count(strings.ToLower(got), "signed-by:"); n != 2 {
		t.Errorf("Signed-By appears %d times, want once per stanza:\n%s", n, got)
	}
	if !strings.Contains(got, "Suites: resolute\nSigned-By:") || !strings.Contains(got, "\n\n# another source\n\nTypes: deb\nURIs: file:///other") {
		t.Errorf("the stanzas were merged or changed:\n%s", got)
	}
}

func TestSuiteFromCdromSourcesIsCaseInsensitiveAndReadsAFoldedValue(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Types: deb\nsuites: noble\n":           "noble",
		"Types: deb\nSuites:\n resolute main\n": "resolute",
		"Types: deb\n Suites: nope\n":           "",
	} {
		if got := suiteFromCdromSources(in); got != want {
			t.Errorf("suiteFromCdromSources(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpdateMD5SumsHandlesAnEmptyFileAndCRLF(t *testing.T) {
	t.Parallel()
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := updateMD5Sums(nil, stage, []string{"a"})
	if err != nil || strings.HasPrefix(string(out), "\n") {
		t.Fatalf("an empty md5sum.txt gave %q, %v", out, err)
	}
	out, err = updateMD5Sums([]byte("0  ./a\r\n1  ./b\r\n"), stage, []string{"a"})
	if err != nil || strings.Contains(string(out), "\r") || strings.Count(string(out), "./a") != 1 {
		t.Fatalf("a CRLF md5sum.txt gave %q, %v", out, err)
	}
}

// A pool that carries two versions of the kernel must not decide which is installed.
func TestPoolInstallSetPinsTheReplacementKernelToTheVersionThePlanChose(t *testing.T) {
	t.Parallel()
	template := &config.ImageTemplate{OverlayPolicy: &config.OverlayPolicy{
		ReplaceKernel: &config.ReplaceKernel{Package: "linux-image-7.3-intel_1"},
	}}
	plan := &ResolutionPlan{
		Seed:      []string{"linux-image-7.3-intel_1"},
		ToInstall: []ResolvedPackage{{Name: "linux-image-7.3-intel", Version: "1"}},
	}
	report := &PreflightReport{ReplacementKernels: []string{"linux-image-7.3-intel"}}
	kernel, pkgs := poolInstallSet(template, plan, report)
	if kernel != "linux-image-7.3-intel=1" {
		t.Errorf("kernel = %q, want the version pin", kernel)
	}
	if len(pkgs) != 0 {
		t.Errorf("packages = %v, the kernel is requested once, as the kernel", pkgs)
	}
}

func TestCdromSourcesWithKeyIgnoresCommentsInsideTheKey(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSigned-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n# a comment apt ignores\n OLDKEYLINE\n -----END PGP PUBLIC KEY BLOCK-----\nSuites: resolute\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "OLDKEYLINE") || strings.Contains(got, "a comment apt ignores") {
		t.Fatalf("part of the old key survived:\n%s", got)
	}
	if !strings.Contains(got, "Types: deb\nURIs: file:///cdrom\nSuites: resolute\n") || !strings.Contains(got, "NEW") {
		t.Fatalf("the other fields or the new key are missing:\n%s", got)
	}
}

func TestSuiteFromCdromSourcesSkipsCommentsInAFoldedValue(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"comment first":   "Types: deb\nSuites:\n# suite comment\n noble\n",
		"several":         "Suites:\n# one\n# two\n noble updates\nTypes: deb\n",
		"after the field": "Types: deb\nSuites:\n noble\n# trailing\n",
	} {
		if got := suiteFromCdromSources(in); got != "noble" {
			t.Errorf("%s: suite = %q, want noble", name, got)
		}
	}
	// An empty field does not take the value of the field after it.
	if got := suiteFromCdromSources("Suites:\nTypes: deb\n"); got != "" {
		t.Errorf("suite = %q, want none", got)
	}
}

func TestPoolInstallSetKeepsTheArchitectureWhenARequestOverlapsAGlob(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		ToInstall: []ResolvedPackage{{Name: "libfoo", Version: "1", Arch: "i386"}},
	}
	for _, seed := range [][]string{{"lib*", "libfoo:i386"}, {"libfoo:i386", "lib*"}} {
		plan.Seed = seed
		if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); strings.Join(pkgs, ",") != "libfoo:i386=1" {
			t.Errorf("seed %v: pins = %v, want libfoo:i386=1", seed, pkgs)
		}
	}
}

func TestProvidersOfFiltersByTheRequestedArchitecture(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Seed: []string{"libfoo-abi:i386"},
		ToInstall: []ResolvedPackage{
			{Name: "libfoo1", Version: "1", Arch: "amd64", Provides: []string{"libfoo-abi"}},
			{Name: "libfoo1", Version: "1", Arch: "i386", Provides: []string{"libfoo-abi"}},
		},
	}
	if err := checkPoolRequests(plan); err != nil {
		t.Fatalf("the i386 request has one provider: %v", err)
	}
	if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); strings.Join(pkgs, ",") != "libfoo1:i386=1" {
		t.Errorf("pins = %v, want the i386 provider only", pkgs)
	}
	// Without an architecture both providers still make the request ambiguous.
	plan.Seed = []string{"libfoo-abi"}
	if err := checkPoolRequests(plan); err == nil {
		t.Error("two providers of an unqualified request were accepted")
	}
}

func TestRequestedArchReadsAFileNameStyleRequest(t *testing.T) {
	t.Parallel()
	for token, want := range map[string]string{
		"libfoo_1.0_i386":        "i386",
		"libfoo_1.0-1_amd64":     "amd64",
		"libfoo_1.0":             "",
		"libfoo":                 "",
		"libfoo:i386":            "i386",
		"libfoo:i386_1.0":        "i386",
		"libfoo=1:2.0":           "",
		"libfoo_1:2.0_i386":      "i386",
		"libfoo_1.0_Not An Arch": "",
	} {
		if got := requestedArch(token); got != want {
			t.Errorf("requestedArch(%q) = %q, want %q", token, got, want)
		}
	}
	plan := &ResolutionPlan{
		Seed:      []string{"libfoo_1.0_i386"},
		ToInstall: []ResolvedPackage{{Name: "libfoo", Version: "1.0", Arch: "i386"}},
	}
	if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); strings.Join(pkgs, ",") != "libfoo:i386=1.0" {
		t.Errorf("pins = %v, want libfoo:i386=1.0", pkgs)
	}
}

func TestUpdateMD5SumsKeepsTheBinaryMarker(t *testing.T) {
	t.Parallel()
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := "00000000000000000000000000000000 *./a.txt\n11111111111111111111111111111111  ./other\n"
	out, err := updateMD5Sums([]byte(old), stage, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], " *./a.txt") || strings.HasPrefix(lines[0], "0000") || lines[1] != "11111111111111111111111111111111  ./other" {
		t.Fatalf("manifest = %q, want a.txt replaced in place with its marker and no second entry", lines)
	}
}

// The resolver takes "python3" for python3.10 when nothing is named python3.
func TestPoolInstallSetInstallsTheVersionedPackageARequestResolvedTo(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Seed: []string{"python3"},
		ToInstall: []ResolvedPackage{
			{Name: "python3.10", Version: "3.10.6-1"},
			{Name: "python3.10-minimal", Version: "3.10.6-1"},
			{Name: "login.defs", Version: "1"},
		},
	}
	if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); strings.Join(pkgs, ",") != "python3.10=3.10.6-1" {
		t.Errorf("pins = %v, want python3.10 only", pkgs)
	}
	// Two candidates: nothing is guessed.
	plan.ToInstall = append(plan.ToInstall, ResolvedPackage{Name: "python3.11", Version: "3.11.1-1"})
	if _, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil); len(pkgs) != 0 {
		t.Errorf("pins = %v, want none for an ambiguous request", pkgs)
	}
}

// The omission warning is for a request nothing installs; a request the dotted-name
// fallback resolved is installed, so it must not be reported as missing.
func TestPoolInstallSetWarnsOnlyForARequestNothingInstalls(t *testing.T) {
	logs := captureOverlayLog(t)
	plan := &ResolutionPlan{
		Seed:           []string{"python3", "ghost", "bash:amd64", "bash_5.2"},
		ToInstall:      []ResolvedPackage{{Name: "python3.10", Version: "3.10.6-1"}},
		AlreadyPresent: []string{"bash"},
	}
	_, pkgs := poolInstallSet(&config.ImageTemplate{}, plan, nil)
	if strings.Join(pkgs, ",") != "python3.10=3.10.6-1" {
		t.Fatalf("pins = %v", pkgs)
	}
	out := logs()
	if strings.Contains(out, `"python3"`) {
		t.Errorf("the resolved request python3 was reported as missing:\n%s", out)
	}
	if strings.Contains(out, `"bash`) {
		t.Errorf("a request the baseline already satisfies was reported as missing:\n%s", out)
	}
	if !strings.Contains(out, `"ghost"`) {
		t.Errorf("a request nothing installs was not reported:\n%s", out)
	}
}

// captureOverlayLog routes the package's log to a buffer. It swaps a package
// variable, so a test that uses it must not be parallel.
func captureOverlayLog(t *testing.T) func() string {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	orig := log
	log = zap.New(core).Sugar()
	t.Cleanup(func() { log = orig })
	return func() string {
		var b strings.Builder
		for _, e := range logs.All() {
			b.WriteString(e.Message + "\n")
		}
		return b.String()
	}
}

// The overlay's files are joined under the staging tree and the ISO root, so each
// path must be relative, clean and stay inside it.
func TestOverlayFilePathsStayInsideTheTree(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{isoCdromSourcesRel, isoTrustedKeyRel, isoGrubDropInRel, isoAutoinstallRel, isoMD5SumsRel} {
		if !filepath.IsLocal(rel) || path.Clean(rel) != rel {
			t.Errorf("%q is not a clean path inside the tree", rel)
		}
	}
}

// The suite is the media source's, also when a network source comes first.
func TestSuiteFromCdromSourcesPrefersTheMediaSource(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: https://archive.example.com/ubuntu\nSuites: noble\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	if got := suiteFromCdromSources(in); got != "resolute" {
		t.Errorf("suite = %q, want the media's", got)
	}
	disabled := "Types: deb\nURIs: file:///cdrom\nSuites: old\nEnabled: no\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	if got := suiteFromCdromSources(disabled); got != "resolute" {
		t.Errorf("suite = %q, want the enabled media source's", got)
	}
}

// Signed-By is per stanza: a media stanza that lists more suites is split, so the
// suites that are not re-signed keep their key.
func TestCdromSourcesWithKeySplitsAStanzaOfSeveralSuites(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute resolute-updates\nComponents: main\nSigned-By: /usr/share/keyrings/ubuntu.gpg\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	stanzas := splitDeb822(got)
	if len(stanzas) != 2 {
		t.Fatalf("want two stanzas:\n%s", got)
	}
	if s := deb822Field(stanzas[0], "Suites"); len(s) != 1 || s[0] != "resolute" || !strings.Contains(strings.Join(stanzas[0], "\n"), "NEW") {
		t.Errorf("first stanza = %q, want resolute with the new key", stanzas[0])
	}
	if s := deb822Field(stanzas[1], "Suites"); len(s) != 1 || s[0] != "resolute-updates" || !strings.Contains(strings.Join(stanzas[1], "\n"), "Signed-By: /usr/share/keyrings/ubuntu.gpg") {
		t.Errorf("second stanza = %q, want resolute-updates with its own key", stanzas[1])
	}
	if strings.Count(got, "Components: main") != 2 {
		t.Errorf("a field was lost in the split:\n%s", got)
	}
}

func TestCdromSourcesWithKeyRefusesAStanzaThatMixesTheMediaWithANetworkSource(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom https://archive.example.com/ubuntu\nSuites: resolute resolute-updates\n"
	if _, err := cdromSourcesWithKey(in, testArmoredKey, "resolute", nil); err == nil {
		t.Fatal("a stanza that mixes the media and a network source was accepted")
	}
}

// Another local repository is not the media: it is not the pool's source and its key stays.
func TestCdromSourcesWithKeyOnlyScopesTheInstallerMedia(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///srv/local-repo\nSuites: resolute\nSigned-By: /usr/share/keyrings/local.gpg\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\nSigned-By: /usr/share/keyrings/ubuntu.gpg\n"
	if got := suiteFromCdromSources(in); got != "resolute" {
		t.Fatalf("suite = %q", got)
	}
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Signed-By: /usr/share/keyrings/local.gpg") || strings.Contains(got, "ubuntu.gpg") || !strings.Contains(got, "NEW") {
		t.Errorf("only the media's key should have changed:\n%s", got)
	}
	// A local repository listed first does not decide the suite either.
	first := "Types: deb\nURIs: file:///srv/local-repo\nSuites: other\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	if got := suiteFromCdromSources(first); got != "resolute" {
		t.Errorf("suite = %q, want the media's", got)
	}
}

func TestCdromSourcesWithKeyErrorDoesNotPrintTheURI(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom https://user:s3cret@archive.example.com/ubuntu?token=abc\nSuites: resolute\n"
	_, err := cdromSourcesWithKey(in, testArmoredKey, "resolute", nil)
	if err == nil {
		t.Fatal("a mixed stanza was accepted")
	}
	if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "token=") || strings.Contains(err.Error(), "archive.example.com") {
		t.Errorf("the error prints the URI: %v", err)
	}
}

// A repository below the media's root has its own dists/ and its own signature.
func TestCdromSourcesWithKeyDoesNotTreatASubdirectoryAsThePool(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom/vendor\nSuites: resolute\nSigned-By: /usr/share/keyrings/vendor.gpg\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Signed-By: /usr/share/keyrings/vendor.gpg") || !strings.Contains(got, "NEW") {
		t.Errorf("only the root's key should have changed:\n%s", got)
	}
	// With nothing that is the media's root there is nothing to scope the key to.
	if _, err := cdromSourcesWithKey("Types: deb\nURIs: file:///cdrom/vendor\nSuites: resolute\n", testArmoredKey, "resolute", nil); err == nil {
		t.Fatal("a file with no media source was rewritten")
	}
}

func TestIsMediaURIOnlyAcceptsTheRootOfTheDisc(t *testing.T) {
	t.Parallel()
	for u, want := range map[string]bool{
		"file:///cdrom":                     true,
		"file:///cdrom/":                    true,
		"cdrom:[Ubuntu 26.04]/":             true,
		"cdrom:[Ubuntu 26.04]":              true,
		"cdrom:[Ubuntu 26.04]/vendor/":      false,
		"cdrom:[Ubuntu 26.04]/vendor":       false,
		"file:///cdrom/vendor":              false,
		"file:///srv/repo":                  false,
		"https://archive.ubuntu.com/ubuntu": false,
	} {
		if got := isMediaURI(u); got != want {
			t.Errorf("isMediaURI(%q) = %v, want %v", u, got, want)
		}
	}
}

// A source-only stanza has no binary index, so it cannot decide the suite packages go to.
func TestSuiteFromCdromSourcesNeedsABinarySource(t *testing.T) {
	t.Parallel()
	in := "Types: deb-src\nURIs: file:///cdrom\nSuites: sources-only\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	if got := suiteFromCdromSources(in); got != "resolute" {
		t.Errorf("suite = %q, want the binary source's", got)
	}
}

func TestIsMediaURIAcceptsTheSingleSlashForm(t *testing.T) {
	t.Parallel()
	for u, want := range map[string]bool{"file:/cdrom": true, "file:/cdrom/": true, "file:/cdrom/vendor": false, "file:/srv/repo": false} {
		if got := isMediaURI(u); got != want {
			t.Errorf("isMediaURI(%q) = %v, want %v", u, got, want)
		}
	}
}

// A suite name that leads to the same Release file is re-signed with the suite, so it
// takes the new key too and is not split off.
func TestCdromSourcesWithKeyKeepsAnAliasWithTheResignedSuite(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute stable resolute-updates\nSigned-By: /usr/share/keyrings/ubuntu.gpg\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", func(s string) bool { return s == "stable" })
	if err != nil {
		t.Fatal(err)
	}
	stanzas := splitDeb822(got)
	if len(stanzas) != 2 {
		t.Fatalf("want two stanzas:\n%s", got)
	}
	if s := deb822Field(stanzas[0], "Suites"); strings.Join(s, " ") != "resolute stable" || !strings.Contains(strings.Join(stanzas[0], "\n"), "NEW") {
		t.Errorf("first stanza = %q, want resolute and its alias with the new key", stanzas[0])
	}
	if s := deb822Field(stanzas[1], "Suites"); strings.Join(s, " ") != "resolute-updates" || !strings.Contains(strings.Join(stanzas[1], "\n"), "ubuntu.gpg") {
		t.Errorf("second stanza = %q, want resolute-updates with its own key", stanzas[1])
	}
}

func TestMediaComponents(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n\nTypes: deb-src\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\n"
	got, found, all := mediaComponents(in, "resolute", "amd64", nil)
	if !found || all || strings.Join(got, " ") != "restricted" {
		t.Errorf("components = %v found = %v all = %v; want only restricted, from the binary source", got, found, all)
	}
	if _, found, _ := mediaComponents(in, "other", "amd64", nil); found {
		t.Error("a source for another suite was found")
	}
	if _, _, all := mediaComponents("Types: deb\nURIs: file:///cdrom\nSuites: resolute/\n", "resolute/", "amd64", nil); !all {
		t.Error("a source with no Components lists them all")
	}
}

func TestMediaComponentsHonoursTheArchitectures(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nArchitectures: arm64\n\n" +
		"Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n"
	got, found, _ := mediaComponents(in, "resolute", "amd64", nil)
	if !found || strings.Join(got, " ") != "restricted" {
		t.Errorf("amd64 components = %v, want only restricted: the stanza for arm64 does not count", got)
	}
	if got, _, _ := mediaComponents(in, "resolute", "arm64", nil); strings.Join(got, " ") != "main restricted" {
		t.Errorf("arm64 components = %v", got)
	}
	// Architectures-Add and -Remove change the list.
	add := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nArchitectures: arm64\nArchitectures-Add: amd64\n"
	if _, found, _ := mediaComponents(add, "resolute", "amd64", nil); !found {
		t.Error("Architectures-Add did not enable amd64")
	}
	remove := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nArchitectures-Remove: amd64\n"
	if _, found, _ := mediaComponents(remove, "resolute", "amd64", nil); found {
		t.Error("Architectures-Remove did not disable amd64")
	}
	// A media source that excludes the target is no source for it.
	if _, found, _ := mediaComponents("Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nArchitectures: arm64\n", "resolute", "amd64", nil); found {
		t.Error("a source for another architecture was found")
	}
}

// An alias in a stanza of its own is read from the re-signed Release too.
func TestCdromSourcesWithKeyRewritesAnAliasInItsOwnStanza(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nSigned-By: /a.gpg\n\nTypes: deb\nURIs: file:///cdrom\nSuites: stable\nSigned-By: /b.gpg\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", func(s string) bool { return s == "stable" })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "/a.gpg") || strings.Contains(got, "/b.gpg") || strings.Count(got, "NEW") != 2 {
		t.Errorf("both stanzas should carry the new key:\n%s", got)
	}
}

func TestMediaSuiteSkipsASourceOfAnotherArchitecture(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: noble\nArchitectures: arm64\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute\n"
	if got, other := mediaSuite(in, "amd64"); got != "resolute" || other {
		t.Errorf("mediaSuite = %q, %v", got, other)
	}
	only := "Types: deb\nURIs: file:///cdrom\nSuites: noble\nArchitectures: arm64\n"
	if got, other := mediaSuite(only, "amd64"); got != "" || !other {
		t.Errorf("mediaSuite = %q, %v; want none and the other architecture reported", got, other)
	}
	if got, _ := mediaSuite(only, ""); got != "noble" {
		t.Errorf("any architecture: %q", got)
	}
}

func TestMediaComponentsCountsAnAliasOfTheSuite(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n\nTypes: deb\nURIs: file:///cdrom\nSuites: stable\nComponents: main\n"
	got, found, _ := mediaComponents(in, "resolute", "amd64", func(s string) bool { return s == "stable" })
	if !found || strings.Join(got, " ") != "restricted main" {
		t.Errorf("components = %v", got)
	}
}

func TestBootFilesOfNamesTheCatalogAndTheImages(t *testing.T) {
	t.Parallel()
	recipe := []string{"-V", "Ubuntu", "-b", "/isolinux/isolinux.bin", "-c", "/isolinux/boot.cat", "-no-emul-boot", "-boot-info-table",
		"-eltorito-alt-boot", "-e", "/boot/grub/efi.img", "-no-emul-boot"}
	if got := strings.Join(bootFilesOf(recipe), " "); got != "isolinux/isolinux.bin isolinux/boot.cat" {
		t.Errorf("bootFilesOf = %q", got)
	}
}

func TestDropMD5EntriesRemovesTheNamedFiles(t *testing.T) {
	t.Parallel()
	in := "aaa  ./isolinux/boot.cat\nbbb  ./casper/vmlinuz\nccc *./isolinux/isolinux.bin\n"
	got := string(dropMD5Entries([]byte(in), []string{"isolinux/boot.cat", "isolinux/isolinux.bin"}))
	if got != "bbb  ./casper/vmlinuz\n" {
		t.Errorf("sums = %q", got)
	}
}

func TestISOBuilderDropsTheBootFilesFromTheChecksums(t *testing.T) {
	r := newISOBuilderRig(t)
	if err := r.b.Preprocess(); err != nil {
		t.Fatal(err)
	}
	md5 := filepath.Join(r.b.session.isoMount, isoMD5SumsRel)
	if err := os.WriteFile(md5, []byte("aaa  ./isolinux/boot.cat\nbbb  ./casper/vmlinuz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Build(); err != nil {
		t.Fatal(err)
	}
	if err := r.b.writeChecksums(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(r.b.stage, isoMD5SumsRel))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "boot.cat") || !strings.Contains(string(got), "casper/vmlinuz") {
		t.Errorf("md5sum.txt:\n%s", got)
	}
	if err := r.b.Postprocess(nil); err != nil {
		t.Fatal(err)
	}
}

// A stanza for an exact repository path keeps its own key: it is not the suite's.
func TestCdromSourcesWithKeyLeavesAnExactPathAlone(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\nSigned-By: /a.gpg\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute/\nSigned-By: /b.gpg\n"
	got, err := cdromSourcesWithKey(in, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nNEW\n-----END PGP PUBLIC KEY BLOCK-----\n", "resolute", func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "/b.gpg") || strings.Contains(got, "/a.gpg") || strings.Count(got, "NEW") != 1 {
		t.Errorf("only the named suite takes the key:\n%s", got)
	}
}

func TestMediaComponentsDoesNotCountAnExactPathAsAnAlias(t *testing.T) {
	t.Parallel()
	in := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: restricted\n\nTypes: deb\nURIs: file:///cdrom\nSuites: resolute/\nComponents: main\n"
	got, _, _ := mediaComponents(in, "resolute", "amd64", func(string) bool { return true })
	if strings.Join(got, " ") != "restricted" {
		t.Errorf("components = %v, want the exact path ignored", got)
	}
}

// An exact-path source (vendor/) is not the pool to extend: the named suite is, whichever
// comes first.
func TestMediaSuiteSkipsAnExactPathSource(t *testing.T) {
	t.Parallel()
	exact := "Types: deb\nURIs: file:///cdrom\nSuites: vendor/\n"
	named := "Types: deb\nURIs: file:///cdrom\nSuites: resolute\nComponents: main\n"
	for _, in := range []string{exact + "\n" + named, named + "\n" + exact} {
		if got, other := mediaSuite(in, "amd64"); got != "resolute" || other {
			t.Errorf("mediaSuite(%q) = %q, %v; want resolute", in, got, other)
		}
	}
}

// apt reads Enabled: off and Enabled: 0 as false too.
func TestIsMediaSourceHonoursEveryFalseValueOfEnabled(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"no", "No", "false", "FALSE", "0", "off", "Off"} {
		if isMediaSource([]string{"URIs: file:///cdrom", "Enabled: " + v}) {
			t.Errorf("Enabled: %s was taken for an enabled source", v)
		}
	}
	for _, v := range []string{"yes", "true", "1", "on"} {
		if !isMediaSource([]string{"URIs: file:///cdrom", "Enabled: " + v}) {
			t.Errorf("Enabled: %s was taken for a disabled source", v)
		}
	}
}

const unattendedBase = `# unattended baseline
version: 1
source:
  id: ubuntu-server-minimal
  search_drivers: false
kernel:
  flavor: generic
identity:
  hostname: edge
  username: ict
  password: "$6$hash"
storage:
  layout:
    name: lvm
packages:
  - vim
  - hello=1.0
late-commands:
  - echo done
interactive-sections:
  - network
`

// An unattended baseline keeps every setting it has; the overlay adds its source, kernel
// and packages.
func TestMergeAutoinstallKeepsTheBaselineSettings(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte(unattendedBase), "ubuntu-server-minimal-ict", "linux-image-7.3-intel", []string{"hello=2.10-5build1", "git"}, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version  int
		Source   map[string]any
		Kernel   map[string]any
		Identity map[string]string
		Storage  map[string]any
		Pkgs     []string `yaml:"packages"`
		Late     []string `yaml:"late-commands"`
		Inter    []string `yaml:"interactive-sections"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if doc.Source["id"] != "ubuntu-server-minimal-ict" || doc.Source["search_drivers"] != false {
		t.Errorf("source = %v, want the overlay id and the baseline's other settings", doc.Source)
	}
	if doc.Kernel["package"] != "linux-image-7.3-intel" || doc.Kernel["flavor"] != nil {
		t.Errorf("kernel = %v, want the package and no flavour", doc.Kernel)
	}
	if doc.Identity["username"] != "ict" || doc.Storage["layout"] == nil || len(doc.Late) != 1 {
		t.Errorf("baseline settings lost:\n%s", out)
	}
	if got := strings.Join(doc.Pkgs, ","); got != "vim,hello=2.10-5build1,git" {
		t.Errorf("packages = %s, want the baseline's, with the overlay's hello replacing the baseline's, then git", got)
	}
	if len(doc.Inter) != 1 || doc.Inter[0] != "network" {
		t.Errorf("interactive-sections = %v, want the baseline's untouched", doc.Inter)
	}
	if !strings.Contains(string(out), "# unattended baseline") {
		t.Errorf("the baseline's comment was dropped:\n%s", out)
	}
}

// Without a replacement kernel the baseline's kernel choice stays.
func TestMergeAutoinstallKeepsTheKernelWithoutAReplacement(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte(unattendedBase), "s", "", nil, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "flavor: generic") || strings.Contains(string(out), "package:") {
		t.Fatalf("kernel changed without a replacement:\n%s", out)
	}
}

// A baseline file that sets no version, source or packages gets them.
func TestMergeAutoinstallAddsWhatTheBaselineLacks(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte("identity:\n  username: ict\n"), "s", "", []string{"git"}, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int
		Source  struct{ ID string }
		Pkgs    []string `yaml:"packages"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 || doc.Source.ID != "s" || len(doc.Pkgs) != 1 || !strings.Contains(string(out), "username: ict") {
		t.Fatalf("doc = %+v\n%s", doc, out)
	}
}

func TestMergeAutoinstallRejectsAFileItCannotMerge(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"not yaml":                          "a: [",
		"a list":                            "- a\n- b\n",
		"packages not list":                 "packages: vim\n",
		"duplicate key":                     "source:\n  id: a\n  id: b\n",
		"alias":                             "source: &s\n  id: a\nother: *s\n",
		"merge key":                         "kernel:\n  <<: {flavor: generic}\n",
		"two documents":                     "version: 1\n---\nidentity: {}\n",
		"nested list":                       "autoinstall: []\n",
		"packages scalar, nothing to merge": "packages: vim\n",
		"nested empty":                      "autoinstall:\n",
	} {
		if _, err := mergeAutoinstall([]byte(in), "s", "", []string{"git"}, nil, nil, "amd64", false); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// The builder merges into a baseline's autoinstall.yaml, writes its own when there is none,
// and refuses one it cannot read rather than replacing it.
func TestISOBuilderAutoinstallFile(t *testing.T) {
	t.Parallel()
	newBuilder := func(content *string) *ISOBuilder {
		root := t.TempDir()
		if content != nil {
			if err := os.WriteFile(filepath.Join(root, isoAutoinstallRel), []byte(*content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return &ISOBuilder{session: &isoSession{isoMount: root, source: &isoSource{Variant: isoServerVariant}}}
	}

	base := unattendedBase
	out, err := newBuilder(&base).autoinstallFile("s", "", []string{"git"})
	if err != nil || !strings.Contains(string(out), "username: ict") || !strings.Contains(string(out), "git") {
		t.Fatalf("baseline not merged: %v\n%s", err, out)
	}

	out, err = newBuilder(nil).autoinstallFile("s", "", []string{"git"})
	if err != nil || !strings.Contains(string(out), `interactive-sections`) {
		t.Fatalf("no baseline file: want the overlay's own interactive file, got %v\n%s", err, out)
	}

	empty := "  \n"
	out, err = newBuilder(&empty).autoinstallFile("s", "", nil)
	if err != nil || !strings.Contains(string(out), `interactive-sections`) {
		t.Fatalf("empty baseline file: want the overlay's own file, got %v\n%s", err, out)
	}

	bad := "a: ["
	if _, err := newBuilder(&bad).autoinstallFile("s", "", nil); err == nil {
		t.Fatal("an unreadable baseline file must fail the build, not be replaced")
	}
}

// A baseline that nests its settings under "autoinstall" gets the overlay's settings inside
// that mapping, not beside it.
func TestMergeAutoinstallNestedBaseline(t *testing.T) {
	t.Parallel()
	in := "autoinstall:\n  version: 1\n  identity:\n    username: ict\n  source:\n    id: ubuntu-server-minimal\n  packages:\n    - vim\n"
	out, err := mergeAutoinstall([]byte(in), "ubuntu-server-ict", "linux-image-7.3-intel", []string{"git"}, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version     *int
		Source      map[string]any
		Autoinstall struct {
			Version int
			Source  struct{ ID string }
			Kernel  struct{ Package string }
			Pkgs    []string `yaml:"packages"`
		}
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	inner := doc.Autoinstall
	if doc.Version != nil || doc.Source != nil {
		t.Fatalf("settings were added outside the autoinstall mapping:\n%s", out)
	}
	if inner.Version != 1 || inner.Source.ID != "ubuntu-server-ict" || inner.Kernel.Package != "linux-image-7.3-intel" || strings.Join(inner.Pkgs, ",") != "vim,git" {
		t.Fatalf("inner = %+v\n%s", inner, out)
	}
}

// A baseline "hello" and an overlay "hello:amd64=2" are one package on an amd64 ISO; a
// foreign-architecture entry stays distinct.
func TestMergeAutoinstallComparesPackagesByNativeArchitecture(t *testing.T) {
	t.Parallel()
	in := "packages:\n  - hello=1\n  - libfoo:i386\n  - libbar:amd64=1\n  - libbaz/resolute\n"
	out, err := mergeAutoinstall([]byte(in), "s", "", []string{"hello:amd64=2", "libfoo=3", "libbar", "libbaz=4"}, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Pkgs []string `yaml:"packages"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(doc.Pkgs, ","); got != "libfoo:i386,hello:amd64=2,libfoo=3,libbar,libbaz=4" {
		t.Fatalf("packages = %s", got)
	}
}

// A link to a file that is not on the media fails the build; it is not a missing file.
func TestISOBuilderAutoinstallFileFailsOnADanglingLink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Symlink("missing.yaml", filepath.Join(root, isoAutoinstallRel)); err != nil {
		t.Fatal(err)
	}
	b := &ISOBuilder{session: &isoSession{isoMount: root, source: &isoSource{Variant: isoServerVariant}}}
	if _, err := b.autoinstallFile("s", "", nil); err == nil {
		t.Fatal("a dangling autoinstall.yaml link must fail the build")
	}
}

// A baseline entry for the replacement kernel's package is dropped, whether or not the overlay
// has packages of its own; without a list the kernel does not create one.
func TestMergeAutoinstallDropsTheBaselineEntryForTheReplacementKernel(t *testing.T) {
	t.Parallel()
	in := "packages:\n  - vim\n  - linux-image-7.3-intel=1\n"
	for name, pkgs := range map[string][]string{"no overlay packages": nil, "overlay packages": {"git"}} {
		out, err := mergeAutoinstall([]byte(in), "s", "linux-image-7.3-intel=2", pkgs, nil, nil, "amd64", false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(string(out), "linux-image-7.3-intel=1") || !strings.Contains(string(out), "vim") {
			t.Errorf("%s: the old kernel pin must go and vim stay:\n%s", name, out)
		}
	}
	out, err := mergeAutoinstall([]byte("identity: {}\n"), "s", "linux-image-7.3-intel=2", nil, nil, nil, "amd64", false)
	if err != nil || strings.Contains(string(out), "packages") {
		t.Fatalf("a kernel alone must not add a packages list: %v\n%s", err, out)
	}
}

// A baseline request for a package the replacement removes is dropped, so it cannot install the
// stock kernel again; a companion of the replacement (its headers) and, without a removal, the
// baseline's entries stay.
func TestMergeAutoinstallDropsBaselineEntriesForRemovedPackages(t *testing.T) {
	t.Parallel()
	in := "packages:\n  - vim\n  - linux-generic\n  - linux-headers-7.3-intel=2\n"
	out, err := mergeAutoinstall([]byte(in), "s", "linux-image-7.3-intel=2", []string{"git"}, nil, []string{"linux-generic", "linux-image-generic"}, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "linux-generic") || !strings.Contains(string(out), "linux-headers-7.3-intel=2") || !strings.Contains(string(out), "vim") {
		t.Fatalf("the removed meta package must go; the replacement's headers and vim stay:\n%s", out)
	}
	kept, err := mergeAutoinstall([]byte(in), "s", "", []string{"git"}, nil, nil, "amd64", false)
	if err != nil || !strings.Contains(string(kept), "linux-generic") {
		t.Fatalf("without a removal the baseline's entries stay: %v\n%s", err, kept)
	}
}

// An overlay request the source already satisfies gives no package entry, but a baseline entry
// for another version of it must not survive and upgrade it.
func TestMergeAutoinstallDropsBaselineEntriesForAlreadyPresentRequests(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte("packages:\n  - hello=2\n  - vim\n"), "s", "", nil, []string{"hello"}, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "hello") || !strings.Contains(string(out), "vim") {
		t.Fatalf("hello must go and vim stay:\n%s", out)
	}
}

// A request for a foreign-architecture build does not remove a distinct native baseline entry.
func TestMergeAutoinstallKeepsANativeEntryForAForeignRequest(t *testing.T) {
	t.Parallel()
	requested := requestedIdentities(&ResolutionPlan{Requested: []string{"libfoo:i386_2", "hello_1"}}, nil)
	if strings.Join(requested, ",") != "libfoo:i386,hello" {
		t.Fatalf("requested = %v", requested)
	}
	out, err := mergeAutoinstall([]byte("packages:\n  - libfoo:amd64=1\n  - libfoo:i386=1\n  - hello=2\n"), "s", "", nil, requested, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "libfoo:amd64=1") || strings.Contains(string(out), "libfoo:i386=1") || strings.Contains(string(out), "hello=2") {
		t.Fatalf("only the requested i386 libfoo and hello go; the native libfoo stays:\n%s", out)
	}
}

// Every original request counts, including the ones the source already has (which the
// resolver leaves out of its seed), and a wildcard stands for the packages it matches.
func TestRequestedIdentitiesUsesAllRequestsAndExpandsWildcards(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Requested: []string{"hello", "hel*", "lib*:i386"},
		Seed:      nil,
		Closure:   []ResolvedPackage{{Name: "libzed", Version: "1", Arch: "i386"}},
	}
	got := requestedIdentities(plan, []BaselinePackage{{Name: "hello", Installed: true}, {Name: "vim", Installed: true}})
	if strings.Join(got, ",") != "hello,hello,hello,libzed:i386" {
		t.Fatalf("identities = %v", got)
	}
}

func TestRequestedIdentitiesMapsAVirtualRequestToItsInstalledProviders(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{Requested: []string{"mail-transport-agent"}}
	baseline := []BaselinePackage{
		{Name: "postfix", Installed: true, Provides: []string{"mail-transport-agent"}},
		{Name: "exim4", Installed: false, Provides: []string{"mail-transport-agent"}},
	}
	got := requestedIdentities(plan, baseline)
	if strings.Join(got, ",") != "mail-transport-agent,postfix" {
		t.Fatalf("identities = %v", got)
	}
}

func TestRequestedIdentitiesMatchTheWayThePackagesAreChosen(t *testing.T) {
	t.Parallel()
	baseline := []BaselinePackage{
		{Name: "python3.10", Arch: "amd64", Installed: true},
		{Name: "foo", Arch: "amd64", Installed: true},
		{Name: "foo-impl", Arch: "amd64", Installed: true, Provides: []string{"foo"}},
		{Name: "libfoo", Arch: "amd64", Installed: true, Provides: []string{"virtual-lib"}},
		{Name: "docs", Arch: "all", Installed: true},
	}
	// The dotted variant, and the package itself rather than another one that provides it.
	got := requestedIdentities(&ResolutionPlan{Requested: []string{"python3", "foo"}}, baseline)
	if strings.Join(got, ",") != "python3,python3.10:amd64,foo,foo:amd64" {
		t.Fatalf("identities = %v", got)
	}
	// A provider only for the architecture asked, never an invented one.
	got = requestedIdentities(&ResolutionPlan{Requested: []string{"virtual-lib:i386", "docs:i386"}}, baseline)
	if strings.Join(got, ",") != "virtual-lib:i386,docs:i386,docs" {
		t.Fatalf("identities = %v", got)
	}
}

func TestMergeAutoinstallTreatsAnArchIndependentEntryAsThePlainName(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte("autoinstall:\n  version: 1\n  packages:\n    - docs:all=1\n"), "ubuntu-server", "", []string{"docs=2"}, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "docs:all") || !strings.Contains(string(out), "docs=2") {
		t.Fatalf("merged = %s", out)
	}
}

func TestRequestedIdentitiesCountsAPackageInTheClosureAndTheSourceOnce(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Requested: []string{"python3"},
		Closure:   []ResolvedPackage{{Name: "python3.10", Version: "1", Arch: "amd64"}},
	}
	got := requestedIdentities(plan, []BaselinePackage{{Name: "python3.10", Arch: "amd64", Installed: true}})
	if strings.Join(got, ",") != "python3,python3.10:amd64" {
		t.Fatalf("identities = %v", got)
	}
}

func TestRequestedIdentitiesKeepsEachWildcardMatchsArchitecture(t *testing.T) {
	t.Parallel()
	baseline := []BaselinePackage{
		{Name: "libfoo", Arch: "amd64", Installed: true},
		{Name: "libfoo", Arch: "i386", Installed: true},
	}
	got := requestedIdentities(&ResolutionPlan{Requested: []string{"lib*"}}, baseline)
	if strings.Join(got, ",") != "libfoo:amd64,libfoo:i386" {
		t.Fatalf("identities = %v", got)
	}
}

// A package the overlay leaves as it is is known by the source's metadata, not by another
// version of it in the repository closure.
func TestRequestedIdentitiesPrefersTheSourcesMetadataForARetainedPackage(t *testing.T) {
	t.Parallel()
	plan := &ResolutionPlan{
		Requested: []string{"virtual-lib"},
		Closure:   []ResolvedPackage{{Name: "foo", Version: "2", Arch: "amd64"}},
	}
	baseline := []BaselinePackage{{Name: "foo", Version: "1", Arch: "amd64", Installed: true, Provides: []string{"virtual-lib"}}}
	got := requestedIdentities(plan, baseline)
	if strings.Join(got, ",") != "virtual-lib,foo:amd64" {
		t.Fatalf("identities = %v", got)
	}
}

func TestCheckPoolArchitectures(t *testing.T) {
	pkg := func(name, arch string) ResolvedPackage { return ResolvedPackage{Name: name, Version: "1", Arch: arch} }
	cases := []struct {
		name    string
		plan    *ResolutionPlan
		wantErr string
	}{
		{"native and all", &ResolutionPlan{ToInstall: []ResolvedPackage{pkg("tree", "amd64"), pkg("tzdata", "all")}}, ""},
		{"foreign the resolver chose", &ResolutionPlan{Seed: []string{"tree"}, ToInstall: []ResolvedPackage{pkg("tree", "amd64"), pkg("libfoo", "i386")}}, "libfoo:i386"},
		// Not enabled in the installed system either way, so a request does not make it work.
		{"foreign a request names", &ResolutionPlan{Seed: []string{"libfoo:i386"}, Requested: []string{"libfoo:i386"}, ToInstall: []ResolvedPackage{pkg("libfoo", "i386"), pkg("libc6", "i386")}}, "libc6:i386, libfoo:i386"},
		{"another foreign architecture", &ResolutionPlan{ToInstall: []ResolvedPackage{pkg("libbar", "arm64")}}, "libbar:arm64"},
	}
	for _, c := range cases {
		err := checkPoolArchitectures(c.plan, "amd64")
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: err = %v, want it to name %s", c.name, err, c.wantErr)
		}
	}
}

func TestMergeAutoinstallInteractiveAsksForEverySectionAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte(unattendedBase), "s", "", nil, nil, nil, "amd64", true)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Interactive []string `yaml:"interactive-sections"`
		Identity    struct{ Username string }
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Interactive) != 1 || doc.Interactive[0] != "*" {
		t.Errorf("interactive-sections = %v, want [*]", doc.Interactive)
	}
	if doc.Identity.Username != "ict" {
		t.Errorf("the baseline's identity must stay:\n%s", out)
	}
}

func TestMergeAutoinstallLeavesTheBaselinesInteractiveSectionsAloneByDefault(t *testing.T) {
	t.Parallel()
	out, err := mergeAutoinstall([]byte(unattendedBase), "s", "", nil, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "'*'") {
		t.Errorf("a baseline's own interactive-sections must stay as written:\n%s", out)
	}
	plain, err := mergeAutoinstall([]byte("identity:\n  username: ict\n"), "s", "", nil, nil, nil, "amd64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "interactive-sections") {
		t.Errorf("an unattended baseline must stay unattended:\n%s", plain)
	}
}

func TestMergeAutoinstallInteractiveRefusesInteractiveSectionsThatAreNotAList(t *testing.T) {
	t.Parallel()
	if _, err := mergeAutoinstall([]byte("interactive-sections: storage\n"), "s", "", nil, nil, nil, "amd64", true); err == nil {
		t.Error("interactive-sections that is not a list must be refused")
	}
}
