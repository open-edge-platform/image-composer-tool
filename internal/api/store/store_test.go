// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// runConformance is the behaviour every Store must exhibit. Memory runs it on
// every `go test`; Postgres runs it whenever a database is reachable. Keeping
// one suite is what stops the test double from quietly diverging from the
// implementation the tests are standing in for.
//
// ids are prefixed so the same suite can run against a shared database without
// one subtest tripping over another's rows.
func runConformance(t *testing.T, s Store) {
	ctx := context.Background()

	t.Run("OwnerIsolation", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "iso-1", Owner: "alice", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(ctx, Build{ID: "iso-2", Owner: "bob", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		a, err := s.ListByOwner(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != 1 || a[0].ID != "iso-1" {
			t.Fatalf("alice saw %+v", a)
		}
		if _, err := s.Get(ctx, "iso-2", "alice"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("alice could read bob's build: %v", err)
		}
		if ok, _ := s.Owns(ctx, "iso-2", "alice"); ok {
			t.Fatal("alice owns bob's build")
		}
	})

	t.Run("UpdateCannotReassignOwner", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "own-1", Owner: "bob", Status: "running", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		// A later Save carrying a different owner updates the row but not its owner.
		if err := s.Save(ctx, Build{ID: "own-1", Owner: "alice", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if ok, _ := s.Owns(ctx, "own-1", "alice"); ok {
			t.Fatal("ownership was reassigned by an update")
		}
		got, err := s.Get(ctx, "own-1", "bob")
		if err != nil {
			t.Fatalf("bob lost his build: %v", err)
		}
		if got.Status != "success" {
			t.Fatalf("status = %q, want the update to have applied", got.Status)
		}
	})

	t.Run("EmptyOwnerOwnsNothing", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "anon-1", Owner: "", Status: "success"}); err == nil {
			t.Fatal("a build with no owner was accepted")
		}
		if err := s.Save(ctx, Build{ID: "", Owner: "alice", Status: "success"}); err == nil {
			t.Fatal("a build with no id was accepted")
		}
		if got, _ := s.ListByOwner(ctx, ""); len(got) != 0 {
			t.Fatalf("empty owner listed %d builds", len(got))
		}
		if ok, _ := s.Owns(ctx, "iso-1", ""); ok {
			t.Fatal("empty owner owns a build")
		}
		if _, err := s.Get(ctx, "iso-1", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("empty owner read a build: %v", err)
		}
	})

	t.Run("NewestFirst", func(t *testing.T) {
		base := time.Now().Add(-time.Hour)
		for i, id := range []string{"ord-old", "ord-mid", "ord-new"} {
			if err := s.Save(ctx, Build{ID: id, Owner: "carol", Status: "success",
				CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.ListByOwner(ctx, "carol")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"ord-new", "ord-mid", "ord-old"}
		if len(got) != len(want) {
			t.Fatalf("got %d builds, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i].ID != want[i] {
				t.Fatalf("order = %v, want %v", ids(got), want)
			}
		}
	})

	t.Run("OnlyTheMostRecent", func(t *testing.T) {
		base := time.Now().Add(-time.Hour)
		for i := 0; i < ListLimit+2; i++ {
			if err := s.Save(ctx, Build{ID: fmt.Sprintf("lim-%02d", i), Owner: "gina", Status: "success",
				CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.ListByOwner(ctx, "gina")
		if err != nil {
			t.Fatal(err)
		}
		newest, oldestKept := fmt.Sprintf("lim-%02d", ListLimit+1), "lim-02"
		if len(got) != ListLimit || got[0].ID != newest || got[len(got)-1].ID != oldestKept {
			t.Fatalf("got %v, want the %d newest, %s to %s", ids(got), ListLimit, newest, oldestKept)
		}
	})

	t.Run("SummaryRoundTrip", func(t *testing.T) {
		in := []byte(`{"vertical":"fed-aero","sku":"generic","platform":"ptl","os":"ubuntu24","imageType":"raw"}`)
		if err := s.Save(ctx, Build{ID: "sum-1", Owner: "dave", Status: "success", Summary: in, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, "sum-1", "dave")
		if err != nil {
			t.Fatal(err)
		}
		// jsonb normalises key order and whitespace, so compare the values rather
		// than the bytes.
		var want, have map[string]any
		if err := json.Unmarshal(in, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(got.Summary, &have); err != nil {
			t.Fatalf("summary came back as %q: %v", got.Summary, err)
		}
		if !reflect.DeepEqual(want, have) {
			t.Fatalf("summary = %v, want %v", have, want)
		}

		// A build with no summary must come back with none, not with "" or "null".
		if err := s.Save(ctx, Build{ID: "sum-2", Owner: "dave", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, "sum-2", "dave"); len(got.Summary) != 0 {
			t.Fatalf("empty summary came back as %q", got.Summary)
		}
	})

	t.Run("TimestampsSurvive", func(t *testing.T) {
		created := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		if err := s.Save(ctx, Build{ID: "ts-1", Owner: "erin", Status: "success", CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, "ts-1", "erin")
		if err != nil {
			t.Fatal(err)
		}
		if !got.CreatedAt.Equal(created) {
			t.Fatalf("created_at = %v, want %v", got.CreatedAt, created)
		}
		if got.UpdatedAt.IsZero() {
			t.Fatal("updated_at was not set")
		}
	})

	t.Run("SeeUserIsIdempotent", func(t *testing.T) {
		if err := s.SeeUser(ctx, User{}); err != nil {
			t.Fatalf("anonymous sign-in should be ignored, got %v", err)
		}
		u := User{Owner: "frank", Subject: "oid-frank", IDSID: "frank", Name: "Frank F", Email: "frank@example.com"}
		for i := 0; i < 2; i++ {
			if err := s.SeeUser(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
		// A token that omits claims must not blank what an earlier one recorded.
		if err := s.SeeUser(ctx, User{Owner: "frank"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("RecordRoundTrip", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "rec-1", Owner: "gina", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetRecord(ctx, "rec-1", "gina"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a build with no record must report ErrNotFound, got %v", err)
		}
		in := Record{ID: "rec-1", Meta: []byte(`{"id":"rec-1","status":"success"}`),
			Log: []byte("line 1\x00\nline 2\xff"), Template: []byte("image:\n  name: x\n")}
		if err := s.SaveRecord(ctx, in); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetRecord(ctx, "rec-1", "gina")
		if err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal(got.Meta, &meta); err != nil || meta["status"] != "success" {
			t.Fatalf("meta came back as %q (%v)", got.Meta, err)
		}
		if string(got.Log) != string(in.Log) || string(got.Template) != string(in.Template) {
			t.Fatalf("record came back as log %q, template %q", got.Log, got.Template)
		}
		if _, err := s.GetRecord(ctx, "rec-1", "hank"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("hank could read gina's record: %v", err)
		}

		// Saving again replaces the record; a missing template comes back nil.
		if err := s.SaveRecord(ctx, Record{ID: "rec-1", Meta: []byte(`{"id":"rec-1","status":"failed"}`)}); err != nil {
			t.Fatal(err)
		}
		got, err = s.GetRecord(ctx, "rec-1", "gina")
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Log) != 0 || got.Template != nil {
			t.Fatalf("replaced record kept log %q, template %q", got.Log, got.Template)
		}
	})

	t.Run("RecordNeedsBuild", func(t *testing.T) {
		if err := s.SaveRecord(ctx, Record{ID: "rec-orphan", Meta: []byte(`{}`)}); err == nil {
			t.Fatal("saved a record for a build with no history row")
		}
	})
}

func ids(bs []Build) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.ID
	}
	return out
}

func TestMemoryConformance(t *testing.T) {
	m := NewMemory()
	runConformance(t, m)

	// The in-memory double mirrors the foreign key: saving a build implies its
	// user, and a sign-in with blank claims keeps what was recorded before.
	var frank *User
	for _, u := range m.Users() {
		if u.Owner == "frank" {
			u := u
			frank = &u
		}
	}
	if frank == nil || frank.Name != "Frank F" || frank.Subject != "oid-frank" {
		t.Fatalf("frank = %+v, want the full identity retained", frank)
	}
	seen := map[string]bool{}
	for _, u := range m.Users() {
		seen[u.Owner] = true
	}
	for _, owner := range []string{"alice", "bob", "carol", "dave", "erin"} {
		if !seen[owner] {
			t.Errorf("saving a build for %s did not create the user", owner)
		}
	}
}

// openTestPostgres connects to the database named by ICT_TEST_DATABASE_URL and
// gives the test its own schema, dropped again at the end, so runs neither see
// each other's rows nor leave any behind. Skips when the variable is unset:
// the unit-test run has to pass on a machine with no database at all.
func openTestPostgres(t *testing.T) *Postgres {
	t.Helper()
	url := os.Getenv("ICT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ICT_TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	schema := fmt.Sprintf("ict_test_%d", time.Now().UnixNano())
	s, err := Open(context.Background(), Config{URL: url, Schema: schema, ConnectTimeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("open %s: %v", url, err)
	}
	t.Cleanup(func() {
		_, err := s.pool.Exec(context.Background(), s.expand(`DROP SCHEMA {{schema}} CASCADE`))
		if err != nil {
			t.Errorf("drop test schema: %v", err)
		}
		s.Close()
	})
	return s
}

func TestPostgresConformance(t *testing.T) {
	runConformance(t, openTestPostgres(t))
}

// The properties the two-table design exists for, checked against the real
// constraints rather than the Go code that is supposed to honour them.
func TestPostgresSchema(t *testing.T) {
	s := openTestPostgres(t)
	ctx := context.Background()

	t.Run("MigrationsRecorded", func(t *testing.T) {
		var n int
		if err := s.pool.QueryRow(ctx, s.expand(`SELECT count(*) FROM {{schema}}.schema_migrations`)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n < 1 {
			t.Fatal("no migration recorded")
		}
		// Opening again must be a no-op, not a failure: every replica does it.
		again, err := Open(ctx, Config{URL: os.Getenv("ICT_TEST_DATABASE_URL"), Schema: s.name})
		if err != nil {
			t.Fatalf("second Open on a migrated schema: %v", err)
		}
		again.Close()
	})

	t.Run("BuildRequiresExistingUser", func(t *testing.T) {
		_, err := s.pool.Exec(ctx, s.expand(`
INSERT INTO {{schema}}.build_history (id, owner, status, created_at)
VALUES ('fk-1', 'nobody-has-signed-in-as-this', 'success', now())`))
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("insert with unknown owner: err = %v, want foreign_key_violation (23503)", err)
		}
	})

	t.Run("SaveCreatesUserThenSeeUserFillsItIn", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "fk-2", Owner: "grace", Status: "running", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		var name *string
		if err := s.pool.QueryRow(ctx, s.expand(`SELECT name FROM {{schema}}.users WHERE owner = 'grace'`)).Scan(&name); err != nil {
			t.Fatalf("user row was not created by Save: %v", err)
		}
		if name != nil {
			t.Fatalf("stub user has name %q, want NULL", *name)
		}
		if err := s.SeeUser(ctx, User{Owner: "grace", Subject: "oid-grace", Name: "Grace H", Email: "grace@example.com"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SeeUser(ctx, User{Owner: "grace"}); err != nil { // blank claims
			t.Fatal(err)
		}
		var subject, gotName, email string
		if err := s.pool.QueryRow(ctx, s.expand(`SELECT subject, name, email FROM {{schema}}.users WHERE owner = 'grace'`)).
			Scan(&subject, &gotName, &email); err != nil {
			t.Fatal(err)
		}
		if subject != "oid-grace" || gotName != "Grace H" || email != "grace@example.com" {
			t.Fatalf("user = %q/%q/%q, want the recorded claims kept", subject, gotName, email)
		}
	})

	t.Run("DeletingUserCascades", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "fk-3", Owner: "heidi", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, s.expand(`DELETE FROM {{schema}}.users WHERE owner = 'heidi'`)); err != nil {
			t.Fatal(err)
		}
		if ok, _ := s.Owns(ctx, "fk-3", "heidi"); ok {
			t.Fatal("build survived the deletion of its owner")
		}
	})

	t.Run("RenamingOwnerCascades", func(t *testing.T) {
		if err := s.Save(ctx, Build{ID: "fk-4", Owner: "oid-ivan", Status: "success", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, s.expand(`UPDATE {{schema}}.users SET owner = 'ivan' WHERE owner = 'oid-ivan'`)); err != nil {
			t.Fatal(err)
		}
		if ok, _ := s.Owns(ctx, "fk-4", "ivan"); !ok {
			t.Fatal("build did not follow its owner's rename")
		}
	})
}

func TestSchemaNameIsValidated(t *testing.T) {
	for _, bad := range []string{"Ict", "ict-saas", `ict"; DROP SCHEMA public; --`, "1abc"} {
		if _, err := Open(context.Background(), Config{URL: "postgresql://x@localhost/x", Schema: bad}); err == nil {
			t.Errorf("schema %q was accepted", bad)
		}
	}
}
