-- SPDX-FileCopyrightText: (C) 2026 Intel Corporation
-- SPDX-License-Identifier: Apache-2.0
--
-- 0002: build_records.
--
-- A finished build's meta.json, compose log and archived template, one row per
-- build. Those files are written to the disk of the backend instance that ran
-- the build, and a Kubernetes rollout replaces that instance, so without this
-- table every build older than the current pod lost its log and details. log
-- and template are bytea rather than text: a build log can carry bytes a text
-- column rejects (NUL, invalid UTF-8).

CREATE TABLE IF NOT EXISTS {{schema}}.build_records (
    id        TEXT        PRIMARY KEY
                          REFERENCES {{schema}}.build_history (id)
                          ON DELETE CASCADE,
    meta      JSONB       NOT NULL,
    log       BYTEA       NOT NULL DEFAULT ''::bytea,
    template  BYTEA,
    saved_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE  {{schema}}.build_records IS
    'What a finished build leaves behind for its details view, so it stays viewable after the backend instance that ran it is gone.';
COMMENT ON COLUMN {{schema}}.build_records.meta IS
    'The build''s meta.json: status, command, summary, artifacts, error, executor details and its retry input.';
COMMENT ON COLUMN {{schema}}.build_records.template IS
    'The archived, redacted template the build ran; NULL when it archived none.';
