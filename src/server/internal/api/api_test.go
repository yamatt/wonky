package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/yamatt/wonky/src/server/internal/activitypub"
	"github.com/yamatt/wonky/src/server/internal/api"
	"github.com/yamatt/wonky/src/server/internal/auth"
	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/enrich"
	"github.com/yamatt/wonky/src/server/internal/store"
)

type harness struct {
	server *httptest.Server
	cfg    *config.Config
	auth   *auth.Authenticator
	store  *store.Store
	client *http.Client
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	dir := t.TempDir()
	cfg := &config.Config{
		BaseURL:         "http://wonky.test",
		DBPath:          filepath.Join(dir, "test.db"),
		MediaDir:        filepath.Join(dir, "media"),
		SiteTitle:       "Test Wonky",
		Issuer:          "https://id.example.com",
		ClientID:        "wonky",
		SessionLifetime: time.Hour,
		EnrichTimeout:   time.Second,
		Version:         "test",
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	st, err := store.Open(t.Context(), cfg.DBPath)
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	keys, err := auth.NewSigningKeys(cfg.SessionPrivateKey, log)
	if err != nil {
		t.Fatalf("issuing signing keys: %v", err)
	}
	authenticator := auth.New(cfg, keys, log)
	// An enricher that is never started: Enqueue just fills its queue, so no
	// test reaches out to the network.
	enricher := enrich.New(cfg, st, log)

	// Federation, with its delivery workers deliberately not started: a
	// broadcast then fills the queue and goes nowhere, so no test reaches the
	// network, and the read endpoints are still exercised for real.
	fediverse, err := activitypub.New(t.Context(), cfg, st, log)
	if err != nil {
		t.Fatalf("setting up federation: %v", err)
	}

	spa := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><title>spa</title>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}

	srv := httptest.NewServer(api.NewServer(cfg, st, authenticator, enricher, fediverse, log).Router(spa))
	t.Cleanup(srv.Close)

	return &harness{
		server: srv,
		cfg:    cfg,
		auth:   authenticator,
		store:  st,
		client: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// sessionCookie mints a signed cookie for a test user.
func (h *harness) sessionCookie(t *testing.T, sub string) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := h.auth.Issue(rec, auth.Session{Sub: sub, Name: "Test User", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("issuing session: %v", err)
	}
	return rec.Result().Cookies()[0]
}

func (h *harness) do(t *testing.T, method, path, body string, cookie *http.Cookie) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, reader)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	return out
}

func TestWritesRequireASession(t *testing.T) {
	h := newHarness(t)

	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/bookmarks", `{"url":"https://example.com/"}`},
		{http.MethodPatch, "/api/bookmarks/abc123abc123", `{"notes":"x"}`},
		{http.MethodDelete, "/api/bookmarks/abc123abc123", ""},
	} {
		resp := h.do(t, c.method, c.path, c.body, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s returned %d, want 401", c.method, c.path, resp.StatusCode)
		}
		body := decode[api.Error](t, resp)
		if body.Error == "" {
			t.Errorf("%s %s returned an error with no message", c.method, c.path)
		}
	}
}

func TestReadsArePublic(t *testing.T) {
	h := newHarness(t)

	for _, path := range []string{
		"/api/bookmarks", "/api/me", "/health", "/feed.xml", "/bookmarks.gmi",
		"/api/openapi.yaml", "/api/federation", "/api/site",
	} {
		resp := h.do(t, http.MethodGet, path, "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s returned %d, want 200", path, resp.StatusCode)
		}
	}
}

