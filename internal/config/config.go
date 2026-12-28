package config

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/slice"
	"gopkg.in/yaml.v3"
)

type ImageInfo struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type TargetInfo struct {
	OS        string `yaml:"os"`
	Dist      string `yaml:"dist"`
	Arch      string `yaml:"arch"`
	ImageType string `yaml:"imageType"`
}

type ArtifactInfo struct {
	Type        string `yaml:"type"`
	Compression string `yaml:"compression"`
	// ClusterCompression is qcow2-only. It controls qemu-img's own cluster
	// compression inside the qcow2 file, which is separate from Compression
	// (gzip/xz/zstd of the finished file). Unset or true keeps the historical
	// compressed qcow2; false writes a plain qcow2 for readers that cannot
	// decompress clusters.
	ClusterCompression *bool `yaml:"clusterCompression,omitempty"`
}

// UseClusterCompression reports whether a qcow2 artifact is written with
// compressed clusters. It is true unless the template sets it to false.
func (a ArtifactInfo) UseClusterCompression() bool {
	return a.ClusterCompression == nil || *a.ClusterCompression
}

type DiskSelectionPolicy struct {
	Strategy string `yaml:"strategy,omitempty"`
	// ExcludeRemovable is intentionally conservative for unattended installs and
	// excludes disks that appear externally attached, not only devices with RM=1.
	ExcludeRemovable *bool `yaml:"excludeRemovable,omitempty"`
	// RequireEmpty restricts unattended disk selection to empty disks when true.
	// If false, disks with existing partitions are eligible and may be overwritten.
	RequireEmpty *bool `yaml:"requireEmpty,omitempty"`
}

type DiskConfig struct {
	Name            string              `yaml:"name"`
	Path            string              `yaml:"path"` // Path to the disk device (e.g., /dev/sda), used by live installer
	SelectionPolicy DiskSelectionPolicy `yaml:"selectionPolicy,omitempty"`
	Artifacts       []ArtifactInfo      `yaml:"artifacts"`
	// Size is an exact disk size in create mode. In overlay mode the resize
	// unconditionally expands the baseline to this size first (grow-only; never
	// shrinks), before any package-driven growth is considered.
	Size string `yaml:"size"`
	// MaxSize is an overlay-mode-only ceiling: once the baseline has been expanded
	// to Size, the resize may grow further to fit the packages being installed,
	// but never past MaxSize. Package-driven growth beyond Size requires MaxSize
	// to be set; unset, growth does not extend beyond Size. When set, it must
	// always be greater than Size, and requires Size to also be set.
	MaxSize            string          `yaml:"maxSize,omitempty"`
	PartitionTableType string          `yaml:"partitionTableType"`
	Partitions         []PartitionInfo `yaml:"partitions"`
	// ExtendLastPartitionToFillDisk forces the final partition's end to "0"
	// (consume all remaining disk space) when enabled.
	ExtendLastPartitionToFillDisk bool `yaml:"extendLastPartitionToFillDisk,omitempty"`
}

type PackageRepository struct {
	ID                 string   `yaml:"id,omitempty"`                 // Auto-assigned
	Codename           string   `yaml:"codename"`                     // Repository identifier/codename
	URL                string   `yaml:"url,omitempty"`                // Repository base URL
	Path               string   `yaml:"path,omitempty"`               // Local directory path for file-based repositories
	Packages           []string `yaml:"packages,omitempty"`           // Files to copy/download into Path for local repositories (HTTPS URLs or local file paths)
	InsecureSkipVerify bool     `yaml:"insecureSkipVerify,omitempty"` // Skip TLS certificate verification for packages URL downloads (insecure, use with caution)
	// Downloads are developmental package files that are in no apt repository: each is
	// fetched over https, checked against its pinned sha256 and added to this entry's
	// local repository. Unlike "packages" entries they can carry a token and headers.
	Downloads     []PackageDownload `yaml:"downloads,omitempty"`
	PKey          string            `yaml:"pkey"`                    // Public GPG key URL for verification
	PKeys         []string          `yaml:"pkeys,omitempty"`         // Multiple public GPG key URLs for verification
	Component     string            `yaml:"component,omitempty"`     // Repository component (e.g., "main", "restricted")
	Priority      int               `yaml:"priority,omitempty"`      // Repository priority (higher numbers = higher priority)
	AllowPackages []string          `yaml:"allowPackages,omitempty"` // Optional: specific packages to include from this repo (pinning)

	// The OEP Installer integration sets these for the repositories it
	// imports: ICT writes the repository's sources list, keyring, and
	// preferences at these in-image paths, with this content, instead of its
	// own generated files, so openedge-cli rewriting them on first boot
	// changes nothing.
	ListFile        string   `yaml:"-"` // in-image sources list path
	SourceLines     []string `yaml:"-"` // sources list lines, written as given
	KeyFile         string   `yaml:"-"` // in-image dearmored keyring path
	PreferencesFile string   `yaml:"-"` // in-image apt preferences path
	Preferences     string   `yaml:"-"` // apt preferences content, written as given
}

// hasOwnFiles reports whether the repository's apt files are written at
// paths it names rather than ICT's generated locations.
func (r PackageRepository) hasOwnFiles() bool {
	return r.ListFile != ""
}

// ProviderRepoConfig represents the repository configuration for a provider
type ProviderRepoConfig struct {
	Name         string   `yaml:"name"`
	Type         string   `yaml:"type"` // Repository type: "rpm" or "deb"
	BaseURL      string   `yaml:"baseURL"`
	PkgPrefix    string   `yaml:"pkgPrefix"`
	ReleaseFile  string   `yaml:"releaseFile"`
	ReleaseSign  string   `yaml:"releaseSign"`
	PbGPGKey     string   `yaml:"pbGPGKey"` // For DEB repositories (eLxr)
	GPGKey       string   `yaml:"gpgKey"`   // For RPM repositories (azl, emt)
	GPGKeys      []string `yaml:"gpgKeys,omitempty"`
	GPGCheck     bool     `yaml:"gpgCheck"`
	RepoGPGCheck bool     `yaml:"repoGPGCheck"`
	Enabled      bool     `yaml:"enabled"`
	Component    string   `yaml:"component"` // Repository component/section identifier
	BuildPath    string   `yaml:"buildPath"`
}

// ProviderRepoConfigs represents multiple repository configurations for a provider
type ProviderRepoConfigs struct {
	Repositories []ProviderRepoConfig `yaml:"repositories"`
}

// Baseline-mode constants.
const (
	BaselineModeCreate  = "create"
	BaselineModeOverlay = "overlay"

	// Baseline image formats accepted for overlay mode. Non-RAW formats are
	// converted to RAW (via qemu-img) before the baseline is loop-attached.
	BaselineFormatRaw   = "raw"
	BaselineFormatQcow2 = "qcow2"
	BaselineFormatVHD   = "vhd"
	BaselineFormatVHDX  = "vhdx"
	// BaselineFormatISO is an installer ISO baseline. It is not converted to RAW:
	// the ISO's layered root filesystem is overlaid in place and an installer ISO
	// is emitted, so it requires target.imageType "iso".
	BaselineFormatISO = "iso"

	// OverlayISOPackageModePool adds the overlay packages to the ISO's package
	// pool, a signed apt repository on the media, and installs them from there when
	// the installer runs. It is the only ISO package mode.
	OverlayISOPackageModePool = "pool"
	// OverlayISODefaultLayerName is the default suffix of the delta layer that an
	// ISO overlay adds to the installer's root filesystem stack.
	OverlayISODefaultLayerName = "ict"

	OverlayPackageOpAdditiveOnly = "additive-only"
	// OverlayPackageOpAdditiveAndUpgrade permits, in addition to adding new
	// packages, upgrading a package already installed in the baseline to a newer
	// version. Downgrades and removals remain blocked. Opting in flips the
	// internal OverlayPolicy.AllowUpgrade gate (see OverlayPolicy.validate).
	OverlayPackageOpAdditiveAndUpgrade = "additive-and-upgrade"

	OverlayConflictPolicyFail          = "fail"
	OverlayConflictPolicyAllowExplicit = "allow-explicit"
)

// Baseline configures whether the image is built from scratch ("create") or
// constructed by overlaying packages onto an existing baseline image ("overlay").
type Baseline struct {
	Mode   string          `yaml:"mode,omitempty"`
	Source *BaselineSource `yaml:"source,omitempty"`
}

// BaselineSource describes the source baseline image for overlay mode.
// v1 supports a local RAW disk image, referenced either by a local filesystem
// path or by an http(s) URL that is downloaded before the overlay runs.
// Exactly one of Path or URL must be set.
type BaselineSource struct {
	Path   string `yaml:"path,omitempty"`
	URL    string `yaml:"url,omitempty"`
	Format string `yaml:"format,omitempty"`

	// SHA256 is the expected SHA-256 (64 hex characters) of the baseline file. It is
	// verified after a download and before a local file is used, and is only
	// supported for the "iso" format, whose images are large vendor downloads that
	// publish checksums. A mismatch fails the build.
	SHA256 string `yaml:"sha256,omitempty"`

	// SBOMPath is an optional local filesystem path to an externally-supplied
	// SPDX SBOM describing the baseline image. When set and readable, the overlay
	// SBOM is generated as the union of this base SBOM and the overlay-contributed
	// packages (a full inventory). When unset the overlay falls back to the SBOM
	// the baseline image carries at /usr/share/sbom, and when neither is available
	// only the overlay delta is written — the build never fails on a missing or
	// malformed base SBOM. It defaults to unset for backward compatibility.
	SBOMPath string `yaml:"sbomPath,omitempty"`
}

// OverlayPolicy controls how overlay-mode preflight classifies and gates
// package operations against the baseline image.
type OverlayPolicy struct {
	PackageOperation string `yaml:"packageOperation,omitempty"`
	ConflictPolicy   string `yaml:"conflictPolicy,omitempty"`
	KernelCmdline    string `yaml:"kernelCmdline,omitempty"`

	// GrubDefault, when set, is written verbatim to GRUB_DEFAULT in
	// /etc/default/grub before the GRUB config is regenerated, pinning the boot
	// menu entry that becomes the default (e.g. an Ubuntu submenu path such as
	// "Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-40-generic"). It is
	// only applied on a GRUB2 baseline. Used to make an overlay-added kernel the
	// default boot target when it is not the entry GRUB would auto-select.
	GrubDefault string `yaml:"grubDefault,omitempty"`

	// AllowPackageRemoval gates whether an overlay build may remove a baseline
	// package that a to-install package conflicts with (e.g. installing dracut,
	// which Conflicts: initramfs-tools). It defaults to false: overlay mode is
	// additive by default and never removes a baseline package unless the template
	// explicitly opts in here. When true, preflight reclassifies such a conflict as
	// a permitted removal and the install step removes the conflicting package
	// before installing. Bootloader and bootable-kernel packages are NEVER removed,
	// regardless of this flag.
	//
	// It is only valid together with packageOperation "additive-and-upgrade":
	// removal is more invasive than an in-place upgrade, so it may not be enabled
	// under the default "additive-only" (validate() rejects that combination).
	AllowPackageRemoval bool `yaml:"allowPackageRemoval,omitempty"`

	// ReplaceKernel, when set, swaps the baseline's bootable kernel for a different
	// one: the named replacement kernel package is installed and the baseline kernel
	// family (image + meta + modules + headers) is removed, so the final image ships
	// only the new kernel. The GRUB config is then regenerated so the boot menu drops
	// the old entry and defaults to the new kernel; the ESP and the bootloader binary
	// are never touched (no grub-install, no Secure Boot re-signing).
	//
	// It self-authorizes its own kernel-family removals through a dedicated preflight
	// path and therefore does NOT require (or imply) allowPackageRemoval — the two
	// knobs are orthogonal: allowPackageRemoval governs conflict-driven removal of
	// NON-kernel baseline packages, which overlay never does to a kernel image.
	//
	// Like allowPackageRemoval it is only valid together with packageOperation
	// "additive-and-upgrade": a full kernel swap is strictly more invasive than an
	// in-place upgrade, so it may not be enabled under the default "additive-only"
	// (validate() rejects that combination).
	ReplaceKernel *ReplaceKernel `yaml:"replaceKernel,omitempty"`

	AllowDowngrade bool `yaml:"allowDowngrade,omitempty"`

	// ISO configures an installer-ISO overlay (baseline.source.format "iso"). It
	// is optional there and rejected for every other baseline format.
	ISO *OverlayISO `yaml:"iso,omitempty"`

	// AllowUpgrade gates whether preflight permits upgrading a baseline package
	// to a newer version. It is intentionally
	// NOT a YAML field (the schema rejects it via additionalProperties:false);
	// it is instead derived from PackageOperation by validate(), which sets it
	// true when packageOperation is "additive-and-upgrade" and leaves it false
	// (the default) for "additive-only". Enabling it lets the deb backend replace
	// an installed package in place (dpkg -i upgrades), and switches the rpm
	// backend to `rpm -U`; downgrades and removals require separate opt-ins.
	AllowUpgrade bool `yaml:"-"`
}

