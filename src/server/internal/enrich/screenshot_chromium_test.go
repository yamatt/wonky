package enrich

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/yamatt/wonky/src/server/internal/config"
)

// testChromiumPath finds a real browser to capture with, exactly the way
// production does — by searching the usual names on PATH — plus
// CHROMIUM_PATH, for a machine (or sandbox) that keeps one somewhere else.
// Skipping when none is found keeps this test honest about what it needs
// without making "go test" depend on a browser being installed everywhere
// it runs.
func testChromiumPath(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("CHROMIUM_PATH"); p != "" {
		return p
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("no headless browser found on PATH; set CHROMIUM_PATH to run this test")
	return ""
}

func TestChromiumCapturerSavesAScreenshot(t *testing.T) {
	chromiumPath := testChromiumPath(t)

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<!doctype html><html><body style="background:#2a6df4">hi</body></html>`)
	}))
	defer page.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		MediaDir: filepath.Join(dir, "media"),
		// The test server listens on loopback, which the guard blocks by
		// default — this test is about the capture, not the guard.
		EnrichAllowPrivate: true,
		EnrichTimeout:      20 * time.Second,
		ChromiumPath:       chromiumPath,
	}
	c := newChromiumCapturer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer c.stop()

	served, err := c.capture(t.Context(), "abc123", page.URL)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if want := "/media/abc123.webp"; served != want {
		t.Errorf("served path = %q, want %q", served, want)
	}

	saved := filepath.Join(cfg.MediaDir, "abc123"+MediaExt)
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("screenshot was not cached at %s: %v", saved, err)
	}
	if ct := http.DetectContentType(data); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
}

// TestChromiumCapturerRefusesAPrivateTarget checks the guard that matters:
// navigation does not fail just because a response was the guard's own
// error page rather than a dropped connection, so capture itself can
// succeed mechanically — what has to be true is that the loopback server's
// own content is never what ends up rendered and screenshotted.
func TestChromiumCapturerRefusesAPrivateTarget(t *testing.T) {
	chromiumPath := testChromiumPath(t)

	const secret = "this must never reach a screenshot"
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, secret)
	}))
	defer page.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		MediaDir: filepath.Join(dir, "media"),
		// Left false deliberately: the test server is a loopback address.
		EnrichTimeout: 10 * time.Second,
		ChromiumPath:  chromiumPath,
	}
	c := newChromiumCapturer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer c.stop()

	if _, err := c.capture(t.Context(), "abc123", page.URL); err != nil {
		t.Fatalf("capture: %v", err)
	}

	tabCtx, cancel := chromedp.NewContext(c.allocCtx)
	defer cancel()
	tabCtx, cancelTimeout := context.WithTimeout(tabCtx, cfg.EnrichTimeout)
	defer cancelTimeout()
	if err := chromedp.Do(tabCtx, chromedp.Navigate(page.URL)); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	body, err := chromedp.Run(tabCtx, chromedp.Text("body"))
	if err != nil {
		t.Fatalf("reading rendered body: %v", err)
	}
	if strings.Contains(body, secret) {
		t.Fatalf("the loopback server's own content was rendered: %q", body)
	}
}

func TestChromiumCapturerRejectsNonHTTPScheme(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{MediaDir: filepath.Join(dir, "media"), EnrichTimeout: 5 * time.Second}
	c := newChromiumCapturer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer c.stop()

	// This must be refused before the browser is ever started — file:// does
	// not go through the proxy guard at all — so no browser needs to be
	// installed for this test to be meaningful.
	if _, err := c.capture(t.Context(), "abc123", "file:///etc/passwd"); err == nil {
		t.Fatal("a file:// target was accepted")
	}
}
