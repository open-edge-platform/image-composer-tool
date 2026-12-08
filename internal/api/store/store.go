// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

// Package store persists build history and the identities that own it.
//
// The data model is two tables joined by a foreign key. users holds one row per
// identity that has signed in or started a build, keyed by the same owner
// string the auth layer derives from a token. build_history holds one row per
// build and references the user that started it, so a build can never be
// attributed to an identity that does not exist, and erasing a user erases
// their history with them.
//
// History used to be one meta.json per build directory, then a SQLite file
// beside them. Neither could be shared: every replica of the backend saw only
// its own disk, and a Kubernetes rollout started with an empty history panel.
// PostgreSQL is reachable from every replica, and from the Jenkins farm and
// the lab boards should they ever need to write to it directly.
//
// Postgres is the production implementation. Memory exists so the service and
// transport packages can be tested without a database; the conformance tests
// in this package run both against the same assertions.
package store

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when no build has the requested id, and — crucially —
// also when one exists but belongs to somebody else. Callers must not
// distinguish the two: "not yours" and "does not exist" have to look identical
// from outside, or the API becomes an oracle for other people's build IDs.
var ErrNotFound = errors.New("build not found")

// User is one identity, as the auth layer saw it at sign-in. Owner is the key
// everything else hangs off; the rest is descriptive and may be empty when the
// tenant does not emit the claim.
type User struct {
	Owner   string
	Subject string // Entra `oid`/`sub`: immutable and opaque
	IDSID   string // `enterpriseID`: the alias a person recognises
	Name    string
	Email   string
}

// Build is one row of history.
type Build struct {
	ID        string
	Owner     string
	Status    string
	Template  string
	Worker    string
	ErrMsg    string
	Summary   []byte // ComposeSummary as JSON, opaque here
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ListLimit is how many builds ListByOwner returns: the owner's most recent.
const ListLimit = 10

// Record is what a finished build leaves behind for its details view: its
// meta.json document, compose log and archived template. Kept in the database
// because the files live on the disk of the backend instance that ran the build,
// and a rollout replaces that instance.
type Record struct {
	ID       string
	Meta     []byte // meta.json, opaque here
	Log      []byte
	Template []byte // nil when the build archived no template
}

// Store is the history persistence contract the service and transport layers
// program against.
//
// There is deliberately no ListAll: an endpoint that could return every build
// is one refactor away from being reachable without the owner argument, and the
// filtering guarantee would go with it.
type Store interface {
	// SeeUser records that an identity signed in, creating its row or refreshing
	// the descriptive fields and last-seen time. Purely informational — nothing
	// reads it to make a decision, so an unknown owner is never a reason to
	// refuse a request.
	SeeUser(ctx context.Context, u User) error
	// Save inserts or updates a build. The owner is written once, on insert: a
	// later update must never be able to move a build to a different owner.
	Save(ctx context.Context, b Build) error
	// ListByOwner returns one owner's ListLimit most recent builds, newest
	// first. An empty owner returns nothing.
	ListByOwner(ctx context.Context, owner string) ([]Build, error)
	// Get returns a build only if owner owns it, and ErrNotFound otherwise.
	Get(ctx context.Context, id, owner string) (Build, error)
	// Owns reports whether owner started the build with this id.
	Owns(ctx context.Context, id, owner string) (bool, error)
	// SaveRecord stores a finished build's record, replacing any earlier one. The
	// build must already have a history row.
	SaveRecord(ctx context.Context, r Record) error
	// GetRecord returns a build's record only if owner owns the build, and
	// ErrNotFound otherwise, including when the build has no record.
	GetRecord(ctx context.Context, id, owner string) (Record, error)
	// Close releases whatever the implementation holds open.
	Close()
}
