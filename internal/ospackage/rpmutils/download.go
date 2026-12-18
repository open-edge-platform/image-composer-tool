package rpmutils

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/dotfilter"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/pkgfetcher"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/pkgsorter"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/runctx"
)

// repoConfig holds .repo file values
type RepoConfig struct {
	Section      string // raw section header
	Name         string // human-readable name from name=
	URL          string
	Path         string
	GPGCheck     bool
	RepoGPGCheck bool
	Enabled      bool
	GPGKey       string
}

// repoOrigin associates a repository's actual package-download base URL with
// the raw GPG key value(s) configured for it (each entry may be a real key
// URL or the "[trusted=yes]" sentinel). ValidateOrigins uses it to scope a
// repository's "[trusted=yes]" opt-out to only the RPMs that were actually
// downloaded from that repository, instead of applying it to every
// downloaded RPM regardless of where it came from.
type repoOrigin struct {
	baseURL string
	keys    []string
}

var (
	RepoCfg        RepoConfig
	GzHref         string
	UserRepo       []config.PackageRepository
	Dist           string
	KernelVersion  string
	KernelPackages = make(map[string]struct{})

	isRPMPackageCacheOutdatedFunc = isRPMPackageCacheOutdated
	clearRPMMetadataCacheFunc     = clearRPMMetadataCache

	// localRepoOrigins is populated by LocalUserPackages with the actual URL
	// each Path-based user repository's packages were served (and therefore
	// downloaded) from. That URL is generated fresh on every call — e.g. an
	// ephemeral local HTTP server — so it cannot be reconstructed from
	// UserRepo alone the way a remote repository's own configured URL can.
	localRepoOrigins []repoOrigin
)

// repoRawKeys merges a repository's single PKey and PKeys list into one
// ordered slice of raw GPG key values (URLs or the "[trusted=yes]" sentinel).
func repoRawKeys(pkey string, pkeys []string) []string {
	var keys []string
	if pkey != "" {
		keys = append(keys, splitGPGKeyURLs(pkey)...)
	}
	keys = append(keys, pkeys...)
	return keys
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

func Packages() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()
	log.Infof("fetching packages from %s", RepoCfg.URL)

	packages, err := ParseRepositoryMetadata(RepoCfg.URL, GzHref, nil)
	if err != nil {
		log.Errorf("parsing primary.xml.gz failed: %v", err)
		return nil, err
	}

	log.Infof("found %d packages in rpm repo", len(packages))
	return packages, nil
}

