package activitypub

import (
	"strings"
	"testing"
)

func TestNoteSummaryPrefersTheAuthorsDescription(t *testing.T) {
	got := noteSummary(map[string]string{
		"description": "A summary the author wrote.",
		"excerpt":     "The opening words of the article instead.",
	})
	if got != "A summary the author wrote." {
		t.Errorf("noteSummary = %q, want the description", got)
	}
}

func TestNoteSummaryFallsBackToExcerpt(t *testing.T) {
	got := noteSummary(map[string]string{
		"excerpt": "The recent proliferation of easy to use attack platforms has unleashed a torrent of breaches.",
	})
	if !strings.HasPrefix(got, "The recent proliferation") {
		t.Errorf("noteSummary = %q, want the excerpt when no description exists", got)
	}
}

func TestNoteSummaryIsNoneWhenThereIsNothing(t *testing.T) {
	if got := noteSummary(map[string]string{}); got != "" {
		t.Errorf("noteSummary = %q, want empty", got)
	}
}

// TestNoteSummaryTrimsToFitAPost is the point of the cap: a 1000-character
// excerpt is a useful thing to store and a bad thing to federate.
func TestNoteSummaryTrimsToFitAPost(t *testing.T) {
	long := strings.Repeat("word ", 400) // 2000 characters
	got := noteSummary(map[string]string{"excerpt": long})

	if n := len([]rune(got)); n > noteSummaryRunes+1 {
		t.Errorf("summary is %d runes, want no more than %d plus an ellipsis", n, noteSummaryRunes)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("a trimmed summary should say so: %q", got)
	}
}

func TestTruncateRunes(t *testing.T) {
	t.Run("leaves short text alone", func(t *testing.T) {
		if got := truncateRunes("short enough", 50); got != "short enough" {
			t.Errorf("got %q", got)
		}
	})

	t.Run("counts runes not bytes", func(t *testing.T) {
		// Each of these is multiple bytes; a byte-based cap would cut far short.
		s := strings.Repeat("日", 100)
		got := truncateRunes(s, 50)
		if n := len([]rune(got)); n > 51 {
			t.Errorf("got %d runes, want ~50", n)
		}
		if strings.ContainsRune(got, '\uFFFD') {
			t.Errorf("truncation split a rune: %q", got)
		}
	})

	t.Run("breaks at a nearby word boundary", func(t *testing.T) {
		got := truncateRunes("alpha beta gamma delta epsilon", 14)
		if strings.Contains(got, "gam…") {
			t.Errorf("cut mid-word where a space was close by: %q", got)
		}
	})

	t.Run("does not back up a long way for a space", func(t *testing.T) {
		// One very long word: backing up to the space before it would throw
		// away everything.
		s := "short " + strings.Repeat("x", 300)
		got := truncateRunes(s, 200)
		if len([]rune(got)) < 100 {
			t.Errorf("backed up too far looking for a boundary: %d runes", len([]rune(got)))
		}
	})
}
