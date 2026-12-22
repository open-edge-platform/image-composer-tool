package debutils

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/dotfilter"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/pkgfetcher"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/pkgsorter"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/file"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
)

// Repository represents a Debian repository
type Repository struct {
	ID            string
	Codename      string
	URL           string
	Path          string
	PKey          string
	Component     string
	Priority      int
	AllowPackages []string
}

// repoConfig hold repo related info
type RepoConfig struct {
	Section       string // raw section header
	Name          string // human-readable name from name=
	PkgList       string
	PkgPrefix     string
	GPGCheck      bool
	RepoGPGCheck  bool
	Enabled       bool
	PbGPGKey      string
	ReleaseFile   string
	ReleaseSign   string
	BuildPath     string   // path to store builds, relative to the root of the repo
	Arch          string   // architecture, e.g., amd64, all
	Priority      int      // repository priority (higher numbers = higher priority)
	AllowPackages []string // optional package filter for this repository
}

type pkgChecksum struct {
	Name     string
	Checksum string
}

var (
	RepoCfg           RepoConfig
	RepoCfgs          []RepoConfig // Support for multiple repositories
	UserRepoCfgs      []RepoConfig // Populated from UserRepo packageRepositories
	LocalUserRepoCfgs []RepoConfig // Populated from path/packages-backed local packageRepositories
	PkgChecksum       []pkgChecksum
	GzHref            string
	Architecture      string
	UserRepo          []config.PackageRepository
	ReportPath        = "builds"
	KernelVersion     string
	KernelPackages    = make(map[string]struct{})

	// selectedKernelPackages records the concrete kernel packages MatchRequested
	// resolved for the current build (respecting the configured kernel version and
	// the latest-match selection). The deb install step uses this instead of the
	// cache-derived BOM, which can contain kernels from other builds.
	selectedKernelPackages []ospackage.PackageInfo

	urlExistenceCacheMu     sync.Mutex
	urlExistenceCache       map[string]bool
	urlExistenceCacheLoaded bool

	packageListURLCacheMu     sync.Mutex
	packageListURLCache       map[string]string
	packageListURLCacheLoaded bool

	isDebPackageCacheOutdatedFunc = isDebPackageCacheOutdated
	clearDebPackageCacheFunc      = clearDebPackageCache
)

const urlExistenceCacheFileName = "url_exists_cache.json"
const packageListURLCacheFileName = "package_list_url_cache.json"

func urlExistenceCacheFilePath() string {
	return filepath.Join(config.TempDir(), "builds", urlExistenceCacheFileName)
}

func packageListURLCacheFilePath() string {
	return filepath.Join(config.TempDir(), "builds", packageListURLCacheFileName)
}

func packageListURLCacheKey(baseURL, codename, arch, component string) string {
	return strings.Join([]string{
		strings.TrimSpace(baseURL),
		strings.TrimSpace(codename),
		strings.TrimSpace(arch),
		strings.TrimSpace(component),
	}, "|")
}

func loadURLExistenceCacheLocked() {
	if urlExistenceCacheLoaded {
		return
	}
	urlExistenceCacheLoaded = true
	urlExistenceCache = make(map[string]bool)

	cacheFile := urlExistenceCacheFilePath()
	data, err := os.ReadFile(cacheFile)
	if err != nil {
		return
	}

	if err := json.Unmarshal(data, &urlExistenceCache); err != nil {
		urlExistenceCache = make(map[string]bool)
	}
}

func getURLExistenceFromCache(url string) (bool, bool) {
	if system.IsLiveInstallerExecution() {
		return false, false
	}

	urlExistenceCacheMu.Lock()
	defer urlExistenceCacheMu.Unlock()

	loadURLExistenceCacheLocked()
	val, ok := urlExistenceCache[url]
	return val, ok
}

func saveURLExistenceToCache(url string, exists bool) {
	if system.IsLiveInstallerExecution() {
		return
	}

	log := logger.Logger()

	urlExistenceCacheMu.Lock()
	defer urlExistenceCacheMu.Unlock()

	loadURLExistenceCacheLocked()
	urlExistenceCache[url] = exists

	cacheFile := urlExistenceCacheFilePath()
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0755); err != nil {
		log.Warnf("failed to create URL existence cache directory: %v", err)
		return
	}

	data, err := json.Marshal(urlExistenceCache)
	if err != nil {
		log.Warnf("failed to marshal URL existence cache: %v", err)
		return
	}

	if err := os.WriteFile(cacheFile, data, 0644); err != nil {
		log.Warnf("failed to persist URL existence cache: %v", err)
	}
}

func loadPackageListURLCacheLocked() {
	if packageListURLCacheLoaded {
		return
	}
	packageListURLCacheLoaded = true
	packageListURLCache = make(map[string]string)

	cacheFile := packageListURLCacheFilePath()
	data, err := os.ReadFile(cacheFile)
	if err != nil {
		return
	}

	if err := json.Unmarshal(data, &packageListURLCache); err != nil {
		packageListURLCache = make(map[string]string)
	}
}

func getPackageListURLFromCache(baseURL, codename, arch, component string) (string, bool) {
	if system.IsLiveInstallerExecution() {
		return "", false
	}

	packageListURLCacheMu.Lock()
	defer packageListURLCacheMu.Unlock()

	loadPackageListURLCacheLocked()
	url, ok := packageListURLCache[packageListURLCacheKey(baseURL, codename, arch, component)]
	if !ok || strings.TrimSpace(url) == "" {
		return "", false
	}
	return url, true
}

func savePackageListURLToCache(baseURL, codename, arch, component, packageListURL string) {
	if system.IsLiveInstallerExecution() {
		return
	}

	log := logger.Logger()

	packageListURLCacheMu.Lock()
	defer packageListURLCacheMu.Unlock()

	loadPackageListURLCacheLocked()
	key := packageListURLCacheKey(baseURL, codename, arch, component)
	packageListURLCache[key] = packageListURL

	cacheFile := packageListURLCacheFilePath()
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0755); err != nil {
		log.Warnf("failed to create package-list URL cache directory: %v", err)
		return
	}

	data, err := json.Marshal(packageListURLCache)
	if err != nil {
		log.Warnf("failed to marshal package-list URL cache: %v", err)
		return
	}

	if err := os.WriteFile(cacheFile, data, 0644); err != nil {
		log.Warnf("failed to persist package-list URL cache: %v", err)
	}
}

func parseDebFileName(fileName string) (string, string) {
	base := strings.TrimSuffix(fileName, ".deb")
	parts := strings.Split(base, "_")
	if len(parts) >= 2 {
		return parts[0], decodeDebEpoch(parts[1])
	}
	return base, ""
}

// decodeDebEpoch reverses dpkg's filename encoding of the epoch separator, where
// the ':' in an epoch-qualified version (e.g. "1:1.3.dfsg-3.1") is written as
// "%3a" in the .deb filename. Decoding it keeps a filename-derived versionInfo
// formatted like the epoch-qualified versions sourced from the repo index, so
// SBOM version formatting is consistent regardless of the metadata source. Only
// the epoch delimiter is decoded — no general URL-unescape — so legitimate
// filename characters are left untouched.
func decodeDebEpoch(version string) string {
	if !strings.Contains(version, "%3") {
		return version
	}
	version = strings.ReplaceAll(version, "%3a", ":")
	return strings.ReplaceAll(version, "%3A", ":")
}

func stripDebEpoch(version string) string {
	version = strings.TrimSpace(version)
	if idx := strings.Index(version, ":"); idx > 0 {
		return version[idx+1:]
	}
	return version
}

func requirementCandidates(required string) []string {
	required = strings.TrimSpace(required)
	if required == "" {
		return nil
	}

	seen := make(map[string]struct{})
	candidates := make([]string, 0, 4)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		candidates = append(candidates, s)
	}

	add(required)
	add(CleanDependencyName(required))

	if idx := strings.Index(required, "_"); idx > 0 {
		pkgName := strings.TrimSpace(required[:idx])
		version := strings.TrimSpace(required[idx+1:])
		add(pkgName)
		if version != "" {
			add(pkgName + "_" + stripDebEpoch(version))
		}
	}

	return candidates
}

