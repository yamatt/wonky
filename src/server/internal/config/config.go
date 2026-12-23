// Package config loads Wonky's configuration from the environment.
//
// Everything has a usable default except the OIDC settings: without them the
// instance starts read-only, which is fine for a first look but means nobody
// can add a bookmark.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully resolved configuration for one instance.
type Config struct {
	ListenAddr string
	BaseURL    string
	DBPath     string
	MediaDir   string
	SiteTitle  string

	// SiteDescription is shown near the top of the page, so the person running
	// this instance can say what it's for. Empty means nothing is shown.
	SiteDescription string

	// Pocket ID (OIDC). ClientSecret is optional: a public client relying on
	// PKCE alone works too.
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string

	// SessionPrivateKey is the PEM Ed25519 key that signs session cookies,
	// generated out of band and supplied as a secret. Parsed by the auth
	// package; empty means a throwaway key is generated at boot.
	SessionPrivateKey string
	SessionLifetime   time.Duration
	SecureCookies     bool

	// AllowedSubs restricts who may write, by immutable OIDC subject claim.
	// Empty means anyone Pocket ID authenticates may write.
	AllowedSubs []string

	// CORSOrigins are extra origins allowed to make credentialed requests, for
	// the Firefox extension (e.g. moz-extension://<uuid>).
	CORSOrigins []string

	// Screenshots: an external provider URL template. {url} is replaced with
	// the percent-encoded bookmark URL, {url_raw} with the URL as-is (some
	// providers want it unescaped) and {key} with SCREENSHOT_API_KEY. When
	// this is empty, screenshots are instead captured by a local headless
	// Chromium, unless DisableScreenshots says not to bother with either.
	ScreenshotProviderURL string
	ScreenshotAPIKey      string
	DisableScreenshots    bool

	// ChromiumPath overrides where the headless browser binary is found.
	// Empty means search the usual names on PATH (chromium, chromium-browser,
	// google-chrome, ...), which is what the production image relies on.
	ChromiumPath string

	// EnrichTimeout bounds each outbound fetch for title/description/screenshot.
	EnrichTimeout time.Duration
	// EnrichAllowPrivate permits enrichment fetches to private and loopback
	// addresses. Off by default so a bookmark URL cannot be used to probe the
	// network the instance sits on. It also governs federation's outbound
	// fetches, which are the more exposed of the two: an inbox POST names the
	// key to fetch before anything about it has been verified.
	EnrichAllowPrivate bool

	// APUsername is the local part of the instance's fediverse handle, so the
	// actor is @<APUsername>@<host of BaseURL>.
	APUsername string

	Version string
}

// DefaultAPUsername is the local part of the handle when none is configured.
const DefaultAPUsername = "bookmarks"

