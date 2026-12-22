package feed

import (
	"io"
	"net/url"
	"strings"

	"github.com/yamatt/wonky/src/server/internal/markdown"
	"github.com/yamatt/wonky/src/server/internal/store"
	"github.com/yamatt/wonky/src/server/internal/textutil"
)

// GemtextContentType is what /bookmarks.gmi is served as.
const GemtextContentType = "text/gemini; charset=utf-8"

// gemtextSummaryRunes is how much of a page's description or excerpt is shown.
// This is a page to read down rather than a feed to be opened item by item.
const gemtextSummaryRunes = 300

// WriteGemtext renders bookmarks as gemtext, the page format of the Gemini
// protocol. tag is the filter they were listed with, if any.
//
// Each bookmark's link line starts with its date, which is what makes the page
// something a Gemini client can subscribe to:
// https://geminiprotocol.net/docs/companion/subscription.gmi
//
// The format is decided line by line and has no escaping, so everything
// written here is either kept to one line or written as a quote. Otherwise a
// page's title or description could add links and headings of its own.
func WriteGemtext(w io.Writer, bookmarks []store.Bookmark, tag string, opts Options) error {
	home := strings.TrimSuffix(opts.BaseURL, "/") + "/"
	// Only links within this instance need it, and Lines drops those without.
	base, _ := url.Parse(home)

	title, more := oneLine(opts.Title), home
	if tag != "" {
		title += ": " + tag
		more += "?tag=" + url.QueryEscape(tag)
	}

	var sb strings.Builder
	sb.WriteString("# " + title + "\n\n")
	if len(bookmarks) == 0 {
		sb.WriteString("No bookmarks here yet.\n\n")
	}

	for _, b := range bookmarks {
		meta := decodeMetadata(b.Metadata)

		name := oneLine(meta["title"])
		if name == "" {
			name = b.URL
		}
		sb.WriteString("=> " + strings.ReplaceAll(b.URL, " ", "%20") +
			" " + b.CreatedAt.UTC().Format("2006-01-02") + " " + name + "\n")

		summary := oneLine(meta["description"])
		if summary == "" {
			summary = oneLine(meta["excerpt"])
		}
		if summary != "" {
			sb.WriteString(textLine(textutil.TruncateRunes(summary, gemtextSummaryRunes)) + "\n")
		}

		lines, links := markdown.Lines(b.Notes, base)
		for _, line := range lines {
			sb.WriteString("> " + line + "\n")
		}
		for _, link := range links {
			sb.WriteString(strings.TrimRight("=> "+link.URL+" "+link.Label, " ") + "\n")
		}

		if len(b.Tags) > 0 {
			sb.WriteString("Tags: " + strings.Join(b.Tags, ", ") + "\n")
		}
		sb.WriteString("\n")
	}

	sb.WriteString("=> " + more + " See these on the web\n")
	_, err := io.WriteString(w, sb.String())
	return err
}

// textLine keeps a line of somebody else's text from being read as anything
// but text, should it happen to start the way a link or heading does. A
// leading space is enough: line types are recognised at the very start.
func textLine(s string) string {
	for _, prefix := range []string{"=>", "#", "* ", ">", "```"} {
		if strings.HasPrefix(s, prefix) {
			return " " + s
		}
	}
	return s
}

// oneLine puts text on a single line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
