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
	"slices"
	"strconv"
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

// maxFeedURLBytes is the longest feed address worth keeping. It is returned
// with every bookmark in a listing, so a page does not get to make it huge.
const maxFeedURLBytes = 2048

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
	// Words is how many words the extracted article holds, counted before
	// Text is capped, so a very long article is not reported as short.
	Words int
	// IconURL is the page's favicon, resolved against the document. Empty when
	// the page declares none, in which case the site's /favicon.ico is worth
	// trying: plenty of sites still rely on that convention alone.
	IconURL string
	// FeedURL is the RSS or Atom feed the page declares, resolved against the
	// document. Empty when it declares none; unlike an icon, there is no
	// conventional address worth guessing at.
	FeedURL string

	// baseHref is whatever <base href> the document declared, used to resolve
	// IconURL and FeedURL. Not exported: callers want the resolved address, not the
	// ingredients.
	baseHref string
}

// iconCandidate is one <link rel="icon"> the document offered.
type iconCandidate struct {
	href  string
	rel   string // "icon" or "apple-touch-icon"
	sizes string // the sizes attribute, if any
}

// bestIcon picks among a document's declared icons.
//
// Preference goes to a plain rel="icon" over an apple-touch-icon, which is
// usually a large launcher image rather than something to show at 16 pixels,
// and among equals to the largest declared size — a scaled-down big icon looks
// better than a scaled-up small one. Sites commonly declare several.
func bestIcon(candidates []iconCandidate) string {
	best := -1
	bestScore := 0
	for i, c := range candidates {
		score := iconArea(c.sizes)
		if c.rel == "apple-touch-icon" {
			// Ranked below any ordinary icon, whatever its size. The score
			// goes negative, so the first candidate has to be taken on its
			// own terms rather than compared against a starting floor —
			// otherwise a page offering only an apple-touch icon gets none.
			score -= 1 << 30
		}
		if best < 0 || score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return ""
	}
	return candidates[best].href
}

// iconArea reads a sizes attribute such as "32x32" or "any". Unparseable or
// absent sizes score zero, which keeps a plain icon ahead of an apple-touch
// one without putting it above a sized icon.
func iconArea(sizes string) int {
	if sizes == "" {
		return 0
	}
	if sizes == "any" {
		// Usually an SVG, which scales to whatever is needed.
		return 1 << 20
	}
	best := 0
	for _, token := range strings.Fields(sizes) {
		w, h, ok := strings.Cut(token, "x")
		if !ok {
			continue
		}
		wi, err1 := strconv.Atoi(w)
		hi, err2 := strconv.Atoi(h)
		if err1 != nil || err2 != nil {
			continue
		}
		if wi*hi > best {
			best = wi * hi
		}
	}
	return best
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
		info.Words = CountWords(res.ContentText)
	}
	// A failed extraction is not a failed fetch. Thin pages — link dumps,
	// error pages, anything shorter than the extractor's own threshold —
	// return an error here while still having a perfectly good title, and a
	// bookmark to one of those should keep that title.

	info.Title = collapse(info.Title, 300)
	info.Description = collapse(info.Description, 1000)
	info.Author = collapse(info.Author, 200)
	info.IconURL = resolveIcon(head.IconURL, head.baseHref, pageURL)
	info.FeedURL = resolveHref(head.FeedURL, head.baseHref, pageURL)
	if len(info.FeedURL) > maxFeedURLBytes {
		info.FeedURL = ""
	}
	info.Text = trimText(info.Text, maxTextBytes)
	return info, nil
}

// scanHead walks a parsed document for <title> and the descriptive <meta>
// tags, preferring OpenGraph over the plain ones.
func scanHead(doc *html.Node) PageInfo {
	var (
		info           PageInfo
		docTitle       string
		ogTitle        string
		ogDesc         string
		metaDesc       string
		author         string
		pubDate        string
		baseHref       string
		iconCandidates []iconCandidate
	)

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if docTitle == "" {
					docTitle = textOf(n)
				}
			case "base":
				for _, a := range n.Attr {
					if strings.EqualFold(a.Key, "href") && baseHref == "" {
						baseHref = a.Val
					}
				}
			case "link":
				var rel, href string
				var sizes, mediaType string
				for _, a := range n.Attr {
					switch strings.ToLower(a.Key) {
					case "rel":
						rel = strings.ToLower(a.Val)
					case "href":
						href = a.Val
					case "sizes":
						sizes = strings.ToLower(a.Val)
					case "type":
						mediaType = a.Val
					}
				}
				// The first feed declared wins: a site listing several puts
				// its main one ahead of the likes of a comments feed.
				if info.FeedURL == "" && isFeedLink(rel, mediaType) {
					info.FeedURL = strings.TrimSpace(href)
				}
				// rel is a space-separated token list: "shortcut icon" is one
				// value with two tokens, not a rel of "shortcut".
				for _, token := range strings.Fields(rel) {
					if href == "" {
						break
					}
					if token == "icon" || token == "apple-touch-icon" {
						iconCandidates = append(iconCandidates, iconCandidate{
							href:  href,
							rel:   token,
							sizes: sizes,
						})
						break
					}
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
	info.IconURL = bestIcon(iconCandidates)
	info.baseHref = baseHref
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

// isFeedLink reports whether a <link> with these attributes declares an RSS or
// Atom feed. rel="alternate" alone is not enough: it also marks translations.
func isFeedLink(rel, mediaType string) bool {
	if !slices.Contains(strings.Fields(rel), "alternate") {
		return false
	}
	// The type may carry parameters, such as a charset.
	mediaType, _, _ = strings.Cut(mediaType, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "application/rss+xml", "application/atom+xml":
		return true
	}
	return false
}

// resolveHref turns a reference found in a document into an absolute http(s)
// URL, or "" if it is missing or is anything else — a data: or javascript:
// URL, say.
func resolveHref(href, baseHref string, pageURL *url.URL) string {
	href = strings.TrimSpace(href)
	if pageURL == nil || href == "" {
		return ""
	}
	base := pageURL
	if baseHref != "" {
		if u, err := base.Parse(baseHref); err == nil {
			base = u
		}
	}
	u, err := base.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

// resolveIcon turns a declared icon reference into an absolute http(s) URL.
//
// A missing or unusable one falls back to /favicon.ico at the page's own
// origin, which is still how a great many sites publish theirs. data: URLs are
// refused: they are not worth storing, and feeding one to an HTTP client would
// fail anyway.
func resolveIcon(href, baseHref string, pageURL *url.URL) string {
	if pageURL == nil {
		return ""
	}

	if resolved := resolveHref(href, baseHref, pageURL); resolved != "" {
		return resolved
	}

	// The conventional location, relative to the origin rather than the page.
	fallback := &url.URL{Scheme: pageURL.Scheme, Host: pageURL.Host, Path: "/favicon.ico"}
	if fallback.Scheme != "http" && fallback.Scheme != "https" {
		return ""
	}
	return fallback.String()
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
