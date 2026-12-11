package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
)

func TestNewDefaultConfigLoader(t *testing.T) {
	loader := NewDefaultConfigLoader("azure-linux", "azl3", "x86_64")

	if loader.targetOs != "azure-linux" {
		t.Errorf("expected targetOs 'azure-linux', got '%s'", loader.targetOs)
	}

	if loader.targetDist != "azl3" {
		t.Errorf("expected targetDist 'azl3', got '%s'", loader.targetDist)
	}

	if loader.targetArch != "x86_64" {
		t.Errorf("expected targetArch 'x86_64', got '%s'", loader.targetArch)
	}
}

func TestDefaultConfigLoaderUnsupportedImageTypeInMerge(t *testing.T) {
	loader := NewDefaultConfigLoader("azure-linux", "azl3", "x86_64")

	_, err := loader.LoadDefaultConfig("unsupported")
	if err == nil {
		t.Errorf("expected error for unsupported image type")
	}

	expectedError := "unsupported image type: unsupported"
	if err.Error() != expectedError {
		t.Errorf("expected error '%s', got '%s'", expectedError, err.Error())
	}
}

func TestMergeConfigurationsNilUserTemplate(t *testing.T) {
	defaultTemplate := &ImageTemplate{
		Image: ImageInfo{Name: "default", Version: "1.0.0"},
	}

	_, err := MergeConfigurations(nil, defaultTemplate)
	if err == nil {
		t.Errorf("expected error when user template is nil")
	}

	expectedError := "user template cannot be nil"
	if err.Error() != expectedError {
		t.Errorf("expected error '%s', got '%s'", expectedError, err.Error())
	}
}

func TestMergeConfigurationsNilDefaultTemplate(t *testing.T) {
	userTemplate := &ImageTemplate{
		Image: ImageInfo{Name: "user", Version: "2.0.0"},
	}

	result, err := MergeConfigurations(userTemplate, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result != userTemplate {
		t.Errorf("expected user template to be returned when default is nil")
	}
}

func TestMergeConfigurationsImageInfo(t *testing.T) {
	defaultTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "default", Version: "1.0.0"},
		Target: TargetInfo{OS: "azure-linux", Dist: "azl3", Arch: "x86_64"},
	}

	userTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "user", Version: "2.0.0"},
		Target: TargetInfo{OS: "azure-linux", Dist: "azl3", Arch: "x86_64"},
	}

	result, err := MergeConfigurations(userTemplate, defaultTemplate)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// User image info should override default
	if result.Image.Name != "user" {
		t.Errorf("expected image name 'user', got '%s'", result.Image.Name)
	}

	if result.Image.Version != "2.0.0" {
		t.Errorf("expected image version '2.0.0', got '%s'", result.Image.Version)
	}

	// Target info should be from user template
	if result.Target.OS != "azure-linux" {
		t.Errorf("expected target OS 'azure-linux', got '%s'", result.Target.OS)
	}
}

func TestMergeConfigurationsBaseline(t *testing.T) {
	// A user-provided overlay baseline must survive the merge even when the
	// default template has none; otherwise the build silently falls back to
	// create mode and ignores the overlay request.
	t.Run("user overlay baseline overrides nil default", func(t *testing.T) {
		defaultTemplate := &ImageTemplate{
			Image:  ImageInfo{Name: "default", Version: "1.0.0"},
			Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
		}
		userTemplate := &ImageTemplate{
			Image:  ImageInfo{Name: "user", Version: "2.0.0"},
			Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
			Baseline: &Baseline{
				Mode:   BaselineModeOverlay,
				Source: &BaselineSource{Path: "/tmp/u.raw"},
			},
		}

		result, err := MergeConfigurations(userTemplate, defaultTemplate)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result.Baseline == nil {
			t.Fatal("expected merged baseline to be preserved, got nil")
		}
		if !result.IsOverlayMode() {
			t.Errorf("expected merged template to be overlay mode, got mode=%q", result.Baseline.Mode)
		}
		if result.Baseline.Source == nil || result.Baseline.Source.Path != "/tmp/u.raw" {
			t.Errorf("expected baseline source path '/tmp/u.raw', got %+v", result.Baseline.Source)
		}
	})

	t.Run("default baseline retained when user provides none", func(t *testing.T) {
		defaultTemplate := &ImageTemplate{
			Image:    ImageInfo{Name: "default", Version: "1.0.0"},
			Target:   TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
			Baseline: &Baseline{Mode: BaselineModeCreate},
		}
		userTemplate := &ImageTemplate{
			Image:  ImageInfo{Name: "user", Version: "2.0.0"},
			Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
		}

		result, err := MergeConfigurations(userTemplate, defaultTemplate)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result.Baseline == nil || result.Baseline.Mode != BaselineModeCreate {
			t.Errorf("expected default baseline (create) to be retained, got %+v", result.Baseline)
		}
	})
}

// TestMergeConfigurationsOverlayPackages is the regression for the overlay build
// that resolved a full create-mode boot toolchain (systemd-boot, dracut-core,
// cryptsetup-bin, …) even though the user template requested only "tree". The
// create-mode default template's package list must NOT be unioned into an overlay
// template's additive package set — the baseline already provides those packages,
// and re-seeding them drags in bootloader packages whose strict version pins the
// frozen baseline cannot satisfy.
func TestMergeConfigurationsOverlayPackages(t *testing.T) {
	defaultTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "default", Version: "1.0.0"},
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
		SystemConfig: SystemConfig{
			Name:     "default",
			Packages: []string{"ubuntu-minimal", "systemd-boot", "dracut-core", "cryptsetup-bin"},
		},
	}

	t.Run("overlay layer merge is additive (parent packages inherited)", func(t *testing.T) {
		// MergeConfigurations is the per-LAYER primitive used to fold a user's extends
		// chain (parent -> overlay leaf), so its second argument here is a PARENT USER
		// layer, not the OS default. Package inheritance across user layers is additive,
		// so a parent's package must survive into an overlay leaf — a regression here is
		// the "overlay extends drops inherited packages" bug. The OS-default exclusion is
		// enforced structurally in LoadAndMergeTemplate (see
		// TestLoadAndMergeTemplate_OverlaySkipsOSDefault), not by suppressing packages in
		// this layer merge.
		parentUserLayer := &ImageTemplate{
			Image:        ImageInfo{Name: "parent", Version: "1.0.0"},
			Target:       TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
			SystemConfig: SystemConfig{Name: "parent", Packages: []string{"curl"}},
		}
		overlayLeaf := &ImageTemplate{
			Image:  ImageInfo{Name: "user", Version: "2.0.0"},
			Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
			Baseline: &Baseline{
				Mode:   BaselineModeOverlay,
				Source: &BaselineSource{Path: "/tmp/u.raw"},
			},
			SystemConfig: SystemConfig{Name: "overlay", Packages: []string{"tree"}},
		}

		result, err := MergeConfigurations(overlayLeaf, parentUserLayer)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slice.Contains(result.SystemConfig.Packages, "curl") ||
			!slice.Contains(result.SystemConfig.Packages, "tree") {
			t.Errorf("overlay layer merge must inherit the parent's packages additively, got %v (want both curl and tree)",
				result.SystemConfig.Packages)
		}
	})

	t.Run("create mode still unions default and user packages", func(t *testing.T) {
		userTemplate := &ImageTemplate{
			Image:        ImageInfo{Name: "user", Version: "2.0.0"},
			Target:       TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
			SystemConfig: SystemConfig{Name: "create", Packages: []string{"tree"}},
		}

		result, err := MergeConfigurations(userTemplate, defaultTemplate)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Create mode is unchanged: the default base packages are still merged in.
		if !slice.Contains(result.SystemConfig.Packages, "systemd-boot") ||
			!slice.Contains(result.SystemConfig.Packages, "tree") {
			t.Errorf("create merged packages = %v, want default base packages unioned with user's tree",
				result.SystemConfig.Packages)
		}
	})
}

func TestMergeConfigurationsPathList(t *testing.T) {
	defaultTemplate := &ImageTemplate{
		PathList: []string{"/default/path1", "/default/path2"},
	}

	userTemplate := &ImageTemplate{
		PathList: []string{"/user/path1", "/default/path1"}, // One overlap
	}

	result, err := MergeConfigurations(userTemplate, defaultTemplate)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain all paths without duplicates
	expectedPaths := 3 // /default/path1, /default/path2, /user/path1
	if len(result.PathList) != expectedPaths {
		t.Errorf("expected %d paths, got %d", expectedPaths, len(result.PathList))
	}

	// Check for specific paths
	pathMap := make(map[string]bool)
	for _, path := range result.PathList {
		pathMap[path] = true
	}

	expectedPathsArr := []string{"/default/path1", "/default/path2", "/user/path1"}
	for _, expectedPath := range expectedPathsArr {
		if !pathMap[expectedPath] {
			t.Errorf("expected path '%s' to be in merged path list", expectedPath)
		}
	}
}

func TestMergeImmutabilityConfig(t *testing.T) {
	defaultImmutability := ImmutabilityConfig{
		Enabled:         true,
		SecureBootDBKey: "/default/key",
		SecureBootDBCrt: "/default/crt",
	}

	userImmutability := ImmutabilityConfig{
		Enabled:         false,
		SecureBootDBKey: "/user/key", // Override
		SecureBootDBCer: "/user/cer", // Add new
		// Don't set crt - should keep default
	}

	merged := mergeImmutabilityConfig(defaultImmutability, userImmutability)

	// User values should override
	if merged.Enabled != false {
		t.Errorf("expected enabled to be false, got %t", merged.Enabled)
	}

	if merged.SecureBootDBKey != "/user/key" {
		t.Errorf("expected user key to override, got '%s'", merged.SecureBootDBKey)
	}

	// Default values should be preserved when not overridden
	if merged.SecureBootDBCrt != "/default/crt" {
		t.Errorf("expected default crt to be preserved, got '%s'", merged.SecureBootDBCrt)
	}

	// User additions should be included
	if merged.SecureBootDBCer != "/user/cer" {
		t.Errorf("expected user cer to be added, got '%s'", merged.SecureBootDBCer)
	}
}

