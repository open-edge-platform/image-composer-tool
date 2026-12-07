// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/open-edge-platform/image-composer-tool/internal/api/store"
	"github.com/open-edge-platform/image-composer-tool/internal/utils/logger"
)

// record mirrors a build into the history store.
//
// It runs alongside writeMeta rather than replacing it: meta.json stays the
// per-build detail record (it holds the log path and artifact list that the
// download routes resolve), while the table is the queryable index that answers
// "which builds are this person's" without reading every file on disk.
//
// Failures are logged and swallowed. History is a convenience; losing a row must
// never fail a build that is otherwise running fine.
func (s *Service) record(b *build) {
	if s.cfg.Store == nil || b == nil || b.Owner == "" {
		return
	}
	res := b.snapshot()

	var summary []byte
	if b.Summary != nil {
		if data, err := json.Marshal(b.Summary); err == nil {
			summary = data
		}
	}

	err := s.cfg.Store.Save(context.Background(), store.Build{
		ID:        b.ID,
		Owner:     b.Owner,
		Status:    string(res.Status),
		Template:  b.Template,
		Worker:    b.snapshotMeta()["worker"],
		ErrMsg:    res.ErrMsg,
		Summary:   summary,
		CreatedAt: b.CreatedAt,
	})
	if err != nil {
		logger.Logger().Warnf("history: could not record build %s: %v", b.ID, err)
	}
}

// owns reports whether owner started the build with this id.
//
// The in-memory tracker is consulted first because a build that started moments
// ago is authoritative there; the store answers for anything older. A build with
// no owner at all is owned by nobody — not by everybody — so it fails closed.
//
// Every read of a past build checks ownership first, so this is also where a
// build that ran on an earlier backend instance gets its files restored from
// the store (see restoreFromStore).
func (s *Service) owns(id, owner string) bool {
	if id == "" || owner == "" {
		return false
	}
	if b, ok := s.tracker.get(id); ok {
		return b.Owner == owner
	}
	if s.cfg.Store != nil {
		ok, err := s.cfg.Store.Owns(context.Background(), id, owner)
		if err != nil {
			// A store that cannot answer must not be read as "yes".
			logger.Logger().Warnf("history: ownership check failed for %s: %v", id, err)
			return false
		}
		if ok {
			s.restoreFromStore(id, owner)
		}
		return ok
	}
	// Without a store, only the live record can establish ownership. Anything
	// reconstructed from disk is unattributable, so it stays hidden.
	return false
}

// historyFromStore returns one owner's rows from the table, newest first.
func (s *Service) historyFromStore(owner string) []HistoryItem {
	if s.cfg.Store == nil || owner == "" {
		return nil
	}
	rows, err := s.cfg.Store.ListByOwner(context.Background(), owner)
	if err != nil {
		logger.Logger().Warnf("history: could not list builds for %s: %v", owner, err)
		return nil
	}
	items := make([]HistoryItem, 0, len(rows))
	for _, r := range rows {
		var summary *ComposeSummary
		if len(r.Summary) > 0 {
			var cs ComposeSummary
			if err := json.Unmarshal(r.Summary, &cs); err == nil {
				summary = &cs
			}
		}
		// A row still marked non-terminal belongs to a build the previous process
		// was running: report it as interrupted rather than as live.
		status, _ := reconcileInterrupted(BuildStatus(r.Status), r.ErrMsg)
		items = append(items, HistoryItem{
			ID:        r.ID,
			Status:    status,
			Template:  r.Template,
			CreatedAt: r.CreatedAt,
			Summary:   summary,
			Worker:    r.Worker,
		})
	}
	return items
}

// OwnsBuild reports whether owner started this build. Exported for the routes
// registered directly on the mux (log stream, template, log file, artifact
// download), which have no generated ownership check to inherit.
func (s *Service) OwnsBuild(id, owner string) bool { return s.owns(id, owner) }

// recordFinished is a build's terminal hook: it updates the history row and
// stores the record that keeps the build viewable after this instance is gone.
func (s *Service) recordFinished(b *build) {
	s.record(b)
	s.saveRecord(b)
}

// saveRecord copies a finished build's meta.json, compose log and archived
// template into the store. Those files live on this instance's disk, which a
// rollout replaces; without the copy, every build older than the current pod
// loses its log and details. Failures are logged and swallowed, like record.
func (s *Service) saveRecord(b *build) {
	if s.cfg.Store == nil || b == nil || b.Owner == "" || b.RootDir == "" {
		return
	}
	meta, err := os.ReadFile(metaPath(b.RootDir))
	if err != nil {
		logger.Logger().Warnf("history: could not read meta.json of build %s: %v", b.ID, err)
		return
	}
	r := store.Record{ID: b.ID, Meta: meta}
	if logFile := b.snapshot().LogFile; logFile != "" {
		r.Log, _ = os.ReadFile(logFile) //nolint:errcheck // a missing log is stored as empty
	}
	if data, err := os.ReadFile(resolvedTemplatePath(b.RootDir)); err == nil {
		r.Template = data
	}
	if err := s.cfg.Store.SaveRecord(context.Background(), r); err != nil {
		logger.Logger().Warnf("history: could not store the record of build %s: %v", b.ID, err)
	}
}

