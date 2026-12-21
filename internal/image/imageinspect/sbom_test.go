package imageinspect

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCanonicalSPDXSHA256_StableAcrossOrder(t *testing.T) {
	first := []byte(`{
  "packages": [
    {
      "name": "zlib",
      "versionInfo": "1.2.13",
      "downloadLocation": "https://example.com/zlib.rpm",
      "checksum": [
        {"algorithm": "SHA1", "checksumValue": "bbb"},
        {"algorithm": "SHA256", "checksumValue": "aaa"}
      ]
    },
    {
      "name": "acl",
      "versionInfo": "2.3.1",
      "downloadLocation": "https://example.com/acl.rpm",
      "checksum": [
        {"algorithm": "SHA256", "checksumValue": "ccc"}
      ]
    }
  ]
}`)

	second := []byte(`{
  "packages": [
    {
      "name": "acl",
      "versionInfo": "2.3.1",
      "downloadLocation": "https://example.com/acl.rpm",
      "checksum": [
        {"algorithm": "SHA256", "checksumValue": "ccc"}
      ]
    },
    {
      "name": "zlib",
      "versionInfo": "1.2.13",
      "downloadLocation": "https://example.com/zlib.rpm",
      "checksum": [
        {"algorithm": "SHA256", "checksumValue": "aaa"},
        {"algorithm": "SHA1", "checksumValue": "bbb"}
      ]
    }
  ]
}`)

	h1, n1, err := canonicalSPDXSHA256(first)
	if err != nil {
		t.Fatalf("canonicalSPDXSHA256(first) error: %v", err)
	}
	h2, n2, err := canonicalSPDXSHA256(second)
	if err != nil {
		t.Fatalf("canonicalSPDXSHA256(second) error: %v", err)
	}

	if h1 != h2 {
		t.Fatalf("expected canonical hash to be stable across order, got %q != %q", h1, h2)
	}
	if n1 != 2 || n2 != 2 {
		t.Fatalf("expected package count 2, got %d and %d", n1, n2)
	}
}

func TestCanonicalSPDXSHA256_DetectsContentChange(t *testing.T) {
	base := []byte(`{"packages":[{"name":"acl","versionInfo":"2.3.1"}]}`)
	changed := []byte(`{"packages":[{"name":"acl","versionInfo":"2.3.2"}]}`)

	h1, _, err := canonicalSPDXSHA256(base)
	if err != nil {
		t.Fatalf("canonicalSPDXSHA256(base) error: %v", err)
	}
	h2, _, err := canonicalSPDXSHA256(changed)
	if err != nil {
		t.Fatalf("canonicalSPDXSHA256(changed) error: %v", err)
	}

	if h1 == h2 {
		t.Fatalf("expected canonical hash to differ after content change")
	}
}

func TestCompareImages_SBOMAdded(t *testing.T) {
	from := &ImageSummary{}
	to := &ImageSummary{
		SBOM: SBOMSummary{
			Present:         true,
			FileName:        "spdx_manifest_deb_demo_20260101_000000.json",
			Format:          "spdx",
			CanonicalSHA256: "abc",
		},
	}

	res := CompareImages(from, to)
	if !res.Summary.SBOMChanged {
		t.Fatalf("expected Summary.SBOMChanged=true")
	}
	if res.Diff.SBOM == nil || !res.Diff.SBOM.Changed || res.Diff.SBOM.Added == nil {
		t.Fatalf("expected SBOM added diff, got %+v", res.Diff.SBOM)
	}
}

func TestCompareImages_SBOMCanonicalChanged(t *testing.T) {
	from := &ImageSummary{
		SBOM: SBOMSummary{
			Present:         true,
			FileName:        "spdx_manifest_rpm_demo_20260101_000000.json",
			Format:          "spdx",
			CanonicalSHA256: "aaa",
			PackageCount:    100,
		},
	}
	to := &ImageSummary{
		SBOM: SBOMSummary{
			Present:         true,
			FileName:        "spdx_manifest_rpm_demo_20260102_000000.json",
			Format:          "spdx",
			CanonicalSHA256: "bbb",
			PackageCount:    101,
		},
	}

	res := CompareImages(from, to)
	if res.Diff.SBOM == nil || !res.Diff.SBOM.Changed {
		t.Fatalf("expected SBOM diff, got %+v", res.Diff.SBOM)
	}
	if res.Diff.SBOM.CanonicalSHA256 == nil {
		t.Fatalf("expected canonical SBOM hash diff")
	}
	if res.Diff.SBOM.PackageCount == nil {
		t.Fatalf("expected SBOM package count diff")
	}
	if res.Equality.Class != EqualityDifferent {
		t.Fatalf("expected EqualityDifferent, got %s", res.Equality.Class)
	}
}