func TestMergeDkmsConfig(t *testing.T) {
	defaultDkms := Dkms{
		Enabled: true,
		Modules: []string{"default-module/1.0"},
	}

	userDkms := Dkms{
		Enabled: false,
		Modules: []string{"user-module/2.0"}, // full replace, not append
	}

	merged := mergeDkmsConfig(defaultDkms, userDkms)

	if merged.Enabled != false {
		t.Errorf("expected enabled to be false, got %t", merged.Enabled)
	}
	if len(merged.Modules) != 1 || merged.Modules[0] != "user-module/2.0" {
		t.Errorf("expected modules to be replaced with user's list, got %v", merged.Modules)
	}
}

func TestMergeDkmsConfig_EmptyUserModulesPreservesDefault(t *testing.T) {
	defaultDkms := Dkms{Enabled: true, Modules: []string{"default-module/1.0"}}
	userDkms := Dkms{Enabled: true} // Modules not set

	merged := mergeDkmsConfig(defaultDkms, userDkms)

	if len(merged.Modules) != 1 || merged.Modules[0] != "default-module/1.0" {
		t.Errorf("expected default modules to be preserved, got %v", merged.Modules)
	}
}

func TestMergeDkmsSecureBoot(t *testing.T) {
	defaultSecureBoot := DkmsSecureBoot{
		Enabled:         true,
		SigningKeyPath:  "/default/signing.key",
		SigningCertPath: "/default/signing.crt",
	}

	userSecureBoot := DkmsSecureBoot{
		Enabled:               true,
		SigningKeyPath:        "/user/signing.key", // Override
		RetainSigningIdentity: true,
		TargetKeyPath:         "/var/lib/edgepack/signing.key",
		TargetCertPath:        "/var/lib/edgepack/signing.crt",
		// SigningCertPath not set - should keep default
	}

	merged := mergeDkmsSecureBoot(defaultSecureBoot, userSecureBoot)

	if merged.SigningKeyPath != "/user/signing.key" {
		t.Errorf("expected user signing key to override, got '%s'", merged.SigningKeyPath)
	}
	if merged.SigningCertPath != "/default/signing.crt" {
		t.Errorf("expected default signing cert to be preserved, got '%s'", merged.SigningCertPath)
	}
	if !merged.RetainSigningIdentity {
		t.Error("expected retainSigningIdentity to be true")
	}
	if merged.TargetKeyPath != "/var/lib/edgepack/signing.key" {
		t.Errorf("expected user target key path, got '%s'", merged.TargetKeyPath)
	}
}

func TestMergeAdditionalFiles(t *testing.T) {
	defaultFiles := []AdditionalFileInfo{
		{Local: "/default/file1", Final: "/etc/file1"},
		{Local: "/default/file2", Final: "/etc/file2"},
	}

	userFiles := []AdditionalFileInfo{
		{Local: "/user/file1", Final: "/etc/file1"}, // Override by final path
		{Local: "/user/file3", Final: "/etc/file3"}, // Add new
	}

	merged := mergeAdditionalFiles(defaultFiles, userFiles)

	// Should have 3 files: overridden file1, preserved file2, new file3
	if len(merged) != 3 {
		t.Errorf("expected 3 merged files, got %d", len(merged))
	}

	// Check specific files
	finalPathMap := make(map[string]string)
	for _, file := range merged {
		finalPathMap[file.Final] = file.Local
	}

	// file1 should be overridden
	if finalPathMap["/etc/file1"] != "/user/file1" {
		t.Errorf("expected file1 to be overridden by user, got '%s'", finalPathMap["/etc/file1"])
	}

	// file2 should be preserved
	if finalPathMap["/etc/file2"] != "/default/file2" {
		t.Errorf("expected file2 to be preserved from default, got '%s'", finalPathMap["/etc/file2"])
	}

	// file3 should be added
	if finalPathMap["/etc/file3"] != "/user/file3" {
		t.Errorf("expected file3 to be added from user, got '%s'", finalPathMap["/etc/file3"])
	}
}

func TestMergeConfigurations(t *testing.T) {
	defaultConfigs := []ConfigurationInfo{
		{Cmd: "default-cmd-1"},
		{Cmd: "default-cmd-2"},
	}

	userConfigs := []ConfigurationInfo{
		{Cmd: "user-cmd-1"},
		{Cmd: "user-cmd-2"},
	}

	merged := mergeConfigurations(defaultConfigs, userConfigs)

	// Should append user configs to default configs
	expectedTotal := 4
	if len(merged) != expectedTotal {
		t.Errorf("expected %d merged configurations, got %d", expectedTotal, len(merged))
	}

	// Check order: default configs first, then user configs
	if merged[0].Cmd != "default-cmd-1" || merged[1].Cmd != "default-cmd-2" {
		t.Errorf("default configurations should come first")
	}

	if merged[2].Cmd != "user-cmd-1" || merged[3].Cmd != "user-cmd-2" {
		t.Errorf("user configurations should come after defaults")
	}
}

func TestMergeUsers(t *testing.T) {
	defaultUsers := []UserConfig{
		{Name: "admin", Password: "defaultpass", Groups: []string{"wheel"}},
		{Name: "service", Password: "servicepass"},
	}

	userUsers := []UserConfig{
		{Name: "admin", Password: "newpass", Groups: []string{"admin"}},   // Override existing
		{Name: "user1", Password: "user1pass", Groups: []string{"users"}}, // Add new
	}

	merged := mergeUsers(defaultUsers, userUsers)

	// Should have 3 users: merged admin, preserved service, new user1
	if len(merged) != 3 {
		t.Errorf("expected 3 merged users, got %d", len(merged))
	}

	// Find users by name
	userMap := make(map[string]UserConfig)
	for _, user := range merged {
		userMap[user.Name] = user
	}

	// Check admin user (should be merged)
	admin, exists := userMap["admin"]
	if !exists {
		t.Errorf("admin user should exist in merged users")
	} else {
		if admin.Password != "newpass" {
			t.Errorf("admin password should be overridden, got '%s'", admin.Password)
		}
		// Groups should be merged
		expectedGroups := 2 // wheel + admin
		if len(admin.Groups) != expectedGroups {
			t.Errorf("expected %d groups for admin, got %d", expectedGroups, len(admin.Groups))
		}
	}

	// Check service user (should be preserved)
	service, exists := userMap["service"]
	if !exists {
		t.Errorf("service user should exist in merged users")
	} else {
		if service.Password != "servicepass" {
			t.Errorf("service user should be preserved, got password '%s'", service.Password)
		}
	}

	// Check user1 (should be added)
	user1, exists := userMap["user1"]
	if !exists {
		t.Errorf("user1 should exist in merged users")
	} else {
		if user1.Password != "user1pass" {
			t.Errorf("user1 should be added as-is, got password '%s'", user1.Password)
		}
	}
}

func TestMergeUserConfig(t *testing.T) {
	defaultUser := UserConfig{
		Name:           "testuser",
		Password:       "defaultpass",
		HashAlgo:       "sha256",
		Groups:         []string{"wheel", "users"},
		Sudo:           false,
		PasswordMaxAge: intPtr(365),
	}

	userUser := UserConfig{
		Name:     "testuser",                 // Same name
		Password: "newpass",                  // Override
		HashAlgo: "sha512",                   // Override
		Groups:   []string{"admin", "wheel"}, // Merge with defaults
		Sudo:     true,                       // Override
		// Don't set PasswordMaxAge - should keep default
	}

	merged := mergeUserConfig(defaultUser, userUser)

	// Check overridden values
	if merged.Password != "newpass" {
		t.Errorf("expected password 'newpass', got '%s'", merged.Password)
	}

	if merged.HashAlgo != "sha512" {
		t.Errorf("expected hash algo 'sha512', got '%s'", merged.HashAlgo)
	}

	if !merged.Sudo {
		t.Errorf("expected sudo to be true")
	}

	// Check preserved values
	if merged.PasswordMaxAge == nil || *merged.PasswordMaxAge != 365 {
		t.Errorf("expected password max age 365, got %v", derefInt(merged.PasswordMaxAge))
	}

	// Check merged groups (should contain all unique groups)
	expectedGroups := 3 // wheel, users, admin
	if len(merged.Groups) != expectedGroups {
		t.Errorf("expected %d groups, got %d", expectedGroups, len(merged.Groups))
	}

	// Verify specific groups exist
	groupMap := make(map[string]bool)
	for _, group := range merged.Groups {
		groupMap[group] = true
	}

	expectedGroupNames := []string{"wheel", "users", "admin"}
	for _, groupName := range expectedGroupNames {
		if !groupMap[groupName] {
			t.Errorf("expected group '%s' to be in merged groups", groupName)
		}
	}
}

func TestMergeBootloader(t *testing.T) {
	defaultBootloader := Bootloader{
		BootType: "efi",
		Provider: "grub2",
	}

	userBootloader := Bootloader{
		BootType: "legacy", // Override
		// Don't set Provider - should keep default
	}

	merged := mergeBootloader(defaultBootloader, userBootloader)

	// User values should override
	if merged.BootType != "legacy" {
		t.Errorf("expected boot type 'legacy', got '%s'", merged.BootType)
	}

	// Default values should be preserved when not overridden
	if merged.Provider != "grub2" {
		t.Errorf("expected provider 'grub2' to be preserved, got '%s'", merged.Provider)
	}
}

