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

// LoadAndMergeTemplate reads a template, resolves its extends chain, and
// merges it over the OS defaults.
func LoadAndMergeTemplate(templatePath string) (*ImageTemplate, error) {
	return config.LoadAndMergeTemplate(templatePath)
}

// ResolveAndMergeExtendsChain merges leaf over the templates it extends and
// returns the merged template and the chain's file paths.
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

// ValidateUserCredentials checks the users' passwords and SSH keys.
func ValidateUserCredentials(users []UserConfig) error {
	return config.ValidateUserCredentials(users)
}

// ValidateSSHAuthorizedKey checks one authorized_keys line.
func ValidateSSHAuthorizedKey(line string) error {
	return config.ValidateSSHAuthorizedKey(line)
}