func debMetadataBuildPaths() []string {
	buildPaths := make([]string, 0, 1+len(RepoCfgs)+len(UserRepoCfgs)+len(LocalUserRepoCfgs))
	seen := make(map[string]struct{})
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		buildPaths = append(buildPaths, path)
	}

	add(RepoCfg.BuildPath)
	for _, rc := range RepoCfgs {
		add(rc.BuildPath)
	}
	for _, rc := range UserRepoCfgs {
		add(rc.BuildPath)
	}
	for _, rc := range LocalUserRepoCfgs {
		add(rc.BuildPath)
	}

	return buildPaths
}

func loadDebPackageInfosFromMetadataCache() []ospackage.PackageInfo {
	if system.IsLiveInstallerExecution() {
		return nil
	}

	var infos []ospackage.PackageInfo
	for _, dir := range debMetadataBuildPaths() {
		cacheFile := filepath.Join(dir, "packages.parsed.json")
		cached, err := loadParsedPackageCache(cacheFile)
		if err != nil || cached == nil || len(cached.Packages) == 0 {
			continue
		}
		infos = append(infos, cached.Packages...)
	}

	return infos
}

// isDebPackageCacheOutdated reports whether any of the required .deb files is
// absent from cacheDir. requiredFiles are the exact .deb file names the current
// resolve selected (name, version and arch included), so a cached file for an
// older version of the same package does not satisfy the requirement. It
// returns the missing file names and the required files that are cached, in the
// order given; unrelated .deb files in cacheDir are not reported.
func isDebPackageCacheOutdated(requiredFiles []string, cacheDir string) (bool, []string, []string, error) {
	pattern := filepath.Join(cacheDir, "*.deb")
	cachedPaths, err := filepath.Glob(pattern)
	if err != nil {
		return false, nil, nil, fmt.Errorf("glob %q: %w", pattern, err)
	}

	cachedFileSet := make(map[string]struct{}, len(cachedPaths))
	for _, p := range cachedPaths {
		cachedFileSet[filepath.Base(p)] = struct{}{}
	}

	seen := make(map[string]struct{}, len(requiredFiles))
	var missing, present []string
	for _, req := range requiredFiles {
		req = strings.TrimSpace(req)
		if req == "" {
			continue
		}
		if _, dup := seen[req]; dup {
			continue
		}
		seen[req] = struct{}{}
		if _, ok := cachedFileSet[req]; ok {
			present = append(present, req)
		} else {
			missing = append(missing, req)
		}
	}

	return len(missing) > 0, missing, present, nil
}

// clearDebMetadataCache removes packages.parsed.json from every configured repo
// build-path so that metadata is re-fetched on the next run.
func clearDebMetadataCache() {
	log := logger.Logger()

	if err := initializeUserRepoCfgs(); err != nil {
		log.Warnf("failed to initialize user repo configs during DEB metadata cache clear: %v", err)
	}

	for _, dir := range debMetadataBuildPaths() {
		cacheFile := filepath.Join(dir, "packages.parsed.json")
		if err := os.Remove(cacheFile); err != nil && !os.IsNotExist(err) {
			log.Warnf("failed to remove DEB metadata cache %s: %v", cacheFile, err)
			continue
		}
		log.Infof("removed DEB metadata cache: %s", cacheFile)
	}
}

// clearDebPackageCache removes all .deb files from cacheDir, including those in
// nested subdirectories (e.g. the chrootenv/ and initrd/ package caches), and
// invalidates the per-repo metadata cache (packages.parsed.json) so that a full
// re-download including fresh repository metadata is performed on the next run.
//
// Subdirectories must be cleared too: the image build's local-repo step can
// index package files under cacheDir recursively, so stale .deb files left in
// subdirectories could shadow the correct package version.
func clearDebPackageCache(cacheDir string) error {
	log := logger.Logger()
	removedCount := 0

	if _, err := os.Stat(cacheDir); os.IsNotExist(err) {
		log.Debugf("cache directory %s does not exist; skipping cleanup", cacheDir)
		clearDebMetadataCache()
		return nil
	} else if err != nil {
		return fmt.Errorf("stat cache directory %q: %w", cacheDir, err)
	}

	err := filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(d.Name()) != ".deb" {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("removing cached file %s: %w", path, err)
		}
		removedCount++
		log.Debugf("removed stale cached file: %s", filepath.Base(path))
		return nil
	})
	if err != nil {
		return fmt.Errorf("walking cache directory %q: %w", cacheDir, err)
	}

	log.Infof("cleared %d stale DEB files from cache directory %s", removedCount, cacheDir)
	clearDebMetadataCache()
	return nil
}

// debMetadataInfosByCachedFile indexes the parsed repo metadata by the .deb base
// filename it downloads to (filepath.Base of the metadata URL). It lets a warm
// cache hit recover the full metadata (canonical repo URL, Maintainer/Origin,
// checksums, description, epoch-qualified version) for a cached artifact instead
// of the bare name/version parseable from the filename alone. It mirrors the
// filename matching isDebPackageCacheOutdated does, so the two stay in step.
func debMetadataInfosByCachedFile() map[string]ospackage.PackageInfo {
	metadataInfos := loadDebPackageInfosFromMetadataCache()
	byFile := make(map[string]ospackage.PackageInfo, len(metadataInfos))
	for _, pkg := range metadataInfos {
		if pkg.Name == "" || pkg.URL == "" {
			continue
		}
		byFile[debFileName(pkg.URL)] = pkg
	}
	return byFile
}

func buildDebPackageInfosFromCache(cacheDir string, cachedFiles []string) []ospackage.PackageInfo {
	// Prefer the parsed repo metadata for each cached artifact so warm-cache
	// SBOM entries carry the same supplier/checksum/description/canonical-URL
	// completeness as a fresh resolve; without it the cache-hit path emits
	// degraded records with a local-path downloadLocation.
	metadataByFile := debMetadataInfosByCachedFile()

	infos := make([]ospackage.PackageInfo, 0, len(cachedFiles))
	for _, file := range cachedFiles {
		if meta, ok := metadataByFile[file]; ok {
			infos = append(infos, meta)
			continue
		}
		// Fallback when no parsed metadata is available: recover the name and
		// version from the .deb filename (name_version_arch.deb). Dropping the
		// version here leaves the SBOM (and any name|version|url comparison built
		// on it) unable to tell an upgraded package from a removed-and-re-added one.
		name, version := parseDebFileName(file)
		infos = append(infos, ospackage.PackageInfo{
			Name:    name,
			Version: version,
			Type:    "deb",
			URL:     filepath.Join(cacheDir, file),
		})
	}
	return infos
}

// selectLatestKernel picks the highest-version package from a kernel wildcard
// expansion and warns which kernels matched and which one was installed, so the
// user can pin an exact kernel if they wanted a different one.
func selectLatestKernel(want string, pkgs []ospackage.PackageInfo) ospackage.PackageInfo {
	sorted := make([]ospackage.PackageInfo, len(pkgs))
	copy(sorted, pkgs)
	sort.Slice(sorted, func(i, j int) bool {
		if c := compareVersions(sorted[i].Version, sorted[j].Version); c != 0 {
			return c > 0
		}
		return sorted[i].Name < sorted[j].Name
	})
	latest := sorted[0]

	names := make([]string, 0, len(sorted))
	for _, pkg := range sorted {
		names = append(names, fmt.Sprintf("  - %s (%s)", pkg.Name, pkg.Version))
	}
	logger.Logger().Warnf(
		"kernel wildcard %q matched %d kernel packages:\n%s\n"+
			"installing the latest, %s (%s); pin an exact kernel in the template's "+
			"systemConfig.kernel.packages to install a different one",
		want, len(sorted), strings.Join(names, "\n"), latest.Name, latest.Version)
	return latest
}

