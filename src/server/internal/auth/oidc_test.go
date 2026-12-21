package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	josejwt "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/yamatt/wonky/src/server/internal/config"
)

// fakeProvider is a minimal OIDC provider: discovery document, JWKS, and a
// token endpoint that always hands back whatever id_token the test last
// staged in nextIDToken. It exists so Callback's actual success and failure
// paths — state, nonce, the allow-list — can be exercised end to end, rather
// than only through the unreachable-provider error path.
type fakeProvider struct {
	srv         *httptest.Server
	key         *rsa.PrivateKey
	clientID    string
	nextIDToken string
}

func newFakeProvider(t *testing.T, clientID string) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating a test signing key: %v", err)
	}
	fp := &fakeProvider{key: key, clientID: clientID}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                fp.srv.URL,
			"authorization_endpoint":                fp.srv.URL + "/authorize",
			"token_endpoint":                        fp.srv.URL + "/token",
			"jwks_uri":                              fp.srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(josejwt.JSONWebKeySet{Keys: []josejwt.JSONWebKey{{
			Key:       &fp.key.PublicKey,
			KeyID:     "test",
			Algorithm: "RS256",
			Use:       "sig",
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "test-access-token",
			"token_type":   "Bearer",
			"id_token":     fp.nextIDToken,
		})
	})

	fp.srv = httptest.NewServer(mux)
	t.Cleanup(fp.srv.Close)
	return fp
}

// issueIDToken signs an id_token as this provider, for a given subject and
// nonce. Tests that want a mismatch just pass a nonce other than the one
// Login actually generated.
func (fp *fakeProvider) issueIDToken(t *testing.T, sub, nonce string) string {
	t.Helper()
	signer, err := josejwt.NewSigner(
		josejwt.SigningKey{Algorithm: josejwt.RS256, Key: fp.key},
		(&josejwt.SignerOptions{}).WithType("JWT").WithHeader("kid", "test"),
	)
	if err != nil {
		t.Fatalf("building a test signer: %v", err)
	}

	claims := jwt.Claims{
		Issuer:   fp.srv.URL,
		Subject:  sub,
		Audience: jwt.Audience{fp.clientID},
		Expiry:   jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt: jwt.NewNumericDate(time.Now()),
	}
	extra := struct {
		Nonce string `json:"nonce"`
	}{Nonce: nonce}

	raw, err := jwt.Signed(signer).Claims(claims).Claims(extra).Serialize()
	if err != nil {
		t.Fatalf("signing a test id_token: %v", err)
	}
	return raw
}

// testAuthenticator builds an Authenticator pointed at the fake provider.
func testAuthenticator(t *testing.T, fp *fakeProvider, allowed ...string) *Authenticator {
	t.Helper()
	return New(&config.Config{
		SessionLifetime: time.Hour,
		AllowedSubs:     allowed,
		Issuer:          fp.srv.URL,
		ClientID:        fp.clientID,
		RedirectURL:     "https://wonky.example/auth/callback",
		Scopes:          []string{"openid"},
	}, testKeys(t), discard())
}

// login runs Login and hands back the state and nonce it put in the redirect,
// plus the request carrying the flow cookie it set, ready for Callback.
func login(t *testing.T, a *Authenticator) (state, nonce string, flowCookies []*http.Cookie) {
	t.Helper()
	rec := httptest.NewRecorder()
	a.Login(rec, httptest.NewRequest(http.MethodGet, "/auth/login", nil), "/bookmarks")

	loc, err := rec.Result().Location()
	if err != nil {
		t.Fatalf("Login did not redirect: %v", err)
	}
	state = loc.Query().Get("state")
	nonce = loc.Query().Get("nonce")
	if state == "" || nonce == "" {
		t.Fatalf("redirect carried no state/nonce: %s", loc)
	}
	return state, nonce, rec.Result().Cookies()
}

// callback builds the recorder and request Callback needs: a GET carrying
// whatever flow cookies Login set. state and code are passed to Callback
// directly, as query parameters would be read from the real request.
func callback(flowCookies []*http.Cookie) (*httptest.ResponseRecorder, *http.Request) {
	req := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	for _, c := range flowCookies {
		req.AddCookie(c)
	}
	return httptest.NewRecorder(), req
}

func TestCallbackIssuesASessionOnAGoodLogin(t *testing.T) {
	fp := newFakeProvider(t, "wonky-client")
	a := testAuthenticator(t, fp)

	state, nonce, cookies := login(t, a)
	fp.nextIDToken = fp.issueIDToken(t, "user-abc", nonce)

	rec, req := callback(cookies)
	next, err := a.Callback(rec, req, "test-code", state, "")
	if err != nil {
		t.Fatalf("Callback failed on a good login: %v", err)
	}
	if next != "/bookmarks" {
		t.Errorf("next = %q, want /bookmarks", next)
	}

	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie was issued")
	}

	verify := httptest.NewRequest(http.MethodGet, "/", nil)
	verify.AddCookie(session)
	got, err := a.SessionFrom(verify)
	if err != nil {
		t.Fatalf("the issued session could not be read back: %v", err)
	}
	if got.Sub != "user-abc" {
		t.Errorf("session sub = %q, want user-abc", got.Sub)
	}
}

func TestCallbackRejectsWrongState(t *testing.T) {
	fp := newFakeProvider(t, "wonky-client")
	a := testAuthenticator(t, fp)

	_, nonce, cookies := login(t, a)
	// The id_token is never even reached: the state check runs before the
	// token exchange. Staged anyway, so a bug that reordered the checks would
	// fail loudly rather than by accident succeeding.
	fp.nextIDToken = fp.issueIDToken(t, "user-abc", nonce)

	rec, req := callback(cookies)
	if _, err := a.Callback(rec, req, "test-code", "not-the-real-state", ""); err == nil {
		t.Fatal("a callback with the wrong state was accepted")
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			t.Fatal("a session cookie was issued despite the state mismatch")
		}
	}
}

func TestCallbackRejectsNonceMismatch(t *testing.T) {
	fp := newFakeProvider(t, "wonky-client")
	a := testAuthenticator(t, fp)

	state, _, cookies := login(t, a)
	// An id_token signed with a nonce other than the one Login generated —
	// what a replayed or substituted token looks like.
	fp.nextIDToken = fp.issueIDToken(t, "user-abc", "not-the-real-nonce")

	rec, req := callback(cookies)
	if _, err := a.Callback(rec, req, "test-code", state, ""); err == nil {
		t.Fatal("a callback with a mismatched id_token nonce was accepted")
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			t.Fatal("a session cookie was issued despite the nonce mismatch")
		}
	}
}

func TestCallbackRejectsUserNotOnAllowList(t *testing.T) {
	fp := newFakeProvider(t, "wonky-client")
	a := testAuthenticator(t, fp, "owner-sub")

	state, nonce, cookies := login(t, a)
	fp.nextIDToken = fp.issueIDToken(t, "someone-else", nonce)

	rec, req := callback(cookies)
	if _, err := a.Callback(rec, req, "test-code", state, ""); err == nil {
		t.Fatal("a user outside ALLOWED_SUBS was issued a session")
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			t.Fatal("a session cookie was issued despite the allow-list rejection")
		}
	}
}

func TestCallbackRejectsProviderError(t *testing.T) {
	fp := newFakeProvider(t, "wonky-client")
	a := testAuthenticator(t, fp)

	_, _, cookies := login(t, a)
	rec, req := callback(cookies)
	if _, err := a.Callback(rec, req, "", "", "access_denied"); err == nil {
		t.Fatal("an identity-provider error was not surfaced")
	}
}