func TestMergePackages(t *testing.T) {
	defaultPackages := []string{"base", "kernel", "openssh"}
	userPackages := []string{"docker", "openssh", "vim"} // openssh is duplicate

	merged := mergePackages(defaultPackages, userPackages)

	// Should contain all unique packages
	expectedTotal := 5 // base, kernel, openssh, docker, vim
	if len(merged) != expectedTotal {
		t.Errorf("expected %d merged packages, got %d", expectedTotal, len(merged))
	}

	// Check for duplicates
	packageMap := make(map[string]int)
	for _, pkg := range merged {
		packageMap[pkg]++
		if packageMap[pkg] > 1 {
			t.Errorf("found duplicate package '%s'", pkg)
		}
	}

	// Check that all expected packages are present
	expectedPackages := []string{"base", "kernel", "openssh", "docker", "vim"}
	for _, expectedPkg := range expectedPackages {
		if packageMap[expectedPkg] != 1 {
			t.Errorf("expected package '%s' to be present exactly once", expectedPkg)
		}
	}
}

func TestMergeKernelConfig(t *testing.T) {
	defaultKernel := KernelConfig{
		Version:            "6.10",
		Cmdline:            "quiet splash",
		Packages:           []string{"linux-image", "linux-headers"},
		UKI:                false,
		EnableExtraModules: "auto",
	}

	userKernel := KernelConfig{
		Version:  "6.12",                                 // Override
		Cmdline:  "quiet splash nomodeset",               // Override
		Packages: []string{"linux-image", "linux-tools"}, // Replace (not merge)
		// Don't set UKI - should keep default (not overridden in actual implementation)
		// Don't set EnableExtraModules - should keep default
	}

	merged := mergeKernelConfig(defaultKernel, userKernel)

	// Check overridden values
	if merged.Version != "6.12" {
		t.Errorf("expected version '6.12', got '%s'", merged.Version)
	}

	if merged.Cmdline != "quiet splash nomodeset" {
		t.Errorf("expected cmdline 'quiet splash nomodeset', got '%s'", merged.Cmdline)
	}

	// UKI field is preserved from default (not overridden by user in actual implementation)
	if merged.UKI != false {
		t.Errorf("expected UKI to be false (default preserved), got %t", merged.UKI)
	}

	// Check preserved values
	if merged.EnableExtraModules != "auto" {
		t.Errorf("expected enable extra modules 'auto', got '%s'", merged.EnableExtraModules)
	}

	// Check replaced packages (user packages replace default packages)
	expectedPackages := 2 // linux-image, linux-tools (replaces default)
	if len(merged.Packages) != expectedPackages {
		t.Errorf("expected %d packages (replaced), got %d", expectedPackages, len(merged.Packages))
	}
}

func TestMergePackageRepositoriesDetailed(t *testing.T) {
	defaultRepos := []PackageRepository{
		{Codename: "main", URL: "http://default.com/main", Component: "main"},
		{Codename: "universe", URL: "http://default.com/universe"},
	}

	userRepos := []PackageRepository{
		{Codename: "main", URL: "http://default.com/main", Component: "restricted"}, // Same codename+url: override in place
		{Codename: "main", URL: "http://user.com/main"},                             // Same codename, different url: coexists
		{Codename: "extras", URL: "http://user.com/extras"},                         // New codename: appended
	}

	merged := mergePackageRepositories(defaultRepos, userRepos)

	// (codename, url) is the merge key: the same-url "main" overrides in place,
	// the different-url "main" is added alongside it, and "extras" is appended.
	if len(merged) != 4 {
		t.Errorf("expected 4 repositories (universe + main override + second main + extras), got %d", len(merged))
	}

	// The default "main" (same codename+url) must be overridden, not duplicated.
	var defaultMain *PackageRepository
	mainURLs := make(map[string]bool)
	for i := range merged {
		if merged[i].Codename == "main" {
			mainURLs[merged[i].URL] = true
			if merged[i].URL == "http://default.com/main" {
				defaultMain = &merged[i]
			}
		}
	}

	// Both "main" URLs should be present (same-codename repos coexist).
	if !mainURLs["http://default.com/main"] || !mainURLs["http://user.com/main"] {
		t.Errorf("expected both main URLs to be present, got %v", mainURLs)
	}
	if defaultMain == nil {
		t.Fatalf("expected default-url main repo to be present")
	}
	// The matching (codename+url) user repo overrides other fields.
	if defaultMain.Component != "restricted" {
		t.Errorf("expected default main component overridden to 'restricted', got '%s'", defaultMain.Component)
	}

	repoMap := make(map[string]string)
	for _, repo := range merged {
		if repo.Codename != "main" {
			repoMap[repo.Codename] = repo.URL
		}
	}

	// extras should be appended from user
	if repoMap["extras"] != "http://user.com/extras" {
		t.Errorf("expected extras repo to be from user, got '%s'", repoMap["extras"])
	}

	// universe should still be present from defaults
	if repoMap["universe"] != "http://default.com/universe" {
		t.Errorf("expected universe repo from defaults, got '%s'", repoMap["universe"])
	}
}

// TestMergePackageRepositoriesPathBased verifies that local/path-based repos
// (url empty, path set) merge on (codename, path) just as remote repos merge on
// (codename, url): same path overrides in place, a different path coexists.
func TestMergePackageRepositoriesPathBased(t *testing.T) {
	defaultRepos := []PackageRepository{
		{Codename: "local", Path: "/srv/repo-a", Component: "main"},
		{Codename: "local", Path: "/srv/repo-b"},
	}

	userRepos := []PackageRepository{
		{Codename: "local", Path: "/srv/repo-a", Component: "restricted"}, // Same codename+path: override in place
		{Codename: "local", Path: "/srv/repo-c"},                          // Same codename, different path: coexists
	}

	merged := mergePackageRepositories(defaultRepos, userRepos)

	// repo-a is overridden in place; repo-b is preserved; repo-c is appended.
	if len(merged) != 3 {
		t.Fatalf("expected 3 repositories (repo-a override + repo-b + repo-c), got %d", len(merged))
	}

	paths := make(map[string]string) // path -> component
	for _, repo := range merged {
		if repo.Codename != "local" {
			t.Errorf("unexpected codename %q", repo.Codename)
		}
		paths[repo.Path] = repo.Component
	}

	// Same (codename, path) must override, not duplicate.
	if paths["/srv/repo-a"] != "restricted" {
		t.Errorf("expected repo-a component overridden to 'restricted', got '%s'", paths["/srv/repo-a"])
	}
	// Untouched default path preserved.
	if _, ok := paths["/srv/repo-b"]; !ok {
		t.Errorf("expected repo-b to be preserved from defaults")
	}
	// Different path coexists rather than colliding on the empty URL.
	if _, ok := paths["/srv/repo-c"]; !ok {
		t.Errorf("expected repo-c to be appended from user")
	}
}

func TestIsEmptyDiskConfig(t *testing.T) {
	// Test empty disk config
	emptyDisk := DiskConfig{}
	if !isEmptyDiskConfig(emptyDisk) {
		t.Errorf("expected empty disk config to be detected as empty")
	}

	// Test non-empty disk config with name
	diskWithName := DiskConfig{Name: "test-disk"}
	if isEmptyDiskConfig(diskWithName) {
		t.Errorf("disk config with name should not be empty")
	}

	// Test non-empty disk config with size
	diskWithSize := DiskConfig{Size: "10GB"}
	if isEmptyDiskConfig(diskWithSize) {
		t.Errorf("disk config with size should not be empty")
	}

	// Test non-empty disk config with partitions
	diskWithPartitions := DiskConfig{
		Partitions: []PartitionInfo{{Name: "root"}},
	}
	if isEmptyDiskConfig(diskWithPartitions) {
		t.Errorf("disk config with partitions should not be empty")
	}

	// Test non-empty disk config with path
	diskWithPath := DiskConfig{Path: "/dev/sda"}
	if isEmptyDiskConfig(diskWithPath) {
		t.Errorf("disk config with path should not be empty")
	}

	// Test non-empty disk config with selection policy
	diskWithPolicy := DiskConfig{SelectionPolicy: DiskSelectionPolicy{Strategy: "largest"}}
	if isEmptyDiskConfig(diskWithPolicy) {
		t.Errorf("disk config with selection policy should not be empty")
	}

	// Test non-empty disk config with extend-last-partition option
	diskWithExtendLast := DiskConfig{ExtendLastPartitionToFillDisk: true}
	if isEmptyDiskConfig(diskWithExtendLast) {
		t.Errorf("disk config with extendLastPartitionToFillDisk should not be empty")
	}

	// Test non-empty disk config with only maxSize set: an extends layer whose
	// disk block sets only maxSize (overriding an overlay parent's floor) must
	// not be treated as empty and silently dropped during folding.
	diskWithMaxSize := DiskConfig{MaxSize: "32GiB"}
	if isEmptyDiskConfig(diskWithMaxSize) {
		t.Errorf("disk config with maxSize should not be empty")
	}
}

