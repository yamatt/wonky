// Package markdown renders the Markdown someone writes in a bookmark's notes.
//
// Notes are stored exactly as they were typed; the Markdown source is the
// record. Everything else — the HTML in an API response, in the RSS feed and
// in a federated post, and the plain text in the search index — is derived
// from it here, so every consumer sees the same note rendered the same way.
//
// What comes out is safe to place in a page without further sanitizing. Raw
// HTML in the source is dropped rather than passed through (goldmark's
// WithUnsafe is deliberately not set), which leaves link and image
// destinations as the only thing an author controls that a browser would act
// on, and those are filtered by scheme here. A note is written by someone with
// a login, but a login is not a licence to run script in every reader's
// browser, and the notes travel to readers who never visit this instance at
// all.
package markdown

import (
	"net/url"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// md is the shared renderer. goldmark documents it as safe for concurrent use,
// and building one per note would parse the extension set every time.
//
// GFM brings the parts of Markdown people actually type into a comment box:
// strikethrough, task lists, tables, and bare URLs turning into links. Hard
// wraps match the box itself — a note is typed into a textarea where pressing
// return means a new line, not a paragraph rewrapped by a typesetter.
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		renderer.WithNodeRenderers(util.Prioritized(safeRenderer{}, 1)),
	),
)

// Render turns note Markdown into an HTML fragment. Empty or blank source
// renders as the empty string rather than as an empty paragraph, so callers
// can test the result for emptiness instead of testing the source.
func Render(source string) string {
	if strings.TrimSpace(source) == "" {
		return ""
	}
	var sb strings.Builder
	if err := md.Convert([]byte(source), &sb); err != nil {
		// Convert only fails on a writer error, and a strings.Builder has
		// none. Falling back to the escaped source keeps a note readable
		// rather than losing it, whatever changes above this line.
		return "<p>" + escapeText(source) + "</p>"
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Plain reduces note Markdown to the words in it, with the markup taken away:
// what the full-text index should hold, and what a search snippet should quote
// back. Indexing the source would put `**` and link URLs in front of a reader
// and would let a stray asterisk count as a word.
func Plain(source string) string {
	src := []byte(source)
	doc := md.Parser().Parse(text.NewReader(src))

	var sb strings.Builder
	// Blank lines between blocks, spaces within one, so that words either side
	// of a line break stay separate tokens and nothing runs together.
	gap := ""
	write := func(s string) {
		if s == "" {
			return
		}
		sb.WriteString(gap)
		gap = ""
		sb.WriteString(s)
	}

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch n := n.(type) {
		case *ast.Text:
			if entering {
				write(string(n.Segment.Value(src)))
				if n.SoftLineBreak() || n.HardLineBreak() {
					gap = " "
				}
			}
		case *ast.String:
			if entering {
				write(string(n.Value))
			}
		case *ast.RawHTML, *ast.HTMLBlock:
			// Typed in a sentence and shown as text, so indexed as text.
			if entering {
				for _, raw := range rawHTML(n, src) {
					write(string(raw))
				}
			}
		case *ast.AutoLink:
			// The URL is the text here: somebody typed it into the note.
			if entering {
				write(string(n.URL(src)))
			}
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			if entering {
				lines := n.Lines()
				for i := range lines.Len() {
					line := lines.At(i)
					write(string(line.Value(src)))
				}
			}
		default:
			// A table cell is a block, so this also keeps columns apart.
			if !entering && n.Type() == ast.TypeBlock && sb.Len() > 0 {
				gap = "\n\n"
			}
		}
		return ast.WalkContinue, nil
	})
	return strings.TrimSpace(sb.String())
}

// safeRenderer takes over the nodes whose destination a browser would act on,
// raw HTML, and headings. Everything else keeps goldmark's own rendering.
type safeRenderer struct{}

func (safeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindLink, renderLink)
	reg.Register(ast.KindAutoLink, renderAutoLink)
	reg.Register(ast.KindImage, renderImage)
	reg.Register(ast.KindRawHTML, renderHTMLAsText)
	reg.Register(ast.KindHTMLBlock, renderHTMLAsText)
	reg.Register(ast.KindHeading, renderHeading)
}

// renderHeading writes a heading as an ordinary paragraph. A note is a remark
// on somebody else's page and has no sections of its own; a heading in one
// would interrupt the outline of whatever page or feed the note appears in.
func renderHeading(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<p>")
	} else {
		_, _ = w.WriteString("</p>\n")
	}
	return ast.WalkContinue, nil
}

// renderLink writes a link, or just its text when the destination is not one
// of the schemes a note may link to.
func renderLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*ast.Link)
	dest, external, ok := safeDestination(n.Destination)
	if !ok {
		// The text stays, so the sentence still reads; only the link is gone.
		return ast.WalkContinue, nil
	}
	if !entering {
		_, _ = w.WriteString("</a>")
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString(`<a href="`)
	_, _ = w.Write(dest)
	_, _ = w.WriteString(`"`)
	if len(n.Title) > 0 {
		_, _ = w.WriteString(` title="`)
		_, _ = w.Write(util.EscapeHTML(n.Title))
		_, _ = w.WriteString(`"`)
	}
	writeLinkRel(w, external)
	_, _ = w.WriteString(`>`)
	return ast.WalkContinue, nil
}

