package enrich

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parsing %q: %v", raw, err)
	}
	return u
}

// article is a document with enough prose to clear the extractor's minimum
// length, which short fixtures do not reach.
const article = `<article>
  <h1>Why SQLite Is Enough</h1>
  <p>A single file on a single volume carries a surprising amount of traffic,
     and the operational cost of not running a database server is easy to
     underestimate until you have done it once.</p>
  <p>Write-ahead logging turns the classic reader-writer contention problem
     into something that a personal bookmarking service will never notice,
     because the write rate is bounded by how fast a person can paste a URL.</p>
</article>`

func TestExtractReadsAuthorAndDateFromJSONLD(t *testing.T) {
	doc := `<!doctype html><html><head>
	  <title>Site Name | A Post</title>
	  <script type="application/ld+json">
	  {"@context":"https://schema.org","@type":"NewsArticle",
	   "headline":"Why SQLite Is Enough",
	   "author":{"@type":"Person","name":"Grace Hopper"},
	   "datePublished":"2023-11-02T08:30:00+00:00"}
	  </script></head><body>` + article + `</body></html>`

	info, err := extract(strings.NewReader(doc), mustURL(t, "https://example.com/post"))
	if err != nil {
		t.Fatalf("extracting: %v", err)
	}
	if info.Author != "Grace Hopper" {
		t.Errorf("author = %q, want %q", info.Author, "Grace Hopper")
	}
	if got := info.Published.UTC().Format("2006-01-02"); got != "2023-11-02" {
		t.Errorf("published = %q, want 2023-11-02", got)
	}
	if !strings.Contains(info.Text, "write-ahead logging") &&
		!strings.Contains(strings.ToLower(info.Text), "write-ahead logging") {
		t.Errorf("article text missing the body: %q", info.Text)
	}
	if strings.Contains(info.Text, "Site Name") {
		t.Errorf("article text picked up chrome: %q", info.Text)
	}
}

func TestExtractReadsAuthorAndDateFromMetaTags(t *testing.T) {
	doc := `<!doctype html><html><head>
	  <title>A Post</title>
	  <meta name="author" content="Ada Lovelace">
	  <meta property="article:published_time" content="2024-03-05T10:00:00Z">
	  </head><body>` + article + `</body></html>`

	info, err := extract(strings.NewReader(doc), mustURL(t, "https://example.com/post"))
	if err != nil {
		t.Fatalf("extracting: %v", err)
	}
	if info.Author != "Ada Lovelace" {
		t.Errorf("author = %q, want %q", info.Author, "Ada Lovelace")
	}
	if got := info.Published.UTC().Format("2006-01-02"); got != "2024-03-05" {
		t.Errorf("published = %q, want 2024-03-05", got)
	}
}

// TestExtractSurvivesMalformedHTML is the requirement that the extractor cope
// with broken markup: every one of these is invalid, and none may error,
// panic or hang. Parsing goes through the WHATWG tree construction algorithm,
// so each is repaired the way a browser repairs it.
func TestExtractSurvivesMalformedHTML(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		// wantText is true when the fixture contains the article and the
		// repaired tree should still yield it.
		wantText bool
		wantitle string
	}{
		{
			name: "unclosed tags",
			doc: `<html><head><title>Unclosed</title>
				<body><div><p>First para with <b>bold that never closes
				<p>Second para` + article,
			wantText: true,
		},
		{
			name: "misnested",
			doc: `<!doctype html><title>Misnested</title>
				<table><p>paragraph inside a table before any row
				<tr><td><div>cell` + article + `</div></table>`,
			wantText: true,
		},
		{
			name: "truncated mid-attribute",
			doc:  `<title>Truncated<meta name="author" content="Alan T`,
			// An unclosed <title> is RCDATA, so everything after it is title
			// text. That is what a browser does too, so it is the correct
			// reading of a broken document rather than a defect.
			wantitle: `Truncated<meta name="author" content="Alan T`,
		},
		{
			name: "script containing markup",
			doc: `<title>Scripted</title>
				<script>var x = "<p>not a real paragraph</p>";</script>` + article,
			wantText: true,
		},
		{
			name:     "no head at all",
			doc:      article,
			wantText: true,
		},
		{
			name: "empty document",
			doc:  ``,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			done := make(chan struct{})
			var info PageInfo
			var err error
			go func() {
				defer close(done)
				info, err = extract(strings.NewReader(c.doc), mustURL(t, "https://example.com/x"))
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("extraction hung on malformed input")
			}
			if err != nil {
				t.Fatalf("malformed input returned an error: %v", err)
			}
			if c.wantText && !strings.Contains(info.Text, "single volume") {
				t.Errorf("the article was not recovered from repaired markup, text = %q", info.Text)
			}
			if c.wantitle != "" && info.Title != c.wantitle {
				t.Errorf("title = %q, want %q", info.Title, c.wantitle)
			}
			if strings.Contains(info.Text, "not a real paragraph") {
				t.Error("script contents leaked into the article text")
			}
			if strings.Contains(info.Text, "\uFFFD") {
				t.Error("extraction produced replacement characters")
			}
		})
	}
}

// TestExtractKeepsMetadataWhenThereIsNoArticle covers thin pages — error
// pages, link dumps — where content extraction legitimately finds nothing.
// The title must survive, because a bookmark to one of those still needs one.
func TestExtractKeepsMetadataWhenThereIsNoArticle(t *testing.T) {
	doc := `<!doctype html><html><head>
	  <title>404: Not Found</title>
	  <meta property="og:description" content="That page has moved.">
	  </head><body><p>Sorry.</p></body></html>`

	info, err := extract(strings.NewReader(doc), mustURL(t, "https://example.com/gone"))
	if err != nil {
		t.Fatalf("extracting: %v", err)
	}
	if info.Title != "404: Not Found" {
		t.Errorf("title = %q, want it kept despite there being no article", info.Title)
	}
	if info.Description != "That page has moved." {
		t.Errorf("description = %q", info.Description)
	}
}

func TestExtractTruncatesOversizeFields(t *testing.T) {
	long := strings.Repeat("словоword ", 3000) // multi-byte, to catch a split rune
	doc := `<!doctype html><html><head><title>` + long + `</title>
	  <meta name="description" content="` + long + `"></head><body>` + article + `</body></html>`

	info, err := extract(strings.NewReader(doc), mustURL(t, "https://example.com/long"))
	if err != nil {
		t.Fatalf("extracting: %v", err)
	}
	if len(info.Title) > 310 {
		t.Errorf("title is %d bytes, want it truncated", len(info.Title))
	}
	if len(info.Description) > 1010 {
		t.Errorf("description is %d bytes, want it truncated", len(info.Description))
	}
	for _, s := range []string{info.Title, info.Description} {
		if strings.ContainsRune(s, '\uFFFD') {
			t.Errorf("truncation split a UTF-8 sequence: %q", s)
		}
	}
}

func TestTruncateDoesNotSplitRunes(t *testing.T) {
	// "é" is two bytes, so a cut at an odd length lands mid-rune.
	s := strings.Repeat("é", 50)
	for max := 1; max < 100; max++ {
		got := truncate(s, max)
		if strings.ContainsRune(got, '\uFFFD') {
			t.Fatalf("truncate(%d) split a rune: %q", max, got)
		}
	}
}
