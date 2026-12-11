package debutils

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/pkgfetcher"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/system"
)

// VersionConstraint represents a version operator and version pair
type VersionConstraint struct {
	Op          string
	Ver         string
	Alternative string // Alternative package name for constraints like "logsave | e2fsprogs (<< 1.45.3-1~)"
}

func isGlobPattern(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[]")
}

// MatchesPackageFilter reports whether a repository's allowPackages filter
// admits pkgName, exactly as a build applies it, so other code (the web UI's
// package search) can apply the same rule.
func MatchesPackageFilter(pkgName string, filter []string) bool {
	return matchesPackageFilter(pkgName, filter)
}

func matchesPackageFilter(pkgName string, filter []string) bool {
	if len(filter) == 0 {
		return true
	}

	for _, pattern := range filter {
		if isGlobPattern(pattern) {
			if ok, err := path.Match(pattern, pkgName); err == nil && ok {
				return true
			}
		}

		if pkgName == pattern {
			return true
		}

		if strings.HasPrefix(pkgName, pattern+"-") || strings.HasPrefix(pkgName, pattern) {
			return true
		}
	}

	return false
}

func GenerateDot(pkgs []ospackage.PackageInfo, file string, pkgSources map[string]config.PackageSource) error {
	log := logger.Logger()
	log.Infof("Generating DOT file %s", file)

	outFile, err := os.Create(file)
	if err != nil {
		return fmt.Errorf("creating DOT file: %w", err)
	}
	defer outFile.Close()

	writer := bufio.NewWriter(outFile)
	defer writer.Flush()

	if _, err := fmt.Fprintln(writer, "digraph G {"); err != nil {
		return fmt.Errorf("writing DOT header: %w", err)
	}
	if _, err := fmt.Fprintln(writer, "  rankdir=LR;"); err != nil {
		return fmt.Errorf("writing DOT attributes: %w", err)
	}
	if _, err := fmt.Fprintln(writer, "  node [shape=box];"); err != nil {
		return fmt.Errorf("writing DOT node defaults: %w", err)
	}

	edgesWritten := make(map[string]bool)

	for _, pkg := range pkgs {
		if pkg.Name == "" {
			continue
		}
		if _, err := fmt.Fprintf(writer, "  \"%s\";\n", pkg.Name); err != nil {
			return fmt.Errorf("writing DOT node for %s: %w", pkg.Name, err)
		}
		for _, dep := range pkg.Requires {
			depName := CleanDependencyName(dep)
			if depName == "" {
				continue
			}
			edgeKey := pkg.Name + "|" + depName
			if edgesWritten[edgeKey] {
				continue
			}
			if _, err := fmt.Fprintf(writer, "  \"%s\" -> \"%s\";\n", pkg.Name, depName); err != nil {
				return fmt.Errorf("writing DOT edge %s->%s: %w", pkg.Name, depName, err)
			}
			edgesWritten[edgeKey] = true
		}
	}

	if _, err := fmt.Fprintln(writer, "}"); err != nil {
		return fmt.Errorf("writing DOT footer: %w", err)
	}

	return nil
}

// parsedPackageCacheVersion is the schema version of the on-disk parsed metadata
// cache. Bump it whenever the parsed shape changes (e.g. a new PackageInfo field
// the parser now populates) so caches written by an older binary are treated as a
// miss and re-parsed, rather than silently returning records missing the new data.
// v2: PackageInfo.Breaks is now parsed and consumed by the overlay Breaks-driven
// upgrade; a v1 cache would omit it.
// v3: PackageInfo.InstalledSizeBytes is now parsed from Installed-Size and feeds
// overlay auto-sizing; a v2 (or older) cache would report every package as size 0.
// v4: PackageInfo.HasInstalledSize is now parsed alongside InstalledSizeBytes to
// distinguish an explicit zero footprint from a missing size; a v3 cache would
// report every package as HasInstalledSize=false (treated as unknown).
// v5: PackageInfo.ProvidesVer is now parsed from Provides: (mirroring Breaks); a
// v4 cache would report every package's ProvidesVer as empty, so a version
// constraint on a virtual capability would fall back to comparing against the
// provider's own Version instead of what it actually declares for that name.
// v6: the cache now records the package filter (allowPackages) it was parsed
// with; a v5 cache has no such record, so it could be reused under a different
// filter and return the wrong set of packages.
const parsedPackageCacheVersion = 7

// inReleaseSentinel is passed as releaseSign to ParseRepositoryMetadata to
// mean "releaseFile is a combined InRelease file, not a detached signature
// pair" — see BuildRepoConfigs (download.go).
const inReleaseSentinel = "[inrelease]"

// packageMetadataCache stores parsed package metadata keyed by the Packages.gz SHA256
// checksum recorded in the Release file. A matching checksum means the upstream
// repository has not changed, so we can skip downloading, decompressing, and re-parsing.
// Version guards against reusing a cache written by an older parser (see
// parsedPackageCacheVersion).
type packageMetadataCache struct {
	Version  int    `json:"version"`
	Checksum string `json:"checksum"`
	// Filter is the package filter (allowPackages) the cached Packages were
	// parsed with. Packages holds only the filtered result, so the cache is
	// valid only for the same filter.
	Filter   []string                `json:"filter,omitempty"`
	Packages []ospackage.PackageInfo `json:"packages"`
}

// sameFilter reports whether two package filters select the same patterns,
// ignoring order and duplicates.
func sameFilter(a, b []string) bool {
	set := func(f []string) map[string]struct{} {
		m := make(map[string]struct{}, len(f))
		for _, p := range f {
			m[p] = struct{}{}
		}
		return m
	}
	sa, sb := set(a), set(b)
	if len(sa) != len(sb) {
		return false
	}
	for p := range sa {
		if _, ok := sb[p]; !ok {
			return false
		}
	}
	return true
}

func shouldBypassParsedPackageCache(baseURL string) bool {
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return false
	}

	host := strings.ToLower(parsedURL.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func loadParsedPackageCache(cacheFile string) (*packageMetadataCache, error) {
	data, err := os.ReadFile(cacheFile)
	if err != nil {
		return nil, err
	}
	var cache packageMetadataCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, fmt.Errorf("invalid cache file: %w", err)
	}
	return &cache, nil
}

func saveParsedPackageCache(cacheFile, checksum string, filter []string, pkgs []ospackage.PackageInfo) error {
	cache := packageMetadataCache{Version: parsedPackageCacheVersion, Checksum: checksum, Filter: filter, Packages: pkgs}
	data, err := json.Marshal(cache)
	if err != nil {
		return fmt.Errorf("failed to marshal package cache: %w", err)
	}
	return os.WriteFile(cacheFile, data, 0600)
}

func metadataFileName(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Path != "" {
		return path.Base(parsed.Path)
	}
	return filepath.Base(raw)
}

// refreshRepoMetadata re-downloads and verifies repository metadata before
// installing it into pkgMetaDir.
//
// The download is staged in a sibling temporary directory and moved into place
// only after every file has arrived and verify accepts the staged set. Returns
// whether the files were replaced; on error the existing files are untouched.
func refreshRepoMetadata(
	pkgMetaDir string, localFiles, urls []string, verify func(stageDir string) error,
) (bool, error) {
	stageDir, err := os.MkdirTemp(pkgMetaDir, ".meta-refresh-")
	if err != nil {
		return false, fmt.Errorf("creating metadata staging directory: %w", err)
	}
	defer func() {
		if remErr := os.RemoveAll(stageDir); remErr != nil {
			logger.Logger().Warnf("failed to remove metadata staging directory %s: %v", stageDir, remErr)
		}
	}()

	if err := pkgfetcher.FetchPackages(runctx.Context(), urls, stageDir, 1); err != nil {
		return false, err
	}

	// Require every expected file before committing: FetchPackages reports failures
	// in aggregate, and a partial set must not overwrite a complete one.
	for _, f := range localFiles {
		staged := filepath.Join(stageDir, metadataFileName(f))
		if fi, statErr := os.Stat(staged); statErr != nil || fi.Size() == 0 {
			return false, fmt.Errorf("refreshed metadata is missing or empty: %s", metadataFileName(f))
		}
	}

	if err := verify(stageDir); err != nil {
		return false, fmt.Errorf("%w: %w", errMetadataVerify, err)
	}

	for _, f := range localFiles {
		staged := filepath.Join(stageDir, metadataFileName(f))
		if err := os.Rename(staged, f); err != nil {
			// Past the first successful rename this leaves a mixed set. Report it
			// rather than pressing on: the caller treats a refresh error as
			// "continue with what's on disk", and verification will catch a
			// Release/signature pair that no longer agrees.
			return false, fmt.Errorf("installing refreshed metadata %s: %w", metadataFileName(f), err)
		}
	}
	return true, nil
}

// maxMetadataRefreshAttempts bounds the retry in refreshRepoMetadataWithRetry,
// and metadataRefreshRetryDelay is the pause between attempts. The delay is a
// var, not a const, so tests can shrink it instead of sleeping for real.
const maxMetadataRefreshAttempts = 3

var metadataRefreshRetryDelay = 2 * time.Second

var metadataRefreshWait = func(delay time.Duration) <-chan time.Time {
	return time.After(delay)
}

// errMetadataVerify marks a refresh that failed signature/metadata verification
// — the only failure class refreshRepoMetadataWithRetry retries, since a re-fetch
// from a freshly synced mirror node can clear it. Download, filesystem, and
// cancellation errors are returned unwrapped and are not retried.
var errMetadataVerify = errors.New("verifying refreshed metadata")

// refreshRepoMetadataWithRetry retries refreshRepoMetadata a bounded number of
// times, but only when it fails signature/metadata verification
// (errMetadataVerify). Some CDN-backed mirrors serve Release and Release.gpg
// from backend nodes that have briefly fallen out of sync with each other,
// producing a signature mismatch that a subsequent fetch typically resolves
// within moments, without a human having to re-run CI. Download, filesystem,
// and cancellation errors are deterministic here and returned immediately.
//
// Between attempts it drops the shared secure client's pooled keep-alive
// connections. FetchPackages fetches through network.GetSecureHTTPClient(), a
// process-wide singleton with keep-alives on; without this a retry landing
// only metadataRefreshRetryDelay later would reuse the same TCP/TLS connection
// to the same CDN backend and re-fetch the identical mismatched pair. Forcing
// a fresh dial lets the CDN route the retry to a different, self-consistent
// backend node, which is what actually clears the transient mismatch.
//
// A persistent failure still returns the last error after the attempts are
// exhausted, so the existing haveLocalMeta-based fallback in
// ParseRepositoryMetadata is unaffected.
func refreshRepoMetadataWithRetry(
	pkgMetaDir string, localFiles, urls []string, verify func(stageDir string) error,
) (refreshed bool, err error) {
	for attempt := 1; attempt <= maxMetadataRefreshAttempts; attempt++ {
		refreshed, err = refreshRepoMetadata(pkgMetaDir, localFiles, urls, verify)
		if err == nil {
			return refreshed, nil
		}
		// Retry only a verification mismatch: a re-fetch may land on a freshly
		// synced mirror node. Download, filesystem, and cancellation errors are
		// deterministic here (FetchPackages already does its own HTTP retries),
		// so propagate them immediately without consuming the retry budget.
		if !errors.Is(err, errMetadataVerify) || runctx.Context().Err() != nil {
			return refreshed, err
		}
		if attempt == maxMetadataRefreshAttempts {
			break
		}

		logger.Logger().Warnf(
			"refreshing repo metadata failed on attempt %d/%d (%v); retrying, since this "+
				"is often a transient mirror sync issue", attempt, maxMetadataRefreshAttempts, err)
		// Drop pooled keep-alive connections so the next attempt dials fresh
		// and the CDN can route it to a different backend node, rather than
		// reusing the connection that just served the mismatched pair.
		network.GetSecureHTTPClient().CloseIdleConnections()

		// Cancel-aware backoff: a SIGINT/SIGTERM during the wait aborts promptly
		// instead of blocking for the full delay before the next fetch sees it.
		select {
		case <-runctx.Context().Done():
			return refreshed, fmt.Errorf("metadata refresh cancelled during retry backoff: %w", runctx.Context().Err())
		case <-metadataRefreshWait(metadataRefreshRetryDelay):
		}
	}
	return refreshed, err
}