// APDomain is the host remote servers know this instance by: the host of
// BaseURL, which is also the domain half of the fediverse handle.
//
// Derived here rather than stored, so it cannot drift from BaseURL and so a
// Config assembled by hand — as the tests do — still has a working handle.
func (c *Config) APDomain() string {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// APName is the local part of the handle.
func (c *Config) APName() string {
	if c.APUsername == "" {
		return DefaultAPUsername
	}
	return c.APUsername
}

// APHandle is the instance's fediverse handle, as a person would type it into
// a search box on another server.
func (c *Config) APHandle() string { return "@" + c.APName() + "@" + c.APDomain() }

// APActorID is the actor's canonical id, which is also the URL its document is
// served from. Every other federation identifier is built from it.
func (c *Config) APActorID() string { return c.BaseURL + "/ap/actor" }

// APKeyID identifies the actor's signing key, as it appears in the keyId of
// every signature this instance makes.
func (c *Config) APKeyID() string { return c.APActorID() + "#main-key" }

// AuthEnabled reports whether OIDC is configured. Without it the instance is
// read-only.
func (c *Config) AuthEnabled() bool { return c.Issuer != "" && c.ClientID != "" }

// ScreenshotsEnabled reports whether a bookmark's screenshot will be
// captured at all — by an external provider if one is configured, or by the
// local headless Chromium otherwise.
func (c *Config) ScreenshotsEnabled() bool {
	return c.ScreenshotProviderURL != "" || !c.DisableScreenshots
}

// CanWrite reports whether the given OIDC subject may modify bookmarks.
func (c *Config) CanWrite(sub string) bool {
	if sub == "" {
		return false
	}
	if len(c.AllowedSubs) == 0 {
		return true
	}
	for _, s := range c.AllowedSubs {
		if s == sub {
			return true
		}
	}
	return false
}

// Load reads configuration from the environment.
func Load(version string) (*Config, error) {
	c := &Config{
		ListenAddr:            env("LISTEN_ADDR", ":8080"),
		BaseURL:               strings.TrimSuffix(defaultBaseURL(), "/"),
		DBPath:                env("DB_PATH", "wonky.db"),
		MediaDir:              env("MEDIA_DIR", "media"),
		SiteTitle:             env("SITE_TITLE", "Wonky"),
		SiteDescription:       os.Getenv("SITE_DESCRIPTION"),
		Issuer:                strings.TrimSuffix(os.Getenv("OIDC_ISSUER_URL"), "/"),
		ClientID:              os.Getenv("OIDC_CLIENT_ID"),
		ClientSecret:          os.Getenv("OIDC_CLIENT_SECRET"),
		RedirectURL:           os.Getenv("OIDC_REDIRECT_URL"),
		Scopes:                splitList(env("OIDC_SCOPES", "openid,profile,email")),
		SessionPrivateKey:     os.Getenv("SESSION_PRIVATE_KEY"),
		SessionLifetime:       12 * time.Hour,
		AllowedSubs:           splitList(os.Getenv("ALLOWED_SUBS")),
		CORSOrigins:           splitList(os.Getenv("CORS_ORIGINS")),
		ScreenshotProviderURL: os.Getenv("SCREENSHOT_PROVIDER_URL"),
		ScreenshotAPIKey:      os.Getenv("SCREENSHOT_API_KEY"),
		ChromiumPath:          os.Getenv("CHROMIUM_PATH"),
		EnrichTimeout:         15 * time.Second,
		APUsername:            env("AP_USERNAME", "bookmarks"),
		Version:               version,
	}

	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("BASE_URL must be an absolute URL, got %q", c.BaseURL)
	}
	c.SecureCookies = u.Scheme == "https"

	if err := validUsername(c.APUsername); err != nil {
		return nil, fmt.Errorf("AP_USERNAME: %w", err)
	}

	if c.RedirectURL == "" {
		c.RedirectURL = c.BaseURL + "/auth/callback"
	}

	if err := parseDuration("SESSION_LIFETIME", &c.SessionLifetime); err != nil {
		return nil, err
	}
	if err := parseDuration("ENRICH_TIMEOUT", &c.EnrichTimeout); err != nil {
		return nil, err
	}
	if err := parseBool("SECURE_COOKIES", &c.SecureCookies); err != nil {
		return nil, err
	}
	if err := parseBool("ENRICH_ALLOW_PRIVATE", &c.EnrichAllowPrivate); err != nil {
		return nil, err
	}
	if err := parseBool("DISABLE_SCREENSHOTS", &c.DisableScreenshots); err != nil {
		return nil, err
	}

	return c, nil
}

// defaultBaseURL resolves the instance's public URL.
//
// Fly.io injects FLY_APP_NAME into every machine, so a deployment on a
// fly.dev hostname needs no configuration and nothing identifying the app has
// to be committed. Set BASE_URL explicitly for a custom domain, or anywhere
// else.
func defaultBaseURL() string {
	if v := os.Getenv("BASE_URL"); v != "" {
		return v
	}
	if app := os.Getenv("FLY_APP_NAME"); app != "" {
		return "https://" + app + ".fly.dev"
	}
	return "http://localhost:8080"
}

// validUsername keeps the handle to what WebFinger and a fediverse search box
// can carry: an "acct:" local part is not a free-text field.
func validUsername(name string) error {
	if name == "" {
		return fmt.Errorf("must not be empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("must be at most 64 characters, got %d", len(name))
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '_', r == '-', r == '.':
		default:
			return fmt.Errorf("may only contain letters, digits, underscore, hyphen and dot, got %q", r)
		}
	}
	return nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseDuration(key string, dst *time.Duration) error {
	v := os.Getenv(key)
	if v == "" {
		return nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*dst = d
	return nil
}

func parseBool(key string, dst *bool) error {
	v := os.Getenv(key)
	if v == "" {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*dst = b
	return nil
}

func splitList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
