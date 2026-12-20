package activitypub

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// instance is a Wonky instance under test, with its federation routes mounted.
type instance struct {
	svc   *Service
	store *store.Store
	srv   *httptest.Server
	cfg   *config.Config
}

func newInstance(t *testing.T) *instance {
	t.Helper()

	cfg := &config.Config{
		BaseURL:    "https://wonky.test",
		SiteTitle:  "Test Wonky",
		APUsername: "bookmarks",
		// The fake remote server below is on loopback, which the outbound
		// guard refuses by default. Federation shares enrichment's setting,
		// so this is also the switch a developer flips to test locally.
		EnrichAllowPrivate: true,
		EnrichTimeout:      5 * time.Second,
		Version:            "test",
	}

	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := New(t.Context(), cfg, st, log)
	if err != nil {
		t.Fatalf("setting up federation: %v", err)
	}
	// Delivery workers run, so an Accept actually reaches the fake server.
	svc.Start(t.Context(), 2)
	t.Cleanup(svc.Stop)

	mux := http.NewServeMux()
	svc.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &instance{svc: svc, store: st, srv: srv, cfg: cfg}
}

// remote is a stand-in for another fediverse server: it publishes one actor
// with a real key and records whatever is delivered to its inbox.
type remote struct {
	srv  *httptest.Server
	key  *rsa.PrivateKey
	id   string
	keyI string

	mu       sync.Mutex
	received []map[string]any
}

func newRemote(t *testing.T) *remote {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating remote key: %v", err)
	}
	r := &remote{key: key}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/friend", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", TypeActivity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@context":          contextURL,
			"id":                r.id,
			"type":              "Person",
			"preferredUsername": "friend",
			"inbox":             r.srv.URL + "/users/friend/inbox",
			"endpoints":         map[string]any{"sharedInbox": r.srv.URL + "/inbox"},
			"publicKey": map[string]any{
				"id":           r.keyI,
				"owner":        r.id,
				"publicKeyPem": publicPEM(t, &key.PublicKey),
			},
		})
	})
	record := func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		var doc map[string]any
		_ = json.Unmarshal(body, &doc)
		r.mu.Lock()
		r.received = append(r.received, doc)
		r.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}
	mux.HandleFunc("POST /inbox", record)
	mux.HandleFunc("POST /users/friend/inbox", record)

	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	r.id = r.srv.URL + "/users/friend"
	r.keyI = r.id + "#main-key"
	return r
}

