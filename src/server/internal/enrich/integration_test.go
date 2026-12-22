package enrich

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// TestEnrichmentSavesTextBeforeTheScreenshot holds the screenshot open to
// check that the text and favicon do not wait for it, and that an
// edit made in the meantime survives the screenshot being recorded.
func TestEnrichmentSavesTextBeforeTheScreenshot(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("\x89PNG\r\n\x1a\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><head><title>A fetched title</title>
			<link rel="alternate" type="application/atom+xml" href="/feed.atom"></head><body>hi</body></html>`)
	}))
	defer page.Close()

	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	shots := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "image/webp")
		w.Write([]byte("fake image bytes"))
	}))
	defer shots.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:               "http://wonky.test",
		MediaDir:              filepath.Join(dir, "media"),
		EnrichTimeout:         20 * time.Second,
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
	// Runs before Stop and Close, which would otherwise wait on the handler.
	defer releaseOnce()

	id := store.IDForURL(page.URL)
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: page.URL, Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}

	e.Enqueue(id, false)

	meta := waitForMetadata(t, st, id, func(m map[string]any) bool { return m["title"] != nil })
	if meta["title"] != "A fetched title" {
		t.Errorf("title = %v, want the one from the page", meta["title"])
	}
	if got, want := meta["feed_url"], page.URL+"/feed.atom"; got != want {
		t.Errorf("feed_url = %v, want %q", got, want)
	}
	if meta["favicon_path"] == nil {
		t.Error("the favicon was not saved along with the text")
	}
	if meta["screenshot_path"] != nil {
		t.Errorf("screenshot_path = %v before the screenshot was taken", meta["screenshot_path"])
	}

	meta["title"] = "Edited meanwhile"
	edited, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("encoding metadata: %v", err)
	}
	if _, err := st.UpdateMetadata(t.Context(), id, edited); err != nil {
		t.Fatalf("editing bookmark: %v", err)
	}

	releaseOnce()
	meta = waitForMetadata(t, st, id, func(m map[string]any) bool { return m["screenshot_path"] != nil })
	if meta["title"] != "Edited meanwhile" {
		t.Errorf("title = %v, want the edit to survive the screenshot", meta["title"])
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
		DisableScreenshots: true,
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
		DisableScreenshots: true,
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

// TestEnrichmentDerivesExcerptWhenPageHasNoDescription covers the common case
// of a site that publishes no description meta tag at all — krebsonsecurity.com
// is one — where a card would otherwise be blank.
func TestEnrichmentDerivesExcerptWhenPageHasNoDescription(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// No og:description, no meta description: exactly the Krebs shape.
		io.WriteString(w, `<!doctype html><html><head><title>No Description Here</title></head>
			<body><article>
			<p>The recent proliferation of easy to use attack platforms has unleashed
			   a torrent of breaches across corporate networks, and the people running
			   those networks are discovering how much they deferred.</p>
			<p>Put simply, technical debt is the accumulation and continued use of
			   outdated infrastructure that is unpalatably expensive to replace.</p>
			</article></body></html>`)
	}))
	defer page.Close()

	meta := enrichOne(t, page.URL)

	if meta["description"] != nil {
		t.Errorf("description = %v, want it left absent when the page publishes none", meta["description"])
	}
	excerpt, ok := meta["excerpt"].(string)
	if !ok || excerpt == "" {
		t.Fatalf("excerpt = %v, want the opening of the article", meta["excerpt"])
	}
	if !strings.HasPrefix(excerpt, "The recent proliferation") {
		t.Errorf("excerpt does not start at the article: %q", excerpt)
	}
	if len([]rune(excerpt)) > 1001 {
		t.Errorf("excerpt is %d runes, want it capped near 1000", len([]rune(excerpt)))
	}
}

// TestEnrichmentRecordsWordCount checks that a fetched article's length is
// recorded, which the interface turns into a reading time.
func TestEnrichmentRecordsWordCount(t *testing.T) {
	// Distinct paragraphs: extraction drops repeated ones as boilerplate.
	var body strings.Builder
	for p := 0; p < 10; p++ {
		body.WriteString("<p>")
		for w := 0; w < 100; w++ {
			fmt.Fprintf(&body, "word%d ", p*100+w)
		}
		body.WriteString("</p>\n")
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>Long read</title></head>
			<body><article>`+body.String()+`</article></body></html>`)
	}))
	defer page.Close()

	meta := enrichOne(t, page.URL)

	// JSON numbers decode as float64.
	words, ok := meta["word_count"].(float64)
	if !ok {
		t.Fatalf("word_count = %v, want a number", meta["word_count"])
	}
	// 10 paragraphs of 100 words; extraction may trim at the edges, but not
	// by much.
	if words < 900 || words > 1000 {
		t.Errorf("word_count = %v, want about 1000", words)
	}
}

