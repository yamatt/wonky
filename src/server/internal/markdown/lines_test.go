package markdown

import (
	"net/url"
	"slices"
	"testing"
)

func TestLines(t *testing.T) {
	base, err := url.Parse("https://wonky.example/")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, source string
		lines        []string
		links        []NoteLink
	}{
		{"blank", "  \n", nil, nil},
		{"inline markup goes", "**bold** `co\\*de` ~~gone~~ \\*star\\* &amp; more",
			[]string{"bold co\\*de gone *star* & more"}, nil},
		{"line breaks and paragraphs", "one\ntwo\n\nthree", []string{"one", "two", "three"}, nil},
		{"heading", "## Title\ntext", []string{"Title", "text"}, nil},
		{"nested list", "1. one\n   - inner\n2. two", []string{"1. one", "  • inner", "2. two"}, nil},
		{"tasks", "- [x] done\n- [ ] not", []string{"• [x] done", "• [ ] not"}, nil},
		{"quote", "> said", []string{"> said"}, nil},
		{"code", "```go\na\n\n  b\n```", []string{"a", "  b"}, nil},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |", []string{"a | b", "1 | 2"}, nil},
		{"raw html is text", "use <b>this</b>", []string{"use <b>this</b>"}, nil},
		{"link", "see [the *docs*](https://example.com/a?x=1&y=2)", []string{"see the docs"},
			[]NoteLink{{"https://example.com/a?x=1&y=2", "the docs"}}},
		{"bare link", "https://example.com/a", []string{"https://example.com/a"},
			[]NoteLink{{"https://example.com/a", ""}}},
		{"email", "<me@example.com>", []string{"me@example.com"},
			[]NoteLink{{"mailto:me@example.com", "me@example.com"}}},
		{"image", "![a cat](https://example.com/cat.png)", []string{"a cat"},
			[]NoteLink{{"https://example.com/cat.png", "a cat"}}},
		{"on this instance", "[go](/?tag=go)", []string{"go"},
			[]NoteLink{{"https://wonky.example/?tag=go", "go"}}},
		{"fragment", "[up](#top)", []string{"up"}, nil},
		{"script", "[x](javascript:alert(1))", []string{"x"}, nil},
		{"script behind an entity", "[x](java&#115;cript:alert(1))", []string{"x"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lines, links := Lines(c.source, base)
			if !slices.Equal(lines, c.lines) {
				t.Errorf("lines = %q, want %q", lines, c.lines)
			}
			if !slices.Equal(links, c.links) {
				t.Errorf("links = %q, want %q", links, c.links)
			}
		})
	}
}