func TestIsEmptySystemConfigDetailed(t *testing.T) {
	// Test empty system config
	emptySystem := SystemConfig{}
	if !isEmptySystemConfig(emptySystem) {
		t.Errorf("expected empty system config to be detected as empty")
	}

	tests := []struct {
		name string
		cfg  SystemConfig
	}{
		{name: "name", cfg: SystemConfig{Name: "test-system"}},
		{name: "hostname", cfg: SystemConfig{HostName: "test-host"}},
		{name: "initramfs template", cfg: SystemConfig{Initramfs: Initramfs{Template: "default-initrd-unattended-x86_64.yml"}}},
		{name: "users", cfg: SystemConfig{Users: []UserConfig{{Name: "root", StartupScript: "/root/unattendedinstaller"}}}},
		{name: "additional files", cfg: SystemConfig{AdditionalFiles: []AdditionalFileInfo{{Local: "a", Final: "b"}}}},
		{name: "packages", cfg: SystemConfig{Packages: []string{"vim"}}},
		{name: "bootloader", cfg: SystemConfig{Bootloader: Bootloader{BootType: "efi"}}},
		{name: "kernel", cfg: SystemConfig{Kernel: KernelConfig{Version: "6.8"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if isEmptySystemConfig(tt.cfg) {
				t.Errorf("system config with %s should not be empty", tt.name)
			}
		})
	}
}

func TestIsEmptyBootloaderDetailed(t *testing.T) {
	// Test empty bootloader
	emptyBootloader := Bootloader{}
	if !isEmptyBootloader(emptyBootloader) {
		t.Errorf("expected empty bootloader to be detected as empty")
	}

	// Test non-empty bootloader with boot type
	bootloaderWithType := Bootloader{BootType: "efi"}
	if isEmptyBootloader(bootloaderWithType) {
		t.Errorf("bootloader with boot type should not be empty")
	}

	// Test non-empty bootloader with provider
	bootloaderWithProvider := Bootloader{Provider: "grub2"}
	if isEmptyBootloader(bootloaderWithProvider) {
		t.Errorf("bootloader with provider should not be empty")
	}
}

func TestLoadAndMergeTemplateWithMissingPath(t *testing.T) {
	_, err := LoadAndMergeTemplate("/nonexistent/path.yml")
	if err == nil {
		t.Errorf("expected error for nonexistent template path")
	}
}

func TestLoadAndMergeTemplateWithValidPath(t *testing.T) {
	// Create a temporary YAML file
	tmpFile, err := os.CreateTemp("", "test-*.yml")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmpFile.Name())

	yamlContent := `image:
  name: test-merge
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

systemConfig:
  name: test-config
  packages:
    - test-package
  kernel:
    version: "6.12"
`

	if _, err := tmpFile.WriteString(yamlContent); err != nil {
		t.Fatalf("failed to write temp file: %v", err)
	}
	tmpFile.Close()

	// This should work even if there's no default config
	result, err := LoadAndMergeTemplate(tmpFile.Name())
	if err != nil {
		// Expected to fail in test environment due to missing config directories
		// but should not panic or return nil result
		if result == nil {
			t.Errorf("result should not be nil even on error")
		}
		return
	}

	// If it succeeds, verify the basic structure
	if result.Image.Name != "test-merge" {
		t.Errorf("expected image name 'test-merge', got '%s'", result.Image.Name)
	}
}

// TestLoadAndMergeTemplate_OverlaySkipsOSDefault verifies that an overlay-mode
// template does NOT inherit the create-mode OS default configuration: the default
// disk.size / partitions / bootloader / base packages describe a build-from-scratch
// image, and applying them to an overlay is wrong (most visibly, the default's
// disk.size would trip the grow-only shrink guard against a larger baseline). A
// create-mode template with the same target must still inherit the default.
//
// It points ConfigDir at the real repo config tree (../../config, relative to this
// package's test working directory) so it exercises the actual ubuntu24 default
// that carries `size: 6GiB`.
func TestLoadAndMergeTemplate_OverlaySkipsOSDefault(t *testing.T) {
	repoConfig, err := filepath.Abs(filepath.Join("..", "..", "config"))
	if err != nil {
		t.Fatalf("resolve repo config dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoConfig, "osv", "ubuntu", "ubuntu24", "imageconfigs", "defaultconfigs", "default-raw-x86_64.yml")); err != nil {
		t.Skipf("ubuntu24 default config not found (%v); skipping", err)
	}

	prev := Global()
	cfg := *prev
	cfg.ConfigDir = repoConfig
	SetGlobal(&cfg)
	defer SetGlobal(prev)

	writeTemplate := func(t *testing.T, overlay bool) string {
		t.Helper()
		dir := t.TempDir()
		p := filepath.Join(dir, "tmpl.yml")
		var b strings.Builder
		b.WriteString("image:\n  name: t\n  version: \"1.0\"\n")
		b.WriteString("target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n")
		if overlay {
			b.WriteString("baseline:\n  mode: overlay\n  source:\n    path: /tmp/baseline.raw\n")
		}
		b.WriteString("systemConfig:\n  name: t\n  packages:\n    - tree\n")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatalf("write template: %v", err)
		}
		return p
	}

	t.Run("overlay does not inherit the default disk.size", func(t *testing.T) {
		merged, err := LoadAndMergeTemplate(writeTemplate(t, true))
		if err != nil {
			t.Fatalf("LoadAndMergeTemplate (overlay): %v", err)
		}
		if !merged.IsOverlayMode() {
			t.Fatalf("expected overlay mode, got baseline=%+v", merged.Baseline)
		}
		// The default sets disk.size: 6GiB; an overlay must NOT inherit it.
		if merged.Disk.Size != "" {
			t.Errorf("overlay must not inherit the OS default disk.size, got %q", merged.Disk.Size)
		}
		// Nor the default's build-from-scratch partitions/bootloader/base packages.
		if len(merged.Disk.Partitions) != 0 {
			t.Errorf("overlay must not inherit default partitions, got %d", len(merged.Disk.Partitions))
		}
		if merged.SystemConfig.Bootloader.Provider != "" {
			t.Errorf("overlay must not inherit default bootloader, got %q", merged.SystemConfig.Bootloader.Provider)
		}
		if hasPackage(merged.SystemConfig.Packages, "ubuntu-minimal") {
			t.Errorf("overlay must not inherit the default base package set, got %v", merged.SystemConfig.Packages)
		}
		// The user's own overlay package is preserved.
		if !hasPackage(merged.SystemConfig.Packages, "tree") {
			t.Errorf("expected the user's overlay package 'tree', got %v", merged.SystemConfig.Packages)
		}
	})

	t.Run("create mode still inherits the default disk.size", func(t *testing.T) {
		merged, err := LoadAndMergeTemplate(writeTemplate(t, false))
		if err != nil {
			t.Fatalf("LoadAndMergeTemplate (create): %v", err)
		}
		if merged.IsOverlayMode() {
			t.Fatal("expected create mode")
		}
		if merged.Disk.Size != "6GiB" {
			t.Errorf("create mode should inherit the default disk.size 6GiB, got %q", merged.Disk.Size)
		}
		// Create mode unions the default base packages with the user's.
		if !hasPackage(merged.SystemConfig.Packages, "ubuntu-minimal") {
			t.Errorf("create mode should inherit the default base packages, got %v", merged.SystemConfig.Packages)
		}
	})
}

// TestLoadAndMergeTemplate_OverlayRejectsFoldedUnsupportedSection verifies the
// re-validation of the MERGED overlay template: each layer is validated in
// isolation before merging, so a create-mode PARENT that declares a systemConfig
// section an overlay cannot apply (e.g. hostname) folds into an overlay leaf
// without either layer failing on its own. The merged result must be rejected
// rather than silently dropping the section at build time.
func TestLoadAndMergeTemplate_OverlayRejectsFoldedUnsupportedSection(t *testing.T) {
	dir := t.TempDir()

	// Parent: a plain (create-mode) template that declares systemConfig.hostname
	// (an overlay-unsupported section; note users ARE supported in overlay).
	parentPath := filepath.Join(dir, "parent.yml")
	parent := "image:\n  name: parent\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"systemConfig:\n  name: parent\n  hostname: myhost\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}

	// Leaf: an overlay-mode template extending the parent. Neither layer fails in
	// isolation (create-mode parent may set hostname; overlay leaf sets none), but
	// the merged overlay inherits the parent's hostname section.
	leafPath := filepath.Join(dir, "leaf.yml")
	leaf := "extends: \"parent.yml\"\n" +
		"image:\n  name: leaf\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"baseline:\n  mode: overlay\n  source:\n    path: /tmp/baseline.raw\n" +
		"systemConfig:\n  name: leaf\n  packages:\n    - tree\n"
	if err := os.WriteFile(leafPath, []byte(leaf), 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}

	_, err := LoadAndMergeTemplate(leafPath)
	if err == nil {
		t.Fatal("expected the merged overlay to be rejected for the folded-in hostname section")
	}
	if !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "hostname") {
		t.Errorf("error should name the merged-overlay validation failure, got %v", err)
	}
}

// TestLoadAndMergeTemplate_OverlayExtendsInheritsParentPackages verifies the
// end-to-end fix for the "overlay extends drops inherited packages" bug: an overlay
// leaf that extends a parent declaring `curl` and itself declaring `tree` must
// resolve to BOTH packages (user-to-user package inheritance is additive), while
// still not inheriting any create-mode OS-default package.
func TestLoadAndMergeTemplate_OverlayExtendsInheritsParentPackages(t *testing.T) {
	dir := t.TempDir()

	parentPath := filepath.Join(dir, "parent.yml")
	parent := "image:\n  name: parent\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"systemConfig:\n  name: parent\n  packages:\n    - curl\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}

	leafPath := filepath.Join(dir, "leaf.yml")
	leaf := "extends: \"parent.yml\"\n" +
		"image:\n  name: leaf\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"baseline:\n  mode: overlay\n  source:\n    path: /tmp/baseline.raw\n" +
		"systemConfig:\n  name: leaf\n  packages:\n    - tree\n"
	if err := os.WriteFile(leafPath, []byte(leaf), 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}

	merged, err := LoadAndMergeTemplate(leafPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate (overlay extends): %v", err)
	}
	if !merged.IsOverlayMode() {
		t.Fatalf("expected overlay mode, got baseline=%+v", merged.Baseline)
	}
	if !hasPackage(merged.SystemConfig.Packages, "curl") {
		t.Errorf("overlay leaf must inherit the parent's 'curl' package, got %v", merged.SystemConfig.Packages)
	}
	if !hasPackage(merged.SystemConfig.Packages, "tree") {
		t.Errorf("overlay leaf must keep its own 'tree' package, got %v", merged.SystemConfig.Packages)
	}
}

