// Command wonky runs the bookmark service: one static binary holding the API,
// the Svelte interface and the SQLite schema.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	// Embeds Mozilla's root certificates, used only when the host supplies
	// none. That is what lets the release image be an empty scratch layer:
	// without roots, OIDC discovery and every page fetch would fail. The
	// bundle is a build-time snapshot, so it is kept current by dependency
	// updates like any other package.
	_ "golang.org/x/crypto/x509roots/fallback"

	"github.com/yamatt/wonky/src/server/internal/api"
	"github.com/yamatt/wonky/src/server/internal/auth"
	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/enrich"
	"github.com/yamatt/wonky/src/server/internal/store"
	"github.com/yamatt/wonky/src/server/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// enrichWorkers is how many background metadata fetches may run at once.
const enrichWorkers = 2

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wonky:", err)
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel(),
	}))
	slog.SetDefault(log)

	cfg, err := config.Load(buildVersion())
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if dir := filepath.Dir(cfg.DBPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating database directory %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(cfg.MediaDir, 0o755); err != nil {
		return fmt.Errorf("creating media directory %s: %w", cfg.MediaDir, err)
	}

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	keys, err := auth.NewSigningKeys(cfg.SessionPrivateKey, log)
	if err != nil {
		return err
	}
	authenticator := auth.New(cfg, keys, log)
	enricher := enrich.New(cfg, st, log)
	enricher.Start(ctx, enrichWorkers)
	defer enricher.Stop()

	spa, err := web.FS()
	if err != nil {
		return fmt.Errorf("loading embedded interface: %w", err)
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.NewServer(cfg, st, authenticator, enricher, log).Router(spa),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	announce(log, cfg, keys)

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr, "base_url", cfg.BaseURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	return nil
}

// announce logs the things an operator most often gets wrong.
func announce(log *slog.Logger, cfg *config.Config, keys *auth.SigningKeys) {
	if !cfg.AuthEnabled() {
		log.Warn("OIDC is not configured, so this instance is read-only; " +
			"set OIDC_ISSUER_URL and OIDC_CLIENT_ID to be able to add bookmarks")
	} else {
		log.Info("authentication configured",
			"issuer", cfg.Issuer,
			"redirect_url", cfg.RedirectURL,
			"restricted", len(cfg.AllowedSubs) > 0)
	}
	if !cfg.ScreenshotsEnabled() {
		log.Info("no screenshot provider configured; bookmarks will have no thumbnails")
	}
	log.Info("signing sessions",
		"key_id", keys.ActiveID(),
		"session_lifetime", cfg.SessionLifetime.String())

	if !web.Built() {
		log.Warn("no web interface is embedded in this binary; build ui/ before compiling")
	}
}

func logLevel() slog.Level {
	switch os.Getenv("LOG_LEVEL") {
	case "debug", "DEBUG":
		return slog.LevelDebug
	case "warn", "WARN":
		return slog.LevelWarn
	case "error", "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// buildVersion prefers the linker-provided version, falling back to the VCS
// stamp Go embeds in module builds.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:7]
		}
	}
	return version
}
