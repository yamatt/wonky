package activitypub

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// keyBits is the actor key size. RSA-2048 is what the fediverse settled on:
// the HTTP Signatures draft everything implements names RSA-SHA256, and
// smaller keys are rejected by some servers.
const keyBits = 2048

// Keypair is the instance's actor key, parsed and in PEM.
type Keypair struct {
	Private *rsa.PrivateKey
	// PublicPEM is the SPKI document published in the actor's publicKeyPem,
	// and the exact bytes remote servers will cache.
	PublicPEM string
}

// LoadOrCreateKeypair returns the instance's actor keypair, generating and
// persisting one the first time it is asked.
//
// Generating here rather than taking it from the environment, unlike the
// session key: this key is published, so remote servers cache it. An operator
// who rotated it by changing an environment variable would silently break
// every signature until each of those caches expired. Keeping it in the
// database beside the followers it authenticates to makes the two impossible
// to separate.
func LoadOrCreateKeypair(ctx context.Context, st *store.Store) (*Keypair, error) {
	stored, err := st.APKeys(ctx)
	switch {
	case err == nil:
		return parseKeypair(stored)
	case !errors.Is(err, store.ErrNoKeys):
		return nil, err
	}

	priv, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return nil, fmt.Errorf("generating actor keypair: %w", err)
	}
	encoded, err := encodeKeypair(priv)
	if err != nil {
		return nil, err
	}

	// Another process may have got there first; the store returns whichever
	// key won rather than overwriting, so both agree on one identity.
	saved, err := st.SaveAPKeys(ctx, encoded)
	if err != nil {
		return nil, err
	}
	return parseKeypair(saved)
}

func encodeKeypair(priv *rsa.PrivateKey) (store.Keys, error) {
	// PKCS#8 for the private half: it is what every current tool reads, and
	// what an operator inspecting the database with openssl will expect.
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return store.Keys{}, fmt.Errorf("encoding actor private key: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return store.Keys{}, fmt.Errorf("encoding actor public key: %w", err)
	}
	return store.Keys{
		PrivatePEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})),
		PublicPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})),
	}, nil
}

func parseKeypair(k store.Keys) (*Keypair, error) {
	priv, err := ParsePrivateKey(k.PrivatePEM)
	if err != nil {
		return nil, err
	}
	return &Keypair{Private: priv, PublicPEM: k.PublicPEM}, nil
}

// ParsePrivateKey reads a PEM RSA private key, in either PKCS#8 or the older
// PKCS#1 form.
func ParsePrivateKey(data string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(data))
	if block == nil {
		return nil, errors.New("actor private key is not PEM")
	}

	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("actor private key is %T, not RSA", key)
		}
		return rsaKey, nil
	}
	// Keys written by an older build, or pasted in by hand from openssl
	// genrsa, are PKCS#1.
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("actor private key is not a usable RSA key: %w", err)
	}
	return key, nil
}

// ParsePublicKey reads a PEM RSA public key as it appears in a remote actor's
// publicKeyPem. Both encodings are in the wild: PKIX is the common one, and
// some implementations publish bare PKCS#1.
func ParsePublicKey(data string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(data))
	if block == nil {
		return nil, errors.New("public key is not PEM")
	}

	if key, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("public key is %T, not RSA", key)
		}
		return rsaKey, nil
	}
	key, err := x509.ParsePKCS1PublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("public key is not a usable RSA key: %w", err)
	}
	return key, nil
}