// warnIfReleaseExpired logs when a Release file we could not refresh has passed
// its Valid-Until. Debian sets that field precisely to bound how long a mirror
// snapshot should be trusted, and past it the recorded package versions are
// likely to have been superseded and deleted from the pool — the failure then
// surfaces much later as a 404 on a single .deb, which reads like a broken
// mirror rather than an expired local cache. Advisory only: a repository with no
// Valid-Until is silently accepted, and this never fails the build.
func warnIfReleaseExpired(releaseFile, baseURL string) {
	f, err := os.Open(releaseFile)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		// Stop at the checksum blocks: they are the bulk of the file and cannot
		// contain the field (indented continuation lines).
		if strings.HasPrefix(line, " ") {
			continue
		}
		value, ok := strings.CutPrefix(line, "Valid-Until:")
		if !ok {
			continue
		}
		until, perr := http.ParseTime(strings.TrimSpace(value))
		if perr != nil {
			return
		}
		if time.Now().After(until) {
			logger.Logger().Warnf("cached metadata for %s expired on %s; package versions it "+
				"names may no longer exist in the repository (a download failing with 404 is the "+
				"usual symptom). Restore network access, or clear %s to force a refresh",
				baseURL, until.UTC().Format(time.RFC1123), filepath.Dir(releaseFile))
		}
		return
	}
}

// ParseRepositoryMetadata parses the Packages.gz file from gzHref.
//
// Caching is validated against the repository, not merely reused. The Release
// file is small and is re-fetched on every online run; the SHA256 it records for
// Packages.gz is the cache key for both the parse cache (packages.parsed.json)
// and the downloaded Packages.gz itself. A cache entry is used only when its key
// still matches the repository's current Release, so a mirror that has moved on
// invalidates the cache instead of being ignored.
//
// Offline use is preserved by falling back, not by skipping validation: if the
// Release re-fetch fails, the previously downloaded metadata is used as-is (and a
// warning is logged if it has passed its Valid-Until). The refresh is staged in a
// temporary directory and moved into place only once complete, so a failed
// refresh cannot destroy the copies an offline build depends on.
func ParseRepositoryMetadata(baseURL string, pkggz string, releaseFile string, releaseSign string, pbGPGKey string, buildPath string, arch string, packageFilter []string) ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	// Ensure pkgMetaDir exists, create if not
	// pkgMetaDir := filepath.Join(config.TempDir(), "builds", "elxr12")
	pkgMetaDir := buildPath
	if err := os.MkdirAll(pkgMetaDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create pkgMetaDir: %w", err)
	}

	// --- Parse cache load ---
	// Loaded up front but deliberately NOT returned yet: it is only usable once
	// its checksum has been checked against the repository's current Release
	// (below). Returning it here — as this code previously did — pins a build to
	// whatever package versions were current when the cache was first written.
	// Debian's security pool deletes superseded files, so a stale index makes
	// every subsequent build request a .deb that now 404s, with no way out short
	// of deleting the cache directory by hand.
	cacheFile := filepath.Join(pkgMetaDir, "packages.parsed.json")
	allowParsedCache := !shouldBypassParsedPackageCache(baseURL) && !system.IsLiveInstallerExecution()
	if !allowParsedCache {
		log.Debugf("Bypassing parsed package metadata cache for %s", baseURL)
	}
	var cached *packageMetadataCache
	if allowParsedCache {
		// Require both a non-empty checksum and a matching schema version; a cache
		// written by an older parser (different version) is ignored and re-parsed so
		// newly-parsed fields (e.g. Breaks) are populated.
		if c, loadErr := loadParsedPackageCache(cacheFile); loadErr == nil && c.Checksum != "" && c.Version == parsedPackageCacheVersion {
			cached = c
		}
	}

	//verify release file
	localPkggzFile := filepath.Join(pkgMetaDir, metadataFileName(pkggz))
	localReleaseFile := filepath.Join(pkgMetaDir, metadataFileName(releaseFile))
	localReleaseSign := filepath.Join(pkgMetaDir, metadataFileName(releaseSign))
	localPBGPGKey := filepath.Join(pkgMetaDir, metadataFileName(pbGPGKey))

	// Determine if pbGPGKey is a URL or file path
	pbkeyIsURL := false
	isTrustedRepo := pbGPGKey == "[trusted=yes]"

	// releaseSign == inReleaseSentinel means releaseFile is a combined
	// InRelease file (Release content + embedded signature) rather than a
	// plain Release paired with a detached Release.gpg. Some aptly-published
	// repos only serve InRelease, so BuildRepoConfigs signals that case this
	// way. This can't just be an empty releaseSign: some callers (e.g. local
	// trusted repos in LocalUserPackages) already pass "" to mean "no
	// detached signature to fetch, nothing else implied" for a plain
	// Release file, so a distinct sentinel avoids colliding with that.
	isInRelease := releaseSign == inReleaseSentinel

	if strings.HasPrefix(pbGPGKey, "http://") || strings.HasPrefix(pbGPGKey, "https://") {
		pbkeyIsURL = true
	} else {
		localPBGPGKey = pbGPGKey
	}

	var metaLocalFiles []string
	var metaURLList []string

	switch {
	case isTrustedRepo:
		// For trusted repos, skip Release.gpg/InRelease signature and GPG key download
		metaLocalFiles = []string{localReleaseFile}
		metaURLList = []string{releaseFile}
	case isInRelease && pbkeyIsURL:
		metaLocalFiles = []string{localReleaseFile, localPBGPGKey}
		metaURLList = []string{releaseFile, pbGPGKey}
	case isInRelease:
		metaLocalFiles = []string{localReleaseFile}
		metaURLList = []string{releaseFile}
	case pbkeyIsURL:
		metaLocalFiles = []string{localReleaseFile, localReleaseSign, localPBGPGKey}
		metaURLList = []string{releaseFile, releaseSign, pbGPGKey}
	default:
		metaLocalFiles = []string{localReleaseFile, localReleaseSign}
		metaURLList = []string{releaseFile, releaseSign}
	}

	// checkableReleaseFile always holds a plain Release body: the classic
	// Release file as-is, or (for InRelease repos) the plaintext extracted
	// from InRelease once verified below. Downstream Release parsing
	// (warnIfReleaseExpired, findChecksumInRelease) reads this, never
	// localReleaseFile directly, so it never has to deal with the
	// clearsign wrapper.
	checkableReleaseFile := localReleaseFile
	if isInRelease {
		checkableReleaseFile = localReleaseFile + ".plain"
	}

	// Re-fetch the Release file every online run so the cache is validated rather
	// than trusted. Release (plus its signature) is a few tens of KB against a
	// Packages index measured in tens of MB, so this costs little and is what makes
	// staleness detectable at all: the checksum it carries is the cache key used
	// below for both the parse cache and Packages.gz.
	//
	// Staged into a temp dir and committed only on success, so a refresh that fails
	// midway leaves the existing metadata intact for an offline build. A missing
	// local file makes the refresh mandatory; otherwise a failure is a warning and
	// the build proceeds against what it already has.
	haveLocalMeta := true
	for _, f := range metaLocalFiles {
		if _, err := os.Stat(f); err != nil {
			haveLocalMeta = false
			break
		}
	}
	// The plaintext derived from InRelease is not fetched over the network
	// (metaLocalFiles/metaURLList only cover it), so its absence has to be
	// checked separately: a cache holding the raw InRelease file but missing
	// its extracted plaintext (e.g. from a cache written before this derived
	// file existed) has everything needed to derive it locally, so do that
	// instead of forcing a refresh — which would be fatal for an otherwise
	// usable offline build. Only fall back to requiring a refresh if the
	// cached InRelease file itself is missing or fails to verify.
	if isInRelease {
		if _, err := os.Stat(checkableReleaseFile); err != nil {
			if plaintext, verifyErr := VerifyInRelease(localReleaseFile, localPBGPGKey); verifyErr == nil {
				if writeErr := os.WriteFile(checkableReleaseFile, plaintext, 0644); writeErr != nil {
					haveLocalMeta = false
				}
			} else {
				haveLocalMeta = false
			}
		}
	}

	verifyReleaseFiles := func(release, releaseSign, pbKey string) error {
		if isInRelease {
			if _, err := VerifyInRelease(release, pbKey); err != nil {
				return fmt.Errorf("failed to verify InRelease file: %w", err)
			}
			return nil
		}
		verified, err := VerifyRelease(release, releaseSign, pbKey)
		if err != nil {
			return fmt.Errorf("failed to verify release file: %w", err)
		}
		if !verified {
			return fmt.Errorf("release file verification failed")
		}
		return nil
	}

	verifyStagedMetadata := func(stageDir string) error {
		stagedRelease := filepath.Join(stageDir, metadataFileName(localReleaseFile))
		stagedReleaseSign := filepath.Join(stageDir, metadataFileName(localReleaseSign))
		stagedPBGPGKey := localPBGPGKey
		if pbkeyIsURL {
			stagedPBGPGKey = filepath.Join(stageDir, metadataFileName(localPBGPGKey))
		}
		if isInRelease {
			if _, err := VerifyInRelease(stagedRelease, stagedPBGPGKey); err != nil {
				return fmt.Errorf("failed to verify InRelease file: %w", err)
			}
			return nil
		}
		return verifyReleaseFiles(stagedRelease, stagedReleaseSign, stagedPBGPGKey)
	}

	refreshed, refreshErr := refreshRepoMetadataWithRetry(
		pkgMetaDir, metaLocalFiles, metaURLList, verifyStagedMetadata)
	switch {
	case refreshErr != nil && !haveLocalMeta:
		// Nothing cached to fall back to, so this is fatal — as it was before.
		return nil, fmt.Errorf("failed to fetch critical repo config packages: %w", refreshErr)
	case refreshErr != nil:
		// A refresh that fails mid-rename can leave the on-disk set mixed (e.g. a
		// fresh Release.gpg beside a stale Release), so re-verify the persistent
		// set before trusting it rather than assuming it is still the consistent
		// copy a previous refresh committed. Trusted repos carry no signature to
		// check and their single-file rename can't be partial, so they are exempt.
		if !isTrustedRepo {
			if verifyErr := verifyReleaseFiles(localReleaseFile, localReleaseSign, localPBGPGKey); verifyErr != nil {
				return nil, fmt.Errorf("refresh for %s failed and the cached metadata no longer verifies: %w", baseURL, verifyErr)
			}
			if isInRelease {
				plaintext, verifyErr := VerifyInRelease(localReleaseFile, localPBGPGKey)
				if verifyErr != nil {
					return nil, fmt.Errorf("refresh for %s verified InRelease but could not extract plaintext: %w", baseURL, verifyErr)
				}
				if writeErr := os.WriteFile(checkableReleaseFile, plaintext, 0644); writeErr != nil {
					return nil, fmt.Errorf("refresh for %s verified InRelease but could not update plaintext: %w", baseURL, writeErr)
				}
			}
		}
		log.Warnf("Could not refresh metadata for %s (%v); continuing with previously "+
			"downloaded metadata, which may name package versions the repository no "+
			"longer serves", baseURL, refreshErr)
		warnIfReleaseExpired(checkableReleaseFile, baseURL)
	default:
		log.Infof("Refreshed metadata files for %s", baseURL)
	}

	// Verify the release file whenever it came off the network this run; metadata
	// we could not refresh was verified when it was originally fetched.
	if refreshed {
		if isInRelease {
			plaintext, err := VerifyInRelease(localReleaseFile, localPBGPGKey)
			if err != nil {
				return nil, fmt.Errorf("failed to verify InRelease file: %w", err)
			}
			if err := os.WriteFile(checkableReleaseFile, plaintext, 0644); err != nil {
				return nil, fmt.Errorf("failed to write extracted Release plaintext: %w", err)
			}
		} else {
			relVryResult, err := VerifyRelease(localReleaseFile, localReleaseSign, localPBGPGKey)
			if err != nil {
				return nil, fmt.Errorf("failed to verify release file: %w", err)
			}
			if !relVryResult {
				return nil, fmt.Errorf("release file verification failed")
			}
		}
	} else {
		log.Debugf("Skipping release file verification (using cached offline files)")
	}

	// verify the sham256 checksum of the Packages.gz file
	log.Infof("verifying checksum of package metadata file %s %s", baseURL, localPkggzFile)
	component := "main"
	if parsedURL, parseErr := url.Parse(pkggz); parseErr == nil {
		parts := strings.Split(strings.Trim(parsedURL.Path, "/"), "/")
		for index, part := range parts {
			if strings.HasPrefix(part, "binary-") && index > 0 {
				component = parts[index-1]
				break
			}
		}
	}

	// Retrieve the expected SHA256 for Packages.gz from the Release file.
	// This serves as the authoritative cache key for the download cache.
	pkgPathSrch := fmt.Sprintf("%s/binary-%s/%s", component, arch, metadataFileName(pkggz))
	expectedChecksum, err := findChecksumInRelease(checkableReleaseFile, "SHA256", pkgPathSrch)
	if err != nil {
		return nil, fmt.Errorf("failed to get checksum from Release file: %w", err)
	}

	// --- Parse cache check (validated) ---
	// Now that the current Release has been read, the parse cache can be used —
	// but only if it was built from the same Packages index. A mismatch means the
	// repository has published a new index, so the cache is discarded and the
	// metadata re-downloaded and re-parsed below.
	if cached != nil {
		if strings.EqualFold(cached.Checksum, expectedChecksum) && sameFilter(cached.Filter, packageFilter) {
			log.Infof("Using cached package metadata for %s (checksum %s)", baseURL, cached.Checksum)
			return cached.Packages, nil
		}
		if strings.EqualFold(cached.Checksum, expectedChecksum) {
			log.Infof("Cached package metadata for %s was parsed with a different package filter; re-parsing", baseURL)
		} else {
			log.Infof("Cached package metadata for %s is stale (cached checksum %s, repository now %s); re-parsing",
				baseURL, cached.Checksum, expectedChecksum)
		}
	}

	// --- Download cache check ---
	// Only re-download Packages.gz when the local copy is absent or has a different checksum.
	needsDownload := true
	if fi, statErr := os.Stat(localPkggzFile); statErr == nil && fi.Size() > 0 {
		actual, csErr := computeFileSHA256(localPkggzFile)
		if csErr == nil && strings.EqualFold(actual, expectedChecksum) {
			log.Infof("Packages.gz already up-to-date, skipping download")
			needsDownload = false
		}
	}
	if needsDownload {
		if _, statErr := os.Stat(localPkggzFile); statErr == nil {
			if remErr := os.Remove(localPkggzFile); remErr != nil {
				return nil, fmt.Errorf("failed to remove stale Packages.gz: %w", remErr)
			}
		}
		metadataURL, parseErr := url.Parse(pkggz)
		if parseErr != nil {
			return nil, fmt.Errorf("parse package metadata URL: %w", parseErr)
		}
		query := metadataURL.Query()
		query.Set("ict-release-sha256", expectedChecksum)
		metadataURL.RawQuery = query.Encode()
		if fetchErr := pkgfetcher.FetchPackages(runctx.Context(), []string{metadataURL.String()}, pkgMetaDir, 1); fetchErr != nil {
			return nil, fmt.Errorf("failed to fetch Packages.gz: %w", fetchErr)
		}
	}

	// Authoritative checksum verification after download
	pkggzVryResult, err := VerifyPackagegz(checkableReleaseFile, localPkggzFile, arch, component)
	if err != nil {
		return nil, fmt.Errorf("failed to verify pkg file: %w", err)
	}
	if !pkggzVryResult {
		return nil, fmt.Errorf("package file verification failed")
	}

	//Decompress the Packages (xz or gz) file
	// The decompressed file will be named as Packages
	PkgMetaFile := filepath.Join(pkgMetaDir, metadataFileName(pkggz))
	pkgMetaFileNoExt := filepath.Join(filepath.Dir(PkgMetaFile), strings.TrimSuffix(filepath.Base(PkgMetaFile), filepath.Ext(PkgMetaFile)))
	log.Infof("decompressing package metadata file %s to %s", PkgMetaFile, pkgMetaFileNoExt)

	files, err := Decompress(PkgMetaFile, pkgMetaFileNoExt)
	if err != nil {
		return []ospackage.PackageInfo{}, fmt.Errorf("failed package decompress: %w", err)
	}
	log.Infof("decompressed files: %v", files)

	//Parse the decompressed file
	if len(files) == 0 {
		return nil, fmt.Errorf("no decompressed files found")
	}
	f, err := os.Open(files[0])
	if err != nil {
		return nil, fmt.Errorf("failed to open decompressed file: %w", err)
	}
	defer f.Close()

	var pkgs []ospackage.PackageInfo
	pkg := ospackage.PackageInfo{}
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("error reading file: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")

		if line == "" {
			// End of one package entry
			if pkg.Name != "" {
				if matchesPackageFilter(pkg.Name, packageFilter) {
					pkgs = append(pkgs, pkg)
				}
				pkg = ospackage.PackageInfo{}
			}
			if err == io.EOF {
				break
			}
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			if err == io.EOF {
				break
			}
			continue
		}

		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		switch key {
		case "Package":
			pkg.Name = val
			pkg.Type = "deb"
		case "Version":
			pkg.Version = val
		case "Multi-Arch":
			pkg.MultiArch = val
		case "Pre-Depends":
			// Split dependencies by comma and clean each dependency. Pre-Depends is
			// stored in RequiresVer too (like Depends) so the OR-alternative selection
			// and version-constraint logic apply to its "a | b" and versioned terms.
			deps := strings.Split(val, ",")
			pkg.RequiresVer = append(pkg.RequiresVer, deps...)
			for _, dep := range deps {
				cleanedDep := CleanDependencyName(dep)
				if cleanedDep != "" {
					pkg.Requires = append(pkg.Requires, cleanedDep)
				}
			}
		case "Depends":
			// Split dependencies by comma and clean each dependency
			deps := strings.Split(val, ",")
			pkg.RequiresVer = append(pkg.RequiresVer, deps...)
			for _, dep := range deps {
				cleanedDep := CleanDependencyName(dep)
				if cleanedDep != "" {
					pkg.Requires = append(pkg.Requires, cleanedDep)
				}
			}
		case "Breaks":
			// Store the raw Breaks terms (comma-separated "name [(op ver)]"). Unlike
			// Depends they are not cleaned here: the overlay resolver needs the version
			// constraint to decide whether a baseline package must be upgraded to clear
			// a versioned break (rather than removed). Debian policy forbids "|"
			// alternatives in Breaks, so each comma term is a single package.
			for _, term := range strings.Split(val, ",") {
				if term = strings.TrimSpace(term); term != "" {
					pkg.Breaks = append(pkg.Breaks, term)
				}
			}
		case "Provides":
			// Provides forbids "|" alternatives per Debian policy, like Breaks, so
			// each comma term is a single package. Keep the raw terms too (as
			// ProvidesVer, mirroring Breaks) so a versioned dependency on a virtual
			// name can be checked against the version this package actually
			// declares for it, not against this package's own Version.
			for _, term := range strings.Split(val, ",") {
				if term = strings.TrimSpace(term); term != "" {
					pkg.ProvidesVer = append(pkg.ProvidesVer, term)
				}
			}

			// Split provides by comma and trim spaces, remove version constraints
			deps := strings.Split(val, ",")
			for i := range deps {
				dep := strings.TrimSpace(deps[i])
				// Remove version constraints, e.g. "foo (= 1.2)" -> "foo"
				if idx := strings.Index(dep, " "); idx > 0 {
					dep = dep[:idx]
				}
				deps[i] = dep
			}
			pkg.Provides = deps
		case "Filename":
			pkg.URL, _ = getFullUrl(val, baseURL)
		case "SHA256":
			pkg.Checksums = append(pkg.Checksums, ospackage.Checksum{
				Algorithm: "SHA256",
				Value:     val,
			})

		case "SHA1":
			pkg.Checksums = append(pkg.Checksums, ospackage.Checksum{
				Algorithm: "SHA1",
				Value:     val,
			})
		case "SHA512":
			pkg.Checksums = append(pkg.Checksums, ospackage.Checksum{
				Algorithm: "SHA512",
				Value:     val,
			})
		case "Installed-Size":
			// Installed-Size is the estimated unpacked footprint in KiB; store it in
			// bytes. A malformed value, or one whose ×1024 conversion would overflow
			// int64, is treated as "unknown" (HasInstalledSize stays false) rather than
			// fatal — it only feeds an overlay disk-size estimate, never correctness.
			if kib, perr := strconv.ParseInt(val, 10, 64); perr == nil && kib >= 0 && kib <= math.MaxInt64/1024 {
				pkg.InstalledSizeBytes = kib * 1024
				pkg.HasInstalledSize = true
			}
		case "Description":
			pkg.Description = val
		case "Architecture":
			if val == "all" || val == "any" {
				pkg.Arch = "noarch"
			} else {
				pkg.Arch = val
			}
		case "Maintainer":
			pkg.Origin = val
		}
		if err == io.EOF {
			break
		}

	}

	// Add the last package if file doesn't end with a blank line
	if pkg.Name != "" {
		if matchesPackageFilter(pkg.Name, packageFilter) {
			pkgs = append(pkgs, pkg)
		}
	}

	// Persist the parsed result so future calls with the same checksum skip decompression/parsing.
	if allowParsedCache {
		if saveErr := saveParsedPackageCache(cacheFile, expectedChecksum, packageFilter, pkgs); saveErr != nil {
			log.Warnf("failed to save package metadata cache: %v", saveErr)
		}
	}

	return pkgs, nil
}