func TestCompareSPDXFiles(t *testing.T) {
	tmpDir := t.TempDir()
	fromPath := filepath.Join(tmpDir, "from.spdx.json")
	toPath := filepath.Join(tmpDir, "to.spdx.json")

	fromContent := `{"packages":[{"name":"acl","versionInfo":"2.3.1","downloadLocation":"https://example.com/acl.rpm"}]}`
	toContent := `{"packages":[{"name":"acl","versionInfo":"2.3.2","downloadLocation":"https://example.com/acl.rpm"}]}`

	if err := os.WriteFile(fromPath, []byte(fromContent), 0644); err != nil {
		t.Fatalf("write from SPDX file: %v", err)
	}
	if err := os.WriteFile(toPath, []byte(toContent), 0644); err != nil {
		t.Fatalf("write to SPDX file: %v", err)
	}

	result, err := CompareSPDXFiles(fromPath, toPath)
	if err != nil {
		t.Fatalf("CompareSPDXFiles error: %v", err)
	}

	if result.Equal {
		t.Fatalf("expected SPDX files to differ")
	}
	if result.FromPackageCount != 1 || result.ToPackageCount != 1 {
		t.Fatalf("expected package counts 1 and 1, got %d and %d", result.FromPackageCount, result.ToPackageCount)
	}
	// Same package name with only a version change is a single upgrade, not an
	// unrelated add + remove.
	if len(result.AddedPackages) != 0 || len(result.RemovedPackages) != 0 {
		t.Fatalf("expected no add/remove for a version bump, got added=%d removed=%d",
			len(result.AddedPackages), len(result.RemovedPackages))
	}
	if len(result.UpgradedPackages) != 1 {
		t.Fatalf("expected one upgraded package, got %d: %v", len(result.UpgradedPackages), result.UpgradedPackages)
	}
	if want := "acl: 2.3.1 -> 2.3.2"; result.UpgradedPackages[0] != want {
		t.Errorf("upgrade line = %q, want %q", result.UpgradedPackages[0], want)
	}
}

func TestDiffSPDXPackages_ClassifiesAddRemoveUpgrade(t *testing.T) {
	from := []spdxComparablePackage{
		{Name: "curl", VersionInfo: "8.5.0-1", DownloadLocation: "https://x/curl_8.5.0-1.deb"},
		{Name: "gone", VersionInfo: "1.0", DownloadLocation: "https://x/gone_1.0.deb"},
		// Mirrors the real overlay bug: baseline recorded an empty version and a
		// different (cache-path) location than the upgraded artifact.
		{Name: "linux-libc-dev", VersionInfo: "", DownloadLocation: "/cache/linux-libc-dev_6.8.0-134.134_amd64.deb"},
	}
	to := []spdxComparablePackage{
		{Name: "curl", VersionInfo: "8.5.0-2", DownloadLocation: "https://x/curl_8.5.0-2.deb"},
		{Name: "brand-new", VersionInfo: "2.0", DownloadLocation: "https://x/brand-new_2.0.deb"},
		{Name: "linux-libc-dev", VersionInfo: "260617t095128z-r2", DownloadLocation: "https://intel/linux-libc-dev_260617t095128z-r2_amd64.deb"},
	}

	added, removed, upgraded := diffSPDXPackages(from, to)

	if want := []string{"brand-new|2.0|https://x/brand-new_2.0.deb"}; !equalStrings(added, want) {
		t.Errorf("added = %v, want %v", added, want)
	}
	if want := []string{"gone|1.0|https://x/gone_1.0.deb"}; !equalStrings(removed, want) {
		t.Errorf("removed = %v, want %v", removed, want)
	}
	want := []string{
		"curl: 8.5.0-1 -> 8.5.0-2",
		"linux-libc-dev: unknown -> 260617t095128z-r2", // empty baseline version renders as "unknown"
	}
	if !equalStrings(upgraded, want) {
		t.Errorf("upgraded = %v, want %v", upgraded, want)
	}
}

