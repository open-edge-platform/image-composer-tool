-- SPDX-FileCopyrightText: (C) 2026 Intel Corporation
-- SPDX-License-Identifier: Apache-2.0
--
-- 0001: users and build_history.
--
-- Two tables, one foreign key. users is the identity table: one row per person
-- who has signed in or started a build, keyed by the same `owner` string the
-- auth layer derives from the token (IDSID, else the Entra object id).
-- build_history is one row per build and references the user that started it,
-- so a build can never be attributed to an identity that does not exist, and
-- erasing a user erases their history with them (ON DELETE CASCADE). Renaming
-- an owner key — merging a stray object-id identity into its IDSID, say — is a
-- single UPDATE on users that the FK carries through (ON UPDATE CASCADE).
--
-- Applied by store.Postgres inside one transaction under an advisory lock, so
-- several replicas booting at once cannot race each other. {{schema}} is
-- replaced with the configured, quoted schema name before execution. The
-- IF NOT EXISTS guards are redundant under that runner and are kept so the file
-- is also safe to apply by hand with psql.

CREATE TABLE IF NOT EXISTS {{schema}}.users (
    owner       TEXT        PRIMARY KEY,
    subject     TEXT,
    idsid       TEXT,
    name        TEXT,
    email       TEXT,
    first_seen  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen   TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT users_owner_not_blank CHECK (owner <> '')
);

COMMENT ON TABLE  {{schema}}.users IS
    'Identities that have signed in or started a build; parent of build_history.';
COMMENT ON COLUMN {{schema}}.users.owner IS
    'Attribution key: the Entra enterpriseID (IDSID), or the object id when the tenant emits none. The same string the API filters history by.';
COMMENT ON COLUMN {{schema}}.users.subject IS
    'Entra oid/sub: immutable and opaque. Kept so an identity can be reconciled after its alias changes.';
COMMENT ON COLUMN {{schema}}.users.first_seen IS
    'First sign-in or first build, whichever came first.';

CREATE TABLE IF NOT EXISTS {{schema}}.build_history (
    id          TEXT        PRIMARY KEY,
    owner       TEXT        NOT NULL
                            REFERENCES {{schema}}.users (owner)
                            ON UPDATE CASCADE
                            ON DELETE CASCADE,
    status      TEXT        NOT NULL,
    template    TEXT        NOT NULL DEFAULT '',
    worker      TEXT        NOT NULL DEFAULT '',
    err_msg     TEXT        NOT NULL DEFAULT '',
    summary     JSONB,
    created_at  TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT build_history_id_not_blank CHECK (id <> '')
);

COMMENT ON TABLE  {{schema}}.build_history IS
    'One row per image build, attributed to the user that started it.';
COMMENT ON COLUMN {{schema}}.build_history.id IS
    'Build id as minted by the service (a UUID string); also the per-build directory name on the backend.';
COMMENT ON COLUMN {{schema}}.build_history.status IS
    'not-started | running | cancelling | cancelled | success | failed. A non-terminal value after a restart means the build was interrupted.';
COMMENT ON COLUMN {{schema}}.build_history.worker IS
    'Jenkins worker that ran the build; empty for local-container builds.';
COMMENT ON COLUMN {{schema}}.build_history.summary IS
    'The ComposeSummary the UI labels a row with (vertical, SKU, platform, OS, image type). NULL for a build from a raw YAML template.';

-- Every history query is "this owner's builds, newest first"; the index makes
-- that a range scan rather than a sort over the whole table.
CREATE INDEX IF NOT EXISTS build_history_owner_created_idx
    ON {{schema}}.build_history (owner, created_at DESC);
