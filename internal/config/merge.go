package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
)

// DefaultConfigLoader handles loading and merging default configurations
type DefaultConfigLoader struct {
	targetOs   string
	targetDist string
	targetArch string
}

// NewDefaultConfigLoader creates a new config loader
func NewDefaultConfigLoader(os, dist, arch string) *DefaultConfigLoader {
	return &DefaultConfigLoader{
		targetOs:   os,
		targetDist: dist,
		targetArch: arch,
	}
}

// LoadDefaultConfig loads the appropriate default configuration based on image type
func (d *DefaultConfigLoader) LoadDefaultConfig(imageType string) (*ImageTemplate, error) {

	// Determine the default config file based on image type
	var defaultConfigFile string
	switch imageType {
	case "raw":
		defaultConfigFile = fmt.Sprintf("default-raw-%s.yml", d.targetArch)
	case "img":
		defaultConfigFile = fmt.Sprintf("default-initrd-%s.yml", d.targetArch)
	case "iso":
		defaultConfigFile = fmt.Sprintf("default-iso-%s.yml", d.targetArch)
	case "wsl2":
		defaultConfigFile = fmt.Sprintf("default-wsl2-%s.yml", d.targetArch)
	default:
		log.Errorf("Unsupported image type: %s", imageType)
		return nil, fmt.Errorf("unsupported image type: %s", imageType)
	}

	// Get the target OS config directory
	targetOsConfigDir, err := GetTargetOsConfigDir(d.targetOs, d.targetDist)
	if err != nil {
		return nil, fmt.Errorf("failed to get target OS config directory: %w", err)
	}

	// Build the full path to the default config
	defaultConfigPath := filepath.Join(targetOsConfigDir, "imageconfigs", "defaultconfigs", defaultConfigFile)

	log.Infof("Loading default configuration from: %s", defaultConfigPath)

	// Check if the file exists
	if _, err := os.Stat(defaultConfigPath); os.IsNotExist(err) {
		log.Errorf("Default config file not found: %s", defaultConfigPath)
		return nil, fmt.Errorf("default config file not found: %s", defaultConfigPath)
	}

	// Load the default configuration
	defaultTemplate, err := LoadTemplate(defaultConfigPath, true)
	if err != nil {
		return nil, fmt.Errorf("failed to load default configuration: %w", err)
	}

	log.Infof("Successfully loaded default configuration for %s/%s/%s-%s",
		d.targetOs, d.targetDist, d.targetArch, imageType)

	return defaultTemplate, nil
}

// MergeConfigurations merges user template with default configuration
// User configuration takes precedence over default configuration
func MergeConfigurations(userTemplate, defaultTemplate *ImageTemplate) (*ImageTemplate, error) {

	if userTemplate == nil {
		log.Errorf("User template cannot be nil")
		return nil, fmt.Errorf("user template cannot be nil")
	}

	// If no default template, use user template as-is
	if defaultTemplate == nil {
		log.Warn("Default template is nil, using user template as-is")
		userTemplate.Extends = ""
		return userTemplate, nil
	}

	// Start with a copy of the default template
	mergedTemplate := *defaultTemplate

	// Update the template path list
	for _, path := range userTemplate.PathList {
		if !slice.Contains(mergedTemplate.PathList, path) {
			mergedTemplate.PathList = append(mergedTemplate.PathList, path)
		}
	}

	// Metadata does not inherit: it is whatever this layer declares, and nothing
	// when it declares none. The assignment is unconditional for that reason —
	// the struct copy above carries the parent's block, and leaving it in place
	// would make a child that never described itself claim its parent's
	// description. A child is a different image, so the parent's words would
	// misdescribe it; and the block feeds discovery and search, which read it
	// per file rather than from the merged result. See "metadata does not
	// inherit" in image-templates/COMPOSITION.md.
	mergedTemplate.Metadata = userTemplate.Metadata

	// Override with user-specified values
	// Image section - always use user values if provided
	if userTemplate.Image.Name != "" {
		mergedTemplate.Image.Name = userTemplate.Image.Name
	}
	if userTemplate.Image.Version != "" {
		mergedTemplate.Image.Version = userTemplate.Image.Version
	}

	mergedTemplate.Target = userTemplate.Target

	// Baseline configuration - user override if provided. The struct copy above
	// only carries the default's baseline; without this the user's overlay-mode
	// baseline would be silently dropped and the build would fall back to create.
	if userTemplate.Baseline != nil {
		mergedTemplate.Baseline = userTemplate.Baseline
		log.Debugf("User baseline config overrides default (mode=%s)", userTemplate.Baseline.Mode)
	}

	// OverlayPolicy is a top-level peer to baseline; carry the user override
	// so it is not dropped by the struct copy above.
	if userTemplate.OverlayPolicy != nil {
		mergedTemplate.OverlayPolicy = userTemplate.OverlayPolicy
	}

	// Disk configuration - user override if provided
	if !isEmptyDiskConfig(userTemplate.Disk) {
		mergedTemplate.Disk = userTemplate.Disk
		log.Debugf("User disk config overrides default")
	}

	// System configuration - merge intelligently
	if !isEmptySystemConfig(userTemplate.SystemConfig) {
		mergedTemplate.SystemConfig = mergeSystemConfig(defaultTemplate.SystemConfig, userTemplate.SystemConfig)
		log.Debugf("Merged system config: %s", mergedTemplate.SystemConfig.Name)
	} else {
		// Use default system config if user didn't provide one
		mergedTemplate.SystemConfig = defaultTemplate.SystemConfig
	}

	// NOTE on overlay package sets: overlay mode must not inherit the create-mode
	// default OS package set (ubuntu-minimal, systemd-boot, dracut-core, the kernel,
	// …), which describes how to build an image from scratch and would re-seed the
	// whole base toolchain the frozen baseline already provides. That suppression is
	// NOT applied here: MergeConfigurations is also the per-layer step used to fold a
	// user's `extends` chain (parent -> leaf), where `defaultTemplate` is a PARENT
	// USER layer, not the OS default — stripping to the current layer's packages there
	// would drop packages an overlay leaf legitimately inherits from its parent
	// (user-to-user package inheritance is additive). Instead, overlay's own default
	// exclusion is structural: LoadAndMergeTemplate returns the folded user chain
	// BEFORE the OS default is ever merged (see the IsOverlayMode early return), so
	// no OS-default package can enter an overlay build in the first place.

	// Package repositories - merge intelligently
	mergedTemplate.PackageRepositories = mergePackageRepositories(
		defaultTemplate.PackageRepositories,
		userTemplate.PackageRepositories,
	)
	if len(mergedTemplate.PackageRepositories) > 0 {
		log.Debugf("Merged %d package repositories", len(mergedTemplate.PackageRepositories))
	}

	// Strip extends from merged result — it is a build-time directive, not part of the output
	mergedTemplate.Extends = ""

	validateAndFixImmutabilityConfig(&mergedTemplate)

	// Debug mode: Pretty print the merged template with sensitive data redacted
	if IsDebugMode() {
		redactedTemplate := RedactSensitiveData(&mergedTemplate)
		pretty, err := json.MarshalIndent(redactedTemplate, "", "  ")
		if err != nil {
			log.Warnf("Failed to pretty print merged template: %v", err)
		} else {
			log.Debugf("Merged Template (sensitive data redacted):\n%s", string(pretty))
		}
	}

	log.Debugf("Merged template: name=%s, systemConfig=%s, immutability=%t users=%d",
		mergedTemplate.Image.Name, mergedTemplate.SystemConfig.Name, mergedTemplate.IsImmutabilityEnabled(), len(mergedTemplate.GetUsers()))

	return &mergedTemplate, nil
}