func TestBookmarkLifecycle(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	// Create.
	resp := h.do(t, http.MethodPost, "/api/bookmarks",
		`{"url":"https://Example.com/Page#frag","title":"A page","notes":"keep"}`, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create returned %d, want 201", resp.StatusCode)
	}
	created := decode[api.Bookmark](t, resp)

	if created.Url != "https://example.com/Page" {
		t.Errorf("url = %q, want the normalized form", created.Url)
	}
	if created.Id != store.IDForURL(created.Url) {
		t.Errorf("id = %q, want it derived from the URL", created.Id)
	}
	if created.Metadata.Title == nil || *created.Metadata.Title != "A page" {
		t.Errorf("title = %v, want the submitted one", created.Metadata.Title)
	}

	// Re-posting the same URL updates rather than duplicating.
	resp = h.do(t, http.MethodPost, "/api/bookmarks",
		`{"url":"https://example.com/Page","description":"Added later"}`, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-posting returned %d, want 200", resp.StatusCode)
	}
	again := decode[api.Bookmark](t, resp)
	if again.Id != created.Id {
		t.Errorf("id changed on re-post: %q then %q", created.Id, again.Id)
	}
	if again.Metadata.Title == nil || *again.Metadata.Title != "A page" {
		t.Error("re-posting dropped the existing title")
	}
	if again.Metadata.Description == nil || *again.Metadata.Description != "Added later" {
		t.Error("re-posting did not add the new description")
	}
	if !again.CreatedAt.Equal(created.CreatedAt) {
		t.Error("re-posting changed created_at")
	}

	// List.
	resp = h.do(t, http.MethodGet, "/api/bookmarks", "", nil)
	page := decode[api.BookmarkPage](t, resp)
	if page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("list has total=%d items=%d, want one of each", page.Total, len(page.Items))
	}

	// Patch.
	resp = h.do(t, http.MethodPatch, "/api/bookmarks/"+created.Id, `{"notes":""}`, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch returned %d, want 200", resp.StatusCode)
	}
	patched := decode[api.Bookmark](t, resp)
	if patched.Notes != "" {
		t.Errorf("notes = %q, want an explicit empty string to clear it", patched.Notes)
	}
	if patched.Metadata.Title == nil || *patched.Metadata.Title != "A page" {
		t.Error("patch cleared a field it was not given")
	}

	// Get.
	resp = h.do(t, http.MethodGet, "/api/bookmarks/"+created.Id, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get returned %d, want 200", resp.StatusCode)
	}

	// Delete, then confirm it is gone.
	resp = h.do(t, http.MethodDelete, "/api/bookmarks/"+created.Id, "", cookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete returned %d, want 204", resp.StatusCode)
	}
	resp = h.do(t, http.MethodGet, "/api/bookmarks/"+created.Id, "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("get after delete returned %d, want 404", resp.StatusCode)
	}
	resp = h.do(t, http.MethodDelete, "/api/bookmarks/"+created.Id, "", cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("second delete returned %d, want 404", resp.StatusCode)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	for name, body := range map[string]string{
		"not a URL":          `{"url":"not a url"}`,
		"relative":           `{"url":"/relative"}`,
		"unsupported scheme": `{"url":"javascript:alert(1)"}`,
		"missing url":        `{}`,
		"unknown field":      `{"url":"https://example.com/","colour":"red"}`,
		"malformed json":     `{`,
	} {
		t.Run(name, func(t *testing.T) {
			resp := h.do(t, http.MethodPost, "/api/bookmarks", body, cookie)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("returned %d, want 400", resp.StatusCode)
			}
		})
	}
}

func TestListPaginationBounds(t *testing.T) {
	h := newHarness(t)

	for _, q := range []string{"?limit=0", "?limit=201", "?offset=-1"} {
		resp := h.do(t, http.MethodGet, "/api/bookmarks"+q, "", nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /api/bookmarks%s returned %d, want 400", q, resp.StatusCode)
		}
	}

	resp := h.do(t, http.MethodGet, "/api/bookmarks?limit=notanumber", "", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a non-numeric limit returned %d, want 400", resp.StatusCode)
	}
}

func TestCurrentUserReflectsSession(t *testing.T) {
	h := newHarness(t)

	resp := h.do(t, http.MethodGet, "/api/me", "", nil)
	if anon := decode[api.Session](t, resp); anon.Authenticated {
		t.Error("an anonymous request reported an authenticated session")
	}

	resp = h.do(t, http.MethodGet, "/api/me", "", h.sessionCookie(t, "owner"))
	me := decode[api.Session](t, resp)
	if !me.Authenticated {
		t.Fatal("a signed-in request reported no session")
	}
	if me.Sub == nil || *me.Sub != "owner" {
		t.Errorf("sub = %v, want the OIDC subject", me.Sub)
	}
}

func TestLogoutClearsTheCookie(t *testing.T) {
	h := newHarness(t)
	resp := h.do(t, http.MethodPost, "/auth/logout", "", h.sessionCookie(t, "owner"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout returned %d, want 204", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookieName {
			if c.MaxAge >= 0 && !c.Expires.Before(time.Now()) {
				t.Error("logout did not expire the session cookie")
			}
			return
		}
	}
	t.Error("logout set no session cookie at all")
}

