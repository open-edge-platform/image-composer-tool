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
	Result     *debutils.SourceRepositoryResult
	Status     string
	SigningKey []byte
	Repository *ospackage.SourceRepositoryContext
}

func EnrichDebPackages(repos []config.PackageRepository, packages []ospackage.PackageInfo) {
	EnrichDebPackagesWithLoader(repos, packages, LoadSourceRepository)
}

func EnrichDebPackagesWithLoader(repos []config.PackageRepository, packages []ospackage.PackageInfo,
	load func(config.SourceProvenanceConfig) SourceLookup,
) {
	lookups := make(map[ospackage.BinaryRepository]SourceLookup)
	for index := range packages {
		pkg := &packages[index]
		if pkg.BinaryRepository.Suite == "" || pkg.SourceName == "" || pkg.SourceVersion == "" {
			pkg.SourceMappingStatus = manifest.ProvenanceStatusOriginUnknown
			continue
		}
		effective, repo, status := selectSourceRepository(repos, pkg.BinaryRepository)
		if status != "" {
			pkg.SourceMappingStatus = status
			continue
		}
		lookup, found := lookups[pkg.BinaryRepository]
		if !found {
			lookup = load(effective)
		}
		if lookup.Result != nil && lookup.Repository == nil {
			lookup.Repository = sourceRepositoryContext(effective, sourceTargetKeyring(effective, repo), lookup)
		}
		lookups[pkg.BinaryRepository] = lookup
		AttachSourceEvidence(pkg, effective, lookup)
	}
}

func SelectedSourceRepository(repos []config.PackageRepository, selected ospackage.BinaryRepository) (config.SourceProvenanceConfig, string) {
	effective, _, status := selectSourceRepository(repos, selected)
	return effective, status
}

func selectSourceRepository(repos []config.PackageRepository, selected ospackage.BinaryRepository) (config.SourceProvenanceConfig, config.PackageRepository, string) {
	var effective config.SourceProvenanceConfig
	var selectedRepo config.PackageRepository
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
			return config.SourceProvenanceConfig{}, config.PackageRepository{}, manifest.ProvenanceStatusContradictory
		}
		matched = true
		selectedRepo = repo
		effective = repo.EffectiveSourceRepository()
	}
	if !effective.Enabled {
		return effective, selectedRepo, manifest.ProvenanceStatusDisabled
	}
	components := strings.Fields(effective.Component)
	switch {
	case len(components) == 1:
		effective.Component = components[0]
	case len(components) == 0 || slices.Contains(components, selected.Component):
		effective.Component = selected.Component
	default:
		return effective, selectedRepo, manifest.ProvenanceStatusContradictory
	}
	return effective, selectedRepo, ""
}

func sourceTargetKeyring(effective config.SourceProvenanceConfig, repo config.PackageRepository) string {
	sourceKey := effective.PKey
	if sourceKey == "" && len(effective.PKeys) > 0 {
		sourceKey = effective.PKeys[0]
	}
	repositoryKeys := append([]string(nil), repo.PKeys...)
	if repo.PKey != "" {
		repositoryKeys = append([]string{repo.PKey}, repositoryKeys...)
	}
	if !slices.Contains(repositoryKeys, sourceKey) {
		return ""
	}
	if repo.KeyFile != "" {
		return repo.KeyFile
	}
	if repo.PKey != sourceKey {
		return ""
	}
	if targetAptKeyringPath(repo.PKey) {
		return filepath.Clean(repo.PKey)
	}
	return config.RepositoryKeyringPath(repo)
}

func targetAptKeyringPath(path string) bool {
	cleaned := filepath.Clean(path)
	return cleaned == path && (strings.HasPrefix(path, "/usr/share/keyrings/") ||
		strings.HasPrefix(path, "/etc/apt/keyrings/") || strings.HasPrefix(path, "/etc/apt/trusted.gpg.d/"))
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
		return SourceLookup{Result: result, SigningKey: key}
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
	repository := lookup.Repository
	if repository == nil {
		repository = sourceRepositoryContext(effective, "", lookup)
	}
	evidence := &ospackage.SourceEvidence{
		RepositoryID: repository.RepositoryID, ReleaseDigest: fmt.Sprintf("%x", sha256.Sum256(result.Release)),
		IndexDigest: result.IndexMetadata.SHA256, SigningKeyFingerprint: result.SigningKeyFingerprint, Offline: result.Offline,
		Repository: repository,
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

func sourceRepositoryContext(effective config.SourceProvenanceConfig, targetKeyring string,
	lookup SourceLookup,
) *ospackage.SourceRepositoryContext {
	releaseDigest := fmt.Sprintf("%x", sha256.Sum256(lookup.Result.Release))
	identity := strings.Join([]string{
		effective.URL, effective.Codename, effective.Component, releaseDigest, lookup.Result.IndexMetadata.SHA256,
	}, "\x00")
	return &ospackage.SourceRepositoryContext{
		RepositoryID: fmt.Sprintf("deb-source-%x", sha256.Sum256([]byte(identity))),
		URL:          effective.URL, Suite: effective.Codename, Component: effective.Component,
		SigningKey: lookup.SigningKey, SigningKeyFingerprint: lookup.Result.SigningKeyFingerprint,
		TargetKeyring: targetKeyring,
	}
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