func LocalUserPackages() ([]ospackage.PackageInfo, func(), error) {
	log := logger.Logger()
	log.Infof("fetching packages from local user package list")

	localRepoOrigins = nil

	var allLocalPackages []ospackage.PackageInfo
	var cleanups []func()
	combinedCleanup := func() {
		for _, fn := range cleanups {
			fn()
		}
	}

	for i, repo := range UserRepo {
		repoPath := repo.Path
		if repoPath == "" {
			if len(repo.Packages) == 0 {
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
			return nil, nil, fmt.Errorf("failed to prepare local RPM repository source path %s: %w", repoPath, err)
		}

		repoName := fmt.Sprintf("rpmlocrepo%d", i+1)
		var repoURL string

		// Check if it's already a proper repository with repodata metadata
		repoMetaDataPath := filepath.Join(repoPath, "repodata/repomd.xml")
		if _, err := os.Stat(repoMetaDataPath); err != nil {
			if os.IsNotExist(err) {
				// Not a proper repo - copy RPMs, generate metadata, and serve over HTTP
				_, tempURL, cleanup, err := CreateTemporaryRepository(repoPath, repoName)
				if err != nil {
					combinedCleanup()
					return nil, nil, fmt.Errorf("failed to create temporary RPM repository for %s: %w", repoPath, err)
				}
				cleanups = append(cleanups, cleanup)
				repoURL = tempURL
			} else {
				combinedCleanup()
				return nil, nil, fmt.Errorf("failed to access local RPM repository metadata %s: %w", repoMetaDataPath, err)
			}
		} else {
			// Already a proper repo - serve it directly over HTTP
			tempURL, serverCleanup, err := network.ServeRepositoryHTTP(repoPath)
			if err != nil {
				combinedCleanup()
				return nil, nil, fmt.Errorf("failed to serve local RPM repository %s via HTTP: %w", repoPath, err)
			}
			cleanups = append(cleanups, serverCleanup)
			repoURL = tempURL
		}

		localRepoOrigins = append(localRepoOrigins, repoOrigin{
			baseURL: repoURL,
			keys:    repoRawKeys(repo.PKey, repo.PKeys),
		})

		repomdURL := repoURL + "/repodata/repomd.xml"
		primaryXmlURL, err := FetchPrimaryURL(repomdURL)
		if err != nil {
			combinedCleanup()
			return nil, nil, fmt.Errorf("fetching primary XML URL from %s failed: %w", repomdURL, err)
		}

		localPkgs, err := ParseRepositoryMetadata(repoURL, primaryXmlURL, repo.AllowPackages)
		if err != nil {
			combinedCleanup()
			return nil, nil, fmt.Errorf("parsing local RPM repository %s failed: %w", repoPath, err)
		}
		allLocalPackages = append(allLocalPackages, localPkgs...)
	}

	return allLocalPackages, combinedCleanup, nil
}

func UserPackages() ([]ospackage.PackageInfo, error) {
	log := logger.Logger()
	log.Infof("fetching packages from %s", "user package list")

	repoList := make([]struct {
		id            string
		codename      string
		url           string
		path          string
		pkey          string
		pkeys         []string
		allowPackages []string
	}, 0, len(UserRepo))
	for i, repo := range UserRepo {
		if repo.URL == "" || repo.URL == "<URL>" {
			continue
		}

		repoList = append(repoList, struct {
			id            string
			codename      string
			url           string
			path          string
			pkey          string
			pkeys         []string
			allowPackages []string
		}{
			id:            fmt.Sprintf("rpmcustrepo%d", i+1),
			codename:      repo.Codename,
			url:           repo.URL,
			path:          repo.Path,
			pkey:          repo.PKey,
			pkeys:         repo.PKeys,
			allowPackages: repo.AllowPackages,
		})
	}

	type RepoConfigWithPackages struct {
		RepoConfig
		AllowPackages []string
	}

	var userRepo []RepoConfigWithPackages
	for _, repoItem := range repoList {
		id := repoItem.id
		codename := repoItem.codename
		baseURL := repoItem.url
		path := repoItem.path
		allowPackages := repoItem.allowPackages

		allKeys := repoItem.pkeys
		if repoItem.pkey != "" {
			allKeys = append([]string{repoItem.pkey}, allKeys...)
		}
		gpgKey := strings.Join(allKeys, ",")

		repo := RepoConfigWithPackages{
			RepoConfig: RepoConfig{
				Name:         id,
				GPGCheck:     true,
				RepoGPGCheck: true,
				Enabled:      true,
				GPGKey:       gpgKey,
				URL:          baseURL,
				Path:         path,
				Section:      fmt.Sprintf("[%s]", codename),
			},
			AllowPackages: allowPackages,
		}

		userRepo = append(userRepo, repo)
	}

	metadataXmlPath := "repodata/repomd.xml"
	var allUserPackages []ospackage.PackageInfo
	for _, rpItx := range userRepo {
		repoMetaDataURL := GetRepoMetaDataURL(rpItx.URL, metadataXmlPath)
		if repoMetaDataURL == "" {
			log.Errorf("invalid repo metadata URL: %s/%s, skipping", rpItx.URL, metadataXmlPath)
			continue
		}

		primaryXmlURL, err := FetchPrimaryURL(repoMetaDataURL)
		if err != nil {
			return nil, fmt.Errorf("fetching %s URL failed: %w", repoMetaDataURL, err)
		}

		userPkgs, err := ParseRepositoryMetadata(rpItx.URL, primaryXmlURL, rpItx.AllowPackages)
		if err != nil {
			return nil, fmt.Errorf("parsing user repo failed: %w", err)
		}
		allUserPackages = append(allUserPackages, userPkgs...)
	}

	return allUserPackages, nil
}

// pgpArmorHeader starts an ASCII armored OpenPGP public key block.
const pgpArmorHeader = "-----BEGIN PGP PUBLIC KEY BLOCK-----"

// isBinaryGPGKey checks if the data appears to be a binary GPG key
func isBinaryGPGKey(data []byte) bool {
	// Check for ASCII armored format first
	if bytes.HasPrefix(data, []byte(pgpArmorHeader)) {
		return false // This is ASCII armored, not binary
	}

	// Try to parse as OpenPGP packet to determine if it's binary
	reader := bytes.NewReader(data)
	_, err := openpgp.ReadKeyRing(reader)
	if err == nil {
		return true // Successfully parsed as binary OpenPGP
	}

	// Additional heuristic: if it contains mostly non-printable characters
	if len(data) < 4 {
		return false
	}

	printableCount := 0
	checkLength := len(data)
	if checkLength > 100 {
		checkLength = 100
	}

	for i := 0; i < checkLength; i++ {
		if data[i] >= 32 && data[i] <= 126 {
			printableCount++
		}
	}

	// If less than 70% printable characters, likely binary
	return float64(printableCount)/float64(checkLength) < 0.7
}

// convertBinaryGPGToAscii converts binary GPG key to ASCII armored format using Go crypto
func convertBinaryGPGToAscii(binaryData []byte) ([]byte, error) {
	// Try to parse the binary data as an OpenPGP key ring
	reader := bytes.NewReader(binaryData)
	keyRing, err := openpgp.ReadKeyRing(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to parse binary GPG key: %w", err)
	}

	var armoredBuf bytes.Buffer

	// Create ASCII armor encoder
	armorWriter, err := armor.Encode(&armoredBuf, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create armor encoder: %w", err)
	}

	// Serialize each entity in the keyring
	for _, entity := range keyRing {
		if err := entity.Serialize(armorWriter); err != nil {
			armorWriter.Close()
			return nil, fmt.Errorf("failed to serialize key entity: %w", err)
		}
	}

	if err := armorWriter.Close(); err != nil {
		return nil, fmt.Errorf("failed to close armor encoder: %w", err)
	}

	return armoredBuf.Bytes(), nil
} // createTempGPGKeyFiles downloads multiple GPG keys from URLs and creates temporary files.
// Returns the file paths and a cleanup function. The caller is responsible for calling cleanup.
func createTempGPGKeyFiles(gpgKeyURLs []string) (keyPaths []string, cleanup func(), err error) {
	log := logger.Logger()

	if len(gpgKeyURLs) == 0 {
		return nil, nil, fmt.Errorf("no GPG key URLs provided")
	}

	var tempFiles []*os.File
	var filePaths []string

	client := network.NewSecureHTTPClient()

	// Download and create temp files for each GPG key
	for i, gpgKeyURL := range gpgKeyURLs {

		if gpgKeyURL == "<PUBLIC_KEY_URL>" || gpgKeyURL == "" || gpgKeyURL == "[trusted=yes]" {
			log.Warnf("GPG key URL %d is empty or marked as trusted, skipping", i+1)
			continue
		}

		// Check if the GPG key URL is a binary file (ends with .gpg or .bin)
		isBinary := strings.HasSuffix(strings.ToLower(gpgKeyURL), ".gpg") || strings.HasSuffix(strings.ToLower(gpgKeyURL), ".bin")

		resp, err := client.Get(gpgKeyURL)
		if err != nil {
			// Cleanup any files created so far
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("fetch GPG key %s: %w", gpgKeyURL, err)
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("fetch GPG key %s: unexpected HTTP status %s", gpgKeyURL, resp.Status)
		}

		keyBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			// Cleanup any files created so far
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("read GPG key body from %s: %w", gpgKeyURL, err)
		}

		// If it's a binary GPG key, we need to handle it differently
		if isBinary {
			log.Infof("GPG key %s is binary format, checking if conversion is needed", gpgKeyURL)

			// Check if the downloaded data is actually binary
			if isBinaryGPGKey(keyBytes) {
				log.Infof("Converting binary GPG key to ASCII armored format")
				convertedBytes, err := convertBinaryGPGToAscii(keyBytes)
				if err != nil {
					log.Warnf("Failed to convert binary GPG key to ASCII: %v, using original data", err)
				} else {
					keyBytes = convertedBytes
					log.Infof("Successfully converted binary GPG key to ASCII armored format")
				}
			} else {
				log.Infof("GPG key data appears to be ASCII armored already")
			}
		}

		if !bytes.Contains(keyBytes, []byte(pgpArmorHeader)) {
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("GPG key from %s is not an ASCII armored OpenPGP public key", gpgKeyURL)
		}

		log.Infof("fetched GPG key %d (%d bytes) from %s", i+1, len(keyBytes), gpgKeyURL)

		// Create temp file with unique pattern
		tmp, err := os.CreateTemp("", fmt.Sprintf("rpm-gpg-%d-*.asc", i))
		if err != nil {
			// Cleanup any files created so far
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("create temp key file %d: %w", i, err)
		}

		if _, err := tmp.Write(keyBytes); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			// Cleanup any files created so far
			for _, f := range tempFiles {
				f.Close()
				os.Remove(f.Name())
			}
			return nil, nil, fmt.Errorf("write key to temp file %d: %w", i, err)
		}

		tempFiles = append(tempFiles, tmp)
		filePaths = append(filePaths, tmp.Name())
	}

	cleanup = func() {
		for _, f := range tempFiles {
			f.Close()
			os.Remove(f.Name())
		}
	}

	return filePaths, cleanup, nil
}

