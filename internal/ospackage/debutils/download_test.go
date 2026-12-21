package debutils

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/config"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/shell"
)

func resetURLExistenceCacheForTest(t *testing.T) {
	t.Helper()

	urlExistenceCacheMu.Lock()
	urlExistenceCache = nil
	urlExistenceCacheLoaded = false
	urlExistenceCacheMu.Unlock()

	_ = os.Remove(urlExistenceCacheFilePath())

	packageListURLCacheMu.Lock()
	packageListURLCache = nil
	packageListURLCacheLoaded = false
	packageListURLCacheMu.Unlock()

	_ = os.Remove(packageListURLCacheFilePath())
}

// TestPackages tests the Packages function
func TestPackages(t *testing.T) {
	// Save original values
	origRepoCfg := RepoCfg
	origGzHref := GzHref
	defer func() {
		RepoCfg = origRepoCfg
		GzHref = origGzHref
	}()

	tests := []struct {
		name          string
		setupRepo     func() error
		expectError   bool
		errorContains string
		expectedCount int
	}{
		{
			name: "empty package list URL",
			setupRepo: func() error {
				RepoCfg = RepoConfig{
					PkgList:     "",
					PkgPrefix:   "http://example.com",
					ReleaseFile: "http://example.com/Release",
					ReleaseSign: "http://example.com/Release.gpg",
					PbGPGKey:    "dummy-key",
					BuildPath:   "./test-build",
					Arch:        "amd64",
				}
				GzHref = ""
				return nil
			},
			expectError:   true,
			errorContains: "parsing default repo failed",
		},
		{
			name: "invalid URL format",
			setupRepo: func() error {
				RepoCfg = RepoConfig{
					PkgList:     "invalid-url",
					PkgPrefix:   "invalid-prefix",
					ReleaseFile: "invalid-release",
					ReleaseSign: "invalid-sign",
					PbGPGKey:    "dummy-key",
					BuildPath:   "./test-build",
					Arch:        "amd64",
				}
				GzHref = "invalid-gz-href"
				return nil
			},
			expectError:   true,
			errorContains: "parsing default repo failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.setupRepo(); err != nil {
				t.Fatalf("Failed to setup test repo: %v", err)
			}

			packages, err := Packages()

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if len(packages) != tt.expectedCount {
					t.Errorf("Expected %d packages, got %d", tt.expectedCount, len(packages))
				}
			}
		})
	}
}

func TestLocalUserPackagesRegistersLocalRepoPriority(t *testing.T) {
	origUserRepo := UserRepo
	origArch := Architecture
	origLocalUserRepoCfgs := LocalUserRepoCfgs
	origExecutor := shell.Default
	t.Cleanup(func() {
		UserRepo = origUserRepo
		Architecture = origArch
		LocalUserRepoCfgs = origLocalUserRepoCfgs
		shell.Default = origExecutor
	})

	tests := []struct {
		name         string
		templatePrio int
		wantPrio     int
	}{
		{name: "explicit priority preserved", templatePrio: 900, wantPrio: 900},
		{name: "default priority applied", templatePrio: 0, wantPrio: 500},
	}

	for _, tt := range tests {
		tc := tt
		t.Run(tc.name, func(t *testing.T) {
			repoDir := t.TempDir()
			debPath := filepath.Join(repoDir, "package1_1.0_amd64.deb")
			if err := os.WriteFile(debPath, []byte("fake deb content"), 0644); err != nil {
				t.Fatalf("failed to create fake DEB file: %v", err)
			}

			shell.Default = &scanpackagesExecutor{}
			UserRepo = []config.PackageRepository{{Path: repoDir, Priority: tc.templatePrio}}
			Architecture = "amd64"

			_, cleanup, err := LocalUserPackages()
			if cleanup != nil {
				defer cleanup()
			}
			if err != nil {
				t.Fatalf("LocalUserPackages() error = %v", err)
			}
			if len(LocalUserRepoCfgs) != 1 {
				t.Fatalf("expected 1 local repo config, got %d", len(LocalUserRepoCfgs))
			}
			if got := LocalUserRepoCfgs[0].Priority; got != tc.wantPrio {
				t.Fatalf("local repo priority = %d, want %d", got, tc.wantPrio)
			}
			if got := getRepositoryPriority(LocalUserRepoCfgs[0].PkgPrefix + "/pool/main/p/package1/package1_1.0_amd64.deb"); got != tc.wantPrio {
				t.Fatalf("getRepositoryPriority(localhost package URL) = %d, want %d", got, tc.wantPrio)
			}
		})
	}
}

func TestUserRepoCfgsRegistersRemoteRepoPriority(t *testing.T) {
	origUserRepoCfgs := UserRepoCfgs
	t.Cleanup(func() { UserRepoCfgs = origUserRepoCfgs })

	tests := []struct {
		name     string
		priority int
		want     int
	}{
		{name: "explicit priority preserved", priority: 800, want: 800},
		{name: "zero priority stored as-is in direct lookup", priority: 0, want: 0},
	}

	for _, tt := range tests {
		tc := tt
		t.Run(tc.name, func(t *testing.T) {
			UserRepoCfgs = []RepoConfig{
				{
					PkgPrefix: "https://remote.example.com/ubuntu",
					Priority:  tc.priority,
				},
			}
			pkgURL := "https://remote.example.com/ubuntu/pool/main/c/curl/curl_7.0_amd64.deb"
			if got := getRepositoryPriority(pkgURL); got != tc.want {
				t.Fatalf("getRepositoryPriority(%q) = %d, want %d", pkgURL, got, tc.want)
			}
		})
	}
}

func TestInitializeUserRepoCfgsNormalizesDefaultPriority(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	origUserRepo := UserRepo
	origUserRepoCfgs := UserRepoCfgs
	origArch := Architecture
	t.Cleanup(func() {
		UserRepo = origUserRepo
		UserRepoCfgs = origUserRepoCfgs
		Architecture = origArch
		resetURLExistenceCacheForTest(t)
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dists/noble/main/binary-amd64/Packages.gz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	tests := []struct {
		name         string
		templatePrio int
		wantPrio     int
	}{
		{name: "explicit priority preserved", templatePrio: 900, wantPrio: 900},
		{name: "zero priority defaults to 500", templatePrio: 0, wantPrio: 500},
	}

	for _, tt := range tests {
		tc := tt
		t.Run(tc.name, func(t *testing.T) {
			UserRepoCfgs = nil
			Architecture = "amd64"
			UserRepo = []config.PackageRepository{{
				URL:      server.URL,
				Codename: "noble",
				PKey:     "dummy-key",
				Priority: tc.templatePrio,
			}}
			resetURLExistenceCacheForTest(t)

			if err := initializeUserRepoCfgs(); err != nil {
				t.Fatalf("initializeUserRepoCfgs() error = %v", err)
			}
			if len(UserRepoCfgs) == 0 {
				t.Fatal("expected UserRepoCfgs to be populated")
			}
			if got := UserRepoCfgs[0].Priority; got != tc.wantPrio {
				t.Fatalf("UserRepoCfgs[0].Priority = %d, want %d", got, tc.wantPrio)
			}
		})
	}
}

// TestPackagesFromMultipleRepos tests the PackagesFromMultipleRepos function
func TestPackagesFromMultipleRepos(t *testing.T) {
	// Save original values
	origRepoCfgs := RepoCfgs
	origRepoCfg := RepoCfg
	defer func() {
		RepoCfgs = origRepoCfgs
		RepoCfg = origRepoCfg
	}()

	tests := []struct {
		name          string
		setupRepos    func()
		expectError   bool
		errorContains string
	}{
		{
			name: "no multiple repositories configured - fallback to single",
			setupRepos: func() {
				RepoCfgs = []RepoConfig{}
				// Setup single repo with invalid config to trigger error
				RepoCfg = RepoConfig{
					PkgList: "invalid-url",
				}
			},
			expectError:   true,
			errorContains: "parsing default repo failed",
		},
		{
			name: "all repositories fail",
			setupRepos: func() {
				RepoCfgs = []RepoConfig{
					{
						Name:    "repo1",
						PkgList: "invalid-url1",
					},
					{
						Name:    "repo2",
						PkgList: "invalid-url2",
					},
				}
			},
			expectError:   true,
			errorContains: "all 2 repositories failed to parse",
		},
		{
			name: "some repositories fail but continue with others",
			setupRepos: func() {
				// This will fail because ParseRepositoryMetadata is not mocked
				RepoCfgs = []RepoConfig{
					{
						Name:        "repo1",
						PkgList:     "invalid-url1",
						PkgPrefix:   "http://example.com",
						ReleaseFile: "http://example.com/Release",
						ReleaseSign: "http://example.com/Release.gpg",
					},
					{
						Name:        "repo2",
						PkgList:     "invalid-url2",
						PkgPrefix:   "http://example2.com",
						ReleaseFile: "http://example2.com/Release",
						ReleaseSign: "http://example2.com/Release.gpg",
					},
				}
			},
			expectError:   true, // Will fail because ParseRepositoryMetadata is not mocked
			errorContains: "all 2 repositories failed to parse",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupRepos()

			packages, err := PackagesFromMultipleRepos()

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if packages == nil {
					t.Error("Expected packages to be non-nil")
				}
			}
		})
	}
}

