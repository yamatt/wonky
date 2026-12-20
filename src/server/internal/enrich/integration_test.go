package enrich

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

	e.Enqueue(id)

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

	e.Enqueue(id)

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
