package activitypub

import (
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-fed/httpsig"
)

// The headers this instance signs. A signature only protects what it covers,
// so these are also the headers it demands of anyone POSTing to the inbox:
//
//   - (request-target) binds the signature to this method and this path, so a
//     signed Follow cannot be replayed against another endpoint.
//   - host binds it to this server, so it cannot be replayed at another.
//   - date bounds how long a captured request stays usable.
//   - digest binds it to the body, which is the whole point for a POST: the
//     signature itself covers only headers.
var (
	postHeaders = []string{httpsig.RequestTarget, "host", "date", "digest"}
	getHeaders  = []string{httpsig.RequestTarget, "host", "date"}
)

// maxClockSkew is how far a request's Date may be from this server's clock
// before it is refused. Generous in both directions: a request signed an hour
// ago is almost certainly a replay, but servers whose clocks are a few minutes
// out are ordinary and should still federate.
const maxClockSkew = time.Hour

// maxDocumentBytes caps a fetched remote document and an inbox body alike.
// Activities are small; anything larger is a mistake or an attack.
const maxDocumentBytes = 1 << 20 // 1 MiB

// Signer signs outbound federation requests with the instance's actor key.
//
// Safe to share: it holds only the key and its id, and builds a fresh go-fed
// signer for each request. That is deliberate rather than wasteful — go-fed's
// signers are explicitly not safe to use from several goroutines, and delivery
// runs several at once, so one cannot be kept here and reused. Constructing it
// is cheap next to the RSA signature that follows.
type Signer struct {
	keys  *Keypair
	keyID string
}

// NewSigner prepares a signer for the instance's key.
func NewSigner(keys *Keypair, keyID string) *Signer {
	return &Signer{keys: keys, keyID: keyID}
}

// SignPOST signs a request carrying body, adding Date, Digest and Signature.
func (s *Signer) SignPOST(req *http.Request, body []byte) error {
	// Digest is derived from the body by the signer, so body must be exactly
	// what the request will send.
	return s.sign(req, postHeaders, body)
}

// SignGET signs a bodyless request. Mastodon in authorized-fetch mode serves
// an actor document only to a signed request, so reading a public key needs
// this instance's own.
func (s *Signer) SignGET(req *http.Request) error {
	return s.sign(req, getHeaders, nil)
}

func (s *Signer) sign(req *http.Request, headers []string, body []byte) error {
	if req.Header.Get("Date") == "" {
		req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	}
	// The signer reads Host out of the header map, which Go does not populate
	// for an outbound request: it carries the host on the URL and fills the
	// wire header in at send time. Setting it here is what gets it signed, and
	// net/http drops it from the header map when it writes the request, so the
	// two can never disagree.
	if req.Header.Get("Host") == "" {
		req.Header.Set("Host", req.URL.Host)
	}
	if req.Host == "" {
		req.Host = req.URL.Host
	}

	signer, _, err := httpsig.NewSigner(
		[]httpsig.Algorithm{httpsig.RSA_SHA256},
		httpsig.DigestSha256,
		headers,
		httpsig.Signature,
		0, // no expires parameter: the Date header bounds the request instead
	)
	if err != nil {
		return fmt.Errorf("preparing signature: %w", err)
	}
	if err := signer.SignRequest(s.keys.Private, s.keyID, req, body); err != nil {
		return fmt.Errorf("signing request: %w", err)
	}
	return nil
}

// VerifySignature checks the HTTP Signature on an inbound request against pub,
// having first checked that the signature covers everything it needs to and
// that the body is the one that was signed.
//
// Order matters. Verifying the signature proves only that the listed headers
// were not altered; it says nothing about the headers that were left out, and
// nothing at all about the body. A signature over (request-target) alone
// verifies perfectly and protects nothing.
func VerifySignature(r *http.Request, body []byte, pub *rsa.PublicKey) error {
	signed, err := signedHeaders(r)
	if err != nil {
		return err
	}
	for _, required := range postHeaders {
		if !signed[required] {
			return fmt.Errorf("the signature does not cover %q, so the request cannot be trusted", required)
		}
	}

	if err := checkDigest(r, body); err != nil {
		return err
	}
	if err := checkDate(r.Header.Get("Date")); err != nil {
		return err
	}

	verifier, err := httpsig.NewVerifier(r)
	if err != nil {
		return fmt.Errorf("reading signature: %w", err)
	}
	if err := verifier.Verify(pub, httpsig.RSA_SHA256); err != nil {
		return fmt.Errorf("signature does not verify: %w", err)
	}
	return nil
}