// TestBuildRepoConfigs tests the BuildRepoConfigs function
func TestBuildRepoConfigs(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	tests := []struct {
		name          string
		userRepoList  []Repository
		arch          string
		expectError   bool
		errorContains string
		expectedCount int
	}{
		{
			name:          "empty repository list",
			userRepoList:  []Repository{},
			arch:          "amd64",
			expectError:   false,
			expectedCount: 0,
		},
		{
			name: "single repository with default component",
			userRepoList: []Repository{
				{
					ID:        "test-repo",
					Codename:  "stable",
					URL:       "http://example.com",
					PKey:      "test-key",
					Component: "", // Should default to "main"
				},
			},
			arch:        "amd64",
			expectError: true, // Will fail because GetPackagesNames is not mocked
		},
		{
			name: "single repository with specified component",
			userRepoList: []Repository{
				{
					ID:        "test-repo",
					Codename:  "stable",
					URL:       "http://example.com",
					PKey:      "test-key",
					Component: "contrib",
				},
			},
			arch:        "amd64",
			expectError: true, // Will fail because GetPackagesNames is not mocked
		},
		{
			name: "multiple components",
			userRepoList: []Repository{
				{
					ID:        "test-repo",
					Codename:  "stable",
					URL:       "http://example.com",
					PKey:      "test-key",
					Component: "main contrib non-free",
				},
			},
			arch:        "amd64",
			expectError: true, // Will fail because GetPackagesNames is not mocked
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoConfigs, err := BuildRepoConfigs(tt.userRepoList, tt.arch)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if len(repoConfigs) != tt.expectedCount {
					t.Errorf("Expected %d repo configs, got %d", tt.expectedCount, len(repoConfigs))
				}
			}
		})
	}
}

func TestBuildRepoConfigs_UsesCachedPackageListOffline(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dists/stable/main/binary-amd64/Packages.gz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/dists/stable/main/binary-all/Packages.gz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	repos := []Repository{{
		ID:       "cached-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("first BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected repo configs from first run")
	}

	server.Close()

	configs, err = BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("second BuildRepoConfigs should use cache and work offline: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected repo configs from cached run")
	}
}

// TestBuildRepoConfigs_DetectsInReleaseOnlyRepo covers a repository that
// serves only InRelease (no detached Release.gpg), as aptly-published repos
// do — BuildRepoConfigs must fall back to InRelease and signal that to
// ParseRepositoryMetadata via the inReleaseSentinel ReleaseSign value.
func TestBuildRepoConfigs_DetectsInReleaseOnlyRepo(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/InRelease":
			w.WriteHeader(http.StatusOK)
		default:
			// Includes /dists/stable/Release.gpg, which this repo doesn't publish.
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "inrelease-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign != inReleaseSentinel {
			t.Errorf("expected ReleaseSign %q, got %q", inReleaseSentinel, cfg.ReleaseSign)
		}
		wantReleaseFile := server.URL + "/dists/stable/InRelease"
		if cfg.ReleaseFile != wantReleaseFile {
			t.Errorf("expected ReleaseFile %q, got %q", wantReleaseFile, cfg.ReleaseFile)
		}
	}
}

// TestBuildRepoConfigs_PrefersClassicReleaseSignWhenAvailable is the
// no-regression companion: when a repo does publish a detached Release.gpg,
// BuildRepoConfigs must keep using the classic split pair, not InRelease.
func TestBuildRepoConfigs_PrefersClassicReleaseSignWhenAvailable(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/Release":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/Release.gpg":
			w.WriteHeader(http.StatusOK)
		default:
			// Includes /dists/stable/InRelease, deliberately not served here.
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "classic-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config")
	}
	for _, cfg := range configs {
		wantReleaseFile := server.URL + "/dists/stable/Release"
		wantReleaseSign := wantReleaseFile + ".gpg"
		if cfg.ReleaseFile != wantReleaseFile {
			t.Errorf("expected ReleaseFile %q, got %q", wantReleaseFile, cfg.ReleaseFile)
		}
		if cfg.ReleaseSign != wantReleaseSign {
			t.Errorf("expected ReleaseSign %q, got %q", wantReleaseSign, cfg.ReleaseSign)
		}
	}
}

// TestBuildRepoConfigs_OrphanedReleaseSignFallsBackToInRelease is a
// regression test for declaring the classic split format available just
// because Release.gpg alone resolves: a repository that migrated to
// InRelease-only can still have an orphaned/cached Release.gpg with no
// Release behind it (e.g. a stale mirror artifact), which must not be
// mistaken for a usable classic pair. Both members are required before
// committing to the classic format; otherwise the InRelease probe below must
// still run.
func TestBuildRepoConfigs_OrphanedReleaseSignFallsBackToInRelease(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/Release.gpg":
			w.WriteHeader(http.StatusOK) // orphaned: no Release behind it
		case "/dists/stable/InRelease":
			w.WriteHeader(http.StatusOK)
		default:
			// Includes /dists/stable/Release, deliberately not served here.
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "orphaned-sign-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign != inReleaseSentinel {
			t.Errorf("expected an orphaned Release.gpg to fall back to InRelease, got ReleaseSign = %q", cfg.ReleaseSign)
		}
	}
}

// TestBuildRepoConfigs_OfflineRebuildKeepsInReleaseFormat is a regression test:
// a fresh probe that gets no response at all (offline) must not be treated as
// "file not found", or an offline rebuild of a previously InRelease-only repo
// would wrongly fall back to the now-unreachable classic Release.gpg URLs
// instead of the cached InRelease verdict.
func TestBuildRepoConfigs_OfflineRebuildKeepsInReleaseFormat(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/InRelease":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	serverURL := server.URL

	repos := []Repository{{
		ID:       "inrelease-repo",
		Codename: "stable",
		URL:      serverURL,
		PKey:     "dummy-key",
	}}

	// Online run: detects and caches the InRelease-only format.
	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("online BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 || configs[0].ReleaseSign != inReleaseSentinel {
		t.Fatalf("expected online run to detect InRelease, got configs: %+v", configs)
	}

	server.Close()

	// Offline run against the same (now unreachable) URL: probes get no
	// response (status 0), which must fall back to the cached InRelease
	// verdict rather than misreporting "not found" and reverting to the
	// classic Release.gpg pair.
	configs, err = BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("offline BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config from the offline run")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign != inReleaseSentinel {
			t.Errorf("offline run reverted to classic format: ReleaseSign = %q, want %q", cfg.ReleaseSign, inReleaseSentinel)
		}
	}
}

// TestBuildRepoConfigs_ServerErrorFallsBackToCachedFormat is a regression
// test: a transient 5xx from the release-format probes is not an
// authoritative existence verdict either (same as a status-0/offline probe),
// so it must fall back to the cached format instead of aborting the whole
// build.
func TestBuildRepoConfigs_ServerErrorFallsBackToCachedFormat(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	var serveErrors atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveErrors.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/InRelease":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "inrelease-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	// Online run: detects and caches the InRelease-only format.
	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("first BuildRepoConfigs failed: %v", err)
	}
	if len(configs) == 0 || configs[0].ReleaseSign != inReleaseSentinel {
		t.Fatalf("expected first run to detect InRelease, got configs: %+v", configs)
	}

	// Simulate a transient repository outage: both probes now answer 5xx.
	serveErrors.Store(true)

	configs, err = BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("BuildRepoConfigs during a transient 5xx outage should fall back to the cached format, got error: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config during the 5xx outage")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign != inReleaseSentinel {
			t.Errorf("5xx outage reverted to classic format: ReleaseSign = %q, want %q", cfg.ReleaseSign, inReleaseSentinel)
		}
	}
}

// TestBuildRepoConfigs_ClassicSignErrorStillDetectsHealthyInRelease is a
// regression test: a transient 5xx on the classic Release.gpg probe, with NO
// cached verdict yet (first-ever probe of this repository), must not abort
// resolution before the InRelease probe is even attempted — if InRelease is
// actually healthy, it must still be selected.
func TestBuildRepoConfigs_ClassicSignErrorStillDetectsHealthyInRelease(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		case "/dists/stable/Release.gpg":
			w.WriteHeader(http.StatusInternalServerError) // transient outage, no cache entry yet
		case "/dists/stable/InRelease":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "inrelease-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("expected the healthy InRelease probe to be used despite the Release.gpg 500, got error: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign != inReleaseSentinel {
			t.Errorf("expected InRelease to be selected despite the Release.gpg probe error, got ReleaseSign = %q", cfg.ReleaseSign)
		}
	}
}

// TestBuildRepoConfigs_ProbeErrorWithNoCacheFallsBackToClassicURLs is a
// regression test: when BOTH release-format probes fail with a real error
// (not a status-0/nil-err offline condition probeURL recognizes, e.g. a
// connection reset) and there is no cached verdict yet (first-ever probe of
// this repository, as happens when this format-detection code runs for the
// first time against a repo built before it existed), BuildRepoConfigs must
// not abort — it should fall back to the classic Release/Release.gpg URLs so
// ParseRepositoryMetadata's own offline cache fallback still gets a chance.
func TestBuildRepoConfigs_ProbeErrorWithNoCacheFallsBackToClassicURLs(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/stable/Release.gpg", "/dists/stable/InRelease":
			// Force a real error (not the offline-error allowlist in probeURL,
			// which recognizes eof/timeout/connection refused/no such
			// host/context deadline exceeded as "not found") by resetting the
			// TCP connection instead of responding.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("ResponseWriter does not support hijacking")
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			if tcpConn, ok := conn.(*net.TCPConn); ok {
				_ = tcpConn.SetLinger(0)
			}
			conn.Close()
		case "/dists/stable/main/binary-amd64/Packages.gz":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	repos := []Repository{{
		ID:       "broken-probe-repo",
		Codename: "stable",
		URL:      server.URL,
		PKey:     "dummy-key",
	}}

	configs, err := BuildRepoConfigs(repos, "amd64")
	if err != nil {
		t.Fatalf("expected BuildRepoConfigs to fall back to classic URLs instead of aborting when release-format probes error with no cached verdict, got error: %v", err)
	}
	if len(configs) == 0 {
		t.Fatalf("expected at least one repo config")
	}
	for _, cfg := range configs {
		if cfg.ReleaseSign == inReleaseSentinel {
			t.Errorf("expected the classic fallback (not InRelease) when the probes themselves errored, got ReleaseSign = %q", cfg.ReleaseSign)
		}
		if cfg.ReleaseFile == "" || cfg.ReleaseSign == "" {
			t.Errorf("expected classic Release/Release.gpg URLs to be preserved as a fallback, got ReleaseFile=%q ReleaseSign=%q", cfg.ReleaseFile, cfg.ReleaseSign)
		}
	}
}

