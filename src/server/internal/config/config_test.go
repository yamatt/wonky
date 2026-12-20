package config_test

import (
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := config.Load("test")
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.AuthEnabled() {
		t.Error("auth is enabled with no issuer configured")
	}
	if cfg.SessionLifetime != 12*time.Hour {
		t.Errorf("SessionLifetime = %v, want 12h", cfg.SessionLifetime)
	}
	if cfg.SecureCookies {
		t.Error("cookies should not be marked Secure for an http base URL")
	}
	if cfg.RedirectURL != "http://localhost:8080/auth/callback" {
		t.Errorf("RedirectURL = %q, want one derived from BASE_URL", cfg.RedirectURL)
	}
}

func TestLoadFromEnvironment(t *testing.T) {
	t.Setenv("LISTEN_ADDR", "127.0.0.1:9000")
	t.Setenv("BASE_URL", "https://bookmarks.example.com/")
	t.Setenv("DB_PATH", "/data/bookmarks.db")
	t.Setenv("MEDIA_DIR", "/data/media")
	t.Setenv("OIDC_ISSUER_URL", "https://id.example.com/")
	t.Setenv("OIDC_CLIENT_ID", "wonky")
	t.Setenv("SESSION_LIFETIME", "2h")
	t.Setenv("ALLOWED_SUBS", "sub-a, sub-b ,")

	cfg, err := config.Load("test")
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if cfg.BaseURL != "https://bookmarks.example.com" {
		t.Errorf("BaseURL = %q, want the trailing slash removed", cfg.BaseURL)
	}
	if cfg.Issuer != "https://id.example.com" {
		t.Errorf("Issuer = %q, want the trailing slash removed", cfg.Issuer)
	}
	if !cfg.SecureCookies {
		t.Error("cookies should be Secure behind https")
	}
	if cfg.SessionLifetime != 2*time.Hour {
		t.Errorf("SessionLifetime = %v", cfg.SessionLifetime)
	}
	if !cfg.AuthEnabled() {
		t.Error("auth should be enabled with an issuer and client id")
	}

	if !cfg.CanWrite("sub-a") || !cfg.CanWrite("sub-b") {
		t.Error("an allow-listed subject may not write")
	}
	if cfg.CanWrite("sub-c") || cfg.CanWrite("") {
		t.Error("a subject outside the allow-list may write")
	}
}

func TestCanWriteWithNoAllowList(t *testing.T) {
	cfg, err := config.Load("test")
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if !cfg.CanWrite("anyone") {
		t.Error("with no ALLOWED_SUBS every authenticated user should be able to write")
	}
	if cfg.CanWrite("") {
		t.Error("an empty subject is not a user")
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	t.Run("base url", func(t *testing.T) {
		t.Setenv("BASE_URL", "not-a-url")
		if _, err := config.Load("test"); err == nil {
			t.Error("a relative BASE_URL was accepted")
		}
	})
	t.Run("bad duration", func(t *testing.T) {
		t.Setenv("SESSION_LIFETIME", "forever")
		if _, err := config.Load("test"); err == nil {
			t.Error("an unparsable SESSION_LIFETIME was accepted")
		}
	})
}

func TestBaseURLFallsBackToTheFlyAppName(t *testing.T) {
	// Fly.io injects this, so a fly.dev deployment needs no BASE_URL and the
	// app's hostname never has to be committed.
	t.Setenv("FLY_APP_NAME", "my-bookmarks")

	cfg, err := config.Load("test")
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if cfg.BaseURL != "https://my-bookmarks.fly.dev" {
		t.Errorf("BaseURL = %q, want it derived from FLY_APP_NAME", cfg.BaseURL)
	}
	if !cfg.SecureCookies {
		t.Error("a derived https base URL should mark cookies Secure")
	}
	if cfg.RedirectURL != "https://my-bookmarks.fly.dev/auth/callback" {
		t.Errorf("RedirectURL = %q", cfg.RedirectURL)
	}
}

func TestExplicitBaseURLWinsOverTheFlyAppName(t *testing.T) {
	t.Setenv("FLY_APP_NAME", "my-bookmarks")
	t.Setenv("BASE_URL", "https://bookmarks.example.com")

	cfg, err := config.Load("test")
	if err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if cfg.BaseURL != "https://bookmarks.example.com" {
		t.Errorf("BaseURL = %q, want the custom domain to win", cfg.BaseURL)
	}
}