// Validate verifies GPG signatures on every downloaded RPM in destDir. Every
// RPM is checked against the union of all configured repositories' keys — it
// passes if it validates against any one of them — and a repository whose
// keys are all "[trusted=yes]" only skips verification if every configured
// repository is trusted, since without knowing which RPM came from which
// repository there is no safe way to scope the opt-out further.
//
// The production download path uses ValidateOrigins, which scopes each
// repository's "[trusted=yes]" opt-out to only that repository's own RPMs.
// Validate is intentionally retained as the exported entry point for the
// union check when no per-file origin mapping is available, and is the path
// the black-box rpmutils_test suite exercises directly.
func Validate(destDir string) error {
	return validateUnion(destDir)
}

// allKeysTrusted reports whether every raw key value in keys is the
// "[trusted=yes]" sentinel.
func allKeysTrusted(keys []string) bool {
	for _, k := range keys {
		if k != "[trusted=yes]" {
			return false
		}
	}
	return len(keys) > 0
}

func validateUnion(destDir string) error {
	log := logger.Logger()

	rpmPattern := filepath.Join(destDir, "*.rpm")
	rpmPaths, err := filepath.Glob(rpmPattern)
	if err != nil {
		return fmt.Errorf("glob %q: %w", rpmPattern, err)
	}

	// Collect all GPG key URLs (could be from RepoCfg and UserRepo)
	var gpgKeyURLs []string

	// Add main repo GPG key
	if RepoCfg.GPGKey != "" {
		gpgKeyURLs = append(gpgKeyURLs, splitGPGKeyURLs(RepoCfg.GPGKey)...)
	}

	// Add user repo GPG keys, including local repos, so their RPMs can still verify
	for _, userRepo := range UserRepo {
		userKeys := repoRawKeys(userRepo.PKey, userRepo.PKeys)
		if len(userKeys) == 0 {
			return fmt.Errorf("no GPG key URL configured for user repo: %s", userRepo.URL)
		}

		gpgKeyURLs = append(gpgKeyURLs, userKeys...)
	}

	if len(gpgKeyURLs) == 0 {
		return fmt.Errorf("no GPG keys configured for verification")
	}

	// If every configured key is the [trusted=yes] sentinel, skip RPM signature verification.
	if allKeysTrusted(gpgKeyURLs) {
		log.Infof("all repositories are marked [trusted=yes], skipping RPM signature verification")
		return nil
	}

	// Create temporary GPG key files
	gpgKeyPaths, cleanup, err := createTempGPGKeyFiles(gpgKeyURLs)
	if err != nil {
		return fmt.Errorf("failed to create temp GPG key files: %w", err)
	}
	defer cleanup()

	log.Infof("created %d temporary GPG key files for verification", len(gpgKeyPaths))

	if len(rpmPaths) == 0 {
		log.Warn("no RPMs found to verify")
		return nil
	}

	start := time.Now()
	results := VerifyAll(rpmPaths, gpgKeyPaths, 4)
	log.Infof("RPM verification took %s", time.Since(start))

	// Check results
	for _, r := range results {
		if !r.OK {
			return fmt.Errorf("RPM %s failed verification: %v", r.Path, r.Error)
		}
	}
	log.Info("all RPMs verified successfully")

	return nil
}