func TestRepoMetadataBuildPathSeparatesRepositories(t *testing.T) {
	first := repoMetadataBuildPath("noble", "http://archive.ubuntu.com/ubuntu", "noble", "amd64", "universe", "http://archive.ubuntu.com/ubuntu/dists/noble/universe/binary-amd64/Packages.gz")
	second := repoMetadataBuildPath("noble", "https://packages.example.invalid/repo", "noble", "amd64", "universe", "https://packages.example.invalid/repo/dists/noble/universe/binary-amd64/Packages.gz")
	if first == second {
		t.Fatalf("metadata paths collide: %q", first)
	}
	if first != repoMetadataBuildPath("noble", "http://archive.ubuntu.com/ubuntu", "noble", "amd64", "universe", "http://archive.ubuntu.com/ubuntu/dists/noble/universe/binary-amd64/Packages.gz") {
		t.Fatalf("metadata path is not deterministic: %q", first)
	}
}

func TestStripDebEpoch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "version with epoch", input: "4:9.1.0+git", want: "9.1.0+git"},
		{name: "trim surrounding spaces", input: " 2:1.0 ", want: "1.0"},
		{name: "no epoch", input: "1.2.3", want: "1.2.3"},
		{name: "colon at first position is unchanged", input: ":1.2.3", want: ":1.2.3"},
		{name: "empty string", input: "", want: ""},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := stripDebEpoch(tt.input)
			if got != tt.want {
				t.Fatalf("stripDebEpoch(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestRequirementCandidates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{name: "empty requirement", input: "", want: nil},
		{name: "plain package", input: "bash", want: []string{"bash"}},
		{
			name:  "version pinned with epoch",
			input: "qemu-system_4:9.1.0+git20251029",
			want: []string{
				"qemu-system_4:9.1.0+git20251029",
				"qemu-system_4",
				"qemu-system",
				"qemu-system_9.1.0+git20251029",
			},
		},
		{
			name:  "dependency expression adds cleaned candidate",
			input: "libc6 (>= 2.34)",
			want: []string{
				"libc6 (>= 2.34)",
				"libc6",
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := requirementCandidates(tt.input)
			if len(got) != len(tt.want) {
				t.Fatalf("requirementCandidates(%q) len = %d, want %d (%v)", tt.input, len(got), len(tt.want), got)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("requirementCandidates(%q)[%d] = %q, want %q (full=%v)", tt.input, i, got[i], tt.want[i], got)
				}
			}
		})
	}
}

func TestLoadDebPackageInfosFromMetadataCache(t *testing.T) {
	origRepoCfg := RepoCfg
	origRepoCfgs := RepoCfgs
	origUserRepoCfgs := UserRepoCfgs
	origLocalUserRepoCfgs := LocalUserRepoCfgs
	t.Cleanup(func() {
		RepoCfg = origRepoCfg
		RepoCfgs = origRepoCfgs
		UserRepoCfgs = origUserRepoCfgs
		LocalUserRepoCfgs = origLocalUserRepoCfgs
	})

	dirDefault := t.TempDir()
	dirUser := t.TempDir()
	dirInvalid := t.TempDir()

	defaultPkgs := []ospackage.PackageInfo{{
		Name:    "bash",
		Version: "1.0",
		URL:     "https://repo.example/pool/bash_1.0_amd64.deb",
		Type:    "deb",
	}}
	if err := saveParsedPackageCache(
		filepath.Join(dirDefault, "packages.parsed.json"), "sum-default", nil, defaultPkgs,
	); err != nil {
		t.Fatalf("failed to write default metadata cache: %v", err)
	}

	userPkgs := []ospackage.PackageInfo{{
		Name:    "coreutils",
		Version: "9.0",
		URL:     "https://repo.example/pool/coreutils_9.0_amd64.deb",
		Type:    "deb",
	}}
	if err := saveParsedPackageCache(
		filepath.Join(dirUser, "packages.parsed.json"), "sum-user", nil, userPkgs,
	); err != nil {
		t.Fatalf("failed to write user metadata cache: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dirInvalid, "packages.parsed.json"), []byte("{invalid-json"), 0644); err != nil {
		t.Fatalf("failed to write invalid metadata cache: %v", err)
	}

	RepoCfg = RepoConfig{BuildPath: dirDefault}
	RepoCfgs = []RepoConfig{{BuildPath: dirDefault}, {BuildPath: dirInvalid}}
	UserRepoCfgs = []RepoConfig{{BuildPath: dirUser}}
	LocalUserRepoCfgs = nil

	got := loadDebPackageInfosFromMetadataCache()
	if len(got) != 2 {
		t.Fatalf("loadDebPackageInfosFromMetadataCache() returned %d packages, want 2", len(got))
	}

	if got[0].Name != "bash" || got[1].Name != "coreutils" {
		t.Fatalf("unexpected package order/content: %#v", got)
	}
}

func writeCachedDebs(t *testing.T, dir string, files ...string) {
	t.Helper()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0644); err != nil {
			t.Fatalf("failed to write cached deb %s: %v", f, err)
		}
	}
}

func TestIsDebPackageCacheOutdated(t *testing.T) {
	tmpDir := t.TempDir()
	writeCachedDebs(t, tmpDir, "bash_1.0_amd64.deb", "coreutils_1.0_amd64.deb")

	outdated, missing, present, err := isDebPackageCacheOutdated(
		[]string{"bash_1.0_amd64.deb", "coreutils_1.0_amd64.deb"}, tmpDir)
	if err != nil {
		t.Fatalf("isDebPackageCacheOutdated returned error: %v", err)
	}
	if outdated {
		t.Fatalf("expected cache to be up-to-date, missing=%v", missing)
	}
	if len(present) != 2 || present[0] != "bash_1.0_amd64.deb" || present[1] != "coreutils_1.0_amd64.deb" {
		t.Fatalf("present = %v, want required files in order", present)
	}

	outdated, missing, _, err = isDebPackageCacheOutdated(
		[]string{"bash_1.0_amd64.deb", "curl_8.0_amd64.deb"}, tmpDir)
	if err != nil {
		t.Fatalf("isDebPackageCacheOutdated returned error: %v", err)
	}
	if !outdated {
		t.Fatalf("expected cache to be outdated")
	}
	if len(missing) != 1 || missing[0] != "curl_8.0_amd64.deb" {
		t.Fatalf("expected missing=[curl_8.0_amd64.deb], got %v", missing)
	}
}

// A cached older version of a package must not satisfy a requirement for the
// newly resolved version: it would leave the stale file in the build while the
// repo index (and a fresh-cache build) uses the newer one.
func TestIsDebPackageCacheOutdated_OlderCachedVersionIsMissing(t *testing.T) {
	const (
		oldDeb = "ca-certificates_20260816ubuntu0.24.04.1_all.deb"
		newDeb = "ca-certificates_20260816ubuntu0.24.04.2_all.deb"
	)
	tmpDir := t.TempDir()
	writeCachedDebs(t, tmpDir, oldDeb, "bash_5.2_amd64.deb")

	outdated, missing, present, err := isDebPackageCacheOutdated(
		[]string{newDeb, "bash_5.2_amd64.deb"}, tmpDir)
	if err != nil {
		t.Fatalf("isDebPackageCacheOutdated returned error: %v", err)
	}
	if !outdated {
		t.Fatalf("expected cache with only the older version to be outdated")
	}
	if len(missing) != 1 || missing[0] != newDeb {
		t.Fatalf("missing = %v, want [%s]", missing, newDeb)
	}
	for _, f := range present {
		if f == oldDeb {
			t.Fatalf("stale file %s reported as satisfying the requirement", oldDeb)
		}
	}
}

func TestIsDebPackageCacheOutdated_IgnoresUnrequiredCachedFiles(t *testing.T) {
	tmpDir := t.TempDir()
	writeCachedDebs(t, tmpDir, "bash_5.2_amd64.deb", "leftover_1.0_amd64.deb")

	outdated, _, present, err := isDebPackageCacheOutdated([]string{"bash_5.2_amd64.deb"}, tmpDir)
	if err != nil {
		t.Fatalf("isDebPackageCacheOutdated returned error: %v", err)
	}
	if outdated {
		t.Fatalf("expected cache to be up-to-date")
	}
	if len(present) != 1 || present[0] != "bash_5.2_amd64.deb" {
		t.Fatalf("present = %v, want only the required file", present)
	}
}

func TestIsDebPackageCacheOutdated_EpochVersionFile(t *testing.T) {
	const f = "qemu-system_4%3a9.1.0+git20251029-ppa1-noble3_amd64.deb"
	tmpDir := t.TempDir()
	writeCachedDebs(t, tmpDir, f)

	outdated, missing, _, err := isDebPackageCacheOutdated([]string{f}, tmpDir)
	if err != nil {
		t.Fatalf("isDebPackageCacheOutdated returned error: %v", err)
	}
	if outdated {
		t.Fatalf("expected epoch-versioned cached file to satisfy requirement, missing=%v", missing)
	}
}