// ReplaceKernel names the replacement kernel for an overlay kernel swap (see
// OverlayPolicy.ReplaceKernel). The baseline kernel packages to remove are
// auto-detected from the baseline inventory (the kernel family minus the
// replacement kernel's own closure), so a caller cannot leave the swap
// half-applied with a stale partial remove list.
type ReplaceKernel struct {
	// Package is the replacement kernel image package to install, resolved from the
	// configured repositories (e.g. "linux-image-6.11.0-1004-oem"). Required.
	Package string `yaml:"package"`

	// AdditionalPackages names further kernel-family packages to install alongside
	// Package (e.g. the matching "linux-headers-*" package). Each entry is appended
	// to the overlay's requested package set exactly like Package, so it flows
	// through the same resolve -> download -> closure -> ToInstall path and is
	// preflighted as an ActionAdd; a stale baseline package sharing its kernel-family
	// prefix (e.g. old headers) is swept by the existing kernel-replacement removal
	// logic without any special-casing, since that logic's keep-set already spans
	// the full resolved closure.
	AdditionalPackages []string `yaml:"additionalPackages,omitempty"`

	// EnableExtraModules lists driver modules (space-separated, e.g. "intel_vpu
	// uas") to force into the replacement kernel's initramfs, mirroring
	// systemConfig.kernel.enableExtraModules but scoped to the replacement kernel
	// swap. Passed to the baseline's initramfs generator (dracut --add-drivers or an
	// initramfs-tools /etc/initramfs-tools/modules entry).
	EnableExtraModules string `yaml:"enableExtraModules,omitempty"`

	// Version is descriptive only (mirrors systemConfig.kernel.version): it is
	// never fed into the resolver or the package manager, only surfaced for
	// reporting (e.g. the compose API summary).
	Version string `yaml:"version,omitempty"`
}

// OverlayISO configures how an installer-ISO overlay is assembled (see
// OverlayPolicy.ISO). Every field is optional.
type OverlayISO struct {
	// PackageMode selects how the overlay's packages reach the installed system.
	// "pool" (the default and only mode) adds the packages and their dependencies
	// to the ISO's package pool and installs them from there at install time.
	PackageMode string `yaml:"packageMode,omitempty"`

	// LayerName is the suffix of the delta layer added on top of the installer's
	// root filesystem stack (default "ict"). The installer derives the stack from
	// the dots in a layer's file name, so the name must not contain a dot.
	LayerName string `yaml:"layerName,omitempty"`

	// Source is the id of the installer source the overlay is built on, as listed
	// in the ISO's install-sources.yaml (for example "ubuntu-desktop" for the full
	// desktop instead of "ubuntu-desktop-minimal"). Empty means the ISO's default
	// source. The output ISO offers only the overlay's source.
	Source string `yaml:"source,omitempty"`

	// InstallMode selects whether the installer on the output ISO asks the user.
	// "interactive" (the default) keeps the installer asking for every setting, as the
	// stock ISO does, even though the overlay adds an autoinstall file for its source,
	// kernel and packages. "unattended" makes the installer apply its defaults to every
	// setting the file does not give, including erasing a disk that it picks itself.
	// An autoinstall file that the baseline ISO carries is left as its author wrote it
	// unless this is set to "interactive" explicitly.
	InstallMode string `yaml:"installMode,omitempty"`
}

// The values of overlayPolicy.iso.installMode.
const (
	OverlayISOInstallModeInteractive = "interactive"
	OverlayISOInstallModeUnattended  = "unattended"
)

// TemplateMetadata is the AI-searchable discovery block most curated templates
// open with ($defs.Metadata in the schema; it is optional, and a number of
// shipped templates declare none). It is descriptive only — nothing in the build
// reads it — but it is carried through load/merge/marshal so a resolved template
// keeps the block its own file declared instead of dropping it on the way out.
//
// It does not inherit: a child that declares none resolves to none. See
// MergeConfigurations and the "metadata does not inherit" note in
// image-templates/COMPOSITION.md.
type TemplateMetadata struct {
	Description string   `yaml:"description,omitempty"`
	UseCases    []string `yaml:"use_cases,omitempty"`
	Keywords    []string `yaml:"keywords,omitempty"`
}

// ImageTemplate represents the YAML image template structure.
//
// Field order here is the emitted YAML's key order, and it deliberately matches
// the order the curated templates in image-templates/ are authored in
// (metadata → image → target → … → systemConfig) so a resolved or generated
// template reads like a hand-written one.
type ImageTemplate struct {
	Metadata            *TemplateMetadata   `yaml:"metadata,omitempty"`
	Extends             string              `yaml:"extends,omitempty"`
	Image               ImageInfo           `yaml:"image"`
	Target              TargetInfo          `yaml:"target"`
	Baseline            *Baseline           `yaml:"baseline,omitempty"`
	OverlayPolicy       *OverlayPolicy      `yaml:"overlayPolicy,omitempty"`
	PackageRepositories []PackageRepository `yaml:"packageRepositories,omitempty"`
	Disk                DiskConfig          `yaml:"disk,omitempty"`
	SystemConfig        SystemConfig        `yaml:"systemConfig"`

	// Explicitly excluded from YAML serialization/deserialization
	PathList            []string                `yaml:"-"`
	BootloaderPkgList   []string                `yaml:"-"`
	EssentialPkgList    []string                `yaml:"-"`
	KernelPkgList       []string                `yaml:"-"`
	FullPkgList         []string                `yaml:"-"`
	FullPkgListBom      []ospackage.PackageInfo `yaml:"-"`
	SBOMPackageMetadata []ospackage.PackageInfo `yaml:"sbomPackageMetadata,omitempty"`
	// ResolvedKernelPackages holds the concrete kernel package names a build
	// resolved from systemConfig.kernel.packages (a glob is narrowed to the single
	// selected kernel). It is serialized so an installer ISO's separate
	// live-installer process installs exactly that kernel instead of re-expanding
	// the glob against apt.
	ResolvedKernelPackages []string `yaml:"resolvedKernelPackages,omitempty"`
	DotFilePath            string   `yaml:"-"`
	DotSystemOnly          bool     `yaml:"-"`
	// InspectEnabled toggles post-build image inspection for overlay builds. It is
	// driven by the CLI --inspect/--no-inspect flags (default on) rather than YAML,
	// so it is excluded from serialization. Consumed by the overlay postprocess
	// inspection stage.
	InspectEnabled       bool `yaml:"-"`
	pureBuildStart       time.Time
	pureBuildDuration    time.Duration
	downloadPkgsStart    time.Time
	downloadPkgsDuration time.Duration
	convertImageStart    time.Time
	convertImageDuration time.Duration
	chrootPkgDlStart     time.Time
	chrootPkgDlDuration  time.Duration
	buildTimelineStart   time.Time
	buildFinishedAt      time.Time
}

// PackageSource identifies why a package was requested in the merged template.
type PackageSource string

const (
	PackageSourceUnknown    PackageSource = "unknown"
	PackageSourceEssential  PackageSource = "essential"
	PackageSourceKernel     PackageSource = "kernel"
	PackageSourceSystem     PackageSource = "system"
	PackageSourceBootloader PackageSource = "bootloader"
)

type Initramfs struct {
	Template string `yaml:"template"` // Template: path to the initramfs configuration template file
}

type Bootloader struct {
	BootType string `yaml:"bootType"` // BootType: type of bootloader (e.g., "efi", "legacy")
	Provider string `yaml:"provider"` // Provider: bootloader provider (e.g., "grub2", "systemd-boot")
	// BootEntryPolicy controls the firmware boot order the live installer
	// writes: "preserve" (default) puts the installed OS first and keeps the
	// existing BootOrder after it; "exclusive" leaves only the installed OS in
	// BootOrder. Boot entries themselves are kept, except earlier entries
	// labelled exactly ICT, which are replaced.
	BootEntryPolicy string `yaml:"bootEntryPolicy,omitempty"`
	// TimeoutSec is how long GRUB shows its menu before booting the default
	// entry, written to GRUB_TIMEOUT in /etc/default/grub. A pointer so that
	// unset (keep the OS default) is distinguishable from 0 (boot at once).
	// GRUB provider only, create-mode builds.
	TimeoutSec *int `yaml:"timeoutSec,omitempty"`
}

// ImmutabilityConfig holds the immutability configuration
type ImmutabilityConfig struct {
	Enabled         bool   `yaml:"enabled"`                   // Enabled: whether immutability is enabled (default: false)
	SecureBootDBKey string `yaml:"secureBootDBKey,omitempty"` // SecureBootDBKey: The private key file used to sign the bootloader for UEFI Secure Boot
	SecureBootDBCrt string `yaml:"secureBootDBCrt,omitempty"` // SecureBootDBCrt: The certificate file in PEM format, which corresponds to the private key for UEFI Secure Boot
	SecureBootDBCer string `yaml:"secureBootDBCer,omitempty"` // SecureBootDBCer: The same certificate file, but provided in DER (binary) format specifically for UEFI firmware
	wasProvided     bool   `yaml:"-"`                         // Internal flag to track if section was provided
}

// DkmsSecureBoot holds Secure Boot signing configuration for DKMS-built kernel modules.
type DkmsSecureBoot struct {
	Enabled               bool   `yaml:"enabled"`                         // Enabled: whether built modules must be signed for UEFI Secure Boot (default: false)
	SigningKeyPath        string `yaml:"signingKeyPath,omitempty"`        // SigningKeyPath: private key used to sign built modules
	SigningCertPath       string `yaml:"signingCertPath,omitempty"`       // SigningCertPath: certificate corresponding to the signing key
	RetainSigningIdentity bool   `yaml:"retainSigningIdentity,omitempty"` // RetainSigningIdentity: copy the signing key/cert into the image for future on-target DKMS rebuilds
	TargetKeyPath         string `yaml:"targetKeyPath,omitempty"`         // TargetKeyPath: in-image path the signing key is copied to when RetainSigningIdentity is true
	TargetCertPath        string `yaml:"targetCertPath,omitempty"`        // TargetCertPath: in-image path the signing certificate is copied to when RetainSigningIdentity is true
	wasProvided           bool   `yaml:"-"`                               // Internal flag to track if section was provided
}

// Dkms holds configuration for building vendor DKMS kernel modules against the
// image's target kernel (never the chroot build host's) during composition.
type Dkms struct {
	Enabled     bool           `yaml:"enabled"`           // Enabled: whether ICT builds/verifies DKMS modules during composition (default: false)
	Modules     []string       `yaml:"modules,omitempty"` // Modules: optional "name/version" assertion list; if empty, all registered modules are verified
	SecureBoot  DkmsSecureBoot `yaml:"secureBoot,omitempty"`
	wasProvided bool           `yaml:"-"` // Internal flag to track if section was provided
}

// UserConfig holds the user configuration
type UserConfig struct {
	Name           string   `yaml:"name"`                     // Name: username for the user account
	Password       string   `yaml:"password,omitempty"`       // Password: plain text password (discouraged for security)
	HashAlgo       string   `yaml:"hash_algo,omitempty"`      // HashAlgo: algorithm to be used to hash the password (e.g., "sha512", "bcrypt")
	PasswordMaxAge *int     `yaml:"passwordMaxAge,omitempty"` // PasswordMaxAge: maximum password age in days (like /etc/login.defs PASS_MAX_DAYS); 0 means no limit, nil inherits
	StartupScript  string   `yaml:"startupScript,omitempty"`  // StartupScript: shell/script to run on login
	Groups         []string `yaml:"groups,omitempty"`         // Groups: additional groups to add user to
	Sudo           bool     `yaml:"sudo,omitempty"`           // Sudo: whether to grant sudo permissions
	Home           string   `yaml:"home,omitempty"`           // Home: custom home directory path
	Shell          string   `yaml:"shell,omitempty"`          // Shell: login shell (e.g., /bin/bash, /bin/zsh)
	// SSHAuthorizedKeys: public key lines written to ~/.ssh/authorized_keys
	SSHAuthorizedKeys []string `yaml:"sshAuthorizedKeys,omitempty"`
	// SSHAuthorizedKeysFiles: host files whose public key lines are read at
	// template load time and appended to SSHAuthorizedKeys
	SSHAuthorizedKeysFiles []string `yaml:"sshAuthorizedKeysFiles,omitempty"`
}

// NetworkRoute represents a static route entry
type NetworkRoute struct {
	To  string `yaml:"to"`  // To: destination (e.g., "default", "10.0.0.0/8")
	Via string `yaml:"via"` // Via: gateway address (e.g., "10.0.0.1")
}

// NetworkInterface represents a single network interface configuration
type NetworkInterface struct {
	Name        string         `yaml:"name"`                  // Name: interface name (e.g., enp1s0, ens3)
	DHCP4       *bool          `yaml:"dhcp4,omitempty"`       // DHCP4: enable DHCPv4
	DHCP6       *bool          `yaml:"dhcp6,omitempty"`       // DHCP6: enable DHCPv6
	Addresses   []string       `yaml:"addresses,omitempty"`   // Addresses: static IPv4/IPv6 addresses (e.g., "192.168.1.10/24")
	Routes      []NetworkRoute `yaml:"routes,omitempty"`      // Routes: static routes (replaces deprecated gateway4/gateway6)
	Nameservers []string       `yaml:"nameservers,omitempty"` // Nameservers: DNS server addresses
}

