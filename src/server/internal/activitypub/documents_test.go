package activitypub

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// getDoc fetches a federation endpoint and decodes it.
func getDoc(t *testing.T, inst *instance, path string) map[string]any {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, inst.srv.URL+path, nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Accept", TypeActivity)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("fetching %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s returned %s: %s", path, resp.Status, body)
	}

	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	return doc
}

func TestActorDocument(t *testing.T) {
	inst := newInstance(t)
	doc := getDoc(t, inst, "/ap/actor")

	want := map[string]string{
		"id":                "https://wonky.test/ap/actor",
		"type":              "Service",
		"preferredUsername": "bookmarks",
		"inbox":             "https://wonky.test/ap/inbox",
		"outbox":            "https://wonky.test/ap/outbox",
		"followers":         "https://wonky.test/ap/followers",
		"url":               "https://wonky.test/",
	}
	for field, value := range want {
		if doc[field] != value {
			t.Errorf("actor %s is %v, want %q", field, doc[field], value)
		}
	}

	// The key is the whole point of the document: without it no server can
	// check a signature this instance makes.
	key, ok := doc["publicKey"].(map[string]any)
	if !ok {
		t.Fatalf("actor publicKey is %T, want an object", doc["publicKey"])
	}
	if key["id"] != "https://wonky.test/ap/actor#main-key" {
		t.Errorf("key id is %v, want the actor's #main-key", key["id"])
	}
	if key["owner"] != "https://wonky.test/ap/actor" {
		t.Errorf("key owner is %v, want the actor", key["owner"])
	}
	pem, _ := key["publicKeyPem"].(string)
	if !strings.HasPrefix(pem, "-----BEGIN PUBLIC KEY-----") {
		t.Errorf("publicKeyPem is not a PEM public key: %q", pem)
	}
	if _, err := ParsePublicKey(pem); err != nil {
		t.Errorf("the published key does not parse: %v", err)
	}

	// Stated explicitly so a remote server does not leave a follow pending,
	// waiting for an approval that is automatic.
	if doc["manuallyApprovesFollowers"] != false {
		t.Errorf("manuallyApprovesFollowers is %v, want false", doc["manuallyApprovesFollowers"])
	}
}

func TestActorKeypairSurvivesARestart(t *testing.T) {
	inst := newInstance(t)
	first := inst.svc.PublicKeyPEM()

	// A second service over the same database is what a restart looks like.
	// Regenerating here would invalidate every signature made before it, for
	// as long as remote servers cached the old key.
	again, err := New(t.Context(), inst.cfg, inst.store, inst.svc.log)
	if err != nil {
		t.Fatalf("reopening federation: %v", err)
	}
	if again.PublicKeyPEM() != first {
		t.Error("the actor keypair was regenerated on restart")
	}
}