func TestClearDebPackageCache(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(dir string)
		wantLeft []string // non-.deb files that must survive
	}{
		{
			name: "clears all deb files",
			setup: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, "bash_1.0_amd64.deb"), []byte("x"), 0644)
				_ = os.WriteFile(filepath.Join(dir, "curl_1.0_amd64.deb"), []byte("x"), 0644)
			},
		},
		{
			name: "leaves non-deb files untouched",
			setup: func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, "bash_1.0_amd64.deb"), []byte("x"), 0644)
				_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0644)
			},
			wantLeft: []string{"notes.txt"},
		},
		{
			name: "clears deb files in nested subdirectories",
			setup: func(dir string) {
				nested := filepath.Join(dir, "chrootenv")
				if err := os.MkdirAll(nested, 0755); err != nil {
					t.Fatalf("failed to create nested directory: %v", err)
				}
				for _, p := range []string{
					filepath.Join(dir, "bash_1.0_amd64.deb"),
					filepath.Join(nested, "libsystemd0_255.4-1ubuntu8.15-ecir8_amd64.deb"),
					filepath.Join(nested, "keep.txt"),
				} {
					if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
						t.Fatalf("failed to write %s: %v", p, err)
					}
				}
			},
			wantLeft: []string{"chrootenv/keep.txt"},
		},
		{
			name:  "empty cache dir is a no-op",
			setup: func(dir string) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.setup(dir)

			if err := clearDebPackageCache(dir); err != nil {
				t.Fatalf("clearDebPackageCache() unexpected error: %v", err)
			}

			var debs []string
			walkErr := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() || filepath.Ext(d.Name()) != ".deb" {
					return nil
				}
				debs = append(debs, path)
				return nil
			})
			if walkErr != nil {
				t.Fatalf("failed to walk test cache dir: %v", walkErr)
			}
			if len(debs) != 0 {
				t.Errorf("expected no .deb files after clear, got %v", debs)
			}

			for _, name := range tt.wantLeft {
				if _, statErr := os.Stat(filepath.Join(dir, name)); os.IsNotExist(statErr) {
					t.Errorf("expected file %s to survive cache clear, but it was removed", name)
				}
			}
		})
	}
}

func TestClearDebMetadataCache(t *testing.T) {
	origRepoCfg := RepoCfg
	origRepoCfgs := RepoCfgs
	defer func() {
		RepoCfg = origRepoCfg
		RepoCfgs = origRepoCfgs
	}()

	metaDir1 := t.TempDir()
	metaDir2 := t.TempDir()

	if err := os.WriteFile(filepath.Join(metaDir1, "packages.parsed.json"), []byte("{}"), 0644); err != nil {
		t.Fatalf("failed to write metadata cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(metaDir2, "packages.parsed.json"), []byte("{}"), 0644); err != nil {
		t.Fatalf("failed to write metadata cache: %v", err)
	}

	RepoCfg = RepoConfig{BuildPath: metaDir1}
	RepoCfgs = []RepoConfig{{BuildPath: metaDir2}}

	pkgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pkgDir, "bash_1.0_amd64.deb"), []byte("x"), 0644); err != nil {
		t.Fatalf("failed to write deb: %v", err)
	}

	if err := clearDebPackageCache(pkgDir); err != nil {
		t.Fatalf("clearDebPackageCache() unexpected error: %v", err)
	}

	for i, dir := range []string{metaDir1, metaDir2} {
		f := filepath.Join(dir, "packages.parsed.json")
		if _, statErr := os.Stat(f); !os.IsNotExist(statErr) {
			t.Errorf("expected packages.parsed.json in build path %d (%s) to be removed", i, dir)
		}
	}
}

func TestClearDebPackageCache_MissingDirIsNoOp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "does-not-exist")

	if err := clearDebPackageCache(dir); err != nil {
		t.Fatalf("clearDebPackageCache() unexpected error for missing dir: %v", err)
	}
}

// TestUserPackages tests the UserPackages function
func TestUserPackages(t *testing.T) {
	// Save original values
	origUserRepo := UserRepo
	origArch := Architecture
	defer func() {
		UserRepo = origUserRepo
		Architecture = origArch
	}()

	tests := []struct {
		name          string
		setupUserRepo func()
		expectError   bool
		errorContains string
	}{
		{
			name: "empty user repo",
			setupUserRepo: func() {
				UserRepo = nil
				Architecture = "amd64"
			},
			expectError: false,
		},
		{
			name: "placeholder URLs - should return empty package list",
			setupUserRepo: func() {
				UserRepo = []config.PackageRepository{
					{
						URL:      "<URL>",
						Codename: "stable",
						PKey:     "dummy-key",
					},
					{
						URL:      "",
						Codename: "stable",
						PKey:     "dummy-key",
					},
				}
				Architecture = "amd64"
			},
			expectError: false,
		},
		{
			name: "invalid user repo URL - should fail",
			setupUserRepo: func() {
				UserRepo = []config.PackageRepository{
					{
						URL:      "http://invalid-url.example.com",
						Codename: "stable",
						PKey:     "dummy-key",
					},
				}
				Architecture = "amd64"
			},
			expectError:   true,
			errorContains: "building user repo configs failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupUserRepo()

			packages, err := UserPackages()

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				// packages can be nil or empty slice, both are acceptable for empty repos
				_ = packages // Use the variable to avoid "declared and not used" error
			}
		})
	}
}

// TestCheckFileExists tests the checkFileExists function
func TestCheckFileExists(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/exists":
			w.WriteHeader(http.StatusOK)
		case "/notfound":
			w.WriteHeader(http.StatusNotFound)
		case "/servererror":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	tests := []struct {
		name     string
		url      string
		expected bool
	}{
		{
			name:     "file exists",
			url:      server.URL + "/exists",
			expected: true,
		},
		{
			name:     "file not found",
			url:      server.URL + "/notfound",
			expected: false,
		},
		{
			name:     "server error",
			url:      server.URL + "/servererror",
			expected: false,
		},
		{
			name:     "invalid URL",
			url:      "invalid-url",
			expected: false,
		},
		{
			name:     "empty URL",
			url:      "",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, _ := checkFileExists(tt.url)
			if result != tt.expected {
				t.Errorf("Expected %v, got %v", tt.expected, result)
			}
		})
	}
}

func TestCheckFileExists_UsesCacheOffline(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	url := server.URL + "/exists"
	first, err := checkFileExists(url)
	if err != nil {
		t.Fatalf("first checkFileExists failed: %v", err)
	}
	if !first {
		t.Fatalf("expected first checkFileExists to return true")
	}

	server.Close()

	second, err := checkFileExists(url)
	if err != nil {
		t.Fatalf("second checkFileExists should use cache and work offline: %v", err)
	}
	if !second {
		t.Fatalf("expected cached checkFileExists to return true")
	}
}

func TestGetPackagesNames_UsesCachedURLOffline(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dists/stable/main/binary-amd64/Packages.gz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	baseURL := server.URL
	first, err := GetPackagesNames(baseURL, "stable", "amd64", "main")
	if err != nil {
		t.Fatalf("first GetPackagesNames failed: %v", err)
	}
	if first == "" {
		t.Fatalf("expected first GetPackagesNames to return URL")
	}

	server.Close()

	second, err := GetPackagesNames(baseURL, "stable", "amd64", "main")
	if err != nil {
		t.Fatalf("second GetPackagesNames should use cache and work offline: %v", err)
	}
	if second == "" {
		t.Fatalf("expected cached GetPackagesNames to return URL")
	}
	if second != first {
		t.Fatalf("expected cached URL %q, got %q", first, second)
	}
}

// TestValidate tests the Validate function
func TestValidate(t *testing.T) {
	// Save original PkgChecksum
	origPkgChecksum := PkgChecksum
	defer func() {
		PkgChecksum = origPkgChecksum
	}()

	tests := []struct {
		name          string
		setupFiles    func(tempDir string) error
		setupChecksum func()
		expectError   bool
		errorContains string
	}{
		{
			name: "no DEB files",
			setupFiles: func(tempDir string) error {
				// Create an empty directory
				return nil
			},
			setupChecksum: func() {
				PkgChecksum = nil
			},
			expectError: false,
		},
		{
			name: "valid DEB file",
			setupFiles: func(tempDir string) error {
				// Create a test DEB file
				debPath := filepath.Join(tempDir, "test.deb")
				content := []byte("test deb content")
				return os.WriteFile(debPath, content, 0644)
			},
			setupChecksum: func() {
				// This will fail because we don't have the actual checksum
				PkgChecksum = []pkgChecksum{
					{
						Name:     "test.deb",
						Checksum: "wrongchecksum",
					},
				}
			},
			expectError:   true,
			errorContains: "failed verification",
		},
		{
			name: "DEB file without checksum",
			setupFiles: func(tempDir string) error {
				debPath := filepath.Join(tempDir, "missing.deb")
				content := []byte("missing deb content")
				return os.WriteFile(debPath, content, 0644)
			},
			setupChecksum: func() {
				PkgChecksum = []pkgChecksum{
					{
						Name:     "other.deb",
						Checksum: "somechecksum",
					},
				}
			},
			expectError:   true,
			errorContains: "failed verification",
		},
		{
			name: "invalid directory",
			setupFiles: func(tempDir string) error {
				// Don't create the directory
				return nil
			},
			setupChecksum: func() {
				PkgChecksum = nil
			},
			expectError: false, // Glob on non-existent directory returns empty, which is valid
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "validate_test")
			if err != nil {
				t.Fatalf("Failed to create temp directory: %v", err)
			}
			defer os.RemoveAll(tempDir)

			if err := tt.setupFiles(tempDir); err != nil {
				t.Fatalf("Failed to setup test files: %v", err)
			}

			tt.setupChecksum()

			files, err := filepath.Glob(filepath.Join(tempDir, "*.deb"))
			if err != nil {
				t.Fatalf("Failed to glob deb files: %v", err)
			}
			var debFiles []string
			for _, f := range files {
				debFiles = append(debFiles, filepath.Base(f))
			}

			err = Validate(tempDir, debFiles)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
			}
		})
	}
}