// NetworkConfig represents the network configuration for the installed OS
type NetworkConfig struct {
	Backend    string             `yaml:"backend,omitempty"`    // Backend: network backend (netplan or systemd-networkd)
	Interfaces []NetworkInterface `yaml:"interfaces,omitempty"` // Interfaces: list of interfaces to configure
}

// FDEConfig holds the full-disk-encryption configuration
type FDEConfig struct {
	Enabled        bool     `yaml:"enabled"`                  // Enabled: whether full-disk encryption is enabled (default: false)
	PassphraseFile string   `yaml:"passphraseFile,omitempty"` // PassphraseFile: local file containing the passphrase
	Partitions     []string `yaml:"partitions,omitempty"`     // Partitions: disk partition IDs to encrypt (e.g., "rootfs", "userdata")
	Unlock         string   `yaml:"unlock,omitempty"`         // Unlock: boot unlock mode, "auto" (keyfile, no prompt; default) or "manual" (interactive passphrase)

	// Passphrase is resolved from PassphraseFile at load time and is intentionally
	// never read from YAML to avoid plaintext secrets in templates.
	Passphrase string `yaml:"-"`
}

// SystemConfig represents a system configuration within the template
type SystemConfig struct {
	Name            string               `yaml:"name"`
	Description     string               `yaml:"description"`
	Initramfs       Initramfs            `yaml:"initramfs,omitempty"`
	HostName        string               `yaml:"hostname,omitempty"`
	Immutability    ImmutabilityConfig   `yaml:"immutability,omitempty"`
	FDE             FDEConfig            `yaml:"fde,omitempty"`
	Users           []UserConfig         `yaml:"users,omitempty"`
	Bootloader      Bootloader           `yaml:"bootloader"`
	Network         NetworkConfig        `yaml:"network,omitempty"`
	Packages        []string             `yaml:"packages"`
	AdditionalFiles []AdditionalFileInfo `yaml:"additionalFiles"`
	Configurations  []ConfigurationInfo  `yaml:"configurations"`
	Kernel          KernelConfig         `yaml:"kernel"`
	Dkms            Dkms                 `yaml:"dkms,omitempty"`
	Proxy           ProxyConfig          `yaml:"proxy,omitempty"`
	Provisioning    ProvisioningConfig   `yaml:"provisioning,omitempty"`
	CloudInit       CloudInitConfig      `yaml:"cloudInit,omitempty"`
	AptPolicy       AptPolicy            `yaml:"aptPolicy,omitempty"`
	OEPInstaller    OEPInstallerConfig   `yaml:"oepInstaller,omitempty"`
}

// AdditionalFile stage markers control WHEN an overlay build copies an
// additionalFiles entry relative to initramfs/boot regeneration.
const (
	// AdditionalFileStageDefault copies the file at the end of the build, after
	// initramfs and GRUB regeneration. It is the default (empty stage) and matches
	// the historical behavior, so existing templates are unaffected.
	AdditionalFileStageDefault = ""
	// AdditionalFileStagePreInitramfs copies the file BEFORE boot/initramfs
	// regeneration, so content the initramfs generator consumes (e.g. a dracut
	// module under /usr/lib/dracut or an initramfs-tools hook) is in place when the
	// initramfs is (re)built rather than dropped in too late to take effect.
	AdditionalFileStagePreInitramfs = "pre-initramfs"
)

// AdditionalFileInfo holds information about local file and final path to be placed in the image
type AdditionalFileInfo struct {
	// Local is omitted when the entry downloads its file, so a written template that
	// holds a download entry is still valid (the schema takes either, not both).
	Local string `yaml:"local,omitempty"` // path to the file on the host system
	Final string `yaml:"final"`           // path where the file should be placed in the image
	// Stage controls WHEN the file is copied in overlay builds: "" (default) copies
	// at the end of the build (after regeneration), "pre-initramfs" copies before
	// boot/initramfs regeneration so the generator can consume it. Ignored by
	// create-mode builds, which have a single file-copy step.
	Stage string `yaml:"stage,omitempty"`
	// Download fetches the file at build time instead of reading Local from the
	// host. Overlay builds only; see AdditionalFileDownload.
	Download *AdditionalFileDownload `yaml:"download,omitempty"`

	// replacedOnCommandLine marks an entry whose host file was replaced with
	// --replace-additional-file, so generation that would later overwrite the
	// entry can fail instead of silently dropping the replacement.
	replacedOnCommandLine bool
}

// Configuration stage markers control WHEN a create-mode build runs a
// configurations[] command.
const (
	// ConfigurationStageDefault runs the command with the system configuration,
	// after the packages are installed and before the bootloader and initramfs
	// are built. It is the default (empty stage) and the historical behavior.
	ConfigurationStageDefault = ""
	// ConfigurationStagePostBootloader runs the command after the bootloader and
	// initramfs are built. It is the last point at which the image's content may
	// still change: the SBOM, the read-only root, disk encryption, the UKI and
	// image signing all follow and seal what is there. Use it for installers that
	// expect a complete, bootable system (for example one that rebuilds the
	// initramfs or reads the boot partition). Not supported with the systemd-boot
	// bootloader, whose initramfs and EFI bootloader are built later, in the UKI step.
	// Not supported in rootfs and initrd builds either: they install no bootloader.
	// Overlay builds run these commands after the GRUB configuration is regenerated and
	// the additional files are copied, and write the deployment-site proxy after them.
	ConfigurationStagePostBootloader = "post-bootloader"
	// ConfigurationStageKernelModules builds modules for an ISO overlay, whose root has no
	// kernel: the command runs once for each kernel in a throwaway copy of the root, with
	// KERNEL_VERSION set. Only /lib/modules/<KERNEL_VERSION>/extra reaches the image.
	ConfigurationStageKernelModules = "kernel-modules"
)

// ConfigurationInfo holds information about instructions to execute during system configuration
type ConfigurationInfo struct {
	Cmd   string `yaml:"cmd"`
	Stage string `yaml:"stage,omitempty"`
}

// KernelConfig holds the kernel configuration
type KernelConfig struct {
	Version            string   `yaml:"version"`
	Cmdline            string   `yaml:"cmdline"`
	Packages           []string `yaml:"packages"`
	UKI                bool     `yaml:"uki,omitempty"`
	EnableExtraModules string   `yaml:"enableExtraModules"`
}

// PartitionInfo holds information about a partition in the disk layout
type PartitionInfo struct {
	Name         string   `yaml:"name"`            // Name: label for the partition
	ID           string   `yaml:"id"`              // ID: unique identifier for the partition; can be used as a key
	Index        *int     `yaml:"index,omitempty"` // Index: index for the partition sdx (x = 1, 2, 3, 4, ...)
	Flags        []string `yaml:"flags"`           // Flags: optional flags for the partition (e.g., "boot", "hidden")
	Type         string   `yaml:"type"`            // Type: partition type (e.g., "esp", "linux-root-amd64")
	TypeGUID     string   `yaml:"typeUUID"`        // TypeGUID: GPT type GUID for the partition (e.g., "8300" for Linux filesystem)
	FsType       string   `yaml:"fsType"`          // FsType: filesystem type (e.g., "ext4", "xfs", etc.);
	FsLabel      string   `yaml:"fsLabel"`         // FsLabel: filesystem label (e.g., "cloudimg-rootfs")
	Start        string   `yaml:"start"`           // Start: positive offsets are from disk start; negative offsets are from disk end
	End          string   `yaml:"end"`             // End: signed offset using the same convention, or "0" for the end of the disk
	MountPoint   string   `yaml:"mountPoint"`      // MountPoint: optional mount point for the partition (e.g., "/boot", "/rootfs")
	MountOptions string   `yaml:"mountOptions"`    // MountOptions: optional mount options for the partition (e.g., "defaults", "noatime")
}

var log = logger.Logger()

var invalidBlockScalarHeaderPattern = regexp.MustCompile(`(: \|)\d+([+-]?)\n`)

// LoadTemplate loads an ImageTemplate from the specified YAML template path
func LoadTemplate(path string, validateFull bool) (*ImageTemplate, error) {

	// Use safe file reading to prevent symlink attacks
	data, err := security.SafeReadFile(path, security.RejectSymlinks)
	if err != nil {
		log.Errorf("Failed to read template file: %v", err)
		return nil, fmt.Errorf("failed to read template file: %w", err)
	}

	// Only support YAML/YML files
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yml" && ext != ".yaml" {
		log.Errorf("Unsupported file format: %s", ext)
		return nil, fmt.Errorf("unsupported file format: %s (only .yml and .yaml are supported)", ext)
	}

	template, err := parseYAMLTemplate(data, validateFull)
	if err != nil {
		return nil, fmt.Errorf("failed to load template: %w", err)
	}

	if err := resolveFDEPassphrase(template, path); err != nil {
		return nil, err
	}
	resolveProvisioningPaths(template, path)

	// Store the template path info
	canonicalPath, absErr := filepath.Abs(path)
	if absErr != nil {
		canonicalPath = path
	}

	if !slice.Contains(template.PathList, canonicalPath) {
		template.PathList = append(template.PathList, canonicalPath)
	}

	log.Infof("Loaded image template from %s: name=%s, os=%s, dist=%s, arch=%s",
		path, template.Image.Name, template.Target.OS, template.Target.Dist, template.Target.Arch)
	return template, nil
}

// parseYAMLTemplate loads an ImageTemplate from YAML data
func parseYAMLTemplate(data []byte, validateFull bool) (*ImageTemplate, error) {
	// Parse YAML to generic interface for validation
	var raw interface{}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		log.Errorf("Invalid YAML format: template parsing failed: %v", err)
		return nil, fmt.Errorf("invalid YAML format: template parsing failed: %w", err)
	}

	if err := security.ValidateStructStrings(&raw, security.DefaultLimits()); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	// Convert to JSON for schema validation
	jsonData, err := json.Marshal(raw)
	if err != nil {
		log.Errorf("Template validation error: unable to process template: %v", err)
		return nil, fmt.Errorf("template validation error: unable to process template: %w", err)
	}

	if validateFull {
		// Validate against image template schema
		if err := validate.ValidateImageTemplateJSON(jsonData); err != nil {
			return nil, fmt.Errorf("template validation error: %w", err)
		}
	} else {
		if err := validate.ValidateUserTemplateJSON(jsonData); err != nil {
			return nil, fmt.Errorf("template validation error: %w", err)
		}
	}

	// Parse into template structure
	var template ImageTemplate
	if err := yaml.Unmarshal(data, &template); err != nil {
		log.Errorf("Template parsing failed: invalid structure: %v", err)
		return nil, fmt.Errorf("template parsing failed: invalid structure: %w", err)
	}

	if err := template.validatePackageRepositories(); err != nil {
		return nil, err
	}

	if err := template.validateBaseline(); err != nil {
		return nil, err
	}

	if err := template.validateAdditionalFileDownloads(); err != nil {
		return nil, err
	}

	if err := template.validateUsers(); err != nil {
		return nil, err
	}

	if err := template.validateProvisioning(); err != nil {
		return nil, err
	}

	return &template, nil
}

// GetProviderName returns the provider name for the given template
func (t *ImageTemplate) GetProviderName() string {
	// Map OS/dist combinations to provider names
	providerMap := map[string]map[string]string{
		"azure-linux": {"azl3": "AzureLinux3"},
		"emt":         {"emt3": "EMT3.0"},
		"elxr":        {"elxr12": "eLxr12"},
		"ubuntu":      {"ubuntu24": "Ubuntu24", "ubuntu26": "Ubuntu26"},
	}

	if providers, ok := providerMap[t.Target.OS]; ok {
		if provider, ok := providers[t.Target.Dist]; ok {
			return provider
		}
	}
	return ""
}

// GetDistroVersion returns the version string expected by providers
func (t *ImageTemplate) GetDistroVersion() string {
	versionMap := map[string]string{
		"azl3":     "3",
		"emt3":     "3.0",
		"elxr12":   "12",
		"ubuntu24": "24.04",
		"ubuntu26": "26.04",
	}
	return versionMap[t.Target.Dist]
}

func (t *ImageTemplate) GetImageName() string {
	return t.Image.Name
}

// StartPureImageBuildTimer starts tracking the pure image build time window.
func (t *ImageTemplate) StartPureImageBuildTimer() {
	if t == nil {
		return
	}

	t.pureBuildStart = time.Now()
	t.pureBuildDuration = 0
}

// FinishPureImageBuildTimer stores the elapsed pure image build time if tracking was started.
func (t *ImageTemplate) FinishPureImageBuildTimer() {
	if t == nil || t.pureBuildStart.IsZero() {
		return
	}

	t.pureBuildDuration = time.Since(t.pureBuildStart)
}

