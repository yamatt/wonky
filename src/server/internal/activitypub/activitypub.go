// Package activitypub federates Wonky's bookmarks: it publishes the instance
// as a fediverse actor, accepts follows, and broadcasts each new bookmark to
// everyone following it.
//
// The scope is deliberately one-directional. This instance is something to
// follow, not somewhere to read: the inbox understands Follow, the Undo that
// reverses it and the Delete a departing server sends, and politely ignores
// everything else. Nothing arriving in the inbox is ever stored as content.
//
// # Identity
//
// One instance is one actor, at /ap/actor, holding one RSA keypair generated
// on first boot and kept in the database. The keypair is the instance's
// identity to every server that has cached it, so it is never regenerated
// once published.
//
// # Delivery
//
// Broadcasts are fire-and-forget: one POST per distinct inbox, in the
// background, with failures logged and not retried. A follower whose server
// was down when a bookmark was saved does not get a second chance at that
// activity — /ap/outbox and /feed.xml are the catch-up path. This is the
// bargain the "lightweight federation" goal makes, and it is why there is no
// delivery queue table.
package activitypub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/safehttp"
	"github.com/yamatt/wonky/src/server/internal/store"
)

// Content types. ContentType is what this server sends; servers in the wild
// ask for either of these, and Mastodon asks for the profile-qualified one.
const (
	ContentType   = `application/activity+json; charset=utf-8`
	TypeActivity  = "application/activity+json"
	TypeLDProfile = `application/ld+json; profile="https://www.w3.org/ns/activitystreams"`

	// WebFingerContentType is what RFC 7033 requires for a JRD document.
	WebFingerContentType = "application/jrd+json; charset=utf-8"
)

// Public is the magic collection that marks an activity as visible to anyone.
const Public = "https://www.w3.org/ns/activitystreams#Public"

// contextURL is the JSON-LD context every document this package emits carries.
// The security vocabulary is what defines publicKey, so the actor needs both.
var contextURL = []any{
	"https://www.w3.org/ns/activitystreams",
	"https://w3id.org/security/v1",
}

// outboxPageLimit is how many bookmarks /ap/outbox carries. A server fetching
// it is catching up, not archiving.
const outboxPageLimit = 50

// Service owns the instance's federation: its keypair, its outbound HTTP
// client and its delivery workers.
type Service struct {
	cfg   *config.Config
	store *store.Store
	log   *slog.Logger

	signer *Signer
	keys   *Keypair
	client *http.Client

	remote *remoteCache

	deliveries chan delivery
	workers    workerGroup
}

// New loads or generates the instance's keypair and prepares federation. Call
// Start to run the delivery workers.
func New(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (*Service, error) {
	keys, err := LoadOrCreateKeypair(ctx, st)
	if err != nil {
		return nil, err
	}

	// Federation shares enrichment's timeout and its private-address guard:
	// both reach out to hosts chosen by somebody else.
	client := safehttp.Client(cfg.EnrichAllowPrivate, cfg.EnrichTimeout, 3)

	s := &Service{
		cfg:        cfg,
		store:      st,
		log:        log,
		keys:       keys,
		signer:     NewSigner(keys, cfg.APKeyID()),
		client:     client,
		deliveries: make(chan delivery, deliveryQueueSize),
	}
	s.remote = newRemoteCache(s)
	return s, nil
}

// Handle is the instance's fediverse handle, for the interface to show.
func (s *Service) Handle() string { return s.cfg.APHandle() }

// PublicKeyPEM is the public half of the actor's keypair.
func (s *Service) PublicKeyPEM() string { return s.keys.PublicPEM }

// userAgent identifies this instance on every outbound federation request.
func (s *Service) userAgent() string {
	return "Wonky/" + s.cfg.Version + " (+" + s.cfg.BaseURL + "; ActivityPub)"
}

// get fetches a JSON-LD document, signing the request. Mastodon in secure mode
// refuses an unsigned GET of an actor, so even reading a public document needs
// this instance's key.
func (s *Service) get(ctx context.Context, rawURL string, into any) error {
	if err := safehttp.CheckURL(rawURL); err != nil {
		return fmt.Errorf("%s is not fetchable: %w", rawURL, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", TypeActivity+", "+TypeLDProfile)
	req.Header.Set("User-Agent", s.userAgent())
	if err := s.signer.SignGET(req); err != nil {
		return fmt.Errorf("signing request for %s: %w", rawURL, err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("fetching %s: unexpected status %s", rawURL, resp.Status)
	}

	// Bounded: a remote server choosing to send a gigabyte should cost this
	// one a parse error, not its memory.
	dec := json.NewDecoder(limitBody(resp.Body, maxDocumentBytes))
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("reading %s: %w", rawURL, err)
	}
	return nil
}

// writeJSONLD sends a JSON-LD document.
func (s *Service) writeJSONLD(w http.ResponseWriter, status int, doc any, maxAge time.Duration) {
	body, err := json.Marshal(doc)
	if err != nil {
		s.log.Error("could not encode a federation document", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ContentType)
	if maxAge > 0 {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(maxAge.Seconds())))
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// fail reports a federation error as JSON, so a remote server's logs say
// something useful.
func (s *Service) fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
