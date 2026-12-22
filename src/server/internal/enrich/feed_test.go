package enrich

import (
	"net/url"
	"strings"
	"testing"
)

func TestExtractFindsTheDeclaredFeed(t *testing.T) {
	page, err := url.Parse("https://example.com/notes/one/")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, head, want string
	}{
		{"atom, relative to the origin",
			`<link rel="alternate" type="application/atom+xml" href="/feed.atom">`,
			"https://example.com/feed.atom"},
		{"rss, relative to the page",
			`<link rel="alternate" type="application/rss+xml" href="rss.xml">`,
			"https://example.com/notes/one/rss.xml"},
		{"relative to a declared base",
			`<base href="https://cdn.example.net/x/"><link rel="alternate" type="application/rss+xml" href="rss.xml">`,
			"https://cdn.example.net/x/rss.xml"},
		{"case and parameters are ignored",
			`<link rel="Alternate" type="Application/RSS+XML; charset=utf-8" href="https://feeds.example.org/a">`,
			"https://feeds.example.org/a"},
		{"the first of several",
			`<link rel="alternate" type="application/rss+xml" href="/feed/">
			 <link rel="alternate" type="application/rss+xml" href="/comments/feed/">`,
			"https://example.com/feed/"},
		{"a translation is not a feed",
			`<link rel="alternate" hreflang="de" href="/de/">`, ""},
		{"a feed type without rel=alternate is not a declaration",
			`<link rel="preload" type="application/rss+xml" href="/feed/">`, ""},
		{"no address", `<link rel="alternate" type="application/rss+xml">`, ""},
		{"a scheme a browser should not be handed",
			`<link rel="alternate" type="application/rss+xml" href="javascript:alert(1)">`, ""},
		{"an absurdly long address",
			`<link rel="alternate" type="application/rss+xml" href="/` + strings.Repeat("a", maxFeedURLBytes) + `">`, ""},
		{"none declared", ``, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			info, err := extract(strings.NewReader(
				"<!doctype html><html><head><title>t</title>"+c.head+"</head><body>hi</body></html>"), page)
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if info.FeedURL != c.want {
				t.Errorf("FeedURL = %q, want %q", info.FeedURL, c.want)
			}
		})
	}
}
