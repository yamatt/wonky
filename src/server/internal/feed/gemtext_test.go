package feed_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/feed"
	"github.com/yamatt/wonky/src/server/internal/store"
)

func gemtext(t *testing.T, tag string, bookmarks ...store.Bookmark) string {
	t.Helper()
	var out strings.Builder
	if err := feed.WriteGemtext(&out, bookmarks, tag, feed.Options{
		Title: "My Bookmarks", BaseURL: "https://wonky.example/",
	}); err != nil {
		t.Fatalf("writing gemtext: %v", err)
	}
	return out.String()
}

func TestWriteGemtext(t *testing.T) {
	saved := time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC)
	got := gemtext(t, "", store.Bookmark{
		URL:       "https://example.com/a",
		Metadata:  json.RawMessage(`{"title":"Alpha","description":"About alpha"}`),
		Notes:     "Worth *reading*, see [the docs](https://example.org/docs).\n\n- one\n- two",
		Tags:      []string{"reading", "tools"},
		CreatedAt: saved,
	}, store.Bookmark{
		URL: "https://example.org/b", Metadata: json.RawMessage(`{}`), CreatedAt: saved,
	})

	want := `# My Bookmarks

=> https://example.com/a 2026-03-04 Alpha
About alpha
> Worth reading, see the docs.
> • one
> • two
=> https://example.org/docs the docs
Tags: reading, tools

=> https://example.org/b 2026-03-04 https://example.org/b

=> https://wonky.example/ See these on the web
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteGemtextForATag(t *testing.T) {
	got := gemtext(t, "go")
	for _, want := range []string{"# My Bookmarks: go\n", "No bookmarks here yet.", "=> https://wonky.example/?tag=go "} {
		if !strings.Contains(got, want) {
			t.Errorf("page does not contain %q:\n%s", want, got)
		}
	}
}

// TestGemtextCannotBeInjected checks that nothing a page or a note says can
// start a line of its own choosing.
func TestGemtextCannotBeInjected(t *testing.T) {
	for _, evil := range []string{
		"=> gemini://evil.example/ click", "# Heading", "```", "hi\n=> gemini://evil.example/ click",
		"hi\r=> gemini://evil.example/ click", "hi\r\n# Heading",
	} {
		meta, err := json.Marshal(map[string]string{"title": evil, "description": evil})
		if err != nil {
			t.Fatal(err)
		}
		got := gemtext(t, "", store.Bookmark{
			URL: "https://example.com/a", Metadata: meta,
			Notes: "```\n" + evil + "\n```\n\n" + "    " + evil,
		})
		// Every break a client might honour, not only a newline.
		lines := strings.FieldsFunc(got, func(r rune) bool { return r == '\n' || r == '\r' })
		for i, line := range lines {
			switch {
			case i == 0, strings.HasPrefix(line, "=> https://example.com/a "), strings.HasPrefix(line, "=> https://wonky.example/ "):
				continue
			case strings.HasPrefix(line, "=>"), strings.HasPrefix(line, "#"), strings.HasPrefix(line, "```"):
				t.Errorf("%q produced the line %q", evil, line)
			}
		}
	}
}

func TestGemtextTrimsALongExcerpt(t *testing.T) {
	meta, _ := json.Marshal(map[string]string{"excerpt": strings.Repeat("word ", 200)})
	got := gemtext(t, "", store.Bookmark{URL: "https://example.com/a", Metadata: meta})
	if !strings.Contains(got, "word…") || len(got) > 600 {
		t.Errorf("a long excerpt was not trimmed (%d bytes)", len(got))
	}
}
