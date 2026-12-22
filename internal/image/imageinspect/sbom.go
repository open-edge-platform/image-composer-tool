package imageinspect

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
)

// safeSBOMFileName allows only SBOM basenames that are inert to the shell and
// the debugfs -R parser, since the name is later handed to debugfs (CWE-78).
var safeSBOMFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.[Jj][Ss][Oo][Nn]$`)

// IsSBOMFileName reports whether name can be the image's SBOM: a ".json" name made of the
// characters the inspector can hand to debugfs safely. It is the one rule for every
// inspector reader (the in-place filesystem, the FAT volume and the ext partition) and for
// the overlay build, which has to name its merged SBOM so that the inspector finds it.
func IsSBOMFileName(name string) bool {
	return safeSBOMFileName.MatchString(name)
}

// safeSBOMFilePath allows only absolute paths whose every component is inert to
// the shell and debugfs; the sink interpolates the whole path, not just the base.
var safeSBOMFilePath = regexp.MustCompile(`^(?:/[A-Za-z0-9._-]+)+$`)

func inspectSBOMFromImageRaw(img io.ReaderAt, pt PartitionTableSummary) SBOMSummary {
	summary := SBOMSummary{Format: "spdx"}
	rootCandidates := rankRootPartitionCandidates(pt)
	if len(rootCandidates) == 0 {
		summary.Notes = append(summary.Notes, "SBOM root partition candidate not found")
		return summary
	}

	for _, candidateIndex := range rootCandidates {
		partitionSummary := pt.Partitions[candidateIndex]
		fsType := ""
		if partitionSummary.Filesystem != nil {
			fsType = strings.ToLower(strings.TrimSpace(partitionSummary.Filesystem.Type))
		}

		partOff := partitionStartOffset(pt, partitionSummary)
		var (
			sbomData     []byte
			sbomFileName string
			sbomPath     string
			err          error
		)

		sbomData, sbomFileName, sbomPath, err = readSBOMFromRawPartition(img, partOff, partitionSummary.SizeBytes, fsType)

		if err != nil {
			summary.Notes = append(summary.Notes,
				fmt.Sprintf("failed to read SBOM from partition %d (%s): %v",
					partitionSummary.Index, partitionSummary.Name, err))
			continue
		}

		summary.Present = true
		summary.Path = sbomPath
		summary.FileName = sbomFileName
		summary.SizeBytes = int64(len(sbomData))
		summary.SHA256 = sha256Hex(sbomData)
		summary.Content = append([]byte(nil), sbomData...)

		canonicalSHA, pkgCount, canonicalErr := canonicalSPDXSHA256(sbomData)
		if canonicalErr != nil {
			summary.Notes = append(summary.Notes, "SBOM SPDX parse failed; compare falls back to raw hash")
			return summary
		}

		summary.CanonicalSHA256 = canonicalSHA
		summary.PackageCount = pkgCount
		return summary
	}

	summary.Notes = append(summary.Notes, "SBOM not found at /usr/share/sbom")
	return summary
}

func inspectSBOMFromImageFilesystem(disk diskAccessorFS, pt PartitionTableSummary) SBOMSummary {
	summary := SBOMSummary{Format: "spdx"}
	rootCandidates := rankRootPartitionCandidates(pt)
	if len(rootCandidates) == 0 {
		summary.Notes = append(summary.Notes, "SBOM root partition candidate not found")
		return summary
	}

	dirCandidates := []string{manifest.ImageSBOMPath, strings.TrimPrefix(manifest.ImageSBOMPath, "/")}

	for _, candidateIndex := range rootCandidates {
		partitionSummary := pt.Partitions[candidateIndex]
		partitionNumber, ok := diskfsPartitionNumberForSummary(disk, partitionSummary)
		if !ok {
			summary.Notes = append(summary.Notes,
				fmt.Sprintf("partition %d (%s): could not resolve diskfs partition number",
					partitionSummary.Index, partitionSummary.Name))
			continue
		}

		filesystemHandle, err := disk.GetFilesystem(partitionNumber)
		if err != nil || filesystemHandle == nil {
			summary.Notes = append(summary.Notes,
				fmt.Sprintf("partition %d (%s): open filesystem failed: %v",
					partitionSummary.Index, partitionSummary.Name, err))
			continue
		}

		for _, sbomDir := range dirCandidates {
			sbomDir = strings.TrimSpace(sbomDir)
			if sbomDir == "" {
				continue
			}

			sbomDirEntries, readDirErr := filesystemHandle.ReadDir(sbomDir)
			if readDirErr != nil {
				summary.Notes = append(summary.Notes,
					fmt.Sprintf("partition %d (%s): read dir %q failed: %v",
						partitionSummary.Index, partitionSummary.Name, sbomDir, readDirErr))
				continue
			}

			sbomFileName, found := pickSBOMFileNameFromFS(sbomDirEntries)
			if !found {
				summary.Notes = append(summary.Notes, "SBOM directory present but no SPDX JSON file found")
				continue
			}

			fileCandidates := []string{
				path.Join(sbomDir, sbomFileName),
				path.Join(strings.TrimPrefix(sbomDir, "/"), sbomFileName),
			}

			for _, sbomFilePath := range fileCandidates {
				sbomFile, openErr := filesystemHandle.OpenFile(sbomFilePath, os.O_RDONLY)
				if openErr != nil {
					summary.Notes = append(summary.Notes,
						fmt.Sprintf("partition %d (%s): open %q failed: %v",
							partitionSummary.Index, partitionSummary.Name, sbomFilePath, openErr))
					continue
				}

				sbomData, readErr := io.ReadAll(sbomFile)
				if closeErr := sbomFile.Close(); closeErr != nil {
					summary.Notes = append(summary.Notes, fmt.Sprintf("failed to close SBOM file %s", sbomFilePath))
				}
				if readErr != nil {
					summary.Notes = append(summary.Notes, fmt.Sprintf("failed to read SBOM file %s", sbomFilePath))
					continue
				}

				summary.Present = true
				summary.Path = path.Join(manifest.ImageSBOMPath, sbomFileName)
				summary.FileName = sbomFileName
				summary.SizeBytes = int64(len(sbomData))
				summary.SHA256 = sha256Hex(sbomData)
				summary.Content = append([]byte(nil), sbomData...)

				canonicalSHA, pkgCount, canonicalErr := canonicalSPDXSHA256(sbomData)
				if canonicalErr != nil {
					summary.Notes = append(summary.Notes, "SBOM SPDX parse failed; compare falls back to raw hash")
					return summary
				}

				summary.CanonicalSHA256 = canonicalSHA
				summary.PackageCount = pkgCount
				return summary
			}
		}
	}

	summary.Notes = append(summary.Notes, "SBOM not found at /usr/share/sbom")
	return summary
}

func partitionStartOffset(pt PartitionTableSummary, partitionSummary PartitionSummary) int64 {
	logicalSectorSize := pt.LogicalSectorSize
	if partitionSummary.LogicalSectorSize > 0 {
		logicalSectorSize = int64(partitionSummary.LogicalSectorSize)
	}

	if logicalSectorSize <= 0 {
		logicalSectorSize = 512
	}

	return int64(partitionSummary.StartLBA) * logicalSectorSize
}

func pickSBOMFileNameFromFAT(entries []fatDirEntry) (string, bool) {
	fileNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.isDir {
			continue
		}
		fileNames = append(fileNames, entry.name)
	}

	return pickSBOMFileNameFromNames(fileNames)
}

func pickSBOMFileNameFromFS[T interface {
	Name() string
	Info() (fs.FileInfo, error)
}](entries []T) (string, bool) {
	fileNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		// Only a regular file can be the SBOM: a link, pipe, socket or device must not
		// outrank one. The mode comes from the entry's own info, since a listing can leave
		// the type unset.
		if info, err := entry.Info(); err != nil || !info.Mode().IsRegular() {
			continue
		}
		fileNames = append(fileNames, entry.Name())
	}

	return pickSBOMFileNameFromNames(fileNames)
}

func pickSBOMFileNameFromNames(fileNames []string) (string, bool) {
	var preferred []string
	var fallback []string

	for _, fileName := range fileNames {
		// The name is used as it is: it has to be the name of the file on the image. It
		// also has to be free of shell/debugfs metacharacters before it can reach debugfs (CWE-78).
		name := fileName
		if !IsSBOMFileName(name) {
			continue
		}
		lowerName := strings.ToLower(name)

		if strings.HasPrefix(lowerName, "spdx_manifest") {
			preferred = append(preferred, name)
			continue
		}
		fallback = append(fallback, name)
	}

	if len(preferred) > 0 {
		sort.Strings(preferred)
		return preferred[0], true
	}
	if len(fallback) > 0 {
		sort.Strings(fallback)
		return fallback[0], true
	}

	return "", false
}

func rankRootPartitionCandidates(pt PartitionTableSummary) []int {
	indexes := make([]int, 0, len(pt.Partitions))
	for idx := range pt.Partitions {
		indexes = append(indexes, idx)
	}

	score := func(partitionSummary PartitionSummary) int {
		name := strings.ToLower(strings.TrimSpace(partitionSummary.Name))
		fsType := ""
		if partitionSummary.Filesystem != nil {
			fsType = strings.ToLower(strings.TrimSpace(partitionSummary.Filesystem.Type))
		}

		total := 0
		if strings.Contains(name, "root") || strings.Contains(name, "rootfs") {
			total += 200
		}
		if strings.Contains(name, "system") {
			total += 120
		}
		if fsType == "ext4" || fsType == "ext3" || fsType == "ext2" || fsType == "xfs" || fsType == "btrfs" {
			total += 100
		}
		if fsType == "squashfs" {
			total += 80
		}
		if isVFATLike(fsType) {
			total += 20
		}

		return total
	}

	sort.Slice(indexes, func(i, j int) bool {
		left := pt.Partitions[indexes[i]]
		right := pt.Partitions[indexes[j]]

		leftScore := score(left)
		rightScore := score(right)
		if leftScore != rightScore {
			return leftScore > rightScore
		}

		if left.SizeBytes != right.SizeBytes {
			return left.SizeBytes > right.SizeBytes
		}

		return left.Index < right.Index
	})

	return indexes
}

type spdxComparableDoc struct {
	Packages []spdxComparablePackage `json:"packages"`
}

type spdxComparablePackage struct {
	Name             string                 `json:"name,omitempty"`
	VersionInfo      string                 `json:"versionInfo,omitempty"`
	DownloadLocation string                 `json:"downloadLocation,omitempty"`
	Supplier         string                 `json:"supplier,omitempty"`
	LicenseDeclared  string                 `json:"licenseDeclared,omitempty"`
	LicenseConcluded string                 `json:"licenseConcluded,omitempty"`
	Checksum         []spdxComparableDigest `json:"checksum,omitempty"`
}

type spdxComparableDigest struct {
	Algorithm     string `json:"algorithm"`
	ChecksumValue string `json:"checksumValue"`
}

func canonicalSPDXSHA256(spdxData []byte) (string, int, error) {
	_, canonicalHash, pkgCount, err := parseAndCanonicalizeSPDX(spdxData)
	if err != nil {
		return "", 0, fmt.Errorf("failed to parse SPDX JSON: %w", err)
	}

	return canonicalHash, pkgCount, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SPDXCompareResult is the result of comparing two SPDX manifest files.
type SPDXCompareResult struct {
	FromPath          string   `json:"fromPath" yaml:"fromPath"`
	ToPath            string   `json:"toPath" yaml:"toPath"`
	Equal             bool     `json:"equal" yaml:"equal"`
	FromSHA256        string   `json:"fromSha256,omitempty" yaml:"fromSha256,omitempty"`
	ToSHA256          string   `json:"toSha256,omitempty" yaml:"toSha256,omitempty"`
	FromCanonicalHash string   `json:"fromCanonicalSha256,omitempty" yaml:"fromCanonicalSha256,omitempty"`
	ToCanonicalHash   string   `json:"toCanonicalSha256,omitempty" yaml:"toCanonicalSha256,omitempty"`
	FromPackageCount  int      `json:"fromPackageCount,omitempty" yaml:"fromPackageCount,omitempty"`
	ToPackageCount    int      `json:"toPackageCount,omitempty" yaml:"toPackageCount,omitempty"`
	AddedPackages     []string `json:"addedPackages,omitempty" yaml:"addedPackages,omitempty"`
	RemovedPackages   []string `json:"removedPackages,omitempty" yaml:"removedPackages,omitempty"`
	// UpgradedPackages are packages present in both images under the same name but
	// with a differing version/download location, formatted "name: fromVer -> toVer".
	// Version-keyed diffing would otherwise report each such package as one removed
	// and one added entry; classifying it as a single change keeps an upgrade (the
	// common overlay case) from looking like a deletion.
	UpgradedPackages []string `json:"upgradedPackages,omitempty" yaml:"upgradedPackages,omitempty"`
}

// CompareSPDXFiles compares two SPDX JSON files using canonicalized package content.
func CompareSPDXFiles(fromPath, toPath string) (*SPDXCompareResult, error) {
	fromData, err := os.ReadFile(fromPath)
	if err != nil {
		return nil, fmt.Errorf("read from SPDX file: %w", err)
	}

	toData, err := os.ReadFile(toPath)
	if err != nil {
		return nil, fmt.Errorf("read to SPDX file: %w", err)
	}

	return CompareSPDXData(fromPath, fromData, toPath, toData)
}

// CompareSPDXData compares two already-read SPDX JSON documents using
// canonicalized package content. The paths are used only to label the result
// and in error messages; the bytes are the SPDX documents themselves (read from
// a standalone .json file or extracted from an image's embedded SBOM). This is
// the shared core of CompareSPDXFiles and the compare command's spdx mode.
func CompareSPDXData(fromPath string, fromData []byte, toPath string, toData []byte) (*SPDXCompareResult, error) {
	fromDoc, fromCanonicalHash, fromCount, err := parseAndCanonicalizeSPDX(fromData)
	if err != nil {
		return nil, fmt.Errorf("parse from SPDX file: %w", err)
	}

	toDoc, toCanonicalHash, toCount, err := parseAndCanonicalizeSPDX(toData)
	if err != nil {
		return nil, fmt.Errorf("parse to SPDX file: %w", err)
	}

	added, removed, upgraded := diffSPDXPackages(fromDoc.Packages, toDoc.Packages)

	result := &SPDXCompareResult{
		FromPath:          fromPath,
		ToPath:            toPath,
		FromSHA256:        sha256Hex(fromData),
		ToSHA256:          sha256Hex(toData),
		FromCanonicalHash: fromCanonicalHash,
		ToCanonicalHash:   toCanonicalHash,
		FromPackageCount:  fromCount,
		ToPackageCount:    toCount,
		AddedPackages:     added,
		RemovedPackages:   removed,
		UpgradedPackages:  upgraded,
	}

	result.Equal = result.FromCanonicalHash == result.ToCanonicalHash &&
		len(added) == 0 && len(removed) == 0 && len(upgraded) == 0

	return result, nil
}

func parseAndCanonicalizeSPDX(spdxData []byte) (spdxComparableDoc, string, int, error) {
	var spdxDoc spdxComparableDoc
	if err := json.Unmarshal(spdxData, &spdxDoc); err != nil {
		return spdxComparableDoc{}, "", 0, err
	}

	for packageIndex := range spdxDoc.Packages {
		sort.Slice(spdxDoc.Packages[packageIndex].Checksum, func(i, j int) bool {
			left := spdxDoc.Packages[packageIndex].Checksum[i]
			right := spdxDoc.Packages[packageIndex].Checksum[j]
			if left.Algorithm == right.Algorithm {
				return left.ChecksumValue < right.ChecksumValue
			}
			return left.Algorithm < right.Algorithm
		})
	}

	sort.Slice(spdxDoc.Packages, func(i, j int) bool {
		left := spdxDoc.Packages[i]
		right := spdxDoc.Packages[j]

		if left.Name != right.Name {
			return left.Name < right.Name
		}
		if left.VersionInfo != right.VersionInfo {
			return left.VersionInfo < right.VersionInfo
		}
		if left.DownloadLocation != right.DownloadLocation {
			return left.DownloadLocation < right.DownloadLocation
		}
		return left.Supplier < right.Supplier
	})

	canonicalJSON, err := json.Marshal(spdxDoc)
	if err != nil {
		return spdxComparableDoc{}, "", 0, err
	}

	return spdxDoc, sha256Hex(canonicalJSON), len(spdxDoc.Packages), nil
}

// diffSPDXPackages classifies the difference between two package sets into
// added, removed, and upgraded. Packages are matched on the full identity key
// (name|version|downloadLocation): a key in only one set is a candidate add or
// remove. Candidate adds and removes are then grouped by package name, and a
// name that has exactly ONE candidate add and exactly ONE candidate remove is
// reconciled into a single upgrade ("name: fromVer -> toVer") — so a version
// bump (the common overlay case) is not reported as an unrelated deletion plus
// addition.
//
// The 1:1 restriction is deliberate: a name may legitimately carry more than
// one entry (e.g. multiarch installs like libc6:amd64 + libc6:i386, or several
// download locations for one name). In those N:M cases there is no unambiguous
// from->to pairing, so the entries stay as genuine adds and removes rather than
// being collapsed into a fabricated upgrade line (or silently dropped, which a
// name-keyed map would do).
func diffSPDXPackages(fromPkgs, toPkgs []spdxComparablePackage) (added, removed, upgraded []string) {
	fromByKey := make(map[string]spdxComparablePackage, len(fromPkgs))
	toByKey := make(map[string]spdxComparablePackage, len(toPkgs))

	for _, pkg := range fromPkgs {
		fromByKey[spdxPackageKey(pkg)] = pkg
	}
	for _, pkg := range toPkgs {
		toByKey[spdxPackageKey(pkg)] = pkg
	}

	// Candidate adds/removes: keys present on exactly one side, grouped by
	// package name (as slices) so a clean 1:1 pair can be reconciled into an
	// upgrade below while N:M groups are left intact.
	addedByName := make(map[string][]spdxComparablePackage)
	removedByName := make(map[string][]spdxComparablePackage)

	for key, pkg := range toByKey {
		if _, exists := fromByKey[key]; !exists {
			addedByName[pkg.Name] = append(addedByName[pkg.Name], pkg)
		}
	}
	for key, pkg := range fromByKey {
		if _, exists := toByKey[key]; !exists {
			removedByName[pkg.Name] = append(removedByName[pkg.Name], pkg)
		}
	}

	for name, addPkgs := range addedByName {
		removePkgs := removedByName[name]
		// Only a clean 1:1 (one candidate add, one candidate remove for this
		// name) is an unambiguous upgrade. Anything else stays as adds/removes.
		if len(addPkgs) == 1 && len(removePkgs) == 1 {
			upgraded = append(upgraded, fmt.Sprintf("%s: %s -> %s",
				name, versionOrUnknown(removePkgs[0].VersionInfo), versionOrUnknown(addPkgs[0].VersionInfo)))
			delete(removedByName, name)
			continue
		}
		for _, pkg := range addPkgs {
			added = append(added, spdxPackageKey(pkg))
		}
	}

	for _, removePkgs := range removedByName {
		for _, pkg := range removePkgs {
			removed = append(removed, spdxPackageKey(pkg))
		}
	}

	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(upgraded)

	return added, removed, upgraded
}

// versionOrUnknown renders an empty SPDX versionInfo as a stable placeholder so
// an upgrade line never reads "name:  -> x" when a baseline SBOM omitted the
// version.
func versionOrUnknown(version string) string {
	if strings.TrimSpace(version) == "" {
		return "unknown"
	}
	return version
}

func spdxPackageKey(pkg spdxComparablePackage) string {
	return strings.Join([]string{pkg.Name, pkg.VersionInfo, pkg.DownloadLocation}, "|")
}