// ValidateOrigins is like Validate, but scopes verification — and any
// "[trusted=yes]" opt-out — to the repository each RPM actually came from.
//
// fileOrigins maps a downloaded RPM's filename in destDir to the URL it was
// fetched from. repos records, for every configured repository, the base URL
// its packages were served from and its raw GPG key value(s) (see
// repoOrigin). An RPM is assigned to the repo whose baseURL is the longest
// matching prefix of its source URL; a repo's RPMs are only exempted from
// verification if that specific repo's keys are all "[trusted=yes]".
//
// An RPM whose origin can't be determined — fileOrigins has no entry for it,
// or no repo's baseURL matches — falls back to the same union-of-all-keys
// check Validate uses, so an unrecognized origin can never be silently
// exempted from verification.
func ValidateOrigins(destDir string, fileOrigins map[string]string, repos []repoOrigin) error {
	log := logger.Logger()

	if len(fileOrigins) == 0 || len(repos) == 0 {
		return validateUnion(destDir)
	}

	rpmPattern := filepath.Join(destDir, "*.rpm")
	rpmPaths, err := filepath.Glob(rpmPattern)
	if err != nil {
		return fmt.Errorf("glob %q: %w", rpmPattern, err)
	}
	if len(rpmPaths) == 0 {
		log.Warn("no RPMs found to verify")
		return nil
	}

	var allKeys []string
	for _, r := range repos {
		allKeys = append(allKeys, r.keys...)
	}
	if len(allKeys) == 0 {
		return fmt.Errorf("no GPG keys configured for verification")
	}

	return verifyGroups(groupRPMsByOrigin(rpmPaths, fileOrigins, repos, allKeys))
}

