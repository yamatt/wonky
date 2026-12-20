package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// SigningKeys holds the Ed25519 key that signs session cookies.
//
// Sessions stay stateless: the cookie carries its own claims. Signing them
// with a key pair rather than a shared secret means the verifying half can be
// handed out without letting anyone mint a session, and that what the service
// holds is a key rather than a password-shaped string.
//
// The key is generated out of band and supplied as a secret
// (SESSION_PRIVATE_KEY). With none set, one is generated in memory so a local
// or read-only instance still runs; every session then ends at restart.
type SigningKeys struct {
	id        string
	private   ed25519.PrivateKey
	public    ed25519.PublicKey
	ephemeral bool
}

// NewSigningKeys parses the configured signing key, or generates a throwaway
// one when none is configured.
//
// The key is a PKCS#8 Ed25519 private key in PEM, as produced by
// `openssl genpkey -algorithm ed25519`. Because environment variables carry
// newlines awkwardly, a base64-encoded copy of that PEM is accepted too.
func NewSigningKeys(privateKeyPEM string, log *slog.Logger) (*SigningKeys, error) {
	if strings.TrimSpace(privateKeyPEM) == "" {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("generating a session key: %w", err)
		}
		keys := newKeys(public, private)
		keys.ephemeral = true
		log.Warn("SESSION_PRIVATE_KEY is unset, so a throwaway session key was generated; " +
			"everyone will be signed out when this process restarts")
		return keys, nil
	}

	private, err := parsePrivateKey(privateKeyPEM)
	if err != nil {
		return nil, err
	}
	public, ok := private.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("SESSION_PRIVATE_KEY is not an Ed25519 key")
	}
	return newKeys(public, private), nil
}

func newKeys(public ed25519.PublicKey, private ed25519.PrivateKey) *SigningKeys {
	return &SigningKeys{id: keyID(public), private: private, public: public}
}

// ActiveID identifies the signing key. The cookie carries it so a cookie
// signed by a replaced key fails as an unknown key rather than as a corrupt
// signature, and so a verifying key set could be added later without changing
// the cookie format.
func (k *SigningKeys) ActiveID() string { return k.id }

// Ephemeral reports whether the key was generated at boot rather than
// configured, so the caller can warn about it.
func (k *SigningKeys) Ephemeral() bool { return k.ephemeral }

// PublicKeyPEM is the verifying half, safe to publish.
func (k *SigningKeys) PublicKeyPEM() (string, error) {
	der, err := x509.MarshalPKIXPublicKey(k.public)
	if err != nil {
		return "", fmt.Errorf("encoding the session public key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

func (k *SigningKeys) sign(body []byte) []byte {
	return ed25519.Sign(k.private, body)
}

func (k *SigningKeys) verify(id string, body, sig []byte) bool {
	if id != k.id {
		return false
	}
	return ed25519.Verify(k.public, body, sig)
}

// parsePrivateKey accepts the key in any of the shapes it plausibly arrives in:
// a PEM document, base64 of that document, or the bare base64 body with the
// "-----BEGIN PRIVATE KEY-----" armour stripped off.
func parsePrivateKey(value string) (ed25519.PrivateKey, error) {
	value = strings.TrimSpace(value)

	var der []byte
	if block, _ := pem.Decode([]byte(value)); block != nil {
		der = block.Bytes
	} else {
		// Not PEM as given. Whitespace and newlines carry badly through
		// environment variables, so try base64 of the whole thing: either of
		// the PEM document, or of the DER directly.
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value), ""))
		if err != nil {
			return nil, errors.New("SESSION_PRIVATE_KEY is not a PEM private key, " +
				"nor base64 of one; it should be the output of " +
				"`openssl genpkey -algorithm ed25519`, including the BEGIN and END lines")
		}
		if block, _ := pem.Decode(decoded); block != nil {
			der = block.Bytes
		} else {
			der = decoded
		}
	}

	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("parsing SESSION_PRIVATE_KEY: %w", err)
	}
	private, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("SESSION_PRIVATE_KEY is a %T, want an Ed25519 key", parsed)
	}
	return private, nil
}

// keyID identifies a key by its public half, so it is stable for the life of
// the key and reveals nothing secret.
func keyID(public ed25519.PublicKey) string {
	sum := sha256.Sum256(public)
	return hex.EncodeToString(sum[:6])
}
