package activitypub

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testKey is generated once for the whole package: RSA-2048 generation is slow
// enough that doing it per test case dominates the run.
var testKey = func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
}()

// signedRequest builds a request signed the way this instance signs one, then
// re-reads it as a server would: through httptest, so Host and the request
// target are what a real handler sees rather than what the client set.
func signedRequest(t *testing.T, body []byte) (*http.Request, *rsa.PublicKey) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, "https://wonky.example/ap/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	signer := NewSigner(&Keypair{Private: testKey}, "https://remote.example/users/a#main-key")
	if err := signer.SignPOST(req, body); err != nil {
		t.Fatalf("signing: %v", err)
	}

	// The server side of the same request: net/http moves Host off the header
	// map onto the field, and the URL carries only the path.
	inbound := httptest.NewRequest(http.MethodPost, "/ap/inbox", bytes.NewReader(body))
	inbound.Host = "wonky.example"
	for _, h := range []string{"Date", "Digest", "Signature", "Content-Type"} {
		if v := req.Header.Get(h); v != "" {
			inbound.Header.Set(h, v)
		}
	}
	return inbound, &testKey.PublicKey
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/a"}`)
	req, pub := signedRequest(t, body)

	if err := VerifySignature(req, body, pub); err != nil {
		t.Fatalf("a signature this package made did not verify: %v", err)
	}
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	body := []byte(`{"type":"Follow","actor":"https://remote.example/users/a"}`)
	req, pub := signedRequest(t, body)

	// The signature still verifies — it covers the Digest header, which has
	// not changed — so only the body comparison catches this. It is the whole
	// reason checkDigest exists.
	tampered := []byte(`{"type":"Follow","actor":"https://attacker.example/users/b"}`)
	err := VerifySignature(req, tampered, pub)
	if err == nil {
		t.Fatal("a body that was not the one signed was accepted")
	}
	if !strings.Contains(err.Error(), "Digest") {
		t.Errorf("error was %v, want one naming the Digest header", err)
	}
}

func TestVerifyRejectsWrongKey(t *testing.T) {
	body := []byte(`{"type":"Follow"}`)
	req, _ := signedRequest(t, body)

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating a second key: %v", err)
	}
	if err := VerifySignature(req, body, &other.PublicKey); err == nil {
		t.Fatal("a signature verified against the wrong key")
	}
}

func TestVerifyRejectsNarrowSignature(t *testing.T) {
	body := []byte(`{"type":"Follow"}`)
	req, pub := signedRequest(t, body)

	// A signature that covers the date alone verifies perfectly and protects
	// nothing: the body, the path and the target host are all unsigned.
	req.Header.Set("Signature", `keyId="https://remote.example/users/a#main-key",headers="date",signature="AAAA"`)

	err := VerifySignature(req, body, pub)
	if err == nil {
		t.Fatal("a signature covering only the date was accepted")
	}
	if !strings.Contains(err.Error(), "does not cover") {
		t.Errorf("error was %v, want one about uncovered headers", err)
	}
}