// verifyGroup is a set of RPMs sharing one GPG-verification policy: verify
// against keys, or skip when trust is set (the owning repo opted out via
// "[trusted=yes]").
type verifyGroup struct {
	keys  []string
	trust bool
	files []string
}

// groupRPMsByOrigin buckets rpmPaths by the repository each RPM came from,
// using fileOrigins (filename→source URL) and repos. An RPM whose owning repo
// can't be determined lands in the fallback group (index -1), which verifies
// against allKeys — the union of every repo's keys — so an unrecognized origin
// is never silently exempted.
func groupRPMsByOrigin(
	rpmPaths []string, fileOrigins map[string]string, repos []repoOrigin, allKeys []string,
) map[int]*verifyGroup {
	groups := map[int]*verifyGroup{
		-1: {keys: allKeys},
	}
	for _, rpmPath := range rpmPaths {
		idx := -1
		if url, known := fileOrigins[filepath.Base(rpmPath)]; known {
			idx = matchRepoOrigin(url, repos)
		}
		g, ok := groups[idx]
		if !ok {
			g = &verifyGroup{keys: repos[idx].keys, trust: allKeysTrusted(repos[idx].keys)}
			groups[idx] = g
		}
		g.files = append(g.files, rpmPath)
	}
	return groups
}

// verifyGroups verifies each non-empty group's RPMs against that group's keys,
// skipping any group whose repository opted out via "[trusted=yes]". It returns
// the first verification failure encountered, or nil if every group passes.
func verifyGroups(groups map[int]*verifyGroup) error {
	log := logger.Logger()
	for _, g := range groups {
		if len(g.files) == 0 {
			continue
		}
		if g.trust {
			log.Infof("skipping RPM signature verification for %d package(s) from a "+
				"[trusted=yes] repository", len(g.files))
			continue
		}
		if len(g.keys) == 0 {
			return fmt.Errorf("no GPG keys configured for verification")
		}

		gpgKeyPaths, cleanup, err := createTempGPGKeyFiles(g.keys)
		if err != nil {
			return fmt.Errorf("failed to create temp GPG key files: %w", err)
		}

		start := time.Now()
		results := VerifyAll(g.files, gpgKeyPaths, 4)
		log.Infof("RPM verification took %s", time.Since(start))
		cleanup()

		for _, r := range results {
			if !r.OK {
				return fmt.Errorf("RPM %s failed verification: %v", r.Path, r.Error)
			}
		}
	}
	log.Info("all RPMs verified successfully")
	return nil
}

// matchRepoOrigin returns the index into repos whose baseURL is the longest
// matching prefix of url, or -1 if none match.
func matchRepoOrigin(url string, repos []repoOrigin) int {
	best, bestLen := -1, 0
	for i, r := range repos {
		if r.baseURL == "" || !strings.HasPrefix(url, r.baseURL) {
			continue
		}
		if len(r.baseURL) > bestLen {
			best, bestLen = i, len(r.baseURL)
		}
	}
	return best
}

// buildRepoOrigins assembles the per-repository provenance used to scope RPM
// verification: each repository's package base URL and its raw GPG key value(s).
// Local repositories (repo.Path != "") come from localRepoOrigins, recorded with
// the URL LocalUserPackages actually served them from.
func buildRepoOrigins() []repoOrigin {
	var origins []repoOrigin
	if RepoCfg.URL != "" {
		origins = append(origins, repoOrigin{baseURL: RepoCfg.URL, keys: repoRawKeys(RepoCfg.GPGKey, nil)})
	}
	for _, repo := range UserRepo {
		if repo.Path != "" {
			continue
		}
		origins = append(origins, repoOrigin{baseURL: repo.URL, keys: repoRawKeys(repo.PKey, repo.PKeys)})
	}
	return append(origins, localRepoOrigins...)
}

// purgeTrustedCachedRPMs deletes any cached file whose package will be served
// this run by a "[trusted=yes]" repository. FetchPackages skips existing
// non-empty files, so a stale cached file sharing the basename would inherit the
// trust opt-out and skip verification (CWE-347). Dropping it forces a fresh
// download, so the opt-out only covers bytes actually fetched from that
// repository this run. A removal failure is fatal: leaving the stale file would
// reopen the bypass, so the caller must not fetch. urls and filenames are
// index-aligned by the caller.
func purgeTrustedCachedRPMs(destDir string, urls, filenames []string, repos []repoOrigin) error {
	log := logger.Logger()
	for i, u := range urls {
		idx := matchRepoOrigin(u, repos)
		if idx < 0 || !allKeysTrusted(repos[idx].keys) {
			continue
		}
		cached := filepath.Join(destDir, filenames[i])
		switch err := os.Remove(cached); {
		case err == nil:
			log.Infof("dropped cached %s so it is re-downloaded from its [trusted=yes] source", filenames[i])
		case os.IsNotExist(err):
			// Nothing cached; the fresh download will fetch it.
		default:
			return fmt.Errorf("removing cached %s for trusted re-download: %w", filenames[i], err)
		}
	}
	return nil
}