// getRepositoryPriority returns the priority for a given repository URL
func getRepositoryPriority(packageURL string) int {
	repoBase, err := extractRepoBase(packageURL)
	if err != nil {
		return 0 // Default priority if we can't extract repo base
	}

	// Check global RepoCfgs for priority
	// Normalize trailing slashes before comparing, since user-supplied URLs may include them
	// but extractRepoBase always returns a URL without a trailing slash.
	repoBaseNorm := strings.TrimSuffix(repoBase, "/")
	if len(RepoCfgs) > 0 {
		for _, repoCfg := range RepoCfgs {
			if strings.TrimSuffix(repoCfg.PkgPrefix, "/") == repoBaseNorm {
				return repoCfg.Priority
			}
		}
	}

	for _, repoCfg := range UserRepoCfgs {
		if strings.TrimSuffix(repoCfg.PkgPrefix, "/") == repoBaseNorm {
			return repoCfg.Priority
		}
	}

	for _, repoCfg := range LocalUserRepoCfgs {
		if strings.TrimSuffix(repoCfg.PkgPrefix, "/") == repoBaseNorm {
			return repoCfg.Priority
		}
	}

	// Check single RepoCfg for backward compatibility
	if strings.TrimSuffix(RepoCfg.PkgPrefix, "/") == repoBaseNorm {
		return RepoCfg.Priority
	}

	return 0 // Default priority
}

// APT Priority behavior functions

// shouldBlockPackage returns true if the package should be blocked based on priority < 0
func shouldBlockPackage(pkg ospackage.PackageInfo) bool {
	priority := packagePriority(pkg)
	return priority < 0
}

// shouldForceInstall returns true if the package should be force installed (priority > 1000)
func shouldForceInstall(pkg ospackage.PackageInfo) bool {
	priority := packagePriority(pkg)
	return priority > 1000
}

// shouldInstallEvenIfLower returns true if the package should be installed even if version is lower (priority = 1000)
func shouldInstallEvenIfLower(pkg ospackage.PackageInfo) bool {
	priority := packagePriority(pkg)
	return priority == 1000
}

// shouldPrefer returns true if the package should be preferred (priority = 990)
func shouldPrefer(pkg ospackage.PackageInfo) bool {
	priority := packagePriority(pkg)
	return priority == 990
}

// filterCandidatesByPriority filters out blocked packages and applies priority-based sorting
func filterCandidatesByPriority(candidates []ospackage.PackageInfo) []ospackage.PackageInfo {
	var filtered []ospackage.PackageInfo

	// First pass: filter out blocked packages (priority < 0)
	for _, candidate := range candidates {
		if !shouldBlockPackage(candidate) {
			filtered = append(filtered, candidate)
		}
	}

	// Sort by APT priority rules
	sort.Slice(filtered, func(i, j int) bool {
		pkgI := filtered[i]
		pkgJ := filtered[j]

		priorityI := packagePriority(pkgI)
		priorityJ := packagePriority(pkgJ)

		// Force install (>1000) has highest preference
		forceI := shouldForceInstall(pkgI)
		forceJ := shouldForceInstall(pkgJ)
		if forceI != forceJ {
			return forceI // Force install comes first
		}

		// Install even if lower (1000) has next preference
		lowerI := shouldInstallEvenIfLower(pkgI)
		lowerJ := shouldInstallEvenIfLower(pkgJ)
		if lowerI != lowerJ {
			return lowerI
		}

		// Preferred (990) comes next
		preferI := shouldPrefer(pkgI)
		preferJ := shouldPrefer(pkgJ)
		if preferI != preferJ {
			return preferI
		}

		// For same priority category, use numerical priority comparison
		if priorityI != priorityJ {
			return priorityI > priorityJ
		}

		// Finally, compare by version (highest version first)
		return compareVersions(pkgI.Version, pkgJ.Version) > 0
	})

	return filtered
}

// filterCandidatesByPriorityWithTarget filters and sorts candidates, prioritizing exact name matches
func filterCandidatesByPriorityWithTarget(candidates []ospackage.PackageInfo, targetName string) []ospackage.PackageInfo {
	return filterCandidatesWithTarget(candidates, targetName, false)
}