func TestFeedListsBookmarks(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	h.do(t, http.MethodPost, "/api/bookmarks", `{"url":"https://example.com/a","title":"Alpha"}`, cookie)

	resp := h.do(t, http.MethodGet, "/feed.xml", "", nil)
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "rss") {
		t.Errorf("content type = %q, want RSS", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading feed: %v", err)
	}
	for _, want := range []string{"<rss version=\"2.0\"", "<title>Alpha</title>", "https://example.com/a", "Test Wonky"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("feed does not contain %q\n%s", want, body)
		}
	}
}

func TestGemtextListsBookmarks(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")
	h.do(t, http.MethodPost, "/api/bookmarks", `{"url":"https://example.com/a","title":"Alpha","tags":["read later"]}`, cookie)
	h.do(t, http.MethodPost, "/api/bookmarks", `{"url":"https://example.com/b","title":"Beta"}`, cookie)

	get := func(path string) string {
		t.Helper()
		resp := h.do(t, http.MethodGet, path, "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned %d, want 200", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/gemini") {
			t.Errorf("content type = %q, want text/gemini", ct)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading page: %v", err)
		}
		return string(body)
	}

	if all := get("/bookmarks.gmi"); !strings.Contains(all, "Alpha") || !strings.Contains(all, "Beta") {
		t.Errorf("the page is missing a bookmark:\n%s", all)
	}
	// Normalized as the stored tag is.
	if tagged := get("/bookmarks.gmi?tag=Read+Later"); !strings.Contains(tagged, "Alpha") || strings.Contains(tagged, "Beta") {
		t.Errorf("?tag= did not narrow the page to the tagged bookmark:\n%s", tagged)
	}
	if resp := h.do(t, http.MethodGet, "/bookmarks.gmi?tag=!!!", "", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an unusable tag returned %d, want 400", resp.StatusCode)
	}
}

func TestSPAFallback(t *testing.T) {
	h := newHarness(t)

	resp := h.do(t, http.MethodGet, "/some/client/route", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("an unknown path returned %d, want the SPA", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "<title>spa</title>") {
		t.Errorf("unknown path did not serve index.html, got %q", body)
	}

	resp = h.do(t, http.MethodGet, "/assets/app.js", "", nil)
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("fingerprinted asset Cache-Control = %q, want immutable", cc)
	}
}