// RedactedValue replaces a sensitive field in a copy made for display or
// logging. Exported so callers that redact a value this package never sees —
// the API's generated delta, which carries a password hash — mark it the same
// way a redacted template does.
const RedactedValue = "[REDACTED]"

// RedactSensitiveData returns a copy of the template with sensitive data redacted for
// safe display or logging. The top-level ImageTemplate is shallow-copied and only
// SystemConfig is deep-copied — via redactSensitiveSystemConfig, which replaces
// user passwords, hash algorithms, and secure-boot key/cert/cer paths with
// "[REDACTED]". The downloads of the package repositories and additionalFiles are
// copied too, with their header values and URL query hidden, and so is the URL of
// the baseline. Every other field on
// the returned template (Baseline, Disk, per-source package slices, and any other slices, maps, or
// pointer targets) still aliases the input, so callers must NOT mutate those on
// the returned value. Returns nil when template is nil so callers get a
// well-defined empty value instead of a panic on the deref.
func RedactSensitiveData(template *ImageTemplate) *ImageTemplate {
	if template == nil {
		return nil
	}
	// Shallow-copy the top-level struct; only SystemConfig gets deep-copied below.
	redacted := *template
	redacted.SystemConfig = redactSensitiveSystemConfig(template.SystemConfig)
	// Custom download headers can hold an API key, and a download URL a signed query.
	repos, files := template.mapDownloads(redactedDownload)
	redacted.PackageRepositories, redacted.SystemConfig.AdditionalFiles = repos, files
	redacted.Baseline = redactedBaseline(template.Baseline)
	return &redacted
}

// redactSensitiveSystemConfig creates a copy of SystemConfig with sensitive fields redacted
func redactSensitiveSystemConfig(config SystemConfig) SystemConfig {
	redacted := config

	// Redact user passwords and sensitive user data
	if len(config.Users) > 0 {
		redacted.Users = make([]UserConfig, len(config.Users))
		for i, user := range config.Users {
			redactedUser := user
			// Redact password if present
			if user.Password != "" {
				redactedUser.Password = RedactedValue
			}
			// Redact hash algorithm to prevent revealing password security details
			if user.HashAlgo != "" {
				redactedUser.HashAlgo = RedactedValue
			}
			redacted.Users[i] = redactedUser
		}
	}

	// Redact secure boot keys/certificates (sensitive file paths that could reveal security setup)
	if config.Immutability.SecureBootDBKey != "" {
		redacted.Immutability.SecureBootDBKey = "[REDACTED]"
	}
	if config.Immutability.SecureBootDBCrt != "" {
		redacted.Immutability.SecureBootDBCrt = "[REDACTED]"
	}
	if config.Immutability.SecureBootDBCer != "" {
		redacted.Immutability.SecureBootDBCer = "[REDACTED]"
	}

	// Redact the resolved FDE passphrase and source path so they never appear in logs.
	if config.FDE.Passphrase != "" {
		redacted.FDE.Passphrase = "[REDACTED]"
	}
	if config.FDE.PassphraseFile != "" {
		redacted.FDE.PassphraseFile = "[REDACTED]"
	}

	// Redact dkms secure boot signing key/cert paths (sensitive file paths that
	// could reveal security setup), same treatment as the immutability keys above.
	if config.Dkms.SecureBoot.SigningKeyPath != "" {
		redacted.Dkms.SecureBoot.SigningKeyPath = "[REDACTED]"
	}
	if config.Dkms.SecureBoot.SigningCertPath != "" {
		redacted.Dkms.SecureBoot.SigningCertPath = "[REDACTED]"
	}
	if config.Dkms.SecureBoot.TargetKeyPath != "" {
		redacted.Dkms.SecureBoot.TargetKeyPath = "[REDACTED]"
	}
	if config.Dkms.SecureBoot.TargetCertPath != "" {
		redacted.Dkms.SecureBoot.TargetCertPath = "[REDACTED]"
	}

	return redacted
}