// TestResolve tests the Resolve function
func TestResolve(t *testing.T) {
	// Save original PkgChecksum
	origPkgChecksum := PkgChecksum
	defer func() {
		PkgChecksum = origPkgChecksum
	}()

	tests := []struct {
		name          string
		req           []ospackage.PackageInfo
		all           []ospackage.PackageInfo
		expectError   bool
		errorContains string
	}{
		{
			name: "empty request",
			req:  []ospackage.PackageInfo{},
			all: []ospackage.PackageInfo{
				{
					Name: "test-pkg",
					URL:  "http://example.com/test-pkg.deb",
					Checksums: []ospackage.Checksum{
						{Algorithm: "SHA256", Value: "abc123"},
					},
				},
			},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset PkgChecksum for each test
			PkgChecksum = []pkgChecksum{}

			resolved, err := Resolve(tt.req, tt.all)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if resolved == nil {
					t.Error("Expected resolved packages to be non-nil")
				}
				// Verify that PkgChecksum was populated
				if len(PkgChecksum) != len(tt.all) {
					t.Errorf("Expected PkgChecksum length %d, got %d", len(tt.all), len(PkgChecksum))
				}
			}
		})
	}
}

// TestMatchRequested tests the MatchRequested function
func TestMatchRequested(t *testing.T) {
	tests := []struct {
		name          string
		requests      []string
		all           []ospackage.PackageInfo
		expectError   bool
		errorContains string
		expectedCount int
	}{
		{
			name:     "empty request",
			requests: []string{},
			all: []ospackage.PackageInfo{
				{Name: "pkg1", URL: "http://example.com/pkg1.deb"},
			},
			expectError:   false,
			expectedCount: 0,
		},
		{
			name:     "found package",
			requests: []string{"pkg1"},
			all: []ospackage.PackageInfo{
				{Name: "pkg1", URL: "http://example.com/pkg1.deb"},
				{Name: "pkg2", URL: "http://example.com/pkg2.deb"},
			},
			expectError:   false,
			expectedCount: 1,
		},
		{
			name:     "missing package",
			requests: []string{"nonexistent"},
			all: []ospackage.PackageInfo{
				{Name: "pkg1", URL: "http://example.com/pkg1.deb"},
			},
			expectError:   true,
			errorContains: "not found",
		},
		{
			name:     "mixed found and missing",
			requests: []string{"pkg1", "nonexistent"},
			all: []ospackage.PackageInfo{
				{Name: "pkg1", URL: "http://example.com/pkg1.deb"},
			},
			expectError:   true,
			errorContains: "not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matched, err := MatchRequested(tt.requests, tt.all)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if len(matched) != tt.expectedCount {
					t.Errorf("Expected %d matched packages, got %d", tt.expectedCount, len(matched))
				}
			}
		})
	}
}

func TestMatchRequestedKernelWildcardVersion(t *testing.T) {
	ConfigureKernelSelection([]string{"linux-image-generic*"}, "6.14")
	defer ConfigureKernelSelection(nil, "")

	all := []ospackage.PackageInfo{
		{
			Name:    "linux-image-generic-hwe-24.04",
			Version: "6.13.0-10.10~24.04.1",
			URL:     "pool/main/l/linux-meta-hwe-6.13/linux-image-generic-hwe-24.04_6.13.0-10.10~24.04.1_amd64.deb",
		},
		{
			Name:    "linux-image-generic-hwe-24.04",
			Version: "6.14.2.1.0",
			URL:     "pool/main/l/linux-meta-hwe-6.14/linux-image-generic-hwe-24.04_6.14.2.1.0_amd64.deb",
		},
	}

	matched, err := MatchRequested([]string{"linux-image-generic*"}, all)
	if err != nil {
		t.Fatalf("expected wildcard kernel request to resolve, got error: %v", err)
	}

	if len(matched) != 1 {
		t.Fatalf("expected one resolved package, got %d", len(matched))
	}

	if matched[0].Version != "6.14.2.1.0" {
		t.Fatalf("expected kernel version-compatible package, got %q", matched[0].Version)
	}
}

// TestMatchRequestedKernelWildcardMultiplePicksLatest confirms that a kernel
// wildcard expanding to more than one kernel package installs only the latest
// version instead of every match.
func TestMatchRequestedKernelWildcardMultiplePicksLatest(t *testing.T) {
	ConfigureKernelSelection([]string{"linux-image-generic*"}, "")
	defer ConfigureKernelSelection(nil, "")

	all := []ospackage.PackageInfo{
		{
			Name:    "linux-image-generic",
			Version: "6.8.0-138.138",
			URL:     "pool/main/l/linux-meta/linux-image-generic_6.8.0-138.138_amd64.deb",
		},
		{
			Name:    "linux-image-generic-hwe-24.04",
			Version: "6.14.2.1.0",
			URL:     "pool/main/l/linux-meta-hwe-6.14/linux-image-generic-hwe-24.04_6.14.2.1.0_amd64.deb",
		},
	}

	matched, err := MatchRequested([]string{"linux-image-generic*"}, all)
	if err != nil {
		t.Fatalf("expected wildcard kernel request to resolve, got error: %v", err)
	}

	if len(matched) != 1 {
		t.Fatalf("expected only the latest kernel, got %d packages", len(matched))
	}

	if matched[0].Name != "linux-image-generic-hwe-24.04" || matched[0].Version != "6.14.2.1.0" {
		t.Fatalf("expected latest kernel linux-image-generic-hwe-24.04 (6.14.2.1.0), got %s (%s)",
			matched[0].Name, matched[0].Version)
	}
}

// TestMatchRequestedMultipleExplicitKernelsAllowed confirms that explicitly
// listing several exact kernel packages is intentional and is NOT blocked by
// the wildcard multi-match guard.
func TestMatchRequestedMultipleExplicitKernelsAllowed(t *testing.T) {
	ConfigureKernelSelection([]string{"linux-image-generic", "linux-image-generic-hwe-24.04"}, "")
	defer ConfigureKernelSelection(nil, "")

	all := []ospackage.PackageInfo{
		{
			Name:    "linux-image-generic",
			Version: "6.8.0-138.138",
			URL:     "pool/main/l/linux-meta/linux-image-generic_6.8.0-138.138_amd64.deb",
		},
		{
			Name:    "linux-image-generic-hwe-24.04",
			Version: "6.14.2.1.0",
			URL:     "pool/main/l/linux-meta-hwe-6.14/linux-image-generic-hwe-24.04_6.14.2.1.0_amd64.deb",
		},
	}

	matched, err := MatchRequested([]string{"linux-image-generic", "linux-image-generic-hwe-24.04"}, all)
	if err != nil {
		t.Fatalf("expected explicit multi-kernel request to succeed, got error: %v", err)
	}

	if len(matched) != 2 {
		t.Fatalf("expected both explicit kernels resolved, got %d", len(matched))
	}
}

// TestExpandKernelInstallNames confirms a kernel glob is rewritten to the single
// newest resolved package name (so apt is not handed a glob), while non-glob
// entries and globs with no resolved match pass through unchanged.
func TestExpandKernelInstallNames(t *testing.T) {
	resolved := []ospackage.PackageInfo{
		{Name: "linux-image-generic", Version: "6.8.0-138.138"},
		{Name: "linux-image-generic-6.8", Version: "6.8.0-138.138"},
		{Name: "linux-image-generic-6.14", Version: "6.14.0-37.37~24.04.1"},
		{Name: "linux-image-generic-7.0", Version: "7.0.0-30.30~24.04.1"},
		{Name: "linux-image-generic-hwe-24.04-edge", Version: "7.0.0-30.30~24.04.1"},
		{Name: "linux-image-7.0.0-30-generic", Version: "7.0.0-30.30"},
		{Name: "systemd", Version: "255"},
	}

	tests := []struct {
		name      string
		kernelPkg []string
		want      []string
	}{
		{
			name:      "glob expands to the newest matching meta only",
			kernelPkg: []string{"linux-image-generic*"},
			want:      []string{"linux-image-generic-7.0"},
		},
		{
			name:      "exact name passes through",
			kernelPkg: []string{"linux-image-generic-hwe-24.04-edge"},
			want:      []string{"linux-image-generic-hwe-24.04-edge"},
		},
		{
			name:      "glob with no match falls back to the pattern",
			kernelPkg: []string{"linux-image-lowlatency*"},
			want:      []string{"linux-image-lowlatency*"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExpandKernelInstallNames(tt.kernelPkg, resolved)
			if len(got) != len(tt.want) {
				t.Fatalf("expected %v, got %v", tt.want, got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("expected %v, got %v", tt.want, got)
				}
			}
		})
	}
}

