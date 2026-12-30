package markdown_test

import (
	"strings"
	"testing"

	"github.com/yamatt/wonky/src/server/internal/markdown"
)

// TestRenderFormatsWhatPeopleType covers the Markdown a note actually
// contains: emphasis, a list, a link, a line break. The expectations are
// written out in full rather than as substring checks, because this output
// goes into an RSS feed and a federated post, where a stray element is
// somebody else's problem to render.
func TestRenderFormatsWhatPeopleType(t *testing.T) {
	cases := []struct {
		name   string
		source string
		want   string
	}{
		{
			name:   "emphasis",
			source: "Why I kept this: **great** on *indexes*.",
			want:   "<p>Why I kept this: <strong>great</strong> on <em>indexes</em>.</p>",
		},
		{
			// A note is typed into a textarea, where return means a new line.
			// Plain Markdown would run these two lines into one paragraph.
			name:   "a single newline is a line break",
			source: "First line.\nSecond line.",
			want:   "<p>First line.<br>\nSecond line.</p>",
		},
		{
			// A note has no sections, so its words stay and the level goes.
			name:   "headings are paragraphs",
			source: "# One *big*\n\nTwo\n---\ntext",
			want:   "<p>One <em>big</em></p>\n<p>Two</p>\n<p>text</p>",
		},
		{
			name:   "bullets",
			source: "- one\n- two",
			want:   "<ul>\n<li>one</li>\n<li>two</li>\n</ul>",
		},
		{
			name:   "a link",
			source: "see [the docs](https://example.com/docs)",
			want: `<p>see <a href="https://example.com/docs" rel="nofollow noopener noreferrer"` +
				` target="_blank">the docs</a></p>`,
		},
		{
			// GitHub's extensions, because a comment box that has them
			// everywhere else is where people learned to write Markdown.
			name:   "a bare URL becomes a link",
			source: "https://example.com/bare",
			want: `<p><a href="https://example.com/bare" rel="nofollow noopener noreferrer"` +
				` target="_blank">https://example.com/bare</a></p>`,
		},
		{
			name:   "strikethrough",
			source: "~~never mind~~",
			want:   "<p><del>never mind</del></p>",
		},
		{
			name:   "inline code keeps its angle brackets as text",
			source: "the `<head>` element",
			want:   "<p>the <code>&lt;head&gt;</code> element</p>",
		},
		{
			name:   "an ampersand in a link is escaped for the attribute",
			source: "[q](https://example.com/?a=1&b=2)",
			want: `<p><a href="https://example.com/?a=1&amp;b=2" rel="nofollow noopener noreferrer"` +
				` target="_blank">q</a></p>`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := markdown.Render(c.source); got != c.want {
				t.Errorf("Render(%q) =\n%s\nwant\n%s", c.source, got, c.want)
			}
		})
	}
}

// TestRenderIsEmptyForAnEmptyNote keeps callers from having to ask twice. Most
// bookmarks carry no note, and an empty paragraph in a feed item or a
// federated post is not nothing.
func TestRenderIsEmptyForAnEmptyNote(t *testing.T) {
	for _, source := range []string{"", "   ", "\n\n", "\t\n "} {
		if got := markdown.Render(source); got != "" {
			t.Errorf("Render(%q) = %q, want the empty string", source, got)
		}
	}
}

