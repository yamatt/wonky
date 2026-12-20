package enrich

import "unicode"

// CountWords estimates how many words a piece of extracted article text holds,
// which is what a reading-time estimate is made from.
//
// A word is a run of letters or digits. Punctuation inside a run does not
// split it, so "don't" and "e-mail" are one word each, and punctuation on its
// own is not a word at all. Chinese and Japanese are written without spaces
// between words, so each Han, Hiragana or Katakana character counts as one:
// a reader takes in such text at roughly as many characters a minute as an
// English reader takes in words, which is what the estimate needs.
func CountWords(text string) int {
	count := 0
	inWord := false
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			count++
			inWord = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if !inWord {
				count++
				inWord = true
			}
		case unicode.IsSpace(r):
			inWord = false
		}
	}
	return count
}