// TestBackfillWordCounts covers bookmarks whose article was extracted before
// word counts were recorded: they get one from the stored text, with nothing
// fetched, and the rest of their metadata is left alone.
func TestBackfillWordCounts(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{BaseURL: "http://wonky.test", MediaDir: filepath.Join(dir, "media"), Version: "test"}
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	save := func(url, metadata, text string) string {
		t.Helper()
		id := store.IDForURL(url)
		if _, _, err := st.Upsert(t.Context(), store.Bookmark{
			ID: id, URL: url, Metadata: json.RawMessage(metadata), CreatedAt: time.Now().UTC(),
		}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
			t.Fatalf("saving bookmark: %v", err)
		}
		if text != "" {
			if err := st.SetContent(t.Context(), id, text); err != nil {
				t.Fatalf("saving content: %v", err)
			}
		}
		return id
	}
	old := save("https://example.com/old", `{"title":"Old"}`, "one two three four five")
	counted := save("https://example.com/counted", `{"title":"Counted","word_count":42}`, "just two")
	bare := save("https://example.com/bare", `{"title":"Bare"}`, "")

	New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil))).BackfillWordCounts(t.Context())

	read := func(id string) map[string]any {
		t.Helper()
		b, err := st.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("reading bookmark: %v", err)
		}
		var meta map[string]any
		if err := json.Unmarshal(b.Metadata, &meta); err != nil {
			t.Fatalf("decoding metadata: %v", err)
		}
		return meta
	}
	if m := read(old); m["word_count"] != float64(5) || m["title"] != "Old" {
		t.Errorf("old bookmark metadata = %v, want word_count 5 and its title kept", m)
	}
	if m := read(counted); m["word_count"] != float64(42) {
		t.Errorf("counted bookmark word_count = %v, want 42 left as it was", m["word_count"])
	}
	if m := read(bare); m["word_count"] != nil {
		t.Errorf("bookmark with no article got word_count %v", m["word_count"])
	}
}