// TestRenderRefusesDestinationsABrowserWouldActOn covers the real risk here: a
// note is written by whoever can log in, and its HTML is read by everybody
// else, in this instance's own pages and in timelines elsewhere. A destination
// that is not a navigation does not become a link.
//
// The entity case is the one worth keeping: the Markdown layer resolves
// `&#115;` into an `s` on its way out, so a scheme check made before that
// resolution sees a harmless relative URL and waves `javascript:` through.
func TestRenderRefusesDestinationsABrowserWouldActOn(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{"javascript", "[x](javascript:alert(1))"},
		{"javascript spelled with an entity", "[x](java&#115;cript:alert(1))"},
		{"javascript in mixed case", "[x](JaVaScRiPt:alert(1))"},
		{"javascript percent-encoded", "[x](%6aavascript:alert(1))"},
		{"javascript with a control character", "[x](java\x00script:alert(1))"},
		{"data", "[x](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)"},
		{"vbscript", "[x](vbscript:msgbox(1))"},
		{"file", "[x](file:///etc/passwd)"},
		{"an image with a script destination", "![x](javascript:alert(1))"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := markdown.Render(c.source)
			if strings.Contains(got, "href") {
				t.Errorf("Render(%q) = %q, want no link at all", c.source, got)
			}
			// The words survive even though the link does not: a note is
			// commentary, and losing the sentence loses the point of it.
			if !strings.Contains(got, "x") {
				t.Errorf("Render(%q) = %q, want the link text kept as text", c.source, got)
			}
		})
	}
}

// TestRenderAllowsTheSchemesANoteNeeds is the other half of the check above:
// refusing too much would be its own bug.
func TestRenderAllowsTheSchemesANoteNeeds(t *testing.T) {
	for _, c := range []struct{ name, source, wantHref string }{
		{"https", "[x](https://example.com/a)", `href="https://example.com/a"`},
		{"http", "[x](http://example.com/a)", `href="http://example.com/a"`},
		{"mailto", "[x](mailto:someone@example.com)", `href="mailto:someone@example.com"`},
		{"a path on this instance", "[x](/?tag=go)", `href="/?tag=go"`},
		{"a fragment", "[x](#later)", `href="#later"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := markdown.Render(c.source); !strings.Contains(got, c.wantHref) {
				t.Errorf("Render(%q) = %q, want it to contain %s", c.source, got, c.wantHref)
			}
		})
	}
}

// TestRenderMarksUpOnlyLinksThatLeaveTheInstance. A link to another page here,
// or to a point in the note itself, is this instance talking to itself: it
// needs no referrer policy and should not steal a tab.
func TestRenderMarksUpOnlyLinksThatLeaveTheInstance(t *testing.T) {
	external := markdown.Render("[x](https://example.com/a)")
	if !strings.Contains(external, `rel="nofollow noopener noreferrer"`) ||
		!strings.Contains(external, `target="_blank"`) {
		t.Errorf("an outbound link is missing its attributes: %q", external)
	}

	for _, source := range []string{"[x](/?tag=go)", "[x](#later)"} {
		got := markdown.Render(source)
		if strings.Contains(got, "target=") || strings.Contains(got, "rel=") {
			t.Errorf("Render(%q) = %q, want a local link left plain", source, got)
		}
	}
	// Protocol-relative is not local, whatever it looks like.
	if got := markdown.Render("[x](//elsewhere.example/a)"); !strings.Contains(got, `rel="nofollow`) {
		t.Errorf("a protocol-relative link was treated as local: %q", got)
	}
}

// TestRenderShowsRawHTMLAsText covers what happens to markup in the source. It
// is neither rendered nor silently dropped: a note explaining what a `<script>`
// tag does should still say so, and should still be inert.
func TestRenderShowsRawHTMLAsText(t *testing.T) {
	got := markdown.Render("beware <script>alert(1)</script> and <img src=x onerror=alert(1)>")

	// `onerror` is deliberately not in this list: it is in the output, as the
	// text of the note, which is the point. What must not be there is a tag.
	for _, forbidden := range []string{"<script", "<img"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("raw HTML survived as markup: %q", got)
		}
	}
	for _, want := range []string{"beware", "&lt;script&gt;", "alert(1)", "&lt;img src=x onerror=alert(1)&gt;"} {
		if !strings.Contains(got, want) {
			t.Errorf("Render lost %q from the note: %q", want, got)
		}
	}
	if strings.Contains(got, "raw HTML omitted") {
		t.Errorf("goldmark's placeholder comment reached the reader: %q", got)
	}
}

