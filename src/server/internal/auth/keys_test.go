package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
)

// newKeyPEM produces a PKCS#8 Ed25519 key in PEM, the same shape as
// `openssl genpkey -algorithm ed25519`.
func newKeyPEM(t *testing.T) string {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatalf("encoding the key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestConfiguredKeyIsStableAcrossRestarts(t *testing.T) {
	keyPEM := newKeyPEM(t)

	first, err := NewSigningKeys(keyPEM, discard())
	if err != nil {
		t.Fatalf("loading the key: %v", err)
	}
	if first.Ephemeral() {
		t.Error("a configured key was reported as throwaway")
	}

	// The point of holding the key as a secret: a restart with the same secret
	// keeps every session alive.
	issued := httptest.NewRecorder()
	before := New(&config.Config{SessionLifetime: 12 * time.Hour}, first, discard())
	if err := before.Issue(issued, Session{Sub: "user-123", ExpiresAt: time.Now().Add(12 * time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}

	second, err := NewSigningKeys(keyPEM, discard())
	if err != nil {
		t.Fatalf("reloading the key: %v", err)
	}
	if first.ActiveID() != second.ActiveID() {
		t.Errorf("key id changed across restart: %s then %s", first.ActiveID(), second.ActiveID())
	}

	after := New(&config.Config{SessionLifetime: 12 * time.Hour}, second, discard())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range issued.Result().Cookies() {
		req.AddCookie(c)
	}
	if _, err := after.SessionFrom(req); err != nil {
		t.Errorf("a session issued before the restart was rejected after it: %v", err)
	}
}

func TestArmourlessKeyIsAccepted(t *testing.T) {
	keyPEM := newKeyPEM(t)

	// Someone who strips the BEGIN/END lines and pastes just the body should
	// not be left guessing why the key is rejected.
	var body strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(keyPEM), "\n") {
		if strings.HasPrefix(line, "-----") {
			continue
		}
		body.WriteString(line)
	}

	bare, err := NewSigningKeys(body.String(), discard())
	if err != nil {
		t.Fatalf("a key with the PEM armour stripped was rejected: %v", err)
	}
	full, err := NewSigningKeys(keyPEM, discard())
	if err != nil {
		t.Fatalf("loading PEM: %v", err)
	}
	if bare.ActiveID() != full.ActiveID() {
		t.Error("the same key with and without armour produced different ids")
	}
}

func TestBase64EncodedKeyIsAccepted(t *testing.T) {
	keyPEM := newKeyPEM(t)

	direct, err := NewSigningKeys(keyPEM, discard())
	if err != nil {
		t.Fatalf("loading PEM: %v", err)
	}
	// Environment variables carry newlines awkwardly, so a base64 copy of the
	// same PEM has to resolve to the same key.
	encoded, err := NewSigningKeys(base64.StdEncoding.EncodeToString([]byte(keyPEM)), discard())
	if err != nil {
		t.Fatalf("loading base64 PEM: %v", err)
	}
	if direct.ActiveID() != encoded.ActiveID() {
		t.Error("the same key read two ways produced different ids")
	}
}

func TestUnsetKeyIsGeneratedAndMarkedEphemeral(t *testing.T) {
	keys, err := NewSigningKeys("", discard())
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	if !keys.Ephemeral() {
		t.Error("a generated key should be reported as throwaway")
	}
	if keys.ActiveID() == "" {
		t.Error("the generated key has no id")
	}

	other, err := NewSigningKeys("", discard())
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	if other.ActiveID() == keys.ActiveID() {
		t.Error("two generated keys collided")
	}
}

func TestBadKeysAreRejected(t *testing.T) {
	rsaLike := "-----BEGIN PRIVATE KEY-----\nbm90IGEga2V5\n-----END PRIVATE KEY-----\n"

	for name, value := range map[string]string{
		"not PEM or base64": "this is not a key at all !!",
		"base64 of rubbish": base64.StdEncoding.EncodeToString([]byte("still not a key")),
		"PEM with bad DER":  rsaLike,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewSigningKeys(value, discard()); err == nil {
				t.Error("an unusable key was accepted")
			}
		})
	}
}

func TestCookieNamesItsKey(t *testing.T) {
	keys, err := NewSigningKeys(newKeyPEM(t), discard())
	if err != nil {
		t.Fatalf("loading the key: %v", err)
	}
	a := New(&config.Config{SessionLifetime: 12 * time.Hour}, keys, discard())

	rec := httptest.NewRecorder()
	if err := a.Issue(rec, Session{Sub: "user-123", ExpiresAt: time.Now().Add(12 * time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}
	value := rec.Result().Cookies()[0].Value

	if !strings.HasPrefix(value, keys.ActiveID()+".") {
		t.Errorf("cookie %q does not start with the key id %q", value, keys.ActiveID())
	}
	if n := strings.Count(value, "."); n != 2 {
		t.Errorf("cookie has %d separators, want key id, payload and signature", n)
	}

	// A cookie from an instance holding a different key must not verify, even
	// though the format is identical.
	otherKeys, err := NewSigningKeys(newKeyPEM(t), discard())
	if err != nil {
		t.Fatalf("loading the other key: %v", err)
	}
	other := New(&config.Config{SessionLifetime: 12 * time.Hour}, otherKeys, discard())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: value})
	if _, err := other.SessionFrom(req); err == nil {
		t.Error("a cookie signed by another key was accepted")
	}
}

func TestPublicKeyIsPublishable(t *testing.T) {
	keys, err := NewSigningKeys(newKeyPEM(t), discard())
	if err != nil {
		t.Fatalf("loading the key: %v", err)
	}
	publicPEM, err := keys.PublicKeyPEM()
	if err != nil {
		t.Fatalf("encoding the public key: %v", err)
	}
	if !strings.Contains(publicPEM, "BEGIN PUBLIC KEY") {
		t.Errorf("public key = %q, want a PEM public key", publicPEM)
	}
	if strings.Contains(publicPEM, "PRIVATE") {
		t.Error("the private key leaked into the public encoding")
	}
}
