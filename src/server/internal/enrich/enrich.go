package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/safehttp"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// queueSize bounds how many bookmarks may be waiting for enrichment. Beyond
// it, a save still succeeds and simply keeps the metadata it was given.
const queueSize = 256

// Announcer is told when a newly saved bookmark has finished enrichment and is
// ready to be shared with the world. It is satisfied by *activitypub.Service.
//
// An interface rather than the concrete type so this package does not depend
// on federation: enrichment is about reading pages, and would still be wanted
// by an instance that federates nothing.
type Announcer interface {
	AnnounceCreate(ctx context.Context, b store.Bookmark)
}

// job is one unit of background work.
type job struct {
	id string
	// announce marks a bookmark that has just been created, and so should be
	// broadcast to followers once there is something worth sending. A
	// re-saved bookmark is not announced: its followers have seen it.
	announce bool
}

// Enricher runs background metadata fetches for newly saved bookmarks.
type Enricher struct {
	cfg       *config.Config
	store     *store.Store
	log       *slog.Logger
	client    *http.Client
	userAgent string

	jobs chan job
	wg   sync.WaitGroup

	// announcer is optional and set once at startup, before any worker runs.
	announcer Announcer

	provider     *http.Client
	providerOnce sync.Once

	// chromium is the fallback capturer used when no external provider is
	// configured. Built eagerly so there is something to shut down in Stop
	// even if it never ends up starting a browser.
	chromium *chromiumCapturer

	startOnce sync.Once
	stopOnce  sync.Once
}

// New builds an Enricher. Call Start to run its workers.
func New(cfg *config.Config, st *store.Store, log *slog.Logger) *Enricher {
	return &Enricher{
		cfg:       cfg,
		store:     st,
		log:       log,
		userAgent: "Wonky/" + cfg.Version + " (+" + cfg.BaseURL + ")",
		client:    safehttp.Client(cfg.EnrichAllowPrivate, cfg.EnrichTimeout, 5),
		jobs:      make(chan job, queueSize),
		chromium:  newChromiumCapturer(cfg, log),
	}
}

// Announce arranges for newly created bookmarks to be broadcast once their
// metadata has been fetched. Call it before Start.
//
// Broadcasting here rather than from the handler is what makes a federated
// post worth reading: a bookmark is saved and returned before anything is
// known about it but its URL, so an activity sent at that moment would carry a
// bare link with no title, no description and no screenshot.
func (e *Enricher) Announce(a Announcer) { e.announcer = a }

// Start launches the worker pool. ctx bounds the work: cancelling it stops the
// workers once their current job finishes.
func (e *Enricher) Start(ctx context.Context, workers int) {
	e.startOnce.Do(func() {
		if workers < 1 {
			workers = 1
		}
		for i := 0; i < workers; i++ {
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				for {
					select {
					case <-ctx.Done():
						return
					case j, ok := <-e.jobs:
						if !ok {
							return
						}
						e.run(ctx, j)
					}
				}
			}()
		}
	})
}

// Stop closes the queue and waits for in-flight work.
func (e *Enricher) Stop() {
	e.stopOnce.Do(func() { close(e.jobs) })
	e.wg.Wait()
	e.chromium.stop()
}

// Enqueue schedules enrichment for a bookmark. Set announce for one that has
// just been created, so it is broadcast to followers when the fetch is done.
//
// It never blocks: if the queue is full the bookmark simply keeps whatever
// metadata it was saved with, and is not broadcast.
func (e *Enricher) Enqueue(id string, announce bool) {
	defer func() {
		// Enqueue after Stop would panic on a closed channel; a dropped job at
		// shutdown is not worth taking the process down for.
		if r := recover(); r != nil {
			e.log.Debug("enrichment queue closed, dropping job", "id", id)
		}
	}()

	select {
	case e.jobs <- job{id: id, announce: announce}:
	default:
		e.log.Warn("enrichment queue is full, skipping", "id", id)
	}
}

// storeTimeout bounds the database work done once the fetching is over.
const storeTimeout = 10 * time.Second

