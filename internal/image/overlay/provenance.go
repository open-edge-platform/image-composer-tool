package overlay

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/image/sourceprovenance"
)

const provenanceEmbeddedFilename = "ict.provenance.json"

type overlayProvenanceArtifacts struct {
	embeddedPath  string
	buildSidePath string
}

func stageOverlayProvenanceArtifacts(template *config.ImageTemplate, info *BaselineInfo, rootMount string, report *FinalInventoryReport) (*overlayProvenanceArtifacts, error) {
	if template == nil {
		return nil, fmt.Errorf("overlay provenance: image template cannot be nil")
	}
	if !sourceprovenance.Requested(template) {
		return nil, nil
	}
	target := manifest.ProvenanceTarget{
		ImageName: template.GetImageName(), ImageVersion: template.Image.Version,
		OS: template.Target.OS, Dist: template.Target.Dist, Arch: template.Target.Arch, ImageType: template.Target.ImageType,
	}
	if info != nil {
		target.OS = info.OS
		target.Arch = info.Arch
	}
	var finalReport FinalInventoryReport
	if report != nil {
		finalReport = *report
	}
	artifacts, err := sourceprovenance.Stage(rootMount, target, finalReport)
	if err != nil {
		return nil, err
	}
	template.ProvenanceBuildSidePath = artifacts.BuildSidePath
	return &overlayProvenanceArtifacts{embeddedPath: artifacts.EmbeddedPath, buildSidePath: artifacts.BuildSidePath}, nil
}

func finalizeOverlayProvenance(buildSidePath, destination, imageSHA256 string) error {
	data, err := os.ReadFile(buildSidePath)
	if err != nil {
		return fmt.Errorf("reading staged build-side provenance: %w", err)
	}
	var provenance manifest.ProvenanceManifest
	if err := json.Unmarshal(data, &provenance); err != nil {
		return fmt.Errorf("decoding staged build-side provenance: %w", err)
	}
	finalized, err := provenance.WithFinalImageSHA256(imageSHA256)
	if err != nil {
		return err
	}
	if err := manifest.WriteProvenanceManifest(destination, finalized); err != nil {
		return err
	}
	return nil
}