// delivered waits for an activity of the given type to arrive, which is what
// lets a test assert on work the service does in the background.
func (r *remote) delivered(t *testing.T, activityType string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, doc := range r.received {
			if doc["type"] == activityType {
				r.mu.Unlock()
				return doc
			}
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s was delivered within the deadline", activityType)
	return nil
}

// post sends a signed activity to the instance's inbox, as another server
// would.
func (r *remote) post(t *testing.T, target *instance, activity map[string]any) *http.Response {
	t.Helper()

	body, err := json.Marshal(activity)
	if err != nil {
		t.Fatalf("encoding activity: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, target.srv.URL+"/ap/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Content-Type", TypeActivity)
	if err := NewSigner(&Keypair{Private: r.key}, r.keyI).SignPOST(req, body); err != nil {
		t.Fatalf("signing activity: %v", err)
	}
	// SignPOST sets Host for signing; it has to match the server the request
	// is actually sent to, which httptest decides at runtime.
	host, err := url.Parse(target.srv.URL)
	if err != nil {
		t.Fatalf("parsing target URL: %v", err)
	}
	req.Host = host.Host

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("posting to the inbox: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (r *remote) follow(target *instance) map[string]any {
	return map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id":       r.id + "/follows/1",
		"type":     "Follow",
		"actor":    r.id,
		"object":   target.cfg.APActorID(),
	}
}

func publicPEM(t *testing.T, pub *rsa.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("encoding public key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func TestFollowIsAcceptedAndRecorded(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	resp := friend.post(t, inst, friend.follow(inst))
	if resp.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("Follow returned %s: %s", resp.Status, body)
	}

	followers, err := inst.store.Followers(t.Context(), 10, 0)
	if err != nil {
		t.Fatalf("listing followers: %v", err)
	}
	if len(followers) != 1 {
		t.Fatalf("got %d followers, want 1", len(followers))
	}
	if followers[0].ActorID != friend.id {
		t.Errorf("follower is %q, want %q", followers[0].ActorID, friend.id)
	}
	// The shared inbox is what delivery should prefer: one POST then serves
	// every follower on that server.
	if got, want := followers[0].DeliveryInbox(), friend.srv.URL+"/inbox"; got != want {
		t.Errorf("delivery inbox is %q, want the shared inbox %q", got, want)
	}

	accept := friend.delivered(t, "Accept")
	if accept["actor"] != inst.cfg.APActorID() {
		t.Errorf("the Accept came from %v, want %v", accept["actor"], inst.cfg.APActorID())
	}
	// The Follow is echoed back whole, so the far server can match the Accept
	// against the request it sent.
	object, ok := accept["object"].(map[string]any)
	if !ok {
		t.Fatalf("the Accept's object is %T, want the original Follow", accept["object"])
	}
	if object["id"] != friend.id+"/follows/1" {
		t.Errorf("the Accept echoes %v, want the Follow's own id", object["id"])
	}
}

func TestFollowIsRejectedWithoutASignature(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	body, err := json.Marshal(friend.follow(inst))
	if err != nil {
		t.Fatalf("encoding activity: %v", err)
	}
	resp, err := http.Post(inst.srv.URL+"/ap/inbox", TypeActivity, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("posting: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an unsigned Follow returned %s, want 401", resp.Status)
	}
	assertNoFollowers(t, inst)
}

// TestFollowIsRejectedWhenSignerIsNotTheActor is the impersonation case: the
// signature is perfectly valid, made with a key the signer really owns, but
// the activity claims to come from somebody else.
func TestFollowIsRejectedWhenSignerIsNotTheActor(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	activity := friend.follow(inst)
	activity["actor"] = "https://victim.example/users/someone"

	resp := friend.post(t, inst, activity)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a Follow signed by somebody other than its actor returned %s, want 401", resp.Status)
	}
	assertNoFollowers(t, inst)
}

func TestFollowOfAnotherActorIsRejected(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	activity := friend.follow(inst)
	activity["object"] = "https://wonky.test/ap/somebody-else"

	resp := friend.post(t, inst, activity)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a Follow of an actor this server does not host returned %s, want 404", resp.Status)
	}
	assertNoFollowers(t, inst)
}

func TestUndoFollowRemovesTheFollower(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	if resp := friend.post(t, inst, friend.follow(inst)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Follow returned %s", resp.Status)
	}

	undo := map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id":       friend.id + "/follows/1/undo",
		"type":     "Undo",
		"actor":    friend.id,
		"object":   friend.follow(inst),
	}
	if resp := friend.post(t, inst, undo); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Undo returned %s", resp.Status)
	}
	assertNoFollowers(t, inst)
}

// TestUndoOfAnotherActorsFollowIsRejected covers the second impersonation
// path: a verified actor trying to unfollow on somebody else's behalf.
func TestUndoOfAnotherActorsFollowIsRejected(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	if resp := friend.post(t, inst, friend.follow(inst)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Follow returned %s", resp.Status)
	}

	nested := friend.follow(inst)
	nested["actor"] = "https://victim.example/users/someone"
	undo := map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id":       friend.id + "/follows/1/undo",
		"type":     "Undo",
		"actor":    friend.id,
		"object":   nested,
	}

	if resp := friend.post(t, inst, undo); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an Undo of another actor's follow returned %s, want 403", resp.Status)
	}
	followers, err := inst.store.Followers(t.Context(), 10, 0)
	if err != nil {
		t.Fatalf("listing followers: %v", err)
	}
	if len(followers) != 1 {
		t.Fatalf("the follower was removed by somebody else's Undo")
	}
}

func TestSelfDeleteRemovesTheFollower(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	if resp := friend.post(t, inst, friend.follow(inst)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Follow returned %s", resp.Status)
	}

	// A server deleting an account usually cannot prove it: the key is already
	// gone. Closing the fake server reproduces that, so this exercises the
	// unverifiable path rather than the happy one.
	friend.srv.Close()

	deletion := map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams",
		"id":       friend.id + "#delete",
		"type":     "Delete",
		"actor":    friend.id,
		"object":   friend.id,
	}
	if resp := friend.post(t, inst, deletion); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("a self-delete returned %s, want 202", resp.Status)
	}
	assertNoFollowers(t, inst)
}

func TestIgnoredActivitiesAreAccepted(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	// A Like, a Create and an Announce all reach a followed actor's inbox as a
	// matter of course. Answering 4xx would make the far server retry
	// something this instance is never going to do anything with.
	for _, kind := range []string{"Like", "Create", "Announce", "Accept"} {
		activity := map[string]any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       friend.id + "/activities/" + kind,
			"type":     kind,
			"actor":    friend.id,
			"object":   inst.cfg.APActorID(),
		}
		if resp := friend.post(t, inst, activity); resp.StatusCode != http.StatusAccepted {
			t.Errorf("%s returned %s, want 202", kind, resp.Status)
		}
	}
}

