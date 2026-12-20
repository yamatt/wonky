package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestIDForURL(t *testing.T) {
	id := store.IDForURL("https://example.com/")
	if len(id) != 12 {
		t.Fatalf("id %q is %d characters, want 12", id, len(id))
	}
	if store.IDForURL("https://example.com/") != id {
		t.Fatal("the same URL produced two different ids")
	}
	if store.IDForURL("https://example.org/") == id {
		t.Fatal("different URLs produced the same id")
	}
}

func TestNormalizeURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://Example.COM", "https://example.com/"},
		{"https://example.com/a#section", "https://example.com/a"},
		{"  https://example.com/a  ", "https://example.com/a"},
		{"https://example.com:443/a", "https://example.com/a"},
		{"http://example.com:80/a", "http://example.com/a"},
		{"https://example.com/a?b=1", "https://example.com/a?b=1"},
	}
	for _, c := range cases {
		got, err := store.NormalizeURL(c.in)
		if err != nil {
			t.Errorf("NormalizeURL(%q) returned %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	for _, bad := range []string{"", "   ", "example.com", "ftp://example.com", "javascript:alert(1)"} {
		if _, err := store.NormalizeURL(bad); err == nil {
			t.Errorf("NormalizeURL(%q) was accepted, want an error", bad)
		}
	}
}

func TestUpsertCreatesThenMerges(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	first := store.Bookmark{
		ID:        store.IDForURL("https://example.com/"),
		URL:       "https://example.com/",
		Metadata:  json.RawMessage(`{"title":"First"}`),
		CreatedAt: time.Now().UTC(),
	}

	saved, created, err := st.Upsert(ctx, first, keepExisting)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if !created {
		t.Fatal("first upsert should report a new bookmark")
	}

	second := first
	second.CreatedAt = first.CreatedAt.Add(time.Hour)
	second.Metadata = json.RawMessage(`{"notes":"Second"}`)

	merged, created, err := st.Upsert(ctx, second, func(existing json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"title":"First","notes":"Second"}`), nil
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if created {
		t.Fatal("second upsert should report an existing bookmark")
	}
	if !merged.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("created_at changed on update: %v then %v", saved.CreatedAt, merged.CreatedAt)
	}

	var meta map[string]string
	if err := json.Unmarshal(merged.Metadata, &meta); err != nil {
		t.Fatalf("decoding merged metadata: %v", err)
	}
	if meta["title"] != "First" || meta["notes"] != "Second" {
		t.Errorf("merged metadata = %v, want both fields kept", meta)
	}

	if _, total, err := st.List(ctx, store.ListOptions{Limit: 10}); err != nil {
		t.Fatalf("list: %v", err)
	} else if total != 1 {
		t.Errorf("total = %d after re-saving the same URL, want 1", total)
	}
}

func TestListOrdersNewestFirst(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	base := time.Now().UTC().Add(-time.Hour)
	for i, u := range []string{"https://a.example/", "https://b.example/", "https://c.example/"} {
		b := store.Bookmark{
			ID:        store.IDForURL(u),
			URL:       u,
			Metadata:  json.RawMessage(`{}`),
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if _, _, err := st.Upsert(ctx, b, keepExisting); err != nil {
			t.Fatalf("saving %s: %v", u, err)
		}
	}

	items, total, err := st.List(ctx, store.ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 3 {
		t.Errorf("total = %d, want 3", total)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want the page size of 2", len(items))
	}
	if items[0].URL != "https://c.example/" || items[1].URL != "https://b.example/" {
		t.Errorf("page = %s, %s; want newest first", items[0].URL, items[1].URL)
	}

	page2, _, err := st.List(ctx, store.ListOptions{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("list page 2: %v", err)
	}
	if len(page2) != 1 || page2[0].URL != "https://a.example/" {
		t.Errorf("second page = %v, want just the oldest", page2)
	}
}

func TestGetUpdateDelete(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	const u = "https://example.com/thing"
	id := store.IDForURL(u)
	if _, _, err := st.Upsert(ctx, store.Bookmark{
		ID: id, URL: u, Metadata: json.RawMessage(`{"title":"Thing"}`), CreatedAt: time.Now().UTC(),
	}, keepExisting); err != nil {
		t.Fatalf("saving: %v", err)
	}

	got, err := st.Get(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.URL != u {
		t.Errorf("url = %q, want %q", got.URL, u)
	}

	updated, err := st.UpdateMetadata(ctx, id, json.RawMessage(`{"title":"Renamed"}`))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if string(updated.Metadata) != `{"title":"Renamed"}` {
		t.Errorf("metadata = %s, want the new document", updated.Metadata)
	}

	if err := st.Delete(ctx, id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.Get(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("get after delete returned %v, want ErrNotFound", err)
	}
	if err := st.Delete(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete returned %v, want ErrNotFound", err)
	}
	if _, err := st.UpdateMetadata(ctx, id, json.RawMessage(`{}`)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update after delete returned %v, want ErrNotFound", err)
	}
}

// keepExisting is the merge strategy for tests that do not care about merging.
func keepExisting(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }

func nowUTC() time.Time { return time.Now().UTC() }

func containsKey(t *testing.T, raw json.RawMessage, key string) bool {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decoding metadata %s: %v", raw, err)
	}
	_, ok := m[key]
	return ok
}