// filterCandidatesWithTarget is filterCandidatesByPriorityWithTarget; with
// keepBlocked it keeps candidates a pin forbids (priority < 0), as for a
// request that names an exact version, which apt installs whatever the pins.
func filterCandidatesWithTarget(candidates []ospackage.PackageInfo, targetName string, keepBlocked bool) []ospackage.PackageInfo {
	log := logger.Logger()
	var filtered []ospackage.PackageInfo

	// First pass: filter out blocked packages (priority < 0)
	for _, candidate := range candidates {
		if keepBlocked || !shouldBlockPackage(candidate) {
			filtered = append(filtered, candidate)
		}
	}

	// firstSeen records each provider name's first index in the filtered slice so the
	// provides tiebreak below is a TOTAL order. Ordering different providers by their
	// first-seen position (rather than treating them as equal) keeps sort.Slice's
	// comparator transitive: without it, an interleaving like [A@1, B@1, A@3] can leave
	// A@1 ahead of A@3, so a virtual request would still resolve to the oldest build.
	firstSeen := make(map[string]int, len(filtered))
	for idx, candidate := range filtered {
		if _, ok := firstSeen[candidate.Name]; !ok {
			firstSeen[candidate.Name] = idx
		}
	}

	// Sort by simple rule: exact name matches first, then provides matches
	sort.Slice(filtered, func(i, j int) bool {
		pkgI := filtered[i]
		pkgJ := filtered[j]

		isExactI := pkgI.Name == targetName
		isExactJ := pkgJ.Name == targetName

		// Simple rule: exact name matches always win over provides
		if isExactI != isExactJ {
			log.Debugf("    Exact match priority: %s (exact=%v) vs %s (exact=%v) -> %s wins",
				pkgI.Name, isExactI, pkgJ.Name, isExactJ,
				func() string {
					if isExactI {
						return pkgI.Name
					} else {
						return pkgJ.Name
					}
				}())
			return isExactI
		}

		// For same type (both exact or both provides), use standard APT priority + version
		priorityI := packagePriority(pkgI)
		priorityJ := packagePriority(pkgJ)

		// APT priority comparison
		if priorityI != priorityJ {
			return priorityI > priorityJ
		}

		// Only compare versions for exact matches (avoid kernel vs dkms version comparison)
		if isExactI && isExactJ {
			versionCmp := compareVersions(pkgI.Version, pkgJ.Version) > 0
			log.Debugf("    Exact match version comparison: %s (%s) vs %s (%s) -> %s wins",
				pkgI.Name, pkgI.Version, pkgJ.Name, pkgJ.Version,
				func() string {
					if versionCmp {
						return pkgI.Name
					} else {
						return pkgJ.Name
					}
				}())
			return versionCmp
		}

		// Both are provides matches for the target virtual name. Across DIFFERENT
		// provider packages the version schemes are not comparable, so keep a stable
		// order. But when both candidates are the SAME real package at different
		// versions (e.g. two libssl3t64 builds both providing the virtual "libssl3"),
		// rank the newer one first: otherwise a virtual-name dependency resolves to
		// whichever version the Packages file happened to list first (effectively the
		// oldest), which then fails a later exact "= <newer>" pin on the real package.
		if pkgI.Name == pkgJ.Name {
			return compareVersions(pkgI.Version, pkgJ.Version) > 0
		}
		// Different providers of the same virtual name: order by first-seen position so
		// the comparator stays a total order (see firstSeen above).
		return firstSeen[pkgI.Name] < firstSeen[pkgJ.Name]
	})

	return filtered
}

// comparePriorityBehavior compares two packages based on APT priority behavior
// Returns true if pkgA should be preferred over pkgB
func comparePriorityBehavior(pkgA, pkgB ospackage.PackageInfo) bool {
	// Block packages with negative priority
	if shouldBlockPackage(pkgA) {
		return false
	}
	if shouldBlockPackage(pkgB) {
		return true
	}

	// Force install (>1000) beats everything else
	if shouldForceInstall(pkgA) && !shouldForceInstall(pkgB) {
		return true
	}
	if shouldForceInstall(pkgB) && !shouldForceInstall(pkgA) {
		return false
	}

	// Install even if lower (1000) beats lower priorities
	if shouldInstallEvenIfLower(pkgA) && !shouldInstallEvenIfLower(pkgB) && !shouldForceInstall(pkgB) {
		return true
	}
	if shouldInstallEvenIfLower(pkgB) && !shouldInstallEvenIfLower(pkgA) && !shouldForceInstall(pkgA) {
		return false
	}

	// Preferred (990) beats default and lower
	if shouldPrefer(pkgA) && !shouldPrefer(pkgB) && !shouldInstallEvenIfLower(pkgB) && !shouldForceInstall(pkgB) {
		return true
	}
	if shouldPrefer(pkgB) && !shouldPrefer(pkgA) && !shouldInstallEvenIfLower(pkgA) && !shouldForceInstall(pkgA) {
		return false
	}

	// For same priority category, compare versions
	priorityA := packagePriority(pkgA)
	priorityB := packagePriority(pkgB)

	if priorityA == priorityB {
		// Special handling for priority 1000 - can install even if version is lower
		if priorityA == 1000 {
			return true // Accept either package for priority 1000
		}

		// For other priorities, prefer higher version
		return compareVersions(pkgA.Version, pkgB.Version) > 0
	}

	// Different priorities - higher numerical priority wins
	return priorityA > priorityB
}

// ResolveDependencies takes a seed list of PackageInfos (the exact versions
// matched) and the full list of all PackageInfos from the repo, and
// returns the minimal closure of PackageInfos needed to satisfy all Requires.
func ResolveDependencies(requested []ospackage.PackageInfo, all []ospackage.PackageInfo) ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	// Build maps for fast lookup
	byNameVer := make(map[string]ospackage.PackageInfo, len(all))
	for _, pi := range all {
		if pi.Version != "" {
			key := fmt.Sprintf("%s=%s", pi.Name, pi.Version)
			byNameVer[key] = pi
		}
	}
	neededSet := make(map[string]struct{})
	resolvedDeps := make(map[string]ospackage.PackageInfo) // Track resolved dependencies for conflict detection
	queue := make([]ospackage.PackageInfo, 0, len(requested))
	for _, pi := range requested {
		if pi.Version != "" {
			key := fmt.Sprintf("%s=%s", pi.Name, pi.Version)
			if pkg, ok := byNameVer[key]; ok {
				queue = append(queue, pkg)
				rememberResolvedDependency(resolvedDeps, pkg.Name, pkg)
				continue
			}
		}
		return nil, fmt.Errorf("requested package %q not in repo listing", pi.Name)
	}

	// depedencies resolution logic
	result := make([]ospackage.PackageInfo, 0)
	var parentChildPairs [][]ospackage.PackageInfo // Track parent->child relationships for reporting
	gotMissingPkg := false
	var providerBacked []providerBackedDep

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		if _, seen := neededSet[cur.Name]; seen {
			continue
		}
		neededSet[cur.Name] = struct{}{}
		result = append(result, cur)

		// Track in resolvedDeps so later packages reuse this version
		if _, alreadyResolved := resolvedDeps[cur.Name]; !alreadyResolved {
			rememberResolvedDependency(resolvedDeps, cur.Name, cur)
		}

		// Traverse dependencies
		for _, dep := range cur.Requires {

			depName := CleanDependencyName(dep)
			if depName == "" {
				continue
			}
			// OR-dependency ("a | b") handling: cur.Requires carries only the FIRST
			// alternative (depName). apt takes the first alternative UNLESS another
			// alternative is already installed/selected AND satisfies its version
			// constraint, in which case the edge is already met and the first must NOT
			// be pulled in — pulling it can drag in a package that conflicts with the
			// already-selected one (e.g. va-driver-all's
			// "intel-media-va-driver | intel-media-va-driver-non-free" pulling the free
			// driver even though the non-free one was requested). Only the requested
			// seed and already-resolved packages (the seeds are in resolvedDeps from the
			// start) count as "selected"; the baseline is not visible to this repo-only
			// resolver.
			if hasOrEdgeStartingWith(cur.RequiresVer, depName) {
				if supplier, ok := alternativeSelectedBySomeSupplier(cur.RequiresVer, depName, selectedPackages(resolvedDeps)); ok {
					providerBacked = append(providerBacked, providerBackedDep{consumer: cur, dep: depName, provider: supplier})
					continue
				}
			}
			if resolvedPkg, seen := resolvedDeps[depName]; seen {
				// Dependency already resolved - check for version conflicts

				// Check if this is a direct dependency without constraints
				isDirect := hasDirectDependency(cur.Requires, depName)

				// Extract version constraints for this dependency from current package
				versionConstraints, hasVersionConstraint := extractVersionRequirement(cur.RequiresVer, depName)

				// If it's a direct dependency, ignore version constraints from alternatives
				if isDirect && hasVersionConstraint {
					// Filter out constraints that come from alternatives (keep only direct constraints)
					var directConstraints []VersionConstraint
					for _, constraint := range versionConstraints {
						// If constraint has alternatives, it's from an alternative requirement
						if constraint.Alternative == "" {
							directConstraints = append(directConstraints, constraint)
						}
					}
					versionConstraints = directConstraints
					hasVersionConstraint = len(directConstraints) > 0
				}

				if hasVersionConstraint {
					var requiredVer string
					var requiredDep string
					// Check if the already-resolved package satisfies the version constraints
					constraintsSatisfied := true
					for _, constraint := range versionConstraints {
						// Check if main package satisfies constraint
						mainSatisfied := false
						if constraint.Op != "" && constraint.Ver != "" {
							// Compare against the version resolvedPkg declares for depName
							// (its own Version, or its Provides: version when depName is a
							// virtual capability), not blindly resolvedPkg.Version.
							if ver, ok := versionForDependency(resolvedPkg, depName); ok {
								mainSatisfied = debVersionSatisfies(ver, constraint.Op, constraint.Ver)
							}
						}

						// If main package doesn't satisfy and we have alternatives, check them
						alternativeSatisfied := false
						if !mainSatisfied && constraint.Alternative != "" {
							alternatives := strings.Split(constraint.Alternative, "|")
							for _, altName := range alternatives {
								altName = strings.TrimSpace(altName)
								if _, altSeen := resolvedDeps[altName]; altSeen {
									// Alternative package is resolved, check if it satisfies (no version constraint for alternatives)
									alternativeSatisfied = true
									break
								}
							}
						}

						if !mainSatisfied && !alternativeSatisfied {
							constraintsSatisfied = false
							requiredVer = constraint.Ver
							requiredDep = depName
							break
						}
					}

					if !constraintsSatisfied {
						// Check if replacement is allowed - if current constraint has exact version (=)
						// and resolved package has different version, this is a conflict
						hasExactVersionConstraint := false
						for _, constraint := range versionConstraints {
							if constraint.Op == "=" {
								hasExactVersionConstraint = true
								break
							}
						}

						// Before throwing error, check if there's a higher priority candidate available
						// But only allow replacement if we don't have an exact version conflict
						candidates := findAllCandidates(depName, all)

						if len(candidates) > 0 && !hasExactVersionConstraint {
							// Find candidates that satisfy the version constraint
							var satisfyingCandidates []ospackage.PackageInfo
							for _, candidate := range candidates {
								candidateSatisfies := true
								for _, constraint := range versionConstraints {
									if constraint.Op != "" && constraint.Ver != "" {
										ver, ok := versionForDependency(candidate, depName)
										if !ok || !debVersionSatisfies(ver, constraint.Op, constraint.Ver) {
											candidateSatisfies = false
											break
										}
									}
								}
								if candidateSatisfies {
									satisfyingCandidates = append(satisfyingCandidates, candidate)
								}
							}

							if len(satisfyingCandidates) > 0 {
								// Pick the best candidate using the resolver
								newCandidate, err := resolveMultiCandidates(cur, depName, satisfyingCandidates)
								if err == nil {
									// The resolved package violates a version constraint
									// required by the current package. A candidate that
									// satisfies the constraint exists, so replace
									// unconditionally — constraint satisfaction takes
									// precedence over priority.
									log.Debugf("replacing %s_%s with constraint-satisfying version %s_%s (required by %s_%s)",
										resolvedPkg.Name, resolvedPkg.Version,
										newCandidate.Name, newCandidate.Version,
										cur.Name, cur.Version)

									// Remove old package from result and neededSet
									delete(neededSet, resolvedPkg.Name)
									for i, pkg := range result {
										if pkg.Name == resolvedPkg.Name && pkg.Version == resolvedPkg.Version {
											result = append(result[:i], result[i+1:]...)
											break
										}
									}

									// Rebind every alias of the removed package that the replacement
									// still supplies, and drop the rest so the removed package is no
									// longer treated as selected.
									for key, pkg := range resolvedDeps {
										if pkg.Name != resolvedPkg.Name || pkg.Version != resolvedPkg.Version {
											continue
										}
										if newCandidate.Name == key || providesName(newCandidate, key) {
											resolvedDeps[key] = newCandidate
										} else {
											delete(resolvedDeps, key)
										}
									}

									// A copy of the removed package that is still queued would be
									// selected later and make its replacement look redundant.
									queue = withoutPackage(queue, resolvedPkg)

									// Add new candidate to queue and resolvedDeps
									queue = append(queue, newCandidate)
									rememberResolvedDependency(resolvedDeps, depName, newCandidate)
									AddParentChildPair(cur, newCandidate, &parentChildPairs)
									continue
								}
							}
						}
						return nil, fmt.Errorf("conflicting package dependencies: %s_%s requires %s_%s, but %s_%s is already installed", cur.Name, cur.Version, requiredDep, requiredVer, resolvedPkg.Name, resolvedPkg.Version)
					}
				}
				continue
			}

			candidates := findAllCandidates(depName, all)
			// Look for an eligible provider first: building the selection snapshot
			// for the constraint check is only worth it when one exists.
			provider, ok := providedBySelectedHigherPriority(depName, candidates, resolvedDeps)
			if !ok && len(candidates) == 0 {
				provider, ok = selectedProviderOfBlocked(depName, all, resolvedDeps)
			}
			if ok {
				terms := unsatisfiedTermsStartingWith(cur.RequiresVer, depName, selectedPackages(resolvedDeps))
				if depConstraints, _ := extractVersionRequirement(firstAlternatives(terms), depName); !hasVersionOperator(depConstraints) {
					log.Debugf("dependency %s of %s_%s is provided by selected %s_%s from a higher-priority repository; not adding the lower-priority package of that name",
						depName, cur.Name, cur.Version, provider.Name, provider.Version)
					providerBacked = append(providerBacked, providerBackedDep{consumer: cur, dep: depName, provider: provider.Name})
					continue
				}
			}
			if len(candidates) >= 1 {
				// Pick the candidate using the resolver and add it to the queue
				chosenCandidate, err := resolveMultiCandidates(cur, depName, candidates)
				if err != nil {
					gotMissingPkg = true
					AddParentMissingChildPair(cur, depName+"(missing)", &parentChildPairs)
					log.Warnf("failed to resolve multiple candidates for dependency %q of package %q: %v", depName, cur.Name, err)
					continue
				}
				queue = append(queue, chosenCandidate)
				rememberResolvedDependency(resolvedDeps, depName, chosenCandidate) // Track resolved dependency
				AddParentChildPair(cur, chosenCandidate, &parentChildPairs)
				continue
			} else {
				// No candidates for primary dependency, check for alternatives
				versionConstraints, _ := extractVersionRequirement(cur.RequiresVer, depName)
				alternativeResolved := false
				for _, constraint := range versionConstraints {
					if constraint.Alternative != "" {
						alternatives := strings.Split(constraint.Alternative, "|")
						for _, altName := range alternatives {
							altName = strings.TrimSpace(altName)
							altCandidates := findAllCandidates(altName, all)
							if len(altCandidates) >= 1 {
								chosenCandidate, err := resolveMultiCandidates(cur, altName, altCandidates)
								if err == nil {
									log.Infof("Successfully resolved alternative %q version %q for missing dependency %q", altName, chosenCandidate.Version, depName)
									queue = append(queue, chosenCandidate)
									rememberResolvedDependency(resolvedDeps, altName, chosenCandidate) // Track resolved alternative dependency
									AddParentChildPair(cur, chosenCandidate, &parentChildPairs)
									alternativeResolved = true
									break
								} else {
									log.Warnf("Failed to resolve alternative %q for %q: %v", altName, depName, err)
								}
							}
						}
						if alternativeResolved {
							break
						}
					}
				}

				if !alternativeResolved {
					log.Warnf("no candidates found for dependency %q of package %q", depName, cur.Name)
					gotMissingPkg = true
					AddParentMissingChildPair(cur, depName+"(missing)", &parentChildPairs)
				}
				continue
			}
		}
	}

	if err := checkProviderBackedDeps(providerBacked, result); err != nil {
		return nil, err
	}

	// check missing dep and write report
	if gotMissingPkg {
		report := BuildDependencyChains(parentChildPairs)
		return nil, fmt.Errorf("one or more requested dependencies not found. See list in %s", report)
	}

	// Sort result by package name for determinism
	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})

	return result, nil
}

