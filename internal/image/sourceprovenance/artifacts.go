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
			_ = os.Remove(sidecar)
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

func RemovePublishedArtifacts(paths, sidecars []string) {
	removeFiles(sidecars)
	removeFiles(paths)
}

func removeStaleSidecars(rawPath string, outputs []string) error {
	base := strings.TrimSuffix(rawPath, filepath.Ext(rawPath))
	matches, err := filepath.Glob(base + "*.provenance.json")
	if err != nil {
		return fmt.Errorf("finding stale provenance sidecars: %w", err)
	}
	current := make(map[string]bool, len(outputs))
	for _, output := range outputs {
		current[output+".provenance.json"] = true
	}
	var failures []error
	for _, match := range matches {
		if current[match] {
			continue
		}
		if err := os.Remove(match); err != nil && !os.IsNotExist(err) {
			failures = append(failures, fmt.Errorf("remove stale provenance sidecar %s: %w", match, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("removing stale provenance sidecars: %v", failures)
	}
	return nil
}

func removeFiles(paths []string) {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			continue
		}
	}
}