// SelectedKernelPackages returns the concrete kernel packages MatchRequested
// resolved for the current build. The deb install step uses this to expand a
// kernel glob to the exact selected package instead of scanning the
// cache-derived BOM.
func SelectedKernelPackages() []ospackage.PackageInfo {
	return append([]ospackage.PackageInfo(nil), selectedKernelPackages...)
}

// ConfigureKernelSelection sets the kernel package requests and version used
// during top-level package matching.
func ConfigureKernelSelection(kernelPackages []string, kernelVersion string) {
	KernelVersion = kernelVersion
	KernelPackages = make(map[string]struct{}, len(kernelPackages))
	for _, pkg := range kernelPackages {
		pkg = strings.TrimSpace(pkg)
		if pkg == "" {
			continue
		}
		KernelPackages[pkg] = struct{}{}
	}
}

// Packages returns the list of base packages
func Packages() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()
	log.Infof("fetching packages from %s", RepoCfg.PkgList)

	packages, err := ParseRepositoryMetadata(RepoCfg.PkgPrefix, GzHref, RepoCfg.ReleaseFile, RepoCfg.ReleaseSign, RepoCfg.PbGPGKey, RepoCfg.BuildPath, RepoCfg.Arch, RepoCfg.AllowPackages)
	if err != nil {
		return nil, fmt.Errorf("parsing default repo failed: %w", err)
	}

	log.Infof("found %d packages in deb repo", len(packages))
	return packages, nil
}

// PackagesFromMultipleRepos returns packages from all configured repositories
func PackagesFromMultipleRepos() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	if len(RepoCfgs) == 0 {
		log.Warnf("No multiple repositories configured, falling back to single repository")
		return Packages()
	}

	var allPackages []ospackage.PackageInfo
	var failedRepos []string

	for i, repoCfg := range RepoCfgs {
		log.Infof("fetching packages from repository %d: %s (%s)", i+1, repoCfg.Name, repoCfg.PkgList)

		packages, err := ParseRepositoryMetadata(repoCfg.PkgPrefix, repoCfg.PkgList, repoCfg.ReleaseFile, repoCfg.ReleaseSign, repoCfg.PbGPGKey, repoCfg.BuildPath, repoCfg.Arch, repoCfg.AllowPackages)
		if err != nil {
			log.Warnf("Failed to parse repository %s: %v", repoCfg.Name, err)
			failedRepos = append(failedRepos, repoCfg.Name)
			continue // Skip this repository but continue with others
		}

		log.Infof("found %d packages in repository %s", len(packages), repoCfg.Name)
		allPackages = append(allPackages, packages...)
	}

	// If all repositories failed, return an error
	if len(failedRepos) == len(RepoCfgs) {
		return nil, fmt.Errorf("all %d repositories failed to parse", len(RepoCfgs))
	}

	log.Infof("found total of %d packages from %d repositories", len(allPackages), len(RepoCfgs))
	return allPackages, nil
}

func repoMetadataBuildPath(id, baseURL, codename, arch, component, packageListURL string) string {
	identity := strings.Join([]string{baseURL, codename, arch, component, packageListURL}, "\x00")
	digest := sha256.Sum256([]byte(identity))
	return filepath.Join(config.TempDir(), "builds", fmt.Sprintf("%s_%s_%x_%s", id, arch, digest[:6], component))
}

// resolveReleaseURLs decides between the classic split Release/Release.gpg
// pair and a combined InRelease file, the way GetPackagesNames (zip.go)
// probes for Packages.gz/.xz/Packages: some aptly-published repositories
// only serve InRelease (Release content with the signature embedded) and
// never publish a separate detached Release.gpg.
//
// Deliberately probes fresh (probeExistenceWithOfflineFallback, not
// checkFileExists) rather than trusting the persistent URL-existence cache
// as a short-circuit: unlike a specific Packages.gz's presence, which format
// a repository publishes is a repository-wide choice that can change over
// the repository's lifetime (e.g. migrating to InRelease-only), so treating
// a stale cached verdict as authoritative could permanently hide that
// change. The cache is still consulted, but only as a fallback for when a
// probe gets no response at all (offline), so an offline rebuild of a
// previously InRelease-only repo doesn't misdetect "no network" as "not
// found" and fall back to the now-absent classic files.
//
// A single probe's error (e.g. a transient 5xx with no cached verdict) does
// not abort resolution early: the other format may still be reachable, so
// every remaining probe is still attempted, and an error is only returned
// once none of them yielded a usable or cached verdict.
//
// A releaseSignURL of inReleaseSentinel signals ParseRepositoryMetadata to
// treat releaseFileURL as a combined InRelease file rather than a
// detached-signature pair.
func resolveReleaseURLs(baseURL, codename, releaseNm string) (releaseFileURL, releaseSignURL string, err error) {
	classicRelease := fmt.Sprintf("%s/dists/%s/%s", baseURL, codename, releaseNm)
	classicSign := classicRelease + ".gpg"

	// Placeholder/unset URLs aren't reachable; leave the classic URLs as-is
	// so the existing "fail connecting to repository" error path fires later.
	if baseURL == "<URL>" || baseURL == "" {
		return classicRelease, classicSign, nil
	}

	// A probe error here (e.g. a transient 5xx on just this one URL, with no
	// cached verdict to fall back on) must not abort the whole resolution:
	// the OTHER format may still be healthy (e.g. Release.gpg 500s while
	// InRelease answers 200). Keep trying every remaining probe and only
	// fail once none of them produced a usable or cached verdict.
	var probeErrs []error

	signExists, err := probeExistenceWithOfflineFallback(classicSign)
	if err != nil {
		probeErrs = append(probeErrs, fmt.Errorf("error checking file existence at %s: %w", classicSign, err))
	} else if signExists {
		// A cached/orphaned Release.gpg with no Release behind it is not a
		// usable classic pair (e.g. the repo migrated to InRelease-only and
		// only the signature happens to still resolve) — require both
		// members before committing to the classic split format, so this
		// case correctly falls through to the InRelease probe below instead.
		releaseExists, err := probeExistenceWithOfflineFallback(classicRelease)
		if err != nil {
			probeErrs = append(probeErrs, fmt.Errorf("error checking file existence at %s: %w", classicRelease, err))
		} else if releaseExists {
			return classicRelease, classicSign, nil
		}
	}

	inRelease := fmt.Sprintf("%s/dists/%s/InRelease", baseURL, codename)
	inReleaseExists, err := probeExistenceWithOfflineFallback(inRelease)
	if err != nil {
		probeErrs = append(probeErrs, fmt.Errorf("error checking file existence at %s: %w", inRelease, err))
	} else if inReleaseExists {
		return inRelease, inReleaseSentinel, nil
	}

	if len(probeErrs) > 0 {
		// Don't abort here: a fresh/offline probe can fail for reasons
		// probeURL doesn't recognize as "no response" (e.g. "network is
		// unreachable" isn't in its offline-error allowlist, so it surfaces
		// as a real error with no cached verdict to fall back on instead of
		// status 0) even when a valid classic Release/package index cache
		// already exists on disk from before this format-detection code
		// existed. Log and fall through to the classic URLs so
		// ParseRepositoryMetadata's own offline cache fallback still gets a
		// chance; a genuinely broken/typo'd repo surfaces its error there
		// (or at actual fetch time) instead.
		logger.Logger().Warnf("could not confirm repo format for %s/dists/%s via probing: %v; falling back to classic Release/Release.gpg URLs", baseURL, codename, errors.Join(probeErrs...))
	}

	// Neither found; keep the classic URLs so a genuinely broken/typo'd
	// repo still surfaces today's error instead of being misclassified.
	return classicRelease, classicSign, nil
}

// probeExistenceWithOfflineFallback probes url fresh so a format migration is
// picked up whenever there's real connectivity (any 2xx/4xx response always
// overrides and refreshes the cached verdict), but falls back to the last
// cached verdict when the probe can't produce an authoritative answer: no
// response at all (status 0, e.g. offline), or a server error (5xx, which
// probeURLExistence reports as a non-nil err) — a transient outage should not
// misreport "not found" or abort a build that a cached verdict could still
// serve.
func probeExistenceWithOfflineFallback(url string) (bool, error) {
	found, status, err := probeURLExistence(url)
	if status == 0 || err != nil {
		if cached, ok := getURLExistenceFromCache(url); ok {
			return cached, nil
		}
		return false, err
	}
	saveURLExistenceToCache(url, found)
	return found, nil
}

