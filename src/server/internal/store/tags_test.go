package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/yamatt/wonky/src/server/internal/store"
)

func TestNormalizeTag(t *testing.T) {
	cases := map[string]string{
		"Read Later":      "read-later",
		"  reading  ":     "reading",
		"READING":         "reading",
		"read--later":     "read-later",
		"read later  now": "read-later-now",
		"-leading":        "leading",
		"trailing-":       "trailing",
		"go_lang":         "go_lang",
		"node.js":         "node.js",
		"c++":             "c",
		"what?!":          "what",
		"":                "",
		"   ":             "",
		"!!!":             "",
		"Ünïcödé":         "ncd",
	}
	for in, want := range cases {
		if got := store.NormalizeTag(in); got != want {
			t.Errorf("NormalizeTag(%q) = %q, want %q", in, got, want)
		}
	}

	long := store.NormalizeTag(string(make([]byte, 0)) + "a" + string(repeat('b', 80)))
	if len(long) > 50 {
		t.Errorf("a long tag was not truncated: %d characters", len(long))
	}
}

func TestNormalizeTagsDeduplicatesAndSorts(t *testing.T) {
	got := store.NormalizeTags([]string{"Zebra", "apple", "APPLE", "  ", "!!!", "Read Later"})
	want := []string{"apple", "read-later", "zebra"}

	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestTagsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	const u = "https://example.com/tagged"
	id := store.IDForURL(u)
	saved, created, err := st.Upsert(ctx, store.Bookmark{
		ID: id, URL: u, Notes: "a note",
		Tags:      []string{"go", "reading"},
		Metadata:  json.RawMessage(`{"title":"Tagged"}`),
		CreatedAt: nowUTC(),
	}, keepExisting)
	if err != nil {
		t.Fatalf("saving: %v", err)
	}
	if !created {
		t.Fatal("expected a new bookmark")
	}
	if len(saved.Tags) != 2 || saved.Tags[0] != "go" || saved.Tags[1] != "reading" {
		t.Errorf("tags = %v, want them stored and sorted", saved.Tags)
	}
	if saved.Notes != "a note" {
		t.Errorf("notes = %q", saved.Notes)
	}

	// Re-saving adds tags rather than replacing them, so the extension cannot
	// wipe tags added by hand.
	again, created, err := st.Upsert(ctx, store.Bookmark{
		ID: id, URL: u, Tags: []string{"tools"}, CreatedAt: nowUTC(),
	}, keepExisting)
	if err != nil {
		t.Fatalf("re-saving: %v", err)
	}
	if created {
		t.Error("re-saving reported a new bookmark")
	}
	if len(again.Tags) != 3 {
		t.Errorf("tags = %v, want the new one added to the existing two", again.Tags)
	}
	if again.Notes != "a note" {
		t.Errorf("notes = %q, want re-saving to leave an existing note alone", again.Notes)
	}

	// A patch replaces the set outright.
	replaced, err := st.Update(ctx, id, store.Patch{Tags: []string{"only"}, SetTags: true})
	if err != nil {
		t.Fatalf("replacing tags: %v", err)
	}
	if len(replaced.Tags) != 1 || replaced.Tags[0] != "only" {
		t.Errorf("tags = %v, want the set replaced", replaced.Tags)
	}

	// And an empty set with SetTags clears them.
	cleared, err := st.Update(ctx, id, store.Patch{Tags: []string{}, SetTags: true})
	if err != nil {
		t.Fatalf("clearing tags: %v", err)
	}
	if len(cleared.Tags) != 0 {
		t.Errorf("tags = %v, want them cleared", cleared.Tags)
	}
}

func TestListFiltersByTag(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	for _, c := range []struct {
		url  string
		tags []string
	}{
		{"https://a.example/", []string{"go", "reading"}},
		{"https://b.example/", []string{"go"}},
		{"https://c.example/", []string{"cooking"}},
	} {
		if _, _, err := st.Upsert(ctx, store.Bookmark{
			ID: store.IDForURL(c.url), URL: c.url, Tags: c.tags,
			Metadata: json.RawMessage(`{}`), CreatedAt: nowUTC(),
		}, keepExisting); err != nil {
			t.Fatalf("saving %s: %v", c.url, err)
		}
	}

	items, total, err := st.List(ctx, store.ListOptions{Tag: "go", Limit: 10})
	if err != nil {
		t.Fatalf("listing by tag: %v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Errorf("total=%d items=%d, want 2 of each", total, len(items))
	}

	if _, total, err = st.List(ctx, store.ListOptions{Tag: "nonexistent", Limit: 10}); err != nil {
		t.Fatalf("listing an unused tag: %v", err)
	} else if total != 0 {
		t.Errorf("total = %d for an unused tag, want 0", total)
	}

	if _, total, err = st.List(ctx, store.ListOptions{Limit: 10}); err != nil {
		t.Fatalf("listing everything: %v", err)
	} else if total != 3 {
		t.Errorf("total = %d with no filter, want all 3", total)
	}
}

func TestListTagsCounts(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	for _, c := range []struct {
		url  string
		tags []string
	}{
		{"https://a.example/", []string{"go", "reading"}},
		{"https://b.example/", []string{"go"}},
		{"https://c.example/", []string{"go", "cooking"}},
	} {
		if _, _, err := st.Upsert(ctx, store.Bookmark{
			ID: store.IDForURL(c.url), URL: c.url, Tags: c.tags,
			Metadata: json.RawMessage(`{}`), CreatedAt: nowUTC(),
		}, keepExisting); err != nil {
			t.Fatalf("saving: %v", err)
		}
	}

	tags, err := st.ListTags(ctx)
	if err != nil {
		t.Fatalf("listing tags: %v", err)
	}
	if len(tags) != 3 {
		t.Fatalf("got %d tags, want 3: %v", len(tags), tags)
	}
	// Most used first, then alphabetical.
	if tags[0].Tag != "go" || tags[0].Count != 3 {
		t.Errorf("first tag = %+v, want go with a count of 3", tags[0])
	}
	if tags[1].Tag != "cooking" || tags[2].Tag != "reading" {
		t.Errorf("ties should be alphabetical, got %v", tags)
	}
}

func TestDeletingABookmarkRemovesItsTags(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	const u = "https://example.com/doomed"
	id := store.IDForURL(u)
	if _, _, err := st.Upsert(ctx, store.Bookmark{
		ID: id, URL: u, Tags: []string{"temporary"},
		Metadata: json.RawMessage(`{}`), CreatedAt: nowUTC(),
	}, keepExisting); err != nil {
		t.Fatalf("saving: %v", err)
	}

	if err := st.Delete(ctx, id); err != nil {
		t.Fatalf("deleting: %v", err)
	}

	// The foreign key should have taken the tags with it, rather than leaving
	// them to show up in the filter bar for ever.
	tags, err := st.ListTags(ctx)
	if err != nil {
		t.Fatalf("listing tags: %v", err)
	}
	if len(tags) != 0 {
		t.Errorf("tags = %v after deleting the only bookmark that had them", tags)
	}
}

func TestUpdateOnMissingBookmark(t *testing.T) {
	st := newStore(t)
	if _, err := st.Update(context.Background(), "ffffffffffff", store.Patch{
		Tags: []string{"x"}, SetTags: true,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func repeat(c byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}
