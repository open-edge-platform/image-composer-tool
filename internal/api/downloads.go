// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// This file holds the file/binary download endpoints. Like the SSE log stream,
// they are outside the generated JSON ServerInterface — oapi-codegen models
// application/yaml, text/plain, and application/octet-stream downloads poorly —
// so they are hand-written handlers registered on the mux in routes().

// handleBuildTemplate serves the build's resolved template — the YAML compose
// returned for its selection — as a download.
func (s *Server) handleBuildTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireOwner(w, r, id) {
		return
	}
	b, ok := s.svc.Build(id)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "build not found")
		return
	}
	path, name, err := b.TemplateFile()
	if err != nil {
		writeServiceError(w, err)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "TEMPLATE_READ", "cannot read template file")
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	if _, err := w.Write(data); err != nil {
		logger.Logger().Warnf("build %s template download: write failed: %v", id, err)
	}
}

// handleBuildLogFile serves the persisted compose log as a download. Available
// once a build has finished (the log file is written at completion).
func (s *Server) handleBuildLogFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireOwner(w, r, id) {
		return
	}
	b, ok := s.svc.Build(id)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "build not found")
		return
	}
	logFile, ok := b.LogFilePath()
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no log file for this build")
		return
	}
	f, err := os.Open(logFile)
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no log file for this build")
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "compose-"+id+".log"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// The same lines the live stream showed: the farm's plumbing stays hidden.
	filter := &logDisplayFilter{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		for _, line := range filter.apply(sc.Text()) {
			_, _ = io.WriteString(w, line+"\n")
		}
	}
	if res := b.Result(); res.Status != "" {
		for _, line := range filter.finish(res.Status != service.StatusSuccess) {
			_, _ = io.WriteString(w, line+"\n")
		}
	}
}

// handleBuildArtifactDownload serves a single build artifact by name as a
// download. The artifact must be in the build's recorded artifact list and
// resolve inside the build's work directory — arbitrary paths are rejected by
// the service. Large files stream chunk-by-chunk rather than buffering.
func (s *Server) handleBuildArtifactDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireOwner(w, r, id) {
		return
	}
	name := r.PathValue("name")
	rc, filename, err := s.svc.OpenArtifact(r.Context(), id, name)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Type", "application/octet-stream")

	// The 200 and any bytes already written can't be retracted once io.Copy has
	// started, so a mid-stream failure (e.g. `sudo -n cat` dying on a misconfigured
	// sudoers rule) necessarily reaches the client as a truncated download. Log
	// both the copy error and the reader's close error — OpenArtifact's reader
	// reports the streaming child's non-zero exit from Close — so operators can
	// tell a truncated transfer from a complete one.
	_, cerr := io.Copy(w, rc)
	if cerr != nil {
		logger.Logger().Warnf("artifact %s/%s: copy to client failed: %v", id, name, cerr)
	}
	if err := rc.Close(); err != nil {
		logger.Logger().Warnf("artifact %s/%s: stream ended in error: %v", id, name, err)
	}
}