// TestBroadcastReachesFollowers is the point of the whole phase: a saved
// bookmark arriving in a follower's inbox.
func TestBroadcastReachesFollowers(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	if resp := friend.post(t, inst, friend.follow(inst)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Follow returned %s", resp.Status)
	}

	bookmark := saveBookmark(t, inst, store.Bookmark{
		ID:        "aaaaaaaaaaaa",
		URL:       "https://example.com/article",
		Notes:     "worth reading",
		Tags:      []string{"go", "sqlite"},
		Metadata:  json.RawMessage(`{"title":"An Article","description":"About things."}`),
		CreatedAt: time.Now().UTC(),
	})
	inst.svc.AnnounceCreate(t.Context(), bookmark)

	create := friend.delivered(t, "Create")
	note, ok := create["object"].(map[string]any)
	if !ok {
		t.Fatalf("the Create's object is %T, want a Note", create["object"])
	}
	if note["type"] != "Note" {
		t.Errorf("object type is %v, want Note", note["type"])
	}
	content, _ := note["content"].(string)
	for _, want := range []string{"An Article", "About things.", "worth reading"} {
		if !strings.Contains(content, want) {
			t.Errorf("the post does not mention %q; it reads %q", want, content)
		}
	}
	if !strings.Contains(content, `href="https://example.com/article"`) {
		t.Errorf("the post does not link to the bookmark; it reads %q", content)
	}
	// Hashtags are marked up the way Mastodon writes its own — the name split
	// across a span — so the readable assertion is on the Note's tag array,
	// which is what a remote server actually indexes.
	if !strings.Contains(content, `rel="tag">#<span>go</span>`) {
		t.Errorf("the post carries no #go hashtag; it reads %q", content)
	}

	tags, ok := note["tag"].([]any)
	if !ok {
		t.Fatalf("the Note's tag field is %T, want an array", note["tag"])
	}
	named := map[string]string{}
	for _, raw := range tags {
		tag, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("a tag is %T, want an object", raw)
		}
		if tag["type"] != "Hashtag" {
			t.Errorf("tag %v has type %v, want Hashtag", tag["name"], tag["type"])
		}
		name, _ := tag["name"].(string)
		href, _ := tag["href"].(string)
		named[name] = href
	}
	for _, want := range []string{"#go", "#sqlite"} {
		if named[want] == "" {
			t.Errorf("the Note carries no %s hashtag, only %v", want, named)
		}
	}
	if got, want := named["#go"], "https://wonky.test/?tag=go"; got != want {
		t.Errorf("#go links to %q, want this instance's own filtered view %q", got, want)
	}
}

func TestDeliveryUsesOnePostPerSharedInbox(t *testing.T) {
	inst := newInstance(t)
	friend := newRemote(t)

	// Two actors on one server. Both follow, and both advertise the same
	// shared inbox, so a broadcast should cost one POST rather than two.
	if resp := friend.post(t, inst, friend.follow(inst)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("Follow returned %s", resp.Status)
	}
	if err := inst.store.AddFollower(t.Context(), store.Follower{
		ActorID:     friend.srv.URL + "/users/other",
		Inbox:       friend.srv.URL + "/users/other/inbox",
		SharedInbox: friend.srv.URL + "/inbox",
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("adding a second follower: %v", err)
	}

	targets, err := inst.store.DeliveryTargets(t.Context())
	if err != nil {
		t.Fatalf("listing delivery targets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("got %d delivery targets for two followers on one server, want 1: %v", len(targets), targets)
	}
}

func assertNoFollowers(t *testing.T, inst *instance) {
	t.Helper()
	followers, err := inst.store.Followers(t.Context(), 10, 0)
	if err != nil {
		t.Fatalf("listing followers: %v", err)
	}
	if len(followers) != 0 {
		t.Fatalf("got %d followers, want none: %v", len(followers), followers)
	}
}

func saveBookmark(t *testing.T, inst *instance, b store.Bookmark) store.Bookmark {
	t.Helper()
	saved, _, err := inst.store.Upsert(t.Context(), b, func(existing json.RawMessage) (json.RawMessage, error) {
		return existing, nil
	})
	if err != nil {
		t.Fatalf("saving bookmark: %v", err)
	}
	return saved
}