// KeyIDFrom reports which key a request claims to be signed with, without
// verifying anything.
func KeyIDFrom(r *http.Request) (string, error) {
	verifier, err := httpsig.NewVerifier(r)
	if err != nil {
		return "", fmt.Errorf("reading signature: %w", err)
	}
	keyID := verifier.KeyId()
	if keyID == "" {
		return "", errors.New("the signature names no keyId")
	}
	return keyID, nil
}

// signedHeaders reports which headers a signature covers.
//
// Parsed here rather than taken from the verifier because go-fed's Verifier
// exposes only the key id: it knows the header list, having used it to rebuild
// the signing string, but does not hand it back. Without it there is no way to
// tell a signature over everything from a signature over nothing much.
func signedHeaders(r *http.Request) (map[string]bool, error) {
	raw := r.Header.Get("Signature")
	if raw == "" {
		// Some implementations put the signature in Authorization instead.
		raw = strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Signature"))
	}
	if raw == "" {
		return nil, errors.New("the request carries no HTTP signature")
	}

	for _, part := range splitSignatureParams(raw) {
		key, value, ok := strings.Cut(part, "=")
		if !ok || strings.ToLower(strings.TrimSpace(key)) != "headers" {
			continue
		}
		out := map[string]bool{}
		for _, h := range strings.Fields(strings.Trim(strings.TrimSpace(value), `"`)) {
			out[strings.ToLower(h)] = true
		}
		return out, nil
	}
	// No headers parameter means the draft's default of date alone, which is
	// never enough for an inbox POST.
	return map[string]bool{"date": true}, nil
}

// splitSignatureParams splits a Signature header on commas that sit outside a
// quoted value. The base64 signature itself routinely contains commas once
// quoted, so strings.Split would cut it in half.
func splitSignatureParams(raw string) []string {
	var (
		parts   []string
		current strings.Builder
		inQuote bool
	)
	for _, r := range raw {
		switch {
		case r == '"':
			inQuote = !inQuote
			current.WriteRune(r)
		case r == ',' && !inQuote:
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	if current.Len() > 0 {
		parts = append(parts, current.String())
	}
	return parts
}

// checkDigest confirms the Digest header describes the body that arrived.
//
// go-fed verifies the signature over the Digest header's value but never
// compares it to the body, so without this a valid signature says only that
// somebody signed a digest — not that it is the digest of what was sent.
func checkDigest(r *http.Request, body []byte) error {
	raw := r.Header.Get("Digest")
	if raw == "" {
		return errors.New("the request carries no Digest header")
	}

	// A Digest header may list several algorithms, comma separated. One
	// SHA-256 entry that matches is enough; a mismatching one is fatal
	// whatever else is alongside it.
	found := false
	for _, entry := range strings.Split(raw, ",") {
		algo, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(algo), "SHA-256") {
			continue
		}
		sum := sha256.Sum256(body)
		want := base64.StdEncoding.EncodeToString(sum[:])
		// Cut on the first '=' only, so the base64 value keeps its own
		// padding: "SHA-256=cGF5bG9hZA==" splits into the algorithm and
		// "cGF5bG9hZA==", not "cGF5bG9hZA".
		if strings.TrimSpace(value) != want {
			return errors.New("the Digest header does not match the request body")
		}
		found = true
	}
	if !found {
		return fmt.Errorf("the Digest header carries no SHA-256 entry: %q", raw)
	}
	return nil
}

// checkDate bounds how old, or how far ahead, a signed request may be.
func checkDate(raw string) error {
	if raw == "" {
		return errors.New("the request carries no Date header")
	}
	t, err := http.ParseTime(raw)
	if err != nil {
		return fmt.Errorf("the Date header %q is not a valid HTTP date: %w", raw, err)
	}
	if skew := time.Since(t); skew > maxClockSkew || skew < -maxClockSkew {
		return fmt.Errorf("the Date header is %s away from this server's clock", skew.Round(time.Second))
	}
	return nil
}
