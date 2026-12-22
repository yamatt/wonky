// Package textutil holds the text handling shared by the formats bookmarks are
// published in.
package textutil

import "strings"

// TruncateRunes caps a string at a number of characters, counting runes rather
// than bytes so that a limit means the same thing whatever the language, and
// breaking at a space where one is close by rather than mid-word.
func TruncateRunes(s string, max int) string {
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