// GetPureImageBuildDuration returns the tracked pure image build duration.
func (t *ImageTemplate) GetPureImageBuildDuration() time.Duration {
	if t == nil {
		return 0
	}

	return t.pureBuildDuration
}

// StartBuildTimeline starts the overall build timeline at the provided timestamp.
func (t *ImageTemplate) StartBuildTimeline(buildTimelineStart time.Time) {
	if t == nil {
		return
	}

	t.buildTimelineStart = buildTimelineStart
	t.buildFinishedAt = time.Time{}
}

// MarkBuildFinished marks the overall build timeline end.
func (t *ImageTemplate) MarkBuildFinished() {
	if t == nil {
		return
	}

	t.buildFinishedAt = time.Now()
}

// StartDownloadImagePkgsTimer starts tracking downloadImagePkgs duration.
func (t *ImageTemplate) StartDownloadImagePkgsTimer() {
	if t == nil {
		return
	}

	t.downloadPkgsStart = time.Now()
	t.downloadPkgsDuration = 0
}

// FinishDownloadImagePkgsTimer stores elapsed downloadImagePkgs duration if tracking was started.
func (t *ImageTemplate) FinishDownloadImagePkgsTimer() {
	if t == nil || t.downloadPkgsStart.IsZero() {
		return
	}

	t.downloadPkgsDuration = time.Since(t.downloadPkgsStart)
	t.chrootPkgDlStart = time.Now()
	t.chrootPkgDlDuration = 0
}

// FinishChrootPkgDownloadTimer stores elapsed chroot package download wait time if tracking was started.
func (t *ImageTemplate) FinishChrootPkgDownloadTimer() {
	if t == nil || t.chrootPkgDlStart.IsZero() {
		return
	}

	t.chrootPkgDlDuration = time.Since(t.chrootPkgDlStart)
}

// GetChrootPkgDownloadDuration returns tracked chroot package download wait duration.
func (t *ImageTemplate) GetChrootPkgDownloadDuration() time.Duration {
	if t == nil {
		return 0
	}

	return t.chrootPkgDlDuration
}

// GetDownloadImagePkgsDuration returns tracked downloadImagePkgs duration.
func (t *ImageTemplate) GetDownloadImagePkgsDuration() time.Duration {
	if t == nil {
		return 0
	}

	return t.downloadPkgsDuration
}

// GetDurationStartToDownloadImagePkgs returns the gap from build start to downloadImagePkgs start.
func (t *ImageTemplate) GetDurationStartToDownloadImagePkgs() time.Duration {
	if t == nil || t.buildTimelineStart.IsZero() || t.downloadPkgsStart.IsZero() {
		return 0
	}

	d := t.downloadPkgsStart.Sub(t.buildTimelineStart)
	if d < 0 {
		return 0
	}

	return d
}

// GetDurationDownloadImagePkgsToPureBuild returns the gap from downloadImagePkgs end to pure build start.
func (t *ImageTemplate) GetDurationDownloadImagePkgsToPureBuild() time.Duration {
	if t == nil || t.downloadPkgsStart.IsZero() || t.downloadPkgsDuration <= 0 || t.pureBuildStart.IsZero() {
		return 0
	}

	downloadEnd := t.downloadPkgsStart.Add(t.downloadPkgsDuration)
	d := t.pureBuildStart.Sub(downloadEnd)
	if d < 0 {
		return 0
	}

	if t.chrootPkgDlDuration > 0 {
		d -= t.chrootPkgDlDuration
		if d < 0 {
			return 0
		}
	}

	return d
}

// GetDurationConvertImageFileToFinish returns the gap from convertImageFile end to build finish.
func (t *ImageTemplate) GetDurationConvertImageFileToFinish() time.Duration {
	if t == nil || t.convertImageStart.IsZero() || t.convertImageDuration <= 0 || t.buildFinishedAt.IsZero() {
		return 0
	}

	convertEnd := t.convertImageStart.Add(t.convertImageDuration)
	d := t.buildFinishedAt.Sub(convertEnd)
	if d < 0 {
		return 0
	}

	return d
}

// StartConvertImageTimer starts tracking image conversion time.
func (t *ImageTemplate) StartConvertImageTimer() {
	if t == nil {
		return
	}

	t.convertImageStart = time.Now()
	t.convertImageDuration = 0
}

// FinishConvertImageTimer stores elapsed image conversion time if tracking was started.
func (t *ImageTemplate) FinishConvertImageTimer() {
	if t == nil || t.convertImageStart.IsZero() {
		return
	}

	t.convertImageDuration = time.Since(t.convertImageStart)
}

// GetConvertImageDuration returns tracked image conversion duration.
func (t *ImageTemplate) GetConvertImageDuration() time.Duration {
	if t == nil {
		return 0
	}

	return t.convertImageDuration
}

func (t *ImageTemplate) GetTargetInfo() TargetInfo {
	return t.Target
}

// Updated methods to work with single objects instead of arrays
func (t *ImageTemplate) GetDiskConfig() DiskConfig {
	return t.Disk
}

func (t *ImageTemplate) GetSystemConfig() SystemConfig {
	return t.SystemConfig
}

func (t *ImageTemplate) GetInitramfsTemplate() (string, error) {
	var initrdTemplateFilePath string
	if t.SystemConfig.Initramfs.Template == "" {
		return "", fmt.Errorf("initramfs template not specified in system configuration")
	}
	if filepath.IsAbs(t.SystemConfig.Initramfs.Template) {
		initrdTemplateFilePath = t.SystemConfig.Initramfs.Template
		if _, err := os.Stat(initrdTemplateFilePath); err != nil {
			return "", fmt.Errorf("initrd template file does not exist or is not accessible: %s", initrdTemplateFilePath)
		}
	} else {
		if len(t.PathList) == 0 {
			return "", fmt.Errorf("cannot resolve relative initramfs template path without template file context")
		}
		var found bool
		for _, path := range t.PathList {
			templateDir := filepath.Dir(path)
			candidatePath := filepath.Join(templateDir, t.SystemConfig.Initramfs.Template)
			if _, err := os.Stat(candidatePath); err == nil {
				initrdTemplateFilePath = candidatePath
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("initrd template file does not exist: %s", t.SystemConfig.Initramfs.Template)
		}
	}
	return initrdTemplateFilePath, nil
}

func (t *ImageTemplate) GetBootloaderConfig() Bootloader {
	return t.SystemConfig.Bootloader
}

// GetPackages returns all packages from the system configuration
func (t *ImageTemplate) GetPackages() []string {
	var allPkgList []string
	allPkgList = append(allPkgList, t.EssentialPkgList...)
	allPkgList = append(allPkgList, t.KernelPkgList...)
	allPkgList = append(allPkgList, t.SystemConfig.Packages...)
	allPkgList = append(allPkgList, t.BootloaderPkgList...)
	return allPkgList
}

var packageSourcePriority = map[PackageSource]int{
	PackageSourceUnknown:    0,
	PackageSourceSystem:     10,
	PackageSourceKernel:     20,
	PackageSourceBootloader: 20,
	PackageSourceEssential:  30,
}

// GetPackageSourceMap returns a map of package name to the template section that requested it.
func (t *ImageTemplate) GetPackageSourceMap() map[string]PackageSource {
	sources := make(map[string]PackageSource)
	setSources := func(pkgs []string, source PackageSource) {
		for _, pkg := range pkgs {
			pkg = strings.TrimSpace(pkg)
			if pkg == "" {
				continue
			}
			if current, ok := sources[pkg]; !ok || packageSourcePriority[source] >= packageSourcePriority[current] {
				sources[pkg] = source
			}
		}
	}

	setSources(t.SystemConfig.Packages, PackageSourceSystem)
	setSources(t.KernelPkgList, PackageSourceKernel)
	setSources(t.BootloaderPkgList, PackageSourceBootloader)
	setSources(t.EssentialPkgList, PackageSourceEssential)

	return sources
}

func (t *ImageTemplate) GetAdditionalFileInfo() []AdditionalFileInfo {
	var PathUpdatedList []AdditionalFileInfo
	if len(t.SystemConfig.AdditionalFiles) == 0 {
		return []AdditionalFileInfo{}
	}

	for i := range t.SystemConfig.AdditionalFiles {
		if t.SystemConfig.AdditionalFiles[i].Download != nil {
			continue // fetched at build time; see GetAdditionalFileDownloads
		}
		if t.SystemConfig.AdditionalFiles[i].Local == "" || t.SystemConfig.AdditionalFiles[i].Final == "" {
			log.Warnf("Ignoring additional file entry with empty local or final path: %+v",
				t.SystemConfig.AdditionalFiles[i])
		} else {
			if filepath.IsAbs(t.SystemConfig.AdditionalFiles[i].Local) {
				if _, err := os.Stat(t.SystemConfig.AdditionalFiles[i].Local); err == nil {
					PathUpdatedList = append(PathUpdatedList, t.SystemConfig.AdditionalFiles[i])
				} else {
					log.Warnf("Ignoring additional file entry with non-existent local path: %+v",
						t.SystemConfig.AdditionalFiles[i])
				}
			} else {
				if len(t.PathList) == 0 {
					log.Warnf("Cannot resolve relative additional file path without template file context: %+v",
						t.SystemConfig.AdditionalFiles[i])
				} else {
					candidatePath, found := ResolveTemplateRelativePath(t.PathList,
						t.SystemConfig.AdditionalFiles[i].Local)
					if found {
						newFileInfo := AdditionalFileInfo{
							Local: candidatePath,
							Final: t.SystemConfig.AdditionalFiles[i].Final,
							Stage: t.SystemConfig.AdditionalFiles[i].Stage,
						}
						PathUpdatedList = append(PathUpdatedList, newFileInfo)
					} else {
						log.Warnf("Ignoring additional file entry with non-existent local path: %+v",
							t.SystemConfig.AdditionalFiles[i])
					}
				}
			}
		}
	}
	return PathUpdatedList
}

// ResolveTemplateRelativePath resolves a relative path against each template path
// and each of its ancestor directories. This lets nested templates reference
// shared assets from a parent template directory (for example,
// image-templates/additionalfiles).
func ResolveTemplateRelativePath(templatePaths []string, relativePath string) (string, bool) {
	cleanRelativePath := filepath.Clean(relativePath)

	for _, templatePath := range templatePaths {
		templateDir := filepath.Dir(templatePath)
		for {
			candidatePath := filepath.Join(templateDir, cleanRelativePath)
			if _, err := os.Stat(candidatePath); err == nil {
				return candidatePath, true
			}

			parentDir := filepath.Dir(templateDir)
			if parentDir == templateDir {
				break
			}
			templateDir = parentDir
		}
	}

	return "", false
}

func (t *ImageTemplate) GetConfigurationInfo() []ConfigurationInfo {
	return t.SystemConfig.Configurations
}

// HasConfigurationStage reports whether any configurations[] command is marked with the given stage.
func (t *ImageTemplate) HasConfigurationStage(stage string) bool {
	for _, configInfo := range t.GetConfigurationInfo() {
		if configInfo.Stage == stage {
			return true
		}
	}
	return false
}

// CheckPostBootloaderSupport rejects stage: post-bootloader with the systemd-boot bootloader.
// There the image install only prepares /boot/cmdline.conf; the initramfs and the EFI
// bootloader are built later, in the UKI step, so a command in this stage would not
// find the artifacts it exists to read. It is a property of the merged template, so it is
// checked when the template is loaded, before any disk is touched.
func (t *ImageTemplate) CheckPostBootloaderSupport() error {
	if t.GetBootloaderConfig().Provider != "systemd-boot" {
		return nil
	}
	for _, configInfo := range t.GetConfigurationInfo() {
		if configInfo.Stage == ConfigurationStagePostBootloader {
			return fmt.Errorf("configurations stage %q is not supported with the systemd-boot bootloader: "+
				"its initramfs and EFI bootloader are built after this stage (command: %s)",
				ConfigurationStagePostBootloader, configInfo.Cmd)
		}
	}
	return nil
}

// GetKernel returns the kernel configuration from the system configuration
func (t *ImageTemplate) GetKernel() KernelConfig {
	return t.SystemConfig.Kernel
}

func (t *ImageTemplate) GetKernelPackages() []string {
	return t.SystemConfig.Kernel.Packages
}

// GetSystemConfigName returns the name of the system configuration
func (t *ImageTemplate) GetSystemConfigName() string {
	return t.SystemConfig.Name
}

func (t *ImageTemplate) SaveUpdatedConfigFile(path string) error {
	if path == "" {
		return fmt.Errorf("output path is empty")
	}

	// Ensure destination directory exists
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		log.Errorf("Failed to create directory for config file %s: %v", dir, err)
		return fmt.Errorf("failed to create directory for config file: %w", err)
	}

	// Marshal to YAML (includes the block-scalar-header repair).
	data, err := MarshalTemplateYAML(t)
	if err != nil {
		log.Errorf("Failed to marshal image template: %v", err)
		return err
	}

	// Write file safely with symlink protection
	if err := security.SafeWriteFile(path, data, 0644, security.RejectSymlinks); err != nil {
		log.Errorf("Failed to write image template to %s: %v", path, err)
		return fmt.Errorf("failed to write image template: %w", err)
	}

	log.Infof("Saved image template to %s", path)
	return nil
}

