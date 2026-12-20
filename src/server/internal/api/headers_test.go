package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestSecurityHeaders checks the headers every response carries. The policy
// matters most for the search snippet, which the interface renders as HTML:
// `script-src 'self'` means a tag that somehow survived escaping still could
// not execute.
func TestSecurityHeaders(t *testing.T) {
	h := newHarness(t)

	// A document, an API response and a static asset: the headers are set by
	// one middleware wrapping everything, and all three should carry them.
	for _, path := range []string{"/", "/api/bookmarks", "/assets/app.js"} {
		t.Run(path, func(t *testing.T) {
			resp := h.do(t, http.MethodGet, path, "", nil)
			defer resp.Body.Close()

			want := map[string]string{
				"X-Content-Type-Options": "nosniff",
				"X-Frame-Options":        "DENY",
				"Referrer-Policy":        "strict-origin-when-cross-origin",
			}
			for header, value := range want {
				if got := resp.Header.Get(header); got != value {
					t.Errorf("%s = %q, want %q", header, got, value)
				}
			}

			csp := resp.Header.Get("Content-Security-Policy")
			if csp == "" {
				t.Fatal("no Content-Security-Policy header")
			}
			for _, directive := range []string{
				"default-src 'none'",
				"script-src 'self'",
				"style-src 'self'",
				"img-src 'self' data:",
				"connect-src 'self'",
				"base-uri 'none'",
				"frame-ancestors 'none'",
				"form-action 'self'",
			} {
				if !strings.Contains(csp, directive) {
					t.Errorf("CSP is missing %q: %s", directive, csp)
				}
			}

			// The whole point is that nothing may be inlined or evaluated: a
			// policy containing either would not stop injected markup running.
			for _, forbidden := range []string{"unsafe-inline", "unsafe-eval", "*"} {
				if strings.Contains(csp, forbidden) {
					t.Errorf("CSP contains %q, which defeats it: %s", forbidden, csp)
				}
			}
		})
	}
}
