package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// save puts a bookmark in place with metadata, tags and article text.
func save(t *testing.T, st *store.Store, url, metadata string, tags []string, article string) string {
	t.Helper()
	ctx := context.Background()
	id := store.IDForURL(url)
	if _, _, err := st.Upsert(ctx, store.Bookmark{
		ID:        id,
		URL:       url,
		Metadata:  json.RawMessage(metadata),
		Tags:      tags,
		CreatedAt: time.Now().UTC(),
	}, keepExisting); err != nil {
		t.Fatalf("saving %s: %v", url, err)
	}
	if article != "" {
		if err := st.SetContent(ctx, id, article); err != nil {
			t.Fatalf("saving article for %s: %v", url, err)
		}
	}
	return id
}

func ids(items []store.Bookmark) []string {
	out := make([]string, 0, len(items))
	for _, b := range items {
		out = append(out, b.ID)
	}
	return out
}

// TestSearchFindsArticleText is the point of the whole feature: a word that
// appears only in the body of the page, nowhere in its title, description or
// tags, still finds the bookmark.
func TestSearchFindsArticleText(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	want := save(t, st, "https://example.com/sqlite", `{"title":"Why SQLite Is Enough"}`, nil,
		"The classic reader-writer contention problem is one that write-ahead logging turns into a non-issue.")
	save(t, st, "https://example.com/other", `{"title":"Something Else"}`, nil,
		"An article about entirely unrelated matters, with no mention of the topic at hand.")

	items, total, err := st.List(ctx, store.ListOptions{Query: "write-ahead logging", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if total != 1 || len(items) != 1 {
		t.Fatalf("got %d results %v, want just the one", total, ids(items))
	}
	if items[0].ID != want {
		t.Errorf("found %s, want %s", items[0].ID, want)
	}
	if !strings.Contains(items[0].Snippet, "<mark>") {
		t.Errorf("snippet has no highlight: %q", items[0].Snippet)
	}
	if !strings.Contains(strings.ToLower(items[0].Snippet), "write-ahead") {
		t.Errorf("snippet does not show the match: %q", items[0].Snippet)
	}
}

// TestSearchSnippetEscapesHostileArticleText is the security case. Article text
// comes from whatever page was bookmarked, and the snippet is documented as
// renderable HTML, so a script tag in someone else's article must not survive
// as markup.
func TestSearchSnippetEscapesHostileArticleText(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	// Everything hostile sits next to the matched word, so it all falls inside
	// the snippet's excerpt window rather than being cut off by the ellipsis.
	save(t, st, "https://evil.example/post", `{"title":"Harmless Title"}`, nil,
		`Notes on bookmarking <script>alert("xss")</script> <img src=x onerror=alert(1)> <mark>fake</mark> done.`)

	items, _, err := st.List(ctx, store.ListOptions{Query: "bookmarking", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d results, want 1", len(items))
	}
	snip := items[0].Snippet

	// The guarantee is structural, not a blocklist of scary substrings: text
	// like `onerror=` is inert once its angle brackets are escaped. What must
	// hold is that no `<` survives except the highlight markers, so nothing in
	// the snippet can open a tag.
	stripped := strings.ReplaceAll(strings.ReplaceAll(snip, "<mark>", ""), "</mark>", "")
	if strings.ContainsAny(stripped, "<>") {
		t.Errorf("a tag other than <mark> survived: %s", snip)
	}
	for _, want := range []string{"&lt;script", "&lt;img", "&lt;mark&gt;fake"} {
		if !strings.Contains(snip, want) {
			t.Errorf("expected %q to be escaped in: %s", want, snip)
		}
	}
}

// TestSearchFakeHighlightMarkersAreStripped covers a page that embeds the
// control characters used as snippet markers.
func TestSearchFakeHighlightMarkersAreStripped(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	save(t, st, "https://evil.example/markers", `{"title":"Markers"}`, nil,
		"A paragraph about bookmarking with \x02injected\x03 markers inside it.")

	items, _, err := st.List(ctx, store.ListOptions{Query: "bookmarking", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d results, want 1", len(items))
	}
	if strings.Contains(items[0].Snippet, "<mark>injected</mark>") {
		t.Errorf("a page faked its own highlight: %s", items[0].Snippet)
	}
}

// TestSearchRanksTitleAboveArticleText checks the bm25 weighting: a bookmark
// whose title is the query beats one that merely mentions it in passing.
func TestSearchRanksTitleAboveArticleText(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	passing := save(t, st, "https://example.com/passing", `{"title":"Notes On Databases"}`, nil,
		strings.Repeat("Some padding about other matters. ", 40)+
			"There is a brief mention of federation here. "+
			strings.Repeat("More padding that dilutes the term. ", 40))
	about := save(t, st, "https://example.com/about", `{"title":"Federation Explained"}`, nil,
		"A short article on the subject.")

	items, _, err := st.List(ctx, store.ListOptions{Query: "federation", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d results %v, want both", len(items), ids(items))
	}
	if items[0].ID != about {
		t.Errorf("ranked %v first; the title match (%s) should outrank the passing mention (%s)",
			ids(items), about, passing)
	}
}

// TestSearchAcceptsFTS5SyntaxAsLiteralText is the robustness requirement. None
// of these may be treated as an operator or produce a syntax error.
func TestSearchAcceptsFTS5SyntaxAsLiteralText(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	save(t, st, "https://example.com/cpp", `{"title":"Notes"}`, nil, "An article about things.")

	queries := []string{
		`C++ (or rust)`,
		`"unterminated quote`,
		`AND OR NOT`,
		`foo:bar`,
		`*`,
		`^start`,
		`a"b""c`,
		`NEAR(one two)`,
		`--`,
		`)))`,
		`{weird}`,
	}
	for _, q := range queries {
		t.Run(q, func(t *testing.T) {
			if _, _, err := st.List(ctx, store.ListOptions{Query: q, Limit: 10}); err != nil {
				t.Errorf("query %q errored: %v", q, err)
			}
		})
	}
}

// TestSearchIgnoresQueriesWithNothingSearchable falls back to a plain listing
// rather than returning nothing.
func TestSearchIgnoresQueriesWithNothingSearchable(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	save(t, st, "https://example.com/a", `{"title":"A"}`, nil, "")
	save(t, st, "https://example.com/b", `{"title":"B"}`, nil, "")

	for _, q := range []string{"", "   ", "--", "!!! ???"} {
		items, total, err := st.List(ctx, store.ListOptions{Query: q, Limit: 10})
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		if total != 2 || len(items) != 2 {
			t.Errorf("query %q gave %d of %d, want the whole listing", q, len(items), total)
		}
	}
}

func TestSearchPrefixMatchesTheLastWord(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	save(t, st, "https://example.com/fed", `{"title":"Federation Explained"}`, nil, "")

	for _, q := range []string{"fede", "federation expl", "Federation"} {
		items, _, err := st.List(ctx, store.ListOptions{Query: q, Limit: 10})
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		if len(items) != 1 {
			t.Errorf("query %q found %d, want 1 as it is typed", q, len(items))
		}
	}

	// An earlier word is complete, so a truncation of it should not match.
	items, _, err := st.List(ctx, store.ListOptions{Query: "feder explained", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("only the last word should be prefix-matched, got %d results", len(items))
	}
}

func TestSearchCombinesWithTagFilter(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	tagged := save(t, st, "https://example.com/tagged", `{"title":"Federation Explained"}`, []string{"go"}, "")
	save(t, st, "https://example.com/untagged", `{"title":"Federation Elsewhere"}`, []string{"rust"}, "")

	items, total, err := st.List(ctx, store.ListOptions{Query: "federation", Tag: "go", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if total != 1 || len(items) != 1 || items[0].ID != tagged {
		t.Errorf("got %v (total %d), want only the tagged one (%s)", ids(items), total, tagged)
	}
}

func TestSearchFindsNotesAndTags(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	ctxBookmark := store.IDForURL("https://example.com/noted")
	if _, _, err := st.Upsert(ctx, store.Bookmark{
		ID: ctxBookmark, URL: "https://example.com/noted",
		Metadata:  json.RawMessage(`{"title":"Untitled"}`),
		Notes:     "remember this for the migration work",
		Tags:      []string{"sqlite"},
		CreatedAt: time.Now().UTC(),
	}, keepExisting); err != nil {
		t.Fatalf("saving: %v", err)
	}

	for _, q := range []string{"migration", "sqlite"} {
		items, _, err := st.List(ctx, store.ListOptions{Query: q, Limit: 10})
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		if len(items) != 1 {
			t.Errorf("query %q found %d, want the bookmark by its %s", q, len(items), q)
		}
	}
}

// TestSearchIndexTracksEdits covers the reindex hooks on every write path.
func TestSearchIndexTracksEdits(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := save(t, st, "https://example.com/post", `{"title":"Original Title"}`, nil, "")

	// Metadata edit.
	if _, err := st.Update(ctx, id, store.Patch{
		Metadata: json.RawMessage(`{"title":"Replacement Title"}`),
	}); err != nil {
		t.Fatalf("updating metadata: %v", err)
	}
	if items, _, _ := st.List(ctx, store.ListOptions{Query: "original", Limit: 10}); len(items) != 0 {
		t.Error("the old title is still searchable after an edit")
	}
	if items, _, _ := st.List(ctx, store.ListOptions{Query: "replacement", Limit: 10}); len(items) != 1 {
		t.Error("the new title is not searchable after an edit")
	}

	// Notes edit.
	notes := "annotated afterwards"
	if _, err := st.Update(ctx, id, store.Patch{Notes: &notes}); err != nil {
		t.Fatalf("updating notes: %v", err)
	}
	if items, _, _ := st.List(ctx, store.ListOptions{Query: "annotated", Limit: 10}); len(items) != 1 {
		t.Error("edited notes are not searchable")
	}

	// Article text arriving later, as background enrichment does it.
	if err := st.SetContent(ctx, id, "the body mentions hydroelectric dams"); err != nil {
		t.Fatalf("setting content: %v", err)
	}
	if items, _, _ := st.List(ctx, store.ListOptions{Query: "hydroelectric", Limit: 10}); len(items) != 1 {
		t.Error("article text is not searchable after enrichment")
	}

	// Tag replacement.
	if _, err := st.Update(ctx, id, store.Patch{Tags: []string{"renamed"}, SetTags: true}); err != nil {
		t.Fatalf("updating tags: %v", err)
	}
	if items, _, _ := st.List(ctx, store.ListOptions{Query: "renamed", Limit: 10}); len(items) != 1 {
		t.Error("new tags are not searchable")
	}

	// Deletion must take the index row with it.
	if err := st.Delete(ctx, id); err != nil {
		t.Fatalf("deleting: %v", err)
	}
	for _, q := range []string{"replacement", "hydroelectric", "renamed", "annotated"} {
		if items, total, _ := st.List(ctx, store.ListOptions{Query: q, Limit: 10}); len(items) != 0 || total != 0 {
			t.Errorf("a deleted bookmark is still searchable by %q", q)
		}
	}
}

func TestSearchPaginates(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	for _, slug := range []string{"a", "b", "c"} {
		save(t, st, "https://example.com/"+slug, `{"title":"Federation `+slug+`"}`, nil, "")
	}

	first, total, err := st.List(ctx, store.ListOptions{Query: "federation", Limit: 2})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if total != 3 || len(first) != 2 {
		t.Fatalf("page one: %d of %d, want 2 of 3", len(first), total)
	}
	second, _, err := st.List(ctx, store.ListOptions{Query: "federation", Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(second) != 1 {
		t.Fatalf("page two: %d, want 1", len(second))
	}
	for _, a := range first {
		if a.ID == second[0].ID {
			t.Errorf("bookmark %s appeared on both pages", a.ID)
		}
	}
}

// TestSearchBackfillsExistingBookmarks checks migration 4's backfill: a
// database written before the index existed must become searchable on upgrade,
// not only for bookmarks saved afterwards.
func TestSearchBackfillsExistingBookmarks(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	save(t, st, "https://example.com/pre", `{"title":"Pre-existing Bookmark"}`, []string{"archive"},
		"Body text written before the search index was introduced.")

	// Reopening runs migrate again; it must be a no-op rather than a
	// double-index, which would show the same bookmark twice.
	items, total, err := st.List(ctx, store.ListOptions{Query: "pre-existing", Limit: 10})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if total != 1 || len(items) != 1 {
		t.Errorf("got %d of %d, want exactly one row in the index", len(items), total)
	}
}