// BuildRepoConfigs converts Repository entries to RepoConfig format
func BuildRepoConfigs(userRepoList []Repository, arch string) ([]RepoConfig, error) {
	log := logger.Logger()
	var userRepo []RepoConfig
	for _, repoItem := range userRepoList {
		connectSuccess := false
		id := repoItem.ID
		codename := repoItem.Codename
		baseURL := repoItem.URL
		pkey := repoItem.PKey
		archs := arch + ",all"
		releaseNm := "Release"
		component := repoItem.Component
		if strings.TrimSpace(component) == "" {
			component = "main"
		}
		releaseFileURL, releaseSignURL, err := resolveReleaseURLs(baseURL, codename, releaseNm)
		if err != nil {
			return nil, fmt.Errorf("resolving release files: %w, baseURL %s codename %s", err, baseURL, codename)
		}
		for _, componentName := range slice.SplitBySpace(component) {
			for _, localArch := range strings.Split(archs, ",") {
				package_list_url, err := GetPackagesNames(baseURL, codename, localArch, componentName)
				if err != nil {
					return nil, fmt.Errorf("getting package metadata name: %w, baseURL %s codename %s localArch %s componentName %s\n", err, baseURL, codename, localArch, componentName)
				}
				if package_list_url == "" {
					log.Debugf("no package metadata found: baseURL %s codename %s localArch %s componentName %s", baseURL, codename, localArch, componentName)
					continue // No valid package list found for this arch/component
				}
				log.Debugf("found package metadata: baseURL %s codename %s localArch %s componentName %s", baseURL, codename, localArch, componentName)
				repo := RepoConfig{
					PkgList:       package_list_url,
					ReleaseFile:   releaseFileURL,
					ReleaseSign:   releaseSignURL,
					PkgPrefix:     baseURL,
					Name:          id,
					GPGCheck:      true,
					RepoGPGCheck:  true,
					Enabled:       true,
					PbGPGKey:      pkey,
					BuildPath:     repoMetadataBuildPath(id, baseURL, codename, localArch, componentName, package_list_url),
					Arch:          localArch,
					Priority:      repoItem.Priority,
					AllowPackages: repoItem.AllowPackages,
				}
				userRepo = append(userRepo, repo)
				connectSuccess = true
			}
		}

		if !connectSuccess {
			return nil, fmt.Errorf("fail connecting to repository %s", baseURL)
		}
	}

	return userRepo, nil
}