func TestWebFingerResolvesTheHandle(t *testing.T) {
	inst := newInstance(t)

	resp, err := http.Get(inst.srv.URL + "/.well-known/webfinger?resource=acct:bookmarks@wonky.test")
	if err != nil {
		t.Fatalf("fetching webfinger: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webfinger returned %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/jrd+json") {
		t.Errorf("content type is %q, want application/jrd+json", ct)
	}

	var doc struct {
		Subject string `json:"subject"`
		Links   []struct {
			Rel  string `json:"rel"`
			Type string `json:"type"`
			Href string `json:"href"`
		} `json:"links"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("decoding webfinger: %v", err)
	}
	if doc.Subject != "acct:bookmarks@wonky.test" {
		t.Errorf("subject is %q, want acct:bookmarks@wonky.test", doc.Subject)
	}

	// The self link is the one that matters: it is how a remote server gets
	// from the handle somebody typed to the actor document.
	var self string
	for _, link := range doc.Links {
		if link.Rel == "self" && link.Type == TypeActivity {
			self = link.Href
		}
	}
	if self != "https://wonky.test/ap/actor" {
		t.Errorf("the self link is %q, want the actor URL", self)
	}
}

func TestWebFingerMatching(t *testing.T) {
	inst := newInstance(t)

	ours := []string{
		"acct:bookmarks@wonky.test",
		"acct:Bookmarks@Wonky.Test",
		"acct:bookmarks@WONKY.TEST",
		"bookmarks@wonky.test",
		"@bookmarks@wonky.test",
		"https://wonky.test/ap/actor",
		"https://wonky.test",
	}
	for _, resource := range ours {
		if !inst.svc.resourceIsUs(resource) {
			t.Errorf("resourceIsUs(%q) = false, want true", resource)
		}
	}

	theirs := []string{
		"acct:somebody@wonky.test",
		"acct:bookmarks@elsewhere.test",
		"acct:bookmarks",
		"https://elsewhere.test/ap/actor",
		"",
	}
	for _, resource := range theirs {
		if inst.svc.resourceIsUs(resource) {
			t.Errorf("resourceIsUs(%q) = true, want false", resource)
		}
	}
}

func TestWebFingerRejectsAnotherAccount(t *testing.T) {
	inst := newInstance(t)

	resp, err := http.Get(inst.srv.URL + "/.well-known/webfinger?resource=acct:somebody@wonky.test")
	if err != nil {
		t.Fatalf("fetching webfinger: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("webfinger for an unknown account returned %s, want 404", resp.Status)
	}
}

func TestOutboxPagesThroughBookmarks(t *testing.T) {
	inst := newInstance(t)

	for i := 0; i < 3; i++ {
		saveBookmark(t, inst, store.Bookmark{
			ID:        store.IDForURL("https://example.com/" + string(rune('a'+i))),
			URL:       "https://example.com/" + string(rune('a'+i)),
			Metadata:  json.RawMessage(`{"title":"Page"}`),
			CreatedAt: time.Now().UTC().Add(time.Duration(i) * time.Minute),
		})
	}

	// Without ?page the outbox is a summary: a count and where to start.
	summary := getDoc(t, inst, "/ap/outbox")
	if summary["type"] != "OrderedCollection" {
		t.Errorf("outbox type is %v, want OrderedCollection", summary["type"])
	}
	if summary["totalItems"] != float64(3) {
		t.Errorf("outbox totalItems is %v, want 3", summary["totalItems"])
	}
	if summary["first"] != "https://wonky.test/ap/outbox?page=1" {
		t.Errorf("outbox first is %v, want page 1", summary["first"])
	}
	if _, present := summary["orderedItems"]; present {
		t.Error("the outbox summary carries items; they belong on its pages")
	}

	page := getDoc(t, inst, "/ap/outbox?page=1")
	if page["type"] != "OrderedCollectionPage" {
		t.Errorf("page type is %v, want OrderedCollectionPage", page["type"])
	}
	items, ok := page["orderedItems"].([]any)
	if !ok {
		t.Fatalf("orderedItems is %T, want an array", page["orderedItems"])
	}
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}

	// Each item is a Create wrapping a Note, which is what a server catching
	// up expects to replay.
	first, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("an outbox item is %T, want an object", items[0])
	}
	if first["type"] != "Create" {
		t.Errorf("outbox item type is %v, want Create", first["type"])
	}
	if note, ok := first["object"].(map[string]any); !ok || note["type"] != "Note" {
		t.Errorf("the Create's object is not a Note: %v", first["object"])
	}
}

func TestOutboxRejectsNonsensePages(t *testing.T) {
	inst := newInstance(t)

	for _, page := range []string{"0", "-1", "abc", "99999999"} {
		resp, err := http.Get(inst.srv.URL + "/ap/outbox?page=" + page)
		if err != nil {
			t.Fatalf("fetching outbox: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("?page=%s returned %s, want 400", page, resp.Status)
		}
	}
}

func TestFollowersCollectionCountsWithoutNamingNames(t *testing.T) {
	inst := newInstance(t)

	if err := inst.store.AddFollower(t.Context(), store.Follower{
		ActorID:   "https://remote.test/users/a",
		Inbox:     "https://remote.test/users/a/inbox",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("adding a follower: %v", err)
	}

	summary := getDoc(t, inst, "/ap/followers")
	if summary["totalItems"] != float64(1) {
		t.Errorf("followers totalItems is %v, want 1", summary["totalItems"])
	}

	page := getDoc(t, inst, "/ap/followers?page=1")
	items, ok := page["orderedItems"].([]any)
	if !ok {
		t.Fatalf("orderedItems is %T, want an array", page["orderedItems"])
	}
	if len(items) != 0 {
		t.Errorf("the followers page names %d followers; their identities are not this instance's to publish", len(items))
	}
}

func TestNoteIsServedAtTheIDItsActivitiesUse(t *testing.T) {
	inst := newInstance(t)

	b := saveBookmark(t, inst, store.Bookmark{
		ID:        "bbbbbbbbbbbb",
		URL:       "https://example.com/page",
		Metadata:  json.RawMessage(`{"title":"A Page"}`),
		CreatedAt: time.Now().UTC(),
	})

	create := inst.svc.CreateActivity(b)
	note, ok := create.Object.(Note)
	if !ok {
		t.Fatalf("the Create's object is %T, want a Note", create.Object)
	}

	// The id in the activity has to be fetchable, or a server checking the
	// object it was sent finds nothing there.
	path := strings.TrimPrefix(note.ID, inst.cfg.BaseURL)
	doc := getDoc(t, inst, path)
	if doc["id"] != note.ID {
		t.Errorf("the Note at %s claims id %v, want %q", path, doc["id"], note.ID)
	}
	if doc["type"] != "Note" {
		t.Errorf("type is %v, want Note", doc["type"])
	}
	// Served on its own, it needs its own context; nested in an activity it
	// inherits one.
	if doc["@context"] == nil {
		t.Error("a Note served on its own carries no @context")
	}
	if create.ID != note.ID+"/create" {
		t.Errorf("the Create id is %q, want it derived from the Note id", create.ID)
	}
}

func TestNoteIDIsStableAcrossActivities(t *testing.T) {
	inst := newInstance(t)

	b := store.Bookmark{ID: "cccccccccccc", URL: "https://example.com/x", CreatedAt: time.Now().UTC()}
	note := inst.svc.Note(b, false)
	update := inst.svc.UpdateActivity(b, time.Now())
	deletion := inst.svc.DeleteActivity(b.ID, time.Now())

	if updated, ok := update.Object.(Note); !ok || updated.ID != note.ID {
		t.Error("an Update names a different object than the Create did")
	}
	tombstone, ok := deletion.Object.(map[string]any)
	if !ok {
		t.Fatalf("the Delete's object is %T, want a Tombstone", deletion.Object)
	}
	if tombstone["id"] != note.ID {
		t.Errorf("the Tombstone names %v, want the Note's own id %q", tombstone["id"], note.ID)
	}
	if tombstone["type"] != "Tombstone" {
		t.Errorf("the Delete's object type is %v, want Tombstone", tombstone["type"])
	}
}

// TestNoteEscapesEverythingItDidNotWrite covers the one injection path here: a
// page title, a description and a person's notes all end up inside HTML that
// other servers render.
func TestNoteEscapesEverythingItDidNotWrite(t *testing.T) {
	inst := newInstance(t)

	note := inst.svc.Note(store.Bookmark{
		ID:        "dddddddddddd",
		URL:       "https://example.com/?a=1&b=2",
		Notes:     `my "notes" & <thoughts>`,
		CreatedAt: time.Now().UTC(),
		Metadata: json.RawMessage(`{
			"title": "<script>alert(1)</script>",
			"description": "closing \" quote"
		}`),
	}, true)

	if strings.Contains(note.Content, "<script>") {
		t.Errorf("a page title reached the post unescaped: %q", note.Content)
	}
	if !strings.Contains(note.Content, "&lt;script&gt;") {
		t.Errorf("the title was not escaped: %q", note.Content)
	}
	if !strings.Contains(note.Content, "&amp;lt;thoughts&amp;gt;") &&
		!strings.Contains(note.Content, "&lt;thoughts&gt;") {
		t.Errorf("the notes were not escaped: %q", note.Content)
	}
	// An unescaped ampersand in the href would break the attribute and the URL
	// with it.
	if !strings.Contains(note.Content, "https://example.com/?a=1&amp;b=2") {
		t.Errorf("the link was not escaped: %q", note.Content)
	}
}

func TestNoteFallsBackToTheURLWithoutATitle(t *testing.T) {
	inst := newInstance(t)

	note := inst.svc.Note(store.Bookmark{
		ID:        "eeeeeeeeeeee",
		URL:       "https://example.com/untitled",
		CreatedAt: time.Now().UTC(),
	}, false)

	if !strings.Contains(note.Content, "https://example.com/untitled") {
		t.Errorf("an untitled bookmark has nothing to click: %q", note.Content)
	}
	if note.Attachment != nil {
		t.Errorf("a bookmark with no screenshot carries an attachment: %v", note.Attachment)
	}
}

func TestNoteAttachesTheScreenshot(t *testing.T) {
	inst := newInstance(t)

	note := inst.svc.Note(store.Bookmark{
		ID:        "ffffffffffff",
		URL:       "https://example.com/shot",
		Metadata:  json.RawMessage(`{"title":"Shot","screenshot_path":"/media/ffffffffffff.webp"}`),
		CreatedAt: time.Now().UTC(),
	}, false)

	if len(note.Attachment) != 1 {
		t.Fatalf("got %d attachments, want 1", len(note.Attachment))
	}
	if got, want := note.Attachment[0].URL, "https://wonky.test/media/ffffffffffff.webp"; got != want {
		t.Errorf("attachment URL is %q, want the absolute %q", got, want)
	}
	if note.Attachment[0].Type != "Image" {
		t.Errorf("attachment type is %q, want Image", note.Attachment[0].Type)
	}
}

func TestNoteIsAddressedPublicly(t *testing.T) {
	inst := newInstance(t)

	note := inst.svc.Note(store.Bookmark{
		ID: "111111111111", URL: "https://example.com/a", CreatedAt: time.Now().UTC(),
	}, false)

	if len(note.To) != 1 || note.To[0] != Public {
		t.Errorf("note is addressed to %v, want the public collection", note.To)
	}
	// Followers are carbon-copied so the post reaches their timelines rather
	// than only a visit to this actor's profile.
	if len(note.CC) != 1 || note.CC[0] != "https://wonky.test/ap/followers" {
		t.Errorf("note cc is %v, want the followers collection", note.CC)
	}
}

func TestInboxRefusesGET(t *testing.T) {
	inst := newInstance(t)

	resp, err := http.Get(inst.srv.URL + "/ap/inbox")
	if err != nil {
		t.Fatalf("fetching the inbox: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /ap/inbox returned %s, want 405", resp.Status)
	}
}

// TestUnknownFederationPathsAnswerJSON: without the catch-all these reach the
// SPA fallback and answer 200 with an HTML page, which a remote server then
// tries to parse as an activity.
func TestUnknownFederationPathsAnswerJSON(t *testing.T) {
	inst := newInstance(t)

	for _, path := range []string{
		"/ap/nonsense",
		"/ap/bookmarks/not-an-id",
		// An activity id: derived from a Note's URL, and deliberately not
		// served. A 404 is the right answer, in the right content type.
		"/ap/bookmarks/aaaaaaaaaaaa/create",
	} {
		resp, err := http.Get(inst.srv.URL + path)
		if err != nil {
			t.Fatalf("fetching %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s returned %s, want 404", path, resp.Status)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "json") {
			t.Errorf("GET %s answered %s, want JSON: %s", path, ct, body)
		}
	}
}

// TestNoteRendersMarkdownInTheBody covers a note's trip into a timeline.
// Mastodon and the rest render HTML and keep a subset of it, so a note
// federates as rendered Markdown rather than as its source.
func TestNoteRendersMarkdownInTheBody(t *testing.T) {
	inst := newInstance(t)

	note := inst.svc.Note(store.Bookmark{
		ID:        "ffffffffffff",
		URL:       "https://example.com/paper",
		Notes:     "**Essential**, see [the appendix](https://example.com/appendix).",
		CreatedAt: time.Now().UTC(),
		Metadata:  json.RawMessage(`{"title":"A paper"}`),
	}, true)

	for _, want := range []string{
		"<strong>Essential</strong>",
		`<a href="https://example.com/appendix"`,
	} {
		if !strings.Contains(note.Content, want) {
			t.Errorf("content = %q, want it to contain %s", note.Content, want)
		}
	}
	if strings.Contains(note.Content, "**") {
		t.Errorf("the Markdown source federated unrendered: %q", note.Content)
	}
}