// MarshalTemplateYAML marshals an ImageTemplate to YAML bytes, applying the same
// block-scalar-header repair used by SaveUpdatedConfigFile so callers can safely
// emit the result to stdout or another sink.
func MarshalTemplateYAML(t *ImageTemplate) ([]byte, error) {
	if t == nil {
		return nil, fmt.Errorf("template is nil")
	}

	data, err := yaml.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("error marshaling template to YAML: %w", err)
	}

	if err := validateYAMLBytes(data); err != nil {
		data = fixInvalidBlockScalarHeader(data)
		if verr := validateYAMLBytes(data); verr != nil {
			return nil, fmt.Errorf("generated YAML is invalid after block scalar header fix: %w", verr)
		}
	}

	return data, nil
}

func validateYAMLBytes(data []byte) error {
	var parsed any

	return yaml.Unmarshal(data, &parsed)
}

func fixInvalidBlockScalarHeader(data []byte) []byte {
	// Work around yaml.v3 emitting invalid explicit indent headers such as "|4-".
	// Keep the payload and chomping mode untouched, and drop only the indent indicator.
	return invalidBlockScalarHeaderPattern.ReplaceAll(data, []byte("$1$2\n"))
}

// GetImmutability returns the immutability configuration from systemConfig
func (t *ImageTemplate) GetImmutability() ImmutabilityConfig {
	return t.SystemConfig.Immutability
}

// IsImmutabilityEnabled returns whether immutability is enabled
func (t *ImageTemplate) IsImmutabilityEnabled() bool {
	return t.SystemConfig.Immutability.Enabled
}

// IsFDEEnabled returns whether full-disk encryption is enabled
func (t *ImageTemplate) IsFDEEnabled() bool {
	return t.SystemConfig.FDE.Enabled
}

// GetFDEPassphrase returns the full-disk-encryption passphrase resolved in
// memory from systemConfig.fde.passphraseFile.
func (t *ImageTemplate) GetFDEPassphrase() string {
	return t.SystemConfig.FDE.Passphrase
}

// GetFDEPassphraseFile returns the local file path used to source the
// full-disk-encryption passphrase, when configured.
func (t *ImageTemplate) GetFDEPassphraseFile() string {
	return t.SystemConfig.FDE.PassphraseFile
}

func resolveFDEPassphrase(template *ImageTemplate, templatePath string) error {
	if !template.IsFDEEnabled() {
		return nil
	}

	passphraseFile := strings.TrimSpace(template.SystemConfig.FDE.PassphraseFile)
	if passphraseFile == "" {
		return nil
	}

	if !filepath.IsAbs(passphraseFile) {
		passphraseFile = filepath.Join(filepath.Dir(templatePath), passphraseFile)
	}

	passphraseData, err := security.SafeReadFile(passphraseFile, security.RejectSymlinks)
	if err != nil {
		return fmt.Errorf("failed to read systemConfig.fde.passphraseFile %q: %w", passphraseFile, err)
	}

	passphrase := strings.TrimSpace(string(passphraseData))
	if passphrase == "" {
		return fmt.Errorf("systemConfig.fde.passphraseFile %q is empty", passphraseFile)
	}

	template.SystemConfig.FDE.PassphraseFile = passphraseFile
	template.SystemConfig.FDE.Passphrase = passphrase

	return nil
}

// GetFDEPartitions returns the list of partition IDs to encrypt.
func (t *ImageTemplate) GetFDEPartitions() []string {
	return t.SystemConfig.FDE.Partitions
}

// GetFDEUnlockMode returns the boot unlock mode for full-disk encryption. It
// defaults to "auto" (keyfile-based, no prompt); only an explicit "manual"
// selects interactive passphrase unlock.
func (t *ImageTemplate) GetFDEUnlockMode() string {
	if t.SystemConfig.FDE.Unlock == "manual" {
		return "manual"
	}
	return "auto"
}

// IsFDEAutoUnlock reports whether FDE is enabled and set to automatic
// (keyfile-based) unlock at boot.
func (t *ImageTemplate) IsFDEAutoUnlock() bool {
	return t.IsFDEEnabled() && t.GetFDEUnlockMode() == "auto"
}

// IsFDEPartition reports whether the given partition ID is marked for encryption.
func (t *ImageTemplate) IsFDEPartition(id string) bool {
	if !t.IsFDEEnabled() {
		return false
	}
	for _, p := range t.SystemConfig.FDE.Partitions {
		if p == id {
			return true
		}
	}
	return false
}

// GetSecureBootDBKeyPath returns the secure boot DB key path from the immutability config
func (t *ImageTemplate) GetSecureBootDBKeyPath() string {
	return t.SystemConfig.Immutability.GetSecureBootDBKeyPath()
}

// GetSecureBootDBCrtPath returns the secure boot DB certificate path (PEM) from the immutability config
func (t *ImageTemplate) GetSecureBootDBCrtPath() string {
	return t.SystemConfig.Immutability.GetSecureBootDBCrtPath()
}

// GetSecureBootDBCerPath returns the secure boot DB certificate path (DER) from the immutability config
func (t *ImageTemplate) GetSecureBootDBCerPath() string {
	return t.SystemConfig.Immutability.GetSecureBootDBCerPath()
}

// HasSecureBootDBConfig returns whether secure boot DB configuration is available
func (t *ImageTemplate) HasSecureBootDBConfig() bool {
	return t.SystemConfig.Immutability.HasSecureBootDBConfig()
}

// GetImmutability returns the immutability configuration (SystemConfig method)
func (sc *SystemConfig) GetImmutability() ImmutabilityConfig {
	return sc.Immutability
}

// IsImmutabilityEnabled returns whether immutability is enabled (SystemConfig method)
func (sc *SystemConfig) IsImmutabilityEnabled() bool {
	return sc.Immutability.Enabled
}

// GetSecureBootDBKeyPath returns the secure boot DB key path from the immutability config
func (sc *SystemConfig) GetSecureBootDBKeyPath() string {
	return sc.Immutability.GetSecureBootDBKeyPath()
}

// GetSecureBootDBCrtPath returns the secure boot DB certificate path (PEM) from the immutability config
func (sc *SystemConfig) GetSecureBootDBCrtPath() string {
	return sc.Immutability.GetSecureBootDBCrtPath()
}

// GetSecureBootDBCerPath returns the secure boot DB certificate path (DER) from the immutability config
func (sc *SystemConfig) GetSecureBootDBCerPath() string {
	return sc.Immutability.GetSecureBootDBCerPath()
}

// HasSecureBootDBConfig returns whether secure boot DB configuration is available
func (sc *SystemConfig) HasSecureBootDBConfig() bool {
	return sc.Immutability.HasSecureBootDBConfig()
}

// HasSecureBootDBConfig returns whether any secure boot DB configuration is provided
func (ic *ImmutabilityConfig) HasSecureBootDBConfig() bool {
	return ic.SecureBootDBKey != "" || ic.SecureBootDBCrt != "" || ic.SecureBootDBCer != ""
}

// GetSecureBootDBKeyPath returns the secure boot DB private key file path
func (ic *ImmutabilityConfig) GetSecureBootDBKeyPath() string {
	return ic.SecureBootDBKey
}

// GetSecureBootDBCrtPath returns the secure boot DB certificate file path (PEM format)
func (ic *ImmutabilityConfig) GetSecureBootDBCrtPath() string {
	return ic.SecureBootDBCrt
}

// GetSecureBootDBCerPath returns the secure boot DB certificate file path (DER format)
func (ic *ImmutabilityConfig) GetSecureBootDBCerPath() string {
	return ic.SecureBootDBCer
}

// HasSecureBootDBKey returns whether a secure boot DB private key is configured
func (ic *ImmutabilityConfig) HasSecureBootDBKey() bool {
	return ic.SecureBootDBKey != ""
}

// HasSecureBootDBCrt returns whether a secure boot DB certificate (PEM) is configured
func (ic *ImmutabilityConfig) HasSecureBootDBCrt() bool {
	return ic.SecureBootDBCrt != ""
}

// HasSecureBootDBCer returns whether a secure boot DB certificate (DER) is configured
func (ic *ImmutabilityConfig) HasSecureBootDBCer() bool {
	return ic.SecureBootDBCer != ""
}

// GetDkms returns the dkms configuration (ImageTemplate method)
func (t *ImageTemplate) GetDkms() Dkms {
	return t.SystemConfig.Dkms
}

// IsDkmsEnabled returns whether DKMS module building is enabled (ImageTemplate method)
func (t *ImageTemplate) IsDkmsEnabled() bool {
	return t.SystemConfig.Dkms.Enabled
}

// GetDkms returns the dkms configuration (SystemConfig method)
func (sc *SystemConfig) GetDkms() Dkms {
	return sc.Dkms
}

// IsDkmsEnabled returns whether DKMS module building is enabled (SystemConfig method)
func (sc *SystemConfig) IsDkmsEnabled() bool {
	return sc.Dkms.Enabled
}

// HasDkmsSecureBoot returns whether Secure Boot signing is enabled for DKMS-built modules
func (d *Dkms) HasDkmsSecureBoot() bool {
	return d.SecureBoot.Enabled
}

// GetUsers returns the user configurations from systemConfig
func (t *ImageTemplate) GetUsers() []UserConfig {
	return t.SystemConfig.Users
}

// GetUserByName returns a user configuration by name, or nil if not found
func (t *ImageTemplate) GetUserByName(name string) *UserConfig {
	for i := range t.SystemConfig.Users {
		if t.SystemConfig.Users[i].Name == name {
			return &t.SystemConfig.Users[i]
		}
	}
	return nil
}

// HasUsers returns whether any users are configured
func (t *ImageTemplate) HasUsers() bool {
	return len(t.SystemConfig.Users) > 0
}

// GetUsers returns the user configurations (SystemConfig method)
func (sc *SystemConfig) GetUsers() []UserConfig {
	return sc.Users
}

// GetUserByName returns a user configuration by name (SystemConfig method)
func (sc *SystemConfig) GetUserByName(name string) *UserConfig {
	for i := range sc.Users {
		if sc.Users[i].Name == name {
			return &sc.Users[i]
		}
	}
	return nil
}

// HasUsers returns whether any users are configured (SystemConfig method)
func (sc *SystemConfig) HasUsers() bool {
	return len(sc.Users) > 0
}

// GetPackageRepositories returns the list of additional package repositories
func (t *ImageTemplate) GetPackageRepositories() []PackageRepository {
	return t.PackageRepositories
}

// LoadProviderRepoConfig loads provider repository configuration from YAML file
// Returns a slice of ProviderRepoConfig to support multiple repositories
func LoadProviderRepoConfig(targetOS, targetDist string, arch string) ([]ProviderRepoConfig, error) {
	// Get the target OS config directory
	targetOsConfigDir, err := GetTargetOsConfigDir(targetOS, targetDist)
	if err != nil {
		return nil, fmt.Errorf("failed to get target OS config directory: %w", err)
	}

	// Construct path to repo.yml
	repoConfigPath := filepath.Join(targetOsConfigDir, "providerconfigs", arch+"_repo.yml")

	// Read the YAML file
	yamlData, err := security.SafeReadFile(repoConfigPath, security.RejectSymlinks)
	if err != nil {
		log.Errorf("Failed to read repo config file: %v", err)
		return nil, fmt.Errorf("failed to read repo config file %s: %w", repoConfigPath, err)
	}

	// Try to parse as new multiple repository format first
	var repoConfigs ProviderRepoConfigs
	if err := yaml.Unmarshal(yamlData, &repoConfigs); err == nil && len(repoConfigs.Repositories) > 0 {
		log.Infof("Loaded provider repo config from %s: %d repositories", repoConfigPath, len(repoConfigs.Repositories))
		return repoConfigs.Repositories, nil
	}

	// Fall back to old single repository format for backward compatibility
	var singleRepoConfig ProviderRepoConfig
	if err := yaml.Unmarshal(yamlData, &singleRepoConfig); err != nil {
		log.Errorf("Failed to parse repo config YAML: %v", err)
		return nil, fmt.Errorf("failed to parse repo config YAML: %w", err)
	}

	log.Infof("Loaded provider repo config from %s: %s (single repository format)", repoConfigPath, singleRepoConfig.Name)
	return []ProviderRepoConfig{singleRepoConfig}, nil
}

