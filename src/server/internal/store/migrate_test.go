package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// TestMigrationPromotesNotesFromMetadata builds a database in the Phase 1
// shape, with a note inside the metadata JSON, and checks that opening it with
// the current code moves that note into its own column without losing it.
//
// This is the path a deployed instance takes, so it matters more than the
// fresh-install one.
func TestMigrationPromotesNotesFromMetadata(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")

	legacy, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("opening legacy database: %v", err)
	}
	if _, err := legacy.ExecContext(ctx, `
		CREATE TABLE bookmarks (
		    id         TEXT PRIMARY KEY,
		    url        TEXT NOT NULL UNIQUE,
		    metadata   TEXT NOT NULL DEFAULT '{}',
		    created_at TEXT NOT NULL
		);
		INSERT INTO bookmarks (id, url, metadata, created_at) VALUES
		  ('aaaaaaaaaaaa', 'https://example.com/a',
		   '{"title":"Alpha","description":"About alpha","notes":"why I kept this"}',
		   '2026-12-19T10:00:00Z'),
		  ('bbbbbbbbbbbb', 'https://example.com/b', '{"title":"Beta"}',
		   '2026-12-19T11:00:00Z');
	`); err != nil {
		t.Fatalf("seeding legacy database: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("closing legacy database: %v", err)
	}

	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("migrating: %v", err)
	}
	defer st.Close()

	withNote, err := st.Get(ctx, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("reading the migrated bookmark: %v", err)
	}
	if withNote.Notes != "why I kept this" {
		t.Errorf("notes = %q, want the note moved out of the JSON", withNote.Notes)
	}
	// And taken back out of the metadata, so there is one place to look.
	if string(withNote.Metadata) == "" || containsKey(t, withNote.Metadata, "notes") {
		t.Errorf("metadata still carries notes: %s", withNote.Metadata)
	}
	if !containsKey(t, withNote.Metadata, "title") {
		t.Errorf("migration dropped fetched metadata: %s", withNote.Metadata)
	}

	withoutNote, err := st.Get(ctx, "bbbbbbbbbbbb")
	if err != nil {
		t.Fatalf("reading the untouched bookmark: %v", err)
	}
	if withoutNote.Notes != "" {
		t.Errorf("notes = %q for a bookmark that never had one", withoutNote.Notes)
	}

	// Tagging works on migrated rows.
	if _, err := st.Update(ctx, "aaaaaaaaaaaa", store.Patch{
		Tags: []string{"kept"}, SetTags: true,
	}); err != nil {
		t.Fatalf("tagging a migrated bookmark: %v", err)
	}
}

// TestMigrationIsIdempotent checks that opening an already-migrated database
// changes nothing, which is what every restart does.
func TestMigrationIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")

	first, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("opening: %v", err)
	}
	if _, _, err := first.Upsert(ctx, store.Bookmark{
		ID: "aaaaaaaaaaaa", URL: "https://example.com/a",
		Notes: "kept", Tags: []string{"one"}, CreatedAt: nowUTC(),
	}, keepExisting); err != nil {
		t.Fatalf("saving: %v", err)
	}
	first.Close()

	second, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	defer second.Close()

	b, err := second.Get(ctx, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("reading after reopen: %v", err)
	}
	if b.Notes != "kept" || len(b.Tags) != 1 || b.Tags[0] != "one" {
		t.Errorf("reopening changed the data: notes=%q tags=%v", b.Notes, b.Tags)
	}
}