// TestSelectedKernelPackagesRespectsVersionPin confirms MatchRequested records
// the concrete kernel it resolved (honoring a pinned kernel version), and that
// expanding the install glob against that selection is not overridden by a newer
// kernel that may linger in the cache-derived BOM.
func TestSelectedKernelPackagesRespectsVersionPin(t *testing.T) {
	ConfigureKernelSelection([]string{"linux-image-generic*"}, "6.14")
	defer ConfigureKernelSelection(nil, "")

	all := []ospackage.PackageInfo{
		{
			Name:    "linux-image-generic-6.14",
			Version: "6.14.0-37.37~24.04.1",
			URL:     "pool/main/l/linux-meta-hwe-6.14/linux-image-generic-6.14_6.14.0-37.37~24.04.1_amd64.deb",
		},
		{
			Name:    "linux-image-generic-7.0",
			Version: "7.0.0-30.30~24.04.1",
			URL:     "pool/main/l/linux-meta-7.0/linux-image-generic-7.0_7.0.0-30.30~24.04.1_amd64.deb",
		},
	}

	if _, err := MatchRequested([]string{"linux-image-generic*"}, all); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	sel := SelectedKernelPackages()
	if len(sel) != 1 || sel[0].Name != "linux-image-generic-6.14" {
		t.Fatalf("expected recorded selection [linux-image-generic-6.14], got %v", sel)
	}

	// A cache-derived BOM containing a newer 7.0 meta must not override the pin.
	install := ExpandKernelInstallNames([]string{"linux-image-generic*"}, sel)
	if len(install) != 1 || install[0] != "linux-image-generic-6.14" {
		t.Fatalf("expected install list [linux-image-generic-6.14], got %v", install)
	}
}

// TestWriteArrayToFile tests the WriteArrayToFile function
func TestWriteArrayToFile(t *testing.T) {
	// Save original ReportPath
	origReportPath := ReportPath
	defer func() {
		ReportPath = origReportPath
	}()

	tests := []struct {
		name          string
		arr           []string
		title         string
		setupDir      func() (string, error)
		expectError   bool
		errorContains string
	}{
		{
			name:  "empty array",
			arr:   []string{},
			title: "Test Report",
			setupDir: func() (string, error) {
				tempDir, err := os.MkdirTemp("", "report_test")
				if err != nil {
					return "", err
				}
				ReportPath = tempDir
				return tempDir, nil
			},
			expectError: false,
		},
		{
			name:  "single item",
			arr:   []string{"missing-pkg"},
			title: "Missing Packages",
			setupDir: func() (string, error) {
				tempDir, err := os.MkdirTemp("", "report_test")
				if err != nil {
					return "", err
				}
				ReportPath = tempDir
				return tempDir, nil
			},
			expectError: false,
		},
		{
			name:  "multiple items",
			arr:   []string{"pkg1", "pkg2", "pkg3"},
			title: "Test Items",
			setupDir: func() (string, error) {
				tempDir, err := os.MkdirTemp("", "report_test")
				if err != nil {
					return "", err
				}
				ReportPath = tempDir
				return tempDir, nil
			},
			expectError: false,
		},
		{
			name:  "title with spaces",
			arr:   []string{"test"},
			title: "Title With Spaces",
			setupDir: func() (string, error) {
				tempDir, err := os.MkdirTemp("", "report_test")
				if err != nil {
					return "", err
				}
				ReportPath = tempDir
				return tempDir, nil
			},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := tt.setupDir()
			if err != nil {
				t.Fatalf("Failed to setup test directory: %v", err)
			}
			if tempDir != "" {
				defer os.RemoveAll(tempDir)
			}

			filename, err := WriteArrayToFile(tt.arr, tt.title)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && err != nil && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if filename == "" {
					t.Error("Expected non-empty filename")
				}

				// Verify the file was created
				if _, statErr := os.Stat(filename); os.IsNotExist(statErr) {
					t.Errorf("File %s was not created", filename)
				} else {
					// Verify the file content
					content, readErr := os.ReadFile(filename)
					if readErr != nil {
						t.Errorf("Failed to read created file: %v", readErr)
					} else {
						var report struct {
							ReportType string   `json:"report_type"`
							Missing    []string `json:"missing"`
						}
						if jsonErr := json.Unmarshal(content, &report); jsonErr != nil {
							t.Errorf("Failed to parse JSON: %v", jsonErr)
						} else {
							if report.ReportType != "missing_packages_report" {
								t.Errorf("Expected report_type 'missing_packages_report', got %s", report.ReportType)
							}
							if len(report.Missing) != len(tt.arr) {
								t.Errorf("Expected %d missing items, got %d", len(tt.arr), len(report.Missing))
							}
							for i, item := range tt.arr {
								if i < len(report.Missing) && report.Missing[i] != item {
									t.Errorf("Expected missing item %s, got %s", item, report.Missing[i])
								}
							}
						}
					}
				}

				// Verify filename format
				expectedPrefix := strings.ReplaceAll(tt.title, " ", "_")
				if !strings.Contains(filename, expectedPrefix) {
					t.Errorf("Expected filename to contain %s, got %s", expectedPrefix, filename)
				}
				if !strings.HasSuffix(filename, ".json") {
					t.Errorf("Expected filename to end with .json, got %s", filename)
				}
			}
		})
	}
}

