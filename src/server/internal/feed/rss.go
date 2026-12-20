// Package feed renders the public RSS feed of recent bookmarks.
package feed

import (
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"strings"
	"time"

	"github.com/yamatt/wonky/src/server/internal/markdown"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// ContentType is what /feed.xml is served as.
const ContentType = "application/rss+xml; charset=utf-8"

type rss struct {
	XMLName   xml.Name `xml:"rss"`
	Version   string   `xml:"version,attr"`
	AtomNS    string   `xml:"xmlns:atom,attr"`
	ContentNS string   `xml:"xmlns:content,attr"`
	Channel   channel  `xml:"channel"`
}

type channel struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	Description string    `xml:"description"`
	Generator   string    `xml:"generator"`
	Updated     string    `xml:"lastBuildDate,omitempty"`
	SelfLink    atomLink  `xml:"atom:link"`
	Items       []rssItem `xml:"item"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type rssItem struct {
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	GUID        guid     `xml:"guid"`
	PubDate     string   `xml:"pubDate"`
	Description string   `xml:"description,omitempty"`
	Categories  []string `xml:"category,omitempty"`
	Enclosure   *enclose `xml:"enclosure,omitempty"`
}

type guid struct {
	Value       string `xml:",chardata"`
	IsPermaLink bool   `xml:"isPermaLink,attr"`
}

type enclose struct {
	URL  string `xml:"url,attr"`
	Type string `xml:"type,attr"`
}

// Options describe the instance the feed belongs to.
type Options struct {
	Title   string
	BaseURL string
	Version string
}

// WriteRSS renders bookmarks as an RSS 2.0 document.
func WriteRSS(w io.Writer, bookmarks []store.Bookmark, opts Options) error {
	base := strings.TrimSuffix(opts.BaseURL, "/")

	doc := rss{
		Version:   "2.0",
		AtomNS:    "http://www.w3.org/2005/Atom",
		ContentNS: "http://purl.org/rss/1.0/modules/content/",
		Channel: channel{
			Title:       opts.Title,
			Link:        base + "/",
			Description: "Bookmarks shared from " + opts.Title,
			Generator:   "Wonky " + opts.Version,
			SelfLink: atomLink{
				Href: base + "/feed.xml",
				Rel:  "self",
				Type: "application/rss+xml",
			},
		},
	}

	if len(bookmarks) > 0 {
		doc.Channel.Updated = bookmarks[0].CreatedAt.UTC().Format(time.RFC1123Z)
	}

	for _, b := range bookmarks {
		meta := decodeMetadata(b.Metadata)

		title := strings.TrimSpace(meta["title"])
		if title == "" {
			title = b.URL
		}

		// An item's description is HTML, as nearly every feed in existence
		// treats it: escaped on the way into the XML, and unescaped and
		// rendered by the reader. That is what lets a note's Markdown arrive
		// as formatting rather than as asterisks.
		//
		// The page's own description, or failing that the opening of its
		// article. Unlike an ActivityPub note there is no length to work
		// around here — feed readers show long descriptions happily — so the
		// whole excerpt goes in rather than a trimmed one. It is somebody
		// else's text rather than Markdown anyone wrote here, so it is escaped
		// into a paragraph rather than parsed.
		var description strings.Builder
		summary := strings.TrimSpace(meta["description"])
		if summary == "" {
			summary = strings.TrimSpace(meta["excerpt"])
		}
		if summary != "" {
			description.WriteString("<p>")
			description.WriteString(html.EscapeString(summary))
			description.WriteString("</p>")
		}
		// Notes are the person's own commentary, written in Markdown and
		// rendered here by the same package that renders them for federation.
		description.WriteString(markdown.Render(b.Notes))

		item := rssItem{
			Title:       title,
			Link:        b.URL,
			GUID:        guid{Value: base + "/b/" + b.ID, IsPermaLink: false},
			PubDate:     b.CreatedAt.UTC().Format(time.RFC1123Z),
			Description: description.String(),
			Categories:  b.Tags,
		}
		if shot := strings.TrimSpace(meta["screenshot_path"]); shot != "" {
			item.Enclosure = &enclose{URL: base + shot, Type: "image/webp"}
		}
		doc.Channel.Items = append(doc.Channel.Items, item)
	}

	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Flush()
}

// decodeMetadata pulls the string fields out of a metadata document, ignoring
// anything of another shape.
func decodeMetadata(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return out
	}
	for k, v := range generic {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
