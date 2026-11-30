package sourceprovenance

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/config/manifest"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

type SourceLookup struct {
	Result *debutils.SourceRepositoryResult
	Status string
}

func EnrichDebPackages(repos []config.PackageRepository, bindings []config.SourceProvenanceRepositoryBinding, packages []ospackage.PackageInfo) {
	EnrichDebPackagesWithLoader(repos, bindings, packages, LoadSourceRepository)
}

func EnrichDebPackagesWithLoader(repos []config.PackageRepository, bindings []config.SourceProvenanceRepositoryBinding,
	packages []ospackage.PackageInfo, load func(config.SourceProvenanceConfig) SourceLookup,
) {
	lookups := make(map[ospackage.BinaryRepository]SourceLookup)
	for index := range packages {
		pkg := &packages[index]
		if pkg.BinaryRepository.Suite == "" || pkg.SourceName == "" || pkg.SourceVersion == "" {
			pkg.SourceMappingStatus = manifest.ProvenanceStatusOriginUnknown
			continue
		}
		effective, status := SelectedSourceRepository(repos, bindings, pkg.BinaryRepository)
		if status != "" {
			pkg.SourceMappingStatus = status
			continue
		}
		lookup, found := lookups[pkg.BinaryRepository]
		if !found {
			lookup = load(effective)
			lookups[pkg.BinaryRepository] = lookup
		}
		AttachSourceEvidence(pkg, effective, lookup)
	}
}

func SelectedSourceRepository(repos []config.PackageRepository, bindings []config.SourceProvenanceRepositoryBinding,
	selected ospackage.BinaryRepository,
) (config.SourceProvenanceConfig, string) {
	var effective config.SourceProvenanceConfig
	matched := false
	for _, repo := range repos {
		id := repo.ID
		if id == "" {
			id = "user-" + repo.Codename
		}
		if id != selected.ID || strings.TrimSpace(repo.URL) != selected.URL || repo.Codename != selected.Suite {
			continue
		}
		components := strings.Fields(repo.Component)
		if len(components) == 0 {
			components = []string{"main"}
		}
		if !slices.Contains(components, selected.Component) {
			continue
		}
		if matched {
			return config.SourceProvenanceConfig{}, manifest.ProvenanceStatusContradictory
		}
		matched = true
		effective = repo.EffectiveSourceRepository()
	}
	for _, binding := range bindings {
		if binding.BinaryRepositoryID != selected.ID {
			continue
		}
		if matched {
			return config.SourceProvenanceConfig{}, manifest.ProvenanceStatusContradictory
		}
		matched = true
		effective = binding.SourceProvenance
	}
	if !effective.Enabled {
		return effective, manifest.ProvenanceStatusDisabled
	}
	components := strings.Fields(effective.Component)
	switch {
	case len(components) == 1:
		effective.Component = components[0]
	case len(components) == 0 || slices.Contains(components, selected.Component):
		effective.Component = selected.Component
	default:
		return effective, manifest.ProvenanceStatusContradictory
	}
	return effective, ""
}

func LoadSourceRepository(effective config.SourceProvenanceConfig) SourceLookup {
	keyReference := effective.PKey
	if keyReference == "" && len(effective.PKeys) > 0 {
		keyReference = effective.PKeys[0]
	}
	ctx := runctx.Context()
	key, err := readSourceSigningKey(ctx, keyReference)
	if err != nil {
		return SourceLookup{Status: manifest.ProvenanceStatusVerificationFailed}
	}
	result, err := debutils.ReadSourceRepository(ctx, debutils.SourceRepositoryOptions{
		BaseURL: effective.URL, Suite: effective.Codename, Component: effective.Component, Key: key,
		CacheDir: filepath.Join(config.TempDir(), "source-provenance"),
	})
	switch {
	case errors.Is(err, debutils.ErrSourceVerification):
		return SourceLookup{Status: manifest.ProvenanceStatusVerificationFailed}
	case errors.Is(err, debutils.ErrSourceIndexMissing), errors.Is(err, debutils.ErrSourceNotFound):
		return SourceLookup{Status: manifest.ProvenanceStatusSourceIndexMissing}
	case errors.Is(err, debutils.ErrSourceNetwork), errors.Is(err, debutils.ErrSourceHTTPStatus):
		return SourceLookup{Status: manifest.ProvenanceStatusNetworkError}
	case err != nil:
		return SourceLookup{Status: manifest.ProvenanceStatusUnavailable}
	case result.Expired:
		return SourceLookup{Status: manifest.ProvenanceStatusSourceIndexExpired}
	default:
		return SourceLookup{Result: result}
	}
}

func AttachSourceEvidence(pkg *ospackage.PackageInfo, effective config.SourceProvenanceConfig, lookup SourceLookup) {
	if lookup.Result == nil {
		pkg.SourceMappingStatus = lookup.Status
		return
	}
	result := lookup.Result
	source, err := result.FindPackage(pkg.SourceName, pkg.SourceVersion)
	if err != nil {
		pkg.SourceMappingStatus = manifest.ProvenanceStatusContradictory
		if errors.Is(err, debutils.ErrSourceVersionMissing) {
			pkg.SourceMappingStatus = manifest.ProvenanceStatusSourceVersionMissing
		}
		return
	}
	releaseDigest := fmt.Sprintf("%x", sha256.Sum256(result.Release))
	identity := strings.Join([]string{effective.URL, effective.Codename, effective.Component, releaseDigest, result.IndexMetadata.SHA256}, "\x00")
	evidence := &ospackage.SourceEvidence{
		RepositoryID: fmt.Sprintf("deb-source-%x", sha256.Sum256([]byte(identity))), ReleaseDigest: releaseDigest,
		IndexDigest: result.IndexMetadata.SHA256, SigningKeyFingerprint: result.SigningKeyFingerprint, Offline: result.Offline,
	}
	for _, artifact := range source.Artifacts {
		evidence.Artifacts = append(evidence.Artifacts, ospackage.SourceArtifact{
			Filename: artifact.Filename, URL: artifact.URL, Size: artifact.Size, SHA256: artifact.SHA256,
		})
	}
	pkg.SourceRepository = evidence.RepositoryID
	pkg.SourceMappingStatus = manifest.ProvenanceStatusResolved
	pkg.SourceEvidence = evidence
}

func readSourceSigningKey(ctx context.Context, keyReference string) ([]byte, error) {
	if strings.TrimSpace(keyReference) == "" {
		return nil, fmt.Errorf("missing source signing key")
	}
	if strings.HasPrefix(keyReference, "/") {
		data, err := os.ReadFile(filepath.Clean(keyReference))
		if err != nil {
			return nil, fmt.Errorf("reading source signing key: %w", err)
		}
		return data, nil
	}
	parsed, err := url.Parse(keyReference)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid source signing key URL")
	}
	client := network.NewSecureHTTPClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("creating source signing key request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetching source signing key: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("source signing key HTTP status %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("reading source signing key: %w", err)
	}
	if len(data) > 16<<20 {
		return nil, fmt.Errorf("source signing key exceeds size limit")
	}
	return data, nil
}