// TestEnrichmentPrefersThePagesOwnDescription checks the other half: an excerpt
// is a stand-in, never a replacement.
func TestEnrichmentPrefersThePagesOwnDescription(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>Described</title>
			<meta property="og:description" content="A summary the author wrote.">
			</head><body><article>
			<p>A body long enough to be extracted as the main content of this page,
			   with several clauses so the length thresholds are comfortably met.</p>
			</article></body></html>`)
	}))
	defer page.Close()

	meta := enrichOne(t, page.URL)

	if meta["description"] != "A summary the author wrote." {
		t.Errorf("description = %v, want the author's own", meta["description"])
	}
	if meta["excerpt"] != nil {
		t.Errorf("excerpt = %v, want none when the page describes itself", meta["excerpt"])
	}
}

// enrichOne saves a bookmark, enriches it, and returns its metadata.
func enrichOne(t *testing.T, pageURL string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:            "http://wonky.test",
		MediaDir:           filepath.Join(dir, "media"),
		EnrichTimeout:      10 * time.Second,
		EnrichAllowPrivate: true,
		DisableScreenshots: true,
		Version:            "test",
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	t.Cleanup(e.Stop)

	id := store.IDForURL(pageURL)
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: pageURL, Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}, func(existing json.RawMessage) (json.RawMessage, error) { return existing, nil }); err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}
	e.Enqueue(id, false)

	return waitForMetadata(t, st, id, func(m map[string]any) bool {
		return m["description"] != nil || m["excerpt"] != nil
	})
}

// pngBytes is a minimal valid PNG, enough for the sniffing to accept it.
var pngBytes = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
}

// TestEnrichmentFetchesFaviconOncePerSite is the design in one test: two
// bookmarks from the same host get the same icon, fetched once.
func TestEnrichmentFetchesFaviconOncePerSite(t *testing.T) {
	var iconRequests int32
	mux := http.NewServeMux()
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&iconRequests, 1)
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>A Page</title>
			<link rel="icon" href="/icon.png" sizes="32x32">
			</head><body><p>Body.</p></body></html>`)
	})
	site := httptest.NewServer(mux)
	defer site.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL: "http://wonky.test", MediaDir: filepath.Join(dir, "media"),
		EnrichTimeout: 10 * time.Second, EnrichAllowPrivate: true, DisableScreenshots: true, Version: "test",
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	defer e.Stop()

	var paths []string
	for _, page := range []string{site.URL + "/one", site.URL + "/two"} {
		id := store.IDForURL(page)
		if _, _, err := st.Upsert(t.Context(), store.Bookmark{
			ID: id, URL: page, Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
		}, func(x json.RawMessage) (json.RawMessage, error) { return x, nil }); err != nil {
			t.Fatalf("saving: %v", err)
		}
		e.Enqueue(id, false)

		meta := waitForMetadata(t, st, id, func(m map[string]any) bool {
			return m["favicon_path"] != nil
		})
		path, _ := meta["favicon_path"].(string)
		paths = append(paths, path)
	}

	if paths[0] != paths[1] {
		t.Errorf("two pages on one site got different icons: %q and %q", paths[0], paths[1])
	}
	if !strings.HasPrefix(paths[0], "/media/icons/") {
		t.Errorf("favicon_path = %q, want it under /media/icons/", paths[0])
	}
	if n := atomic.LoadInt32(&iconRequests); n != 1 {
		t.Errorf("the icon was fetched %d times, want once for the whole site", n)
	}

	// And it is on disk where the API will look for it.
	if _, err := os.Stat(IconPath(cfg.MediaDir, SiteKey(site.URL))); err != nil {
		t.Errorf("icon was not cached on disk: %v", err)
	}
}

// TestEnrichmentFallsBackToConventionalFaviconLocation covers the many sites
// that declare no icon but serve one at /favicon.ico.
func TestEnrichmentFallsBackToConventionalFaviconLocation(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Write([]byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x10, 0x10, 0x00, 0x00})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>No Icon Declared</title></head>
			<body><p>Body.</p></body></html>`)
	})
	site := httptest.NewServer(mux)
	defer site.Close()

	meta := enrichOne(t, site.URL+"/page")
	if meta["favicon_path"] == nil {
		t.Error("no icon was found at the conventional location")
	}
}

// TestEnrichmentRefusesAFaviconThatIsNotAnImage covers the common case of a
// site answering /favicon.ico with its HTML 404 page and a 200 status.
func TestEnrichmentRefusesAFaviconThatIsNotAnImage(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		// Note the 200: the status gives nothing away.
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!doctype html><html><body>Not found, sorry.</body></html>")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>Page</title></head>
			<body><p>A body with enough words in it to be extracted as content.</p></body></html>`)
	})
	site := httptest.NewServer(mux)
	defer site.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL: "http://wonky.test", MediaDir: filepath.Join(dir, "media"),
		EnrichTimeout: 10 * time.Second, EnrichAllowPrivate: true, DisableScreenshots: true, Version: "test",
	}
	st, err := store.Open(t.Context(), filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer st.Close()

	e := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Start(t.Context(), 1)
	defer e.Stop()

	id := store.IDForURL(site.URL + "/page")
	if _, _, err := st.Upsert(t.Context(), store.Bookmark{
		ID: id, URL: site.URL + "/page", Metadata: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}, func(x json.RawMessage) (json.RawMessage, error) { return x, nil }); err != nil {
		t.Fatalf("saving: %v", err)
	}
	e.Enqueue(id, false)

	// Wait for enrichment to finish by watching a field that will be set.
	waitForMetadata(t, st, id, func(m map[string]any) bool { return m["title"] != nil })

	b, err := st.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("reading bookmark: %v", err)
	}
	var meta map[string]any
	json.Unmarshal(b.Metadata, &meta)
	if meta["favicon_path"] != nil {
		t.Errorf("favicon_path = %v, want none when the response was HTML", meta["favicon_path"])
	}
	if _, err := os.Stat(IconPath(cfg.MediaDir, SiteKey(site.URL))); err == nil {
		t.Error("an HTML page was cached as an icon")
	}
}