func getFullUrl(filePath string, baseUrl string) (string, error) {
	// Check if the file path is already a full URL
	if strings.HasPrefix(filePath, "http://") || strings.HasPrefix(filePath, "https://") {
		return filePath, nil
	}

	// A Filename field is a literal path, not an already-encoded URL path.
	// Some repositories (e.g. aptly) publish names containing a literal "%"
	// such as "pkg_1.0%2B1_all.deb"; apt percent-encodes the "%" when it
	// builds the request, so do the same or the server decodes "%2B" to "+"
	// and answers 404 for a file that is actually named with "%2B".
	filePath = strings.ReplaceAll(filePath, "%", "%25")

	// If not, construct the full URL using the base URL
	fullURL := fmt.Sprintf("%s/%s", strings.TrimSuffix(baseUrl, "/"), filePath)
	return fullURL, nil
}

// CompareDebianVersions compares two Debian version strings.
// Returns -1 if a < b, 0 if a == b, 1 if a > b.
func CompareDebianVersions(a, b string) (int, error) {
	// Empty-version handling: empty < any non-empty
	if a == "" && b == "" {
		return 0, nil
	}
	if a == "" {
		return -1, nil
	}
	if b == "" {
		return 1, nil
	}

	// Helper to split epoch
	splitEpoch := func(ver string) (epoch int, rest string) {
		parts := strings.SplitN(ver, ":", 2)
		if len(parts) == 2 {
			if _, err := fmt.Sscanf(parts[0], "%d", &epoch); err != nil {
				epoch = 0
			}
			rest = parts[1]
		} else {
			epoch = 0
			rest = ver
		}
		return
	}

	// Split upstream_version and debian_revision at last hyphen
	splitRevision := func(ver string) (upstream string, debian string) {
		if i := strings.LastIndex(ver, "-"); i >= 0 {
			return ver[:i], ver[i+1:]
		}
		return ver, ""
	}

	// nextSegment returns the next contiguous numeric or non-numeric segment.
	nextSegment := func(s string) (seg string, rest string, numeric bool) {
		if s == "" {
			return "", "", false
		}
		// numeric segment
		if s[0] >= '0' && s[0] <= '9' {
			i := 0
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			return s[:i], s[i:], true
		}
		// non-numeric segment
		i := 0
		for i < len(s) && (s[i] < '0' || s[i] > '9') {
			i++
		}
		return s[:i], s[i:], false
	}

	// Character ordering per Debian: '~' < end-of-string < letters < other characters.
	// This ordering is crucial for correct Debian version comparison, as defined in
	// Debian Policy Manual section 5.6.12 ("Version"). See:
	// https://www.debian.org/doc/debian-policy/ch-controlfields.html#version
	charOrder := func(r rune) int {
		if r == '~' {
			return -2
		}
		if r == 0 {
			return -1
		}
		if unicode.IsLetter(r) {
			return int(r)
		}
		return 0x100 + int(r)
	}

	// Compare two non-digit segments using Debian ordering
	compareNonDigitSegments := func(aSeg, bSeg string) int {
		ai, bi := 0, 0
		for {
			var ra, rb rune
			if ai < len(aSeg) {
				ra = rune(aSeg[ai])
			} else {
				ra = 0
			}
			if bi < len(bSeg) {
				rb = rune(bSeg[bi])
			} else {
				rb = 0
			}
			// both ended
			if ra == 0 && rb == 0 {
				return 0
			}
			if ra != rb {
				oa := charOrder(ra)
				ob := charOrder(rb)
				if oa < ob {
					return -1
				}
				return 1
			}
			ai++
			bi++
		}
	}

	// Compare numeric segments (as dpkg: strip leading zeros, compare length, then lexicographically)
	compareNumericSegments := func(aSeg, bSeg string) int {
		aTrim := strings.TrimLeft(aSeg, "0")
		bTrim := strings.TrimLeft(bSeg, "0")
		// treat empty as zero
		if aTrim == "" && bTrim == "" {
			return 0
		}
		if aTrim == "" {
			return -1
		}
		if bTrim == "" {
			return 1
		}
		// longer numeric (more digits) is greater
		if len(aTrim) > len(bTrim) {
			return 1
		}
		if len(aTrim) < len(bTrim) {
			return -1
		}
		// same length -> lexical compare works
		if aTrim > bTrim {
			return 1
		}
		if aTrim < bTrim {
			return -1
		}
		return 0
	}

	// Handle epoch
	epochA, restA := splitEpoch(a)
	epochB, restB := splitEpoch(b)
	if epochA < epochB {
		return -1, nil
	}
	if epochA > epochB {
		return 1, nil
	}

	// Split upstream and debian revisions
	upA, debA := splitRevision(restA)
	upB, debB := splitRevision(restB)

	// Compare iterative parts (used for upstream version and debian revision)
	compareParts := func(sa, sb string) int {
		for sa != "" || sb != "" {
			// Handle tilde first: '~' sorts before everything (including end-of-string)
			if (len(sa) > 0 && sa[0] == '~') || (len(sb) > 0 && sb[0] == '~') {
				if len(sa) > 0 && sa[0] == '~' && !(len(sb) > 0 && sb[0] == '~') {
					return -1
				}
				if len(sb) > 0 && sb[0] == '~' && !(len(sa) > 0 && sa[0] == '~') {
					return 1
				}
				// both have tilde: consume and continue
				if len(sa) > 0 && sa[0] == '~' && len(sb) > 0 && sb[0] == '~' {
					sa = sa[1:]
					sb = sb[1:]
					continue
				}
			}

			// After tilde handling, if either side is exhausted, the exhausted side is less
			if sa == "" && sb == "" {
				break
			}
			if sa == "" {
				return -1
			}
			if sb == "" {
				return 1
			}

			segA, restASeg, numA := nextSegment(sa)
			segB, restBSeg, numB := nextSegment(sb)

			// both empty segments -> continue
			if segA == "" && segB == "" {
				sa, sb = restASeg, restBSeg
				continue
			}

			// numeric vs non-numeric: numeric < non-numeric
			if numA != numB {
				if numA {
					return -1
				}
				return 1
			}

			// both numeric
			if numA && numB {
				if cmp := compareNumericSegments(segA, segB); cmp != 0 {
					return cmp
				}
			} else { // both non-numeric
				if cmp := compareNonDigitSegments(segA, segB); cmp != 0 {
					return cmp
				}
			}

			sa, sb = restASeg, restBSeg
		}
		return 0
	}

	// Compare upstream versions first, then debian revisions
	if cmp := compareParts(upA, upB); cmp != 0 {
		return cmp, nil
	}
	if cmp := compareParts(debA, debB); cmp != 0 {
		return cmp, nil
	}
	return 0, nil
}

// CleanDependencyName extracts the base package name from a complex dependency string.
// Handles version constraints, alternatives, and architecture qualifiers.
// Examples:
//
//	"libc6 (>= 2.34)" -> "libc6"
//	"python3 | python3-dev" -> "python3"
//	"gcc:amd64" -> "gcc"
func CleanDependencyName(dep string) string {
	depName := strings.TrimSpace(dep)

	// Handle alternatives (|) - take the first option
	if idx := strings.Index(depName, "|"); idx > 0 {
		depName = strings.TrimSpace(depName[:idx])
	}

	// Handle architecture qualifiers (:)
	if idx := strings.Index(depName, ":"); idx > 0 {
		depName = depName[:idx]
	}

	// Handle version constraints - remove everything from opening parenthesis
	if idx := strings.Index(depName, "("); idx > 0 {
		depName = strings.TrimSpace(depName[:idx])
	} else if idx := strings.Index(depName, " "); idx > 0 {
		// Handle cases where there's a space but no parentheses
		depName = depName[:idx]
	}

	return strings.TrimSpace(depName)
}

// compareVersions compares two Debian package versions
// Returns 1 if v1 > v2, -1 if v1 < v2, 0 if equal
func compareVersions(v1, v2 string) int {
	// Extract version from Debian package names like "acct_6.6.4-5+b1_amd64.deb"
	extractVersion := func(name string) string {
		parts := strings.Split(name, "_")
		if len(parts) >= 2 {
			return parts[1]
		}
		return name
	}
	ver1 := extractVersion(v1)
	ver2 := extractVersion(v2)
	cmp, _ := CompareDebianVersions(ver1, ver2)
	return cmp
}

func isKernelPackageRequest(want string) bool {
	for pattern := range KernelPackages {
		if pattern == want {
			return true
		}

		if !isGlobPattern(pattern) {
			continue
		}

		matched, err := path.Match(pattern, want)
		if err == nil && matched {
			return true
		}
	}

	return false
}

func stripEpoch(version string) string {
	if colonIdx := strings.Index(version, ":"); colonIdx != -1 {
		return version[colonIdx+1:]
	}
	return version
}

