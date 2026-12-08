// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// Memory is a Store that keeps everything in process memory. It exists so the
// service and transport packages can be tested without a database; nothing it
// holds survives the process. The conformance tests run it against the same
// assertions as Postgres, so the two cannot drift apart unnoticed.
type Memory struct {
	mu      sync.Mutex
	users   map[string]User
	builds  map[string]Build
	records map[string]Record
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{users: make(map[string]User), builds: make(map[string]Build), records: make(map[string]Record)}
}

// Close implements Store.
func (m *Memory) Close() {}

// SeeUser implements Store.
func (m *Memory) SeeUser(_ context.Context, u User) error {
	if u.Owner == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seeUserLocked(u)
	return nil
}

// seeUserLocked mirrors the Postgres COALESCE semantics: a blank claim never
// overwrites a value recorded earlier.
func (m *Memory) seeUserLocked(u User) {
	cur := m.users[u.Owner]
	cur.Owner = u.Owner
	if u.Subject != "" {
		cur.Subject = u.Subject
	}
	if u.IDSID != "" {
		cur.IDSID = u.IDSID
	}
	if u.Name != "" {
		cur.Name = u.Name
	}
	if u.Email != "" {
		cur.Email = u.Email
	}
	m.users[u.Owner] = cur
}

// Save implements Store.
func (m *Memory) Save(_ context.Context, b Build) error {
	if b.ID == "" {
		return errors.New("store: build has no id")
	}
	if b.Owner == "" {
		return errors.New("store: build has no owner")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Same as the foreign key: a build implies its user.
	m.seeUserLocked(User{Owner: b.Owner})

	now := time.Now()
	if cur, ok := m.builds[b.ID]; ok {
		b.Owner = cur.Owner // an update never reassigns ownership
		b.CreatedAt = cur.CreatedAt
	} else if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	b.Summary = append([]byte(nil), b.Summary...)
	m.builds[b.ID] = b
	return nil
}

// ListByOwner implements Store.
func (m *Memory) ListByOwner(_ context.Context, owner string) ([]Build, error) {
	if owner == "" {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Build
	for _, b := range m.builds {
		if b.Owner == owner {
			b.Summary = append([]byte(nil), b.Summary...)
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > ListLimit {
		out = out[:ListLimit]
	}
	return out, nil
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, id, owner string) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.builds[id]
	if !ok || owner == "" || b.Owner != owner {
		return Build{}, ErrNotFound
	}
	b.Summary = append([]byte(nil), b.Summary...)
	return b, nil
}

// Owns implements Store.
func (m *Memory) Owns(ctx context.Context, id, owner string) (bool, error) {
	_, err := m.Get(ctx, id, owner)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SaveRecord implements Store.
func (m *Memory) SaveRecord(_ context.Context, r Record) error {
	if r.ID == "" {
		return errors.New("store: record has no id")
	}
	if len(r.Meta) == 0 {
		return errors.New("store: record has no metadata")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Same as the foreign key: a record needs its build.
	if _, ok := m.builds[r.ID]; !ok {
		return errors.New("store: record for a build with no history row")
	}
	m.records[r.ID] = copyRecord(r)
	return nil
}

// GetRecord implements Store.
func (m *Memory) GetRecord(_ context.Context, id, owner string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.builds[id]
	if !ok || owner == "" || b.Owner != owner {
		return Record{}, ErrNotFound
	}
	r, ok := m.records[id]
	if !ok {
		return Record{}, ErrNotFound
	}
	return copyRecord(r), nil
}

func copyRecord(r Record) Record {
	r.Meta = append([]byte(nil), r.Meta...)
	r.Log = append([]byte(nil), r.Log...)
	if r.Template != nil {
		r.Template = append([]byte(nil), r.Template...)
	}
	return r
}

// Users returns a snapshot of every recorded identity. Test-only introspection;
// the production interface has no way to enumerate users.
func (m *Memory) Users() []User {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]User, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Owner < out[j].Owner })
	return out
}
