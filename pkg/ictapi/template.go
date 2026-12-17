// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Package ictapi is the public surface of the ICT engine for programs built
// outside this module, such as the Web UI. Go does not let another module
// import internal/ packages, so everything such a program needs from the
// engine is exposed here: data types as aliases (new template fields reach
// callers with no change here) and functions as thin wrappers (so the engine
// can refactor behind them). Nothing here adds behavior.
//
// The package is v0: its surface may still change between releases. Callers
// should pin the engine by commit or tag.
package ictapi

import "github.com/open-edge-platform/image-composer-tool/internal/config"

// Template data types.
type (
	ImageTemplate     = config.ImageTemplate
	ImageInfo         = config.ImageInfo
	TargetInfo        = config.TargetInfo
	SystemConfig      = config.SystemConfig
	UserConfig        = config.UserConfig
	PackageRepository = config.PackageRepository
	KernelConfig      = config.KernelConfig
	Dkms              = config.Dkms
	Baseline          = config.Baseline
	BaselineSource    = config.BaselineSource
	OverlayPolicy     = config.OverlayPolicy
	ReplaceKernel     = config.ReplaceKernel
)

const (
	// BaselineModeOverlay is the baseline.mode value for an overlay build.
	BaselineModeOverlay = config.BaselineModeOverlay
	// RedactedValue replaces each secret RedactSensitiveData removes.
	RedactedValue = config.RedactedValue
)

// LoadTemplate reads one template file without resolving extends.
func LoadTemplate(path string, validateFull bool) (*ImageTemplate, error) {
	return config.LoadTemplate(path, validateFull)
}

// SetConfigDir sets the engine's configuration directory: the config/ tree
// whose osv/ subdirectory holds the OS defaults LoadAndMergeTemplate merges
// under a template. It defaults to ./config, relative to the working
// directory, which a program run outside this repository rarely has; point it
// at the config/ directory of the engine checkout it was built from (for
// example a git submodule). Call it once at startup, before loading templates.
func SetConfigDir(dir string) {
	gc := *config.Global()
	gc.ConfigDir = dir
	config.SetGlobal(&gc)
}

// ConfigDir returns the engine's configuration directory as an absolute path.
func ConfigDir() (string, error) {
	return config.ConfigDir()
}

// LoadAndMergeTemplate reads a template, resolves its extends chain, and
// merges it over the OS defaults for its target, read from the configuration
// directory (see SetConfigDir). When those defaults can't be loaded it logs a
// warning and returns the template merged without them, so a wrong
// configuration directory shows up as missing base packages or disk settings
// rather than as an error. Overlay templates (baseline.mode: overlay) never
// take OS defaults.
func LoadAndMergeTemplate(templatePath string) (*ImageTemplate, error) {
	return config.LoadAndMergeTemplate(templatePath)
}

// ResolveAndMergeExtendsChain merges leaf over the templates it extends and
// returns the merged template and the chain's file paths. It applies no OS
// defaults.
func ResolveAndMergeExtendsChain(templatePath string, leaf *ImageTemplate) (*ImageTemplate, []string, error) {
	return config.ResolveAndMergeExtendsChain(templatePath, leaf)
}

// MarshalTemplateYAML renders a template as YAML.
func MarshalTemplateYAML(t *ImageTemplate) ([]byte, error) {
	return config.MarshalTemplateYAML(t)
}

// RedactSensitiveData returns a copy of template with secrets replaced by
// RedactedValue.
func RedactSensitiveData(template *ImageTemplate) *ImageTemplate {
	return config.RedactSensitiveData(template)
}

// HashPasswordForHost hashes a plaintext password in the crypt format the
// built image expects.
func HashPasswordForHost(password string) (string, error) {
	return config.HashPasswordForHost(password)
}

// IsCryptHash reports whether password is already a crypt hash.
func IsCryptHash(password string) bool {
	return config.IsCryptHash(password)
}

// ValidateUserCredentials checks only that every user that needs a credential
// has one: a password or at least one SSH authorized key. It does not check
// what they contain; use ValidateSSHAuthorizedKey for each key line. Only
// inline SSHAuthorizedKeys count, so key files (sshAuthorizedKeysFiles) must
// already be read into them, as LoadAndMergeTemplate does.
func ValidateUserCredentials(users []UserConfig) error {
	return config.ValidateUserCredentials(users)
}

// ValidateSSHAuthorizedKey checks the contents of one authorized_keys line.
func ValidateSSHAuthorizedKey(line string) error {
	return config.ValidateSSHAuthorizedKey(line)
}
