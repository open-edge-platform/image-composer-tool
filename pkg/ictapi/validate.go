// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package ictapi

import (
	"github.com/open-edge-platform/image-composer-tool/internal/config/validate"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/security"
)

// Issue is one template validation finding.
type Issue = validate.Issue

// InputLimits bounds the strings ValidateStructStrings accepts.
type InputLimits = security.Limits

// SeverityError and SeverityWarning are the valid Issue.Severity values.
const (
	SeverityError   = validate.SeverityError
	SeverityWarning = validate.SeverityWarning
)

// ValidateUserTemplateIssues validates a user template, given as JSON, and
// returns every finding.
func ValidateUserTemplateIssues(data []byte) []Issue {
	return validate.ValidateUserTemplateIssues(data)
}

// DefaultInputLimits returns the engine's default string limits.
func DefaultInputLimits() InputLimits {
	return security.DefaultLimits()
}

// ValidateStructStrings checks every string in obj against lim.
func ValidateStructStrings(obj any, lim InputLimits) error {
	return security.ValidateStructStrings(obj, lim)
}
