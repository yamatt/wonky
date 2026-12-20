package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/yamatt/wonky/src/server/internal/config"
)

// Authenticator runs the authorization code flow against Pocket ID.
//
// Discovery is lazy: the instance still boots when the identity provider is
// briefly unreachable, and the first login attempt retries it.
type Authenticator struct {
	cfg    *config.Config
	log    *slog.Logger
	keys   *SigningKeys
	signer signer

	mu       sync.Mutex
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
}

// New builds an Authenticator around the given signing keys. It never contacts
// the provider.
func New(cfg *config.Config, keys *SigningKeys, log *slog.Logger) *Authenticator {
	return &Authenticator{
		cfg:    cfg,
		log:    log,
		keys:   keys,
		signer: signer{keys: keys},
	}
}

// Enabled reports whether OIDC is configured.
func (a *Authenticator) Enabled() bool { return a.cfg.AuthEnabled() }

// discover resolves the provider metadata, caching it after the first success.
func (a *Authenticator) discover(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	if !a.Enabled() {
		return nil, nil, errors.New("authentication is not configured on this instance")
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.oauth != nil {
		return a.oauth, a.verifier, nil
	}

	provider, err := oidc.NewProvider(ctx, a.cfg.Issuer)
	if err != nil {
		return nil, nil, fmt.Errorf("discovering OIDC issuer %s: %w", a.cfg.Issuer, err)
	}
	a.provider = provider
	a.verifier = provider.Verifier(&oidc.Config{ClientID: a.cfg.ClientID})
	a.oauth = &oauth2.Config{
		ClientID:     a.cfg.ClientID,
		ClientSecret: a.cfg.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  a.cfg.RedirectURL,
		Scopes:       a.cfg.Scopes,
	}
	return a.oauth, a.verifier, nil
}

// flowState is held in a short-lived signed cookie across the redirect.
type flowState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Next     string `json:"r,omitempty"`
}

// Login starts the authorization code flow with PKCE.
func (a *Authenticator) Login(w http.ResponseWriter, r *http.Request, next string) {
	oauthCfg, _, err := a.discover(r.Context())
	if err != nil {
		a.log.Error("oidc discovery failed", "error", err)
		http.Error(w, "authentication is unavailable", http.StatusServiceUnavailable)
		return
	}

	state, err := randomToken()
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	nonce, err := randomToken()
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()

	token, err := a.signer.seal(flowState{
		State:    state,
		Verifier: verifier,
		Nonce:    nonce,
		Next:     SafeNext(next),
	})
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flowCookieName,
		Value:    token,
		Path:     "/auth",
		MaxAge:   int((10 * time.Minute).Seconds()),
		HttpOnly: true,
		Secure:   a.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, oauthCfg.AuthCodeURL(state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
	), http.StatusFound)
}

// Callback completes the flow: it verifies state, exchanges the code, checks
// the ID token and nonce, and issues the session cookie. It returns the path
// the browser should be sent to.
func (a *Authenticator) Callback(w http.ResponseWriter, r *http.Request, code, state, authErr string) (string, error) {
	// The flow cookie is single-use whatever happens next.
	defer http.SetCookie(w, &http.Cookie{
		Name: flowCookieName, Value: "", Path: "/auth",
		MaxAge: -1, HttpOnly: true, Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode,
	})

	if authErr != "" {
		return "", fmt.Errorf("identity provider returned an error: %s", authErr)
	}
	if code == "" || state == "" {
		return "", errors.New("missing code or state")
	}

	c, err := r.Cookie(flowCookieName)
	if err != nil {
		return "", errors.New("login has expired, please try again")
	}
	var flow flowState
	if err := a.signer.open(c.Value, &flow); err != nil {
		return "", errors.New("login state could not be verified")
	}
	if flow.State == "" || flow.State != state {
		return "", errors.New("login state did not match")
	}

	oauthCfg, verifier, err := a.discover(r.Context())
	if err != nil {
		return "", err
	}

	token, err := oauthCfg.Exchange(r.Context(), code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return "", fmt.Errorf("exchanging authorization code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return "", errors.New("identity provider returned no id_token")
	}
	idToken, err := verifier.Verify(r.Context(), rawIDToken)
	if err != nil {
		return "", fmt.Errorf("verifying id_token: %w", err)
	}
	if idToken.Nonce != flow.Nonce {
		return "", errors.New("id_token nonce did not match")
	}
	if idToken.Subject == "" {
		return "", errors.New("id_token carries no subject claim")
	}

	var claims struct {
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
	}
	if err := idToken.Claims(&claims); err != nil {
		a.log.Warn("could not read id_token claims", "error", err)
	}
	name := claims.Name
	if name == "" {
		name = claims.PreferredUsername
	}

	if !a.cfg.CanWrite(idToken.Subject) {
		// Authenticated, but not on this instance's allow-list. Say so rather
		// than handing out a session that cannot do anything.
		return "", fmt.Errorf("user %s is not permitted on this instance", idToken.Subject)
	}

	s := Session{
		Sub:       idToken.Subject,
		Name:      name,
		ExpiresAt: time.Now().Add(a.cfg.SessionLifetime),
	}
	if err := a.Issue(w, s); err != nil {
		return "", fmt.Errorf("issuing session: %w", err)
	}
	a.log.Info("session issued", "sub", s.Sub)

	return flow.Next, nil
}

// SafeNext keeps post-login redirects inside this instance: only a rooted path,
// never a scheme, host or protocol-relative URL.
func SafeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return u.RequestURI()
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
