// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"strings"
	"testing"
)

func TestEmbeddedMigrationsAreOrderedAndSchemaQualified(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(ms) == 0 {
		t.Fatal("no embedded migrations")
	}
	for i, m := range ms {
		if m.version != i+1 {
			t.Errorf("migration %d is %s (version %d): versions must run 1, 2, 3, ... with no gaps", i, m.name, m.version)
		}
		if !strings.Contains(m.sql, "{{schema}}") {
			t.Errorf("%s does not name its tables through {{schema}}", m.name)
		}
	}
}

func TestExpandSplicesTheSchema(t *testing.T) {
	s := &Postgres{schema: "ict_test"}
	got := s.expand("SELECT * FROM {{schema}}.users JOIN {{schema}}.build_history USING (owner)")
	if want := "SELECT * FROM ict_test.users JOIN ict_test.build_history USING (owner)"; got != want {
		t.Errorf("expand = %q, want %q", got, want)
	}
}