func splitGPGKeyURLs(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})

	urls := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			urls = append(urls, part)
		}
	}

	return urls
}

func Resolve(req []ospackage.PackageInfo, all []ospackage.PackageInfo) ([]ospackage.PackageInfo, error) {
	log := logger.Logger()

	log.Infof("resolving dependencies for %d RPMs", len(req))

	// Resolve all the required dependencies for the initial seed of RPMs
	needed, err := ResolveDependencies(req, all)
	if err != nil {
		log.Errorf("resolving dependencies failed: %v", err)
		return nil, err
	}
	log.Infof("need a total of %d RPMs (including dependencies)", len(needed))

	for _, pkg := range needed {
		log.Debugf("-> %s", pkg.Name)
	}

	return needed, nil
}

func isRPMRequirementInCache(required string, cachedPackageInfos []ospackage.PackageInfo) bool {
	required = strings.TrimSpace(required)
	if required == "" {
		return true
	}

	for _, pkg := range cachedPackageInfos {
		if strings.TrimSpace(pkg.Name) == required {
			return true
		}
	}

	return false
}

func isRPMPackageCacheOutdated(requiredPackages []string, cacheDir string) (bool, []string, []string, error) {
	pattern := filepath.Join(cacheDir, "*.rpm")
	cachedPaths, err := filepath.Glob(pattern)
	if err != nil {
		return false, nil, nil, fmt.Errorf("glob %q: %w", pattern, err)
	}

	cachedPackageInfos := make([]ospackage.PackageInfo, 0, len(cachedPaths))
	cachedFiles := make([]string, 0, len(cachedPaths))
	for _, p := range cachedPaths {
		base := filepath.Base(p)
		cachedFiles = append(cachedFiles, base)
		cachedPackageInfos = append(cachedPackageInfos, ospackage.PackageInfo{
			Name: extractBasePackageNameFromFile(base),
			URL:  p,
			Type: "rpm",
		})
	}

	missingSet := make(map[string]struct{})
	var missing []string
	for _, req := range requiredPackages {
		req = strings.TrimSpace(req)
		if req == "" {
			continue
		}
		if isRPMRequirementInCache(req, cachedPackageInfos) {
			continue
		}
		if _, seen := missingSet[req]; seen {
			continue
		}
		missingSet[req] = struct{}{}
		missing = append(missing, req)
	}

	return len(missing) > 0, missing, cachedFiles, nil
}

func configuredRPMRepoURLs() []string {
	seen := make(map[string]struct{})
	urls := make([]string, 0, 1+len(UserRepo))
	add := func(url string) {
		url = strings.TrimSpace(url)
		if url == "" || url == "<URL>" {
			return
		}
		if _, ok := seen[url]; ok {
			return
		}
		seen[url] = struct{}{}
		urls = append(urls, url)
	}

	add(RepoCfg.URL)
	for _, repo := range UserRepo {
		add(repo.URL)
	}

	return urls
}

// clearRPMMetadataCache removes primary.parsed.json and primary.location.json
// from the metadata cache directory derived from the configured repo URL so that
// repository metadata is re-fetched on the next run.
func clearRPMMetadataCache() {
	log := logger.Logger()

	repoURLs := configuredRPMRepoURLs()
	if len(repoURLs) == 0 {
		return
	}

	for _, repoURL := range repoURLs {
		metaDir, err := rpmMetadataCacheDir(repoURL)
		if err != nil {
			log.Warnf("failed to resolve RPM metadata cache directory for %s: %v", repoURL, err)
			continue
		}

		for _, name := range []string{"primary.parsed.json", "primary.location.json"} {
			f := filepath.Join(metaDir, name)
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				log.Warnf("failed to remove RPM metadata cache %s: %v", f, err)
				continue
			}
			log.Infof("removed RPM metadata cache: %s", f)
		}
	}
}