// mergeSystemConfig merges a single system configuration
func mergeSystemConfig(defaultConfig, userConfig SystemConfig) SystemConfig {
	merged := defaultConfig // Start with default

	// Override with user values where provided
	if userConfig.Name != "" {
		merged.Name = userConfig.Name
	}
	if userConfig.Description != "" {
		merged.Description = userConfig.Description
	}

	if userConfig.HostName != "" {
		merged.HostName = userConfig.HostName
	}

	if userConfig.Initramfs.Template != "" {
		merged.Initramfs.Template = userConfig.Initramfs.Template
	}

	// Merge immutability config - only if user provided some immutability configuration
	if !userConfig.Immutability.wasProvided {
		// User didn't provide any immutability config, keep default
		merged.Immutability = defaultConfig.Immutability
	} else {
		// User provided some immutability config, merge it
		merged.Immutability = mergeImmutabilityConfig(defaultConfig.Immutability, userConfig.Immutability)
	}

	// Merge FDE config - defaults do not define FDE, so take the user's config
	// whenever any FDE field was provided.
	if userConfig.FDE.Enabled || userConfig.FDE.PassphraseFile != "" || len(userConfig.FDE.Partitions) > 0 || userConfig.FDE.Unlock != "" {
		merged.FDE = userConfig.FDE
	}

	// Merge users config
	if len(userConfig.Users) > 0 {
		merged.Users = mergeUsers(defaultConfig.Users, userConfig.Users)
	}

	if len(userConfig.AdditionalFiles) > 0 {
		merged.AdditionalFiles = mergeAdditionalFiles(defaultConfig.AdditionalFiles, userConfig.AdditionalFiles)
	}

	if len(userConfig.Configurations) > 0 {
		merged.Configurations = mergeConfigurations(defaultConfig.Configurations, userConfig.Configurations)
	}

	// Merge bootloader config
	if !isEmptyBootloader(userConfig.Bootloader) {
		merged.Bootloader = mergeBootloader(defaultConfig.Bootloader, userConfig.Bootloader)
	}

	// Merge network config
	if !isEmptyNetworkConfig(userConfig.Network) {
		merged.Network = mergeNetworkConfig(defaultConfig.Network, userConfig.Network)
	}

	// Merge packages - user packages are added to default packages
	if len(userConfig.Packages) > 0 {
		merged.Packages = mergePackages(defaultConfig.Packages, userConfig.Packages)
	}

	// Merge kernel config
	merged.Kernel = mergeKernelConfig(defaultConfig.Kernel, userConfig.Kernel)

	// Merge dkms config - only if user provided some dkms configuration
	if !userConfig.Dkms.wasProvided {
		// User didn't provide any dkms config, keep default
		merged.Dkms = defaultConfig.Dkms
	} else {
		// User provided some dkms config, merge it
		merged.Dkms = mergeDkmsConfig(defaultConfig.Dkms, userConfig.Dkms)
	}

	mergeProvisioningSections(&merged, defaultConfig, userConfig)

	return merged
}

// mergeImmutabilityConfig merges immutability configurations including secure boot settings
func mergeImmutabilityConfig(defaultImmutability, userImmutability ImmutabilityConfig) ImmutabilityConfig {
	merged := defaultImmutability // Start with default

	// User provided immutability config, so merge all fields
	merged.Enabled = userImmutability.Enabled

	// Merge secure boot configuration - user values override defaults
	if userImmutability.SecureBootDBKey != "" {
		merged.SecureBootDBKey = userImmutability.SecureBootDBKey
	}

	if userImmutability.SecureBootDBCrt != "" {
		merged.SecureBootDBCrt = userImmutability.SecureBootDBCrt
	}

	if userImmutability.SecureBootDBCer != "" {
		merged.SecureBootDBCer = userImmutability.SecureBootDBCer
	}

	return merged
}

// mergeDkmsConfig merges dkms configurations including secure boot settings
func mergeDkmsConfig(defaultDkms, userDkms Dkms) Dkms {
	merged := defaultDkms // Start with default

	// User provided dkms config, so merge all fields
	merged.Enabled = userDkms.Enabled

	// Modules is a full replace, not an append - mirrors mergeKernelConfig's
	// handling of Kernel.Packages.
	if len(userDkms.Modules) > 0 {
		merged.Modules = userDkms.Modules
	}

	if !userDkms.SecureBoot.wasProvided {
		merged.SecureBoot = defaultDkms.SecureBoot
	} else {
		merged.SecureBoot = mergeDkmsSecureBoot(defaultDkms.SecureBoot, userDkms.SecureBoot)
	}

	return merged
}

// mergeDkmsSecureBoot merges dkms secure boot signing configurations
func mergeDkmsSecureBoot(defaultSecureBoot, userSecureBoot DkmsSecureBoot) DkmsSecureBoot {
	merged := defaultSecureBoot // Start with default

	// User provided secure boot config, so merge all fields
	merged.Enabled = userSecureBoot.Enabled

	if userSecureBoot.SigningKeyPath != "" {
		merged.SigningKeyPath = userSecureBoot.SigningKeyPath
	}
	if userSecureBoot.SigningCertPath != "" {
		merged.SigningCertPath = userSecureBoot.SigningCertPath
	}

	merged.RetainSigningIdentity = userSecureBoot.RetainSigningIdentity

	if userSecureBoot.TargetKeyPath != "" {
		merged.TargetKeyPath = userSecureBoot.TargetKeyPath
	}
	if userSecureBoot.TargetCertPath != "" {
		merged.TargetCertPath = userSecureBoot.TargetCertPath
	}

	return merged
}

// mergeNetworkConfig merges network configurations
func mergeNetworkConfig(defaultNetwork, userNetwork NetworkConfig) NetworkConfig {
	merged := defaultNetwork

	if userNetwork.Backend != "" {
		merged.Backend = userNetwork.Backend
	}

	if len(userNetwork.Interfaces) > 0 {
		merged.Interfaces = userNetwork.Interfaces
	}

	return merged
}

