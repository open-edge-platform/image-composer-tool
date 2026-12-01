package sourceprovenance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	utilsfile "github.com/open-edge-platform/image-composer-tool/internal/utils/file"
)

func StagedSources(stagedManifest string) ([]manifest.ProvenanceSource, error) {
	if strings.TrimSpace(stagedManifest) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(stagedManifest)
	if err != nil {
		return nil, fmt.Errorf("reading staged provenance manifest: %w", err)
	}
	var provenance manifest.ProvenanceManifest
	if err := json.Unmarshal(data, &provenance); err != nil {
		return nil, fmt.Errorf("decoding staged provenance manifest: %w", err)
	}
	return provenance.SourcePackages, nil
}

func FinalizeArtifactSidecars(stagedManifest, rawPath string, outputs []string) ([]string, error) {
	if strings.TrimSpace(stagedManifest) == "" {
		return nil, removeStaleSidecars(rawPath, outputs)
	}
	data, err := os.ReadFile(stagedManifest)
	if err != nil {
		return nil, fmt.Errorf("reading staged provenance manifest: %w", err)
	}
	var provenance manifest.ProvenanceManifest
	if err := json.Unmarshal(data, &provenance); err != nil {
		return nil, fmt.Errorf("decoding staged provenance manifest: %w", err)
	}
	written := make([]string, 0, len(outputs))
	for _, artifact := range outputs {
		digest, err := utilsfile.SHA256(artifact)
		if err != nil {
			removeFiles(written)
			return nil, fmt.Errorf("hashing final image artifact %s: %w", artifact, err)
		}
		finalized, err := provenance.WithFinalImageSHA256(digest)
		if err != nil {
			removeFiles(written)
			return nil, err
		}
		sidecar := artifact + ".provenance.json"
		if err := manifest.WriteProvenanceManifest(sidecar, finalized); err != nil {
			removeFiles(written)
			return nil, fmt.Errorf("writing provenance sidecar %s: %w", sidecar, err)
		}
		written = append(written, sidecar)
	}
	if err := removeStaleSidecars(rawPath, outputs); err != nil {
		removeFiles(written)
		return nil, err
	}
	return written, nil
}

func removeStaleSidecars(rawPath string, outputs []string) error {
	dir := filepath.Dir(rawPath)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading provenance output directory: %w", err)
	}
	base := strings.TrimSuffix(filepath.Base(rawPath), filepath.Ext(rawPath))
	current := make(map[string]bool, len(outputs))
	for _, output := range outputs {
		current[filepath.Base(output)+".provenance.json"] = true
	}
	var failures []error
	for _, entry := range entries {
		name := entry.Name()
		if current[name] || !isImageSidecarForBase(name, base) {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			failures = append(failures, fmt.Errorf("remove stale provenance sidecar %s: %w", path, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("removing stale provenance sidecars: %v", failures)
	}
	return nil
}

func isImageSidecarForBase(name, base string) bool {
	artifact := strings.TrimSuffix(name, ".provenance.json")
	if artifact == name {
		return false
	}
	for _, imageType := range []string{"raw", "qcow2", "vhd", "vhdx", "vmdk", "vdi", "tar"} {
		if artifact == base+"."+imageType {
			return true
		}
		for _, compression := range []string{"gz", "gzip", "xz", "zstd", "bz2"} {
			if artifact == base+"."+imageType+"."+compression {
				return true
			}
		}
	}
	return false
}

func removeFiles(paths []string) {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			continue
		}
	}
}
