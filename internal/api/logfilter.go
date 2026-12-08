// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"regexp"
	"strings"
)

// The three literals the UI shows in place of the pipeline's own scaffolding.
const (
	displayInfra      = "setting up infra"
	displayUploading  = "uploading image"
	displayInfraFatal = "infrastructure setup failed"
)

// ictLogSignature matches a line emitted by ICT's own logger: a tab-delimited level
// field followed by a `file.go:NNN` source reference. It is the fallback entry
// detector for the legacy (dockerMode: false) pipeline path, which runs the build
// through the cocoon and therefore never emits the `[entrypoint] stage=` markers the
// primary detector keys on. Without it a legacy build would stream an empty log.
//
// The level is wrapped in ANSI colour codes by zap's console encoder — the real bytes
// are "\t\x1b[34mINFO\x1b[0m\t" — so the escapes are matched optionally. They are only
// tolerated here for detection; the displayed line keeps them, exactly as a local CLI
// run prints it.
var ictLogSignature = regexp.MustCompile(
	`\t(?:\x1b\[[0-9;]*m)*(INFO|WARN|WARNING|ERROR|DEBUG)(?:\x1b\[[0-9;]*m)*\t.*\.go:\d+`)

// publishedImagePrefix is the one dispatcher line that reaches the user. It carries the
// location of the finished image — the single thing the operator came for — and is
// required to survive every suppression rule below.
const publishedImagePrefix = "[dispatcher] published image:"

// logPhase is where the filter believes the upstream stream currently is.
type logPhase int

const (
	phaseLogInfra  logPhase = iota // provisioning: everything suppressed
	phaseLogICT                    // ICT build: passed through verbatim
	phaseLogUpload                 // artifact publish: everything suppressed
)

// logDisplayFilter rewrites the raw build console into the log the web UI shows.
//
// It exists because ict-server dispatches builds to a Jenkins worker farm but must not
// present that as the product surface: the raw console carries job URLs, queue items,
// git checkouts of two internal repositories, shared-library resolution, ANSI-hidden
// `ha:////` step blobs and a closing `Finished: SUCCESS`. The user should see
// provisioning collapse to one line, then the ICT build exactly as a local CLI run
// would print it, then the upload collapse to one line, then the image location.
//
// It deliberately runs at the SERVE boundary, not at ingest. The build's line buffer is
// read by DetectPhase, InstallProgress and the farm executor's artifact scraper, all of
// which key on the very lines suppressed here; filtering the buffer itself would
// silently break the progress stepper and the artifact table.
//
// A filter instance is stateful and single-use per SSE connection: the log handler
// replays from line 0 on every new connection, so each connection needs its own
// instance to observe the whole stream in order.
type logDisplayFilter struct {
	phase       logPhase
	announced   bool // emitted displayInfra
	uploadNoted bool // emitted displayUploading
	sawTerminal bool // emitted displayInfraFatal
}

// apply maps one raw upstream line to zero or more display lines.
func (f *logDisplayFilter) apply(raw string) []string {
	line := strings.TrimRight(raw, "\r\n")

	// The image location always survives, in any phase, unmodified. Checked before
	// every other rule so no suppression can swallow it.
	if strings.HasPrefix(strings.TrimSpace(line), publishedImagePrefix) {
		return []string{strings.TrimSpace(line)}
	}

	var out []string
	// The very first upstream line, whatever it is, becomes "setting up infra".
	if !f.announced {
		f.announced = true
		out = append(out, displayInfra)
	}

	// Every other dispatcher line names the farm (worker, job URL, queue item, build
	// number, result) and is dropped outright.
	if strings.HasPrefix(strings.TrimSpace(line), "[dispatcher] ") {
		return out
	}
	if isJenkinsScaffolding(line) {
		return out
	}

	// The Jenkins timestamper prefix is already stripped at ingest, but a legacy
	// path or a replayed on-disk log may still carry it.
	body := jenkinsTimestampPrefix.ReplaceAllString(line, "")

	switch f.phase {
	case phaseLogInfra:
		// Primary entry marker, emitted by our own entrypoint.sh; the signature match
		// is the legacy-path fallback described on ictLogSignature.
		if strings.Contains(body, "[entrypoint] stage=ict-build") {
			f.phase = phaseLogICT
			return out
		}
		if ictLogSignature.MatchString(body) {
			f.phase = phaseLogICT
			return append(out, body) // this line is already ICT output — keep it
		}
		return out

	case phaseLogICT:
		if isUploadBoundary(body) {
			f.phase = phaseLogUpload
			if !f.uploadNoted {
				f.uploadNoted = true
				out = append(out, displayUploading)
			}
			return out
		}
		// entrypoint chatter (stage markers, cwd/cmd/timeout echo, reclaim, chown) is
		// provisioning detail, not build output.
		if strings.Contains(body, "[entrypoint]") {
			return out
		}
		if strings.TrimSpace(body) == "" {
			return out
		}
		return append(out, body)

	default: // phaseLogUpload — only the image location gets through, handled above.
		return out
	}
}

