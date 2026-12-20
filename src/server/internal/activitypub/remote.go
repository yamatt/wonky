package activitypub

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"
)

// RemoteActor is the part of another server's actor document this instance
// needs: where to deliver to, and the key to check its signatures with.
type RemoteActor struct {
	ID                string `json:"id"`
	Type              string `json:"type"`
	PreferredUsername string `json:"preferredUsername"`
	Inbox             string `json:"inbox"`
	Endpoints         struct {
		SharedInbox string `json:"sharedInbox"`
	} `json:"endpoints"`
	PublicKey struct {
		ID           string `json:"id"`
		Owner        string `json:"owner"`
		PublicKeyPem string `json:"publicKeyPem"`
	} `json:"publicKey"`
}

// Handle renders the actor as @user@domain, for logs.
func (a RemoteActor) Handle() string {
	u, err := url.Parse(a.ID)
	if err != nil || a.PreferredUsername == "" {
		return a.ID
	}
	return "@" + a.PreferredUsername + "@" + u.Host
}

// remoteCache keeps fetched actors for a while.
//
// Every inbox POST needs the sender's key, and a server delivering a run of
// activities sends them one after another. Without a cache each one costs an
// outbound round trip to the far server before this one will even look at the
// body, which is both slow and a way to make this instance generate traffic on
// demand.
type remoteCache struct {
	svc *Service

	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	actor   RemoteActor
	key     *rsa.PublicKey
	fetched time.Time
}

const (
	// cacheTTL bounds how stale a cached key may be. Short enough that a
	// rotated key recovers on its own, long enough to absorb a burst.
	cacheTTL = 30 * time.Minute
	// cacheLimit caps the cache, so a flood of signatures naming distinct
	// unknown keys cannot grow it without bound.
	cacheLimit = 512
)

func newRemoteCache(svc *Service) *remoteCache {
	return &remoteCache{svc: svc, entries: map[string]cacheEntry{}}
}

// Actor returns a remote actor and its public key, fetching it if it is not
// already cached.
func (c *remoteCache) Actor(ctx context.Context, actorURL string) (RemoteActor, *rsa.PublicKey, error) {
	// The key id of a signature is the actor URL with a fragment; the document
	// lives at the URL without it.
	actorURL = strings.TrimSuffix(stripFragment(actorURL), "/")
	if actorURL == "" {
		return RemoteActor{}, nil, errors.New("no actor URL to fetch")
	}

	c.mu.Lock()
	entry, ok := c.entries[actorURL]
	c.mu.Unlock()
	if ok && time.Since(entry.fetched) < cacheTTL {
		return entry.actor, entry.key, nil
	}

	var actor RemoteActor
	if err := c.svc.get(ctx, actorURL, &actor); err != nil {
		return RemoteActor{}, nil, fmt.Errorf("fetching actor %s: %w", actorURL, err)
	}
	if actor.ID == "" {
		return RemoteActor{}, nil, fmt.Errorf("the document at %s is not an actor", actorURL)
	}
	// A document that claims an id other than where it was found could
	// otherwise be used to speak for somebody else: fetch a hostile server's
	// URL, get back a document claiming to be a Mastodon account, and its key
	// would then verify that account's signatures.
	if !sameURL(actor.ID, actorURL) {
		return RemoteActor{}, nil, fmt.Errorf(
			"the actor at %s claims to be %s, which it is not", actorURL, actor.ID)
	}
	if actor.PublicKey.PublicKeyPem == "" {
		return RemoteActor{}, nil, fmt.Errorf("actor %s publishes no public key", actor.ID)
	}
	// Likewise the key has to belong to the actor that published it.
	if owner := actor.PublicKey.Owner; owner != "" && !sameURL(owner, actor.ID) {
		return RemoteActor{}, nil, fmt.Errorf(
			"actor %s publishes a key owned by %s", actor.ID, owner)
	}

	key, err := ParsePublicKey(actor.PublicKey.PublicKeyPem)
	if err != nil {
		return RemoteActor{}, nil, fmt.Errorf("actor %s has an unusable public key: %w", actor.ID, err)
	}

	c.mu.Lock()
	if len(c.entries) >= cacheLimit {
		c.evictOldestLocked()
	}
	c.entries[actorURL] = cacheEntry{actor: actor, key: key, fetched: time.Now()}
	c.mu.Unlock()

	return actor, key, nil
}

// Forget drops a cached actor, so the next lookup fetches it again. Called
// when a signature fails to verify: the usual cause is a key this instance
// cached before the far server rotated it.
func (c *remoteCache) Forget(actorURL string) {
	c.mu.Lock()
	delete(c.entries, strings.TrimSuffix(stripFragment(actorURL), "/"))
	c.mu.Unlock()
}

// evictOldestLocked drops the least recently fetched entry. A linear scan
// rather than a heap: the cache is small and this runs only when it is full.
func (c *remoteCache) evictOldestLocked() {
	var (
		oldestKey string
		oldest    time.Time
	)
	for k, e := range c.entries {
		if oldest.IsZero() || e.fetched.Before(oldest) {
			oldestKey, oldest = k, e.fetched
		}
	}
	delete(c.entries, oldestKey)
}

func stripFragment(raw string) string {
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		return raw[:i]
	}
	return raw
}

// sameURL compares two URLs for identity, ignoring the differences that do not
// change what they point at: the case of the scheme and host, and a trailing
// slash.
func sameURL(a, b string) bool {
	normalize := func(raw string) string {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			return strings.ToLower(strings.TrimSuffix(raw, "/"))
		}
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Fragment, u.RawFragment = "", ""
		return strings.TrimSuffix(u.String(), "/")
	}
	return normalize(a) == normalize(b)
}

// limitBody caps how much of a response body is read.
func limitBody(r io.Reader, n int64) io.Reader { return io.LimitReader(r, n) }
