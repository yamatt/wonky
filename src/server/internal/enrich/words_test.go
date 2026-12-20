package enrich

import (
	"strings"
	"testing"
)

func TestCountWords(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"whitespace", " \n\t ", 0},
		{"plain", "the quick brown fox", 4},
		{"extra whitespace", "  the\n\nquick \t brown  ", 3},
		{"punctuation inside a word", "don't e-mail me", 3},
		{"punctuation alone", "one - two — three …", 3},
		{"trailing punctuation", "Hello, world.", 2},
		{"numbers", "in 2026 there were 3 releases", 6},
		{"accented", "café naïve résumé", 3},
		{"chinese", "我喜欢读书", 5},
		{"japanese mixed", "これはペンです", 7},
		{"mixed scripts", "Go 语言 is fun", 5},
		{"korean uses spaces", "안녕하세요 세계", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CountWords(tc.text); got != tc.want {
				t.Errorf("CountWords(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

func TestCountWordsLongText(t *testing.T) {
	text := strings.Repeat("word ", 2380)
	if got := CountWords(text); got != 2380 {
		t.Errorf("CountWords = %d, want 2380", got)
	}
}
