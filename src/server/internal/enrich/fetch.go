// Package enrich fills in a bookmark's metadata after it has been saved: the
// page title, its description, author and publication date, the article text,
// and optionally a screenshot from an external provider.
//
// Everything here runs in the background. A bookmark is saved and returned
// before any of it happens, so a slow or hostile site never holds up a write.
package enrich

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	trafilatura "github.com/markusmobius/go-trafilatura/v2"
	"golang.org/x/net/html"
)

// maxHTMLBytes caps how much of a page is read. Article extraction needs the
// whole document rather than just the head, so this is considerably larger
// than it was when only <meta> tags were wanted; long articles with inlined
// styles and scripts run past a megabyte without being unusual.
const maxHTMLBytes = 4 << 20 // 4 MiB

// maxImageBytes caps a screenshot download.
const maxImageBytes = 8 << 20 // 8 MiB

// excerptBytes is how much of an article stands in for a description when the
// page publishes none.
const excerptBytes = 1000

// maxTextBytes caps the stored article text. Extraction has already thrown
// away navigation and boilerplate by this point, so this is a guard against
// pathological documents rather than a normal trim.
const maxTextBytes = 1 << 20 // 1 MiB

// nonAuthors are link texts that extraction mistakes for a byline.
//
// A page that names no author but links its social profiles — usually with
// rel="me", which is a legitimate author signal — gets the *text* of that link
// read as the byline. krebsonsecurity.com has no author metadata at all and a
// footer reading `<a rel="me" href="...">Mastodon</a>`, so every article there
// came back authored by "Mastodon". A wrong byline is worse than none, so these
// are refused.
//
// Matching is on the whole value, case-insensitively: a real person called
// "Mastodon" is unlikely, but an article legitimately bylined "Ada Mastodon"
// must still come through.
var nonAuthors = []string{
	"mastodon", "twitter", "x", "bluesky", "facebook", "instagram",
	"linkedin", "github", "gitlab", "youtube", "tiktok", "threads",
	"rss", "feed", "atom", "email", "e-mail", "mail", "contact",
	"subscribe", "newsletter", "about", "home", "admin", "administrator",
	"share", "follow", "me", "author", "staff", "editor", "unknown",
	"null", "undefined",
}

// plausibleAuthor rejects the link texts above, and anything that is clearly
// not a name.
func plausibleAuthor(author string) bool {
	trimmed := strings.TrimSpace(author)
	if trimmed == "" {
		return false
	}
	folded := strings.ToLower(trimmed)
	for _, bad := range nonAuthors {
		if folded == bad {
			return false
		}
	}
	// A byline is a name, not a sentence or a URL.
	if strings.Contains(folded, "http://") || strings.Contains(folded, "https://") ||
		strings.ContainsAny(trimmed, "<>{}") {
		return false
	}
	return true
}

// PageInfo is what could be read from a page. Any field may be empty: pages
// that carry no author, no date or no extractable article are ordinary.
type PageInfo struct {
	Title       string
	Description string
	Author      string
	Published   time.Time
	Text        string
}