func mergeAdditionalFiles(defaultFiles, userFiles []AdditionalFileInfo) []AdditionalFileInfo {
	// A user entry replaces the default entries with the same final path. A local file
	// takes the place of the first default entry of its path (a map would shuffle the
	// order, and a build must apply the files in the same order every time); a local
	// file of a new path follows the defaults. The downloads of the user layer stay one
	// run in the order the layer lists them, because an archive can be unpacked over
	// another and the later one must win: the run takes the place of the first default
	// entry that a user download replaces, or follows the defaults.
	defaults, user := layerAdditionalFiles(defaultFiles), layerAdditionalFiles(userFiles)
	var downloads []AdditionalFileInfo
	localAt := map[string]AdditionalFileInfo{}
	downloadAt := map[string]bool{}
	for _, f := range user {
		if f.Download != nil {
			downloads = append(downloads, f)
			downloadAt[f.Final] = true
		} else {
			localAt[f.Final] = f
		}
	}
	overridden := func(final string) bool {
		_, local := localAt[final]
		return local || downloadAt[final]
	}
	merged := make([]AdditionalFileInfo, 0, len(defaults)+len(user))
	runAt := -1
	placed := map[string]bool{}
	for _, f := range defaults {
		if !overridden(f.Final) {
			merged = append(merged, f)
			continue
		}
		if downloadAt[f.Final] && runAt < 0 {
			runAt = len(merged)
		}
		if local, ok := localAt[f.Final]; ok && !placed[f.Final] {
			placed[f.Final] = true
			merged = append(merged, local)
		}
	}
	for _, f := range user {
		if f.Download == nil && !placed[f.Final] {
			merged = append(merged, f)
		}
	}
	if runAt < 0 {
		runAt = len(merged)
	}
	return append(merged[:runAt], append(downloads, merged[runAt:]...)...)
}

// layerAdditionalFiles drops, inside one layer, a local entry that a later local entry
// of the same final path replaces; the later one takes its place. Downloads are all
// kept, in order.
func layerAdditionalFiles(files []AdditionalFileInfo) []AdditionalFileInfo {
	out := make([]AdditionalFileInfo, 0, len(files))
	at := map[string]int{}
	for _, f := range files {
		if f.Download == nil {
			if i, ok := at[f.Final]; ok {
				out[i] = f
				continue
			}
			at[f.Final] = len(out)
		}
		out = append(out, f)
	}
	return out
}

func mergeConfigurations(defaultConfigs, userConfigs []ConfigurationInfo) []ConfigurationInfo {
	// Start with all default configurations
	merged := make([]ConfigurationInfo, len(defaultConfigs))
	copy(merged, defaultConfigs)

	// Add all user configurations
	// User configurations are appended to preserve intentional duplicates
	merged = append(merged, userConfigs...)

	return merged
}

// mergeUsers merges user configurations
func mergeUsers(defaultUsers, userUsers []UserConfig) []UserConfig {
	merged := make([]UserConfig, 0, len(defaultUsers)+len(userUsers))
	userMap := make(map[string]UserConfig)

	// Create a map of user configurations by name for easy lookup
	for _, user := range userUsers {
		userMap[user.Name] = user
	}

	// Add default users, but override with user values if same name exists
	for _, defaultUser := range defaultUsers {
		if userUser, exists := userMap[defaultUser.Name]; exists {
			// User exists in both default and user config - merge them
			merged = append(merged, mergeUserConfig(defaultUser, userUser))
			delete(userMap, defaultUser.Name) // Remove from map to avoid duplicate addition
		} else {
			// User only exists in default config
			merged = append(merged, defaultUser)
		}
	}

	// Add remaining user-only configurations
	for _, userUser := range userMap {
		merged = append(merged, userUser)
	}

	return merged
}

// mergeUserConfig merges individual user configurations
func mergeUserConfig(defaultUser, userUser UserConfig) UserConfig {
	merged := defaultUser // Start with default

	// Override basic fields
	if userUser.Name != "" {
		merged.Name = userUser.Name
	}

	// Password and hash algorithm merging logic
	if userUser.Password != "" {
		merged.Password = userUser.Password

		// If user provides hash_algo, use it
		if userUser.HashAlgo != "" {
			merged.HashAlgo = userUser.HashAlgo
		}

		// Special case: if user provides a complete pre-hashed password, clear
		// hash_algo. A truncated "$..." value is plaintext and keeps it.
		if IsCryptHash(userUser.Password) {
			merged.HashAlgo = ""
		}
	} else if userUser.HashAlgo != "" {
		// User only changed algorithm for default password
		merged.HashAlgo = userUser.HashAlgo
	}

	// Other field merging
	if userUser.PasswordMaxAge != nil {
		merged.PasswordMaxAge = userUser.PasswordMaxAge
	}
	if userUser.StartupScript != "" {
		merged.StartupScript = userUser.StartupScript
	}
	if userUser.Home != "" {
		merged.Home = userUser.Home
	}
	if userUser.Shell != "" {
		merged.Shell = userUser.Shell
	}

	// Merge groups
	if len(userUser.Groups) > 0 {
		merged.Groups = mergeStringSlices(defaultUser.Groups, userUser.Groups)
	}
	if len(userUser.SSHAuthorizedKeys) > 0 {
		merged.SSHAuthorizedKeys = mergeStringSlices(defaultUser.SSHAuthorizedKeys, userUser.SSHAuthorizedKeys)
	}
	if len(userUser.SSHAuthorizedKeysFiles) > 0 {
		merged.SSHAuthorizedKeysFiles = mergeStringSlices(defaultUser.SSHAuthorizedKeysFiles,
			userUser.SSHAuthorizedKeysFiles)
	}

	// Override sudo setting only if other non-credential fields are present. Credential
	// deltas (password + SSH keys) should never modify privilege grants; they inherit
	// sudo from the parent template. Only explicit user-config changes beyond
	// login credentials should affect sudo.
	hasNonCredentialChanges := (userUser.Home != "" || userUser.Shell != "" ||
		userUser.StartupScript != "" || len(userUser.Groups) > 0)
	if hasNonCredentialChanges {
		merged.Sudo = userUser.Sudo
	}

	return merged
}

