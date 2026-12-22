package markdown

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// NoteLink is a link found in a note.
type NoteLink struct {
	URL string
	// Label is the link's text, on one line. Empty when it is just the URL.
	Label string
}

// Lines reduces note Markdown to lines of plain text and the links it holds,
// for a format such as gemtext that has neither inline markup nor links inside
// a sentence. Lists, quotes and tables keep enough punctuation to be read as
// what they are. Blank lines are left out.
//
// base is what a link to somewhere on this instance is resolved against.
func Lines(source string, base *url.URL) ([]string, []NoteLink) {
	src := []byte(source)
	r := &lineReader{src: src, base: base}
	lines := r.children(md.Parser().Parse(text.NewReader(src)))
	return lines, r.links
}

type lineReader struct {
	src   []byte
	base  *url.URL
	links []NoteLink
}

// children gathers the lines of every block inside n.
func (r *lineReader) children(n ast.Node) []string {
	var out []string
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out = append(out, r.block(c)...)
	}
	return out
}

func (r *lineReader) block(n ast.Node) []string {
	switch n := n.(type) {
	case *ast.List:
		var out []string
		number := n.Start
		for item := n.FirstChild(); item != nil; item = item.NextSibling() {
			marker := "• "
			if n.IsOrdered() {
				marker = strconv.Itoa(number) + ". "
				number++
			}
			for i, line := range r.children(item) {
				if i > 0 {
					marker = "  "
				}
				out = append(out, marker+line)
			}
		}
		return out
	case *ast.Blockquote:
		out := r.children(n)
		for i := range out {
			out[i] = "> " + out[i]
		}
		return out
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		return splitLines(string(n.Lines().Value(r.src)))
	case *ast.HTMLBlock:
		var sb strings.Builder
		for _, raw := range rawHTML(n, r.src) {
			sb.Write(raw)
		}
		return splitLines(sb.String())
	case *extast.Table:
		var out []string
		for row := n.FirstChild(); row != nil; row = row.NextSibling() {
			var cells []string
			for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
				cells = append(cells, oneLine(r.inline(cell)))
			}
			out = append(out, strings.Join(cells, " | "))
		}
		return out
	default:
		return splitLines(r.inline(n))
	}
}

// inline is the text inside n, with its links collected on the way.
func (r *lineReader) inline(n ast.Node) string {
	var sb strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch c := c.(type) {
		case *ast.Text:
			value := c.Segment.Value(r.src)
			if n.Kind() != ast.KindCodeSpan {
				value = unescape(value)
			}
			sb.Write(value)
			if c.SoftLineBreak() || c.HardLineBreak() {
				sb.WriteByte('\n')
			}
		case *ast.String:
			sb.Write(c.Value)
		case *ast.RawHTML:
			for _, raw := range rawHTML(c, r.src) {
				sb.Write(raw)
			}
		case *ast.AutoLink:
			label := string(c.Label(r.src))
			dest := string(c.URL(r.src))
			if c.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(dest), "mailto:") {
				dest = "mailto:" + dest
			}
			sb.WriteString(label)
			r.link(dest, label)
		case *ast.Link:
			label := r.inline(c)
			sb.WriteString(label)
			r.link(string(c.Destination), label)
		case *ast.Image:
			label := r.inline(c)
			if strings.TrimSpace(label) == "" {
				label = "image"
			}
			sb.WriteString(label)
			r.link(string(c.Destination), label)
		case *extast.TaskCheckBox:
			if c.IsChecked {
				sb.WriteString("[x] ")
			} else {
				sb.WriteString("[ ] ")
			}
		default:
			sb.WriteString(r.inline(c))
		}
	}
	return sb.String()
}

// link records a link if it is one a note may hold: the same schemes
// safeDestination allows, checked on the same resolved form.
func (r *lineReader) link(dest, label string) {
	escaped := string(util.URLEscape([]byte(strings.TrimSpace(dest)), true))
	if escaped == "" || strings.ContainsAny(escaped, " \t\r\n") {
		return
	}
	u, err := url.Parse(escaped)
	if err != nil {
		return
	}
	if u.Scheme == "" {
		if u.Host == "" && u.Path == "" && u.RawQuery == "" {
			return // A fragment of the note itself: nowhere to go from here.
		}
		if r.base == nil {
			return
		}
		u = r.base.ResolveReference(u)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
	default:
		return
	}
	label = oneLine(label)
	if label == dest {
		label = ""
	}
	r.links = append(r.links, NoteLink{URL: u.String(), Label: label})
}

// unescape resolves the backslash escapes and entities that goldmark leaves in
// its text nodes for a renderer to deal with.
func unescape(b []byte) []byte {
	return util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(b)))
}

// oneLine puts text on a single line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// splitLines breaks text into its lines, dropping blank ones. A carriage
// return counts as a break: some readers treat it as one.
func splitLines(s string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if line = strings.TrimRight(line, " \t"); strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