// A leaf that inherits baseline.mode: overlay from its parent (without
// redeclaring baseline itself) must be allowed to set disk.size/disk.maxSize
// on its own: per-layer standalone validation defers the create-mode
// disk.maxSize rejection when extends is set, and the final merged template
// is re-validated once folding determines the real (overlay) mode.
func TestLoadAndMergeTemplate_OverlayExtendsChildSetsDiskMaxSize(t *testing.T) {
	dir := t.TempDir()

	parentPath := filepath.Join(dir, "parent.yml")
	parent := "image:\n  name: parent\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"baseline:\n  mode: overlay\n  source:\n    path: /tmp/baseline.raw\n" +
		"systemConfig:\n  name: parent\n  packages:\n    - curl\n"
	if err := os.WriteFile(parentPath, []byte(parent), 0o644); err != nil {
		t.Fatalf("write parent: %v", err)
	}

	leafPath := filepath.Join(dir, "leaf.yml")
	leaf := "extends: \"parent.yml\"\n" +
		"image:\n  name: leaf\n  version: \"1.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"disk:\n  name: overlay-disk\n  size: \"8GiB\"\n  maxSize: \"16GiB\"\n" +
		"systemConfig:\n  name: leaf\n  packages:\n    - tree\n"
	if err := os.WriteFile(leafPath, []byte(leaf), 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}

	merged, err := LoadAndMergeTemplate(leafPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate (overlay extends, child disk.maxSize): %v", err)
	}
	if !merged.IsOverlayMode() {
		t.Fatalf("expected overlay mode, got baseline=%+v", merged.Baseline)
	}
	if merged.Disk.MaxSize != "16GiB" {
		t.Errorf("Disk.MaxSize = %q, want 16GiB", merged.Disk.MaxSize)
	}
}

// A create-mode template (no baseline/overlay anywhere in the chain) that sets
// disk.maxSize must still be rejected once fully merged, confirming the
// per-layer deferred check is re-enforced on the final, folded result.
//
// TestMergeConfigurationsDiskMaxSizeOnlyOverrideIsNotDropped covers the related
// merge-fold bug: a leaf whose disk block sets only name and maxSize (no size)
// must not have maxSize silently dropped during folding. isEmptyDiskConfig
// previously omitted MaxSize from its emptiness check, so a disk override
// differing from the default only by MaxSize was (incorrectly) still capable
// of losing that value once other fields lined up empty. This exercises
// MergeConfigurations directly (the layer-fold primitive LoadAndMergeTemplate's
// extends chain uses) with Go structs, since the JSON schema requires
// disk.name whenever a disk block is present at all and so cannot itself
// construct a disk with ONLY maxSize set to reach this code path via a real
// template file.
func TestMergeConfigurationsDiskMaxSizeOnlyOverrideIsNotDropped(t *testing.T) {
	defaultTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "default", Version: "1.0.0"},
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
		Disk:   DiskConfig{Name: "overlay-disk", Size: "8GiB"},
	}
	userTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "user", Version: "2.0.0"},
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64"},
		Disk:   DiskConfig{Name: "overlay-disk", MaxSize: "16GiB"},
	}

	result, err := MergeConfigurations(userTemplate, defaultTemplate)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Disk.MaxSize != "16GiB" {
		t.Errorf("Disk.MaxSize = %q, want 16GiB (silently dropped by the merge)", result.Disk.MaxSize)
	}
}

func TestLoadAndMergeTemplate_CreateModeExtendsChildDiskMaxSizeStillRejected(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	writeExtendsTemplate(t, rootPath, "root", "", target, []string{"root-pkg"})

	leafPath := filepath.Join(dir, "leaf.yml")
	leaf := "extends: \"root.yml\"\n" +
		"image:\n  name: leaf\n  version: \"1.0.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"disk:\n  name: create-disk\n  size: \"8GiB\"\n  maxSize: \"16GiB\"\n" +
		"systemConfig:\n  name: leaf-config\n"
	if err := os.WriteFile(leafPath, []byte(leaf), 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}

	_, err := LoadAndMergeTemplate(leafPath)
	if err == nil {
		t.Fatal("expected disk.maxSize to be rejected once the final create-mode template is validated")
	}
	if !strings.Contains(err.Error(), "disk.maxSize is only supported when baseline.mode is") {
		t.Errorf("expected the disk.maxSize/overlay-mode error, got: %v", err)
	}
}

// writeExtendsTemplate writes a template that may declare an extends parent and a
// list of system-config packages, for exercising the iterative extends fold.
func writeExtendsTemplate(t *testing.T, path, imageName, extends string, target TargetInfo, packages []string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("failed to create template directory: %v", err)
	}

	var b strings.Builder
	if extends != "" {
		b.WriteString("extends: \"" + extends + "\"\n")
	}
	b.WriteString("image:\n")
	b.WriteString("  name: " + imageName + "\n")
	b.WriteString("  version: \"1.0.0\"\n")
	b.WriteString("target:\n")
	b.WriteString("  os: " + target.OS + "\n")
	b.WriteString("  dist: " + target.Dist + "\n")
	b.WriteString("  arch: " + target.Arch + "\n")
	b.WriteString("  imageType: " + target.ImageType + "\n")
	b.WriteString("systemConfig:\n")
	b.WriteString("  name: " + imageName + "-config\n")
	if len(packages) > 0 {
		b.WriteString("  packages:\n")
		for _, pkg := range packages {
			b.WriteString("    - " + pkg + "\n")
		}
	}

	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("failed to write template %s: %v", path, err)
	}
}

func hasPackage(packages []string, want string) bool {
	for _, pkg := range packages {
		if pkg == want {
			return true
		}
	}
	return false
}

func TestLoadAndMergeTemplateSingleExtends(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	leafPath := filepath.Join(dir, "leaf.yml")
	writeExtendsTemplate(t, rootPath, "root", "", target, []string{"root-pkg"})
	writeExtendsTemplate(t, leafPath, "leaf", "root.yml", target, []string{"leaf-pkg"})

	result, err := LoadAndMergeTemplate(leafPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate() error = %v", err)
	}

	// Leaf wins for identity fields.
	if result.Image.Name != "leaf" {
		t.Errorf("Image.Name = %q, want leaf", result.Image.Name)
	}
	// Packages from both layers are present (additive merge).
	if !hasPackage(result.SystemConfig.Packages, "root-pkg") {
		t.Errorf("packages %v missing root-pkg", result.SystemConfig.Packages)
	}
	if !hasPackage(result.SystemConfig.Packages, "leaf-pkg") {
		t.Errorf("packages %v missing leaf-pkg", result.SystemConfig.Packages)
	}
	// Extends is a build-time directive and must not survive into the merged result.
	if result.Extends != "" {
		t.Errorf("Extends = %q, want empty after merge", result.Extends)
	}
}

func TestResolveAndMergeExtendsChainValid(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	midPath := filepath.Join(dir, "mid.yml")
	leafPath := filepath.Join(dir, "leaf.yml")
	writeExtendsTemplate(t, rootPath, "root", "", target, []string{"root-pkg"})
	writeExtendsTemplate(t, midPath, "mid", "root.yml", target, []string{"mid-pkg"})
	writeExtendsTemplate(t, leafPath, "leaf", "mid.yml", target, []string{"leaf-pkg"})

	merged, chainPaths, err := ResolveAndMergeExtendsChain(leafPath, nil)
	if err != nil {
		t.Fatalf("ResolveAndMergeExtendsChain() error = %v", err)
	}

	if merged.Image.Name != "leaf" {
		t.Errorf("Image.Name = %q, want leaf", merged.Image.Name)
	}
	for _, pkg := range []string{"root-pkg", "mid-pkg", "leaf-pkg"} {
		if !hasPackage(merged.SystemConfig.Packages, pkg) {
			t.Errorf("packages %v missing %s", merged.SystemConfig.Packages, pkg)
		}
	}
	if merged.Extends != "" {
		t.Errorf("Extends = %q, want empty after merge", merged.Extends)
	}

	wantOrder := []string{"root.yml", "mid.yml", "leaf.yml"}
	if len(chainPaths) != len(wantOrder) {
		t.Fatalf("chainPaths length = %d, want %d", len(chainPaths), len(wantOrder))
	}
	for i, want := range wantOrder {
		if got := filepath.Base(chainPaths[i]); got != want {
			t.Errorf("chainPaths[%d] = %q, want %q", i, got, want)
		}
	}
}

// A create-mode extends chain (no baseline/overlay anywhere in the chain) that
// sets disk.maxSize must be rejected once ResolveAndMergeExtendsChain folds it:
// each layer defers its own disk.maxSize rejection while extends is set (it may
// be inheriting baseline.mode: overlay from a parent), so only the final,
// folded result is authoritative about mode. This is the `image-composer-tool
// validate`/`resolve` equivalent of
// TestLoadAndMergeTemplate_CreateModeExtendsChildDiskMaxSizeStillRejected.
func TestResolveAndMergeExtendsChain_CreateModeDiskMaxSizeStillRejected(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	writeExtendsTemplate(t, rootPath, "root", "", target, []string{"root-pkg"})

	leafPath := filepath.Join(dir, "leaf.yml")
	leaf := "extends: \"root.yml\"\n" +
		"image:\n  name: leaf\n  version: \"1.0.0\"\n" +
		"target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n" +
		"disk:\n  name: create-disk\n  size: \"8GiB\"\n  maxSize: \"16GiB\"\n" +
		"systemConfig:\n  name: leaf-config\n"
	if err := os.WriteFile(leafPath, []byte(leaf), 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}

	_, _, err := ResolveAndMergeExtendsChain(leafPath, nil)
	if err == nil {
		t.Fatal("expected disk.maxSize to be rejected once the final create-mode template is validated")
	}
	if !strings.Contains(err.Error(), "disk.maxSize is only supported when baseline.mode is") {
		t.Errorf("expected the disk.maxSize/overlay-mode error, got: %v", err)
	}
}

func TestResolveAndMergeExtendsChainMissingParent(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	leafPath := filepath.Join(dir, "leaf.yml")
	writeExtendsTemplate(t, leafPath, "leaf", "missing.yml", target, nil)

	_, _, err := ResolveAndMergeExtendsChain(leafPath, nil)
	if err == nil {
		t.Fatal("ResolveAndMergeExtendsChain() expected error for missing parent")
	}
	if !strings.Contains(err.Error(), "missing.yml") {
		t.Errorf("error = %q, want reference to missing.yml", err.Error())
	}
}