// mergeStringSlices combines two string slices, removing duplicates
func mergeStringSlices(defaultSlice, userSlice []string) []string {
	itemSet := make(map[string]bool)
	var merged []string

	// Add default items first
	for _, item := range defaultSlice {
		if !itemSet[item] {
			itemSet[item] = true
			merged = append(merged, item)
		}
	}

	// Add user items, avoiding duplicates
	for _, item := range userSlice {
		if !itemSet[item] {
			itemSet[item] = true
			merged = append(merged, item)
		}
	}

	return merged
}

// mergeBootloader merges bootloader configurations
func mergeBootloader(defaultBootloader, userBootloader Bootloader) Bootloader {
	merged := defaultBootloader

	if userBootloader.BootType != "" {
		merged.BootType = userBootloader.BootType
	}
	if userBootloader.Provider != "" {
		merged.Provider = userBootloader.Provider
	}
	if userBootloader.BootEntryPolicy != "" {
		merged.BootEntryPolicy = userBootloader.BootEntryPolicy
	}
	if userBootloader.TimeoutSec != nil {
		timeout := *userBootloader.TimeoutSec
		merged.TimeoutSec = &timeout
	}

	return merged
}

// mergePackages combines default and user packages, removing duplicates. Where
// both list the same package, one entry survives rather than both, since the
// resolvers keep only one of two entries for a name and which one depends on
// list order: a user entry pinning a version (name_version) replaces the
// default's entry in place, and a bare user entry adds nothing over the
// default's own. Of several user pins for one package the default lists, the
// first wins. Glob entries are only deduplicated by exact string.
func mergePackages(defaultPackages, userPackages []string) []string {
	userPins := make(map[string]string)
	for _, pkg := range userPackages {
		if name, ok := packageEntryName(pkg); ok && name != pkg {
			if _, seen := userPins[name]; !seen {
				userPins[name] = pkg
			}
		}
	}
	defaultNames := make(map[string]bool)

	packageSet := make(map[string]bool)
	var mergedPackages []string
	add := func(pkg string) {
		if !packageSet[pkg] {
			packageSet[pkg] = true
			mergedPackages = append(mergedPackages, pkg)
		}
	}

	for _, pkg := range defaultPackages {
		if name, ok := packageEntryName(pkg); ok {
			defaultNames[name] = true
			if pin, overridden := userPins[name]; overridden {
				add(pin)
				continue
			}
		}
		add(pkg)
	}

	// A user entry for a package the defaults list adds nothing: the loop
	// above already emitted that package's one entry, the user's first pin
	// if it has one, or the default's own. So a second user pin of the same
	// package (curl_8.5 and curl_8.6 over a default curl) is dropped rather
	// than left to compete with the first.
	for _, pkg := range userPackages {
		if name, ok := packageEntryName(pkg); ok && defaultNames[name] {
			continue
		}
		add(pkg)
	}

	return mergedPackages
}

// packageEntryName returns the package name of a systemConfig.packages entry,
// dropping a "_version" suffix (an underscore followed by a digit, so a name
// that itself contains an underscore is kept whole). ok is false for a glob
// entry, whose name part matches many packages rather than naming one.
func packageEntryName(entry string) (name string, ok bool) {
	name = entry
	if i := strings.Index(entry, "_"); i > 0 && i < len(entry)-1 && entry[i+1] >= '0' && entry[i+1] <= '9' {
		name = entry[:i]
	}
	return name, !strings.ContainsAny(name, "*?[")
}

// mergeKernelConfig merges kernel configurations
// Note: User KernelConfig only has Version and Cmdline, but merged config
// can include additional fields (name, uki) from defaults
func mergeKernelConfig(defaultKernel, userKernel KernelConfig) KernelConfig {
	merged := defaultKernel // Start with default (may include name, uki)

	// Override with user values where provided
	if userKernel.Version != "" {
		merged.Version = userKernel.Version
	}
	if userKernel.Cmdline != "" {
		merged.Cmdline = userKernel.Cmdline
	}

	if len(userKernel.Packages) > 0 {
		merged.Packages = userKernel.Packages
	}

	// Add the EnableExtraModules field merge logic
	if userKernel.EnableExtraModules != "" {
		merged.EnableExtraModules = userKernel.EnableExtraModules
	}

	// Note: name and uki fields come from defaults and are preserved

	return merged
}

func mergePackageRepositories(defaultRepos, userRepos []PackageRepository) []PackageRepository {
	if len(userRepos) == 0 {
		return defaultRepos
	}
	if len(defaultRepos) == 0 {
		return userRepos
	}

	// Start with a copy of default repos
	merged := make([]PackageRepository, len(defaultRepos))
	copy(merged, defaultRepos)

	// The merge key is the (codename, url, path) tuple, not codename alone. This
	// lets an extend template add multiple repositories that share a codename but
	// differ in location — remote repos with different URLs, or local/path-based
	// repos (which leave url empty and set path) with different paths. A user repo
	// overrides a default only when codename, url and path all match (updating the
	// other fields); otherwise it is appended.
	for _, userRepo := range userRepos {
		found := false
		for i, defRepo := range merged {
			if defRepo.Codename == userRepo.Codename &&
				defRepo.URL == userRepo.URL &&
				defRepo.Path == userRepo.Path {
				// A local repository (no url, no path) is built from "packages" and
				// "downloads": overriding one of them must not drop the other.
				if len(userRepo.Packages) == 0 {
					userRepo.Packages = defRepo.Packages
				}
				if len(userRepo.Downloads) == 0 {
					userRepo.Downloads = defRepo.Downloads
				}
				merged[i] = userRepo
				found = true
				break
			}
		}
		if !found {
			merged = append(merged, userRepo)
		}
	}

	return merged
}

// Helper functions to check if structures are empty