// copyRepoForDownloads copies the .deb files of the repository directory into a new
// temporary directory and returns its path.
func copyRepoForDownloads(repoPath string) (string, error) {
	tmpPath, err := os.MkdirTemp(config.TempDir(), "ict-localrepo-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary directory for local repository: %w", err)
	}
	if err := importDebsFromDir(repoPath, tmpPath); err != nil {
		os.RemoveAll(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func LocalUserPackages() ([]ospackage.PackageInfo, func(), error) {
	log := logger.Logger()
	log.Infof("fetching packages from local user package list")
	LocalUserRepoCfgs = nil

	var allLocalPackages []ospackage.PackageInfo
	var localRepoCfgs []RepoConfig
	var cleanups []func()
	combinedCleanup := func() {
		for _, fn := range cleanups {
			fn()
		}
	}

	for i, repo := range UserRepo {
		repoPath := repo.Path
		if repoPath == "<PATH>" || repoPath == "" {
			if len(repo.Packages) == 0 && len(repo.Downloads) == 0 {
				continue
			}
			// auto-create a temp dir when path is not specified but packages are
			tmpPath, err := os.MkdirTemp(config.TempDir(), "ict-localrepo-*")
			if err != nil {
				combinedCleanup()
				return nil, nil, fmt.Errorf("failed to create temporary directory for local repository: %w", err)
			}
			cleanups = append(cleanups, func() { os.RemoveAll(tmpPath) })
			repoPath = tmpPath
		}

		if err := PrepareLocalRepositoryFiles(repoPath, repo.Packages, repo.InsecureSkipVerify); err != nil {
			combinedCleanup()
			log.Errorf("failed to prepare local DEB repository source path %s: %v", repoPath, err)
			return nil, nil, fmt.Errorf("failed to prepare local DEB repository source path %s: %w", repoPath, err)
		}
		if len(repo.Downloads) > 0 && repoPath != "" && repo.Path != "" && repo.Path != "<PATH>" {
			// The downloads are for this build: they go into a copy, so the user's
			// directory keeps only what the user put there.
			tmpPath, err := copyRepoForDownloads(repoPath)
			if err != nil {
				combinedCleanup()
				return nil, nil, fmt.Errorf("failed to prepare repository %q for its downloads: %w", repo.Codename, err)
			}
			cleanups = append(cleanups, func() { os.RemoveAll(tmpPath) })
			repoPath = tmpPath
		}
		if err := PrepareLocalDownloads(repoPath, repo.Downloads); err != nil {
			combinedCleanup()
			return nil, nil, fmt.Errorf("failed to prepare the downloads of repository %q: %w", repo.Codename, err)
		}

		repoName := fmt.Sprintf("localrepo%d", i+1)
		_, tempURL, cleanup, err := CreateTemporaryRepository(repoPath, repoName, Architecture)
		if err != nil {
			combinedCleanup()
			log.Errorf("failed to create temporary DEB repository for %s: %v", repoPath, err)
			return nil, nil, fmt.Errorf("failed to create temporary DEB repository for %s: %w", repoPath, err)
		}
		cleanups = append(cleanups, cleanup)

		component := "main"
		pkggz := fmt.Sprintf("%s/dists/stable/%s/binary-%s/Packages.gz", tempURL, component, Architecture)
		releaseFile := fmt.Sprintf("%s/dists/stable/Release", tempURL)
		// The metadata of this repository goes to a directory of this run alone: two builds
		// that share the temp directory would otherwise replace each other's Release and
		// Packages.gz while one of them is reading them.
		if err := os.MkdirAll(filepath.Join(config.TempDir(), "builds"), 0o755); err != nil {
			combinedCleanup()
			return nil, nil, fmt.Errorf("failed to create the metadata directory for %s: %w", repoName, err)
		}
		buildPath, err := os.MkdirTemp(filepath.Join(config.TempDir(), "builds"), fmt.Sprintf("%s_%s_%s-*", repoName, Architecture, component))
		if err != nil {
			combinedCleanup()
			return nil, nil, fmt.Errorf("failed to create the metadata directory for %s: %w", repoName, err)
		}
		cleanups = append(cleanups, func() { os.RemoveAll(buildPath) })
		priority := repo.Priority
		if priority == 0 {
			priority = 500
		}
		localRepoCfgs = append(localRepoCfgs, RepoConfig{
			PkgList:       pkggz,
			ReleaseFile:   releaseFile,
			PkgPrefix:     tempURL,
			Name:          repoName,
			BuildPath:     buildPath,
			Arch:          Architecture,
			Priority:      priority,
			AllowPackages: repo.AllowPackages,
		})

		localPkgs, err := ParseRepositoryMetadata(tempURL, pkggz, releaseFile, "", "[trusted=yes]", buildPath, Architecture, repo.AllowPackages)
		if err != nil {
			combinedCleanup()
			log.Errorf("failed to parse local DEB repository %s: %v", repoPath, err)
			return nil, nil, fmt.Errorf("failed to parse local DEB repository %s: %w", repoPath, err)
		}
		allLocalPackages = append(allLocalPackages, localPkgs...)
	}
	LocalUserRepoCfgs = localRepoCfgs

	return allLocalPackages, combinedCleanup, nil
}

func initializeUserRepoCfgs() error {
	// UserRepoCfgs is already initialized, skip
	if len(UserRepoCfgs) > 0 {
		return nil
	}

	log := logger.Logger()
	log.Infof("fetching packages from %s", "user package list")

	var repoList []Repository
	repoGroup := "custrepo"
	for i, repo := range UserRepo {
		// if baseURL is a placeholder, dont process it
		if repo.URL == "<URL>" || repo.URL == "" {
			continue
		}

		baseURL := strings.TrimPrefix(strings.TrimPrefix(repo.URL, "http://"), "https://")
		priority := repo.Priority
		if priority == 0 {
			priority = 500
		}
		repoList = append(repoList, Repository{
			ID:            fmt.Sprintf("%s%d", repoGroup+"-"+baseURL, i+1),
			Codename:      repo.Codename,
			URL:           repo.URL,
			Path:          repo.Path,
			PKey:          repo.PKey,
			Component:     repo.Component,
			Priority:      priority,
			AllowPackages: repo.AllowPackages,
		})
	}

	// If no valid repositories were found (all were placeholders), nothing to do
	if len(repoList) == 0 {
		return nil
	}

	userRepo, err := BuildRepoConfigs(repoList, Architecture)
	if err != nil {
		return fmt.Errorf("building user repo configs failed: %w", err)
	}
	UserRepoCfgs = userRepo

	return nil
}

func UserPackages() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()
	log.Infof("fetching packages from %s", "user package list")

	// Initialize UserRepoCfgs early if not already done
	if err := initializeUserRepoCfgs(); err != nil {
		return nil, err
	}

	var allUserPackages []ospackage.PackageInfo
	for _, rpItx := range UserRepoCfgs {
		userPkgs, err := ParseRepositoryMetadata(rpItx.PkgPrefix, rpItx.PkgList, rpItx.ReleaseFile, rpItx.ReleaseSign, rpItx.PbGPGKey, rpItx.BuildPath, rpItx.Arch, rpItx.AllowPackages)
		if err != nil {
			return nil, fmt.Errorf("parsing user repo failed: %w", err)
		}
		allUserPackages = append(allUserPackages, userPkgs...)
	}

	return allUserPackages, nil
}

// CheckFileExists reports whether the given URL serves a file, using a HEAD
// request and falling back to a ranged GET for servers that refuse HEAD.
// Optimized to handle timeouts and slow server responses.
func checkFileExists(url string) (bool, error) {
	if exists, ok := getURLExistenceFromCache(url); ok {
		return exists, nil
	}

	found, status, err := probeURLExistence(url)
	if err != nil {
		return false, err
	}

	// Only record a verdict the server actually gave. A status of 0 means the
	// probe never got a response (a network error mapped to absence above), and
	// persisting that would pin a reachable repository to "missing" for every
	// later run off the on-disk cache.
	if status != 0 {
		saveURLExistenceToCache(url, found)
	}
	return found, nil
}

// probeURLExistence issues a fresh existence check for url (HEAD, falling
// back to a ranged GET for servers that reject HEAD) without itself
// consulting or updating the persistent on-disk cache — that's left to the
// two callers, which consult the cache at different points: checkFileExists
// checks the cache first and treats a hit as an authoritative shortcut that
// skips probing entirely, while probeExistenceWithOfflineFallback (used by
// resolveReleaseURLs) always probes first and only falls back to the cache
// afterward, when the probe itself couldn't produce an authoritative answer
// (offline or a 5xx). The latter is deliberate: unlike a specific Packages.gz
// file, a repository's Release.gpg-vs-InRelease publication format can
// change between builds, so a stale cached verdict must never be trusted as
// a shortcut, only as a last resort.
func probeURLExistence(url string) (bool, int, error) {
	found, status, err := probeURL(url, http.MethodHead)

	// A HEAD rejection is not proof of absence. Some CDN-backed APT mirrors
	// answer HEAD for a perfectly downloadable object with a client error while
	// GET of the same URL returns 200 — packages.mozilla.org (Google Cloud
	// Storage) answers 400 to HEAD on .../binary-amd64/Packages and 200 to GET.
	// Believing the HEAD makes ICT declare a working repository unreachable, so
	// confirm with a one-byte ranged GET before concluding the file is missing.
	// 404 is left alone: it is an unambiguous answer, and re-probing every miss
	// would double the request count across the arch/component fan-out.
	//
	// This is checked before err is propagated because one of the statuses that
	// means "HEAD unsupported" (501) falls in the range probeURL reports as a
	// server error.
	if !found && headRejectedStatus(status) {
		log := logger.Logger()
		log.Debugf("HEAD %s returned %d; retrying with a ranged GET", url, status)
		found, status, err = probeURL(url, http.MethodGet)
	}
	return found, status, err
}

// headRejectedStatus reports whether a status means "this server would not
// answer a HEAD for this object" rather than "the object is not here".
func headRejectedStatus(status int) bool {
	switch status {
	case http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusMethodNotAllowed,
		http.StatusNotAcceptable,
		http.StatusNotImplemented:
		return true
	}
	return false
}

// probeURL issues a single existence check for url. It returns whether the file
// is present and the HTTP status observed (0 when no response was obtained, e.g.
// a network error treated as absence). A GET probe asks for only the first byte
// so a hit does not pull a multi-megabyte index down.
func probeURL(url, method string) (bool, int, error) {
	// Create a context with timeout for the request, parented on the ambient
	// run-scoped ctx so a SIGINT/SIGTERM during a large fan-out of HEAD checks
	// (overlay/create modes) cancels the in-flight requests within the 30s
	// budget instead of running each one to completion.
	ctx, cancel := context.WithTimeout(runctx.Context(), 30*time.Second)
	defer cancel()

	client := network.NewSecureHTTPClient()

	// Create request with context
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return false, 0, fmt.Errorf("creating request for %s: %w", url, err)
	}

	// Set additional headers to encourage faster responses
	req.Header.Set("User-Agent", "image-composer-tool/1.0")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Connection", "close") // Don't keep the connection alive for probes
	if method == http.MethodGet {
		req.Header.Set("Range", "bytes=0-0")
	}

	resp, err := client.Do(req)
	if err != nil {
		// Handle common network errors as "not found" to avoid failing the entire operation
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "eof") ||
			strings.Contains(errStr, "timeout") ||
			strings.Contains(errStr, "connection refused") ||
			strings.Contains(errStr, "no such host") ||
			strings.Contains(errStr, "context deadline exceeded") {
			return false, 0, nil // Treat network issues as "file not found"
		}
		return false, 0, fmt.Errorf("network error checking %s: %w", url, err)
	}
	defer func() {
		// Properly drain and close the response body to avoid connection leaks
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()

	switch {
	case resp.StatusCode == http.StatusOK, resp.StatusCode == http.StatusPartialContent:
		// File exists, all good. A ranged GET answers 206; a server that ignores
		// the Range header answers 200.
		return true, resp.StatusCode, nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		// Client errors (404, 403, etc.) - treat as file not found
		return false, resp.StatusCode, nil
	case resp.StatusCode >= 500:
		// Server errors - treat as temporary issue, file might exist
		return false, resp.StatusCode, fmt.Errorf("server error checking file at %s: status %s", url, resp.Status)
	default:
		// Unexpected status codes
		return false, resp.StatusCode, fmt.Errorf("unexpected response checking file at %s: status %s", url, resp.Status)
	}
}

// Validate verifies the downloaded files
func Validate(destDir string, downloadPkgList []string) error {
	log := logger.Logger()

	// get all DEBs in the destDir
	debPattern := filepath.Join(destDir, "*.deb")
	debPaths, err := filepath.Glob(debPattern)
	if err == nil {
		// Filter debPaths to only those in downloadPkgList
		downloadSet := make(map[string]struct{}, len(downloadPkgList))
		for _, name := range downloadPkgList {
			downloadSet[name] = struct{}{}
		}
		var filtered []string
		for _, path := range debPaths {
			if _, ok := downloadSet[filepath.Base(path)]; ok {
				filtered = append(filtered, path)
			}
		}
		debPaths = filtered
	} else {
		return fmt.Errorf("glob %q: %w", debPattern, err)
	}
	// If no DEBs found, log a warning and return
	if len(debPaths) == 0 {
		log.Warn("no DEBs found to verify")
		return nil
	}

	// Create a simple dictionary (map) to store all records from PkgChecksum
	checksumMap := make(map[string][]string)
	for _, pc := range PkgChecksum {
		checksumMap[pc.Name] = append(checksumMap[pc.Name], pc.Checksum)
	}

	start := time.Now()
	results := VerifyDEBs(debPaths, checksumMap, 4)
	log.Infof("Debian verification took %s", time.Since(start))

	// Check results
	for _, r := range results {
		if !r.OK {
			return fmt.Errorf("deb %s failed verification: %w", r.Path, r.Error)
		}
	}
	log.Info("all DEBs verified successfully")

	return nil
}

