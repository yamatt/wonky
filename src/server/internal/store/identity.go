package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// IDForURL derives a bookmark's identifier from its URL: the first 12 hex
// characters of the SHA-256 digest. Deriving rather than generating means the
// same URL always lands on the same row, which is what makes the UNIQUE
// constraint sufficient de-duplication.
func IDForURL(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:])[:12]
}

// ValidID reports whether id has the shape IDForURL produces: twelve
// lower-case hex characters, nothing else. Every place that takes an id from
// a URL path checks it against this before it goes anywhere near a lookup or
// the filesystem, so there is one definition of the shape to keep in step
// with IDForURL rather than three.
func ValidID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// NormalizeURL canonicalises a URL before it is hashed and stored, so trivial
// variations of the same link do not become separate bookmarks.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("url is required")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url is not valid: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("url must be absolute, e.g. https://example.com/page")
	}

	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", fmt.Errorf("url scheme %q is not supported, use http or https", u.Scheme)
	}

	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Host = strings.TrimSuffix(u.Host, ":80")
	if u.Scheme == "https" {
		u.Host = strings.TrimSuffix(u.Host, ":443")
	}
	// A bare host is the same page whether or not it carries a trailing slash.
	if u.Path == "" {
		u.Path = "/"
	}
	u.Fragment = ""
	u.RawFragment = ""

	return u.String(), nil
}

// maxTagLength matches the contract's limit on a single tag.
const maxTagLength = 50

// NormalizeTag canonicalises a tag so that what people type and what gets
// stored agree: "Read Later", "read later" and "Read-Later" are one tag.
//
// It returns an empty string for anything that normalizes away to nothing,
// which the caller should drop rather than store.
func NormalizeTag(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))

	// Spaces become hyphens; anything that is not a letter, digit or one of
	// . _ - is dropped, so a tag is always safe in a URL and in a hashtag.
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_':
			b.WriteRune(r)
		case r == '-' || unicode.IsSpace(r):
			b.WriteRune('-')
		}
	}

	tag := strings.Trim(collapseHyphens(b.String()), "-._")
	if len(tag) > maxTagLength {
		tag = strings.Trim(tag[:maxTagLength], "-._")
	}
	return tag
}

// NormalizeTags normalizes, de-duplicates and sorts a set of tags, dropping
// any that normalize away to nothing.
func NormalizeTags(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		tag := NormalizeTag(r)
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, tag)
	}
	slices.Sort(out)
	return out
}

func collapseHyphens(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevHyphen := false
	for _, r := range s {
		if r == '-' {
			if prevHyphen {
				continue
			}
			prevHyphen = true
		} else {
			prevHyphen = false
		}
		b.WriteRune(r)
	}
	return b.String()
}