// TestDownloadPackagesComplete tests the DownloadPackagesComplete function
func TestDownloadPackagesComplete(t *testing.T) {
	// Save original values
	origRepoCfg := RepoCfg
	origRepoCfgs := RepoCfgs
	origUserRepo := UserRepo
	origPkgChecksum := PkgChecksum
	origGzHref := GzHref
	defer func() {
		RepoCfg = origRepoCfg
		RepoCfgs = origRepoCfgs
		UserRepo = origUserRepo
		PkgChecksum = origPkgChecksum
		GzHref = origGzHref
	}()

	tests := []struct {
		name          string
		pkgList       []string
		setup         func() error
		expectError   bool
		errorContains string
	}{
		{
			name:    "empty package list with multiple repos",
			pkgList: []string{},
			setup: func() error {
				// Setup multiple repos with invalid config
				RepoCfgs = []RepoConfig{
					{Name: "repo1", PkgList: "invalid-url1"},
					{Name: "repo2", PkgList: "invalid-url2"},
				}
				UserRepo = nil
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
		{
			name:    "empty package list with single repo fallback",
			pkgList: []string{},
			setup: func() error {
				// No multiple repos configured, should fallback to single
				RepoCfgs = []RepoConfig{}
				RepoCfg = RepoConfig{
					PkgList: "invalid-url",
				}
				UserRepo = nil
				GzHref = "invalid-gz"
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
		{
			name:    "valid package list but invalid configuration",
			pkgList: []string{"test-pkg"},
			setup: func() error {
				RepoCfgs = []RepoConfig{}
				RepoCfg = RepoConfig{
					PkgList: "invalid-url",
				}
				UserRepo = nil
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "download_complete_test")
			if err != nil {
				t.Fatalf("Failed to create temp directory: %v", err)
			}
			defer os.RemoveAll(tempDir)

			if err := tt.setup(); err != nil {
				t.Fatalf("Failed to setup test: %v", err)
			}

			downloadList, packageInfos, err := DownloadPackagesComplete(tt.pkgList, tempDir, "", nil, false)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if downloadList == nil {
					t.Error("Expected download list to be non-nil")
				}
				if packageInfos == nil {
					t.Error("Expected package infos to be non-nil")
				}
			}
		})
	}
}

func TestHandleDebCacheRetry(t *testing.T) {
	origCacheOutdatedFunc := isDebPackageCacheOutdatedFunc
	origClearCacheFunc := clearDebPackageCacheFunc
	t.Cleanup(func() {
		isDebPackageCacheOutdatedFunc = origCacheOutdatedFunc
		clearDebPackageCacheFunc = origClearCacheFunc
	})

	tests := []struct {
		name               string
		retried            bool
		wantHandled        bool
		wantClearCalls     int
		wantRetryCalls     int
		wantDownloadResult bool
	}{
		{
			name:               "clears cache and retries once on first outdated check",
			retried:            false,
			wantHandled:        true,
			wantClearCalls:     1,
			wantRetryCalls:     1,
			wantDownloadResult: true,
		},
		{
			name:               "does not clear cache or retry again after retry flag is set",
			retried:            true,
			wantHandled:        false,
			wantClearCalls:     0,
			wantRetryCalls:     0,
			wantDownloadResult: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			cacheChecks := 0
			clearCalls := 0
			retryCalls := 0

			isDebPackageCacheOutdatedFunc = func(requiredPackages []string, cacheDir string) (bool, []string, []string, error) {
				cacheChecks++
				return true, []string{"pkg-a"}, nil, nil
			}
			clearDebPackageCacheFunc = func(cacheDir string) error {
				clearCalls++
				return nil
			}

			gotDownloads, gotInfos, handled, err := handleDebCacheRetry(
				[]string{"pkg-a"},
				t.TempDir(),
				tt.retried,
				func() ([]string, []ospackage.PackageInfo, error) {
					retryCalls++
					return []string{"pkg-a_1.0_amd64.deb"}, []ospackage.PackageInfo{{Name: "pkg-a"}}, nil
				},
			)
			if err != nil {
				t.Fatalf("handleDebCacheRetry() error = %v", err)
			}
			if cacheChecks != 1 {
				t.Fatalf("cache state checks = %d, want 1", cacheChecks)
			}
			if handled != tt.wantHandled {
				t.Fatalf("handled = %v, want %v", handled, tt.wantHandled)
			}
			if clearCalls != tt.wantClearCalls {
				t.Fatalf("clear calls = %d, want %d", clearCalls, tt.wantClearCalls)
			}
			if retryCalls != tt.wantRetryCalls {
				t.Fatalf("retry calls = %d, want %d", retryCalls, tt.wantRetryCalls)
			}
			if tt.wantDownloadResult {
				if len(gotDownloads) != 1 {
					t.Fatalf("download result length = %d, want 1", len(gotDownloads))
				}
				if len(gotInfos) != 1 {
					t.Fatalf("package info length = %d, want 1", len(gotInfos))
				}
			} else {
				if len(gotDownloads) != 0 {
					t.Fatalf("download result length = %d, want 0", len(gotDownloads))
				}
				if len(gotInfos) != 0 {
					t.Fatalf("package info length = %d, want 0", len(gotInfos))
				}
			}
		})
	}
}

// TestDownloadPackages tests the DownloadPackages function
func TestDownloadPackages(t *testing.T) {
	// Save original values
	origRepoCfg := RepoCfg
	origRepoCfgs := RepoCfgs
	origUserRepo := UserRepo
	origPkgChecksum := PkgChecksum
	origGzHref := GzHref
	defer func() {
		RepoCfg = origRepoCfg
		RepoCfgs = origRepoCfgs
		UserRepo = origUserRepo
		PkgChecksum = origPkgChecksum
		GzHref = origGzHref
	}()

	tests := []struct {
		name          string
		pkgList       []string
		setup         func() error
		expectError   bool
		errorContains string
	}{
		{
			name:    "empty package list with multiple repos",
			pkgList: []string{},
			setup: func() error {
				// Set up multiple repos with invalid configuration
				RepoCfgs = []RepoConfig{
					{Name: "repo1", PkgList: "invalid-url1"},
				}
				UserRepo = nil
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
		{
			name:    "empty package list with single repo fallback",
			pkgList: []string{},
			setup: func() error {
				// No multiple repos configured - should fallback to single repo
				RepoCfgs = []RepoConfig{}
				RepoCfg = RepoConfig{}
				UserRepo = nil
				GzHref = ""
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
		{
			name:    "invalid configuration with multiple repos",
			pkgList: []string{"test-pkg"},
			setup: func() error {
				RepoCfgs = []RepoConfig{
					{
						Name:    "repo1",
						PkgList: "invalid-url",
					},
				}
				UserRepo = nil
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
		{
			name:    "invalid configuration with single repo fallback",
			pkgList: []string{"test-pkg"},
			setup: func() error {
				RepoCfgs = []RepoConfig{}
				RepoCfg = RepoConfig{
					PkgList: "invalid-url",
				}
				UserRepo = nil
				GzHref = "invalid-gz"
				return nil
			},
			expectError:   true,
			errorContains: "getting packages",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "download_test")
			if err != nil {
				t.Fatalf("Failed to create temp directory: %v", err)
			}
			defer os.RemoveAll(tempDir)

			if err := tt.setup(); err != nil {
				t.Fatalf("Failed to setup test: %v", err)
			}

			downloadList, err := DownloadPackages(tt.pkgList, tempDir, "", nil, false)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				if tt.errorContains != "" && !strings.Contains(err.Error(), tt.errorContains) {
					t.Errorf("Expected error to contain %q, got: %v", tt.errorContains, err)
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error but got: %v", err)
				}
				if downloadList == nil {
					t.Error("Expected download list to be non-nil")
				}
			}
		})
	}
}

// TestRepoConfig tests the RepoConfig struct
func TestRepoConfig(t *testing.T) {
	config := RepoConfig{
		Section:      "[main]",
		Name:         "Main Repository",
		PkgList:      "http://example.com/packages.gz",
		PkgPrefix:    "http://example.com",
		GPGCheck:     true,
		RepoGPGCheck: true,
		Enabled:      true,
		PbGPGKey:     "test-key",
		ReleaseFile:  "http://example.com/Release",
		ReleaseSign:  "http://example.com/Release.gpg",
		BuildPath:    filepath.Join(config.TempDir(), "builds", "main"),
		Arch:         "amd64",
	}

	// Verify all fields are set correctly
	if config.Section != "[main]" {
		t.Errorf("Expected Section '[main]', got %s", config.Section)
	}
	if config.Name != "Main Repository" {
		t.Errorf("Expected Name 'Main Repository', got %s", config.Name)
	}
	if config.PkgList != "http://example.com/packages.gz" {
		t.Errorf("Expected PkgList 'http://example.com/packages.gz', got %s", config.PkgList)
	}
	if !config.GPGCheck {
		t.Error("Expected GPGCheck to be true")
	}
	if !config.RepoGPGCheck {
		t.Error("Expected RepoGPGCheck to be true")
	}
	if !config.Enabled {
		t.Error("Expected Enabled to be true")
	}
}

// TestPkgChecksum tests the pkgChecksum struct
func TestPkgChecksum(t *testing.T) {
	checksum := pkgChecksum{
		Name:     "test-package.deb",
		Checksum: "abc123def456",
	}

	if checksum.Name != "test-package.deb" {
		t.Errorf("Expected Name 'test-package.deb', got %s", checksum.Name)
	}
	if checksum.Checksum != "abc123def456" {
		t.Errorf("Expected Checksum 'abc123def456', got %s", checksum.Checksum)
	}
}

// TestRepository tests the Repository struct
func TestRepository(t *testing.T) {
	repo := Repository{
		ID:        "test-repo-1",
		Codename:  "stable",
		URL:       "http://example.com/debian",
		PKey:      "test-gpg-key",
		Component: "main contrib",
	}

	// Verify all fields are set correctly
	if repo.ID != "test-repo-1" {
		t.Errorf("Expected ID 'test-repo-1', got %s", repo.ID)
	}
	if repo.Codename != "stable" {
		t.Errorf("Expected Codename 'stable', got %s", repo.Codename)
	}
	if repo.URL != "http://example.com/debian" {
		t.Errorf("Expected URL 'http://example.com/debian', got %s", repo.URL)
	}
	if repo.PKey != "test-gpg-key" {
		t.Errorf("Expected PKey 'test-gpg-key', got %s", repo.PKey)
	}
	if repo.Component != "main contrib" {
		t.Errorf("Expected Component 'main contrib', got %s", repo.Component)
	}
}

// TestGlobalVariables tests global variable initialization
func TestGlobalVariables(t *testing.T) {
	// Test that global variables can be modified
	origReportPath := ReportPath
	origRepoCfgs := RepoCfgs
	defer func() {
		ReportPath = origReportPath
		RepoCfgs = origRepoCfgs
	}()

	// Test default value
	if ReportPath != "builds" {
		t.Errorf("Expected default ReportPath 'builds', got %s", ReportPath)
	}

	// Test modification
	ReportPath = "custom-builds"
	if ReportPath != "custom-builds" {
		t.Errorf("Expected ReportPath 'custom-builds', got %s", ReportPath)
	}

	// Test that slices can be modified
	origPkgChecksum := PkgChecksum
	PkgChecksum = []pkgChecksum{
		{Name: "test1.deb", Checksum: "hash1"},
		{Name: "test2.deb", Checksum: "hash2"},
	}

	if len(PkgChecksum) != 2 {
		t.Errorf("Expected PkgChecksum length 2, got %d", len(PkgChecksum))
	}

	PkgChecksum = origPkgChecksum

	// Test RepoCfgs slice
	RepoCfgs = []RepoConfig{
		{
			Name:    "repo1",
			PkgList: "http://example.com/packages1",
			Arch:    "amd64",
		},
		{
			Name:    "repo2",
			PkgList: "http://example.com/packages2",
			Arch:    "arm64",
		},
	}

	if len(RepoCfgs) != 2 {
		t.Errorf("Expected RepoCfgs length 2, got %d", len(RepoCfgs))
	}

	if RepoCfgs[0].Name != "repo1" {
		t.Errorf("Expected RepoCfgs[0].Name 'repo1', got %s", RepoCfgs[0].Name)
	}

	if RepoCfgs[1].Arch != "arm64" {
		t.Errorf("Expected RepoCfgs[1].Arch 'arm64', got %s", RepoCfgs[1].Arch)
	}
}

// TestBuildDebPackageInfosFromCache_RecoversVersion asserts the cache-hit path
// recovers the package version from the .deb filename. Dropping it here made an
// upgraded package's SBOM entry carry an empty versionInfo, so a downstream
// name|version|url comparison reported the package as removed-and-re-added
// instead of upgraded.
func TestBuildDebPackageInfosFromCache_RecoversVersion(t *testing.T) {
	cacheDir := "/cache/pkgCache/ubuntu-ubuntu24-x86_64"
	files := []string{
		"linux-libc-dev_6.8.0-134.134_amd64.deb",
		"curl_8.5.0-2ubuntu10.10_amd64.deb",
		"weirdname.deb", // no version field: name kept, version empty
	}

	infos := buildDebPackageInfosFromCache(cacheDir, files)
	if len(infos) != len(files) {
		t.Fatalf("expected %d infos, got %d", len(files), len(infos))
	}

	byName := make(map[string]ospackage.PackageInfo, len(infos))
	for _, info := range infos {
		if info.Type != "deb" {
			t.Errorf("%s: type = %q, want deb", info.Name, info.Type)
		}
		byName[info.Name] = info
	}

	if p := byName["linux-libc-dev"]; p.Version != "6.8.0-134.134" {
		t.Errorf("linux-libc-dev version = %q, want 6.8.0-134.134", p.Version)
	}
	if p := byName["linux-libc-dev"]; p.URL != filepath.Join(cacheDir, files[0]) {
		t.Errorf("linux-libc-dev URL = %q, want cache path", p.URL)
	}
	if p := byName["curl"]; p.Version != "8.5.0-2ubuntu10.10" {
		t.Errorf("curl version = %q, want 8.5.0-2ubuntu10.10", p.Version)
	}
	if p := byName["weirdname"]; p.Version != "" {
		t.Errorf("weirdname version = %q, want empty", p.Version)
	}
}

// TestCheckFileExists_HeadRejectedFallsBackToGet covers CDN-backed APT mirrors
// that answer HEAD with a client error but serve the object over GET. Believing
// the HEAD made ICT report a working repository as unreachable.
func TestCheckFileExists_HeadRejectedFallsBackToGet(t *testing.T) {
	for _, headStatus := range []int{
		http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusMethodNotAllowed,
		http.StatusNotAcceptable,
		http.StatusNotImplemented,
	} {
		t.Run(http.StatusText(headStatus), func(t *testing.T) {
			resetURLExistenceCacheForTest(t)

			var sawRangedGet bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.WriteHeader(headStatus)
					return
				}
				if r.Header.Get("Range") != "" {
					sawRangedGet = true
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Package: firefox\n"))
			}))
			defer server.Close()

			exists, err := checkFileExists(server.URL + "/dists/mozilla/main/binary-amd64/Packages")
			if err != nil {
				t.Fatalf("checkFileExists returned error: %v", err)
			}
			if !exists {
				t.Errorf("expected file to be found via GET fallback after HEAD %d", headStatus)
			}
			if !sawRangedGet {
				t.Errorf("expected the GET fallback to request only the first byte")
			}
		})
	}
}

// TestCheckFileExists_NotFoundDoesNotRetry keeps the fallback narrow: a 404 is an
// unambiguous answer, so re-probing it would double requests across the
// arch/component fan-out for no benefit.
func TestCheckFileExists_NotFoundDoesNotRetry(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	var gets int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets++
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	exists, err := checkFileExists(server.URL + "/missing")
	if err != nil {
		t.Fatalf("checkFileExists returned error: %v", err)
	}
	if exists {
		t.Errorf("expected 404 to report absence")
	}
	if gets != 0 {
		t.Errorf("expected no GET retry for a 404, got %d", gets)
	}
}

// TestCheckFileExists_PartialContentCountsAsPresent covers servers that honour the
// Range header on the fallback and answer 206 rather than 200.
func TestCheckFileExists_PartialContentCountsAsPresent(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", "bytes 0-0/110695")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("P"))
	}))
	defer server.Close()

	exists, err := checkFileExists(server.URL + "/Packages")
	if err != nil {
		t.Fatalf("checkFileExists returned error: %v", err)
	}
	if !exists {
		t.Errorf("expected a 206 response to count as present")
	}
}

