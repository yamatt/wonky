package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/safehttp"
)

// viewport is the window size headless Chromium renders at. CaptureScreenshot
// captures exactly this much, so it also bounds how big a capture can be —
// there is no need for a size cap the way a downloaded image needs one.
const viewportWidth, viewportHeight = 1280, 800

// settleTime is how long a freshly navigated page is given before it is
// captured. No readiness signal is reliable across arbitrary sites — many
// never reach network idle at all, thanks to analytics beacons and open
// websockets — so this is a fixed, short wait for the above-the-fold
// content to paint, rather than a wait for the page to say it is done.
const settleTime = 1500 * time.Millisecond

// chromiumCapturer renders a bookmarked page in a real, headless browser and
// captures a screenshot of it. It is the fallback capturer when no external
// provider is configured, and today the only one selectCapturer ever
// chooses.
//
// One browser process is shared across every capture: starting Chromium
// takes a second or more, so paying that cost once and opening a new tab
// per capture is what makes this affordable to run on every bookmark.
type chromiumCapturer struct {
	cfg *config.Config
	log *slog.Logger

	startOnce sync.Once
	startErr  error
	proxy     *safehttp.Proxy
	allocCtx  context.Context
	cancel    context.CancelFunc
}

func newChromiumCapturer(cfg *config.Config, log *slog.Logger) *chromiumCapturer {
	return &chromiumCapturer{cfg: cfg, log: log}
}

// start launches the shared browser the first time it is needed, so a
// missing or broken Chromium install is diagnosed once rather than on every
// bookmark saved afterwards.
func (c *chromiumCapturer) start() error {
	c.startOnce.Do(func() {
		// A browser does its own networking — it cannot be handed the
		// DialContext an http.Client takes — so it gets the same no-private-
		// addresses guard enrichment's other fetches have by being pointed at
		// a local proxy that enforces it instead.
		proxy, err := safehttp.NewProxy(c.cfg.EnrichAllowPrivate, c.cfg.EnrichTimeout)
		if err != nil {
			c.startErr = fmt.Errorf("starting the browser's network guard: %w", err)
			return
		}
		c.proxy = proxy

		opts := append(chromedp.DefaultExecAllocatorOptions[:],
			// Headless Chromium's own sandbox needs capabilities a container
			// does not grant by default; the guard above is what actually
			// keeps it off the instance's own network, not this sandbox.
			chromedp.NoSandbox,
			chromedp.WindowSize(viewportWidth, viewportHeight),
			chromedp.ProxyServer("http://"+proxy.Addr()),
			// chromedp's own default (30s) is tight for a loaded CI runner,
			// especially under the race detector; this only bounds the
			// one-time browser launch, not any later capture.
			chromedp.StartTimeout(60*time.Second),
			// Chromium bypasses the proxy for "localhost", 127.0.0.1 and ::1
			// by default — precisely the addresses this guard exists to
			// refuse — so that default has to be turned off explicitly for
			// the guard to mean anything.
			chromedp.Flag("proxy-bypass-list", "<-loopback>"),
		)
		if c.cfg.ChromiumPath != "" {
			opts = append(opts, chromedp.ExecPath(c.cfg.ChromiumPath))
		}
		allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)

		// about:blank touches no network and so needs nothing from the proxy
		// above; it exists purely to prove the browser binary starts at all,
		// which is the one thing worth finding out now rather than on the
		// first bookmark someone saves.
		tabCtx, tabCancel := chromedp.NewContext(allocCtx)
		if err := chromedp.Do(tabCtx, chromedp.Navigate("about:blank")); err != nil {
			tabCancel()
			allocCancel()
			proxy.Close()
			c.startErr = fmt.Errorf("starting headless Chromium: %w", err)
			return
		}
		tabCancel()

		c.allocCtx = allocCtx
		c.cancel = allocCancel
	})
	return c.startErr
}

// stop shuts the browser down. Safe to call even if start was never reached.
func (c *chromiumCapturer) stop() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.proxy != nil {
		c.proxy.Close()
	}
}

// capture renders target in a fresh tab and saves a screenshot of its
// viewport to the media directory, returning the path the API should serve
// it at.
func (c *chromiumCapturer) capture(ctx context.Context, id, target string) (string, error) {
	// Chromium will happily navigate to file://, chrome:// or data: — none of
	// which go through the proxy above at all — so the scheme is checked
	// before the browser ever sees the URL, the same check every other
	// fetch of a bookmark's own URL already makes.
	if err := safehttp.CheckURL(target); err != nil {
		return "", fmt.Errorf("screenshot target is not usable: %w", err)
	}
	if err := c.start(); err != nil {
		return "", err
	}

	tabCtx, cancelTab := chromedp.NewContext(c.allocCtx)
	defer cancelTab()
	tabCtx, cancelTimeout := context.WithTimeout(tabCtx, c.cfg.EnrichTimeout)
	defer cancelTimeout()

	if err := chromedp.Do(tabCtx, chromedp.Navigate(target), chromedp.Sleep(settleTime)); err != nil {
		return "", fmt.Errorf("loading the page: %w", err)
	}
	buf, err := chromedp.Run(tabCtx, chromedp.CaptureScreenshot())
	if err != nil {
		return "", fmt.Errorf("capturing the screenshot: %w", err)
	}
	if len(buf) == 0 {
		return "", errors.New("the capture was empty")
	}

	if err := os.MkdirAll(c.cfg.MediaDir, 0o755); err != nil {
		return "", fmt.Errorf("creating media directory: %w", err)
	}
	// Write to a temporary file first so a half-written image is never served.
	tmp, err := os.CreateTemp(c.cfg.MediaDir, id+".*.part")
	if err != nil {
		return "", fmt.Errorf("creating screenshot file: %w", err)
	}
	defer os.Remove(tmp.Name())

	_, werr := tmp.Write(buf)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", fmt.Errorf("saving screenshot: %w", werr)
	}

	final := filepath.Join(c.cfg.MediaDir, id+MediaExt)
	if err := os.Rename(tmp.Name(), final); err != nil {
		return "", fmt.Errorf("saving screenshot: %w", err)
	}
	return "/media/" + id + ".webp", nil
}