// TestRenderTurnsImagesIntoLinks. This instance's Content-Security-Policy
// allows images from itself only, which is why favicons are cached here rather
// than hotlinked; a remote <img> in a note would show a broken picture and
// would tell its host who is reading the bookmark.
func TestRenderTurnsImagesIntoLinks(t *testing.T) {
	got := markdown.Render("![a diagram](https://cdn.example.com/a.png)")
	want := `<p><a href="https://cdn.example.com/a.png" rel="nofollow noopener noreferrer"` +
		` target="_blank">a diagram</a></p>`
	if got != want {
		t.Errorf("Render =\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "<img") {
		t.Errorf("an image element reached the page: %q", got)
	}

	// An image with no alt text still needs something clickable.
	if got := markdown.Render("![](https://cdn.example.com/b.png)"); !strings.Contains(got, ">image</a>") {
		t.Errorf("an unlabelled image rendered as %q, want a label to click", got)
	}
}

// TestPlainReducesANoteToItsWords covers what the search index holds. Indexing
// the Markdown source would let a stray asterisk count as a word, would file a
// bookmark under the hostname of every link in its note, and would have
// snippet() quote the markup back at the person searching.
func TestPlainReducesANoteToItsWords(t *testing.T) {
	cases := []struct {
		name   string
		source string
		want   string
	}{
		{
			name:   "emphasis is only emphasis",
			source: "Why I kept this: **great** on *indexes*.",
			want:   "Why I kept this: great on indexes.",
		},
		{
			name:   "a link indexes its text, not its target",
			source: "see [the docs](https://example.com/docs)",
			want:   "see the docs",
		},
		{
			// Typed as a URL, so it is one of the note's words.
			name:   "a bare URL stays",
			source: "mirrored at https://example.com/bare",
			want:   "mirrored at https://example.com/bare",
		},
		{
			name:   "lines stay apart so their words do not merge",
			source: "first line\nsecond line",
			want:   "first line second line",
		},
		{
			name:   "list items are separate",
			source: "- alpha\n- beta",
			want:   "alpha\n\nbeta",
		},
		{
			name:   "code is text too",
			source: "run this:\n\n```sh\nwonky serve\n```",
			want:   "run this:\n\nwonky serve",
		},
		{
			name:   "markup in the source is indexed as the text it shows as",
			source: "beware <script>alert(1)</script>",
			want:   "beware <script>alert(1)</script>",
		},
		{
			name:   "an empty note has no words",
			source: "   \n\n",
			want:   "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := markdown.Plain(c.source); got != c.want {
				t.Errorf("Plain(%q) = %q, want %q", c.source, got, c.want)
			}
		})
	}
}

// TestPlainKeepsEveryWordRenderDisplays guards the pair of them against
// drifting apart: anything a reader can see in a note should be findable by
// searching for it, whatever markup it was wrapped in.
func TestPlainKeepsEveryWordRenderDisplays(t *testing.T) {
	source := strings.Join([]string{
		"# Heading word",
		"",
		"Paragraph **bold** and *italic* and ~~struck~~ and `code`.",
		"",
		"- bullet one",
		"- [x] task done",
		"",
		"> quoted claim",
		"",
		"| column | header |",
		"| --- | --- |",
		"| cell | value |",
		"",
		"[link text](https://example.com/page) and ![alt words](https://cdn.example.com/a.png)",
	}, "\n")

	plain := markdown.Plain(source)
	for _, word := range []string{
		"Heading", "Paragraph", "bold", "italic", "struck", "code",
		"bullet", "task", "done", "quoted", "claim",
		"column", "header", "cell", "value", "link text",
	} {
		if !strings.Contains(plain, word) {
			t.Errorf("Plain dropped %q, so a search for it would miss: %q", word, plain)
		}
	}
	// The one thing a reader does not read: the URL behind a link's text.
	if strings.Contains(plain, "example.com/page") {
		t.Errorf("Plain indexed a link target: %q", plain)
	}
}
