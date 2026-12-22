package textutil

import (
	"strings"
	"testing"
)

func TestTruncateRunes(t *testing.T) {
	t.Run("leaves short text alone", func(t *testing.T) {
		if got := TruncateRunes("short enough", 50); got != "short enough" {
			t.Errorf("got %q", got)
		}
	})

	t.Run("counts runes not bytes", func(t *testing.T) {
		// Each of these is multiple bytes; a byte-based cap would cut far short.
		s := strings.Repeat("日", 100)
		got := TruncateRunes(s, 50)
		if n := len([]rune(got)); n > 51 {
			t.Errorf("got %d runes, want ~50", n)
		}
		if strings.ContainsRune(got, '\uFFFD') {
			t.Errorf("truncation split a rune: %q", got)
		}
	})

	t.Run("breaks at a nearby word boundary", func(t *testing.T) {
		got := TruncateRunes("alpha beta gamma delta epsilon", 14)
		if strings.Contains(got, "gam…") {
			t.Errorf("cut mid-word where a space was close by: %q", got)
		}
	})

	t.Run("does not back up a long way for a space", func(t *testing.T) {
		// One very long word: backing up to the space before it would throw
		// away everything.
		s := "short " + strings.Repeat("x", 300)
		got := TruncateRunes(s, 200)
		if len([]rune(got)) < 100 {
			t.Errorf("backed up too far looking for a boundary: %d runes", len([]rune(got)))
		}
	})
}