// clearRPMPackageCache removes all .rpm files from cacheDir and invalidates
// the repository metadata cache (primary.parsed.json, primary.location.json)
// so that a full re-download including fresh repository metadata is performed
// on the next run.
func clearRPMPackageCache(cacheDir string) error {
	log := logger.Logger()
	pattern := filepath.Join(cacheDir, "*.rpm")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return fmt.Errorf("glob %q: %w", pattern, err)
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return fmt.Errorf("removing cached file %s: %w", f, err)
		}
		log.Debugf("removed stale cached file: %s", filepath.Base(f))
	}
	log.Infof("cleared %d stale RPM files from cache directory %s", len(files), cacheDir)
	clearRPMMetadataCache()
	return nil
}

func buildRPMPackageInfosFromCache(cacheDir string, cachedFiles []string) []ospackage.PackageInfo {
	infos := make([]ospackage.PackageInfo, 0, len(cachedFiles))
	for _, file := range cachedFiles {
		infos = append(infos, ospackage.PackageInfo{
			Name: extractBasePackageNameFromFile(file),
			Type: "rpm",
			URL:  filepath.Join(cacheDir, file),
		})
	}
	return infos
}

// DownloadPackages downloads packages and returns the list of downloaded package names.
func DownloadPackages(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool) ([]string, error) {
	downloadedPkgs, _, err := DownloadPackagesComplete(pkgList, destDir, dotFile, pkgSources, systemRootsOnly)
	return downloadedPkgs, err
}

// DownloadPackagesComplete downloads packages and returns both package names and full package info.
func DownloadPackagesComplete(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool) ([]string, []ospackage.PackageInfo, error) {
	return downloadPackagesComplete(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, false)
}

func handleRPMCacheRetry(
	requiredPackages []string,
	absDestDir string,
	retriedAfterMetadataClear bool,
	retryFunc func() ([]string, []ospackage.PackageInfo, error),
) ([]string, []ospackage.PackageInfo, bool, error) {
	log := logger.Logger()

	cacheOutdated, missingRequired, cachedFiles, cacheErr := isRPMPackageCacheOutdatedFunc(requiredPackages, absDestDir)
	if cacheErr != nil {
		log.Warnf("Failed to evaluate RPM package cache state: %v", cacheErr)
		return nil, nil, false, nil
	}

	if !cacheOutdated {
		log.Infof("RPM package cache is up-to-date; all %d resolved packages are available locally", len(requiredPackages))
		return cachedFiles, buildRPMPackageInfosFromCache(absDestDir, cachedFiles), true, nil
	}

	if len(missingRequired) == 0 {
		return nil, nil, false, nil
	}

	log.Infof("RPM package cache is outdated; missing required packages: %v", missingRequired)
	clearRPMMetadataCacheFunc()
	log.Infof("Cleared RPM metadata cache due to missing required packages")

	if retriedAfterMetadataClear {
		log.Infof("Keeping existing cached RPM files and continuing to fetch only missing/new packages")
		return nil, nil, false, nil
	}

	log.Infof("Retrying RPM package resolution after metadata cache clear")
	pkgs, infos, err := retryFunc()
	return pkgs, infos, true, err
}

// packageFileNameFromURL derives the on-disk basename the fetcher writes for a
// package URL, decoding the path exactly as pkgfetcher does so validation sees
// the same name that lands on disk (e.g. %2B -> +), not the still-encoded URL.
func packageFileNameFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Path == "" {
		return path.Base(strings.SplitN(rawURL, "?", 2)[0])
	}
	return path.Base(parsed.Path)
}

// buildDownloadList derives each package's on-disk filename and rejects any that
// is not a plain RPM basename before it can reach the rpm install sinks (CWE-78).
func buildDownloadList(pkgs []ospackage.PackageInfo) (urls, downloadPkgList []string, err error) {
	urls = make([]string, len(pkgs))
	for i, pkg := range pkgs {
		name := packageFileNameFromURL(pkg.URL)
		if verr := validatePackageFileName(name); verr != nil {
			return nil, nil, fmt.Errorf("rejecting package from %q: %w", pkg.URL, verr)
		}
		urls[i] = pkg.URL
		downloadPkgList = append(downloadPkgList, name)
	}
	return urls, downloadPkgList, nil
}

