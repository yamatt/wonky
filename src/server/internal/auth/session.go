// Package auth implements Pocket ID (OIDC) login and the session cookie that
// both the Svelte SPA and the Firefox extension present.
//
// Sessions are stateless: an HttpOnly cookie carrying the OIDC subject claim,
// signed with an Ed25519 key that the service issues itself on first boot.
// That keeps Phase 1 to the single bookmarks table and leaves no shared secret
// to configure. There is still no server-side revocation, which is why
// sessions are short-lived: a leaked cookie is usable until it expires.
package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SessionCookieName is the cookie the SPA and extension send.
const SessionCookieName = "wonky_session"

// flowCookieName holds the state, PKCE verifier and nonce between /auth/login
// and /auth/callback.
const flowCookieName = "wonky_oidc_flow"

// ErrNoSession means the request carried no readable session.
var ErrNoSession = errors.New("no session")

// Session is the authenticated identity of a request. Sub is the immutable
// OIDC subject claim and the only thing ownership is ever keyed on.
type Session struct {
	Sub       string    `json:"sub"`
	Name      string    `json:"name,omitempty"`
	ExpiresAt time.Time `json:"exp"`
}

// Valid reports whether the session exists and has not expired.
func (s *Session) Valid() bool {
	return s != nil && s.Sub != "" && time.Now().Before(s.ExpiresAt)
}

// signer seals and opens small JSON payloads with the service's signing key.
//
// A token is "<key id>.<payload>.<signature>". Naming the key lets a rotation
// keep verifying cookies the previous key signed, so nobody is signed out when
// the key changes.
type signer struct{ keys *SigningKeys }

func (s signer) seal(v any) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	body := s.keys.ActiveID() + "." + base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(s.keys.sign([]byte(body))), nil
}

func (s signer) open(token string, dst any) error {
	// The key id is hex and the payload is base64url, so neither contains a
	// dot and a plain split is unambiguous.
	id, rest, ok := strings.Cut(token, ".")
	if !ok {
		return errors.New("malformed token")
	}
	encoded, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return errors.New("malformed token")
	}
	body := id + "." + encoded

	signature, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return errors.New("malformed signature")
	}
	if !s.keys.verify(id, []byte(body), signature) {
		return errors.New("signature could not be verified")
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return errors.New("malformed payload")
	}
	return json.Unmarshal(payload, dst)
}

// SessionFrom returns the verified session on a request, or ErrNoSession.
func (a *Authenticator) SessionFrom(r *http.Request) (*Session, error) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil {
		return nil, ErrNoSession
	}
	var s Session
	if err := a.signer.open(c.Value, &s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoSession, err)
	}
	if !s.Valid() {
		return nil, fmt.Errorf("%w: expired", ErrNoSession)
	}
	return &s, nil
}

// Issue writes a signed session cookie for s. Callback uses it after a
// successful login; it is also how a test or an alternative login path can
// establish a session.
func (a *Authenticator) Issue(w http.ResponseWriter, s Session) error {
	token, err := a.signer.seal(s)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  s.ExpiresAt,
		MaxAge:   int(time.Until(s.ExpiresAt).Seconds()),
		HttpOnly: true,
		Secure:   a.cfg.SecureCookies,
		// Lax lets the browser send the cookie on the top-level redirect back
		// from Pocket ID, and the extension sets its own origin anyway.
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// ClearSession expires the session cookie.
func (a *Authenticator) ClearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}