func matchesKernelVersion(candidateVersion string) bool {
	if KernelVersion == "" {
		return false
	}

	versionNoEpoch := stripEpoch(candidateVersion)
	if versionNoEpoch == KernelVersion {
		return true
	}

	if !strings.HasPrefix(versionNoEpoch, KernelVersion) {
		return false
	}

	if len(versionNoEpoch) == len(KernelVersion) {
		return true
	}

	nextChar := versionNoEpoch[len(KernelVersion)]
	return nextChar == '.' || nextChar == '-' || nextChar == '_' || nextChar == '+' || nextChar == '~'
}

func filterKernelCandidates(candidates []ospackage.PackageInfo) []ospackage.PackageInfo {
	var matched []ospackage.PackageInfo
	for _, candidate := range candidates {
		if matchesKernelVersion(candidate.Version) {
			matched = append(matched, candidate)
		}
	}
	return matched
}

// ResolvePackage finds the best matching package for a given package name
func ResolveTopPackageConflicts(want string, all []ospackage.PackageInfo) (ospackage.PackageInfo, bool) {
	log := logger.Logger()
	log.Debugf("ResolveTopPackageConflicts: Searching for package '%s' in %d available packages", want, len(all))

	var candidates []ospackage.PackageInfo
	isKernelPackage := isKernelPackageRequest(want)
	for _, pi := range all {
		// 1) exact name and version matched with .deb filenamae, e.g. acct_7.6.4-5+b1_amd64
		if debFileName(pi.URL) == want+".deb" {
			candidates = append(candidates, pi)
			break
		}
		// 2) exact name, e.g. acct
		if pi.Name == want {
			log.Debugf("  Found EXACT NAME candidate: %s (version: %s)", pi.Name, pi.Version)
			candidates = append(candidates, pi)
			continue
		}
		// 3) prefix by want-version ("acl-")
		if strings.HasPrefix(pi.Name, want+"-") {
			// Extract string after "-" and compare with pi.Version
			if dashIdx := strings.LastIndex(want, "-"); dashIdx != -1 {
				verStr := want[dashIdx+1:]
				if strings.Contains(pi.Version, verStr) {
					candidates = append(candidates, pi)
					continue
				}
			}
		}
		// 4) prefix by want.release ("acl-2.3.1-2.")
		if strings.HasPrefix(pi.Name, want+".") {
			suffix := strings.TrimPrefix(pi.Name, want+".") // e.g. "10" or "defs"
			if len(suffix) > 0 && suffix[0] >= '0' && suffix[0] <= '9' {
				// treat as versioned dotted-variant like python3.10
				candidates = append(candidates, pi)
				continue
			}
			// otherwise ignore dotted names like login.defs for want=login
		}
		// 5) Debian package format (packagename_version_arch.deb)
		if strings.HasPrefix(pi.Name, want+"_") {
			candidates = append(candidates, pi)
			continue
		}
		// 6) Match package_epoch:version format (e.g., qemu-system_3:9.1.0+git...)
		// The want string includes epoch, but the filename in the repo doesn't
		// Example: want="qemu-system_3:9.1.0+git...", pi.Version="3:9.1.0+git...", filename="qemu-system_9.1.0+git..."
		if strings.Contains(want, "_") && strings.Contains(want, ":") {
			parts := strings.SplitN(want, "_", 2)
			if len(parts) == 2 {
				pkgName := parts[0]
				wantVersion := parts[1]
				// Check if package name matches and version matches (with epoch)
				if pi.Name == pkgName && pi.Version == wantVersion {
					candidates = append(candidates, pi)
					continue
				}
			}
		}
		// 7) Match package_version format without epoch (e.g., intel-gsc_0.9.5-1ppa1~noble1)
		// The want string doesn't include epoch, but the package version might have it
		// Example: want="intel-gsc_0.9.5-1ppa1~noble1", pi.Version="0:0.9.5-1ppa1~noble1" or "0.9.5-1ppa1~noble1"
		if strings.Contains(want, "_") && !strings.Contains(want, ":") {
			parts := strings.SplitN(want, "_", 2)
			if len(parts) == 2 {
				pkgName := parts[0]
				wantVersion := parts[1]
				// Check if package name matches
				if pi.Name == pkgName {
					// Strip epoch from package version if present and compare
					piVersionNoEpoch := pi.Version
					if colonIdx := strings.Index(pi.Version, ":"); colonIdx != -1 {
						piVersionNoEpoch = pi.Version[colonIdx+1:]
					}
					if piVersionNoEpoch == wantVersion {
						candidates = append(candidates, pi)
						continue
					}
				}
			}
		}
		// 8) Match through Provides field (virtual packages or alternative names)
		// Example: want="mail-transport-agent", pi.Provides=["mail-transport-agent"]
		for _, provided := range pi.Provides {
			if provided == want {
				log.Debugf("  Found PROVIDES candidate: %s (version: %s, provides: %s)", pi.Name, pi.Version, provided)
				candidates = append(candidates, pi)
				break
			}
		}
	}

	log.Debugf("ResolveTopPackageConflicts: Found %d initial candidates for package '%s'", len(candidates), want)
	for i, candidate := range candidates {
		log.Debugf("  Candidate %d: %s (version: %s, provides: %v)", i+1, candidate.Name, candidate.Version, candidate.Provides)
	}

	if len(candidates) == 0 {
		log.Debugf("ResolveTopPackageConflicts: No candidates found for package '%s'", want)
		return ospackage.PackageInfo{}, false
	}

	// Filter out blocked packages (priority < 0) and prioritize exact name matches
	candidates = filterCandidatesWithTarget(candidates, want, isExactVersionRequest(want))
	log.Debugf("ResolveTopPackageConflicts: After priority filtering, %d candidates remain for package '%s'", len(candidates), want)
	for i, candidate := range candidates {
		log.Debugf("  Filtered candidate %d: %s (version: %s)", i+1, candidate.Name, candidate.Version)
	}
	if len(candidates) == 0 {
		return ospackage.PackageInfo{}, false
	}

	if isKernelPackage && KernelVersion != "" {
		candidates = filterKernelCandidates(candidates)
		if len(candidates) == 0 {
			return ospackage.PackageInfo{}, false
		}
	}

	// If we got an exact match in step (1), it's the only candidate
	if len(candidates) == 1 && (candidates[0].Name == want || candidates[0].Name == want+".deb") {
		log.Debugf("ResolveTopPackageConflicts: Selected exact match candidate: %s (version: %s)", candidates[0].Name, candidates[0].Version)
		return candidates[0], true
	}

	// Candidates already sorted by filterCandidatesByPriority
	log.Debugf("ResolveTopPackageConflicts: Selected best candidate: %s (version: %s) for package '%s'", candidates[0].Name, candidates[0].Version, want)
	return candidates[0], true
}

// isExactVersionRequest reports whether want names a version ("name_version",
// or a .deb file name): a pin that forbids the package does not apply to it.
func isExactVersionRequest(want string) bool {
	return strings.Contains(want, "_")
}

// ExpandKernelInstallNames replaces a glob kernel entry (for example
// linux-image-generic*) with the single newest matching package name from
// resolved, so the deb install step passes one concrete name to apt instead of
// a glob. apt would otherwise expand the glob against the shared local repo (and
// dependency resolution pulls every provider of the linux-image-generic virtual
// package), installing multiple kernels. Non-glob entries, and globs with no
// resolved match, pass through unchanged.
func ExpandKernelInstallNames(kernelPkgs []string, resolved []ospackage.PackageInfo) []string {
	var out []string
	for _, pkg := range kernelPkgs {
		if !isGlobPattern(pkg) {
			out = append(out, pkg)
			continue
		}
		var matches []ospackage.PackageInfo
		for _, r := range resolved {
			if ok, err := path.Match(pkg, r.Name); err == nil && ok {
				matches = append(matches, r)
			}
		}
		if len(matches) == 0 {
			out = append(out, pkg)
			continue
		}
		sort.Slice(matches, func(i, j int) bool {
			if c := compareVersions(matches[i].Version, matches[j].Version); c != 0 {
				return c > 0
			}
			return matches[i].Name < matches[j].Name
		})
		out = append(out, matches[0].Name)
	}
	return out
}

// ResolveWildcardPackageConflicts expands a wildcard request to the best package
// for each matched base package name.
func ResolveWildcardPackageConflicts(want string, all []ospackage.PackageInfo) ([]ospackage.PackageInfo, bool) {
	if !isGlobPattern(want) {
		pkg, found := ResolveTopPackageConflicts(want, all)
		if !found {
			return nil, false
		}
		return []ospackage.PackageInfo{pkg}, true
	}

	baseNames := make(map[string]struct{})
	for _, pi := range all {
		matched, err := path.Match(want, pi.Name)
		if err != nil || !matched {
			continue
		}
		baseNames[pi.Name] = struct{}{}
	}

	if len(baseNames) == 0 {
		return nil, false
	}

	var results []ospackage.PackageInfo
	for baseName := range baseNames {
		pkg, found := ResolveTopPackageConflicts(baseName, all)
		if found {
			results = append(results, pkg)
		}
	}

	if len(results) == 0 {
		return nil, false
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Name == results[j].Name {
			return compareVersions(results[i].Version, results[j].Version) > 0
		}
		return results[i].Name < results[j].Name
	})

	return results, true
}

// Helper function to find all candidates for a dependency
func findAllCandidates(depName string, all []ospackage.PackageInfo) []ospackage.PackageInfo {
	var candidates []ospackage.PackageInfo

	// First pass: look for exact name matches
	for _, pi := range all {
		if pi.Name == depName {
			candidates = append(candidates, pi)
		}
	}

	// If no direct matches found, search in Provides field
	if len(candidates) == 0 {
		for _, pi := range all {
			for _, provided := range pi.Provides {
				if provided == depName {
					candidates = append(candidates, pi)
				}
			}
		}
	}

	// Apply APT priority filtering and sorting with exact name preference
	filtered := filterCandidatesByPriorityWithTarget(candidates, depName)
	return filtered
}

// providerBackedDep records a dependency left unadded because a selected
// package provides it, so the final selection can be checked to still do so.
type providerBackedDep struct {
	consumer ospackage.PackageInfo
	dep      string
	provider string
}

// termsStartingWith returns the terms of reqVers whose first alternative is
// name. The dependency being resolved is that first alternative, so version
// constraints on name in a later alternative of an unrelated OR term do not
// apply to it.
func termsStartingWith(reqVers []string, name string) []string {
	var terms []string
	for _, term := range reqVers {
		if CleanDependencyName(strings.Split(term, "|")[0]) == name {
			terms = append(terms, term)
		}
	}
	return terms
}

// selectedPackages lists the distinct packages currently selected. Requested
// seeds are already part of resolved, and unlike a seed list it drops versions
// that a later replacement has removed.
func selectedPackages(resolved map[string]ospackage.PackageInfo) []ospackage.PackageInfo {
	seen := make(map[string]struct{}, len(resolved))
	var pkgs []ospackage.PackageInfo
	for _, pkg := range resolved {
		key := pkg.Name + "_" + pkg.Version
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		pkgs = append(pkgs, pkg)
	}
	return pkgs
}

// unsatisfiedTermsStartingWith is termsStartingWith without the OR terms that
// another selected package already satisfies (tried against each selected
// supplier, so the outcome does not depend on map order): their version
// constraints on name no longer restrict what may supply it.
func unsatisfiedTermsStartingWith(reqVers []string, name string, selected []ospackage.PackageInfo) []string {
	var terms []string
	for _, term := range termsStartingWith(reqVers, name) {
		if !edgeSatisfiedBySomeSupplier(term, name, selected) {
			terms = append(terms, term)
		}
	}
	return terms
}

// firstAlternatives keeps only the first alternative of each OR term: that is
// the one naming the dependency being resolved, so a later alternative that
// repeats the name does not add constraints to it.
func firstAlternatives(terms []string) []string {
	firsts := make([]string, len(terms))
	for i, term := range terms {
		firsts[i] = strings.TrimSpace(strings.Split(term, "|")[0])
	}
	return firsts
}

// hasVersionOperator reports whether any constraint carries a version
// operator; alternative-only entries ("a | b") do not.
func hasVersionOperator(constraints []VersionConstraint) bool {
	for _, c := range constraints {
		if c.Op != "" {
			return true
		}
	}
	return false
}

// providedBySelectedHigherPriority reports whether depName, an unversioned
// dependency with real packages of that name among candidates, is already
// provided by a selected package from a repository ranked strictly above every
// one of those real packages, and returns that provider. apt satisfies the
// dependency through that provider; pulling in the lower-ranked real package
// instead would force versions the higher-ranked package set cannot satisfy.
func providedBySelectedHigherPriority(depName string, candidates []ospackage.PackageInfo, selected map[string]ospackage.PackageInfo) (ospackage.PackageInfo, bool) {
	if len(candidates) == 0 || candidates[0].Name != depName {
		return ospackage.PackageInfo{}, false
	}
	best := packagePriority(candidates[0])
	for _, c := range candidates[1:] {
		if p := packagePriority(c); p > best {
			best = p
		}
	}
	for _, sel := range selected {
		if sel.Name == depName || packagePriority(sel) <= best {
			continue
		}
		if providesName(sel, depName) {
			return sel, true
		}
	}
	return ospackage.PackageInfo{}, false
}