func downloadPackagesComplete(pkgList []string, destDir, dotFile string, pkgSources map[string]config.PackageSource, systemRootsOnly bool, retriedAfterMetadataClear bool) ([]string, []ospackage.PackageInfo, error) {
	var downloadPkgList []string

	log := logger.Logger()
	absDestDir, err := filepath.Abs(destDir)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("resolving cache directory: %v", err)
	}

	// Fetch the entire package list
	all, err := Packages()
	if err != nil {
		log.Errorf("base packages fetch failed: %v", err)
		return downloadPkgList, nil, fmt.Errorf("base package fetch failed: %v", err)
	}

	// Fetch the entire user repos package list
	userpkg, err := UserPackages()
	if err != nil {
		log.Errorf("getting user packages failed: %v", err)
		return downloadPkgList, nil, fmt.Errorf("user package fetch failed: %w", err)
	}
	all = append(all, userpkg...)

	// Adding local repo packages
	localRepoPkgs, localRepoCleanup, err := LocalUserPackages()
	if err != nil {
		log.Errorf("getting local repo packages failed: %v", err)
		return downloadPkgList, nil, fmt.Errorf("local repo package fetch failed: %w", err)
	}
	if localRepoCleanup != nil {
		defer localRepoCleanup()
	}
	all = append(all, localRepoPkgs...)

	// Adjust package names to remove any prefixes before PkgName - Azure Linux RPM repos often prefix package file names
	for i := range all {
		// Find where the package name starts in the full name
		if idx := strings.Index(all[i].Name, all[i].PkgName); idx > 0 {
			// Remove the prefix by taking substring from where PkgName starts
			all[i].Name = all[i].Name[idx:]
		}
		// If PkgName is not found or is at the beginning, keep the original Name
	}

	// Match the packages in the template against all the packages
	req, err := MatchRequested(pkgList, all)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("matching packages: %v", err)
	}
	log.Infof("Matched a total of %d packages", len(req))

	for _, pkg := range req {
		log.Debugf("-> %s", pkg.Name)
	}

	// Resolve the dependencies of the requested packages
	needed, err := Resolve(req, all)
	if err != nil {
		return downloadPkgList, nil, fmt.Errorf("resolving packages: %v", err)
	}

	sorted_pkgs, err := pkgsorter.SortPackages(needed)
	if err != nil {
		log.Errorf("sorting packages: %v", err)
	}
	log.Infof("Sorted %d packages for installation", len(sorted_pkgs))

	if len(sorted_pkgs) > 0 {
		requiredPackages := make([]string, 0, len(sorted_pkgs))
		for _, pkg := range sorted_pkgs {
			requiredPackages = append(requiredPackages, pkg.Name)
		}

		handledPkgList, handledInfos, handled, handledErr := handleRPMCacheRetry(
			requiredPackages,
			absDestDir,
			retriedAfterMetadataClear,
			func() ([]string, []ospackage.PackageInfo, error) {
				return downloadPackagesComplete(pkgList, destDir, dotFile, pkgSources, systemRootsOnly, true)
			},
		)
		if handled {
			return handledPkgList, handledInfos, handledErr
		}
	}

	// If a dot file is specified, generate the dependency graph
	if dotFile != "" {
		graphPkgs := sorted_pkgs
		if systemRootsOnly {
			graphPkgs = dotfilter.FilterPackagesForDot(sorted_pkgs, pkgSources, true)
		}
		if err := GenerateDot(graphPkgs, dotFile, pkgSources); err != nil {
			log.Errorf("generating dot file: %v", err)
		}
	}

	// Extract URLs, rejecting any package whose on-disk filename is unsafe.
	urls, validated, buildErr := buildDownloadList(sorted_pkgs)
	if buildErr != nil {
		return downloadPkgList, nil, buildErr
	}
	downloadPkgList = validated

	// Ensure dest directory exists
	if err := os.MkdirAll(absDestDir, 0755); err != nil {
		return downloadPkgList, nil, fmt.Errorf("creating cache directory %s: %v", absDestDir, err)
	}

	// Per-repository provenance scopes the "[trusted=yes]" opt-out during
	// verification. It is built before download because trusted packages must be
	// force-refreshed first (see purgeTrustedCachedRPMs).
	origins := buildRepoOrigins()
	if err := purgeTrustedCachedRPMs(absDestDir, urls, downloadPkgList, origins); err != nil {
		return downloadPkgList, nil, fmt.Errorf("preparing trusted-repository downloads: %w", err)
	}

	// Download packages using configured workers and cache directory
	log.Infof("Downloading %d packages to %s using %d workers", len(urls), absDestDir, config.Workers())
	if err := pkgfetcher.FetchPackages(runctx.Context(), urls, absDestDir, config.Workers()); err != nil {
		return downloadPkgList, nil, fmt.Errorf("fetch failed: %v", err)
	}
	log.Info("All downloads complete")

	// Verify downloaded packages, scoping any "[trusted=yes]" opt-out to only
	// the repository each RPM was actually downloaded from.
	fileOrigins := make(map[string]string, len(urls))
	for i, u := range urls {
		fileOrigins[downloadPkgList[i]] = u
	}

	if err := ValidateOrigins(destDir, fileOrigins, origins); err != nil {
		return downloadPkgList, nil, fmt.Errorf("verification failed: %v", err)
	}

	return downloadPkgList, needed, nil
}