func isEmptyDiskConfig(disk DiskConfig) bool {
	return disk.Name == "" &&
		disk.Path == "" &&
		disk.SelectionPolicy.Strategy == "" &&
		disk.SelectionPolicy.ExcludeRemovable == nil &&
		!disk.ExtendLastPartitionToFillDisk &&
		disk.Size == "" &&
		disk.MaxSize == "" &&
		disk.PartitionTableType == "" &&
		len(disk.Artifacts) == 0 &&
		len(disk.Partitions) == 0
}

func isEmptySystemConfig(config SystemConfig) bool {
	return config.Name == "" &&
		config.Description == "" &&
		config.HostName == "" &&
		config.Initramfs.Template == "" &&
		!config.Immutability.wasProvided &&
		isEmptyBootloader(config.Bootloader) &&
		len(config.Users) == 0 &&
		len(config.Packages) == 0 &&
		len(config.AdditionalFiles) == 0 &&
		len(config.Configurations) == 0 &&
		isEmptyKernelConfig(config.Kernel) &&
		!config.Dkms.wasProvided &&
		!hasProvisioningSections(config)
}

func isEmptyBootloader(bootloader Bootloader) bool {
	return bootloader.BootType == "" && bootloader.Provider == "" && bootloader.BootEntryPolicy == "" &&
		bootloader.TimeoutSec == nil
}

func isEmptyNetworkConfig(network NetworkConfig) bool {
	return network.Backend == "" && len(network.Interfaces) == 0
}

func isEmptyKernelConfig(kernel KernelConfig) bool {
	return kernel.Version == "" &&
		kernel.Cmdline == "" &&
		len(kernel.Packages) == 0 &&
		!kernel.UKI &&
		kernel.EnableExtraModules == ""
}

// validateAndFixImmutabilityConfig checks if immutability is enabled but hash partition is missing
// If so, it automatically disables immutability with a warning
func validateAndFixImmutabilityConfig(template *ImageTemplate) {
	// Only validate if immutability is enabled
	if !template.IsImmutabilityEnabled() {
		return
	}

	// Check if hash partition exists (required for dm-verity)
	hasHashPartition := false
	for _, partition := range template.Disk.Partitions {
		// Look for partitions that could be used as hash partition
		// Common IDs: "roothashmap", "hash", or partitions with mountPoint "none"
		if partition.ID == "roothashmap" || partition.ID == "hash" ||
			(partition.MountPoint == "none" && partition.Type == "linux") {
			hasHashPartition = true
			break
		}
	}

	// If no hash partition found, disable immutability with warning
	if !hasHashPartition {
		log.Warnf("Immutability is enabled but no hash partition found for dm-verity.")
		log.Warnf("Automatically disabling immutability to prevent build failure.")
		log.Warnf("To enable immutability, add a hash partition with ID 'roothashmap' or 'hash' and mountPoint 'none'.")

		// Disable immutability
		template.SystemConfig.Immutability.Enabled = false
		log.Infof("Immutability has been disabled due to missing hash partition.")
	}
}

func resolveExtendsChain(templatePath string) ([]*ImageTemplate, error) {
	templates, _, err := resolveExtendsChainWithPaths(templatePath)
	return templates, err
}

// ResolveAndMergeExtendsChain resolves the full extends chain for the template at
// templatePath and folds it into a single merged template in root-to-leaf order
// (leaf values win), without applying OS defaults. Each template in the chain is
// validated as it is loaded, and errors identify the file in the chain that
// failed. The returned paths are the resolved chain files in root-to-leaf order,
// for logging the effective inheritance.
//
// If leaf is non-nil it is used as the already-parsed leaf template, avoiding a
// redundant re-read of templatePath; pass nil to have the resolver load it.
func ResolveAndMergeExtendsChain(templatePath string, leaf *ImageTemplate) (*ImageTemplate, []string, error) {
	chain, chainPaths, err := resolveExtendsChainFromLeaf(templatePath, leaf)
	if err != nil {
		return nil, nil, err
	}

	merged, err := foldChain(chain[0], chain[1:])
	if err != nil {
		return nil, nil, err
	}

	// Re-validate the folded result: each layer defers its own disk.maxSize
	// rejection when extends is set (it may be inheriting baseline.mode: overlay
	// from a parent), so a create-mode chain is only rejected here, once the
	// final mode is known. LoadAndMergeTemplate re-validates its own merge result
	// the same way; this is the equivalent check for callers (`validate`,
	// `resolve`) that fold the chain without applying OS defaults.
	if err := merged.validateMergedBaseline(); err != nil {
		return nil, nil, fmt.Errorf("merged template is invalid: %w", err)
	}

	// bootloader.timeoutSec and bootloader.provider can come from different
	// layers, so a systemd-boot/timeoutSec pairing is only visible after the fold.
	if err := validateBootloaderTimeout(merged.SystemConfig.Bootloader); err != nil {
		return nil, nil, fmt.Errorf("merged template is invalid: %w", err)
	}

	return merged, chainPaths, nil
}

// resolveExtendsChainWithPaths behaves like resolveExtendsChain but additionally
// returns the absolute file path of each template in root-to-leaf order, which
// callers use for logging the resolved chain.
func resolveExtendsChainWithPaths(templatePath string) ([]*ImageTemplate, []string, error) {
	return resolveExtendsChainFromLeaf(templatePath, nil)
}