// renderAutoLink writes a bare URL or email address that the author typed into
// the note, as a link to itself. goldmark would render one too, but without
// the attributes every other link here carries.
func renderAutoLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.AutoLink)
	label := n.Label(source)
	url := n.URL(source)
	dest, external, ok := safeDestination(url)
	if !ok {
		_, _ = w.Write(util.EscapeHTML(label))
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString(`<a href="`)
	_, _ = w.Write(dest)
	_, _ = w.WriteString(`"`)
	writeLinkRel(w, external)
	_, _ = w.WriteString(`>`)
	_, _ = w.Write(util.EscapeHTML(label))
	_, _ = w.WriteString(`</a>`)
	return ast.WalkContinue, nil
}

// writeLinkRel marks up a link that leaves this instance: no endorsement for
// search engines, no window handle or referrer for the page at the other end,
// and a tab of its own so a reader does not lose the bookmark list. A link
// within this instance, or to a fragment of the note itself, gets none of
// that: it is this page talking to itself.
func writeLinkRel(w util.BufWriter, external bool) {
	if external {
		_, _ = w.WriteString(` rel="nofollow noopener noreferrer" target="_blank"`)
	}
}

// renderHTMLAsText writes raw HTML from the source as the text it looks like,
// escaped, rather than as markup.
//
// goldmark would otherwise replace it with a visible `<!-- raw HTML omitted -->`
// comment, and dropping it outright would be worse: somebody writing about
// `<details>` or `<script>` in a note would watch the word disappear. Escaped,
// the note still says what it said and the browser still does nothing with it.
func renderHTMLAsText(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	for _, raw := range rawHTML(node, source) {
		_, _ = w.Write(util.EscapeHTML(raw))
	}
	return ast.WalkSkipChildren, nil
}

// rawHTML collects the source bytes of a raw HTML node, inline or block.
func rawHTML(node ast.Node, source []byte) [][]byte {
	var out [][]byte
	collect := func(segments *text.Segments) {
		for i := range segments.Len() {
			segment := segments.At(i)
			out = append(out, segment.Value(source))
		}
	}
	switch n := node.(type) {
	case *ast.RawHTML:
		collect(n.Segments)
	case *ast.HTMLBlock:
		collect(n.Lines())
		if n.HasClosure() {
			out = append(out, n.ClosureLine.Value(source))
		}
	}
	return out
}

// renderImage renders an image as a link to it rather than as an <img>.
//
// A note's images would be remote, and this instance's Content-Security-Policy
// allows images from itself only — the same reason favicons are downloaded and
// cached rather than hotlinked. An <img> here would break in the browser and
// would tell a third-party host who is reading. A link keeps the reference
// without either.
func renderImage(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	n := node.(*ast.Image)
	label := string(n.Text(source))
	if strings.TrimSpace(label) == "" {
		label = "image"
	}
	dest, external, ok := safeDestination(n.Destination)
	if !ok {
		_, _ = w.WriteString(escapeText(label))
		return ast.WalkSkipChildren, nil
	}
	_, _ = w.WriteString(`<a href="`)
	_, _ = w.Write(dest)
	_, _ = w.WriteString(`"`)
	writeLinkRel(w, external)
	_, _ = w.WriteString(`>`)
	_, _ = w.WriteString(escapeText(label))
	_, _ = w.WriteString(`</a>`)
	return ast.WalkSkipChildren, nil
}

// safeDestination prepares a link destination for an href attribute: the
// escaped value, whether it leaves this instance, and whether it may be linked
// at all.
//
// Only the schemes a bookmark note has any business using are allowed, which
// shuts out `javascript:` and `data:` without having to reason about what a
// browser makes of either. Parsing decides the scheme, so neither the case it
// is written in nor a control character smuggled into the middle of the word
// gets a different answer than the plain spelling does.
//
// The order here is the point. URLEscape resolves HTML entity references, so
// `java&#115;cript:alert(1)` only becomes recognisable as `javascript:` once
// it has run: check before escaping and that destination is read as a
// scheme-less relative URL, waved through, and then handed to the browser as
// script. Escape first, inspect what the browser will actually receive.
func safeDestination(dest []byte) (escaped []byte, external, ok bool) {
	trimmed := strings.TrimSpace(string(dest))
	if trimmed == "" {
		return nil, false, false
	}
	escaped = util.EscapeHTML(util.URLEscape([]byte(trimmed), true))

	u, err := url.Parse(string(escaped))
	if err != nil {
		return nil, false, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
		return escaped, true, true
	case "":
		// No scheme is a relative URL or a bare fragment, which stays on this
		// instance — unless it is protocol-relative, which does not.
		return escaped, strings.HasPrefix(trimmed, "//"), true
	}
	return nil, false, false
}

// escapeText escapes a run of text for HTML, matching how goldmark escapes the
// text it renders itself.
func escapeText(s string) string {
	return string(util.EscapeHTML([]byte(s)))
}