func TestVerifyRejectsStaleDate(t *testing.T) {
	body := []byte(`{"type":"Follow"}`)
	req, pub := signedRequest(t, body)

	// Resigning with an old date, so the signature itself is valid and only
	// the clock check can reject it.
	old := time.Now().Add(-25 * time.Hour).UTC().Format(http.TimeFormat)
	fresh, err := http.NewRequest(http.MethodPost, "https://wonky.example/ap/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	fresh.Header.Set("Date", old)
	signer := NewSigner(&Keypair{Private: testKey}, "https://remote.example/users/a#main-key")
	if err := signer.SignPOST(fresh, body); err != nil {
		t.Fatalf("signing: %v", err)
	}
	for _, h := range []string{"Date", "Digest", "Signature"} {
		req.Header.Set(h, fresh.Header.Get(h))
	}

	verr := VerifySignature(req, body, pub)
	if verr == nil {
		t.Fatal("a request signed a day ago was accepted")
	}
	if !strings.Contains(verr.Error(), "clock") {
		t.Errorf("error was %v, want one about the clock", verr)
	}
}

func TestVerifyRejectsUnsignedRequest(t *testing.T) {
	body := []byte(`{"type":"Follow"}`)
	req := httptest.NewRequest(http.MethodPost, "/ap/inbox", bytes.NewReader(body))
	req.Host = "wonky.example"

	if err := VerifySignature(req, body, &testKey.PublicKey); err == nil {
		t.Fatal("a request carrying no signature was accepted")
	}
}

func TestSignedHeadersSplitsAroundQuotedCommas(t *testing.T) {
	// A base64 signature routinely contains commas, so splitting the header on
	// every comma would cut the value in half and lose the headers parameter
	// that follows it.
	req := httptest.NewRequest(http.MethodPost, "/ap/inbox", nil)
	req.Header.Set("Signature",
		`keyId="https://remote.example/k#main-key",signature="ab,cd,ef==",headers="(request-target) host date digest"`)

	signed, err := signedHeaders(req)
	if err != nil {
		t.Fatalf("signedHeaders: %v", err)
	}
	for _, want := range []string{"(request-target)", "host", "date", "digest"} {
		if !signed[want] {
			t.Errorf("%q was not read out of the headers parameter", want)
		}
	}
}

func TestCheckDigestAcceptsPaddedBase64(t *testing.T) {
	// "payload" hashes to a digest ending in padding; cutting on every '=' as
	// well as the first would strip it and never match.
	body := []byte("payload")
	req := httptest.NewRequest(http.MethodPost, "/ap/inbox", bytes.NewReader(body))

	signer := NewSigner(&Keypair{Private: testKey}, "k")
	outbound, err := http.NewRequest(http.MethodPost, "https://wonky.example/ap/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	if err := signer.SignPOST(outbound, body); err != nil {
		t.Fatalf("signing: %v", err)
	}
	req.Header.Set("Digest", outbound.Header.Get("Digest"))

	if !strings.HasSuffix(req.Header.Get("Digest"), "=") {
		t.Skipf("digest %q carries no padding, so this case proves nothing", req.Header.Get("Digest"))
	}
	if err := checkDigest(req, body); err != nil {
		t.Fatalf("a correct padded digest was rejected: %v", err)
	}
}

func TestSameURL(t *testing.T) {
	same := [][2]string{
		{"https://example.com/users/a", "https://Example.com/users/a"},
		{"https://example.com/users/a", "https://example.com/users/a/"},
		{"https://example.com/users/a#main-key", "https://example.com/users/a"},
		{"HTTPS://example.com/users/a", "https://example.com/users/a"},
	}
	for _, c := range same {
		if !sameURL(c[0], c[1]) {
			t.Errorf("sameURL(%q, %q) = false, want true", c[0], c[1])
		}
	}

	differ := [][2]string{
		{"https://example.com/users/a", "https://example.com/users/b"},
		{"https://example.com/users/a", "http://example.com/users/a"},
		{"https://example.com/users/a", "https://example.org/users/a"},
		// Case matters in a path: two accounts may differ only by it.
		{"https://example.com/users/a", "https://example.com/users/A"},
	}
	for _, c := range differ {
		if sameURL(c[0], c[1]) {
			t.Errorf("sameURL(%q, %q) = true, want false", c[0], c[1])
		}
	}
}

func TestActorIDOfAcceptsEveryShapeInTheWild(t *testing.T) {
	cases := map[string]string{
		`"https://example.com/users/a"`:                        "https://example.com/users/a",
		`{"id":"https://example.com/users/a","type":"Person"}`: "https://example.com/users/a",
		`["https://example.com/users/a"]`:                      "https://example.com/users/a",
		`[{"id":"https://example.com/users/a"}]`:               "https://example.com/users/a",
		`{}`:                                                   "",
		`null`:                                                 "",
	}
	for in, want := range cases {
		if got := actorIDOf([]byte(in)); got != want {
			t.Errorf("actorIDOf(%s) = %q, want %q", in, got, want)
		}
	}
}

// TestSignatureMatchesTheDraftByHand rebuilds the signing string from the
// draft-cavage rules and verifies it with crypto/rsa directly.
//
// Every other test here signs and verifies with the same library, which would
// pass just as happily if that library agreed with itself about a format
// nobody else speaks. This one is the interoperability check: a Mastodon or
// GoToSocial server will construct exactly this string, so if it verifies
// here it verifies there.
func TestSignatureMatchesTheDraftByHand(t *testing.T) {
	body := []byte(`{"type":"Create"}`)

	req, err := http.NewRequest(http.MethodPost, "https://remote.example/users/friend/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	signer := NewSigner(&Keypair{Private: testKey}, "https://wonky.test/ap/actor#main-key")
	if err := signer.SignPOST(req, body); err != nil {
		t.Fatalf("signing: %v", err)
	}

	params := map[string]string{}
	for _, part := range splitSignatureParams(req.Header.Get("Signature")) {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		params[strings.ToLower(key)] = strings.Trim(value, `"`)
	}

	if got, want := params["keyid"], "https://wonky.test/ap/actor#main-key"; got != want {
		t.Errorf("keyId is %q, want %q", got, want)
	}
	if got, want := params["headers"], "(request-target) host date digest"; got != want {
		t.Errorf("signed headers are %q, want %q", got, want)
	}

	// The signing string: one line per signed header, lower-cased name, a
	// colon and a space, then the value. (request-target) is the method in
	// lower case and the path.
	lines := []string{
		"(request-target): post /users/friend/inbox",
		"host: remote.example",
		"date: " + req.Header.Get("Date"),
		"digest: " + req.Header.Get("Digest"),
	}
	hashed := sha256.Sum256([]byte(strings.Join(lines, "\n")))

	sig, err := base64.StdEncoding.DecodeString(params["signature"])
	if err != nil {
		t.Fatalf("the signature is not base64: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&testKey.PublicKey, crypto.SHA256, hashed[:], sig); err != nil {
		t.Fatalf("the signature does not verify against the draft's signing string: %v", err)
	}

	// The Digest the signature covers has to be the SHA-256 of the body, or
	// the far server's own digest check rejects a perfectly signed request.
	sum := sha256.Sum256(body)
	if got, want := req.Header.Get("Digest"), "SHA-256="+base64.StdEncoding.EncodeToString(sum[:]); got != want {
		t.Errorf("Digest is %q, want %q", got, want)
	}
}