// ToRepoConfigData returns the unified repo configuration data for both DEB and RPM repositories
func (prc *ProviderRepoConfig) ToRepoConfigData(arch string) (repoType, name, url, gpgKey, component, buildPath string,
	pkgPrefix, releaseFile, releaseSign, baseURL string, gpgCheck, repoGPGCheck, enabled bool) {

	repoType = prc.Type
	name = prc.Name
	component = prc.Component
	// Replace "./builds" with temp_dir/builds
	if strings.HasPrefix(prc.BuildPath, "./builds") {
		buildPath = filepath.Join(TempDir(), strings.TrimPrefix(prc.BuildPath, "./"))
	} else {
		buildPath = prc.BuildPath
	}
	gpgCheck = prc.GPGCheck
	repoGPGCheck = prc.RepoGPGCheck
	enabled = prc.Enabled
	baseURL = prc.BaseURL

	switch strings.ToLower(prc.Type) {
	case "rpm":
		// RPM repository configuration (Azure Linux, EMT)
		// Check if baseURL contains {arch} placeholder for substitution
		if strings.Contains(prc.BaseURL, "{arch}") {
			url = strings.ReplaceAll(prc.BaseURL, "{arch}", arch)
		} else {
			// For repositories without {arch} placeholder, use baseURL as-is (like EMT)
			url = prc.BaseURL
		}

		gpgKeyValues := make([]string, 0, len(prc.GPGKeys)+1)
		if len(prc.GPGKeys) > 0 {
			gpgKeyValues = append(gpgKeyValues, prc.GPGKeys...)
		}
		if prc.GPGKey != "" {
			gpgKeyValues = append(gpgKeyValues, prc.GPGKey)
		}

		resolvedKeys := make([]string, 0, len(gpgKeyValues))
		for _, keyURL := range gpgKeyValues {
			keyURL = strings.TrimSpace(keyURL)
			if keyURL == "" {
				continue
			}
			if !strings.HasPrefix(keyURL, "http") {
				keyURL = fmt.Sprintf("%s/%s", url, keyURL)
			}
			resolvedKeys = append(resolvedKeys, keyURL)
		}
		gpgKey = strings.Join(resolvedKeys, ",")

		// DEB-specific fields are empty for RPM
		pkgPrefix = ""
		releaseFile = ""
		releaseSign = ""

	case "deb":
		// DEB repository configuration (eLxr)
		url = fmt.Sprintf("%s/binary-%s/Packages.gz", prc.BaseURL, arch)
		gpgKey = prc.PbGPGKey // Use pbGPGKey for DEB repositories
		pkgPrefix = prc.PkgPrefix
		releaseFile = prc.ReleaseFile
		releaseSign = prc.ReleaseSign

	default:
		// Unknown repository type - log warning and default to RPM behavior
		log.Warnf("Unknown repository type '%s', defaulting to RPM behavior", prc.Type)
		url = fmt.Sprintf("%s/%s", prc.BaseURL, arch)
		gpgKey = prc.GPGKey
		pkgPrefix = ""
		releaseFile = ""
		releaseSign = ""
	}

	return
}

// HasPackageRepositories returns true if additional repositories are configured
func (t *ImageTemplate) HasPackageRepositories() bool {
	return len(t.PackageRepositories) > 0
}

// GetRepositoryByCodename returns a repository by its codename, or nil if not found
func (t *ImageTemplate) GetRepositoryByCodename(codename string) *PackageRepository {
	for _, repo := range t.PackageRepositories {
		if repo.Codename == codename {
			return &repo
		}
	}
	return nil
}

// UnmarshalYAML implements yaml.Unmarshaler to track if immutability section was provided
func (i *ImmutabilityConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Use a type alias to avoid infinite recursion
	type alias ImmutabilityConfig
	temp := (*alias)(i)

	if err := unmarshal(temp); err != nil {
		return err
	}

	i.wasProvided = true // Mark that this section was explicitly provided in YAML
	return nil
}

// WasProvided returns true if the immutability section was explicitly defined in YAML
func (i *ImmutabilityConfig) WasProvided() bool {
	return i.wasProvided
}

// UnmarshalYAML implements yaml.Unmarshaler to track if the dkms section was provided
func (d *Dkms) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Use a type alias to avoid infinite recursion
	type alias Dkms
	temp := (*alias)(d)

	if err := unmarshal(temp); err != nil {
		return err
	}

	d.wasProvided = true // Mark that this section was explicitly provided in YAML
	return nil
}

// WasProvided returns true if the dkms section was explicitly defined in YAML
func (d *Dkms) WasProvided() bool {
	return d.wasProvided
}

// UnmarshalYAML implements yaml.Unmarshaler to track if the dkms.secureBoot section was provided
func (sb *DkmsSecureBoot) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Use a type alias to avoid infinite recursion
	type alias DkmsSecureBoot
	temp := (*alias)(sb)

	if err := unmarshal(temp); err != nil {
		return err
	}

	sb.wasProvided = true // Mark that this section was explicitly provided in YAML
	return nil
}

// WasProvided returns true if the dkms.secureBoot section was explicitly defined in YAML
func (sb *DkmsSecureBoot) WasProvided() bool {
	return sb.wasProvided
}

func (t *ImageTemplate) validatePackageRepositories() error {
	for _, repo := range t.PackageRepositories {
		if err := repo.ValidatePackageRepository(); err != nil {
			return err
		}
		if len(repo.Downloads) > 0 && t.Target.OS != "" && !isDEBBasedTarget(t.Target.OS) {
			return fmt.Errorf("repository '%s': 'downloads' is only supported for deb repositories, and target.os %q is built from rpm packages",
				repo.Codename, t.Target.OS)
		}
	}

	return nil
}

// ValidatePackageRepository validates that either URL or Path is provided
func (pr *PackageRepository) ValidatePackageRepository() error {
	if len(pr.Packages) > 0 {
		// path is optional when packages is set — a temp dir is auto-created at runtime
		for _, entry := range pr.Packages {
			if strings.TrimSpace(entry) == "" {
				return fmt.Errorf("repository '%s': 'packages' entries cannot be empty", pr.Codename)
			}
			// If the entry looks like a URL it must use https; plain paths are copied at runtime
			if strings.Contains(entry, "://") {
				parsedURL, err := url.Parse(entry)
				if err != nil {
					return fmt.Errorf("repository '%s': invalid packages URL '%s': %w", pr.Codename, entry, err)
				}
				if parsedURL.Scheme != "https" {
					return fmt.Errorf("repository '%s': packages URL '%s' must use https", pr.Codename, entry)
				}
			}
		}
	}

	for _, d := range pr.Downloads {
		label := fmt.Sprintf("repository '%s'", pr.Codename)
		if err := d.Validate(label); err != nil {
			return err
		}
		if err := d.validateRepositoryFile(label); err != nil {
			return err
		}
	}

	if pr.URL == "" && pr.Path == "" && len(pr.Packages) == 0 && len(pr.Downloads) == 0 {
		return fmt.Errorf("repository '%s': either 'url', 'path', 'packages' or 'downloads' must be provided", pr.Codename)
	}
	if pr.URL != "" && pr.Path != "" {
		return fmt.Errorf("repository '%s': cannot specify both 'url' and 'path', choose one", pr.Codename)
	}
	return nil
}

// diskSizeSuffixes/diskSizeSuffixBytes mirror imagedisc.TranslateSizeStrToBytes's unit
// table (KiB/MiB/GiB and their K/M/G, KB/MB/GB variants) purely to validate
// disk.maxSize > disk.size at template-validation time. config cannot import
// internal/image/imagedisc, which itself imports config, so the byte parsing
// needed for this one cross-field check is duplicated here rather than shared.
var (
	diskSizeSuffixes    = []string{"KiB", "MiB", "GiB", "K", "M", "G", "KB", "MB", "GB"}
	diskSizeSuffixBytes = []uint64{1024, 1048576, 1073741824, 1024, 1048576, 1073741824, 1000, 1000000, 1000000000}
	diskSizePattern     = regexp.MustCompile(`^(\d+)(.*)$`)
)

// parseDiskSizeBytes parses a disk.size/disk.maxSize string (e.g. "8GiB") into bytes.
// field names the value in error messages.
func parseDiskSizeBytes(field, s string) (uint64, error) {
	match := diskSizePattern.FindStringSubmatch(s)
	if len(match) != 3 {
		return 0, fmt.Errorf("%s %q: size format incorrect", field, s)
	}
	num, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q: %w", field, s, err)
	}
	for i, suf := range diskSizeSuffixes {
		if match[2] == suf {
			unit := diskSizeSuffixBytes[i]
			// The build-time parser (resolveSizeBytes) narrows to int64, so match its
			// MaxInt64 ceiling here rather than the wider MaxUint64.
			if num > math.MaxInt64/unit {
				return 0, fmt.Errorf("%s %q: size overflows the supported range", field, s)
			}
			return num * unit, nil
		}
	}
	return 0, fmt.Errorf("%s %q: size suffix %q not recognized", field, s, match[2])
}

// validateDiskMaxSize enforces disk.maxSize's overlay-mode invariants: it requires
// disk.size to also be set, and must parse to a byte value strictly greater than
// disk.size. Both values are parsed and compared numerically here (not just
// presence-checked) so an invalid template fails `image-composer-tool validate`
// at the validation boundary rather than only once a build reaches the mounted
// resize stage. disk.size's format is validated independently of disk.maxSize
// being set, so a malformed disk.size (with no maxSize) is also caught here
// instead of only failing later in ResizeBaseline.
func validateDiskMaxSize(disk DiskConfig) error {
	size := strings.TrimSpace(disk.Size)
	var sizeBytes uint64
	if size != "" {
		var err error
		sizeBytes, err = parseDiskSizeBytes("disk.size", size)
		if err != nil {
			return err
		}
	}

	maxSize := strings.TrimSpace(disk.MaxSize)
	if maxSize == "" {
		return nil
	}
	if size == "" {
		return fmt.Errorf("disk.maxSize requires disk.size to also be set")
	}
	maxSizeBytes, err := parseDiskSizeBytes("disk.maxSize", maxSize)
	if err != nil {
		return err
	}
	if maxSizeBytes <= sizeBytes {
		return fmt.Errorf("disk.maxSize (%d bytes) must be greater than disk.size (%d bytes)", maxSizeBytes, sizeBytes)
	}
	return nil
}

// errKernelModulesStage is the rejection of stage: kernel-modules outside an ISO overlay.
var errKernelModulesStage = fmt.Errorf("systemConfig.configurations with stage %q are only supported when baseline.mode is %q "+
	"and baseline.source.format is %q: only an ISO overlay has no kernel. Use the default stage",
	ConfigurationStageKernelModules, BaselineModeOverlay, BaselineFormatISO)

