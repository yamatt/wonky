package enrich

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// waitForMetadata polls until the bookmark's metadata satisfies want, or the
// test's deadline passes. Enrichment is asynchronous by design, so there is
// nothing to synchronise on but the result.
func waitForMetadata(t *testing.T, st *store.Store, id string, want func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var meta map[string]any
	for time.Now().Before(deadline) {
		b, err := st.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("reading bookmark: %v", err)
		}
		meta = map[string]any{}
		if err := json.Unmarshal(b.Metadata, &meta); err != nil {
			t.Fatalf("decoding metadata: %v", err)
		}
		if want(meta) {
			return meta
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("enrichment did not produce the expected metadata in time, got %v", meta)
	return nil
}

func TestEnrichmentFillsTitleAndScreenshot(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head>
			<title>A fetched title</title>
			<meta property="og:description" content="A fetched description">
			</head><body>hi</body></html>`)
	}))
	defer page.Close()

	shots := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		w.Write([]byte("fake image bytes"))
	}))
	defer shots.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:       "http://wonky.test",
		MediaDir:      filepath.Join(dir, "media"),
		EnrichTimeout: 3 * time.Second,
		// The test servers listen on loopback, which the guard blocks by default.
		EnrichAllowPrivate:    true,
		ScreenshotProviderURL: shots.URL + "/shot?url={url}",
		Version:               "test",
	}

	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	defer e.Stop()

	id := store.IDForURL(page.URL)
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: page.URL, Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}

	e.Enqueue(id, false)

	meta := waitForMetadata(t, st, id, func(m map[string]any) bool {
		return m["title"] != nil && m["screenshot_path"] != nil
	})

	if meta["title"] != "A fetched title" {
		t.Errorf("title = %v, want the one from the page", meta["title"])
	}
	if meta["description"] != "A fetched description" {
		t.Errorf("description = %v, want the og:description", meta["description"])
	}
	if got, want := meta["screenshot_path"], "/media/"+id+".webp"; got != want {
		t.Errorf("screenshot_path = %v, want %q", got, want)
	}

	saved := filepath.Join(cfg.MediaDir, id+MediaExt)
	if data, err := os.ReadFile(saved); err != nil {
		t.Errorf("screenshot was not cached at %s: %v", saved, err)
	} else if string(data) != "fake image bytes" {
		t.Errorf("cached screenshot = %q", data)
	}
}

func TestEnrichmentKeepsSubmittedMetadata(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<html><head><title>Scraped</title>
			<meta name="description" content="Scraped description"></head></html>`)
	}))
	defer page.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:            "http://wonky.test",
		MediaDir:           filepath.Join(dir, "media"),
		EnrichTimeout:      3 * time.Second,
		EnrichAllowPrivate: true,
		Version:            "test",
	}

	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	defer e.Stop()

	id := store.IDForURL(page.URL)
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: page.URL,
		Metadata:  json.RawMessage(`{"title":"What I called it"}`),
		CreatedAt: time.Now().UTC(),
	}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}

	e.Enqueue(id, false)

	meta := waitForMetadata(t, st, id, func(m map[string]any) bool { return m["description"] != nil })
	if meta["title"] != "What I called it" {
		t.Errorf("title = %v, want the submitted one to survive enrichment", meta["title"])
	}
	if meta["description"] != "Scraped description" {
		t.Errorf("description = %v, want the missing field filled in", meta["description"])
	}
}

func TestEnrichmentRefusesPrivateAddressesByDefault(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<html><head><title>Internal</title></head></html>`)
	}))
	defer page.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:       "http://wonky.test",
		MediaDir:      filepath.Join(dir, "media"),
		EnrichTimeout: 2 * time.Second,
		Version:       "test",
		// EnrichAllowPrivate is false: the loopback test server is off limits.
	}

	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := e.FetchPageInfo(t.Context(), page.URL); err == nil {
		t.Error("a loopback address was fetched with the guard enabled")
	}
}

// TestEnrichmentStoresAuthorDateAndArticle is the whole feature end to end:
// a saved bookmark gets an author, a publication date and the article body,
// with the text landing in its own table rather than in the metadata JSON.
func TestEnrichmentStoresAuthorDateAndArticle(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head>
			<title>Site | Why SQLite Is Enough</title>
			<script type="application/ld+json">
			{"@context":"https://schema.org","@type":"NewsArticle",
			 "headline":"Why SQLite Is Enough",
			 "author":{"@type":"Person","name":"Grace Hopper"},
			 "datePublished":"2023-11-02T08:30:00+00:00"}
			</script></head><body>
			<nav>Home About Archive</nav>
			<article>
			  <h1>Why SQLite Is Enough</h1>
			  <p>A single file on a single volume carries a surprising amount of
			     traffic, and the operational cost of not running a database
			     server is easy to underestimate until you have done it once.</p>
			  <p>Write-ahead logging turns the classic reader-writer contention
			     problem into something a personal bookmarking service will never
			     notice, because the write rate is bounded by how fast a person
			     can paste a URL.</p>
			</article>
			<footer>Copyright someone else</footer></body></html>`)
	}))
	defer page.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:            "http://wonky.test",
		MediaDir:           filepath.Join(dir, "media"),
		EnrichTimeout:      10 * time.Second,
		EnrichAllowPrivate: true,
		Version:            "test",
	}

	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	defer e.Stop()

	id := store.IDForURL(page.URL)
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: page.URL, Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}

	e.Enqueue(id, false)

	meta := waitForMetadata(t, st, id, func(m map[string]any) bool {
		return m["author"] != nil && m["published"] != nil
	})

	if meta["author"] != "Grace Hopper" {
		t.Errorf("author = %v, want %q", meta["author"], "Grace Hopper")
	}
	published, ok := meta["published"].(string)
	if !ok {
		t.Fatalf("published = %v, want an RFC 3339 string", meta["published"])
	}
	if got, err := time.Parse(time.RFC3339, published); err != nil {
		t.Errorf("published = %q, which does not parse: %v", published, err)
	} else if got.UTC().Format("2006-01-02") != "2023-11-02" {
		t.Errorf("published = %q, want 2023-11-02", published)
	}
	if meta["text"] != nil {
		t.Errorf("article text leaked into the metadata document: %v", meta["text"])
	}

	// The two dates are different facts and must not be conflated: created_at
	// is when the link was added to Wonky, published is when the page itself
	// says it was published. Here they are years apart.
	b, err := st.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("reading bookmark: %v", err)
	}
	if time.Since(b.CreatedAt) > time.Minute {
		t.Errorf("created_at = %s, want the moment the bookmark was saved", b.CreatedAt)
	}
	if b.CreatedAt.UTC().Format("2006-01-02") == "2023-11-02" {
		t.Error("created_at was overwritten with the page's publication date")
	}

	// Poll for the article text separately: it is written alongside the
	// metadata but through a different statement.
	var text string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if text, err = st.Content(t.Context(), id); err != nil {
			t.Fatalf("reading article text: %v", err)
		}
		if text != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !strings.Contains(text, "single volume") {
		t.Errorf("article text does not contain the body: %q", text)
	}
	if strings.Contains(text, "Copyright someone else") || strings.Contains(text, "Home About Archive") {
		t.Errorf("boilerplate was not stripped from the article text: %q", text)
	}
}
