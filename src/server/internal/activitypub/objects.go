package activitypub

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/yamatt/wonky/src/server/internal/markdown"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// Note is one bookmark as the fediverse sees it.
type Note struct {
	Context      any      `json:"@context,omitempty"`
	ID           string   `json:"id"`
	Type         string   `json:"type"`
	AttributedTo string   `json:"attributedTo"`
	Published    string   `json:"published"`
	URL          string   `json:"url,omitempty"`
	Content      string   `json:"content"`
	Summary      string   `json:"summary,omitempty"`
	To           []string `json:"to"`
	CC           []string `json:"cc,omitempty"`
	Attachment   []Attach `json:"attachment,omitempty"`
	Tag          []Tag    `json:"tag,omitempty"`

	// Sensitive is always false here, but Mastodon expects the field and
	// treats its absence inconsistently.
	Sensitive bool `json:"sensitive"`
}

// Attach is an image attached to a Note, which for a bookmark is its
// screenshot.
type Attach struct {
	Type      string `json:"type"`
	MediaType string `json:"mediaType,omitempty"`
	URL       string `json:"url"`
	Name      string `json:"name,omitempty"`
}

// Tag is a hashtag on a Note, built from a bookmark's tags.
type Tag struct {
	Type string `json:"type"`
	Href string `json:"href"`
	Name string `json:"name"`
}

// Activity wraps an object for delivery: the Create, Update or Delete that
// carries a Note to a follower's inbox, and the Accept that answers a Follow.
type Activity struct {
	Context   any      `json:"@context,omitempty"`
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Actor     string   `json:"actor"`
	Published string   `json:"published,omitempty"`
	To        []string `json:"to,omitempty"`
	CC        []string `json:"cc,omitempty"`
	Object    any      `json:"object"`
}

// noteID is the stable identifier for a bookmark's Note. It has to stay the
// same across an Update or a Delete, or remote servers will treat the later
// activity as being about something they have never seen.
func (s *Service) noteID(id string) string {
	return s.cfg.BaseURL + "/ap/bookmarks/" + id
}

// audience is who every bookmark activity goes to: anyone, addressed to the
// public collection, with followers carbon-copied so it reaches their
// timelines rather than only their profile view of this actor.
func (s *Service) audience() (to, cc []string) {
	return []string{Public}, []string{s.cfg.BaseURL + "/ap/followers"}
}

// Note renders a bookmark as a Note. Pass standalone for a document that will
// be served on its own, which needs its own @context; nested inside an
// activity it inherits the activity's.
func (s *Service) Note(b store.Bookmark, standalone bool) Note {
	meta := decodeMetadata(b.Metadata)
	to, cc := s.audience()

	n := Note{
		ID:           s.noteID(b.ID),
		Type:         "Note",
		AttributedTo: s.cfg.APActorID(),
		Published:    b.CreatedAt.UTC().Format(time.RFC3339),
		// The Note is about the page, so its url is the page. There is no
		// per-bookmark view on this instance to point at instead.
		URL:       b.URL,
		Content:   s.content(b, meta),
		To:        to,
		CC:        cc,
		Sensitive: false,
	}
	if standalone {
		n.Context = contextURL
	}

	if shot := strings.TrimSpace(meta["screenshot_path"]); shot != "" {
		n.Attachment = []Attach{{
			Type:      "Image",
			MediaType: "image/webp",
			URL:       s.cfg.BaseURL + shot,
			Name:      "Screenshot of " + displayTitle(b, meta),
		}}
	}

	for _, tag := range b.Tags {
		n.Tag = append(n.Tag, Tag{
			Type: "Hashtag",
			// Pointing at this instance's own filtered view rather than a
			// remote tag timeline: following the link should show the other
			// bookmarks filed under it here.
			Href: s.cfg.BaseURL + "/?tag=" + url.QueryEscape(tag),
			Name: "#" + tag,
		})
	}
	return n
}

