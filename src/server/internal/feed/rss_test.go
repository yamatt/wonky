package feed_test

import (
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/feed"
	"github.com/yamatt/wonky/src/server/internal/store"
)

func TestWriteRSS(t *testing.T) {
	created := time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC)
	bookmarks := []store.Bookmark{
		{
			ID:        "abcdef012345",
			URL:       "https://example.com/a",
			Metadata:  json.RawMessage(`{"title":"Alpha","description":"About alpha","screenshot_path":"/media/abcdef012345.webp"}`),
			Notes:     "Read later",
			Tags:      []string{"reading", "tools"},
			CreatedAt: created,
		},
		{
			ID:        "0123456789ab",
			URL:       "https://example.org/b",
			Metadata:  json.RawMessage(`{}`),
			CreatedAt: created.Add(-time.Hour),
		},
	}

	var out strings.Builder
	err := feed.WriteRSS(&out, bookmarks, feed.Options{
		Title:   "My Bookmarks",
		BaseURL: "https://wonky.example/",
		Version: "1.2.3",
	})
	if err != nil {
		t.Fatalf("writing feed: %v", err)
	}
	body := out.String()

	if !strings.HasPrefix(body, xml.Header) {
		t.Error("feed does not start with an XML declaration")
	}

	// It must parse as XML, which is the thing readers actually care about.
	var parsed struct {
		Channel struct {
			Title string `xml:"title"`
			// The channel carries both <link> and <atom:link>. The namespaced
			// field is declared first so it takes the Atom one, leaving the
			// plain element for Link.
			SelfLink struct {
				Href string `xml:"href,attr"`
				Rel  string `xml:"rel,attr"`
			} `xml:"http://www.w3.org/2005/Atom link"`
			Link  string `xml:"link"`
			Items []struct {
				Title       string   `xml:"title"`
				Link        string   `xml:"link"`
				Description string   `xml:"description"`
				PubDate     string   `xml:"pubDate"`
				Categories  []string `xml:"category"`
				Enclosure   struct {
					URL string `xml:"url,attr"`
				} `xml:"enclosure"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("feed is not well-formed XML: %v\n%s", err, body)
	}

	if parsed.Channel.Title != "My Bookmarks" {
		t.Errorf("channel title = %q", parsed.Channel.Title)
	}
	if parsed.Channel.Link != "https://wonky.example/" {
		t.Errorf("channel link = %q, want the base URL with one slash", parsed.Channel.Link)
	}
	if parsed.Channel.SelfLink.Href != "https://wonky.example/feed.xml" || parsed.Channel.SelfLink.Rel != "self" {
		t.Errorf("atom self link = %+v, want it pointing at /feed.xml", parsed.Channel.SelfLink)
	}
	if len(parsed.Channel.Items) != 2 {
		t.Fatalf("got %d items, want 2", len(parsed.Channel.Items))
	}

	first := parsed.Channel.Items[0]
	if first.Title != "Alpha" {
		t.Errorf("item title = %q", first.Title)
	}
	if first.Link != "https://example.com/a" {
		t.Errorf("item link = %q", first.Link)
	}
	if !strings.Contains(first.Description, "About alpha") || !strings.Contains(first.Description, "Read later") {
		t.Errorf("item description = %q, want the description and the note", first.Description)
	}
	if first.Enclosure.URL != "https://wonky.example/media/abcdef012345.webp" {
		t.Errorf("enclosure = %q, want an absolute screenshot URL", first.Enclosure.URL)
	}
	if _, err := time.Parse(time.RFC1123Z, first.PubDate); err != nil {
		t.Errorf("pubDate %q is not RFC 1123: %v", first.PubDate, err)
	}
	// Tags surface as RSS categories, which is what readers understand.
	if len(first.Categories) != 2 || first.Categories[0] != "reading" {
		t.Errorf("categories = %v, want the bookmark's tags", first.Categories)
	}

	// A bookmark with no title falls back to its URL.
	if parsed.Channel.Items[1].Title != "https://example.org/b" {
		t.Errorf("untitled item = %q, want the URL", parsed.Channel.Items[1].Title)
	}
}

func TestWriteRSSEscapesContent(t *testing.T) {
	var out strings.Builder
	err := feed.WriteRSS(&out, []store.Bookmark{{
		ID:        "abcdef012345",
		URL:       "https://example.com/?a=1&b=2",
		Metadata:  json.RawMessage(`{"title":"<script>alert(1)</script>"}`),
		CreatedAt: time.Now().UTC(),
	}}, feed.Options{Title: "T", BaseURL: "https://wonky.example"})
	if err != nil {
		t.Fatalf("writing feed: %v", err)
	}

	body := out.String()
	if strings.Contains(body, "<script>") {
		t.Error("a title containing markup was not escaped")
	}
	if !strings.Contains(body, "&amp;b=2") {
		t.Error("an ampersand in a URL was not escaped")
	}
}

func TestWriteRSSWithNoBookmarks(t *testing.T) {
	var out strings.Builder
	if err := feed.WriteRSS(&out, nil, feed.Options{Title: "T", BaseURL: "https://wonky.example"}); err != nil {
		t.Fatalf("writing an empty feed: %v", err)
	}
	if !strings.Contains(out.String(), "<channel>") {
		t.Error("an empty feed has no channel element")
	}
}

// TestWriteRSSFallsBackToExcerpt covers a page that publishes no description
// of its own: the feed item would otherwise carry only a title and a link.
func TestWriteRSSFallsBackToExcerpt(t *testing.T) {
	created := time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)
	bookmarks := []store.Bookmark{
		{
			ID:  "aaaaaaaaaaaa",
			URL: "https://krebsonsecurity.example/post",
			// No description: the shape krebsonsecurity.com actually serves.
			Metadata:  json.RawMessage(`{"title":"No Description","excerpt":"The recent proliferation of easy to use attack platforms."}`),
			CreatedAt: created,
		},
		{
			ID:  "bbbbbbbbbbbb",
			URL: "https://example.com/described",
			// Both present should never happen, but if it did the author wins.
			Metadata:  json.RawMessage(`{"title":"Described","description":"What the author wrote.","excerpt":"The opening words instead."}`),
			CreatedAt: created.Add(-time.Hour),
		},
	}

	var out strings.Builder
	if err := feed.WriteRSS(&out, bookmarks, feed.Options{
		Title: "My Bookmarks", BaseURL: "https://wonky.example/", Version: "1.2.3",
	}); err != nil {
		t.Fatalf("writing feed: %v", err)
	}
	body := out.String()

	if !strings.Contains(body, "The recent proliferation of easy to use attack platforms.") {
		t.Error("a bookmark with no description got no excerpt in the feed")
	}
	if !strings.Contains(body, "What the author wrote.") {
		t.Error("the author's own description was dropped")
	}
	if strings.Contains(body, "The opening words instead.") {
		t.Error("the excerpt displaced a description the author had written")
	}
}

// TestWriteRSSRendersNoteMarkdown covers the note's trip into a feed reader.
// An item's description is HTML by convention, so Markdown belongs there
// rendered: a reader showing `**this**` with the asterisks would be the bug.
func TestWriteRSSRendersNoteMarkdown(t *testing.T) {
	var out strings.Builder
	err := feed.WriteRSS(&out, []store.Bookmark{{
		ID:        "abcdef012345",
		URL:       "https://example.com/a",
		Metadata:  json.RawMessage(`{"description":"Alpha & Omega"}`),
		Notes:     "**Essential**, see [the appendix](https://example.com/appendix).",
		CreatedAt: time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC),
	}}, feed.Options{Title: "My Bookmarks", BaseURL: "https://wonky.example", Version: "1.2.3"})
	if err != nil {
		t.Fatalf("writing feed: %v", err)
	}

	var parsed struct {
		Channel struct {
			Items []struct {
				Description string `xml:"description"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal([]byte(out.String()), &parsed); err != nil {
		t.Fatalf("feed does not parse: %v", err)
	}
	// What the reader gets after XML unescaping: the HTML it will render.
	description := parsed.Channel.Items[0].Description

	for _, want := range []string{
		"<strong>Essential</strong>",
		`<a href="https://example.com/appendix"`,
		// The page's own description is not Markdown and is not parsed as it;
		// its ampersand survives as an ampersand.
		"<p>Alpha &amp; Omega</p>",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("description = %q, want it to contain %s", description, want)
		}
	}
	if strings.Contains(description, "**") {
		t.Errorf("the Markdown source reached the feed: %q", description)
	}
}