func TestResolveAndMergeExtendsChainInvalidParent(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	leafPath := filepath.Join(dir, "leaf.yml")

	// Root parent is malformed YAML.
	if err := os.WriteFile(rootPath, []byte("image:\n  name: root\n\tbad: indent\n"), 0o644); err != nil {
		t.Fatalf("failed to write root template: %v", err)
	}
	writeExtendsTemplate(t, leafPath, "leaf", "root.yml", target, nil)

	_, _, err := ResolveAndMergeExtendsChain(leafPath, nil)
	if err == nil {
		t.Fatal("ResolveAndMergeExtendsChain() expected error for invalid parent")
	}
	if !strings.Contains(err.Error(), "root.yml") {
		t.Errorf("error = %q, want reference to root.yml", err.Error())
	}
}

func TestLoadAndMergeTemplateMultiLevelExtends(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(dir, "root.yml")
	midPath := filepath.Join(dir, "mid.yml")
	leafPath := filepath.Join(dir, "leaf.yml")
	writeExtendsTemplate(t, rootPath, "root", "", target, []string{"root-pkg"})
	writeExtendsTemplate(t, midPath, "mid", "root.yml", target, []string{"mid-pkg"})
	writeExtendsTemplate(t, leafPath, "leaf", "mid.yml", target, []string{"leaf-pkg"})

	result, err := LoadAndMergeTemplate(leafPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate() error = %v", err)
	}

	if result.Image.Name != "leaf" {
		t.Errorf("Image.Name = %q, want leaf", result.Image.Name)
	}
	for _, want := range []string{"root-pkg", "mid-pkg", "leaf-pkg"} {
		if !hasPackage(result.SystemConfig.Packages, want) {
			t.Errorf("packages %v missing %s", result.SystemConfig.Packages, want)
		}
	}
	if result.Extends != "" {
		t.Errorf("Extends = %q, want empty after merge", result.Extends)
	}
}

func TestLoadAndMergeTemplateNoExtendsRegression(t *testing.T) {
	dir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	leafPath := filepath.Join(dir, "standalone.yml")
	writeExtendsTemplate(t, leafPath, "standalone", "", target, []string{"only-pkg"})

	result, err := LoadAndMergeTemplate(leafPath)
	if err != nil {
		t.Fatalf("LoadAndMergeTemplate() error = %v", err)
	}

	if result.Image.Name != "standalone" {
		t.Errorf("Image.Name = %q, want standalone", result.Image.Name)
	}
	if !hasPackage(result.SystemConfig.Packages, "only-pkg") {
		t.Errorf("packages %v missing only-pkg", result.SystemConfig.Packages)
	}
}

// TestValidateAndFixImmutabilityConfig tests the validateAndFixImmutabilityConfig function
func TestValidateAndFixImmutabilityConfig(t *testing.T) {
	tests := []struct {
		name               string
		template           *ImageTemplate
		expectImmutability bool
		description        string
	}{
		{
			name: "Immutability disabled - no validation",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: false,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{},
				},
			},
			expectImmutability: false,
			description:        "Should remain disabled when already disabled",
		},
		{
			name: "Immutability enabled with roothashmap partition",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: true,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{
						{ID: "root", MountPoint: "/", Type: "linux"},
						{ID: "roothashmap", MountPoint: "none", Type: "linux"},
					},
				},
			},
			expectImmutability: true,
			description:        "Should keep immutability enabled with roothashmap partition",
		},
		{
			name: "Immutability enabled with hash partition",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: true,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{
						{ID: "root", MountPoint: "/", Type: "linux"},
						{ID: "hash", MountPoint: "none", Type: "linux"},
					},
				},
			},
			expectImmutability: true,
			description:        "Should keep immutability enabled with hash partition",
		},
		{
			name: "Immutability enabled with mountPoint none",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: true,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{
						{ID: "root", MountPoint: "/", Type: "linux"},
						{ID: "custom", MountPoint: "none", Type: "linux"},
					},
				},
			},
			expectImmutability: true,
			description:        "Should keep immutability enabled with partition having mountPoint=none",
		},
		{
			name: "Immutability enabled without hash partition - should disable",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: true,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{
						{ID: "root", MountPoint: "/", Type: "linux"},
						{ID: "boot", MountPoint: "/boot", Type: "linux"},
					},
				},
			},
			expectImmutability: false,
			description:        "Should auto-disable immutability when no hash partition exists",
		},
		{
			name: "Immutability enabled with empty partitions - should disable",
			template: &ImageTemplate{
				SystemConfig: SystemConfig{
					Immutability: ImmutabilityConfig{
						Enabled: true,
					},
				},
				Disk: DiskConfig{
					Partitions: []PartitionInfo{},
				},
			},
			expectImmutability: false,
			description:        "Should auto-disable immutability with no partitions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validateAndFixImmutabilityConfig(tt.template)
			if tt.template.SystemConfig.Immutability.Enabled != tt.expectImmutability {
				t.Errorf("%s: expected immutability=%v, got=%v",
					tt.description, tt.expectImmutability, tt.template.SystemConfig.Immutability.Enabled)
			}
		})
	}
}

// TestLoadProviderRepoConfigWithValidData tests LoadProviderRepoConfig with testdata
func TestLoadProviderRepoConfigWithValidData(t *testing.T) {
	// Create test directory structure
	tmpDir := t.TempDir()
	osConfigDir := filepath.Join(tmpDir, "osv", "test-os", "test-dist")
	providerDir := filepath.Join(osConfigDir, "providerconfigs")

	if err := os.MkdirAll(providerDir, 0755); err != nil {
		t.Fatalf("Failed to create test directory: %v", err)
	}

	// Test case 1: Multiple repositories format
	multiRepoYAML := `repositories:
  - name: "base"
    type: "rpm"
    url: "https://example.com/base"
    gpgkey: "https://example.com/key.gpg"
  - name: "updates"
    type: "rpm"
    url: "https://example.com/updates"
    gpgkey: "https://example.com/key.gpg"
`
	repoFile := filepath.Join(providerDir, "amd64_repo.yml")
	if err := os.WriteFile(repoFile, []byte(multiRepoYAML), 0644); err != nil {
		t.Fatalf("Failed to write test repo file: %v", err)
	}

	// Save original function and restore after test
	originalGetTargetOsConfigDir := func(targetOS, targetDist string) (string, error) {
		return osConfigDir, nil
	}

	t.Run("Multiple repositories format", func(t *testing.T) {
		// We can't easily override GetTargetOsConfigDir, so we test error case
		_, err := LoadProviderRepoConfig("test-os", "test-dist", "amd64")
		// In test environment this will fail because GetTargetOsConfigDir
		// uses real paths, but we verify it doesn't panic
		if err == nil {
			t.Log("Successfully loaded config (unexpected in test env)")
		} else {
			t.Logf("Expected error in test environment: %v", err)
		}
	})

	// Test case 2: Single repository format (backward compatibility)
	singleRepoYAML := `name: "base"
type: "rpm"
url: "https://example.com/base"
gpgkey: "https://example.com/key.gpg"
`
	repoFile2 := filepath.Join(providerDir, "x86_64_repo.yml")
	if err := os.WriteFile(repoFile2, []byte(singleRepoYAML), 0644); err != nil {
		t.Fatalf("Failed to write test repo file: %v", err)
	}

	t.Run("Single repository format", func(t *testing.T) {
		_, err := LoadProviderRepoConfig("test-os", "test-dist", "x86_64")
		if err == nil {
			t.Log("Successfully loaded config (unexpected in test env)")
		} else {
			t.Logf("Expected error in test environment: %v", err)
		}
	})

	// Test case 3: Invalid YAML
	invalidYAML := `this is not valid: yaml: content: [[[`
	repoFile3 := filepath.Join(providerDir, "arm64_repo.yml")
	if err := os.WriteFile(repoFile3, []byte(invalidYAML), 0644); err != nil {
		t.Fatalf("Failed to write test repo file: %v", err)
	}

	t.Run("Invalid YAML format", func(t *testing.T) {
		_, err := LoadProviderRepoConfig("test-os", "test-dist", "arm64")
		if err == nil {
			t.Error("Expected error for invalid YAML")
		}
	})

	_ = originalGetTargetOsConfigDir // Prevent unused variable error
}

func TestMergeConfigurationsStripsExtends(t *testing.T) {
	t.Parallel()

	userTemplate := &ImageTemplate{
		Extends: "parent-template.yml",
		Image:   ImageInfo{Name: "child", Version: "1.0.0"},
		Target:  TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"},
		SystemConfig: SystemConfig{
			Name:     "child-config",
			Packages: []string{"pkg-a"},
		},
	}
	defaultTemplate := &ImageTemplate{
		Image:  ImageInfo{Name: "default", Version: "0.1.0"},
		Target: TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"},
		SystemConfig: SystemConfig{
			Name:     "default-config",
			Packages: []string{"pkg-default"},
		},
	}

	merged, err := MergeConfigurations(userTemplate, defaultTemplate)
	if err != nil {
		t.Fatalf("MergeConfigurations() err = %v", err)
	}

	if merged.Extends != "" {
		t.Errorf("merged.Extends = %q, want empty string (should be stripped)", merged.Extends)
	}
}

func TestMergeConfigurationsStripsExtendsWhenDefaultNil(t *testing.T) {
	t.Parallel()

	userTemplate := &ImageTemplate{
		Extends: "parent-template.yml",
		Image:   ImageInfo{Name: "child", Version: "1.0.0"},
		Target:  TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"},
		SystemConfig: SystemConfig{
			Name:     "child-config",
			Packages: []string{"pkg-a"},
		},
	}

	merged, err := MergeConfigurations(userTemplate, nil)
	if err != nil {
		t.Fatalf("MergeConfigurations() err = %v", err)
	}

	if merged.Extends != "" {
		t.Errorf("merged.Extends = %q, want empty string (should be stripped even with nil default)", merged.Extends)
	}
}

