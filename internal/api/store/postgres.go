// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The schema lives in the repository as plain SQL rather than as Go string
// constants so a DBA can read — or apply — it with nothing but psql.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// Config tells Open where the database is.
type Config struct {
	// URL is a libpq connection string or URI, e.g.
	//
	//	postgresql://user:password@host:5432/ict?sslmode=require
	//
	// Anything it omits is read from the standard PG* environment variables
	// (PGHOST, PGPORT, PGUSER, PGPASSWORD, PGDATABASE, PGSSLMODE, ...), exactly
	// as psql does, so an environment that makes psql connect makes the backend
	// connect. It may be empty when those variables carry everything.
	URL string
	// Schema is the PostgreSQL schema the tables live in. It is created if
	// absent; the database itself must already exist. Empty means "ict".
	Schema string
	// ConnectTimeout bounds how long Open keeps retrying the first connection.
	// Zero means 30 seconds: long enough for a database starting alongside this
	// process to come up, short enough that a firewalled port fails visibly.
	ConnectTimeout time.Duration
}

const (
	defaultSchema         = "ict"
	defaultConnectTimeout = 30 * time.Second
	// migrationLockKey is an arbitrary constant handed to pg_advisory_xact_lock
	// so that replicas starting at the same moment take turns applying
	// migrations instead of racing each other's CREATE statements.
	migrationLockKey int64 = 0x1C75AA5
)

// schemaNameRE is deliberately strict. The schema name is spliced into SQL as
// an identifier, and restricting it to lower-case snake_case means the quoted
// and unquoted spellings name the same object — so the schema the backend
// creates is the one an operator finds with `\dn` and reaches with a bare
// `SET search_path`.
var schemaNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Postgres is the history store backed by a PostgreSQL database. It is safe for
// concurrent use; every method takes a connection from the pool and returns it.
type Postgres struct {
	pool   *pgxpool.Pool
	name   string // schema as configured
	schema string // the same, quoted and ready to splice into SQL
	desc   string // user@host:port/db for logs — never the password
}