// Resolve resolves dependencies
func Resolve(req []ospackage.PackageInfo, all []ospackage.PackageInfo) ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	log.Infof("resolving dependencies for %d DEBIANs", len(req))
	// Resolve all the required dependencies for the initial seed of Debian packages
	needed, err := ResolveDependencies(req, all)
	if err != nil {
		log.Debugf("resolving dependencies failed: %v", err)
		return nil, fmt.Errorf("resolving dependencies failed: %w", err)
	}

	log.Infof("requested %d packages, resolved to %d packages", len(req), len(needed))
	log.Infof("need a total of %d DEBs (including dependencies)", len(needed))

	for _, pkg := range needed {
		log.Debugf("%s %s -> %s", pkg.Name, pkg.Version, debFileName(pkg.URL))
	}

	// Adding full packages to the pkgChecksum list
	for _, pkg := range all {
		var sha256 string
		for _, c := range pkg.Checksums {
			if strings.EqualFold(c.Algorithm, "SHA256") {
				sha256 = c.Value
				break
			}
		}
		PkgChecksum = append(PkgChecksum, pkgChecksum{
			Name:     debFileName(pkg.URL),
			Checksum: sha256,
		})
	}

	return needed, nil
}

// versionPrefixConstraints maps each package with a "name_version*" request to
// its version prefixes.
func versionPrefixConstraints(requests []string) map[string][]string {
	constraints := map[string][]string{}
	for _, r := range requests {
		if name, prefix, ok := splitVersionPrefixRequest(r); ok {
			constraints[name] = append(constraints[name], prefix)
		}
	}
	return constraints
}

// applyVersionPrefixes drops the packages of pkgs, matched by a glob, whose
// version does not match an explicit "name_version*" request for the package,
// so the result does not depend on the order of the requests.
func applyVersionPrefixes(pkgs []ospackage.PackageInfo, constraints map[string][]string) []ospackage.PackageInfo {
	var out []ospackage.PackageInfo
	for _, pkg := range pkgs {
		ok := true
		for _, prefix := range constraints[pkg.Name] {
			ok = ok && versionHasPrefix(pkg.Version, prefix)
		}
		if ok {
			out = append(out, pkg)
		}
	}
	return out
}

// MatchRequested matches requested packages
func MatchRequested(requests []string, all []ospackage.PackageInfo) ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	var out []ospackage.PackageInfo
	seen := make(map[string]struct{})
	var requestedPkgs []string
	gotMissingPkg := false
	gotMissingKernelPkg := false
	selectedKernelPackages = nil
	prefixes := versionPrefixConstraints(requests)

	for _, want := range requests {
		if name, prefix, ok := splitVersionPrefixRequest(want); ok {
			pkg, found := resolveVersionPrefix(name, prefix, all)
			if !found {
				requestedPkgs = append(requestedPkgs, want)
				log.Warnf("requested package '%q' not found in repo", want)
				gotMissingPkg = true
				continue
			}
			key := fmt.Sprintf("%s=%s", pkg.Name, pkg.Version)
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				out = append(out, pkg)
			}
			continue
		}
		if isGlobPattern(want) {
			pkgs, found := ResolveWildcardPackageConflicts(want, all)
			pkgs = applyVersionPrefixes(pkgs, prefixes)
			found = found && len(pkgs) > 0
			if !found {
				requestedPkgs = append(requestedPkgs, want)
				log.Warnf("requested package '%q' not found in repo", want)
				gotMissingPkg = true
				if isKernelPackageRequest(want) {
					gotMissingKernelPkg = true
				}
				continue
			}

			// A kernel wildcard can expand to several kernel meta-packages; install
			// only the latest and warn which ones matched so the user can pin a
			// specific kernel if they wanted a different one.
			if isKernelPackageRequest(want) && len(pkgs) > 1 {
				pkgs = []ospackage.PackageInfo{selectLatestKernel(want, pkgs)}
			}
			if isKernelPackageRequest(want) {
				selectedKernelPackages = append(selectedKernelPackages, pkgs...)
			}

			for _, pkg := range pkgs {
				key := fmt.Sprintf("%s=%s", pkg.Name, pkg.Version)
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				out = append(out, pkg)
			}
			continue
		}

		if pkg, found := ResolveTopPackageConflicts(want, all); found {
			if isKernelPackageRequest(want) {
				selectedKernelPackages = append(selectedKernelPackages, pkg)
			}
			key := fmt.Sprintf("%s=%s", pkg.Name, pkg.Version)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, pkg)
		} else {
			requestedPkgs = append(requestedPkgs, want)
			log.Warnf("requested package '%q' not found in repo", want)
			gotMissingPkg = true
			if isKernelPackageRequest(want) {
				gotMissingKernelPkg = true
			}
		}
	}

	log.Infof("found %d packages in request of %d", len(out), len(requests))

	// Log kernel version mismatch only if a kernel package wasn't found
	if len(KernelPackages) > 0 && KernelVersion != "" && gotMissingKernelPkg {
		var versions []string
		versionsSet := make(map[string]struct{})
		for _, pkg := range all {
			if isKernelPackageRequest(pkg.Name) {
				versionsSet[pkg.Version] = struct{}{}
			}
		}
		for v := range versionsSet {
			versions = append(versions, v)
		}
		sort.Strings(versions)
		log.Errorf("kernel version mismatch: requires kernel version %q, but available versions are: %v",
			KernelVersion, versions)
	}

	if gotMissingPkg {
		report, err := WriteArrayToFile(requestedPkgs, "Missing Requested Packages")
		if err != nil {
			return out, fmt.Errorf("writing missing packages report failed: %w", err)
		}
		return out, fmt.Errorf("one or more requested packages not found. See list in %s", report)
	}
	return out, nil
}

// WriteArrayToFile writes the contents of arr to a JSON file.
// The file will contain a report_type and a "missing" array of strings.
// The filename will be prefixed with the current date and time in "YYYYMMDD_HHMMSS_" format.
func WriteArrayToFile(arr []string, title string) (string, error) {
	now := time.Now()
	if err := os.MkdirAll(ReportPath, 0755); err != nil {
		return "", fmt.Errorf("creating base path: %w", err)
	}
	filename := filepath.Join(ReportPath, fmt.Sprintf("%s_%s.json", strings.ReplaceAll(title, " ", "_"), now.Format("20060102_150405")))

	// Ensure "report_type" is the first key in the output
	type reportStruct struct {
		ReportType string   `json:"report_type"`
		Missing    []string `json:"missing"`
	}

	report := reportStruct{
		ReportType: "missing_packages_report",
		Missing:    arr,
	}

	file, err := os.Create(filename)
	if err != nil {
		return "", fmt.Errorf("creating file: %w", err)
	}
	defer file.Close()

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return "", fmt.Errorf("writing json: %w", err)
	}

	return filename, nil
}

// DownloadPackages downloads packages and returns the list of downloaded package names.
func DownloadPackages(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool) ([]string, error) {
	downloadedPkgs, _, err := DownloadPackagesComplete(pkgList, destDir, dotFile, pkgSources, systemRootsOnly)
	return downloadedPkgs, err
}

func DownloadPackagesComplete(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool) ([]string, []ospackage.PackageInfo, error) {
	return downloadPackagesComplete(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, false)
}