// validateBaseline enforces cross-field rules that the JSON schema cannot express:
// mode/source coupling, format restrictions, and overlay policy invariants.
// overlayPolicy is a top-level peer to baseline (per the image-extension ADR),
// so it is only permitted when baseline.mode is "overlay".
func (t *ImageTemplate) validateBaseline() error {
	mode := BaselineModeCreate
	if t.Baseline != nil && t.Baseline.Mode != "" {
		mode = t.Baseline.Mode
	}

	switch mode {
	case BaselineModeCreate:
		if t.Baseline != nil && t.Baseline.Source != nil {
			return fmt.Errorf("baseline: source must not be set when mode is %q", BaselineModeCreate)
		}
		if t.OverlayPolicy != nil {
			return fmt.Errorf("overlayPolicy must not be set when baseline.mode is %q", BaselineModeCreate)
		}
		// A template with `extends` set may be inheriting `baseline.mode: overlay`
		// from a parent layer without redeclaring it here, so this layer's own
		// (defaulted) create-mode determination is not yet authoritative — defer
		// the disk.maxSize rejection to the final, folded template instead of
		// rejecting a valid overlay child mid-chain (see LoadAndMergeTemplate,
		// which re-validates both the overlay and create-mode merge results).
		if strings.TrimSpace(t.Disk.MaxSize) != "" && strings.TrimSpace(t.Extends) == "" {
			return fmt.Errorf("disk.maxSize is only supported when baseline.mode is %q", BaselineModeOverlay)
		}
		if strings.TrimSpace(t.Extends) == "" && t.HasConfigurationStage(ConfigurationStageKernelModules) {
			return errKernelModulesStage
		}
	case BaselineModeOverlay:
		if t.Baseline.Source == nil {
			return fmt.Errorf("baseline: source is required when mode is %q", BaselineModeOverlay)
		}
		if err := validateDiskMaxSize(t.Disk); err != nil {
			return err
		}
		if err := t.Baseline.Source.Validate(); err != nil {
			return err
		}
		format := t.Baseline.Source.Format
		if format == "" {
			format = BaselineFormatRaw
		}
		switch format {
		case BaselineFormatRaw, BaselineFormatQcow2, BaselineFormatVHD, BaselineFormatVHDX:
			// supported; non-raw formats are converted to RAW before loop-attach.
		case BaselineFormatISO:
			// supported; the ISO is overlaid in place and an ISO is emitted.
		default:
			return fmt.Errorf("baseline.source.format %q not supported in this release: "+
				"must be one of %q, %q, %q, %q, %q. Support for additional formats is tracked in the overlay backlog",
				format, BaselineFormatRaw, BaselineFormatQcow2, BaselineFormatVHD, BaselineFormatVHDX, BaselineFormatISO)
		}
		if err := t.validateISOOverlay(format); err != nil {
			return err
		}
		if t.OverlayPolicy != nil {
			if err := t.OverlayPolicy.validate(); err != nil {
				return err
			}
		}
		if err := t.validateOverlaySystemConfig(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("baseline.mode must be %q or %q (got %q)",
			BaselineModeCreate, BaselineModeOverlay, t.Baseline.Mode)
	}
	return nil
}

var (
	sha256HexPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	isoLayerNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	isoSourceIDPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// IsISOOverlay reports whether the template overlays an installer ISO baseline.
func (t *ImageTemplate) IsISOOverlay() bool {
	return t.IsOverlayMode() && t.Baseline.Source != nil &&
		strings.EqualFold(strings.TrimSpace(t.Baseline.Source.Format), BaselineFormatISO)
}

// ValidateISOOverlay applies the validation the YAML loader does for an ISO baseline,
// for a template built in code: the same rules reject the same unsupported options.
func (t *ImageTemplate) ValidateISOOverlay() error {
	if t == nil || !t.IsISOOverlay() {
		return fmt.Errorf("the template does not overlay an ISO (baseline.mode %q with baseline.source.format %q)", BaselineModeOverlay, BaselineFormatISO)
	}
	// The whole baseline validation of the loader: the overlay policy and the system
	// settings that reach the installed system as root (kernelCmdline, grubDefault)
	// are checked there too.
	return t.validateBaseline()
}

// validateISOOverlay checks the rules that tie an installer-ISO baseline to the
// rest of the template. An ISO baseline emits an ISO and an ISO is only emitted
// from an ISO baseline: a disk image cannot be turned into an installer here.
// format is the baseline format with its default applied.
func (t *ImageTemplate) validateISOOverlay(format string) error {
	isISO := format == BaselineFormatISO
	if !isISO && t.HasConfigurationStage(ConfigurationStageKernelModules) {
		return errKernelModulesStage
	}
	if !isISO {
		if t.Target.ImageType == "iso" {
			return fmt.Errorf("target.imageType %q with baseline.mode %q requires baseline.source.format %q",
				t.Target.ImageType, BaselineModeOverlay, BaselineFormatISO)
		}
		if t.OverlayPolicy != nil && t.OverlayPolicy.ISO != nil {
			return fmt.Errorf("overlayPolicy.iso requires baseline.source.format %q", BaselineFormatISO)
		}
		return nil
	}
	if t.Target.ImageType != "iso" {
		return fmt.Errorf("baseline.source.format %q requires target.imageType %q (got %q)",
			BaselineFormatISO, "iso", t.Target.ImageType)
	}
	if t.Target.OS != "ubuntu" {
		return fmt.Errorf("baseline.source.format %q is only supported for target.os %q (got %q)",
			BaselineFormatISO, "ubuntu", t.Target.OS)
	}
	if strings.TrimSpace(t.Disk.MaxSize) != "" {
		return fmt.Errorf("disk.maxSize is not supported when baseline.source.format is %q: an installer ISO has no disk to grow",
			BaselineFormatISO)
	}
	// The build runs programs from the ISO as root in a plain chroot, which is not a
	// sandbox, so a downloaded ISO must be authenticated before it is used. A local
	// path is the image owner's responsibility (the checksum is still verified when set).
	if src := t.Baseline.Source; src != nil && strings.TrimSpace(src.URL) != "" && strings.TrimSpace(src.SHA256) == "" {
		return fmt.Errorf("baseline.source.sha256 is required when baseline.source.url is set and the format is %q: "+
			"the build runs programs from the ISO as root, so a downloaded ISO must be checked against the SHA-256 "+
			"published by its vendor (for Ubuntu, the SHA256SUMS file next to the ISO)", BaselineFormatISO)
	}
	if t.SystemConfig.Dkms.Enabled {
		return fmt.Errorf("systemConfig.dkms is not supported when baseline.source.format is %q: "+
			"the installer installs the packages on the target and nothing builds DKMS modules for the new kernel. "+
			"Remove systemConfig.dkms, or supply prebuilt kernel module packages through packageRepositories", BaselineFormatISO)
	}
	// The ISO overlay installs no bootloader: the installer does it on the target, so
	// there is no point at which a post-bootloader command could run.
	if t.HasConfigurationStage(ConfigurationStagePostBootloader) {
		return fmt.Errorf("systemConfig.configurations with stage %q are not supported when baseline.source.format is %q: "+
			"the installer installs the bootloader on the target, not in the overlay. Remove the stage, or run the command in the default stage",
			ConfigurationStagePostBootloader, BaselineFormatISO)
	}
	if t.OverlayPolicy == nil {
		return nil
	}
	if rk := t.OverlayPolicy.ReplaceKernel; rk != nil && strings.TrimSpace(rk.EnableExtraModules) != "" {
		return fmt.Errorf("overlayPolicy.replaceKernel.enableExtraModules is not supported when baseline.source.format is %q: "+
			"the installer builds the initramfs of the installed system, not the overlay", BaselineFormatISO)
	}
	return t.OverlayPolicy.ISO.validate()
}

// validate checks an overlayPolicy.iso block and applies its defaults. A nil
// block is valid and means all defaults.
func (o *OverlayISO) validate() error {
	if o == nil {
		return nil
	}
	o.PackageMode = strings.ToLower(strings.TrimSpace(o.PackageMode))
	if o.PackageMode == "" {
		o.PackageMode = OverlayISOPackageModePool
	}
	if o.PackageMode != OverlayISOPackageModePool {
		return fmt.Errorf("overlayPolicy.iso.packageMode must be %q (got %q)", OverlayISOPackageModePool, o.PackageMode)
	}
	o.LayerName = strings.TrimSpace(o.LayerName)
	if o.LayerName == "" {
		o.LayerName = OverlayISODefaultLayerName
	}
	if !IsValidISOLayerName(o.LayerName) {
		return fmt.Errorf("overlayPolicy.iso.layerName %q must be 1-32 lowercase letters, digits or hyphens and start with a letter or digit (no dots: the installer reads dots in a layer name as stack levels)",
			o.LayerName)
	}
	o.Source = strings.TrimSpace(o.Source)
	if o.Source != "" && !isoSourceIDPattern.MatchString(o.Source) {
		return fmt.Errorf("overlayPolicy.iso.source %q must be the id of an installer source: letters, digits, dots, underscores and hyphens, starting with a letter or digit, at most 64 characters",
			o.Source)
	}
	o.InstallMode = strings.ToLower(strings.TrimSpace(o.InstallMode))
	if o.InstallMode != "" && o.InstallMode != OverlayISOInstallModeInteractive && o.InstallMode != OverlayISOInstallModeUnattended {
		return fmt.Errorf("overlayPolicy.iso.installMode must be %q or %q (got %q)", OverlayISOInstallModeInteractive, OverlayISOInstallModeUnattended, o.InstallMode)
	}
	return nil
}

// ISOInstallMode returns overlayPolicy.iso.installMode: "interactive", "unattended", or ""
// when the template does not set it.
func (t *ImageTemplate) ISOInstallMode() string {
	if t != nil && t.OverlayPolicy != nil && t.OverlayPolicy.ISO != nil {
		return t.OverlayPolicy.ISO.InstallMode
	}
	return ""
}

// ISOSource returns the installer source an ISO overlay is built on, or "" for the
// ISO's default source.
func (t *ImageTemplate) ISOSource() string {
	if t.OverlayPolicy != nil && t.OverlayPolicy.ISO != nil {
		return t.OverlayPolicy.ISO.Source
	}
	return ""
}

// IsValidISOLayerName reports whether name can be the delta layer suffix of an ISO
// overlay: it is joined into file names, so it must be one plain name.
func IsValidISOLayerName(name string) bool { return isoLayerNamePattern.MatchString(name) }

// ISOLayerName returns the delta layer suffix of an ISO overlay, with the default
// applied when the template sets none.
func (t *ImageTemplate) ISOLayerName() string {
	if t.OverlayPolicy != nil && t.OverlayPolicy.ISO != nil && t.OverlayPolicy.ISO.LayerName != "" {
		return t.OverlayPolicy.ISO.LayerName
	}
	return OverlayISODefaultLayerName
}

// validateOverlaySystemConfig rejects systemConfig sections that an overlay build
// cannot apply. Overlay mode layers packages, users, configurations, and
// additional files onto an already-provisioned baseline image; it does not re-run
// the system-provisioning stages that own hostname, network, initramfs, kernel,
// immutability, FDE, and bootloader. Those sections used to pass schema
// validation and then be dropped silently, so a template that set them appeared
// to succeed while producing an image that ignored them. Fail the build up front
// instead, naming every offending section so the user can remove them all in one
// pass. Sections are checked (and reported) in a fixed order for deterministic
// error output.
func (t *ImageTemplate) validateOverlaySystemConfig() error {
	sc := t.SystemConfig

	var offending []string
	// Note: systemConfig.users IS supported in overlay mode — the overlay build
	// provisions them onto the baseline (and stops the build if a requested user
	// already exists in the baseline image). It is intentionally absent here.
	if sc.HostName != "" {
		offending = append(offending, "hostname")
	}
	if !isEmptyNetworkConfig(sc.Network) {
		offending = append(offending, "network")
	}
	if sc.Initramfs.Template != "" {
		offending = append(offending, "initramfs")
	}
	if !isEmptyKernelConfig(sc.Kernel) {
		offending = append(offending, "kernel")
	}
	// Detect immutability via BOTH the YAML "was this section present" marker AND the
	// exported fields: a template built programmatically (not unmarshalled from YAML)
	// sets Enabled / SecureBoot* directly while wasProvided stays false, and overlay
	// mode must reject a requested immutability section either way rather than silently
	// ignoring it.
	if sc.Immutability.wasProvided || sc.Immutability.Enabled ||
		sc.Immutability.SecureBootDBKey != "" || sc.Immutability.SecureBootDBCrt != "" ||
		sc.Immutability.SecureBootDBCer != "" {
		offending = append(offending, "immutability")
	}
	if sc.FDE.Enabled || sc.FDE.PassphraseFile != "" || len(sc.FDE.Partitions) > 0 || sc.FDE.Unlock != "" {
		offending = append(offending, "fde")
	}
	if !isEmptyBootloader(sc.Bootloader) {
		offending = append(offending, "bootloader")
	}
	// Same both-signals detection as immutability above: dkms.enabled/modules/
	// secureBoot set programmatically must still be caught even if wasProvided
	// (a YAML-only marker) is false.
	if sc.Dkms.wasProvided || sc.Dkms.Enabled || len(sc.Dkms.Modules) > 0 || sc.Dkms.SecureBoot.Enabled {
		offending = append(offending, "dkms")
	}
	// These sections are applied by the create-mode configuration step,
	// which an overlay build does not run.
	if len(sc.Provisioning.Scripts) > 0 || sc.Provisioning.BeforeLogin != nil {
		offending = append(offending, "provisioning")
	}
	if !sc.CloudInit.isEmpty() {
		offending = append(offending, "cloudInit")
	}
	if !sc.AptPolicy.isEmpty() {
		offending = append(offending, "aptPolicy")
	}
	if !sc.OEPInstaller.IsEmpty() {
		offending = append(offending, "oepInstaller")
	}

	if len(offending) == 0 {
		return nil
	}

	sections := make([]string, len(offending))
	for i, s := range offending {
		sections[i] = "systemConfig." + s
	}
	return fmt.Errorf("overlay mode does not support the following systemConfig section(s): %s; "+
		"an overlay layers packages, configurations, and additionalFiles onto an existing baseline "+
		"and cannot modify these — remove them from the template",
		strings.Join(sections, ", "))
}

// unixUserNameRe matches a safe account name: it starts with a letter, digit, or
// underscore and then allows letters, digits, underscore, dot, and dash, up to 32
// characters. It deliberately excludes whitespace, path separators, and every
// shell metacharacter. User names are interpolated into commands executed via
// `bash -c` during provisioning, so an unconstrained name (for example
// "root; passwd -d root") would be a command-injection vector; constraining the
// name here also makes the overlay baseline-conflict check reliable, since an
// exact-name comparison cannot then be bypassed by embedding shell syntax.
var unixUserNameRe = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,31}$`)

// isConfinedImagePath reports whether p is a safe absolute in-image path for a
// user's startupScript. configUserStartupScript joins it onto installRoot and
// writes it into the shell field of /etc/passwd, so it must be absolute and
// already canonical (filepath.Clean is a no-op) — otherwise a "../" component
// would let filepath.Join escape installRoot — and it must contain neither ":"
// (the /etc/passwd field delimiter) nor any control character (a newline would
// inject an extra passwd line).
func isConfinedImagePath(p string) bool {
	if !strings.HasPrefix(p, "/") || filepath.Clean(p) != p {
		return false
	}
	for _, r := range p {
		if r == ':' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// validateUsers rejects any systemConfig.users entry whose name — or supplementary
// group name — is not a safe Unix name. It runs in both create and overlay modes
// (users are provisioned by the same code path) as a defense-in-depth guard for
// templates that reach the Go layer without passing JSON-schema validation. Group
// names are interpolated into getent/groupadd/usermod command strings during
// provisioning exactly like the account name, so they need the same constraint;
// placeholder entries (e.g. "<REQUIRED_GROUP>") are skipped here because they are
// also skipped at provisioning time (see collectUserGroups). A user's startupScript
// is rewritten into /etc/passwd from a path joined onto installRoot, so it must be a
// clean, confined in-image path (see isConfinedImagePath).
func (t *ImageTemplate) validateUsers() error {
	var invalidNames, invalidGroups, invalidScripts []string
	for _, u := range t.SystemConfig.Users {
		if !unixUserNameRe.MatchString(u.Name) {
			invalidNames = append(invalidNames, fmt.Sprintf("%q", u.Name))
		}
		for _, g := range u.Groups {
			g = strings.TrimSpace(g)
			if g == "" || (strings.HasPrefix(g, "<") && strings.HasSuffix(g, ">")) {
				continue
			}
			if !unixUserNameRe.MatchString(g) {
				invalidGroups = append(invalidGroups, fmt.Sprintf("%q", g))
			}
		}
		if u.StartupScript != "" && !isConfinedImagePath(u.StartupScript) {
			invalidScripts = append(invalidScripts, fmt.Sprintf("%q", u.StartupScript))
		}
		if u.PasswordMaxAge != nil && *u.PasswordMaxAge < 0 {
			return fmt.Errorf("invalid systemConfig.users entry %q: passwordMaxAge must not be negative "+
				"(0 or omitted means no limit)", u.Name)
		}
		for _, p := range []string{u.Shell, u.Home} {
			if p != "" && (!isConfinedImagePath(p) || strings.ContainsAny(p, " \t")) {
				return fmt.Errorf("invalid systemConfig.users entry %q: shell and home must be clean absolute "+
					"in-image paths without spaces, \":\" or \"..\" (got %q)", u.Name, p)
			}
		}
	}
	if len(invalidNames) > 0 {
		return fmt.Errorf("invalid systemConfig.users name(s) %s: a user name must match %s "+
			"(letters, digits, underscore, dot, dash; first character a letter, digit, or underscore; max 32 characters)",
			strings.Join(invalidNames, ", "), unixUserNameRe.String())
	}
	if len(invalidGroups) > 0 {
		return fmt.Errorf("invalid systemConfig.users group name(s) %s: a group name must match %s "+
			"(letters, digits, underscore, dot, dash; first character a letter, digit, or underscore; max 32 characters)",
			strings.Join(invalidGroups, ", "), unixUserNameRe.String())
	}
	if len(invalidScripts) > 0 {
		return fmt.Errorf("invalid systemConfig.users startupScript path(s) %s: a startup script must be a clean, "+
			"absolute in-image path with no \"..\" traversal and no \":\" or control characters (for example \"/usr/local/bin/startup.sh\")",
			strings.Join(invalidScripts, ", "))
	}
	return nil
}

// Validate enforces that exactly one of Path or URL is set, and that a URL uses
// the https scheme. Plain http is rejected so the baseline is always fetched
// over TLS, matching the https-only policy used for other remote downloads in
// this tool (e.g. RPM packages). Integrity verification of the downloaded image
// is intentionally deferred. Local paths are taken from the host build system
// as-is; https URLs are downloaded before the overlay runs.
func (s *BaselineSource) Validate() error {
	// Normalize by trimming surrounding whitespace and persist it back onto the
	// struct so callers (overlay ingestion) use the same value that was
	// validated. Otherwise a padded path/URL could pass validation here but then
	// fail with a confusing error during copy/download.
	path := strings.TrimSpace(s.Path)
	rawURL := strings.TrimSpace(s.URL)
	s.Path = path
	s.URL = rawURL
	// Normalize the format to lower-case so downstream overlay ingestion compares
	// the declared format against qemu-img's (lower-cased) detected format on equal
	// footing. YAML-loaded templates are already constrained to the lower-case
	// schema enum (raw/qcow2/vhd/vhdx) before this runs, so this primarily
	// normalizes programmatically-built templates, which reach ingestion via
	// Validate() without passing through schema validation.
	s.Format = strings.ToLower(strings.TrimSpace(s.Format))

	// The checksum is only wired up for ISO baselines. Reject it elsewhere rather
	// than accept a value that is then silently never checked.
	s.SHA256 = strings.ToLower(strings.TrimSpace(s.SHA256))
	if s.SHA256 != "" {
		if s.Format != BaselineFormatISO {
			return fmt.Errorf("baseline.source.sha256 is only supported when format is %q", BaselineFormatISO)
		}
		if !sha256HexPattern.MatchString(s.SHA256) {
			return fmt.Errorf("baseline.source.sha256 must be 64 hexadecimal characters")
		}
	}

	// Normalize the optional external base-SBOM path and persist it. It is a local
	// file path only (a URI scheme is rejected); existence is intentionally NOT
	// checked here — an absent or unreadable base SBOM is handled gracefully at
	// SBOM-generation time (delta-only fallback), so it must not fail validation.
	sbomPath := strings.TrimSpace(s.SBOMPath)
	s.SBOMPath = sbomPath
	if sbomPath != "" {
		if parsed, err := url.Parse(sbomPath); err == nil && parsed.Scheme != "" {
			return fmt.Errorf("baseline.source.sbomPath must be a local file path (no URI scheme)")
		}
	}

	switch {
	case path == "" && rawURL == "":
		return fmt.Errorf("baseline.source must set either %q or %q", "path", "url")
	case path != "" && rawURL != "":
		return fmt.Errorf("baseline.source must set only one of %q or %q", "path", "url")
	case path != "":
		// Reject any URI scheme (e.g. http:/, file:/path, file://...). Local
		// paths have no scheme; remote images belong in baseline.source.url.
		if parsed, err := url.Parse(path); err == nil && parsed.Scheme != "" {
			return fmt.Errorf("baseline.source.path must be a local file path; use baseline.source.url for remote images")
		}
	case rawURL != "":
		parsed, err := network.ParseURL(rawURL)
		if err != nil {
			return fmt.Errorf("baseline.source.url is not a valid URL: %v", err)
		}
		if parsed.User != nil {
			return fmt.Errorf("baseline.source.url must not carry credentials in the URL")
		}
		// Require https so the baseline is always fetched over TLS. Plain http
		// offers no integrity or authenticity guarantee for a whole-disk image
		// and is rejected here, consistent with other remote downloads.
		if parsed.Scheme != "https" {
			return fmt.Errorf("baseline.source.url must use https (got %q)", parsed.Scheme)
		}
		// Reject a scheme-only URL like "https://" (no host): it passes the
		// scheme check but would fail later with an opaque download error.
		// Catching it here gives an immediate, clear message.
		if parsed.Host == "" {
			return fmt.Errorf("baseline.source.url must include a host (got %q)", network.RedactURL(rawURL))
		}
	}
	return nil
}

// kernelModulesPattern allowlists overlayPolicy.replaceKernel.enableExtraModules:
// module names and the spaces separating them, nothing else. Each module must
// start with an alphanumeric character or underscore so a leading "-" (e.g.
// "-n") can never be mistaken for an option by a downstream command consuming it.
var kernelModulesPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*( [A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)

// validateKernelPackageName rejects whitespace and shell metacharacters in a
// replaceKernel package name (Package or an AdditionalPackages entry): the name
// seeds the resolver and is passed to the package manager (dpkg/rpm) inside the
// baseline chroot, so a malformed name must never reach a command line. The glob
// wildcards the resolver itself understands (`*`, `?`, `[...]`) are intentionally
// NOT rejected, so a replacement kernel can be specified with the same wildcard
// syntax as any other systemConfig package; the swap logic tolerates a globbed
// name (kernel-family detection is prefix-based and the removal set is derived
// from the resolved concrete packages). A real kernel package name never needs
// the rejected characters.
func validateKernelPackageName(field, name string) error {
	if strings.ContainsAny(name, " \t\r\n\"'`$\\;&|<>(){}!") {
		return fmt.Errorf("%s %q must not contain whitespace or shell metacharacters (glob wildcards *, ?, and [...] are allowed)", field, name)
	}
	return nil
}