// finish is called once the build reaches a terminal state. It returns a line to append
// when the stream died before ICT ever started, so a failed provisioning attempt shows
// something rather than "setting up infra" followed by silence.
func (f *logDisplayFilter) finish(failed bool) []string {
	if !failed || f.phase != phaseLogInfra || f.sawTerminal {
		return nil
	}
	f.sawTerminal = true
	return []string{displayInfraFatal}
}

// isUploadBoundary reports whether a line marks the handover from building the image to
// publishing it. `ICT build exit code` is the precise marker (entrypoint.sh logs it the
// instant the build process returns); the rest are fallbacks for the legacy path, which
// reaches the publish stage without that line.
func isUploadBoundary(body string) bool {
	switch {
	case strings.Contains(body, "ICT build exit code"),
		strings.Contains(body, "stage=stage-artefacts"),
		strings.Contains(body, "==> Publishing"),
		strings.Contains(body, "artifactory-upload.sh"):
		return true
	}
	return false
}

// isJenkinsScaffolding reports whether a line is pipeline plumbing rather than build
// output. These can interleave at any point, so they are filtered in every phase.
//
// Note `+ `-prefixed shell traces are deliberately NOT matched: a template's
// `configurations:` command may legitimately emit one, and in the sample worker runs
// Jenkins never produces them inside the ICT window.
func isJenkinsScaffolding(line string) bool {
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.Contains(line, "ha:////"): // ANSI-hidden step metadata blobs
		return true
	case strings.HasPrefix(trimmed, "[Pipeline]"):
		return true
	case strings.HasPrefix(trimmed, "Finished:"):
		return true
	}
	return false
}

// sanitiseErr strips references to the build infrastructure out of an error message
// before it reaches the browser. Terminal errors originate from Jenkins HTTP calls and
// routinely embed the controller URL, so surfacing them verbatim would undo the
// filtering above at exactly the moment a user is most likely to screenshot the screen.
func sanitiseErr(msg string) string {
	if strings.TrimSpace(msg) == "" {
		return msg
	}
	out := infraURLPattern.ReplaceAllString(msg, "the build service")
	out = infraNamePattern.ReplaceAllString(out, "build service")
	return out
}

var (
	// jenkinsTimestampPrefix matches the timestamper prefix Jenkins prepends to every
	// console line because the worker pipeline enables the `timestamps()` option.
	jenkinsTimestampPrefix = regexp.MustCompile(`^\[\d{4}-\d{2}-\d{2}T[\d:.]+Z?\]\s`)
	// Any http(s) URL into the Jenkins controller's API: its job, queue, node or
	// crumb pages, whatever host the controller is configured under.
	infraURLPattern = regexp.MustCompile(`https?://[^\s"']*/(job|queue|computer|crumbIssuer)/[^\s"']*`)
	// Bare product/host names that can appear without a URL around them.
	infraNamePattern = regexp.MustCompile(`(?i)\bjenkins\b`)
)