// selectedProviderOfBlocked handles a dependency whose only real packages are
// all forbidden by a pin (priority < 0), so none is a candidate: apt never
// installs them, and a selected package providing the name satisfies it.
func selectedProviderOfBlocked(depName string, all []ospackage.PackageInfo, selected map[string]ospackage.PackageInfo) (ospackage.PackageInfo, bool) {
	blocked := false
	for _, pkg := range all {
		if pkg.Name == depName {
			if !shouldBlockPackage(pkg) {
				return ospackage.PackageInfo{}, false
			}
			blocked = true
		}
	}
	if !blocked {
		return ospackage.PackageInfo{}, false
	}
	for _, sel := range selected {
		if sel.Name != depName && providesName(sel, depName) {
			return sel, true
		}
	}
	return ospackage.PackageInfo{}, false
}

// providesName reports whether pkg lists name in its Provides.
func providesName(pkg ospackage.PackageInfo, name string) bool {
	for _, provided := range pkg.Provides {
		if CleanDependencyName(provided) == name {
			return true
		}
	}
	return false
}

// hasOrEdgeStartingWith reports whether reqVers has an OR term whose first
// alternative is name.
func hasOrEdgeStartingWith(reqVers []string, name string) bool {
	for _, term := range termsStartingWith(reqVers, name) {
		if strings.Contains(term, "|") {
			return true
		}
	}
	return false
}

// alternativeSelectedBySomeSupplier reports whether every OR edge of reqVers
// that starts with dep is already met by another alternative in selected, each
// selected package being tried as the supplier so the answer does not depend on
// map order, and returns the name of a package that met the first edge. A bare
// term naming dep is mandatory and never skipped, as in alternativeAlreadySelected.
func alternativeSelectedBySomeSupplier(reqVers []string, dep string, selected []ospackage.PackageInfo) (string, bool) {
	supplierName := ""
	for _, term := range termsStartingWith(reqVers, dep) {
		if !strings.Contains(term, "|") {
			return "", false
		}
		name, ok := edgeSupplier(term, dep, selected)
		if !ok {
			return "", false
		}
		if supplierName == "" {
			supplierName = name
		}
	}
	return supplierName, supplierName != ""
}

// withoutPackage returns queue without the entries equal to pkg by name and version.
func withoutPackage(queue []ospackage.PackageInfo, pkg ospackage.PackageInfo) []ospackage.PackageInfo {
	kept := queue[:0:0]
	for _, q := range queue {
		if q.Name != pkg.Name || q.Version != pkg.Version {
			kept = append(kept, q)
		}
	}
	return kept
}

// edgeSatisfiedBySomeSupplier reports whether one OR edge is met when each
// package in final is tried in turn as the supplier of its other alternatives,
// so a name supplied at several versions does not depend on package order.
func edgeSatisfiedBySomeSupplier(edge, dep string, final []ospackage.PackageInfo) bool {
	_, ok := edgeSupplier(edge, dep, final)
	return ok
}

// edgeSupplier is edgeSatisfiedBySomeSupplier that also returns the name of the
// package that meets the edge.
func edgeSupplier(edge, dep string, final []ospackage.PackageInfo) (string, bool) {
	for _, pkg := range final {
		supplier := func(name string) (string, bool) {
			if pkg.Name == name {
				return pkg.Version, true
			}
			if providesName(pkg, name) {
				v, _ := versionForDependency(pkg, name)
				return v, true
			}
			return "", false
		}
		if alternativeAlreadySelected([]string{edge}, dep, supplier) {
			return pkg.Name, true
		}
	}
	return "", false
}

// allTermsSatisfiedByFinal reports whether every term of reqVers that starts
// with dep is met by the final selection: either dep itself (checked against
// its version constraint at each selected supplier) or, for an OR term, one of
// its other alternatives. Without any such term, dep is taken as unversioned.
func allTermsSatisfiedByFinal(reqVers []string, dep string, final []ospackage.PackageInfo) bool {
	terms := termsStartingWith(reqVers, dep)
	if len(terms) == 0 {
		// No raw terms (a package listing only Requires): dep is unversioned.
		terms = []string{dep}
	}
	for _, term := range terms {
		if !firstAlternativeSatisfiedByFinal(term, final) && !edgeSatisfiedBySomeSupplier(term, dep, final) {
			return false
		}
	}
	return true
}

// firstAlternativeSatisfiedByFinal reports whether some selected package
// supplies the first alternative of term at a version meeting its constraint.
// A supplier whose version is unknown only meets an unversioned alternative.
func firstAlternativeSatisfiedByFinal(term string, final []ospackage.PackageInfo) bool {
	name, op, ver := splitAltNameConstraint(strings.Split(term, "|")[0])
	if name == "" {
		return false
	}
	for _, pkg := range final {
		supplied, ok := pkg.Version, pkg.Name == name
		if !ok && providesName(pkg, name) {
			supplied, _ = versionForDependency(pkg, name)
			ok = true
		}
		if !ok {
			continue
		}
		if op == "" || ver == "" || (supplied != "" && debVersionSatisfies(supplied, op, ver)) {
			return true
		}
	}
	return false
}

// checkProviderBackedDeps fails when a dependency left unadded because a
// selected package provided it is no longer satisfied by the final selection.
// Records whose consumer was replaced are skipped (the replacement's own
// dependencies were traversed). A dependency counts as satisfied when a final
// package is named dep or provides it, or when another alternative of its OR
// term is selected, as apt would accept.
func checkProviderBackedDeps(deps []providerBackedDep, final []ospackage.PackageInfo) error {
	for _, d := range deps {
		consumerSelected := false
		for _, pkg := range final {
			if pkg.Name == d.consumer.Name && pkg.Version == d.consumer.Version {
				consumerSelected = true
				break
			}
		}
		if !consumerSelected {
			continue
		}
		if allTermsSatisfiedByFinal(d.consumer.RequiresVer, d.dep, final) {
			continue
		}
		terms := termsStartingWith(d.consumer.RequiresVer, d.dep)
		if len(terms) == 0 {
			terms = []string{d.dep}
		}
		return fmt.Errorf("%s_%s requires %q, which was met by %s but is not met by the final selection",
			d.consumer.Name, d.consumer.Version, strings.Join(terms, "; "), d.provider)
	}
	return nil
}

func rememberResolvedDependency(resolvedDeps map[string]ospackage.PackageInfo, key string, pkg ospackage.PackageInfo) {
	if key != "" {
		resolvedDeps[key] = pkg
	}
	resolvedDeps[pkg.Name] = pkg
}

// Helper function to resolve multiple candidates by picking the last one
// extractRepoBase extracts the Debian repo base URL (everything up to /pool/)
func extractRepoBase(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}

	// Split path by "/pool/"
	parts := strings.SplitN(u.Path, "/pool/", 2)
	if len(parts) < 2 {
		return "", fmt.Errorf("URL does not contain /pool/: %s", rawURL)
	}

	// Rebuild base URL: scheme + host + prefix before /pool/ (without trailing slash)
	base := fmt.Sprintf("%s://%s%s", u.Scheme, u.Host, parts[0])
	return base, nil
}

// alternativeAlreadySelected reports whether the OR-dependency edge whose first
// (default) alternative is depName has any OTHER alternative that is already
// selected AND satisfies that alternative's version constraint. It scans the raw
// Depends terms (reqVers) for the term whose first "|"-alternative cleans to
// depName, then checks every remaining alternative of that term. selectedVersion
// returns the version chosen for a name and whether it is selected at all (an
// empty version means "selected but concrete version unknown"). A versioned
// alternative counts as satisfied only when the selected version is known and
// meets the constraint; an unversioned alternative is satisfied by mere presence.
// Single-alternative terms and terms belonging to a different edge are ignored.
// This implements apt's rule that an already-installed/selected alternative
// satisfies the edge, so the first alternative should not be pulled in.
func alternativeAlreadySelected(reqVers []string, depName string, selectedVersion func(string) (string, bool)) bool {
	edgeFound := false
	for _, reqVer := range reqVers {
		alts := strings.Split(reqVer, "|")
		if len(alts) < 2 {
			// A bare (non-OR) term naming depName is a mandatory direct dependency —
			// e.g. "Depends: a, a | b" — so depName must be pulled regardless of any
			// satisfied OR edge that happens to share it as a first alternative.
			if CleanDependencyName(alts[0]) == depName {
				return false
			}
			continue // an unrelated non-OR term
		}
		if CleanDependencyName(alts[0]) != depName {
			continue // a different dependency edge
		}
		edgeFound = true
		// depName is THIS edge's first alternative, so pulling it satisfies this edge.
		// Distinct edges can share the same first alternative (e.g. "a | b, a | c"); the
		// first is skippable only if EVERY such edge is already met by another selected
		// alternative — otherwise depName is still needed to satisfy the unmet edge.
		if !edgeSatisfiedByOtherAlternative(alts[1:], selectedVersion) {
			return false
		}
	}
	return edgeFound
}

// edgeSatisfiedByOtherAlternative reports whether any of an OR-edge's non-first
// alternatives is already selected and (when the alternative is versioned) meets
// its version constraint. An unknown selected version is treated conservatively as
// NOT satisfying, so the first alternative is still taken.
func edgeSatisfiedByOtherAlternative(alts []string, selectedVersion func(string) (string, bool)) bool {
	for _, alt := range alts {
		name, op, ver := splitAltNameConstraint(alt)
		if name == "" {
			continue
		}
		selVer, ok := selectedVersion(name)
		if !ok {
			continue // this alternative is not selected
		}
		if op == "" || ver == "" {
			return true // unversioned alternative: presence satisfies it
		}
		if selVer != "" && debVersionSatisfies(selVer, op, ver) {
			return true
		}
	}
	return false
}

// splitAltNameConstraint parses one OR-dependency alternative ("e2fsprogs (<< 1.45)")
// into its package name and optional version constraint. It returns an empty name
// for an unparseable/empty alternative, and empty op/ver when the alternative
// carries no version constraint.
func splitAltNameConstraint(alt string) (name, op, ver string) {
	name = CleanDependencyName(alt)
	if name == "" {
		return "", "", ""
	}
	open := strings.Index(alt, "(")
	if open == -1 {
		return name, "", ""
	}
	rel := strings.Index(alt[open:], ")")
	if rel == -1 {
		return name, "", ""
	}
	fields := strings.Fields(alt[open+1 : open+rel])
	switch len(fields) {
	case 2:
		return name, fields[0], fields[1]
	case 1:
		// Compact relation such as "=2" or ">=1.0".
		n := 0
		for n < len(fields[0]) && strings.ContainsRune("<>=", rune(fields[0][n])) {
			n++
		}
		if n > 0 && n < len(fields[0]) {
			return name, fields[0][:n], fields[0][n:]
		}
	}
	return name, "", ""
}

// debVersionSatisfies reports whether candidate satisfies the Debian version
// relation "op ver" (e.g. ">= 1.2", "<< 3"). An unrecognized operator or an
// uncomparable version pair is treated as not satisfied.
func debVersionSatisfies(candidate, op, ver string) bool {
	cmp, err := CompareDebianVersions(candidate, ver)
	if err != nil {
		return false
	}
	switch op {
	case "<<", "<":
		return cmp < 0
	case "<=":
		return cmp <= 0
	case "=", "==":
		return cmp == 0
	case ">=":
		return cmp >= 0
	case ">>", ">":
		return cmp > 0
	}
	return false
}

// versionForDependency returns the version of pkg to check against a
// constraint on depName, and whether a usable version exists at all: pkg's
// own Version when depName is pkg's real name, or the version pkg's
// Provides: line declares for depName when depName is a virtual capability
// pkg only provides (e.g. libqt6core6t64 declares "Provides: qt6-base-abi (=
// 6.4.2)" at a different version than its own package Version).
//
// Returns ok=false when pkg provides depName with no version at all (e.g.
// "Provides: foo") — per Debian policy an unversioned Provides never
// satisfies a versioned dependency, so callers must treat this as
// unsatisfied rather than falling back to pkg's own, unrelated Version.
func versionForDependency(pkg ospackage.PackageInfo, depName string) (string, bool) {
	if pkg.Name == depName {
		return pkg.Version, true
	}
	if constraints, ok := extractVersionRequirement(pkg.ProvidesVer, depName); ok {
		for _, c := range constraints {
			if c.Ver != "" {
				return c.Ver, true
			}
		}
	}
	return "", false
}

