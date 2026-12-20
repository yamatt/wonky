package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yamatt/wonky/src/server/internal/enrich"
)

// writeIcon puts a cached icon on disk the way the enricher would, and returns
// the path it is served at.
func writeIcon(t *testing.T, h *harness, site string, body []byte) string {
	t.Helper()
	key := enrich.SiteKey(site)
	if key == "" {
		t.Fatalf("no site key for %q", site)
	}
	path := enrich.IconPath(h.cfg.MediaDir, key)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("making icon directory: %v", err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("writing icon: %v", err)
	}
	return "/media/icons/" + key + ".png"
}

func TestServeFaviconReturnsTheCachedIcon(t *testing.T) {
	h := newHarness(t)
	png := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	path := writeIcon(t, h, "https://example.com/an/article", png)

	// Reads are public here, as they are for the rest of the service: no cookie.
	resp := h.do(t, http.MethodGet, path, "", nil)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=") {
		t.Errorf("Cache-Control = %q, want a max-age", cc)
	}
}

// TestServeFaviconSandboxesTheResponse is the reason icons are served from
// their own route rather than as ordinary static files. A favicon can be an
// SVG, which is a document that can carry script, and it is served from this
// service's own origin -- where the page policy's `script-src 'self'` would
// permit it. The per-response policy takes that permission away.
func TestServeFaviconSandboxesTheResponse(t *testing.T) {
	h := newHarness(t)
	// An SVG that would run script if a browser treated it as a document.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	path := writeIcon(t, h, "https://svg.example.com/", svg)

	resp := h.do(t, http.MethodGet, path, "", nil)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q, want default-src 'none'", csp)
	}
	if !strings.Contains(csp, "sandbox") {
		t.Errorf("Content-Security-Policy = %q, want a sandbox directive", csp)
	}
	// The page policy must not be what survives: it allows scripts from here.
	if strings.Contains(csp, "script-src 'self'") {
		t.Errorf("Content-Security-Policy = %q still permits same-origin script", csp)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
}

// TestServeFaviconRejectsAnythingButASiteKey covers the path-joining risk: the
// name in the URL is appended to a directory on disk, so only the exact shape
// this service generates may get through.
func TestServeFaviconRejectsAnythingButASiteKey(t *testing.T) {
	h := newHarness(t)

	// Something worth stealing, one level up from the icon directory.
	secret := filepath.Join(h.cfg.MediaDir, "secret.png")
	if err := os.MkdirAll(h.cfg.MediaDir, 0o755); err != nil {
		t.Fatalf("making media directory: %v", err)
	}
	if err := os.WriteFile(secret, []byte("not for you"), 0o644); err != nil {
		t.Fatalf("writing secret: %v", err)
	}

	for _, name := range []string{
		"../secret.png",
		"..%2Fsecret.png",
		"%2e%2e%2fsecret.png",
		"abcdef012345",         // right shape, but no .png
		"ABCDEF012345.png",     // uppercase is not what SiteKey makes
		"abcdef01234.png",      // one character short
		"abcdef0123456.png",    // one too long
		"abcdef01234g.png",     // not hex
		"abcdef012345.png.png", // a second extension
		"sub/abcdef012345.png", // a directory of its own
		".png",
		"",
	} {
		t.Run(name, func(t *testing.T) {
			resp := h.do(t, http.MethodGet, "/media/icons/"+name, "", nil)
			defer resp.Body.Close()

			if resp.StatusCode == http.StatusOK {
				t.Errorf("%q was served with status 200", name)
			}
		})
	}
}

func TestServeFaviconIsNotFoundWhenNothingIsCached(t *testing.T) {
	h := newHarness(t)
	key := enrich.SiteKey("https://never-fetched.example.com/")

	resp := h.do(t, http.MethodGet, "/media/icons/"+key+".png", "", nil)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

// TestFaviconPathsAreWhatTheAPIAdvertises keeps the served route and the
// stored metadata from drifting apart: a bookmark's favicon_path is a URL the
// interface loads directly.
func TestFaviconPathsAreWhatTheAPIAdvertises(t *testing.T) {
	h := newHarness(t)
	key := enrich.SiteKey("https://example.com/page")
	advertised := "/media/icons/" + key + ".png"

	if _, err := url.Parse(advertised); err != nil {
		t.Fatalf("the advertised path is not a URL: %v", err)
	}
	writeIcon(t, h, "https://example.com/page", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})

	resp := h.do(t, http.MethodGet, advertised, "", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the path the API advertises returned %d", resp.StatusCode)
	}
}