// run enriches one bookmark and broadcasts it if it was newly created.
//
// It works in two stages, each saved as soon as it is done: first the
// text and favicon, then the screenshot. The last needs a whole browser,
// which can be slow to start or take the process down with it, and neither
// should cost a bookmark the details that were already in hand.
func (e *Enricher) run(ctx context.Context, j job) {
	// A job that has begun is finished even if the workers are being stopped.
	ctx = context.WithoutCancel(ctx)

	if b, ok := e.enrichText(ctx, j.id); ok {
		e.enrichScreenshot(ctx, b)
	}

	// Announced whether or not anything was learned: a page with no metadata
	// to scrape, or one that could not be reached at all, is still a bookmark
	// its followers should see.
	e.announce(ctx, j)
}

// enrichText fills in and saves everything that can be read from the page
// itself. It reports false when the bookmark could not be read, in which case
// there is nothing more to do for it.
func (e *Enricher) enrichText(ctx context.Context, id string) (store.Bookmark, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*e.cfg.EnrichTimeout+10*time.Second)
	defer cancel()

	b, err := e.store.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("enrichment could not read bookmark", "id", id, "error", err)
		}
		return store.Bookmark{}, false
	}

	meta := decodeMetadata(b)
	changed := false

	// Submitted metadata wins: the extension and the add form know better than
	// a scraper what the person meant to save. The article text is not part of
	// that bargain — nobody submits it — so a page is fetched when any
	// describable field is still missing, text included.
	needText := !e.hasContent(ctx, id)
	if emptyField(meta, "title") || emptyField(meta, "description") ||
		emptyField(meta, "author") || emptyField(meta, "published") ||
		emptyField(meta, "feed_url") || needText {

		info, err := e.FetchPageInfo(ctx, b.URL)
		if err != nil {
			e.log.Info("could not read page metadata", "id", id, "url", b.URL, "error", err)
		} else {
			for key, value := range map[string]string{
				"title":       info.Title,
				"description": info.Description,
				"author":      info.Author,
				"feed_url":    info.FeedURL,
			} {
				if emptyField(meta, key) && value != "" {
					meta[key] = value
					changed = true
				}
			}
			if emptyField(meta, "published") && !info.Published.IsZero() {
				meta["published"] = info.Published.UTC().Format(time.RFC3339)
				changed = true
			}

			// A page that publishes no description of its own gets one made
			// from the opening of its article, so a card has something to
			// show. It is kept apart from `description` rather than written
			// into it: that field is what the page's author wrote, it is
			// syndicated to RSS and federated into ActivityPub notes, and a
			// thousand characters of body text is not a summary. Keeping the
			// two distinct also means a page that gains a real description
			// later still picks it up, which it could not if this had filled
			// the field in.
			if emptyField(meta, "description") && emptyField(meta, "excerpt") && info.Text != "" {
				if excerpt := truncate(info.Text, excerptBytes); excerpt != "" {
					meta["excerpt"] = excerpt
					changed = true
				}
			}

			// The site's favicon. Cached per site rather than per bookmark,
			// so this is usually a stat and nothing more.
			if emptyField(meta, "favicon_path") {
				if path, err := e.fetchIcon(ctx, b.URL, info.IconURL); err != nil {
					e.log.Debug("could not fetch favicon", "id", id, "url", b.URL, "error", err)
				} else {
					meta["favicon_path"] = path
					changed = true
				}
			}

			// How long the article is, from which the interface estimates a
			// reading time. Replaced whenever the text is, so the two agree.
			if info.Words > 0 {
				meta["word_count"] = info.Words
				changed = true
			}

			// Article text lives in its own table, so it is saved here rather
			// than folded into the metadata document.
			if info.Text != "" {
				if err := e.store.SetContent(ctx, id, info.Text); err != nil {
					e.log.Error("could not save article text", "id", id, "error", err)
				} else {
					e.log.Debug("article text extracted", "id", id, "chars", len(info.Text))
				}
			}
		}
	}

	// A bookmark whose article was extracted on an earlier run, and so was not
	// fetched this time, still gets a word count from the stored text.
	if _, ok := meta["word_count"]; !ok {
		if words := e.storedWordCount(ctx, id); words > 0 {
			meta["word_count"] = words
			changed = true
		}
	}

	if changed {
		e.saveMetadata(ctx, id, meta)
	}
	return b, true
}