// hasDirectDependency checks if a dependency appears as a direct requirement (not in alternatives)
func hasDirectDependency(requires []string, depName string) bool {
	for _, req := range requires {
		cleanReq := CleanDependencyName(req)
		if cleanReq == depName {
			return true
		}
	}
	return false
}

func extractVersionRequirement(reqVers []string, depName string) ([]VersionConstraint, bool) {
	var constraints []VersionConstraint
	found := false

	for _, reqVer := range reqVers {
		reqVer = strings.TrimSpace(reqVer)

		// Handle alternatives (|) - check if our depName is in any of the alternatives
		alternatives := strings.Split(reqVer, "|")
		for i, alt := range alternatives {
			alt = strings.TrimSpace(alt)

			// Check if this alternative starts with the dependency name we're looking for
			cleanReqName := CleanDependencyName(alt)
			if cleanReqName != depName {
				continue // Skip to next alternative
			}

			// Found our dependency in this alternative, now extract version constraints
			// Find all version constraints inside parentheses (can be multiple separated by commas)
			if idx := strings.Index(alt, "("); idx != -1 {
				verConstraint := alt[idx+1:]
				if idx2 := strings.Index(verConstraint, ")"); idx2 != -1 {
					verConstraint = verConstraint[:idx2]
				}

				// Handle multiple constraints separated by commas
				constraintParts := strings.Split(verConstraint, ",")
				for _, constraintPart := range constraintParts {
					constraintPart = strings.TrimSpace(constraintPart)
					// Split into operator and version
					parts := strings.Fields(constraintPart)

					// Handle both ">> 1.2.3" and ">>1.2.3" formats
					var op, ver string
					if len(parts) == 2 {
						op, ver = parts[0], parts[1]
					} else if len(parts) == 1 {
						// Try to extract operator from the beginning
						part := parts[0]
						// Check for two-character operators first (<<, >>, >=, <=)
						if len(part) >= 2 {
							prefix := part[:2]
							if prefix == "<<" || prefix == ">>" || prefix == ">=" || prefix == "<=" {
								op = prefix
								ver = part[2:]
							} else if part[0] == '<' || part[0] == '>' || part[0] == '=' {
								// Single-character operator
								op = string(part[0])
								ver = part[1:]
							}
						} else if len(part) >= 1 && (part[0] == '<' || part[0] == '>' || part[0] == '=') {
							op = string(part[0])
							ver = part[1:]
						}
					}

					if op != "" && ver != "" {
						// Collect alternative package names (all alternatives except the current one)
						var altNames []string
						for j, altPkg := range alternatives {
							if j != i {
								altNames = append(altNames, strings.TrimSpace(CleanDependencyName(altPkg)))
							}
						}
						constraint := VersionConstraint{
							Op:          op,
							Ver:         ver,
							Alternative: strings.Join(altNames, "|"),
						}
						constraints = append(constraints, constraint)
						found = true
					}
				}
			} else {
				// No version constraint, but we have alternatives
				if len(alternatives) > 1 {
					// Collect alternative package names (all alternatives except the current one)
					var altNames []string
					for j, altPkg := range alternatives {
						if j != i {
							altNames = append(altNames, strings.TrimSpace(CleanDependencyName(altPkg)))
						}
					}
					constraint := VersionConstraint{
						Alternative: strings.Join(altNames, "|"),
					}
					constraints = append(constraints, constraint)
				}
			}

			// If we found the dependency but no version constraint, still mark as found
			if !found {
				found = true
			}
		}
	}

	return constraints, found
}

// matchesRepoBase checks if candidateBase matches any of the parent repo bases
func matchesRepoBase(parentBase []string, candidateBase string) bool {
	for _, pBase := range parentBase {
		if candidateBase == pBase {
			return true
		}
	}
	return false
}

func resolveMultiCandidates(parentPkg ospackage.PackageInfo, depName string, candidates []ospackage.PackageInfo) (ospackage.PackageInfo, error) {
	// Filter out blocked packages (priority < 0) first
	// All candidates should have the same name here, so no need for target-aware filtering
	candidates = filterCandidatesByPriority(candidates)
	if len(candidates) == 0 {
		return ospackage.PackageInfo{}, fmt.Errorf("all candidates are blocked by negative priority")
	}

	parent, err := extractRepoBase(parentPkg.URL)
	if err != nil {
		return ospackage.PackageInfo{}, fmt.Errorf("failed to extract repo base from parent package URL: %w", err)
	}
	// Extract parent repo base and handle potential multiple repo configurations
	var imageBase []string
	if len(RepoCfgs) > 0 {
		for _, repocfg := range RepoCfgs {
			if repocfg.PkgPrefix != "" {
				imageBase = append(imageBase, repocfg.PkgPrefix)
			}
		}
	}
	if len(imageBase) == 0 && RepoCfg.PkgPrefix != "" {
		imageBase = append(imageBase, RepoCfg.PkgPrefix)
	}

	var parentBase []string
	// check if parent part of base
	if matchesRepoBase(imageBase, parent) {
		parentBase = imageBase
	} else {
		parentBase = []string{parent}
	}

	/////////////////////////////////////
	//A: if version is specified
	/////////////////////////////////////
	// depName is the dependency actually being resolved, which may be a virtual
	// name none of the candidates are named after (they only Provides: it), so
	// it's passed in rather than inferred from candidates[0].Name.
	var versionConstraints []VersionConstraint
	hasVersionConstraint := false
	if len(candidates) > 0 {
		isDirect := hasDirectDependency(parentPkg.Requires, depName)

		versionConstraints, hasVersionConstraint = extractVersionRequirement(parentPkg.RequiresVer, depName)

		// If it's a direct dependency, ignore version constraints from alternatives
		if isDirect && hasVersionConstraint {
			var directConstraints []VersionConstraint
			for _, constraint := range versionConstraints {
				if constraint.Alternative == "" {
					directConstraints = append(directConstraints, constraint)
				}
			}
			versionConstraints = directConstraints
			hasVersionConstraint = len(directConstraints) > 0
		}
	}

	if hasVersionConstraint {
		// First pass: look for candidates from the same repo that meet version constraint
		var sameRepoMatches []ospackage.PackageInfo
		var otherRepoMatches []ospackage.PackageInfo

		for _, candidate := range candidates {
			candidateBase, err := extractRepoBase(candidate.URL)
			if err != nil {
				continue
			}

			// Check if all version constraints are satisfied
			allConstraintsSatisfied := true
			for _, constraint := range versionConstraints {
				// Check if main package (candidate) satisfies constraint
				mainSatisfied := false
				if constraint.Op != "" && constraint.Ver != "" {
					// Compare against the version the candidate declares for depName
					// (its own Version, or its Provides: version when depName is a
					// virtual capability), not blindly candidate.Version.
					if ver, ok := versionForDependency(candidate, depName); ok {
						mainSatisfied = debVersionSatisfies(ver, constraint.Op, constraint.Ver)
					}
				} else {
					// No version constraint, satisfied by default
					mainSatisfied = true
				}

				// If main package doesn't satisfy and we have alternatives, check if this is acceptable
				// In candidate selection, we should NOT mark alternatives as satisfied automatically
				// since we're evaluating the specific candidate for the main package
				alternativeSatisfied := false

				if !mainSatisfied && !alternativeSatisfied {
					allConstraintsSatisfied = false
					break
				}
			}

			if allConstraintsSatisfied {
				// if candidateBase == parentBase {
				if matchesRepoBase(parentBase, candidateBase) {
					sameRepoMatches = append(sameRepoMatches, candidate)
				} else {
					otherRepoMatches = append(otherRepoMatches, candidate)
				}
			}
		}

		// Compare using APT priority behavior rules between sameRepoMatches[0] and otherRepoMatches[0]
		if len(sameRepoMatches) > 0 && len(otherRepoMatches) > 0 {
			// Apply APT priority behavior comparison
			if comparePriorityBehavior(sameRepoMatches[0], otherRepoMatches[0]) {
				return sameRepoMatches[0], nil
			} else {
				return otherRepoMatches[0], nil
			}
		}

		// Priority 1: return first match from same repo (if only sameRepo has matches)
		if len(sameRepoMatches) > 0 {
			return sameRepoMatches[0], nil
		}

		// Priority 2: return first match from other repos (if only otherRepo has matches)
		if len(otherRepoMatches) > 0 {
			return otherRepoMatches[0], nil
		}

		constraintStr := ""
		for i, vc := range versionConstraints {
			if i > 0 {
				constraintStr += ", "
			}
			constraintStr += vc.Op + vc.Ver
		}
		return ospackage.PackageInfo{}, fmt.Errorf("no candidates satisfy version constraints: %s", constraintStr)
	}

	/////////////////////////////////////
	// B: if version is not specified
	//////////////////////////////////////

	// Check for empty candidates list
	if len(candidates) == 0 {
		return ospackage.PackageInfo{}, fmt.Errorf("no candidates provided for selection")
	}

	// If only one candidate, return it
	if len(candidates) == 1 {
		return candidates[0], nil
	}

	// Rule 1: find all candidates with the same base URL and candidates from other repos
	var sameBaseCandidates []ospackage.PackageInfo
	var otherBaseCandidates []ospackage.PackageInfo
	for _, candidate := range candidates {
		candidateBase, err := extractRepoBase(candidate.URL)
		if err != nil {
			continue
		}
		// if candidateBase == parentBase {
		if matchesRepoBase(parentBase, candidateBase) {
			sameBaseCandidates = append(sameBaseCandidates, candidate)
		} else {
			otherBaseCandidates = append(otherBaseCandidates, candidate)
		}
	}

	// Compare using APT priority behavior rules between same base and other base candidates
	if len(sameBaseCandidates) > 0 && len(otherBaseCandidates) > 0 {
		// Apply APT priority behavior comparison
		if comparePriorityBehavior(sameBaseCandidates[0], otherBaseCandidates[0]) {
			return sameBaseCandidates[0], nil
		} else {
			return otherBaseCandidates[0], nil
		}
	}

	// If we only have candidates with the same base URL, return the first (latest) one
	if len(sameBaseCandidates) > 0 {
		return sameBaseCandidates[0], nil
	}

	// If we only have candidates from other repos, return the first (latest) one
	if len(otherBaseCandidates) > 0 {
		return otherBaseCandidates[0], nil
	}

	// Fallback: return first candidate if no categorization worked
	return candidates[0], nil
}

// versionPrefixRequestRe matches a "name_version*" request: the preferred
// version of name that starts with version, as apt reads "name=version*".
// Debian package names cannot contain "_", so the request is never a glob over
// package names.
var versionPrefixRequestRe = regexp.MustCompile(`^([a-z0-9][a-z0-9+.-]+)_([^*_]+)\*$`)

// splitVersionPrefixRequest returns the package name and version prefix of a
// "name_version*" request.
func splitVersionPrefixRequest(want string) (string, string, bool) {
	m := versionPrefixRequestRe.FindStringSubmatch(want)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// versionHasPrefix reports whether version matches a "name_version*" prefix. A
// prefix with an epoch ("1:1.0") matches that epoch only, an absent epoch
// counting as 0; a prefix without one is compared with the version's epoch
// removed.
func versionHasPrefix(version, prefix string) bool {
	if epoch, rest, ok := strings.Cut(prefix, ":"); ok {
		vEpoch, vRest, hasEpoch := strings.Cut(version, ":")
		if !hasEpoch {
			vEpoch, vRest = "0", version
		}
		return vEpoch == epoch && strings.HasPrefix(vRest, rest)
	}
	return strings.HasPrefix(stripEpoch(version), prefix)
}

// resolveVersionPrefix returns the preferred version of name whose version
// starts with prefix (see versionHasPrefix): highest priority first, then newest.
func resolveVersionPrefix(name, prefix string, all []ospackage.PackageInfo) (ospackage.PackageInfo, bool) {
	var candidates []ospackage.PackageInfo
	for _, pi := range all {
		if pi.Name == name && versionHasPrefix(pi.Version, prefix) {
			candidates = append(candidates, pi)
		}
	}
	candidates = filterCandidatesByPriorityWithTarget(candidates, name)
	if len(candidates) == 0 {
		return ospackage.PackageInfo{}, false
	}
	return candidates[0], true
}

// PinVersionPrefixRequests replaces each "name_version*" entry of pkgs with
// the exact "name_version" resolved for it, so the install step (and an
// installer ISO, which installs from the saved template) installs that version
// instead of matching the prefix again. Other entries are returned unchanged.
func PinVersionPrefixRequests(pkgs []string, resolved []ospackage.PackageInfo) []string {
	out := make([]string, 0, len(pkgs))
	for _, pkg := range pkgs {
		name, prefix, ok := splitVersionPrefixRequest(pkg)
		if !ok {
			out = append(out, pkg)
			continue
		}
		if pi, found := resolveVersionPrefix(name, prefix, resolved); found {
			pkg = pi.Name + "_" + pi.Version
		}
		out = append(out, pkg)
	}
	return out
}