// restoreFromStore writes a past build's files back under this instance's
// builds directory from its stored record, so its details, log and template are
// served like any other build's. A no-op when the files are already here or the
// build has no record (it finished before records were kept).
func (s *Service) restoreFromStore(id, owner string) {
	// The id becomes a directory name; only a canonical UUID, as StartBuild mints, may.
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return
	}
	rootDir := filepath.Join(s.buildsRoot(), id)
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	if fileExists(metaPath(rootDir)) {
		return
	}
	rec, err := s.cfg.Store.GetRecord(context.Background(), id, owner)
	if errors.Is(err, store.ErrNotFound) {
		s.recoverFromExecutor(id, owner, rootDir)
		return
	}
	if err != nil {
		logger.Logger().Warnf("history: could not load the record of build %s: %v", id, err)
		return
	}
	var m buildMeta
	if err := json.Unmarshal(rec.Meta, &m); err != nil || m.ID != id {
		logger.Logger().Warnf("history: the stored record of build %s is unreadable", id)
		return
	}
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		logger.Logger().Warnf("history: could not restore build %s: %v", id, err)
		return
	}
	if rec.Template != nil {
		if err := writeFileAtomic(resolvedTemplatePath(rootDir), rec.Template, 0o600); err != nil {
			logger.Logger().Warnf("history: could not restore the template of build %s: %v", id, err)
			return
		}
	}
	// The stored path is the old instance's; point at the restored copy instead.
	m.LogFile = ""
	if len(rec.Log) > 0 {
		logPath := filepath.Join(rootDir, "compose.log")
		if err := writeFileAtomic(logPath, rec.Log, 0o600); err != nil {
			logger.Logger().Warnf("history: could not restore the log of build %s: %v", id, err)
			return
		}
		m.LogFile = logPath
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	// Written last: getBuild treats meta.json as the build being present.
	if err := writeFileAtomic(metaPath(rootDir), data, 0o600); err != nil {
		logger.Logger().Warnf("history: could not restore build %s: %v", id, err)
	}
}

// recoverTimeout bounds reading a past build back from where it ran, which
// happens inside the request that first opens it.
const recoverTimeout = 60 * time.Second

// recoverFromExecutor reads a past build back from where it ran when the store
// has no record of it (it finished before records were kept, or a rollout cut
// it off), writes it here and stores it, so it is fetched only once.
func (s *Service) recoverFromExecutor(id, owner, rootDir string) {
	rec, ok := s.cfg.Executor.(Recoverer)
	if !ok {
		return
	}
	row, err := s.cfg.Store.Get(context.Background(), id, owner)
	if err != nil || row.Worker == "" {
		return
	}
	var summary *ComposeSummary
	if len(row.Summary) > 0 {
		var cs ComposeSummary
		if json.Unmarshal(row.Summary, &cs) == nil {
			summary = &cs
		}
	}
	imageName := ""
	if summary != nil {
		imageName = summary.ImageName
	}
	ctx, cancel := context.WithTimeout(context.Background(), recoverTimeout)
	defer cancel()
	r, err := rec.Recover(ctx, row.Worker, row.CreatedAt, imageName)
	if err != nil {
		if !errors.Is(err, ErrStillRunning) {
			logger.Logger().Warnf("history: could not recover build %s from %s: %v", id, row.Worker, err)
		}
		return
	}
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		logger.Logger().Warnf("history: could not recover build %s: %v", id, err)
		return
	}
	done := make(chan struct{})
	close(done)
	b := &build{
		ID:        id,
		RootDir:   rootDir,
		WorkDir:   filepath.Join(rootDir, "work"),
		CacheDir:  filepath.Join(rootDir, "cache"),
		Template:  row.Template,
		Summary:   summary,
		CreatedAt: row.CreatedAt,
		Owner:     row.Owner,
		status:    r.Status,
		artifacts: r.Artifacts,
		errMsg:    r.ErrMsg,
		logLines:  r.Log,
		meta:      r.Meta,
		done:      done,
	}
	b.persist()
	s.recordFinished(b)
}

// buildFromHistory stands in for a build that has a history row but neither
// files here nor a stored record: one that finished before records were kept,
// or one still running on another instance. It carries what the row knows, so
// the details view shows the real status instead of failing.
func (s *Service) buildFromHistory(id, owner string) (*build, bool) {
	if s.cfg.Store == nil {
		return nil, false
	}
	row, err := s.cfg.Store.Get(context.Background(), id, owner)
	if err != nil {
		return nil, false
	}
	var summary *ComposeSummary
	if len(row.Summary) > 0 {
		var cs ComposeSummary
		if json.Unmarshal(row.Summary, &cs) == nil {
			summary = &cs
		}
	}
	status, errMsg := reconcileInterrupted(BuildStatus(row.Status), row.ErrMsg)
	done := make(chan struct{})
	close(done)
	b := &build{
		ID:        row.ID,
		Template:  row.Template,
		Summary:   summary,
		CreatedAt: row.CreatedAt,
		Owner:     row.Owner,
		status:    status,
		errMsg:    errMsg,
		done:      done,
	}
	if row.Worker != "" {
		b.putMeta("worker", row.Worker)
	}
	return b, true
}
