// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package ictapi

import (
	"net/http"

	"go.uber.org/zap"

	"github.com/open-edge-platform/image-composer-tool/internal/config/version"
	"github.com/open-edge-platform/image-composer-tool/internal/oepinstaller"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/debutils"
	"github.com/open-edge-platform/image-composer-tool/internal/ospackage/rpmutils"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/artifact"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/network"
)

// Logger returns the engine's logger.
func Logger() *zap.SugaredLogger {
	return logger.Logger()
}

// BuildInfo returns the engine's version, commit SHA, and build date, as set
// at link time with -ldflags -X on internal/config/version.
func BuildInfo() (ver, commit, date string) {
	return version.Version, version.CommitSHA, version.BuildDate
}

// NewSecureHTTPClient returns an HTTP client that enforces the engine's TLS
// settings.
func NewSecureHTTPClient() *http.Client {
	return network.NewSecureHTTPClient()
}

// CompareDebianVersions compares two Debian package versions like
// dpkg --compare-versions: negative, zero, or positive.
func CompareDebianVersions(a, b string) (int, error) {
	return debutils.CompareDebianVersions(a, b)
}

// CompareRPMVersions compares two RPM epoch:version-release strings with the
// ordering the engine's RPM resolver uses: negative, zero, or positive. It is
// not a full rpmvercmp. For example, it treats a tilde pre-release as equal to
// its release ("1.0~rc1" and "1.0" compare as zero), where rpm orders the
// pre-release first.
func CompareRPMVersions(a, b string) (int, error) {
	return rpmutils.CompareRPMVersions(a, b)
}

// The environment variables a build reads the OEP Installer token from.
const (
	OEPInstallerTokenEnv     = oepinstaller.TokenEnv
	OEPInstallerTokenFileEnv = oepinstaller.TokenFileEnv
)

// ArtifactType is the kind of a build output file.
type ArtifactType = artifact.Type

// The ArtifactType values ClassifyArtifact returns.
const (
	ArtifactImage   = artifact.TypeImage
	ArtifactSBOM    = artifact.TypeSBOM
	ArtifactUnknown = artifact.TypeUnknown
)

// ClassifyArtifact returns the kind of a build output file, by name.
func ClassifyArtifact(name string) ArtifactType {
	return artifact.Classify(name)
}