// enrichScreenshot captures and saves a bookmark's screenshot, unless it has
// one already.
func (e *Enricher) enrichScreenshot(ctx context.Context, b store.Bookmark) {
	if !e.cfg.ScreenshotsEnabled() || !emptyField(decodeMetadata(b), "screenshot_path") {
		return
	}

	captureCtx, cancelCapture := context.WithTimeout(ctx, 2*e.cfg.EnrichTimeout+10*time.Second)
	defer cancelCapture()
	path, err := e.captureScreenshot(captureCtx, b.ID, b.URL)
	if err != nil {
		e.log.Info("could not capture screenshot", "id", b.ID, "url", b.URL, "error", err)
		return
	}

	// Timed separately, so a capture that used up its allowance can still be
	// recorded.
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()

	// Read again rather than reusing the earlier copy: the capture took a
	// while, and the bookmark may have been edited or deleted meanwhile.
	fresh, err := e.store.Get(ctx, b.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("could not read bookmark to save its screenshot", "id", b.ID, "error", err)
		}
		return
	}
	meta := decodeMetadata(fresh)
	meta["screenshot_path"] = path
	e.saveMetadata(ctx, b.ID, meta)
}

// decodeMetadata reads a bookmark's metadata document, treating an unusable
// one as empty.
func decodeMetadata(b store.Bookmark) map[string]any {
	var meta map[string]any
	if err := json.Unmarshal(b.Metadata, &meta); err != nil || meta == nil {
		return map[string]any{}
	}
	return meta
}

// saveMetadata writes a bookmark's metadata document back, logging a failure.
// A bookmark deleted in the meantime is not one.
func (e *Enricher) saveMetadata(ctx context.Context, id string, meta map[string]any) {
	encoded, err := json.Marshal(meta)
	if err != nil {
		e.log.Error("could not encode enriched metadata", "id", id, "error", err)
		return
	}
	if _, err := e.store.UpdateMetadata(ctx, id, encoded); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("could not save enriched metadata", "id", id, "error", err)
		}
		return
	}
	e.log.Debug("bookmark enriched", "id", id)
}

// announce broadcasts a newly created bookmark, re-reading it so the activity
// carries the metadata that was just written rather than the empty document it
// was saved with.
func (e *Enricher) announce(ctx context.Context, j job) {
	if !j.announce || e.announcer == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	b, err := e.store.Get(ctx, j.id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("could not read a bookmark to broadcast", "id", j.id, "error", err)
		}
		return
	}
	e.announcer.AnnounceCreate(ctx, b)
}

// storedWordCount counts the words in a bookmark's stored article text. An
// error counts as no text, so the worst case is a card with no reading time.
func (e *Enricher) storedWordCount(ctx context.Context, id string) int {
	text, err := e.store.Content(ctx, id)
	if err != nil {
		return 0
	}
	return CountWords(text)
}

// BackfillWordCounts gives a word count to every bookmark whose article text
// was extracted before word counts were recorded. Call it before Start: it
// rewrites metadata documents, and must not race a worker doing the same.
//
// Counting stored text is quick and needs no network, so this does not go
// through the queue, which would fetch every page again.
func (e *Enricher) BackfillWordCounts(ctx context.Context) {
	ids, err := e.store.MissingMetadata(ctx, "word_count")
	if err != nil {
		e.log.Error("could not list bookmarks needing a word count", "error", err)
		return
	}
	filled := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		words := e.storedWordCount(ctx, id)
		if words == 0 {
			continue
		}
		b, err := e.store.Get(ctx, id)
		if err != nil {
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(b.Metadata, &meta); err != nil || meta == nil {
			meta = map[string]any{}
		}
		meta["word_count"] = words
		encoded, err := json.Marshal(meta)
		if err != nil {
			continue
		}
		if _, err := e.store.UpdateMetadata(ctx, id, encoded); err != nil {
			e.log.Error("could not save word count", "id", id, "error", err)
			continue
		}
		filled++
	}
	if filled > 0 {
		e.log.Info("backfilled word counts", "bookmarks", filled)
	}
}