// FetchPageInfo retrieves a URL and extracts what it can describe about it.
func (e *Enricher) FetchPageInfo(ctx context.Context, rawURL string) (PageInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return PageInfo{}, err
	}
	req.Header.Set("User-Agent", e.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1")

	resp, err := e.client.Do(req)
	if err != nil {
		return PageInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return PageInfo{}, fmt.Errorf("fetching %s: unexpected status %s", rawURL, resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "html") {
		return PageInfo{}, fmt.Errorf("fetching %s: not an HTML document (%s)", rawURL, ct)
	}

	// The response URL, not the requested one: redirects mean the document's
	// own base may differ, and extraction resolves relative dates and links
	// against it.
	base := resp.Request.URL
	if base == nil {
		base, _ = url.Parse(rawURL)
	}

	return extract(io.LimitReader(resp.Body, maxHTMLBytes), base)
}

// extract parses a document and pulls out everything describable about it.
//
// Parsing is done once, here, with golang.org/x/net/html, which implements the
// WHATWG tree construction algorithm — the same error recovery a browser
// performs. Unclosed tags, misnested elements and documents truncated
// mid-attribute are repaired rather than rejected, so malformed input yields a
// partial answer instead of an error.
func extract(r io.Reader, pageURL *url.URL) (PageInfo, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return PageInfo{}, fmt.Errorf("parsing document: %w", err)
	}

	// Scanned before extraction, which prunes the tree in place: these are the
	// fallbacks for whatever the article extractor cannot find.
	head := scanHead(doc)

	info := PageInfo{
		Title:       head.Title,
		Description: head.Description,
		Author:      head.Author,
		Published:   head.Published,
	}

	res, err := trafilatura.ExtractDocument(doc, trafilatura.Options{
		OriginalURL:     pageURL,
		ExcludeComments: true,
		EnableLog:       false,
	})
	if err == nil && res != nil {
		// Extraction reads <meta>, JSON-LD and OpenGraph together and
		// normalises what it finds, so it is preferred wherever it has an
		// answer. A page with no extractable article still reaches here with
		// its metadata populated.
		if v := strings.TrimSpace(res.Metadata.Title); v != "" {
			info.Title = v
		}
		if v := strings.TrimSpace(res.Metadata.Description); v != "" {
			info.Description = v
		}
		if v := strings.TrimSpace(res.Metadata.Author); plausibleAuthor(v) {
			info.Author = v
		}
		if !res.Metadata.Date.IsZero() {
			info.Published = res.Metadata.Date
		}
		info.Text = res.ContentText
	}
	// A failed extraction is not a failed fetch. Thin pages — link dumps,
	// error pages, anything shorter than the extractor's own threshold —
	// return an error here while still having a perfectly good title, and a
	// bookmark to one of those should keep that title.

	info.Title = collapse(info.Title, 300)
	info.Description = collapse(info.Description, 1000)
	info.Author = collapse(info.Author, 200)
	info.Text = trimText(info.Text, maxTextBytes)
	return info, nil
}

// parseHead pulls the descriptive <meta> tags out of a document. It is the
// fallback path for anything article extraction could not determine.
func parseHead(r io.Reader) (PageInfo, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return PageInfo{}, fmt.Errorf("parsing document: %w", err)
	}
	info := scanHead(doc)
	info.Title = collapse(info.Title, 300)
	info.Description = collapse(info.Description, 1000)
	info.Author = collapse(info.Author, 200)
	return info, nil
}

// scanHead walks a parsed document for <title> and the descriptive <meta>
// tags, preferring OpenGraph over the plain ones.
func scanHead(doc *html.Node) PageInfo {
	var (
		info     PageInfo
		docTitle string
		ogTitle  string
		ogDesc   string
		metaDesc string
		author   string
		pubDate  string
	)

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if docTitle == "" {
					docTitle = textOf(n)
				}
			case "meta":
				var key, content string
				for _, a := range n.Attr {
					switch strings.ToLower(a.Key) {
					case "property", "name":
						key = strings.ToLower(a.Val)
					case "content":
						content = a.Val
					}
				}
				switch key {
				case "og:title":
					ogTitle = content
				case "og:description":
					ogDesc = content
				case "description":
					metaDesc = content
				case "author", "article:author", "dc.creator", "citation_author":
					if author == "" {
						author = content
					}
				case "article:published_time", "datepublished", "dc.date", "date":
					if pubDate == "" {
						pubDate = content
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	switch {
	case ogTitle != "":
		info.Title = ogTitle
	default:
		info.Title = docTitle
	}
	switch {
	case ogDesc != "":
		info.Description = ogDesc
	case metaDesc != "":
		info.Description = metaDesc
	}
	if plausibleAuthor(author) {
		info.Author = author
	}
	if pubDate != "" {
		for _, layout := range []string{
			time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05", "2006-01-02",
		} {
			if t, err := time.Parse(layout, strings.TrimSpace(pubDate)); err == nil {
				info.Published = t
				break
			}
		}
	}
	return info
}

// textOf concatenates an element's immediate text children.
func textOf(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	}
	return strings.TrimSpace(b.String())
}

func collapse(s string, max int) string {
	return truncate(strings.Join(strings.Fields(s), " "), max)
}

// trimText caps the article text without collapsing its paragraph breaks.
func trimText(s string, max int) string {
	return truncate(strings.TrimSpace(s), max)
}

// truncate caps a string at max bytes without splitting a UTF-8 sequence,
// appending an ellipsis when it had to cut.
func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	// Back off any partial rune left at the boundary.
	for len(cut) > 0 {
		if r, _ := utf8.DecodeLastRuneInString(cut); r != utf8.RuneError {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return strings.TrimSpace(cut) + "\u2026"
}