// Open connects to the database, applies any pending migrations and returns the
// store. The initial connection is retried until Config.ConnectTimeout elapses,
// so a database still starting beside this process is waited for rather than
// crashed on; a database that never answers is reported with the last error,
// which is the one that describes the steady state.
func Open(ctx context.Context, cfg Config) (*Postgres, error) {
	schema := cfg.Schema
	if schema == "" {
		schema = defaultSchema
	}
	if !schemaNameRE.MatchString(schema) {
		return nil, fmt.Errorf("store: schema name %q must be lower-case snake_case", schema)
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("store: database url: %w", err)
	}
	cc := poolCfg.ConnConfig
	desc := fmt.Sprintf("postgresql://%s@%s:%d/%s", cc.User, cc.Host, cc.Port, cc.Database)

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("store: connection pool for %s: %w", desc, err)
	}
	s := &Postgres{pool: pool, name: schema, schema: pgx.Identifier{schema}.Sanitize(), desc: desc}

	timeout := cfg.ConnectTimeout
	if timeout <= 0 {
		timeout = defaultConnectTimeout
	}
	if err := s.waitReady(ctx, timeout); err != nil {
		pool.Close()
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// String describes the connection for logs, without the password.
func (s *Postgres) String() string {
	return fmt.Sprintf("%s (schema %s)", s.desc, s.schema)
}

// Close releases every pooled connection.
func (s *Postgres) Close() { s.pool.Close() }

func (s *Postgres) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("store: %s did not answer within %s: %w", s.desc, timeout, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// expand splices the configured schema into a query. Every statement names its
// tables fully qualified rather than relying on search_path, so the store keeps
// working through a connection pooler that discards session settings.
func (s *Postgres) expand(query string) string {
	return strings.ReplaceAll(query, "{{schema}}", s.schema)
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("store: embedded migrations: %w", err)
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return nil, fmt.Errorf("store: migration %q must be named <version>_<name>.sql", name)
		}
		data, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %s: %w", name, err)
		}
		out = append(out, migration{version: version, name: name, sql: string(data)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// migrate brings the schema up to date. Everything happens in one transaction
// under an advisory lock: either every pending migration applies or none does,
// and a second replica arriving mid-way blocks until the first has finished
// and then finds nothing left to do.
func (s *Postgres) migrate(ctx context.Context) error {
	pending, err := loadMigrations()
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin migration: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op once committed

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		return fmt.Errorf("store: migration lock: %w", err)
	}
	if _, err := tx.Exec(ctx, s.expand(`CREATE SCHEMA IF NOT EXISTS {{schema}}`)); err != nil {
		return fmt.Errorf("store: create schema %s: %w", s.schema, err)
	}
	if _, err := tx.Exec(ctx, s.expand(`
CREATE TABLE IF NOT EXISTS {{schema}}.schema_migrations (
    version    INTEGER     PRIMARY KEY,
    name       TEXT        NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`)); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	rows, err := tx.Query(ctx, s.expand(`SELECT version FROM {{schema}}.schema_migrations`))
	if err != nil {
		return fmt.Errorf("store: read applied migrations: %w", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return fmt.Errorf("store: read applied migrations: %w", err)
	}
	applied := make(map[int]bool, len(versions))
	for _, v := range versions {
		applied[v] = true
	}

	for _, m := range pending {
		if applied[m.version] {
			continue
		}
		// No arguments, so pgx sends this over the simple protocol, which is what
		// lets one file carry several statements.
		if _, err := tx.Exec(ctx, s.expand(m.sql)); err != nil {
			return fmt.Errorf("store: apply migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx,
			s.expand(`INSERT INTO {{schema}}.schema_migrations (version, name) VALUES ($1, $2)`),
			m.version, m.name); err != nil {
			return fmt.Errorf("store: record migration %s: %w", m.name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit migrations: %w", err)
	}
	return nil
}

// SeeUser implements Store. Claims a token did not carry arrive as "" and are
// stored as NULL, and on conflict a NULL never overwrites a value recorded
// earlier — so a later sign-in through a tenant that omits the display name
// does not blank out the one already on file.
func (s *Postgres) SeeUser(ctx context.Context, u User) error {
	if u.Owner == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, s.expand(`
INSERT INTO {{schema}}.users AS u (owner, subject, idsid, name, email)
VALUES ($1, NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''))
ON CONFLICT (owner) DO UPDATE SET
    subject   = COALESCE(EXCLUDED.subject, u.subject),
    idsid     = COALESCE(EXCLUDED.idsid,   u.idsid),
    name      = COALESCE(EXCLUDED.name,    u.name),
    email     = COALESCE(EXCLUDED.email,   u.email),
    last_seen = now()`),
		u.Owner, u.Subject, u.IDSID, u.Name, u.Email)
	if err != nil {
		return fmt.Errorf("store: record sign-in for %s: %w", u.Owner, err)
	}
	return nil
}

// Save implements Store. The owner is written once, on insert; the conflict
// clause leaves it alone so an update can never move a build between users.
func (s *Postgres) Save(ctx context.Context, b Build) error {
	if b.ID == "" {
		return errors.New("store: build has no id")
	}
	if b.Owner == "" {
		return errors.New("store: build has no owner")
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now()
	}
	// NULL rather than an empty string, which jsonb would reject.
	var summary any
	if len(b.Summary) > 0 {
		summary = b.Summary
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: save build %s: %w", b.ID, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op once committed

	// The foreign key requires the owner to exist, and nothing guarantees /me
	// was called first — a script driving the API never loads the UI. A stub row
	// is created here if needed; SeeUser fills in the descriptive columns later.
	if _, err := tx.Exec(ctx,
		s.expand(`INSERT INTO {{schema}}.users (owner) VALUES ($1) ON CONFLICT (owner) DO NOTHING`),
		b.Owner); err != nil {
		return fmt.Errorf("store: ensure user %s: %w", b.Owner, err)
	}
	if _, err := tx.Exec(ctx, s.expand(`
INSERT INTO {{schema}}.build_history
    (id, owner, status, template, worker, err_msg, summary, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (id) DO UPDATE SET
    status     = EXCLUDED.status,
    template   = EXCLUDED.template,
    worker     = EXCLUDED.worker,
    err_msg    = EXCLUDED.err_msg,
    summary    = EXCLUDED.summary,
    updated_at = now()`),
		b.ID, b.Owner, b.Status, b.Template, b.Worker, b.ErrMsg, summary, b.CreatedAt); err != nil {
		return fmt.Errorf("store: save build %s: %w", b.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: save build %s: %w", b.ID, err)
	}
	return nil
}

const selectBuild = `
SELECT id, owner, status, template, worker, err_msg, summary, created_at, updated_at
FROM {{schema}}.build_history`

func scanBuild(row pgx.Row) (Build, error) {
	var b Build
	err := row.Scan(&b.ID, &b.Owner, &b.Status, &b.Template, &b.Worker,
		&b.ErrMsg, &b.Summary, &b.CreatedAt, &b.UpdatedAt)
	return b, err
}

// ListByOwner implements Store.
func (s *Postgres) ListByOwner(ctx context.Context, owner string) ([]Build, error) {
	if owner == "" {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		s.expand(selectBuild+` WHERE owner = $1 ORDER BY created_at DESC LIMIT $2`), owner, ListLimit)
	if err != nil {
		return nil, fmt.Errorf("store: list builds for %s: %w", owner, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Build, error) {
		return scanBuild(row)
	})
	if err != nil {
		return nil, fmt.Errorf("store: list builds for %s: %w", owner, err)
	}
	return out, nil
}

// Get implements Store. The ownership test is part of the WHERE clause rather
// than a comparison made after loading, so there is no path where a caller
// reads the row first and forgets to check.
func (s *Postgres) Get(ctx context.Context, id, owner string) (Build, error) {
	if id == "" || owner == "" {
		return Build{}, ErrNotFound
	}
	b, err := scanBuild(s.pool.QueryRow(ctx,
		s.expand(selectBuild+` WHERE id = $1 AND owner = $2`), id, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return Build{}, ErrNotFound
	}
	if err != nil {
		return Build{}, fmt.Errorf("store: get build %s: %w", id, err)
	}
	return b, nil
}

// Owns implements Store.
func (s *Postgres) Owns(ctx context.Context, id, owner string) (bool, error) {
	if id == "" || owner == "" {
		return false, nil
	}
	var one int
	err := s.pool.QueryRow(ctx,
		s.expand(`SELECT 1 FROM {{schema}}.build_history WHERE id = $1 AND owner = $2`),
		id, owner).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: ownership check for %s: %w", id, err)
	}
	return true, nil
}

// SaveRecord implements Store. The foreign key rejects a record for a build
// with no history row.
func (s *Postgres) SaveRecord(ctx context.Context, r Record) error {
	if r.ID == "" {
		return errors.New("store: record has no id")
	}
	if len(r.Meta) == 0 {
		return errors.New("store: record has no metadata")
	}
	logData := r.Log
	if logData == nil {
		logData = []byte{} // the column is NOT NULL
	}
	if _, err := s.pool.Exec(ctx, s.expand(`
INSERT INTO {{schema}}.build_records (id, meta, log, template, saved_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (id) DO UPDATE SET
    meta     = EXCLUDED.meta,
    log      = EXCLUDED.log,
    template = EXCLUDED.template,
    saved_at = now()`),
		r.ID, r.Meta, logData, r.Template); err != nil {
		return fmt.Errorf("store: save record %s: %w", r.ID, err)
	}
	return nil
}

// GetRecord implements Store. As with Get, ownership is part of the query.
func (s *Postgres) GetRecord(ctx context.Context, id, owner string) (Record, error) {
	if id == "" || owner == "" {
		return Record{}, ErrNotFound
	}
	var r Record
	err := s.pool.QueryRow(ctx, s.expand(`
SELECT r.id, r.meta, r.log, r.template
FROM {{schema}}.build_records r
JOIN {{schema}}.build_history h ON h.id = r.id
WHERE r.id = $1 AND h.owner = $2`), id, owner).Scan(&r.ID, &r.Meta, &r.Log, &r.Template)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("store: get record %s: %w", id, err)
	}
	return r, nil
}
