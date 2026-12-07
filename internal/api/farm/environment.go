// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package farm

import (
	"regexp"
	"strings"
)

// environmentMarker prefixes the comment line that names the deployment a build
// was dispatched from. Several deployments (dev-staging, validation-staging,
// production) share one worker pool, and Recover can only tell their builds
// apart by what the worker recorded: the TEMPLATE_YAML parameter. A YAML
// comment rides along in that parameter without changing the template ICT
// builds, so it needs no change to the worker job.
const environmentMarker = "# ict-environment:"

// oepTokenParam is the worker job's password parameter that carries the GitHub
// token for a build's systemConfig.oepInstaller downloads (the worker pipeline
// in farm/ mounts it into the build container as ICT_OEP_INSTALLER_TOKEN_FILE).
const oepTokenParam = "OEP_INSTALLER_TOKEN"

// validEnvironment keeps the name a single token, so the marker line it lands
// on cannot be confused with template content.
var validEnvironment = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidEnvironment reports whether name may be used as a deployment environment.
func ValidEnvironment(name string) bool {
	return validEnvironment.MatchString(name)
}

// stampEnvironment returns doc with a marker line naming env as its first line,
// replacing any marker already there. An empty env returns doc unchanged.
func stampEnvironment(doc, env string) string {
	if env == "" {
		return doc
	}
	return environmentMarker + " " + env + "\n" + stripEnvironment(doc)
}

// stripEnvironment drops every marker line from doc.
func stripEnvironment(doc string) string {
	if !strings.Contains(doc, environmentMarker) {
		return doc
	}
	lines := strings.SplitAfter(doc, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !strings.HasPrefix(line, environmentMarker) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "")
}

// templateEnvironment returns the environment a dispatched template was marked
// with, or "" when it carries no marker (dispatched before marking existed, or
// by a deployment that does not set one).
func templateEnvironment(doc string) string {
	for _, line := range strings.Split(doc, "\n") {
		if rest, ok := strings.CutPrefix(line, environmentMarker); ok {
			return strings.TrimSpace(strings.TrimSuffix(rest, "\r"))
		}
	}
	return ""
}