// content builds the HTML body of a bookmark's post.
//
// Everything interpolated here came from somewhere else — a page's own title,
// whatever the person typed — so every part of it is escaped. Remote servers
// sanitize what they render, but they are not the only consumers, and a
// federated post is not the place to rely on somebody else's filter. The one
// part not escaped here is the note, which arrives as HTML from the markdown
// package: it escapes the text it renders and emits no element a reader should
// not be handed.
func (s *Service) content(b store.Bookmark, meta map[string]string) string {
	var sb strings.Builder

	title := displayTitle(b, meta)
	sb.WriteString(`<p><a href="`)
	sb.WriteString(html.EscapeString(b.URL))
	sb.WriteString(`" rel="nofollow noopener" target="_blank">`)
	sb.WriteString(html.EscapeString(title))
	sb.WriteString(`</a></p>`)

	// The page's own description if it published one, otherwise the opening of
	// its article. Either is trimmed hard: a note shares a bookmark, it does
	// not reproduce the page, and Mastodon's default post limit is 500
	// characters, which the title, link, notes and tags also draw on.
	if summary := noteSummary(meta); summary != "" {
		sb.WriteString("<p>")
		sb.WriteString(html.EscapeString(summary))
		sb.WriteString("</p>")
	}
	// Notes are the person's own commentary, so they are worth distinguishing
	// from the page's description rather than running the two together. They
	// are written in Markdown; a timeline shows HTML, so this is the rendered
	// form. Mastodon and the rest keep a subset of it — a heading or a table
	// will be flattened at the far end — which is a reason to expect less of a
	// note there, not a reason to federate the asterisks instead.
	sb.WriteString(markdown.Render(b.Notes))

	if len(b.Tags) > 0 {
		sb.WriteString("<p>")
		for i, tag := range b.Tags {
			if i > 0 {
				sb.WriteString(" ")
			}
			sb.WriteString(`<a href="`)
			sb.WriteString(html.EscapeString(s.cfg.BaseURL + "/?tag=" + url.QueryEscape(tag)))
			sb.WriteString(`" class="mention hashtag" rel="tag">#<span>`)
			sb.WriteString(html.EscapeString(tag))
			sb.WriteString(`</span></a>`)
		}
		sb.WriteString("</p>")
	}
	return sb.String()
}

// noteSummaryRunes is how much of a description or excerpt a note carries.
const noteSummaryRunes = 200

// noteSummary picks what a note says about a page, and how much of it.
//
// `excerpt` is only ever set when the page published no description of its
// own, so the two never compete; it is the article's opening words rather than
// a summary, which is the better reason to keep it short here.
func noteSummary(meta map[string]string) string {
	summary := strings.TrimSpace(meta["description"])
	if summary == "" {
		summary = strings.TrimSpace(meta["excerpt"])
	}
	return truncateRunes(summary, noteSummaryRunes)
}

// truncateRunes caps a string at a number of characters, counting runes rather
// than bytes so that a limit means the same thing whatever the language, and
// breaking at a space where one is close by rather than mid-word.
func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	cut := strings.TrimRight(string(runes[:max]), " \t\n")
	// Prefer a word boundary, but only if it is near the end: backing up to a
	// space hundreds of characters earlier would lose more than it tidies.
	if i := strings.LastIndexAny(cut, " \n"); i > 0 && len(cut)-i < 24 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " \t\n.,;:") + "…"
}

// CreateActivity announces a newly saved bookmark.
func (s *Service) CreateActivity(b store.Bookmark) Activity {
	to, cc := s.audience()
	return Activity{
		Context: contextURL,
		// Derived from the Note's id rather than random, so re-delivering the
		// same bookmark is idempotent at the far end: a server that has
		// already seen this id drops the duplicate instead of posting twice.
		ID:        s.noteID(b.ID) + "/create",
		Type:      "Create",
		Actor:     s.cfg.APActorID(),
		Published: b.CreatedAt.UTC().Format(time.RFC3339),
		To:        to,
		CC:        cc,
		Object:    s.Note(b, false),
	}
}

// UpdateActivity tells followers a bookmark's details have changed.
//
// Unlike Create, the id carries a timestamp: an Update is a distinct event
// each time it happens, and a receiving server that deduplicated on a fixed id
// would show only the first edit.
func (s *Service) UpdateActivity(b store.Bookmark, at time.Time) Activity {
	to, cc := s.audience()
	return Activity{
		Context:   contextURL,
		ID:        fmt.Sprintf("%s/update/%d", s.noteID(b.ID), at.UTC().Unix()),
		Type:      "Update",
		Actor:     s.cfg.APActorID(),
		Published: at.UTC().Format(time.RFC3339),
		To:        to,
		CC:        cc,
		Object:    s.Note(b, false),
	}
}

// DeleteActivity retracts a bookmark. The object becomes a Tombstone: the Note
// is gone, and the id is all a remote server needs to find its copy.
func (s *Service) DeleteActivity(id string, at time.Time) Activity {
	to, cc := s.audience()
	return Activity{
		Context:   contextURL,
		ID:        fmt.Sprintf("%s/delete/%d", s.noteID(id), at.UTC().Unix()),
		Type:      "Delete",
		Actor:     s.cfg.APActorID(),
		Published: at.UTC().Format(time.RFC3339),
		To:        to,
		CC:        cc,
		Object: map[string]any{
			"id":   s.noteID(id),
			"type": "Tombstone",
		},
	}
}

// displayTitle is what to call a bookmark when it has to be named: its title
// if one was found, and the URL if not.
func displayTitle(b store.Bookmark, meta map[string]string) string {
	if title := strings.TrimSpace(meta["title"]); title != "" {
		return title
	}
	return b.URL
}

// decodeMetadata pulls the string fields out of a metadata document, ignoring
// anything of another shape.
func decodeMetadata(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	var generic map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &generic) != nil {
		return out
	}
	for k, v := range generic {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