// resolveExtendsChainFromLeaf walks the extends references from leaf to root. When
// preloadedLeaf is non-nil it is reused for the first (leaf) iteration instead of
// re-reading templatePath from disk, so callers that already parsed the leaf do
// not pay for a second YAML parse.
func resolveExtendsChainFromLeaf(templatePath string, preloadedLeaf *ImageTemplate) ([]*ImageTemplate, []string, error) {
	startPath, err := filepath.Abs(filepath.Clean(templatePath))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to resolve template path: %w", err)
	}

	leafToRoot := make([]*ImageTemplate, 0)
	displayPaths := make([]string, 0)
	// visited maps a canonicalized (symlink-resolved) path to its position in the
	// chain. Canonicalizing guards against directory symlinks aliasing two distinct
	// textual paths to the same file, which would otherwise evade cycle detection.
	visited := make(map[string]int)
	currentPath := startPath

	var leafTarget TargetInfo

	for {
		var tmpl *ImageTemplate
		if len(leafToRoot) == 0 && preloadedLeaf != nil {
			tmpl = preloadedLeaf
		} else {
			loaded, err := LoadTemplate(currentPath, false)
			if err != nil {
				return nil, nil, fmt.Errorf("template %s failed validation in extends chain: %w", currentPath, err)
			}
			tmpl = loaded
		}

		if len(leafToRoot) == 0 {
			leafTarget = tmpl.Target
		} else if !targetsMatch(leafTarget, tmpl.Target) {
			level := len(leafToRoot)
			return nil, nil, fmt.Errorf(
				"extends target mismatch at level %d: child targets %s but parent targets %s",
				level,
				formatTarget(leafTarget),
				formatTarget(tmpl.Target),
			)
		}

		visited[canonicalPath(currentPath)] = len(displayPaths)
		leafToRoot = append(leafToRoot, tmpl)
		displayPaths = append(displayPaths, currentPath)

		if strings.TrimSpace(tmpl.Extends) == "" {
			break
		}

		parentPath, err := resolveExtendsParentPath(currentPath, tmpl.Extends)
		if err != nil {
			return nil, nil, err
		}

		if _, err := os.Stat(parentPath); err != nil {
			if os.IsNotExist(err) {
				return nil, nil, fmt.Errorf("extends path not found: %s", parentPath)
			}
			return nil, nil, fmt.Errorf("failed to access extends path %s: %w", parentPath, err)
		}

		if _, err := security.CheckSymlink(parentPath, security.RejectSymlinks); err != nil {
			return nil, nil, fmt.Errorf("invalid extends path: %w", err)
		}

		// The lexical guard in resolveExtendsParentPath cannot see through directory
		// symlinks inside the child directory. Re-check containment against the fully
		// symlink-resolved paths so a symlink like child/link -> /outside cannot escape.
		if err := verifyResolvedContainment(currentPath, parentPath); err != nil {
			return nil, nil, err
		}

		if cycleStart, exists := visited[canonicalPath(parentPath)]; exists {
			cyclePaths := append([]string{}, displayPaths[cycleStart:]...)
			cyclePaths = append(cyclePaths, parentPath)
			return nil, nil, fmt.Errorf("circular extends detected: %s", formatCyclePath(cyclePaths))
		}

		currentPath = parentPath
	}

	depth := len(leafToRoot) - 1
	if depth > 4 {
		log.Warnf("extends chain depth %d exceeds recommended maximum of 4", depth)
	}

	rootToLeaf := make([]*ImageTemplate, len(leafToRoot))
	rootToLeafPaths := make([]string, len(displayPaths))
	for i := range leafToRoot {
		rootToLeaf[len(leafToRoot)-1-i] = leafToRoot[i]
		rootToLeafPaths[len(displayPaths)-1-i] = displayPaths[i]
	}

	return rootToLeaf, rootToLeafPaths, nil
}

