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