// localOriginMarker is the file that records that a cached package came from a
// local repository. It sits beside the package and is not a .deb, so the cache
// listing and cleanup leave it alone. Its name has a fixed length (a hash of the
// package's file name), because the package's own name can be as long as the
// filesystem allows and a suffix on it would not fit.
func localOriginMarker(cached string) string {
	sum := sha256.Sum256([]byte(filepath.Base(cached)))
	return filepath.Join(filepath.Dir(cached), "."+hex.EncodeToString(sum[:16])+".local-origin")
}

// LocalOriginMarkerPath is the path of the marker that records that the cached package
// file came from a local repository.
func LocalOriginMarkerPath(cached string) string { return localOriginMarker(cached) }

// CopyLocalOriginMarker carries what the cache knows about the origin of the package
// file debName from the cache directory srcDir to dstDir, when the package itself has
// been copied there: a package that came from a local repository stays marked, and
// one that did not loses a marker an earlier build left. Without it a developmental
// package would look like an upstream one of the same name in the destination cache.
func CopyLocalOriginMarker(srcDir, dstDir, debName string) error {
	src := localOriginMarker(filepath.Join(srcDir, debName))
	dst := localOriginMarker(filepath.Join(dstDir, debName))
	if _, err := os.Lstat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove the stale origin marker of %s: %w", debName, err)
			}
			return nil
		}
		return err
	}
	m, err := createRepoFile(dst, 0o644)
	if err != nil {
		return fmt.Errorf("record that %s comes from a local repository: %w", debName, err)
	}
	return m.Close()
}

// refreshLocalPackagesInCache keeps the package cache true to the packages the
// resolution selected. The cache is keyed on the file name, which does not tell a
// rebuilt developmental .deb from the one that is cached, nor a developmental file
// from an upstream package of the same name and version. So:
//   - a package of a local repository whose cached copy has another SHA-256 than the
//     repository's is fetched again, and the cached file is marked as coming from a
//     local repository;
//   - a package of any other repository whose cached file is so marked is removed from
//     the cache, so the download that follows fetches the upstream bytes.
//
// A local repository is served over HTTP from its temporary directory, so its
// packages are told by the repository's URL prefix. A cached file that cannot be
// removed is an error: the stale bytes would be installed.
func refreshLocalPackagesInCache(ctx context.Context, pkgs []ospackage.PackageInfo, cacheDir string) error {
	log := logger.Logger()
	var stale []string
	for _, pkg := range pkgs {
		cached := filepath.Join(cacheDir, debFileName(pkg.URL))
		marker := localOriginMarker(cached)
		if !fromLocalRepo(pkg.URL) {
			if _, err := os.Lstat(marker); err != nil {
				continue // not a file that came from a local repository
			}
			log.Infof("The cached %s came from a local repository, and the selected one does not; fetching it again", filepath.Base(cached))
			for _, p := range []string{cached, marker} {
				if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("remove the cached %s: %w", filepath.Base(p), err)
				}
			}
			continue
		}
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return fmt.Errorf("create the package cache %s: %w", cacheDir, err)
		}
		// A link planted at the marker's name is replaced, never written through: the
		// build runs as root and the cache is a user's directory.
		m, err := createRepoFile(marker, 0o644)
		if err != nil {
			return fmt.Errorf("record that %s comes from a local repository: %w", filepath.Base(cached), err)
		}
		if err := m.Close(); err != nil {
			return fmt.Errorf("record that %s comes from a local repository: %w", filepath.Base(cached), err)
		}
		want := ""
		for _, c := range pkg.Checksums {
			if strings.EqualFold(c.Algorithm, "SHA256") {
				want = c.Value
			}
		}
		have, err := file.SHA256(cached)
		if err != nil {
			if _, lerr := os.Lstat(cached); errors.Is(lerr, fs.ErrNotExist) {
				continue // not cached
			}
			// Something is at the name that cannot be read (a dangling link, a file
			// without read permission, a directory): it is not the repository's
			// package. A directory with content is not removed, and that fails the
			// build instead of being taken for a cache hit.
			log.Infof("The cached %s cannot be read; fetching it again", filepath.Base(cached))
		} else if want == "" || strings.EqualFold(have, want) {
			continue // nothing to compare, or the cached file is right
		} else {
			log.Infof("The cached %s differs from the local repository's file; fetching it again", filepath.Base(cached))
		}
		if err := os.Remove(cached); err != nil {
			return fmt.Errorf("remove the cached %s, which is not the local repository's file: %w", filepath.Base(cached), err)
		}
		stale = append(stale, pkg.URL)
	}
	if len(stale) == 0 {
		return nil
	}
	if err := pkgfetcher.FetchPackages(ctx, stale, cacheDir, config.Workers()); err != nil {
		// The file is gone from the cache, so the normal download that follows
		// fetches it again and reports the failure.
		log.Warnf("Failed to refresh the cached local packages: %v", err)
	}
	return nil
}

// withResolvedLocalRecords gives the packages of local repositories, on a cache hit,
// the records this resolution produced. The records of a cache hit are rebuilt from
// the metadata the repositories left on disk, and a local repository leaves none: they
// would have no checksums or supplier, or those of an upstream package of the same file
// name. infos is in the order of files.
func withResolvedLocalRecords(files []string, infos []ospackage.PackageInfo, resolved []ospackage.PackageInfo) []ospackage.PackageInfo {
	byFile := map[string]ospackage.PackageInfo{}
	for _, pkg := range resolved {
		if fromLocalRepo(pkg.URL) {
			byFile[debFileName(pkg.URL)] = pkg
		}
	}
	if len(byFile) == 0 || len(files) != len(infos) {
		return infos
	}
	out := make([]ospackage.PackageInfo, len(infos))
	copy(out, infos)
	for i, f := range files {
		if rec, ok := byFile[f]; ok {
			out[i] = rec
		}
	}
	return out
}

// fromLocalRepo reports whether a package URL is inside a local repository.
func fromLocalRepo(pkgURL string) bool {
	for _, cfg := range LocalUserRepoCfgs {
		if cfg.PkgPrefix != "" && strings.HasPrefix(pkgURL, strings.TrimRight(cfg.PkgPrefix, "/")+"/") {
			return true
		}
	}
	return false
}

func handleDebCacheRetry(
	requiredPackages []string,
	absDestDir string,
	retriedAfterCacheClear bool,
	retryFunc func() ([]string, []ospackage.PackageInfo, error),
) ([]string, []ospackage.PackageInfo, bool, error) {
	log := logger.Logger()

	cacheOutdated, missingRequired, cachedFiles, cacheErr := isDebPackageCacheOutdatedFunc(requiredPackages, absDestDir)
	if cacheErr != nil {
		log.Warnf("Failed to evaluate DEB package cache state: %v", cacheErr)
		return nil, nil, false, nil
	}

	if !cacheOutdated {
		log.Infof("DEB package cache is up-to-date; all %d resolved packages are available locally", len(requiredPackages))
		return cachedFiles, buildDebPackageInfosFromCache(absDestDir, cachedFiles), true, nil
	}

	if len(missingRequired) == 0 {
		return nil, nil, false, nil
	}

	log.Infof("DEB package cache is outdated; missing required packages: %v", missingRequired)
	if retriedAfterCacheClear {
		log.Infof("DEB package cache remained outdated after retry; continuing with package download")
		return nil, nil, false, nil
	}

	if clearErr := clearDebPackageCacheFunc(absDestDir); clearErr != nil {
		log.Warnf("Failed to clear DEB package cache: %v", clearErr)
		return nil, nil, false, nil
	}

	log.Infof("Retrying DEB package resolution after cache clear")
	pkgs, infos, err := retryFunc()
	return pkgs, infos, true, err
}

// LocalRepos are the local repositories of the template's package repositories,
// prepared for a series of downloads. Preparing them fetches every pinned download and
// starts the servers the packages are read from, so a caller that resolves more than
// once (a retry after a cache clear, the passes of an overlay resolution) prepares them
// once, passes them to each run, and closes them after the last.
type LocalRepos struct {
	pkgs    []ospackage.PackageInfo
	cleanup func()
}

