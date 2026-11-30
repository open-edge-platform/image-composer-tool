package sourceprovenance

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
)

const EmbeddedFilename = "ict.provenance.json"

type Artifacts struct {
	EmbeddedPath  string
	BuildSidePath string
	Manifest      manifest.ProvenanceManifest
}

func BuildManifest(target manifest.ProvenanceTarget, report Report) manifest.ProvenanceManifest {
	binaryPackages := make([]manifest.ProvenanceBinary, 0, len(report.Packages))
	sourceMap := make(map[string]manifest.ProvenanceSource)
	coverageGaps := make([]string, 0)
	for _, pkg := range report.Packages {
		if pkg.Class == Removed || pkg.Class == ResolvedNotInstalled {
			continue
		}
		binary := manifest.ProvenanceBinary{
			Name: pkg.Name, Version: pkg.Version, Arch: pkg.Arch, MultiArch: pkg.MultiArch,
			SourceName: pkg.SourceName, SourceVersion: pkg.SourceVersion,
			InventoryClass: string(pkg.Class), MappingStatus: MappingStatus(pkg), CoverageGap: pkg.CoverageGap,
		}
		if pkg.CoverageGap {
			coverageGaps = append(coverageGaps, pkg.Name+"@"+pkg.Version+": origin unknown")
		}
		binary.BinaryRepositoryID = pkg.BinaryRepositoryID
		binary.BinaryRepositoryURL = pkg.BinaryRepositoryURL
		binary.BinaryRepositorySuite = pkg.BinaryRepositorySuite
		binary.BinaryRepositoryComponent = pkg.BinaryRepositoryComponent
		if pkg.HasVerifiedSource() {
			binary.RepositoryID = pkg.RepositoryID
			key := pkg.RepositoryID + "\x00" + pkg.SourceName + "\x00" + pkg.SourceVersion
			if _, found := sourceMap[key]; !found {
				sourceMap[key] = ManifestSource(pkg)
			}
		}
		binaryPackages = append(binaryPackages, binary)
	}
	sources := make([]manifest.ProvenanceSource, 0, len(sourceMap))
	for _, source := range sourceMap {
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].RepositoryID != sources[j].RepositoryID {
			return sources[i].RepositoryID < sources[j].RepositoryID
		}
		if sources[i].Name != sources[j].Name {
			return sources[i].Name < sources[j].Name
		}
		return sources[i].Version < sources[j].Version
	})
	provenance := manifest.NewProvenanceManifest(target, "full-inventory", binaryPackages, sources)
	provenance.CoverageGaps = coverageGaps
	return provenance
}

func MappingStatus(pkg Package) string {
	if pkg.Class != ResolvedAndInstalled || pkg.CoverageGap {
		return manifest.ProvenanceStatusOriginUnknown
	}
	if pkg.HasVerifiedSource() {
		return manifest.ProvenanceStatusResolved
	}
	if pkg.MappingStatus == "" || pkg.MappingStatus == manifest.ProvenanceStatusResolved {
		return manifest.ProvenanceStatusUnavailable
	}
	return pkg.MappingStatus
}

func ManifestSource(pkg Package) manifest.ProvenanceSource {
	evidence := pkg.SourceEvidence
	status := "verified"
	if evidence.Offline {
		status = "verified-offline"
	}
	source := manifest.ProvenanceSource{
		Name: pkg.SourceName, Version: pkg.SourceVersion, RepositoryID: evidence.RepositoryID,
		ReleaseDigest: evidence.ReleaseDigest, SourceIndexDigest: evidence.IndexDigest,
		SigningKeyFingerprint: evidence.SigningKeyFingerprint, RepositoryStatus: status,
		MappingStatus: manifest.ProvenanceStatusResolved, ArtifactRetrieval: manifest.ProvenanceArtifactNotRequested,
	}
	for _, artifact := range evidence.Artifacts {
		source.Artifacts = append(source.Artifacts, manifest.ProvenanceArtifact(artifact))
	}
	return source
}

func Stage(root string, target manifest.ProvenanceTarget, report Report) (*Artifacts, error) {
	provenance := BuildManifest(target, report)
	tempDir := config.TempDir()
	embeddedPath := filepath.Join(tempDir, EmbeddedFilename)
	if err := manifest.WriteProvenanceManifest(embeddedPath, provenance); err != nil {
		return nil, fmt.Errorf("writing embedded provenance manifest: %w", err)
	}
	data, err := os.ReadFile(embeddedPath)
	if err != nil {
		return nil, fmt.Errorf("reading staged provenance manifest: %w", err)
	}
	destination := filepath.Join(root, filepath.FromSlash(manifest.ImageSBOMPath), EmbeddedFilename)
	if err := rejectSymlinkParents(root, destination); err != nil {
		return nil, fmt.Errorf("refusing to embed provenance manifest: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return nil, fmt.Errorf("creating provenance manifest directory: %w", err)
	}
	if err := security.SafeWriteFile(destination, data, 0o640, security.RejectSymlinks); err != nil {
		return nil, fmt.Errorf("embedding provenance manifest: %w", err)
	}
	buildSidePath := filepath.Join(tempDir, "build-provenance.json")
	if err := manifest.WriteProvenanceManifest(buildSidePath, provenance); err != nil {
		return nil, fmt.Errorf("writing build-side provenance manifest: %w", err)
	}
	return &Artifacts{EmbeddedPath: embeddedPath, BuildSidePath: buildSidePath, Manifest: provenance}, nil
}

func Sources(report Report) []manifest.ProvenanceSource {
	provenance := BuildManifest(manifest.ProvenanceTarget{}, report)
	return provenance.SourcePackages
}

func rejectSymlinkParents(root, destination string) error {
	root = filepath.Clean(root)
	relative, err := filepath.Rel(root, destination)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("destination is outside image root")
	}
	current := root
	components := strings.Split(relative, string(filepath.Separator))
	for _, component := range components[:len(components)-1] {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in provenance destination path: %s", current)
		}
	}
	return nil
}
