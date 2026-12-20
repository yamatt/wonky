package activitypub

import "net/http"

// Routes registers the federation endpoints.
//
// These are registered on the bare mux rather than through the generated API
// handlers, and deliberately so. They are a separate protocol with its own
// content types, its own identifiers and — for the inbox — its own
// authentication: a remote server proves itself with an HTTP signature, not
// with a session cookie, so the inbox must not pass through the middleware
// that turns away unauthenticated writes.
//
// They are not in openapi.yaml for the same reason. The contract describes the
// REST API this instance's own interface and extension speak; ActivityPub is
// specified by the W3C, and restating it in a second document would invite the
// two to disagree.
func (s *Service) Routes(mux *http.ServeMux) {
	// Discovery: the lookup a remote server does first, turning a handle into
	// an actor URL.
	mux.HandleFunc("GET /.well-known/webfinger", s.ServeWebFinger)

	mux.HandleFunc("GET /ap/actor", s.ServeActor)
	mux.HandleFunc("POST /ap/inbox", s.ServeInbox)
	mux.HandleFunc("GET /ap/outbox", s.ServeOutbox)
	mux.HandleFunc("GET /ap/followers", s.ServeFollowers)
	mux.HandleFunc("GET /ap/following", s.ServeFollowing)
	mux.HandleFunc("GET /ap/bookmarks/{id}", s.ServeNote)

	// An inbox fetched with GET is a common probe. Saying so beats the SPA's
	// index.html, which is what the catch-all would otherwise return.
	mux.HandleFunc("GET /ap/inbox", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, http.StatusMethodNotAllowed, "the inbox accepts POST")
	})

	// Anything else under /ap/ is a federation URL that does not exist, and
	// should say so in JSON. Without this it reaches the SPA fallback and
	// answers 200 with an HTML page, which a remote server will try to parse
	// as an activity.
	//
	// Activity ids are the common case: a Create is identified by a URL
	// derived from its Note's, and nothing serves it. A 404 there is correct
	// and expected — an activity id has to be unique, not fetchable.
	mux.HandleFunc("/ap/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, http.StatusNotFound, "no federation endpoint at "+r.URL.Path)
	})
}