// PrepareLocalRepos prepares the local repositories of UserRepo.
func PrepareLocalRepos() (*LocalRepos, error) {
	pkgs, cleanup, err := LocalUserPackages()
	if err != nil {
		return nil, err
	}
	return &LocalRepos{pkgs: pkgs, cleanup: cleanup}, nil
}

// Close removes the repositories. It is safe to call more than once and on nil.
func (l *LocalRepos) Close() {
	if l != nil && l.cleanup != nil {
		l.cleanup()
		l.cleanup = nil
	}
}

// reuse holds the local repositories between the downloads of one create build. A
// create build downloads packages twice, for the image and for the chroot environment,
// and both read the template's package repositories: without it every pinned download
// is fetched and hashed twice.
var reuse struct {
	sync.Mutex
	on       bool
	userRepo []config.PackageRepository
	local    *LocalRepos
}

// BeginLocalRepoReuse makes the downloads that follow share their local repositories,
// until EndLocalRepoReuse. A provider calls it around the package download and the
// chroot initialisation of a build.
func BeginLocalRepoReuse() {
	reuse.Lock()
	defer reuse.Unlock()
	reuse.on = true
}

// EndLocalRepoReuse closes the shared repositories and returns to one set per download.
func EndLocalRepoReuse() {
	reuse.Lock()
	defer reuse.Unlock()
	reuse.on = false
	reuse.local.Close()
	reuse.local, reuse.userRepo = nil, nil
}

// localReposForDownload returns the repositories for one download and the function to
// call when it is done. Within BeginLocalRepoReuse they are prepared once for as long
// as UserRepo does not change; otherwise they are prepared for this download alone.
func localReposForDownload() (*LocalRepos, func(), error) {
	reuse.Lock()
	defer reuse.Unlock()
	if !reuse.on {
		prepared, err := PrepareLocalRepos()
		if err != nil {
			return nil, nil, err
		}
		return prepared, prepared.Close, nil
	}
	if reuse.local != nil && reflect.DeepEqual(reuse.userRepo, UserRepo) {
		return reuse.local, func() {}, nil
	}
	reuse.local.Close()
	reuse.local, reuse.userRepo = nil, nil
	prepared, err := PrepareLocalRepos()
	if err != nil {
		return nil, nil, err
	}
	reuse.local = prepared
	reuse.userRepo = append([]config.PackageRepository(nil), UserRepo...)
	return prepared, func() {}, nil
}

// basePackagesFn lists the packages of the OS repositories; a seam for tests.
var basePackagesFn = func() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()
	if len(RepoCfgs) > 0 {
		// Use multiple repositories
		log.Infof("Using multiple repositories (%d configured)", len(RepoCfgs))
		return PackagesFromMultipleRepos()
	}
	// Fall back to single repository
	log.Infof("Using single repository (legacy mode)")
	return Packages()
}

func downloadPackagesComplete(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool, retriedAfterCacheClear bool) ([]string, []ospackage.PackageInfo, error) {
	return downloadPackagesWithLocal(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, retriedAfterCacheClear, nil)
}

// DownloadPackagesCompleteWith is DownloadPackagesComplete with the local
// repositories already prepared by PrepareLocalRepos. They are not closed here.
func DownloadPackagesCompleteWith(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool, local *LocalRepos) ([]string, []ospackage.PackageInfo, error) {
	return downloadPackagesWithLocal(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, false, local)
}

// downloadPackagesWithLocal is downloadPackagesComplete with the local repositories
// already prepared (local), or prepared here and cleaned up when it returns (nil).
func downloadPackagesWithLocal(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool, retriedAfterCacheClear bool, local *LocalRepos) ([]string, []ospackage.PackageInfo, error) {
	var downloadPkgList []string

	log := logger.Logger()

	// Initialize user repo configs early so they are available for cache metadata lookup
	if err := initializeUserRepoCfgs(); err != nil {
		log.Warnf("Failed to initialize user repo configs: %v", err)
		// Continue anyway; user repos are optional
	}

	absDestDir, err := filepath.Abs(destDir)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("resolving cache directory: %w", err)
	}

	// Fetch the entire base package list from multiple repositories if configured
	var all []ospackage.PackageInfo

	all, err = basePackagesFn()

	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("getting packages: %w", err)
	}

	// Fetch the entire user repos package list
	userpkg, err := UserPackages()
	if err != nil {
		log.Debugf("getting user packages failed: %v", err)
		return downloadPkgList, nil, fmt.Errorf("user package fetch failed: %w", err)
	}
	all = append(all, userpkg...)

	// Adding local repo packages
	if local == nil {
		prepared, release, err := localReposForDownload()
		if err != nil {
			log.Errorf("getting local repo packages failed: %v", err)
			return downloadPkgList, nil, fmt.Errorf("local repo package fetch failed: %w", err)
		}
		defer release()
		local = prepared
	}
	all = append(all, local.pkgs...)

	// Match the packages in the template against all the packages
	req, err := MatchRequested(pkgList, all)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("matching packages: %w", err)
	}
	log.Infof("matched a total of %d packages", len(req))

	// Resolve the dependencies of the requested packages
	needed, err := Resolve(req, all)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("resolving packages: %w", err)
	}
	log.Infof("resolved %d packages", len(needed))

	sorted_pkgs, err := pkgsorter.SortPackages(needed)
	if err != nil {
		log.Debugf("sorting packages: %w", err)
	}
	log.Infof("sorted %d packages for installation", len(sorted_pkgs))

	if len(sorted_pkgs) > 0 {
		// Key the cache check on the exact .deb file name (which carries the
		// version) so a cached older version of a package is not mistaken for
		// the one just resolved.
		requiredPackages := make([]string, 0, len(sorted_pkgs))
		for _, pkg := range sorted_pkgs {
			requiredPackages = append(requiredPackages, debFileName(pkg.URL))
		}
		// The file name does not tell a rebuilt package from the one in the cache.
		if err := refreshLocalPackagesInCache(runctx.Context(), sorted_pkgs, absDestDir); err != nil {
			return downloadPkgList, nil, fmt.Errorf("checking the package cache: %w", err)
		}

		retried := false
		handledPkgList, handledInfos, handled, handledErr := handleDebCacheRetry(
			requiredPackages,
			absDestDir,
			retriedAfterCacheClear,
			func() ([]string, []ospackage.PackageInfo, error) {
				retried = true
				return downloadPackagesWithLocal(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, true, local)
			},
		)
		if handled {
			if handledErr == nil && !retried {
				handledInfos = withResolvedLocalRecords(handledPkgList, handledInfos, sorted_pkgs)
			}
			return handledPkgList, handledInfos, handledErr
		}
	}

	// If a dot file is specified, generate the dependency graph
	if dotFile != "" {
		graphPkgs := needed
		if systemRootsOnly {
			graphPkgs = dotfilter.FilterPackagesForDot(needed, pkgSources, true)
		}
		if err := GenerateDot(graphPkgs, dotFile, pkgSources); err != nil {
			log.Debugf("generating dot file: %w", err)
		}
	}

	// Extract URLs
	urls := make([]string, len(sorted_pkgs))
	for i, pkg := range sorted_pkgs {
		urls[i] = pkg.URL
		downloadPkgList = append(downloadPkgList, debFileName(pkg.URL))
	}

	// Ensure dest directory exists
	if err := os.MkdirAll(absDestDir, 0755); err != nil {
		return downloadPkgList, nil, fmt.Errorf("creating cache directory %s: %w", absDestDir, err)
	}

	// Download packages using configured workers and cache directory
	log.Infof("downloading %d packages to %s using %d workers", len(urls), absDestDir, config.Workers())
	if err := pkgfetcher.FetchPackages(runctx.Context(), urls, absDestDir, config.Workers()); err != nil {
		return downloadPkgList, nil, fmt.Errorf("fetch failed: %w", err)
	}
	log.Info("all downloads complete")

	// Verify downloaded packages
	if err := Validate(destDir, downloadPkgList); err != nil {
		return downloadPkgList, nil, fmt.Errorf("verification failed: %w", err)
	}

	return downloadPkgList, needed, nil
}
