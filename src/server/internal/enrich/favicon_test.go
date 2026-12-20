package enrich

import (
	"net/url"
	"strings"
	"testing"
)

// TestSiteKeyIsPerSiteNotPerPage is the property the whole design rests on:
// every bookmark from one host shares an icon, so the icon is fetched once.
func TestSiteKeyIsPerSiteNotPerPage(t *testing.T) {
	a := SiteKey("https://krebsonsecurity.com/2026/12/one-post/")
	b := SiteKey("https://krebsonsecurity.com/2019/04/a-different-post/")
	if a == "" || a != b {
		t.Errorf("two pages on one site gave keys %q and %q, want one key", a, b)
	}

	// Scheme is not part of it: moving to HTTPS does not change the icon.
	if SiteKey("http://example.com/x") != SiteKey("https://example.com/y") {
		t.Error("scheme changed the site key")
	}
	// Case is not either.
	if SiteKey("https://Example.COM/x") != SiteKey("https://example.com/x") {
		t.Error("host case changed the site key")
	}
	// But a different host is a different site.
	if SiteKey("https://example.com/") == SiteKey("https://example.org/") {
		t.Error("different hosts shared a site key")
	}
	// And so is a different port: two services on one host are two sites.
	if SiteKey("https://example.com/") == SiteKey("https://example.com:8443/") {
		t.Error("a different port shared a site key")
	}

	for _, bad := range []string{"", "not a url", "mailto:someone@example.com", "/relative"} {
		if got := SiteKey(bad); got != "" {
			t.Errorf("SiteKey(%q) = %q, want empty", bad, got)
		}
	}
}

func TestSiteKeyIsPathSafe(t *testing.T) {
	// The key is joined to a filesystem path, so it must never carry a
	// separator or a traversal however strange the URL.
	for _, raw := range []string{
		"https://example.com/../../etc/passwd",
		"https://../../etc/passwd/",
		"https://example.com/%2e%2e%2f",
	} {
		key := SiteKey(raw)
		if key == "" {
			continue
		}
		if strings.ContainsAny(key, "/\\.") || len(key) != 12 {
			t.Errorf("SiteKey(%q) = %q, which is not a safe path segment", raw, key)
		}
	}
}

func TestBestIconPrefersOrdinaryIconsAndLargerSizes(t *testing.T) {
	cases := []struct {
		name string
		in   []iconCandidate
		want string
	}{
		{
			name: "nothing declared",
			in:   nil,
			want: "",
		},
		{
			name: "a single icon",
			in:   []iconCandidate{{href: "/favicon.ico", rel: "icon"}},
			want: "/favicon.ico",
		},
		{
			name: "larger of two sizes",
			in: []iconCandidate{
				{href: "/small.png", rel: "icon", sizes: "16x16"},
				{href: "/large.png", rel: "icon", sizes: "180x180"},
			},
			want: "/large.png",
		},
		{
			name: "an ordinary icon beats a bigger apple-touch one",
			in: []iconCandidate{
				{href: "/apple.png", rel: "apple-touch-icon", sizes: "180x180"},
				{href: "/icon.png", rel: "icon", sizes: "32x32"},
			},
			want: "/icon.png",
		},
		{
			name: "apple-touch is better than nothing",
			in:   []iconCandidate{{href: "/apple.png", rel: "apple-touch-icon", sizes: "180x180"}},
			want: "/apple.png",
		},
		{
			name: "sizes=any wins, being scalable",
			in: []iconCandidate{
				{href: "/icon.png", rel: "icon", sizes: "32x32"},
				{href: "/icon.svg", rel: "icon", sizes: "any"},
			},
			want: "/icon.svg",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := bestIcon(c.in); got != c.want {
				t.Errorf("bestIcon = %q, want %q", got, c.want)
			}
		})
	}
}

func TestResolveIcon(t *testing.T) {
	page, _ := url.Parse("https://example.com/posts/2026/a-post.html")

	cases := []struct{ name, href, base, want string }{
		{"absolute", "https://cdn.example.net/i.png", "", "https://cdn.example.net/i.png"},
		{"root relative", "/favicon.ico", "", "https://example.com/favicon.ico"},
		{"document relative", "icon.png", "", "https://example.com/posts/2026/icon.png"},
		{"protocol relative", "//cdn.example.net/i.png", "", "https://cdn.example.net/i.png"},
		{"honours base href", "icon.png", "https://example.com/assets/", "https://example.com/assets/icon.png"},

		// Falling back to the conventional location, which is relative to the
		// origin rather than to the page.
		{"nothing declared", "", "", "https://example.com/favicon.ico"},
		{"data url refused", "data:image/png;base64,AAAA", "", "https://example.com/favicon.ico"},
		{"javascript url refused", "javascript:alert(1)", "", "https://example.com/favicon.ico"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveIcon(c.href, c.base, page); got != c.want {
				t.Errorf("resolveIcon(%q, %q) = %q, want %q", c.href, c.base, got, c.want)
			}
		})
	}

	if got := resolveIcon("/favicon.ico", "", nil); got != "" {
		t.Errorf("with no page URL, got %q, want empty", got)
	}
}