// TestDiffSPDXPackages_MultipleSameNameNotCollapsed guards the multiarch case:
// when a name carries more than one candidate add and/or remove (e.g. libc6:amd64
// and libc6:i386, distinguished only by download location), there is no
// unambiguous from->to pairing, so the entries must stay as genuine adds/removes
// rather than being collapsed into a single fabricated "upgrade" line — or worse,
// silently dropped by a name-keyed map that keeps only the last entry per name.
func TestDiffSPDXPackages_MultipleSameNameNotCollapsed(t *testing.T) {
	from := []spdxComparablePackage{
		{Name: "libc6", VersionInfo: "2.35-0ubuntu1", DownloadLocation: "https://x/libc6_2.35_amd64.deb"},
		{Name: "libc6", VersionInfo: "2.35-0ubuntu1", DownloadLocation: "https://x/libc6_2.35_i386.deb"},
	}
	to := []spdxComparablePackage{
		{Name: "libc6", VersionInfo: "2.36-0ubuntu1", DownloadLocation: "https://x/libc6_2.36_amd64.deb"},
		{Name: "libc6", VersionInfo: "2.36-0ubuntu1", DownloadLocation: "https://x/libc6_2.36_i386.deb"},
	}

	added, removed, upgraded := diffSPDXPackages(from, to)

	// Two names on each side share the name "libc6": 2 adds + 2 removes is not a
	// clean 1:1, so nothing is reconciled into an upgrade and no entry is lost.
	if len(upgraded) != 0 {
		t.Errorf("upgraded = %v, want none (ambiguous N:M must not collapse to an upgrade)", upgraded)
	}
	wantAdded := []string{
		"libc6|2.36-0ubuntu1|https://x/libc6_2.36_amd64.deb",
		"libc6|2.36-0ubuntu1|https://x/libc6_2.36_i386.deb",
	}
	if !equalStrings(added, wantAdded) {
		t.Errorf("added = %v, want %v", added, wantAdded)
	}
	wantRemoved := []string{
		"libc6|2.35-0ubuntu1|https://x/libc6_2.35_amd64.deb",
		"libc6|2.35-0ubuntu1|https://x/libc6_2.35_i386.deb",
	}
	if !equalStrings(removed, wantRemoved) {
		t.Errorf("removed = %v, want %v", removed, wantRemoved)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestPartitionStartOffset_DefaultSectorSize(t *testing.T) {
	pt := PartitionTableSummary{LogicalSectorSize: 512}
	part := PartitionSummary{StartLBA: 2048}

	off := partitionStartOffset(pt, part)
	if off != 2048*512 {
		t.Fatalf("unexpected offset: got %d, want %d", off, 2048*512)
	}
}

func TestPartitionStartOffset_PartitionSectorSizeOverride(t *testing.T) {
	pt := PartitionTableSummary{LogicalSectorSize: 512}
	part := PartitionSummary{StartLBA: 100, LogicalSectorSize: 4096}

	off := partitionStartOffset(pt, part)
	if off != 100*4096 {
		t.Fatalf("unexpected offset: got %d, want %d", off, 100*4096)
	}
}

func TestPartitionStartOffset_FallbackTo512(t *testing.T) {
	pt := PartitionTableSummary{LogicalSectorSize: 0}
	part := PartitionSummary{StartLBA: 33}

	off := partitionStartOffset(pt, part)
	if off != 33*512 {
		t.Fatalf("unexpected offset: got %d, want %d", off, 33*512)
	}
}

func TestPickSBOMFileNameFromFAT_PrefersSPDXManifest(t *testing.T) {
	entries := []fatDirEntry{
		{name: "notes.txt"},
		{name: "a.json"},
		{name: "spdx_manifest_demo_20260101_000000.json"},
		{name: "dir", isDir: true},
	}

	got, ok := pickSBOMFileNameFromFAT(entries)
	if !ok {
		t.Fatalf("expected to find sbom file")
	}
	if got != "spdx_manifest_demo_20260101_000000.json" {
		t.Fatalf("unexpected file: got %q", got)
	}
}

func TestPickSBOMFileNameFromNames_FallbackAndSorted(t *testing.T) {
	names := []string{"z.json", "b.json", "README.md"}

	got, ok := pickSBOMFileNameFromNames(names)
	if !ok {
		t.Fatalf("expected fallback json file")
	}
	if got != "b.json" {
		t.Fatalf("unexpected fallback file: got %q, want %q", got, "b.json")
	}
}

func TestPickSBOMFileNameFromNames_NoJSON(t *testing.T) {
	names := []string{"README.md", "manifest.txt"}

	_, ok := pickSBOMFileNameFromNames(names)
	if ok {
		t.Fatalf("expected no file match")
	}
}

// TestPickSBOMFileNameFromNames_RejectsShellMetacharacters is a CWE-78
// regression test: an SBOM basename carrying shell/debugfs metacharacters (ext
// filesystems permit quotes and semicolons) must never be selected, since the
// name is later interpolated into a debugfs command run via bash -c.
func TestPickSBOMFileNameFromNames_RejectsShellMetacharacters(t *testing.T) {
	malicious := "spdx_manifest';cd ..;cd etc;cat shadow > MARKER;echo 'x.json"
	names := []string{malicious, "spdx_manifest_ok.json"}

	got, ok := pickSBOMFileNameFromNames(names)
	if !ok {
		t.Fatalf("expected the benign SBOM to be selected")
	}
	if got != "spdx_manifest_ok.json" {
		t.Fatalf("expected benign name to win, got %q", got)
	}

	if _, ok := pickSBOMFileNameFromNames([]string{malicious}); ok {
		t.Fatalf("expected no selection when only a malicious name is present")
	}
}

// TestReadFileFromExtPartitionImage_RejectsUnsafeName ensures the debugfs sink
// refuses a filename with shell/debugfs metacharacters before building or
// running any command (CWE-78). It covers metacharacters both in the basename
// and in a directory component (the full path is interpolated into debugfs -R).
func TestReadFileFromExtPartitionImage_RejectsUnsafeName(t *testing.T) {
	cases := map[string]string{
		"unsafe basename":  "/usr/share/sbom/spdx_manifest';touch MARKER;echo 'x.json",
		"unsafe directory": "/unsafe';touch MARKER;'/spdx_manifest.json",
	}

	for name, malicious := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := readFileFromExtPartitionImage("/nonexistent/partition.img", malicious)
			if err == nil {
				t.Fatalf("expected an error for an unsafe file path")
			}
			if !strings.Contains(err.Error(), "unsafe file path") {
				t.Fatalf("expected refusal error, got: %v", err)
			}
		})
	}
}