func (p *OverlayPolicy) validate() error {
	op := p.PackageOperation
	if op == "" {
		op = OverlayPackageOpAdditiveOnly
	}
	switch op {
	case OverlayPackageOpAdditiveOnly:
		// Additive-only: upgrades of baseline packages stay blocked.
		p.AllowUpgrade = false
	case OverlayPackageOpAdditiveAndUpgrade:
		p.AllowUpgrade = true
	default:
		return fmt.Errorf("overlayPolicy.packageOperation must be %q or %q (got %q)",
			OverlayPackageOpAdditiveOnly, OverlayPackageOpAdditiveAndUpgrade, p.PackageOperation)
	}
	if p.AllowDowngrade && op != OverlayPackageOpAdditiveAndUpgrade {
		return fmt.Errorf("overlayPolicy.allowDowngrade requires packageOperation %q (got %q)",
			OverlayPackageOpAdditiveAndUpgrade, op)
	}
	// Package removal is a strictly more invasive operation than an in-place
	// upgrade, so it is only permitted under additive-and-upgrade. Under
	// additive-only (the default) allowPackageRemoval is rejected rather than
	// silently ignored, so a template that expects removals fails loudly instead
	// of building an image where the conflicting baseline package was left in place.
	if p.AllowPackageRemoval && op != OverlayPackageOpAdditiveAndUpgrade {
		return fmt.Errorf("overlayPolicy.allowPackageRemoval requires packageOperation %q (got %q)",
			OverlayPackageOpAdditiveAndUpgrade, op)
	}
	// A kernel swap installs a new kernel and removes the baseline kernel family, so
	// it is strictly more invasive than an in-place upgrade and — like
	// allowPackageRemoval — is only permitted under additive-and-upgrade. It
	// self-authorizes its kernel-family removals in preflight, so it does NOT also
	// require allowPackageRemoval.
	if p.ReplaceKernel != nil {
		pkg := strings.TrimSpace(p.ReplaceKernel.Package)
		if pkg == "" {
			return fmt.Errorf("overlayPolicy.replaceKernel.package must be set")
		}
		if err := validateKernelPackageName("overlayPolicy.replaceKernel.package", pkg); err != nil {
			return err
		}
		for _, ap := range p.ReplaceKernel.AdditionalPackages {
			ap = strings.TrimSpace(ap)
			if ap == "" {
				return fmt.Errorf("overlayPolicy.replaceKernel.additionalPackages entries must not be empty")
			}
			if err := validateKernelPackageName("overlayPolicy.replaceKernel.additionalPackages", ap); err != nil {
				return err
			}
		}
		// EnableExtraModules is interpolated into the baseline's initramfs-generator
		// command (dracut --add-drivers, or an initramfs-tools modules file entry), so
		// it is validated by allowlist rather than denylist: module names and the
		// spaces separating them are the only content it ever needs.
		if em := p.ReplaceKernel.EnableExtraModules; em != "" && !kernelModulesPattern.MatchString(em) {
			return fmt.Errorf("overlayPolicy.replaceKernel.enableExtraModules %q must contain only module names "+
				"(letters, digits, underscore, dot, dash) separated by spaces", em)
		}
		if op != OverlayPackageOpAdditiveAndUpgrade {
			return fmt.Errorf("overlayPolicy.replaceKernel requires packageOperation %q (got %q)",
				OverlayPackageOpAdditiveAndUpgrade, op)
		}
	}
	cp := p.ConflictPolicy
	if cp == "" {
		cp = OverlayConflictPolicyFail
	}
	if cp != OverlayConflictPolicyFail && cp != OverlayConflictPolicyAllowExplicit {
		return fmt.Errorf("overlayPolicy.conflictPolicy must be %q or %q (got %q)",
			OverlayConflictPolicyFail, OverlayConflictPolicyAllowExplicit, p.ConflictPolicy)
	}
	// kernelCmdline and grubDefault are written verbatim into
	// GRUB_CMDLINE_LINUX="..." / GRUB_DEFAULT="..." assignments in /etc/default/grub,
	// which update-grub/grub-mkconfig then `.`-source (as root) during regeneration.
	// Inside that double-quoted, shell-sourced assignment a double quote prematurely
	// closes it, a newline splits it, a '$' or backtick is expanded /
	// command-substituted (the latter an injection surface running as root at regen
	// time), and a trailing backslash escapes the closing quote (leaving the string
	// unterminated). None are needed by a kernel command line or a GRUB_DEFAULT entry,
	// so all are rejected up front rather than producing a broken or dangerous defaults
	// file.
	const grubValueForbidden = "\"$`\\\n"
	if strings.ContainsAny(p.KernelCmdline, grubValueForbidden) {
		return fmt.Errorf("overlayPolicy.kernelCmdline must not contain a double quote, dollar sign, backtick, backslash, or newline")
	}
	if strings.ContainsAny(p.GrubDefault, grubValueForbidden) {
		return fmt.Errorf("overlayPolicy.grubDefault must not contain a double quote, dollar sign, backtick, backslash, or newline")
	}
	return nil
}

// IsOverlayMode reports whether the template requests overlay-mode baseline.
func (t *ImageTemplate) IsOverlayMode() bool {
	return t.Baseline != nil && t.Baseline.Mode == BaselineModeOverlay
}
