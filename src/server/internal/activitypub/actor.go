package activitypub

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Actor is the instance's ActivityPub identity document.
type Actor struct {
	Context           []any      `json:"@context"`
	ID                string     `json:"id"`
	Type              string     `json:"type"`
	PreferredUsername string     `json:"preferredUsername"`
	Name              string     `json:"name"`
	Summary           string     `json:"summary"`
	URL               string     `json:"url"`
	Inbox             string     `json:"inbox"`
	Outbox            string     `json:"outbox"`
	Followers         string     `json:"followers"`
	Following         string     `json:"following"`
	Endpoints         *endpoints `json:"endpoints,omitempty"`
	PublicKey         publicKey  `json:"publicKey"`
	Published         string     `json:"published,omitempty"`
	Icon              *Attach    `json:"icon,omitempty"`

	// ManuallyApprovesFollowers is false: a public bookmark stream has nothing
	// to gate. Stating it explicitly stops a remote server from leaving a
	// follow request pending forever waiting for an approval that is
	// automatic.
	ManuallyApprovesFollowers bool `json:"manuallyApprovesFollowers"`
	Discoverable              bool `json:"discoverable"`
}

type endpoints struct {
	SharedInbox string `json:"sharedInbox,omitempty"`
}

type publicKey struct {
	ID           string `json:"id"`
	Owner        string `json:"owner"`
	PublicKeyPem string `json:"publicKeyPem"`
}

// Actor builds this instance's actor document.
//
// The type is Service rather than Person, which is a deliberate departure from
// the plan: nobody is typing these posts. Mastodon and its kin render a
// Service with a "bot" badge, which is exactly the right thing to tell a
// reader about an automated bookmark stream, and every implementation allows
// following one.
func (s *Service) Actor() Actor {
	base := s.cfg.BaseURL
	return Actor{
		Context:           contextURL,
		ID:                s.cfg.APActorID(),
		Type:              "Service",
		PreferredUsername: s.cfg.APName(),
		Name:              s.cfg.SiteTitle,
		Summary:           "Bookmarks shared from " + s.cfg.SiteTitle + ".",
		URL:               base + "/",
		Inbox:             base + "/ap/inbox",
		Outbox:            base + "/ap/outbox",
		Followers:         base + "/ap/followers",
		Following:         base + "/ap/following",
		// One actor means the shared inbox and the personal one are the same
		// endpoint. Advertising it anyway lets a server that has several
		// followers here batch its deliveries.
		Endpoints: &endpoints{SharedInbox: base + "/ap/inbox"},
		PublicKey: publicKey{
			ID:           s.cfg.APKeyID(),
			Owner:        s.cfg.APActorID(),
			PublicKeyPem: s.keys.PublicPEM,
		},
		ManuallyApprovesFollowers: false,
		Discoverable:              true,
	}
}

// ServeActor serves the actor document.
func (s *Service) ServeActor(w http.ResponseWriter, r *http.Request) {
	s.writeJSONLD(w, http.StatusOK, s.Actor(), 5*time.Minute)
}

// webFinger is an RFC 7033 JRD, the document that turns @user@domain into an
// actor URL.
type webFinger struct {
	Subject string          `json:"subject"`
	Aliases []string        `json:"aliases,omitempty"`
	Links   []webFingerLink `json:"links"`
}

type webFingerLink struct {
	Rel      string `json:"rel"`
	Type     string `json:"type,omitempty"`
	Href     string `json:"href,omitempty"`
	Template string `json:"template,omitempty"`
}

// ServeWebFinger resolves acct:<user>@<domain> to this instance's actor.
//
// This is the only discovery step a person's own server performs when they
// paste a handle into its search box, so getting the resource matching wrong
// means the instance simply cannot be found.
func (s *Service) ServeWebFinger(w http.ResponseWriter, r *http.Request) {
	resource := r.URL.Query().Get("resource")
	if resource == "" {
		s.fail(w, http.StatusBadRequest, "the resource parameter is required")
		return
	}
	if !s.resourceIsUs(resource) {
		s.fail(w, http.StatusNotFound, "no such account on this server")
		return
	}

	// Answer with the canonical acct: form rather than echoing what was asked
	// for, so a lookup by actor URL still tells the caller the handle.
	doc := webFinger{
		Subject: "acct:" + s.cfg.APName() + "@" + s.cfg.APDomain(),
		Aliases: []string{s.cfg.APActorID(), s.cfg.BaseURL + "/"},
		Links: []webFingerLink{
			{Rel: "self", Type: TypeActivity, Href: s.cfg.APActorID()},
			{Rel: "http://webfinger.net/rel/profile-page", Type: "text/html", Href: s.cfg.BaseURL + "/"},
			{Rel: "alternate", Type: "application/rss+xml", Href: s.cfg.BaseURL + "/feed.xml"},
		},
	}

	body, err := json.Marshal(doc)
	if err != nil {
		s.log.Error("could not encode the webfinger document", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", WebFingerContentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(body)
}

// resourceIsUs reports whether a WebFinger resource names this instance's
// actor, by handle or by URL.
//
// Case folding matters: a domain is case-insensitive, and remote servers do
// not agree on how to spell one. The username is compared case-insensitively
// too, for the same reason.
func (s *Service) resourceIsUs(resource string) bool {
	want := strings.ToLower(s.cfg.APName() + "@" + s.cfg.APDomain())
	got := strings.ToLower(strings.TrimSpace(resource))

	switch {
	case strings.HasPrefix(got, "acct:"):
		return strings.TrimPrefix(got, "acct:") == want
	case got == want, got == "@"+want:
		// Bare handles, with or without the leading @: not what RFC 7033 asks
		// for, but cheap to accept.
		return true
	case got == strings.ToLower(s.cfg.APActorID()),
		got == strings.ToLower(s.cfg.BaseURL),
		got == strings.ToLower(s.cfg.BaseURL)+"/":
		return true
	}
	return false
}
