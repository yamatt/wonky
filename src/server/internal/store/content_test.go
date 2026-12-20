package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

func saveBookmark(t *testing.T, st *store.Store, url string) string {
	t.Helper()
	id := store.IDForURL(url)
	_, _, err := st.Upsert(context.Background(), store.Bookmark{
		ID:        id,
		URL:       url,
		Metadata:  json.RawMessage(`{}`),
		CreatedAt: time.Now().UTC(),
	}, keepExisting)
	if err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}
	return id
}

func TestContentRoundTrips(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/post")

	const text = "The article body.\n\nWith a second paragraph."
	if err := st.SetContent(ctx, id, text); err != nil {
		t.Fatalf("setting content: %v", err)
	}

	got, err := st.Content(ctx, id)
	if err != nil {
		t.Fatalf("reading content: %v", err)
	}
	if got != text {
		t.Errorf("content = %q, want %q", got, text)
	}
}

// TestContentIsReplacedNotDuplicated covers re-enrichment of a bookmark that
// already has an extraction.
func TestContentIsReplacedNotDuplicated(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/post")

	if err := st.SetContent(ctx, id, "first extraction"); err != nil {
		t.Fatalf("first set: %v", err)
	}
	if err := st.SetContent(ctx, id, "second extraction"); err != nil {
		t.Fatalf("second set: %v", err)
	}

	got, err := st.Content(ctx, id)
	if err != nil {
		t.Fatalf("reading content: %v", err)
	}
	if got != "second extraction" {
		t.Errorf("content = %q, want the second extraction", got)
	}
}

// TestContentDistinguishesNoArticleFromNoBookmark is the difference the API
// will need: a page with nothing extractable is not a missing bookmark.
func TestContentDistinguishesNoArticleFromNoBookmark(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/thin")

	got, err := st.Content(ctx, id)
	if err != nil {
		t.Fatalf("a bookmark with no article should not be an error, got %v", err)
	}
	if got != "" {
		t.Errorf("content = %q, want empty", got)
	}

	if _, err := st.Content(ctx, "ffffffffffff"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing bookmark gave %v, want ErrNotFound", err)
	}
}

// TestSetContentIgnoresDeletedBookmark covers the race the background worker
// actually hits: the bookmark is deleted while its page is being fetched. The
// write must be dropped rather than fail on the foreign key.
func TestSetContentIgnoresDeletedBookmark(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/gone")

	if err := st.Delete(ctx, id); err != nil {
		t.Fatalf("deleting: %v", err)
	}
	if err := st.SetContent(ctx, id, "text for a bookmark that no longer exists"); err != nil {
		t.Errorf("setting content for a deleted bookmark should be a no-op, got %v", err)
	}
	if _, err := st.Content(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("content was written for a deleted bookmark (%v)", err)
	}
}

// TestDeleteCascadesToContent keeps the article text from outliving its
// bookmark.
func TestDeleteCascadesToContent(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/post")

	if err := st.SetContent(ctx, id, "body text"); err != nil {
		t.Fatalf("setting content: %v", err)
	}
	if err := st.Delete(ctx, id); err != nil {
		t.Fatalf("deleting: %v", err)
	}

	// Re-saving the same URL yields the same id by construction, so a row left
	// behind would resurface as another page's article.
	again := saveBookmark(t, st, "https://example.com/post")
	got, err := st.Content(ctx, again)
	if err != nil {
		t.Fatalf("reading content: %v", err)
	}
	if got != "" {
		t.Errorf("article text survived its bookmark: %q", got)
	}
}

func TestContentHandlesLargeArticles(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	id := saveBookmark(t, st, "https://example.com/long")

	text := strings.Repeat("paragraph of an unusually long article. ", 20000)
	if err := st.SetContent(ctx, id, text); err != nil {
		t.Fatalf("setting a large article: %v", err)
	}
	got, err := st.Content(ctx, id)
	if err != nil {
		t.Fatalf("reading content: %v", err)
	}
	if got != text {
		t.Errorf("large article did not round-trip (%d bytes in, %d out)", len(text), len(got))
	}
}