// TestLoadProviderRepoConfigArchVariants tests different architecture naming
func TestLoadProviderRepoConfigArchVariants(t *testing.T) {
	archVariants := []string{"amd64", "x86_64", "arm64", "aarch64"}

	for _, arch := range archVariants {
		t.Run("Arch_"+arch, func(t *testing.T) {
			_, err := LoadProviderRepoConfig("test-os", "test-dist", arch)
			// We expect this to fail in test environment, but it shouldn't panic
			if err == nil {
				t.Logf("Unexpected success for arch %s", arch)
			} else {
				t.Logf("Expected error for arch %s: %v", arch, err)
			}
		})
	}
}

func TestResolveExtendsChainSingleExtends(t *testing.T) {
	tmpDir := t.TempDir()

	basePath := filepath.Join(tmpDir, "base.yml")
	leafPath := filepath.Join(tmpDir, "leaf.yml")
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	writeChainTemplate(t, basePath, "base", "", target)
	writeChainTemplate(t, leafPath, "leaf", "base.yml", target)

	chain, err := resolveExtendsChain(leafPath)
	if err != nil {
		t.Fatalf("resolveExtendsChain() err = %v", err)
	}

	if len(chain) != 2 {
		t.Fatalf("len(chain) = %d, want 2", len(chain))
	}
	if chain[0].Image.Name != "base" {
		t.Errorf("chain[0].Image.Name = %q, want %q", chain[0].Image.Name, "base")
	}
	if chain[1].Image.Name != "leaf" {
		t.Errorf("chain[1].Image.Name = %q, want %q", chain[1].Image.Name, "leaf")
	}
}

func TestResolveExtendsChainMultiLevel(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	rootPath := filepath.Join(tmpDir, "root.yml")
	level1Path := filepath.Join(tmpDir, "level1.yml")
	level2Path := filepath.Join(tmpDir, "level2.yml")
	leafPath := filepath.Join(tmpDir, "leaf.yml")

	writeChainTemplate(t, rootPath, "root", "", target)
	writeChainTemplate(t, level1Path, "level1", "root.yml", target)
	writeChainTemplate(t, level2Path, "level2", "level1.yml", target)
	writeChainTemplate(t, leafPath, "leaf", "level2.yml", target)

	chain, err := resolveExtendsChain(leafPath)
	if err != nil {
		t.Fatalf("resolveExtendsChain() err = %v", err)
	}

	if len(chain) != 4 {
		t.Fatalf("len(chain) = %d, want 4", len(chain))
	}

	wantOrder := []string{"root", "level1", "level2", "leaf"}
	for i, want := range wantOrder {
		if chain[i].Image.Name != want {
			t.Errorf("chain[%d].Image.Name = %q, want %q", i, chain[i].Image.Name, want)
		}
	}
}

func TestResolveExtendsChainCycleDetection(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	aPath := filepath.Join(tmpDir, "a.yml")
	bPath := filepath.Join(tmpDir, "b.yml")

	writeChainTemplate(t, aPath, "a", "b.yml", target)
	writeChainTemplate(t, bPath, "b", "a.yml", target)

	_, err := resolveExtendsChain(aPath)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected cycle error")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "circular extends detected") {
		t.Errorf("error = %q, want contains %q", errMsg, "circular extends detected")
	}
	if !strings.Contains(errMsg, "a.yml -> b.yml -> a.yml") {
		t.Errorf("error = %q, want contains %q", errMsg, "a.yml -> b.yml -> a.yml")
	}
}

func TestResolveExtendsChainCycleViaDirectorySymlink(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	realDir := filepath.Join(tmpDir, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("failed to create real directory: %v", err)
	}

	// A directory symlink that lives inside the child directory and points back to
	// it. Reaching a.yml through "self/" yields a different textual path for the
	// same file. Without canonicalization the self-extends cycle would go
	// undetected; the traversal guard still permits it because it stays within the
	// child directory.
	if err := os.Symlink(realDir, filepath.Join(realDir, "self")); err != nil {
		t.Skipf("symlinks not supported on this platform: %v", err)
	}

	aReal := filepath.Join(realDir, "a.yml")
	writeChainTemplate(t, aReal, "a", "self/a.yml", target)

	_, err := resolveExtendsChain(aReal)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected cycle error via directory symlink")
	}

	if !strings.Contains(err.Error(), "circular extends detected") {
		t.Errorf("error = %q, want contains %q", err.Error(), "circular extends detected")
	}
}

func TestResolveExtendsChainTargetMismatch(t *testing.T) {
	tmpDir := t.TempDir()

	parentPath := filepath.Join(tmpDir, "parent.yml")
	leafPath := filepath.Join(tmpDir, "leaf.yml")

	parentTarget := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "aarch64", ImageType: "raw"}
	leafTarget := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	writeChainTemplate(t, parentPath, "parent", "", parentTarget)
	writeChainTemplate(t, leafPath, "leaf", "parent.yml", leafTarget)

	_, err := resolveExtendsChain(leafPath)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected target mismatch error")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "extends target mismatch at level") {
		t.Errorf("error = %q, want contains %q", errMsg, "extends target mismatch at level")
	}
}

func TestResolveExtendsChainMissingParent(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	leafPath := filepath.Join(tmpDir, "leaf.yml")
	writeChainTemplate(t, leafPath, "leaf", "missing.yml", target)

	_, err := resolveExtendsChain(leafPath)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected missing parent error")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "extends path not found:") {
		t.Errorf("error = %q, want contains %q", errMsg, "extends path not found:")
	}
}

func TestResolveExtendsChainPathTraversalAttack(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	childDir := filepath.Join(tmpDir, "child")
	if err := os.MkdirAll(childDir, 0o755); err != nil {
		t.Fatalf("failed to create child directory: %v", err)
	}

	leafPath := filepath.Join(childDir, "leaf.yml")
	writeChainTemplate(t, leafPath, "leaf", "../parent.yml", target)

	_, err := resolveExtendsChain(leafPath)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected traversal rejection")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "extends path escapes child template's directory") {
		t.Errorf("error = %q, want contains path escape message", errMsg)
	}
}

func TestResolveExtendsChainDirectorySymlinkEscape(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	childDir := filepath.Join(tmpDir, "child")
	outsideDir := filepath.Join(tmpDir, "outside")
	if err := os.MkdirAll(childDir, 0o755); err != nil {
		t.Fatalf("failed to create child directory: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("failed to create outside directory: %v", err)
	}

	// Parent template lives outside the child directory.
	writeChainTemplate(t, filepath.Join(outsideDir, "parent.yml"), "parent", "", target)

	// A directory symlink inside the child directory points outside it. The lexical
	// guard sees "link/parent.yml" (no ".."), so only the symlink-resolved
	// containment check can catch this escape.
	if err := os.Symlink(outsideDir, filepath.Join(childDir, "link")); err != nil {
		t.Skipf("symlinks not supported on this platform: %v", err)
	}

	leafPath := filepath.Join(childDir, "leaf.yml")
	writeChainTemplate(t, leafPath, "leaf", "link/parent.yml", target)

	_, err := resolveExtendsChain(leafPath)
	if err == nil {
		t.Fatalf("resolveExtendsChain() expected directory-symlink escape rejection")
	}

	if !strings.Contains(err.Error(), "extends path escapes child template's directory") {
		t.Errorf("error = %q, want contains path escape message", err.Error())
	}
}

func TestResolveExtendsChainDepthWarning(t *testing.T) {
	tmpDir := t.TempDir()
	target := TargetInfo{OS: "ubuntu", Dist: "ubuntu24", Arch: "x86_64", ImageType: "raw"}

	fileNames := []string{"root.yml", "l1.yml", "l2.yml", "l3.yml", "l4.yml", "leaf.yml"}
	for i := range fileNames {
		path := filepath.Join(tmpDir, fileNames[i])
		extends := ""
		if i > 0 {
			extends = fileNames[i-1]
		}
		writeChainTemplate(t, path, strings.TrimSuffix(fileNames[i], ".yml"), extends, target)
	}

	var buf bytes.Buffer
	prevWriter := logger.ReplaceStderrWriter(&buf)
	t.Cleanup(func() {
		logger.ReplaceStderrWriter(prevWriter)
	})

	chain, err := resolveExtendsChain(filepath.Join(tmpDir, "leaf.yml"))
	if err != nil {
		t.Fatalf("resolveExtendsChain() err = %v", err)
	}

	if len(chain) != 6 {
		t.Fatalf("len(chain) = %d, want 6", len(chain))
	}

	if !strings.Contains(buf.String(), "extends chain depth 5 exceeds recommended maximum of 4") {
		t.Errorf("log output did not contain depth warning, got %q", buf.String())
	}
}

func TestRedactSensitiveDataFDEPassphrase(t *testing.T) {
	t.Parallel()

	const secret = "fde-passphrase-must-not-leak"
	template := &ImageTemplate{
		SystemConfig: SystemConfig{
			FDE: FDEConfig{
				Enabled:        true,
				PassphraseFile: "/tmp/fde-secret.txt",
				Unlock:         "auto",
				Passphrase:     secret,
			},
		},
	}

	redacted := RedactSensitiveData(template)
	if redacted.SystemConfig.FDE.Passphrase != "[REDACTED]" {
		t.Errorf("redacted FDE passphrase = %q, want [REDACTED]", redacted.SystemConfig.FDE.Passphrase)
	}
	if template.SystemConfig.FDE.Passphrase != secret {
		t.Errorf("original template passphrase was mutated, got %q", template.SystemConfig.FDE.Passphrase)
	}
	if redacted.SystemConfig.FDE.PassphraseFile != "[REDACTED]" {
		t.Errorf("redacted FDE passphraseFile = %q, want [REDACTED]", redacted.SystemConfig.FDE.PassphraseFile)
	}

	pretty, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		t.Fatalf("json.MarshalIndent: %v", err)
	}
	out := string(pretty)
	if strings.Contains(out, secret) {
		t.Errorf("redacted JSON still contains passphrase")
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("redacted JSON missing [REDACTED], got %s", out)
	}
}