func resolveExtendsParentPath(childTemplatePath, extendsRef string) (string, error) {
	childPath, err := filepath.Abs(filepath.Clean(childTemplatePath))
	if err != nil {
		return "", fmt.Errorf("failed to resolve child template path: %w", err)
	}

	childDir := filepath.Dir(childPath)

	var parentCandidate string
	if filepath.IsAbs(extendsRef) {
		parentCandidate = filepath.Clean(extendsRef)
	} else {
		parentCandidate = filepath.Clean(filepath.Join(childDir, extendsRef))
	}

	parentPath, err := filepath.Abs(parentCandidate)
	if err != nil {
		return "", fmt.Errorf("failed to resolve extends path %q: %w", extendsRef, err)
	}

	rel, err := filepath.Rel(childDir, parentPath)
	if err != nil {
		return "", fmt.Errorf("failed to evaluate extends path %q: %w", extendsRef, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("extends path escapes child template's directory: %s", parentPath)
	}

	return parentPath, nil
}

// verifyResolvedContainment ensures that, after resolving all symlinks, the parent
// template still lives within the child template's directory. This defends against
// directory symlinks inside the child directory that the lexical check in
// resolveExtendsParentPath cannot detect. Both paths must already exist.
func verifyResolvedContainment(childTemplatePath, parentPath string) error {
	resolvedChildDir, err := filepath.EvalSymlinks(filepath.Dir(childTemplatePath))
	if err != nil {
		return fmt.Errorf("failed to resolve child template directory: %w", err)
	}

	resolvedParent, err := filepath.EvalSymlinks(parentPath)
	if err != nil {
		return fmt.Errorf("failed to resolve extends path %s: %w", parentPath, err)
	}

	rel, err := filepath.Rel(resolvedChildDir, resolvedParent)
	if err != nil {
		return fmt.Errorf("failed to evaluate resolved extends path %s: %w", parentPath, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("extends path escapes child template's directory: %s", parentPath)
	}

	return nil
}

// canonicalPath returns a symlink-resolved absolute path for use as a stable
// cycle-detection key. It falls back to the cleaned absolute path when the file
// cannot be resolved (e.g. it does not exist yet), so callers always receive a
// deterministic key.
func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(filepath.Clean(path)); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func targetsMatch(a, b TargetInfo) bool {
	return a.OS == b.OS &&
		a.Dist == b.Dist &&
		a.Arch == b.Arch &&
		a.ImageType == b.ImageType
}

func formatTarget(target TargetInfo) string {
	return fmt.Sprintf("%s/%s/%s/%s", target.OS, target.Dist, target.Arch, target.ImageType)
}

func formatCyclePath(paths []string) string {
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	return strings.Join(names, " -> ")
}

// LoadAndMergeTemplate loads a user template and merges it with the appropriate default config
func LoadAndMergeTemplate(templatePath string) (*ImageTemplate, error) {

	// Load the leaf (user) template first so malformed input yields a clear error.
	leafTemplate, err := LoadTemplate(templatePath, false)
	if err != nil {
		return nil, fmt.Errorf("failed to load user template: %w", err)
	}

	log.Infof("Loaded user template: %s (type: %s)", leafTemplate.Image.Name, leafTemplate.Target.ImageType)

	// Build the layer chain (root -> ... -> leaf). Without an extends field this
	// is a single-element chain, preserving the existing two-layer merge behavior.
	chain := []*ImageTemplate{leafTemplate}
	if strings.TrimSpace(leafTemplate.Extends) != "" {
		resolved, chainPaths, err := resolveExtendsChainFromLeaf(templatePath, leafTemplate)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve extends chain: %w", err)
		}
		chain = resolved

		names := make([]string, len(chainPaths))
		for i, p := range chainPaths {
			names[i] = filepath.Base(p)
		}
		log.Infof("Extends chain: %s", strings.Join(names, " -> "))
	}

	// Fold the user's own extends chain first (leaf over its parents), with NO OS
	// default layered in. This is the effective user template and is also what
	// lets overlay mode be detected robustly even when baseline.mode lives in a
	// parent layer rather than the leaf.
	userMerged, err := foldChain(chain[0], chain[1:])
	if err != nil {
		return nil, err
	}

	// Overlay mode layers packages onto an already-complete baseline image, so the
	// create-mode OS default configuration does NOT apply: disk geometry,
	// partition table, bootloader, kernel, and the base OS package set all come
	// from the baseline image (the overlay pipeline reads them from the detected
	// baseline, never from the merged template). Applying the default here would
	// bleed build-from-scratch values into the overlay — most visibly the default
	// disk.size, which against a larger baseline turns into a spurious "shrink not
	// supported" resize failure. Return the user template as-is; the baseline
	// governs.
	if userMerged.IsOverlayMode() {
		log.Infof("Overlay mode: skipping OS default configuration (the baseline image governs disk, bootloader, kernel, and base packages)")
		userMerged.Extends = ""
		// Re-validate the merged overlay: each layer is validated in isolation before
		// merging, but an unsupported systemConfig section (e.g. hostname) declared by
		// a create-mode PARENT can fold into an overlay leaf without either layer
		// failing. Re-running the overlay validation on the merged result rejects that
		// rather than silently ignoring the section at build time.
		if err := userMerged.validateMergedBaseline(); err != nil {
			return nil, fmt.Errorf("merged overlay template is invalid: %w", err)
		}
		if err := userMerged.validateUsers(); err != nil {
			return nil, fmt.Errorf("merged overlay template is invalid: %w", err)
		}
		if err := userMerged.lowerSSHKeyFiles(); err != nil {
			return nil, fmt.Errorf("merged overlay template is invalid: %w", err)
		}
		return userMerged, nil
	}

	// Create mode: the leaf template's target determines which default applies.
	loader := NewDefaultConfigLoader(leafTemplate.Target.OS, leafTemplate.Target.Dist, leafTemplate.Target.Arch)

	// Load the appropriate default configuration
	defaultTemplate, err := loader.LoadDefaultConfig(leafTemplate.Target.ImageType)
	if err != nil {
		log.Debugf("Default template: %+v", defaultTemplate)
		log.Warnf("Could not load default configuration for %s/%s/%s (%s); proceeding without defaults",
			leafTemplate.Target.OS, leafTemplate.Target.Dist, leafTemplate.Target.Arch, leafTemplate.Target.ImageType)
		log.Info("Proceeding without default configuration")
		userMerged.Extends = ""
		if err := userMerged.validateMergedBaseline(); err != nil {
			return nil, fmt.Errorf("merged template is invalid: %w", err)
		}
		if err := userMerged.CheckPostBootloaderSupport(); err != nil {
			return nil, fmt.Errorf("merged template is invalid: %w", err)
		}
		if err := userMerged.finalizeProvisioning(); err != nil {
			return nil, fmt.Errorf("merged template is invalid: %w", err)
		}
		return userMerged, nil
	}

	// Iterative fold: start from the default configuration as the base, then
	// merge each layer from root to leaf so more specific layers win.
	mergedTemplate, err := foldChain(defaultTemplate, chain)
	if err != nil {
		return nil, err
	}

	// Re-validate the merged result: each layer is validated in isolation before
	// merging, and a create-mode layer with `extends` set defers its own
	// disk.maxSize check (it may be inheriting baseline.mode: overlay from a
	// parent). foldChain always clears Extends, so this is the authoritative,
	// final-mode check for a genuine create-mode build.
	if err := mergedTemplate.validateMergedBaseline(); err != nil {
		return nil, fmt.Errorf("merged template is invalid: %w", err)
	}
	// Overlay builds returned above: they run every command in order and install no
	// bootloader, so this applies to create mode only.
	if err := mergedTemplate.CheckPostBootloaderSupport(); err != nil {
		return nil, fmt.Errorf("merged template is invalid: %w", err)
	}
	if err := mergedTemplate.finalizeProvisioning(); err != nil {
		return nil, fmt.Errorf("merged template is invalid: %w", err)
	}

	log.Infof("Successfully created merged configuration with system config: %s and disk config: %s",
		mergedTemplate.SystemConfig.Name, mergedTemplate.Disk.Name)

	return mergedTemplate, nil
}

// foldChain merges each layer over an accumulating base. The base acts as the
// lowest-precedence configuration and each successive layer takes precedence,
// so the final leaf template overrides everything before it.
func foldChain(base *ImageTemplate, layers []*ImageTemplate) (*ImageTemplate, error) {
	merged := base
	for _, layer := range layers {
		next, err := MergeConfigurations(layer, merged)
		if err != nil {
			return nil, fmt.Errorf("failed to merge configurations: %w", err)
		}
		merged = next
	}
	return merged, nil
}