func TestScreenshotRoute(t *testing.T) {
	h := newHarness(t)

	if err := os.MkdirAll(h.cfg.MediaDir, 0o755); err != nil {
		t.Fatalf("creating media dir: %v", err)
	}

	// A real WebP file, and a PNG stored under the same .webp path: providers
	// return whichever format they like, so the response has to describe the
	// bytes rather than the extension.
	webp := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), make([]byte, 32)...)
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, make([]byte, 32)...)

	for _, c := range []struct {
		id, want string
		body     []byte
	}{
		{"abcdef012345", "image/webp", webp},
		{"abcdef012346", "image/png", png},
	} {
		if err := os.WriteFile(filepath.Join(h.cfg.MediaDir, c.id+enrich.MediaExt), c.body, 0o644); err != nil {
			t.Fatalf("writing screenshot: %v", err)
		}
		resp := h.do(t, http.MethodGet, "/media/"+c.id+".webp", "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("serving a stored screenshot returned %d, want 200", resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); ct != c.want {
			t.Errorf("content type = %q, want %q for the stored bytes", ct, c.want)
		}
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading screenshot: %v", err)
		}
		if len(got) != len(c.body) {
			t.Errorf("served %d bytes, want %d: sniffing must not consume the file", len(got), len(c.body))
		}
	}
	const id = "abcdef012345"

	for _, path := range []string{
		"/media/" + id, // no extension
		"/media/nothexadecimal.webp",
		"/media/short.webp",
		"/media/abcdef012347.webp", // no such file
	} {
		resp := h.do(t, http.MethodGet, path, "", nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s returned %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestLoginFailsCleanlyWhenTheProviderIsUnreachable(t *testing.T) {
	h := newHarness(t)
	// Discovery will fail because the issuer is not reachable in a test, which
	// should surface as a clean 503 rather than a panic or a hang.
	resp := h.do(t, http.MethodGet, "/auth/login", "", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("login with an unreachable issuer returned %d, want 503", resp.StatusCode)
	}
}

func TestHealth(t *testing.T) {
	h := newHarness(t)
	resp := h.do(t, http.MethodGet, "/health", "", nil)
	health := decode[api.Health](t, resp)
	if health.Status != api.Ok {
		t.Errorf("status = %q, want ok", health.Status)
	}
}

// TestFederationIdentity covers what the interface needs to tell somebody what
// to follow, and that the federation routes are mounted on the same server.
func TestFederationIdentity(t *testing.T) {
	h := newHarness(t)

	resp := h.do(t, http.MethodGet, "/api/federation", "", nil)
	fed := decode[api.Federation](t, resp)

	if fed.Handle != "@bookmarks@wonky.test" {
		t.Errorf("handle = %q, want @bookmarks@wonky.test", fed.Handle)
	}
	if fed.Actor != "http://wonky.test/ap/actor" {
		t.Errorf("actor = %q, want the actor URL", fed.Actor)
	}
	if fed.Followers != 0 {
		t.Errorf("followers = %d on a fresh instance, want 0", fed.Followers)
	}

	// The handle is only worth showing if the lookup behind it resolves, and
	// the actor it resolves to is served.
	for _, path := range []string{
		"/.well-known/webfinger?resource=acct:bookmarks@wonky.test",
		"/ap/actor",
		"/ap/outbox",
	} {
		resp := h.do(t, http.MethodGet, path, "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s returned %d, want 200", path, resp.StatusCode)
		}
	}
}

// TestSiteDescription covers what the interface needs to show near the top of
// the page: nothing by default, and whatever the admin set otherwise.
func TestSiteDescription(t *testing.T) {
	h := newHarness(t)

	resp := h.do(t, http.MethodGet, "/api/site", "", nil)
	site := decode[api.Site](t, resp)
	if site.Description != "" {
		t.Errorf("description = %q on a fresh instance, want empty", site.Description)
	}

	h.cfg.SiteDescription = "Links worth keeping."
	resp = h.do(t, http.MethodGet, "/api/site", "", nil)
	site = decode[api.Site](t, resp)
	if site.Description != "Links worth keeping." {
		t.Errorf("description = %q, want the configured text", site.Description)
	}
}

// TestInboxBypassesTheSessionCheck: a remote server proves itself with an HTTP
// signature, so requireAuth must not be in its way. An unsigned POST should be
// turned away by the signature check with a message about the signature, not
// by the cookie check.
func TestInboxBypassesTheSessionCheck(t *testing.T) {
	h := newHarness(t)

	resp := h.do(t, http.MethodPost, "/ap/inbox",
		`{"type":"Follow","actor":"https://remote.test/users/a"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /ap/inbox returned %d, want 401", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	if !strings.Contains(string(body), "signature") {
		t.Errorf("the inbox was refused by the session check, not the signature check: %s", body)
	}
}

func TestTaggingThroughTheAPI(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	// Tags are normalized on the way in.
	resp := h.do(t, http.MethodPost, "/api/bookmarks",
		`{"url":"https://example.com/a","notes":"keep","tags":["Go","Read Later","go"]}`, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create returned %d, want 201", resp.StatusCode)
	}
	created := decode[api.Bookmark](t, resp)

	if created.Notes != "keep" {
		t.Errorf("notes = %q, want it stored as a field", created.Notes)
	}
	if len(created.Tags) != 2 || created.Tags[0] != "go" || created.Tags[1] != "read-later" {
		t.Errorf("tags = %v, want them normalized, de-duplicated and sorted", created.Tags)
	}

	// Re-posting adds tags rather than replacing them.
	resp = h.do(t, http.MethodPost, "/api/bookmarks",
		`{"url":"https://example.com/a","tags":["tools"]}`, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-posting returned %d, want 200", resp.StatusCode)
	}
	if again := decode[api.Bookmark](t, resp); len(again.Tags) != 3 {
		t.Errorf("tags = %v, want the new tag added to the existing two", again.Tags)
	}

	// A patch replaces the set.
	resp = h.do(t, http.MethodPatch, "/api/bookmarks/"+created.Id, `{"tags":["only"]}`, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch returned %d, want 200", resp.StatusCode)
	}
	patched := decode[api.Bookmark](t, resp)
	if len(patched.Tags) != 1 || patched.Tags[0] != "only" {
		t.Errorf("tags = %v, want the set replaced", patched.Tags)
	}
	if patched.Notes != "keep" {
		t.Errorf("patching tags cleared the notes: %q", patched.Notes)
	}

	// An empty array clears them.
	resp = h.do(t, http.MethodPatch, "/api/bookmarks/"+created.Id, `{"tags":[]}`, cookie)
	if cleared := decode[api.Bookmark](t, resp); len(cleared.Tags) != 0 {
		t.Errorf("tags = %v, want them cleared", cleared.Tags)
	}
}

func TestListFilteringAndTagIndex(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	for _, body := range []string{
		`{"url":"https://example.com/a","tags":["go","reading"]}`,
		`{"url":"https://example.com/b","tags":["go"]}`,
		`{"url":"https://example.com/c","tags":["cooking"]}`,
	} {
		if resp := h.do(t, http.MethodPost, "/api/bookmarks", body, cookie); resp.StatusCode != http.StatusCreated {
			t.Fatalf("create returned %d", resp.StatusCode)
		}
	}

	resp := h.do(t, http.MethodGet, "/api/bookmarks?tag=go", "", nil)
	page := decode[api.BookmarkPage](t, resp)
	if page.Total != 2 {
		t.Errorf("total = %d for ?tag=go, want 2", page.Total)
	}

	// The filter is normalized the same way the tags were.
	resp = h.do(t, http.MethodGet, "/api/bookmarks?tag=GO", "", nil)
	if page := decode[api.BookmarkPage](t, resp); page.Total != 2 {
		t.Errorf("total = %d for ?tag=GO, want the filter normalized", page.Total)
	}

	resp = h.do(t, http.MethodGet, "/api/tags", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tags returned %d", resp.StatusCode)
	}
	tags := decode[api.TagList](t, resp)
	if len(tags.Items) != 3 {
		t.Fatalf("got %d tags, want 3: %+v", len(tags.Items), tags.Items)
	}
	if tags.Items[0].Tag != "go" || tags.Items[0].Count != 2 {
		t.Errorf("first tag = %+v, want go with a count of 2", tags.Items[0])
	}

	// Deleting the last bookmark with a tag removes the tag from the index.
	resp = h.do(t, http.MethodGet, "/api/bookmarks?tag=cooking", "", nil)
	only := decode[api.BookmarkPage](t, resp)
	if len(only.Items) != 1 {
		t.Fatalf("expected one cooking bookmark")
	}
	h.do(t, http.MethodDelete, "/api/bookmarks/"+only.Items[0].Id, "", cookie)

	resp = h.do(t, http.MethodGet, "/api/tags", "", nil)
	if after := decode[api.TagList](t, resp); len(after.Items) != 2 {
		t.Errorf("got %d tags after deleting, want 2: %+v", len(after.Items), after.Items)
	}
}

func TestTagLimitsAreEnforced(t *testing.T) {
	h := newHarness(t)
	cookie := h.sessionCookie(t, "owner")

	many := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		many = append(many, fmt.Sprintf("tag-%d", i))
	}
	body, err := json.Marshal(map[string]any{"url": "https://example.com/a", "tags": many})
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}

	resp := h.do(t, http.MethodPost, "/api/bookmarks", string(body), cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("30 tags returned %d, want 400", resp.StatusCode)
	}

	// A tag that normalizes away to nothing is dropped, not an error.
	resp = h.do(t, http.MethodPost, "/api/bookmarks",
		`{"url":"https://example.com/b","tags":["!!!","  ","ok"]}`, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create returned %d, want 201", resp.StatusCode)
	}
	if b := decode[api.Bookmark](t, resp); len(b.Tags) != 1 || b.Tags[0] != "ok" {
		t.Errorf("tags = %v, want the unusable ones dropped", b.Tags)
	}

	// An unusable filter is a bad request rather than an empty page.
	if resp := h.do(t, http.MethodGet, "/api/bookmarks?tag=!!!", "", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("?tag=!!! returned %d, want 400", resp.StatusCode)
	}
}
