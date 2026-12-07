// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// sseKeepAlive is how long the log stream may stay silent before it sends a
// comment line. A build can go minutes without output (publishing artifacts,
// say), and a proxy or NAT that sees no traffic for that long may drop the
// connection without telling either end. The comment keeps it alive, and lets
// the browser tell a quiet build from a dead connection. A var for tests.
var sseKeepAlive = 15 * time.Second

// handleBuildLogs streams a build's logs as Server-Sent Events. It replays any
// buffered lines, follows new ones until the build finishes, then emits a
// terminal `complete` or `error` event.
//
// This is intentionally outside the generated JSON ServerInterface: oapi-codegen
// does not model text/event-stream responses cleanly, so the log stream stays a
// hand-written handler (registered on the mux in routes()).
func (s *Server) handleBuildLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireOwner(w, r, id) {
		return
	}
	b, ok := s.svc.Build(id)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "build not found")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "NO_STREAM", "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sent := 0
	lastWrite := time.Now()
	lastPhase := ""
	lastInstall := ""
	// One filter per connection: it is stateful and the replay below starts from
	// line 0 every time. It runs here rather than at ingest because DetectPhase and
	// InstallProgress read the unfiltered buffer -- see logfilter.go.
	filter := &logDisplayFilter{}
	emit := func() {
		lines := b.SnapshotLogs()
		if len(lines) == sent {
			// No new lines since the last tick. Phase and install progress are
			// pure functions of the buffered lines, so they cannot have changed
			// either — skip the full-slice rescan (and the flush) entirely. This
			// keeps an idle 300ms tick O(1) instead of O(total log size), which
			// matters for long composes and multiple concurrent SSE clients.
			return
		}
		for ; sent < len(lines); sent++ {
			for _, display := range filter.apply(lines[sent]) {
				sendEvent(w, "log", map[string]string{"message": display})
			}
		}
		// Derive and emit the current build phase (+ install progress) when it
		// changes, so the UI stepper can advance. Best-effort, log-derived.
		phase := service.DetectPhase(lines)
		done, total := service.InstallProgress(lines)
		install := fmt.Sprintf("%d/%d", done, total)
		if phase != lastPhase || install != lastInstall {
			lastPhase, lastInstall = phase, install
			sendEvent(w, "phase", map[string]any{
				"phase":        phase,
				"installDone":  done,
				"installTotal": total,
			})
		}
		flusher.Flush()
		lastWrite = time.Now()
	}

	emit()          // replay buffered history
	flusher.Flush() // establish the stream even if there were no buffered lines yet

	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			emit()
			if time.Since(lastWrite) >= sseKeepAlive {
				fmt.Fprint(w, ": keep-alive\n\n")
				flusher.Flush()
				lastWrite = time.Now()
			}
		case <-b.Done():
			emit() // drain remaining lines
			res := b.Result()
			// A build that died before ICT ever started would otherwise show
			// "setting up infra" followed by silence.
			for _, display := range filter.finish(res.Status != service.StatusSuccess) {
				sendEvent(w, "log", map[string]string{"message": display})
			}
			if res.Status == service.StatusSuccess {
				// Ensure the stepper shows completion.
				sendEvent(w, "phase", map[string]any{"phase": "done"})
				sendEvent(w, "complete", map[string]any{
					"status":    string(service.StatusSuccess),
					"artifacts": fromArtifacts(res.Artifacts),
				})
			} else {
				// Report the real terminal status (failed or cancelled) rather than
				// a hardcoded "failed", so the UI can show the correct badge. Include
				// any partial artifacts (with on-disk location) and a residual-teardown
				// warning so the UI can point the user at manual remediation.
				payload := map[string]any{
					"status":    string(res.Status),
					"message":   sanitiseErr(res.ErrMsg),
					"artifacts": fromArtifacts(res.Artifacts),
				}
				if r := fromResidual(res.Residual); r != nil {
					payload["residual"] = r
				}
				sendEvent(w, "error", payload)
			}
			flusher.Flush()
			return
		}
	}
}

// sendEvent writes one SSE event with a JSON data payload.
func sendEvent(w http.ResponseWriter, event string, data any) {
	payload, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload)
}
