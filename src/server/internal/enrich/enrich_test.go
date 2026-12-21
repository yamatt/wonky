package enrich

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// headInfo parses doc and scans its <head> the way extract() does before
// running article extraction: scanHead's result, clamped the same way. These
// tests want exactly that fallback behaviour, not the full extraction
// pipeline, so there is no production function left to call directly for it.
func headInfo(t *testing.T, doc string) PageInfo {
	t.Helper()
	parsed, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	info := scanHead(parsed)
	info.Title = collapse(info.Title, 300)
	info.Description = collapse(info.Description, 1000)
	info.Author = collapse(info.Author, 200)
	return info
}

func TestParseHeadPrefersOpenGraph(t *testing.T) {
	doc := `<!doctype html><html><head>
	  <title>Plain title</title>
	  <meta name="description" content="Plain description">
	  <meta property="og:title" content="Social title">
	  <meta property="og:description" content="Social   description">
	</head><body><title>ignored</title></body></html>`

	info := headInfo(t, doc)
	if info.Title != "Social title" {
		t.Errorf("title = %q, want the og:title", info.Title)
	}
	if info.Description != "Social description" {
		t.Errorf("description = %q, want the collapsed og:description", info.Description)
	}
}

func TestParseHeadFallsBackToPlainTags(t *testing.T) {
	doc := `<html><head><title>  Just a title  </title>
	  <meta name="description" content="Just a description"></head><body></body></html>`

	info := headInfo(t, doc)
	if info.Title != "Just a title" {
		t.Errorf("title = %q, want it trimmed", info.Title)
	}
	if info.Description != "Just a description" {
		t.Errorf("description = %q", info.Description)
	}
}

func TestParseHeadHandlesNothingUseful(t *testing.T) {
	info := headInfo(t, `<html><body><p>hello</p></body></html>`)
	if info.Title != "" || info.Description != "" {
		t.Errorf("got %+v, want empty fields", info)
	}
}

func TestParseHeadTruncatesVeryLongText(t *testing.T) {
	long := strings.Repeat("a", 2000)
	info := headInfo(t, `<html><head><title>`+long+`</title></head>`)
	if len([]rune(info.Title)) > 310 {
		t.Errorf("title is %d runes, want it truncated", len([]rune(info.Title)))
	}
}

func TestExpandProviderURL(t *testing.T) {
	cases := []struct{ template, want string }{
		{"https://shots.example/get?url={url}", "https://shots.example/get?url=https%3A%2F%2Fexample.com%2Fa"},
		{"https://shots.example/get/{url_raw}", "https://shots.example/get/https://example.com/a"},
		{"https://shots.example/get?url={url}&key={key}", "https://shots.example/get?url=https%3A%2F%2Fexample.com%2Fa&key=secret"},
		{"https://image.thum.io/get/width/1200", "https://image.thum.io/get/width/1200/https://example.com/a"},
	}
	for _, c := range cases {
		if got := expandProviderURL(c.template, "https://example.com/a", "secret"); got != c.want {
			t.Errorf("expandProviderURL(%q) = %q, want %q", c.template, got, c.want)
		}
	}
}

func TestEmptyField(t *testing.T) {
	meta := map[string]any{"title": "set", "blank": "   ", "nil": nil, "number": 1}
	cases := map[string]bool{"title": false, "blank": true, "nil": true, "missing": true, "number": false}
	for key, want := range cases {
		if got := emptyField(meta, key); got != want {
			t.Errorf("emptyField(%q) = %v, want %v", key, got, want)
		}
	}
}

// TestPlausibleAuthor covers the byline filter: a page that links its social
// profiles rather than naming an author must not be credited to the platform.
func TestPlausibleAuthor(t *testing.T) {
	rejected := []string{
		"", "   ", "Mastodon", "mastodon", "MASTODON", "Twitter", "RSS",
		"Email", "subscribe", "Unknown", "null", "admin",
		"https://infosec.exchange/@briankrebs",
		"<script>alert(1)</script>",
	}
	for _, a := range rejected {
		if plausibleAuthor(a) {
			t.Errorf("plausibleAuthor(%q) = true, want it refused", a)
		}
	}

	accepted := []string{
		"Brian Krebs", "Grace Hopper", "Ada Lovelace",
		"Robert Griesemer; Ian Lance Taylor",
		"Ada Mastodon",   // a real name that contains a platform name
		"Mastodon Jones", // likewise
		"Jean-Luc Picard", "李雷", "O'Brien",
	}
	for _, a := range accepted {
		if !plausibleAuthor(a) {
			t.Errorf("plausibleAuthor(%q) = false, want it accepted", a)
		}
	}
}