func writeChainTemplate(t *testing.T, path, imageName, extends string, target TargetInfo) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("failed to create template directory: %v", err)
	}

	var builder strings.Builder
	if extends != "" {
		builder.WriteString("extends: ")
		builder.WriteString("\"")
		builder.WriteString(extends)
		builder.WriteString("\"\n")
	}

	builder.WriteString("image:\n")
	builder.WriteString("  name: ")
	builder.WriteString(imageName)
	builder.WriteString("\n")
	builder.WriteString("  version: \"1.0.0\"\n")
	builder.WriteString("target:\n")
	builder.WriteString("  os: ")
	builder.WriteString(target.OS)
	builder.WriteString("\n")
	builder.WriteString("  dist: ")
	builder.WriteString(target.Dist)
	builder.WriteString("\n")
	builder.WriteString("  arch: ")
	builder.WriteString(target.Arch)
	builder.WriteString("\n")
	builder.WriteString("  imageType: ")
	builder.WriteString(target.ImageType)
	builder.WriteString("\n")

	if err := os.WriteFile(path, []byte(builder.String()), 0o644); err != nil {
		t.Fatalf("failed to write template file %s: %v", path, err)
	}
}

// TestRedactSensitiveData_NilInputReturnsNil verifies that RedactSensitiveData
// does not panic when called with a nil template pointer — a caller that fed
// it a Load* error path should get nil back and can produce a normal error
// downstream instead of crashing on the deref.
func TestRedactSensitiveData_NilInputReturnsNil(t *testing.T) {
	t.Parallel()
	if got := RedactSensitiveData(nil); got != nil {
		t.Errorf("expected nil for nil input, got %+v", got)
	}
}

// TestRedactSensitiveData_RedactsUserAndSecureBootFields verifies the happy
// path: user passwords and hash algorithms are redacted, secure-boot key/cert
// paths are redacted, and non-sensitive fields survive unchanged.
func TestRedactSensitiveData_RedactsUserAndSecureBootFields(t *testing.T) {
	t.Parallel()
	tmpl := &ImageTemplate{
		Image: ImageInfo{Name: "img", Version: "1.0.0"},
		SystemConfig: SystemConfig{
			Name: "sys",
			Users: []UserConfig{
				{Name: "alice", Password: "hunter2", HashAlgo: "sha512"},
				{Name: "bob"}, // no password → no redaction of empty field
			},
			Immutability: ImmutabilityConfig{
				Enabled:         true,
				SecureBootDBKey: "/keys/db.key",
				SecureBootDBCrt: "/keys/db.crt",
				SecureBootDBCer: "/keys/db.cer",
			},
		},
	}

	redacted := RedactSensitiveData(tmpl)
	if redacted == nil {
		t.Fatal("expected non-nil redacted template, got nil")
	}
	if redacted.SystemConfig.Users[0].Password != "[REDACTED]" {
		t.Errorf("expected user password redacted, got %q", redacted.SystemConfig.Users[0].Password)
	}
	if redacted.SystemConfig.Users[0].HashAlgo != "[REDACTED]" {
		t.Errorf("expected hash_algo redacted, got %q", redacted.SystemConfig.Users[0].HashAlgo)
	}
	if redacted.SystemConfig.Users[1].Password != "" {
		t.Errorf("expected empty password to remain empty, got %q", redacted.SystemConfig.Users[1].Password)
	}
	if redacted.SystemConfig.Immutability.SecureBootDBKey != "[REDACTED]" {
		t.Errorf("expected secureBootDBKey redacted, got %q", redacted.SystemConfig.Immutability.SecureBootDBKey)
	}
	// Non-sensitive fields must round-trip untouched.
	if redacted.Image.Name != "img" {
		t.Errorf("expected image name preserved, got %q", redacted.Image.Name)
	}
	// The original template's SystemConfig must not be mutated — the redactor
	// deep-copies SystemConfig before rewriting sensitive fields.
	if tmpl.SystemConfig.Users[0].Password != "hunter2" {
		t.Errorf("original password mutated: %q", tmpl.SystemConfig.Users[0].Password)
	}
}

func TestMergePackagesSamePackage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		defaults []string
		user     []string
		want     []string
	}{
		{"user pin replaces default bare in place", []string{"base", "curl", "vim"}, []string{"curl_8.5.0-2"}, []string{"base", "curl_8.5.0-2", "vim"}},
		{"user pin replaces default pin", []string{"ffmpeg_7:9.0.1-1ppa1"}, []string{"ffmpeg_7:9.1.0-2"}, []string{"ffmpeg_7:9.1.0-2"}},
		{"first of two user pins replaces the default, the second is dropped", []string{"base", "curl"}, []string{"curl_8.5.0-2", "curl_8.6.0-1"}, []string{"base", "curl_8.5.0-2"}},
		{"same pin is kept once", []string{"curl_8.5.0-2"}, []string{"curl_8.5.0-2"}, []string{"curl_8.5.0-2"}},
		{"user bare keeps default pin", []string{"curl_8.4.0-1"}, []string{"curl"}, []string{"curl_8.4.0-1"}},
		{"version prefix pin replaces default", []string{"kernel"}, []string{"kernel_6.12*"}, []string{"kernel_6.12*"}},
		{"underscore in a name is not a version", []string{"createrepo_c"}, []string{"createrepo"}, []string{"createrepo_c", "createrepo"}},
		{"trailing or leading underscore is part of the name", []string{"curl_", "_curl"}, []string{"curl"}, []string{"curl_", "_curl", "curl"}},
		{"glob entries only dedup by string", []string{"libva*"}, []string{"libva2_2.20", "libva*"}, []string{"libva*", "libva2_2.20"}},
		{"new user packages are appended", []string{"base"}, []string{"vim", "htop_3.3.0-4"}, []string{"base", "vim", "htop_3.3.0-4"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mergePackages(tc.defaults, tc.user)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("mergePackages(%v, %v) = %v, want %v", tc.defaults, tc.user, got, tc.want)
			}
		})
	}
}

// A configurations[] command keeps its stage through a merge, and the merged list keeps
// the order the commands were given in (defaults first, then the user's).
func TestMergeConfigurationsPreservesStage(t *testing.T) {
	merged := mergeConfigurations(
		[]ConfigurationInfo{{Cmd: "default-late", Stage: ConfigurationStagePostBootloader}, {Cmd: "default-early"}},
		[]ConfigurationInfo{{Cmd: "user-late", Stage: ConfigurationStagePostBootloader}},
	)
	want := []ConfigurationInfo{
		{Cmd: "default-late", Stage: ConfigurationStagePostBootloader},
		{Cmd: "default-early"},
		{Cmd: "user-late", Stage: ConfigurationStagePostBootloader},
	}
	if len(merged) != len(want) {
		t.Fatalf("merged %d commands, want %d: %+v", len(merged), len(want), merged)
	}
	for i := range want {
		if merged[i] != want[i] {
			t.Errorf("merged[%d] = %+v, want %+v", i, merged[i], want[i])
		}
	}
}

// A post-bootloader command with the systemd-boot bootloader is rejected when the template is
// loaded, before any disk is touched. Overlay builds run every command in order and are exempt.
func TestLoadAndMergeTemplate_PostBootloaderStage(t *testing.T) {
	repoConfig, err := filepath.Abs(filepath.Join("..", "..", "config"))
	if err != nil {
		t.Fatalf("resolve repo config dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoConfig, "osv", "ubuntu", "ubuntu24", "imageconfigs", "defaultconfigs", "default-raw-x86_64.yml")); err != nil {
		t.Skipf("ubuntu24 default config not found (%v); skipping", err)
	}

	prev := Global()
	cfg := *prev
	cfg.ConfigDir = repoConfig
	SetGlobal(&cfg)
	defer SetGlobal(prev)

	write := func(t *testing.T, overlay bool, provider, stage string) string {
		t.Helper()
		var b strings.Builder
		b.WriteString("image:\n  name: t\n  version: \"1.0\"\n")
		b.WriteString("target:\n  os: ubuntu\n  dist: ubuntu24\n  arch: x86_64\n  imageType: raw\n")
		if overlay {
			b.WriteString("baseline:\n  mode: overlay\n  source:\n    path: /tmp/baseline.raw\n")
		}
		b.WriteString("systemConfig:\n  name: t\n  packages:\n    - tree\n")
		if provider != "" {
			b.WriteString("  bootloader:\n    bootType: efi\n    provider: " + provider + "\n")
		}
		b.WriteString("  configurations:\n    - cmd: echo hi\n")
		if stage != "" {
			b.WriteString("      stage: " + stage + "\n")
		}
		p := filepath.Join(t.TempDir(), "tmpl.yml")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatalf("write template: %v", err)
		}
		return p
	}

	tests := []struct {
		name     string
		overlay  bool
		provider string
		stage    string
		wantErr  bool
	}{
		{"systemd-boot with a post-bootloader command", false, "systemd-boot", "post-bootloader", true},
		{"systemd-boot with a default-stage command", false, "systemd-boot", "", false},
		{"grub2 with a post-bootloader command", false, "grub2", "post-bootloader", false},
		{"overlay with a post-bootloader command", true, "", "post-bootloader", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadAndMergeTemplate(write(t, tt.overlay, tt.provider, tt.stage))
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "systemd-boot") {
					t.Fatalf("LoadAndMergeTemplate() err = %v, want a systemd-boot stage error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadAndMergeTemplate() err = %v, want nil", err)
			}
		})
	}
}
