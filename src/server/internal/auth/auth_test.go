package auth

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testKeys(t *testing.T) *SigningKeys {
	t.Helper()
	keys, err := NewSigningKeys("", discard())
	if err != nil {
		t.Fatalf("issuing signing keys: %v", err)
	}
	return keys
}

func testAuth(t *testing.T, allowed ...string) *Authenticator {
	t.Helper()
	return New(&config.Config{
		SessionLifetime: time.Hour,
		AllowedSubs:     allowed,
		Issuer:          "https://id.example.com",
		ClientID:        "wonky",
	}, testKeys(t), discard())
}

func TestSessionRoundTrip(t *testing.T) {
	a := testAuth(t)
	rec := httptest.NewRecorder()
	want := Session{Sub: "user-123", Name: "Ada", ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second)}

	if err := a.Issue(rec, want); err != nil {
		t.Fatalf("issuing session: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}

	got, err := a.SessionFrom(req)
	if err != nil {
		t.Fatalf("reading session: %v", err)
	}
	if got.Sub != want.Sub || got.Name != want.Name {
		t.Errorf("session = %+v, want %+v", got, want)
	}
	if !got.Valid() {
		t.Error("round-tripped session is not valid")
	}
}

func TestSessionRejectsTamperingAndExpiry(t *testing.T) {
	a := testAuth(t)

	rec := httptest.NewRecorder()
	if err := a.Issue(rec, Session{Sub: "user-123", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}
	cookie := rec.Result().Cookies()[0]

	t.Run("tampered payload", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "ZXZpbA." + cookie.Value[len(cookie.Value)-20:]})
		if _, err := a.SessionFrom(req); err == nil {
			t.Error("a forged cookie was accepted")
		}
	})

	t.Run("another instance's key", func(t *testing.T) {
		other := New(&config.Config{SessionLifetime: time.Hour}, testKeys(t), discard())
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(cookie)
		if _, err := other.SessionFrom(req); err == nil {
			t.Error("a cookie signed by another instance was accepted")
		}
	})

	t.Run("expired", func(t *testing.T) {
		expired := httptest.NewRecorder()
		if err := a.Issue(expired, Session{Sub: "user-123", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
			t.Fatalf("issuing session: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, c := range expired.Result().Cookies() {
			req.AddCookie(c)
		}
		if _, err := a.SessionFrom(req); err == nil {
			t.Error("an expired session was accepted")
		}
	})

	t.Run("no cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if _, err := a.SessionFrom(req); err == nil {
			t.Error("a request with no cookie produced a session")
		}
	})
}

func TestSessionCookieIsHttpOnly(t *testing.T) {
	a := testAuth(t)
	rec := httptest.NewRecorder()
	if err := a.Issue(rec, Session{Sub: "s", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}
	c := rec.Result().Cookies()[0]
	if !c.HttpOnly {
		t.Error("the session cookie is not HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax so the OIDC redirect carries it", c.SameSite)
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                      "/",
		"/":                     "/",
		"/b/abc123":             "/b/abc123",
		"/search?q=1":           "/search?q=1",
		"//evil.example/":       "/",
		"https://evil.example/": "/",
		"javascript:alert(1)":   "/",
		"evil.example":          "/",
	}
	for in, want := range cases {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMiddlewareGuardsWrites(t *testing.T) {
	a := testAuth(t)
	denied := false
	handler := a.Middleware(func(w http.ResponseWriter, r *http.Request, reason string) {
		denied = true
		w.WriteHeader(http.StatusUnauthorized)
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	t.Run("reads are public", func(t *testing.T) {
		denied = false
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bookmarks", nil))
		if denied || rec.Code != http.StatusOK {
			t.Errorf("an anonymous read was rejected with %d", rec.Code)
		}
	})

	t.Run("anonymous writes are refused", func(t *testing.T) {
		denied = false
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/bookmarks", nil))
		if !denied || rec.Code != http.StatusUnauthorized {
			t.Errorf("an anonymous write got %d, want 401", rec.Code)
		}
	})

	t.Run("signed-in writes pass", func(t *testing.T) {
		denied = false
		issued := httptest.NewRecorder()
		if err := a.Issue(issued, Session{Sub: "user-123", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatalf("issuing session: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/bookmarks", nil)
		for _, c := range issued.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if denied || rec.Code != http.StatusOK {
			t.Errorf("an authenticated write got %d, want 200", rec.Code)
		}
	})

	t.Run("logout needs no session", func(t *testing.T) {
		denied = false
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/auth/logout", nil))
		if denied || rec.Code != http.StatusOK {
			t.Errorf("signing out without a session got %d, want 200", rec.Code)
		}
	})
}

func TestAllowedSubsRestrictWrites(t *testing.T) {
	a := testAuth(t, "owner-sub")

	issued := httptest.NewRecorder()
	if err := a.Issue(issued, Session{Sub: "someone-else", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}

	handler := a.Middleware(func(w http.ResponseWriter, r *http.Request, reason string) {
		w.WriteHeader(http.StatusUnauthorized)
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	req := httptest.NewRequest(http.MethodDelete, "/api/bookmarks/abc", nil)
	for _, c := range issued.Result().Cookies() {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("a user outside ALLOWED_SUBS got %d, want 401", rec.Code)
	}
}