// hasContent reports whether article text has already been extracted for a
// bookmark. An error is treated as "no", so the worst case is a re-extraction.
func (e *Enricher) hasContent(ctx context.Context, id string) bool {
	text, err := e.store.Content(ctx, id)
	return err == nil && text != ""
}

func emptyField(meta map[string]any, key string) bool {
	v, ok := meta[key]
	if !ok || v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

// captureScreenshot renders a bookmark's screenshot and caches it in the
// media directory, returning the path the API should serve it at.
func (e *Enricher) captureScreenshot(ctx context.Context, id, target string) (string, error) {
	return e.selectCapturer(target)(ctx, id, target)
}

// selectCapturer chooses how to capture a bookmark's screenshot. Every URL
// gets the same capturer today — an external provider if one is configured,
// headless Chromium otherwise — but this is the seam a future per-site
// strategy would hang off: an oEmbed for a YouTube video, a Mastodon post
// read through its own API, and so on, chosen by matching target rather
// than by configuration.
func (e *Enricher) selectCapturer(target string) func(ctx context.Context, id, target string) (string, error) {
	if e.cfg.ScreenshotProviderURL != "" {
		return e.captureViaProvider
	}
	return e.chromium.capture
}

// captureViaProvider asks the configured external provider for an image and
// caches it in the media directory. It returns the path the API should
// serve it at.
func (e *Enricher) captureViaProvider(ctx context.Context, id, target string) (string, error) {
	endpoint := expandProviderURL(e.cfg.ScreenshotProviderURL, target, e.cfg.ScreenshotAPIKey)
	if err := safehttp.CheckURL(endpoint); err != nil {
		return "", fmt.Errorf("screenshot provider URL is not usable: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", e.userAgent)
	req.Header.Set("Accept", "image/webp,image/*;q=0.8")
	if e.cfg.ScreenshotAPIKey != "" && !strings.Contains(e.cfg.ScreenshotProviderURL, "{key}") {
		// Providers that take the key as a bearer token rather than in the URL.
		req.Header.Set("Authorization", "Bearer "+e.cfg.ScreenshotAPIKey)
	}

	// The provider is configured by the operator, not supplied by a user, so it
	// is allowed to be a private address.
	resp, err := e.providerClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("screenshot provider returned %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "image/") {
		return "", fmt.Errorf("screenshot provider returned %s, not an image", ct)
	}

	if err := os.MkdirAll(e.cfg.MediaDir, 0o755); err != nil {
		return "", fmt.Errorf("creating media directory: %w", err)
	}
	// Write to a temporary file first so a half-downloaded image is never served.
	tmp, err := os.CreateTemp(e.cfg.MediaDir, id+".*.part")
	if err != nil {
		return "", fmt.Errorf("creating screenshot file: %w", err)
	}
	defer os.Remove(tmp.Name())

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxImageBytes))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("saving screenshot: %w", err)
	}
	if n == 0 {
		return "", errors.New("screenshot provider returned an empty image")
	}

	final := filepath.Join(e.cfg.MediaDir, id+MediaExt)
	if err := os.Rename(tmp.Name(), final); err != nil {
		return "", fmt.Errorf("saving screenshot: %w", err)
	}
	return "/media/" + id + ".webp", nil
}

// providerClient talks to the configured screenshot provider. It shares the
// enrichment timeout but not the private-address guard.
func (e *Enricher) providerClient() *http.Client {
	e.providerOnce.Do(func() {
		e.provider = &http.Client{Timeout: e.cfg.EnrichTimeout}
	})
	return e.provider
}

// MediaExt is the extension screenshots are cached under on disk. The public
// path always ends in .webp per the API contract; the response carries the
// image's real content type.
const MediaExt = ".img"

// expandProviderURL fills a provider template. {url} is percent-encoded,
// {url_raw} is not, and {key} is the configured API key.
func expandProviderURL(template, target, key string) string {
	r := strings.NewReplacer(
		"{url}", url.QueryEscape(target),
		"{url_raw}", target,
		"{key}", url.QueryEscape(key),
	)
	out := r.Replace(template)
	if out == template {
		// No placeholder: assume the provider takes the URL as a trailing path
		// segment, the shape thum.io and friends use.
		out = strings.TrimSuffix(template, "/") + "/" + target
	}
	return out
}