// TestGetPackagesNames_FallsBackToUncompressedPackages covers a repository that
// publishes only a plain Packages index, as packages.mozilla.org does.
func TestGetPackagesNames_FallsBackToUncompressedPackages(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	const wantPath = "/dists/mozilla/main/binary-amd64/Packages"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == wantPath {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	got, err := GetPackagesNames(server.URL, "mozilla", "amd64", "main")
	if err != nil {
		t.Fatalf("GetPackagesNames returned error: %v", err)
	}
	if got != server.URL+wantPath {
		t.Errorf("GetPackagesNames = %q, want %q", got, server.URL+wantPath)
	}
}

// TestGetPackagesNames_PrefersCompressedIndex guards the ordering: the plain
// Packages file is a last resort, not a replacement for Packages.gz.
func TestGetPackagesNames_PrefersCompressedIndex(t *testing.T) {
	resetURLExistenceCacheForTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	got, err := GetPackagesNames(server.URL, "noble", "amd64", "main")
	if err != nil {
		t.Fatalf("GetPackagesNames returned error: %v", err)
	}
	want := server.URL + "/dists/noble/main/binary-amd64/Packages.gz"
	if got != want {
		t.Errorf("GetPackagesNames = %q, want %q", got, want)
	}
}

// TestBuildDebPackageInfosFromCache_EnrichesFromMetadata asserts the cache-hit
// path recovers the full repo metadata (canonical URL, supplier/Origin,
// checksums, description, epoch-qualified version) for a cached artifact from the
// parsed metadata cache, falling back to filename parsing only when no metadata
// entry exists.
func TestBuildDebPackageInfosFromCache_EnrichesFromMetadata(t *testing.T) {
	// Point the metadata build path at a temp dir holding a parsed cache, and
	// ensure no other repo configs contribute build paths. Restore globals after.
	origRepoCfg := RepoCfg
	origRepoCfgs := RepoCfgs
	origUserRepoCfgs := UserRepoCfgs
	origLocalUserRepoCfgs := LocalUserRepoCfgs
	defer func() {
		RepoCfg = origRepoCfg
		RepoCfgs = origRepoCfgs
		UserRepoCfgs = origUserRepoCfgs
		LocalUserRepoCfgs = origLocalUserRepoCfgs
	}()
	RepoCfgs = nil
	UserRepoCfgs = nil
	LocalUserRepoCfgs = nil

	buildPath := t.TempDir()
	RepoCfg = RepoConfig{BuildPath: buildPath}

	metaPkgs := []ospackage.PackageInfo{
		{
			Name:        "zlib1g",
			Type:        "deb",
			Version:     "1:1.3.dfsg-3.1ubuntu2.1",
			URL:         "http://archive.ubuntu.com/ubuntu/pool/main/z/zlib/zlib1g_1.3.dfsg-3.1ubuntu2.1_amd64.deb",
			Origin:      "Ubuntu Developers <ubuntu-devel-discuss@lists.ubuntu.com>",
			Description: "compression library - runtime",
			Checksums:   []ospackage.Checksum{{Algorithm: "SHA256", Value: "7074b6a2"}},
		},
	}
	if err := saveParsedPackageCache(
		filepath.Join(buildPath, "packages.parsed.json"), "chk", nil, metaPkgs,
	); err != nil {
		t.Fatalf("save parsed cache: %v", err)
	}

	cacheDir := "/cache/pkgCache/ubuntu-ubuntu24-x86_64"
	files := []string{
		// Matches the metadata by base filename → enriched.
		"zlib1g_1.3.dfsg-3.1ubuntu2.1_amd64.deb",
		// No metadata entry → filename fallback.
		"tree_2.1.1-2_amd64.deb",
	}

	infos := buildDebPackageInfosFromCache(cacheDir, files)
	byName := make(map[string]ospackage.PackageInfo, len(infos))
	for _, info := range infos {
		byName[info.Name] = info
	}

	z := byName["zlib1g"]
	if z.URL != metaPkgs[0].URL {
		t.Errorf("zlib1g URL = %q, want canonical repo URL", z.URL)
	}
	if z.Version != "1:1.3.dfsg-3.1ubuntu2.1" {
		t.Errorf("zlib1g version = %q, want epoch-qualified index version", z.Version)
	}
	if z.Origin == "" || z.Description == "" || len(z.Checksums) != 1 {
		t.Errorf("zlib1g not enriched from metadata: %+v", z)
	}

	// Unmatched file still recovered via filename parsing.
	if tr := byName["tree"]; tr.Version != "2.1.1-2" || tr.URL != filepath.Join(cacheDir, files[1]) {
		t.Errorf("tree fallback not applied: %+v", tr)
	}
}

func TestParseDebFileName_DecodesEpoch(t *testing.T) {
	cases := []struct {
		file        string
		wantName    string
		wantVersion string
	}{
		{"zlib1g_1%3a1.3.dfsg-3.1ubuntu2.1_amd64.deb", "zlib1g", "1:1.3.dfsg-3.1ubuntu2.1"},
		{"pkg_2%3A4.5-1_amd64.deb", "pkg", "2:4.5-1"},
		{"curl_8.5.0-2ubuntu10.10_amd64.deb", "curl", "8.5.0-2ubuntu10.10"},
	}
	for _, tc := range cases {
		name, version := parseDebFileName(tc.file)
		if name != tc.wantName || version != tc.wantVersion {
			t.Errorf("parseDebFileName(%q) = (%q, %q), want (%q, %q)",
				tc.file, name, version, tc.wantName, tc.wantVersion)
		}
	}
}

// Two runs that share the temp directory must not share the metadata directory of their
// local repositories, and a run removes its own when it is done.
func TestLocalUserPackagesGivesEachRunItsOwnMetadataDirectory(t *testing.T) {
	origUserRepo := UserRepo
	origArch := Architecture
	origLocalUserRepoCfgs := LocalUserRepoCfgs
	origExecutor := shell.Default
	t.Cleanup(func() {
		UserRepo = origUserRepo
		Architecture = origArch
		LocalUserRepoCfgs = origLocalUserRepoCfgs
		shell.Default = origExecutor
	})
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "package1_1.0_amd64.deb"), []byte("fake deb content"), 0o644); err != nil {
		t.Fatal(err)
	}
	shell.Default = &scanpackagesExecutor{}
	UserRepo = []config.PackageRepository{{Path: repoDir}}
	Architecture = "amd64"

	var paths [2]string
	var cleanups [2]func()
	for i := range paths {
		_, cleanup, err := LocalUserPackages()
		if err != nil {
			t.Fatal(err)
		}
		cleanups[i] = cleanup
		paths[i] = LocalUserRepoCfgs[0].BuildPath
	}
	if paths[0] == paths[1] {
		t.Fatalf("both runs use %s", paths[0])
	}
	for i := range paths {
		if _, err := os.Stat(paths[i]); err != nil {
			t.Errorf("the metadata directory of run %d is missing: %v", i, err)
		}
		cleanups[i]()
		if _, err := os.Stat(paths[i]); !os.IsNotExist(err) {
			t.Errorf("the metadata directory of run %d stays after cleanup: %v", i, err)
		}
	}
}