func TestPickSBOMFileNameFromFS_PrefersSPDXManifest(t *testing.T) {
	tmp := t.TempDir()
	spdxFile := filepath.Join(tmp, "spdx_manifest_pkg.json")
	fallbackFile := filepath.Join(tmp, "a.json")
	dirPath := filepath.Join(tmp, "subdir")

	if err := os.WriteFile(spdxFile, []byte("{}"), 0644); err != nil {
		t.Fatalf("write spdx file: %v", err)
	}
	if err := os.WriteFile(fallbackFile, []byte("{}"), 0644); err != nil {
		t.Fatalf("write fallback file: %v", err)
	}
	if err := os.Mkdir(dirPath, 0755); err != nil {
		t.Fatalf("create subdir: %v", err)
	}
	// A link that sorts before the regular manifest must not be chosen.
	if err := os.Symlink("spdx_manifest_pkg.json", filepath.Join(tmp, "spdx_manifest_a.json")); err != nil {
		t.Fatalf("create link: %v", err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}

	got, ok := pickSBOMFileNameFromFS(entries)
	if !ok {
		t.Fatalf("expected sbom file from fs")
	}
	if got != "spdx_manifest_pkg.json" {
		t.Fatalf("unexpected file: got %q", got)
	}
}

func TestRankRootPartitionCandidates_PrefersRootAndExt4(t *testing.T) {
	pt := PartitionTableSummary{
		Partitions: []PartitionSummary{
			{
				Index: 1, Name: "efi", SizeBytes: 100,
				Filesystem: &FilesystemSummary{Type: "vfat"},
			},
			{
				Index: 2, Name: "rootfs", SizeBytes: 1000,
				Filesystem: &FilesystemSummary{Type: "ext4"},
			},
			{
				Index: 3, Name: "data", SizeBytes: 2000,
				Filesystem: &FilesystemSummary{Type: "xfs"},
			},
		},
	}

	got := rankRootPartitionCandidates(pt)
	if len(got) != 3 {
		t.Fatalf("unexpected candidate count: got %d", len(got))
	}
	if got[0] != 1 {
		t.Fatalf("expected rootfs partition index position 1 to rank first, got %d", got[0])
	}
}

func TestRankRootPartitionCandidates_TieBreakBySizeThenIndex(t *testing.T) {
	pt := PartitionTableSummary{
		Partitions: []PartitionSummary{
			{Index: 5, Name: "system", SizeBytes: 100, Filesystem: &FilesystemSummary{Type: "ext4"}},
			{Index: 2, Name: "system", SizeBytes: 200, Filesystem: &FilesystemSummary{Type: "ext4"}},
			{Index: 1, Name: "system", SizeBytes: 200, Filesystem: &FilesystemSummary{Type: "ext4"}},
		},
	}

	got := rankRootPartitionCandidates(pt)
	if len(got) != 3 {
		t.Fatalf("unexpected candidate count: got %d", len(got))
	}

	if got[0] != 2 || got[1] != 1 || got[2] != 0 {
		t.Fatalf("unexpected ordering: got %v, want [2 1 0]", got)
	}
}

func TestCollectJSONFilesFromDir_OnlyRegularFilesDirectlyInTheDirectory(t *testing.T) {
	tmp := t.TempDir()
	nested := filepath.Join(tmp, "nested")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatalf("create nested dir: %v", err)
	}
	for _, filePath := range []string{filepath.Join(tmp, "b.json"), filepath.Join(tmp, "a.json"), filepath.Join(nested, "c.json"), filepath.Join(tmp, "ignore.txt")} {
		if err := os.WriteFile(filePath, []byte("x"), 0644); err != nil {
			t.Fatalf("write test file %s: %v", filePath, err)
		}
	}
	// A link, also a dangling one, is not a candidate.
	if err := os.Symlink("a.json", filepath.Join(tmp, "0link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing.json", filepath.Join(tmp, "1dangling.json")); err != nil {
		t.Fatal(err)
	}

	got := collectJSONFilesFromDir(tmp)
	want := []string{filepath.Join(tmp, "a.json"), filepath.Join(tmp, "b.json")}
	if !slices.Equal(got, want) {
		t.Fatalf("collectJSONFilesFromDir = %v, want %v", got, want)
	}
	if got := collectJSONFilesFromDir(filepath.Join(tmp, "absent")); got != nil {
		t.Fatalf("collectJSONFilesFromDir of a missing directory = %v, want none", got)
	}
}

// One rule decides which names count, for every reader of the inspector and for the overlay
// build, which names the merged SBOM after the manifest it replaces.
func TestIsSBOMFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"spdx_manifest.json":        true,
		"SPDX_Manifest-1.2.JSON":    true,
		"a.json":                    true,
		"spdx_manifest build.json":  false, // a space
		" a.json":                   false, // not trimmed: it is not the name of the file
		"a.json ":                   false,
		"a.txt":                     false,
		".json":                     false,
		"spdx\nmanifest.json":       false,
		"spdx_manifest;rm.json":     false,
		"spdx_manifest_\xff.json":   false,
		"spdx_manifest_\u00e9.json": false,
	} {
		if got := IsSBOMFileName(name); got != want {
			t.Errorf("IsSBOMFileName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestPickSBOMFileNameFromFAT_AppliesTheSharedNameRule(t *testing.T) {
	entries := []fatDirEntry{{name: "spdx_manifest build.json"}, {name: "dir.json", isDir: true}, {name: "z.json"}}
	if got, ok := pickSBOMFileNameFromFAT(entries); !ok || got != "z.json" {
		t.Fatalf("pickSBOMFileNameFromFAT = %q, %v, want z.json", got, ok)
	}
	if _, ok := pickSBOMFileNameFromFAT(entries[:2]); ok {
		t.Fatal("a name with a space or a directory must not be chosen")
	}
}

// debugfs rdump preserves links and puts the directory under its base name: a link that sorts
// first must not hide the regular manifest, and a file in a subdirectory is not a candidate.
func TestFindSBOMFileInExtPartitionImage_SkipsLinksAndSubdirectories(t *testing.T) {
	for _, tool := range []string{"mke2fs", "debugfs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "src", "usr", "share", "sbom")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"spdx_manifest_z.json": "{}", "sub/spdx_manifest_0.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("spdx_manifest_z.json", filepath.Join(dir, "spdx_manifest_a.json")); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(tmp, "part.img")
	if err := os.WriteFile(img, make([]byte, 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mke2fs", "-q", "-t", "ext4", "-d", filepath.Join(tmp, "src"), img).CombinedOutput(); err != nil {
		t.Skipf("mke2fs -d is not usable here: %v: %s", err, out)
	}
	name, p, err := findSBOMFileInExtPartitionImage(img)
	if err != nil {
		t.Fatal(err)
	}
	if name != "spdx_manifest_z.json" || p != "/usr/share/sbom/spdx_manifest_z.json" {
		t.Fatalf("findSBOMFileInExtPartitionImage = %q, %q, want the regular manifest", name, p)
	}
}

func TestFindSBOMFileInRawPartition_UnsupportedFilesystem(t *testing.T) {
	_, _, err := findSBOMFileInRawPartition(bytes.NewReader(nil), 0, 0, "ntfs")
	if err == nil {
		t.Fatalf("expected error for unsupported filesystem")
	}
	if !strings.Contains(err.Error(), "not supported for raw SPDX extraction yet") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFindSBOMFileInRawPartition_VFATOpenError(t *testing.T) {
	img := bytes.NewReader(make([]byte, 512)) // invalid FAT boot sector signature

	_, _, err := findSBOMFileInRawPartition(img, 0, 512, "vfat")
	if err == nil {
		t.Fatalf("expected FAT open error")
	}
	if !strings.Contains(err.Error(), "open FAT volume") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadFileFromRawPartition_UnsupportedFilesystem(t *testing.T) {
	_, err := readFileFromRawPartition(bytes.NewReader(nil), 0, 0, "unknownfs", "/usr/share/sbom/file.json")
	if err == nil {
		t.Fatalf("expected error for unsupported filesystem")
	}
	if !strings.Contains(err.Error(), "not supported for raw file reads") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadFileFromRawPartition_VFATOpenError(t *testing.T) {
	img := bytes.NewReader(make([]byte, 512)) // invalid FAT boot sector signature

	_, err := readFileFromRawPartition(img, 0, 512, "vfat", "/usr/share/sbom/spdx_manifest.json")
	if err == nil {
		t.Fatalf("expected FAT open error")
	}
	if !strings.Contains(err.Error(), "open FAT volume") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadSBOMFromRawPartition_UnsupportedFilesystem(t *testing.T) {
	_, _, _, err := readSBOMFromRawPartition(bytes.NewReader(nil), 0, 0, "squashfs")
	if err == nil {
		t.Fatalf("expected error for unsupported filesystem")
	}
	if !strings.Contains(err.Error(), "not supported for raw SPDX extraction yet") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDecode83Name_NoExtension(t *testing.T) {
	got := decode83Name([]byte("KERNEL  " + "   "))
	if got != "KERNEL" {
		t.Fatalf("unexpected 8.3 decode: got %q", got)
	}
}

func TestIsEOC_Branches(t *testing.T) {
	v32 := &fatVol{kind: fat32}
	if v32.isEOC(0x0FFFFFF7) {
		t.Fatalf("did not expect EOC for FAT32 pre-threshold")
	}
	if !v32.isEOC(0x0FFFFFF8) {
		t.Fatalf("expected EOC for FAT32 threshold")
	}

	v16 := &fatVol{kind: fat16}
	if v16.isEOC(0xFFF7) {
		t.Fatalf("did not expect EOC for FAT16 pre-threshold")
	}
	if !v16.isEOC(0xFFF8) {
		t.Fatalf("expected EOC for FAT16 threshold")
	}
}

func TestClusterOff_Branches(t *testing.T) {
	v := &fatVol{dataStart: 4096, clusterSize: 1024}
	if got := v.clusterOff(0); got != 4096 {
		t.Fatalf("unexpected offset for cluster <2: got %d", got)
	}
	if got := v.clusterOff(2); got != 4096 {
		t.Fatalf("unexpected offset for cluster 2: got %d", got)
	}
	if got := v.clusterOff(5); got != 4096+3*1024 {
		t.Fatalf("unexpected offset for cluster 5: got %d", got)
	}
}

func TestFatEntry_FAT16AndFAT32(t *testing.T) {
	buf := make([]byte, 128)

	// FAT16 entry for cluster 3 at offset 6
	binary.LittleEndian.PutUint16(buf[6:8], 0x1234)
	v16 := &fatVol{kind: fat16, fatStart: 0, r: bytes.NewReader(buf)}
	entry16, err := v16.fatEntry(3)
	if err != nil {
		t.Fatalf("fat16 entry error: %v", err)
	}
	if entry16 != 0x1234 {
		t.Fatalf("unexpected fat16 entry: got 0x%x", entry16)
	}

	// FAT32 entry for cluster 4 at offset 16; upper 4 bits must be masked
	binary.LittleEndian.PutUint32(buf[16:20], 0xF2345678)
	v32 := &fatVol{kind: fat32, fatStart: 0, r: bytes.NewReader(buf)}
	entry32, err := v32.fatEntry(4)
	if err != nil {
		t.Fatalf("fat32 entry error: %v", err)
	}
	if entry32 != 0x02345678 {
		t.Fatalf("unexpected fat32 masked entry: got 0x%x", entry32)
	}
}

func TestParseDirEntries_SkipsDeletedVolumeAndDots(t *testing.T) {
	buf := make([]byte, 32*5)

	// deleted entry
	buf[0] = 0xE5

	// volume label entry (should be skipped)
	copy(buf[32:43], []byte("VOLLABEL   "))
	buf[32+11] = 0x08

	// dot entry (should be skipped)
	copy(buf[64:75], []byte(".          "))
	buf[64+11] = 0x10

	// valid file entry
	copy(buf[96:107], []byte("README  TXT"))
	buf[96+11] = 0x20
	binary.LittleEndian.PutUint16(buf[96+26:96+28], 7)
	binary.LittleEndian.PutUint32(buf[96+28:96+32], 42)

	// end marker
	buf[128] = 0x00

	entries, err := parseDirEntries(buf)
	if err != nil {
		t.Fatalf("parseDirEntries error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("unexpected entry count: got %d", len(entries))
	}
	if entries[0].name != "README.TXT" {
		t.Fatalf("unexpected entry name: %q", entries[0].name)
	}
	if entries[0].size != 42 {
		t.Fatalf("unexpected entry size: %d", entries[0].size)
	}
}

func TestReadRootDir_FAT16(t *testing.T) {
	buf := make([]byte, 512)
	copy(buf[0:11], []byte("CONFIG  CFG"))
	buf[11] = 0x20
	binary.LittleEndian.PutUint16(buf[26:28], 3)
	binary.LittleEndian.PutUint32(buf[28:32], 11)

	v := &fatVol{
		r:              bytes.NewReader(buf),
		kind:           fat16,
		bytsPerSec:     512,
		rootDirStart:   0,
		rootDirSectors: 1,
	}

	entries, err := v.readRootDir()
	if err != nil {
		t.Fatalf("readRootDir error: %v", err)
	}
	if len(entries) != 1 || entries[0].name != "CONFIG.CFG" {
		t.Fatalf("unexpected root dir entries: %+v", entries)
	}
}

func TestReadDirFromCluster_DetectsLoop(t *testing.T) {
	buf := make([]byte, 256)
	// FAT16 cluster 2 -> 2 (self-loop) at fat offset 4
	binary.LittleEndian.PutUint16(buf[4:6], 2)

	v := &fatVol{
		r:           bytes.NewReader(buf),
		kind:        fat16,
		fatStart:    0,
		dataStart:   128,
		clusterSize: 32,
	}

	_, err := v.readDirFromCluster(2)
	if err == nil {
		t.Fatalf("expected FAT loop detection error")
	}
	if !strings.Contains(err.Error(), "FAT loop detected") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInspectSBOMFromImageRaw_NoRootCandidate(t *testing.T) {
	summary := inspectSBOMFromImageRaw(bytes.NewReader(nil), PartitionTableSummary{})
	if summary.Present {
		t.Fatalf("expected no SBOM present")
	}
	if len(summary.Notes) == 0 || !strings.Contains(summary.Notes[0], "root partition candidate not found") {
		t.Fatalf("unexpected notes: %v", summary.Notes)
	}
}

func TestInspectSBOMFromImageRaw_UnsupportedFilesystem(t *testing.T) {
	pt := PartitionTableSummary{
		LogicalSectorSize: 512,
		Partitions: []PartitionSummary{
			{
				Index:     1,
				Name:      "rootfs",
				StartLBA:  2048,
				SizeBytes: 4096,
				Filesystem: &FilesystemSummary{
					Type: "unknownfs",
				},
			},
		},
	}

	summary := inspectSBOMFromImageRaw(bytes.NewReader(nil), pt)
	if summary.Present {
		t.Fatalf("expected no SBOM present")
	}
	if len(summary.Notes) < 2 {
		t.Fatalf("expected at least two notes, got %v", summary.Notes)
	}
	if !strings.Contains(summary.Notes[0], "failed to read SBOM from partition") {
		t.Fatalf("unexpected first note: %q", summary.Notes[0])
	}
	if !strings.Contains(summary.Notes[len(summary.Notes)-1], "SBOM not found") {
		t.Fatalf("unexpected final note: %q", summary.Notes[len(summary.Notes)-1])
	}
}

func TestCompareSPDXFiles_Equal(t *testing.T) {
	tmpDir := t.TempDir()
	fromPath := filepath.Join(tmpDir, "from.spdx.json")
	toPath := filepath.Join(tmpDir, "to.spdx.json")

	content := `{"packages":[{"name":"acl","versionInfo":"2.3.1","downloadLocation":"https://example.com/acl.rpm"}]}`
	if err := os.WriteFile(fromPath, []byte(content), 0644); err != nil {
		t.Fatalf("write from SPDX file: %v", err)
	}
	if err := os.WriteFile(toPath, []byte(content), 0644); err != nil {
		t.Fatalf("write to SPDX file: %v", err)
	}

	result, err := CompareSPDXFiles(fromPath, toPath)
	if err != nil {
		t.Fatalf("CompareSPDXFiles error: %v", err)
	}
	if !result.Equal {
		t.Fatalf("expected SPDX files to be equal")
	}
	if len(result.AddedPackages) != 0 || len(result.RemovedPackages) != 0 {
		t.Fatalf("expected no package deltas, got added=%d removed=%d", len(result.AddedPackages), len(result.RemovedPackages))
	}
}

func TestCompareSPDXFiles_FromReadError(t *testing.T) {
	_, err := CompareSPDXFiles("/definitely/missing/from.json", "/definitely/missing/to.json")
	if err == nil {
		t.Fatalf("expected read error")
	}
	if !strings.Contains(err.Error(), "read from SPDX file") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCanonicalSPDXSHA256_InvalidJSON(t *testing.T) {
	_, _, err := canonicalSPDXSHA256([]byte("not-json"))
	if err == nil {
		t.Fatalf("expected canonicalization error for invalid json")
	}
}

func TestCollectJSONFilesFromDir_RefusesADirectoryThatIsALink(t *testing.T) {
	// A regular JSON file in a directory outside the extraction directory, reached only through a link.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "host.json"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	dump := t.TempDir()
	link := filepath.Join(dump, "sbom")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if got := collectJSONFilesFromDir(link); got != nil {
		t.Fatalf("collectJSONFilesFromDir of a link to a directory = %v, want none", got)
	}
}
