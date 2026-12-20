package activitypub

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// collection is an OrderedCollection: the summary document that says how many
// items there are and where the first page is.
//
// Served separately from its pages because that is what remote servers expect:
// a fetch of the collection should be cheap and answer "how many", with the
// items themselves a second request away.
type collection struct {
	Context    any    `json:"@context"`
	ID         string `json:"id"`
	Type       string `json:"type"`
	TotalItems int64  `json:"totalItems"`
	First      string `json:"first,omitempty"`
	Last       string `json:"last,omitempty"`
}

// collectionPage is one page of an OrderedCollection.
type collectionPage struct {
	Context      any    `json:"@context"`
	ID           string `json:"id"`
	Type         string `json:"type"`
	PartOf       string `json:"partOf"`
	TotalItems   int64  `json:"totalItems"`
	OrderedItems []any  `json:"orderedItems"`
	Next         string `json:"next,omitempty"`
	Prev         string `json:"prev,omitempty"`
}

// ServeOutbox serves the instance's published bookmarks as an
// OrderedCollection of Create activities, newest first.
func (s *Service) ServeOutbox(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	outboxURL := s.cfg.BaseURL + "/ap/outbox"

	_, total, err := s.store.List(ctx, store.ListOptions{Limit: 1})
	if err != nil {
		s.log.Error("could not count bookmarks for the outbox", "error", err)
		s.fail(w, http.StatusInternalServerError, "could not read the outbox")
		return
	}

	// Without ?page, answer with the summary.
	if r.URL.Query().Get("page") == "" {
		doc := collection{
			Context:    contextURL,
			ID:         outboxURL,
			Type:       "OrderedCollection",
			TotalItems: total,
		}
		if total > 0 {
			doc.First = outboxURL + "?page=1"
			doc.Last = outboxURL + "?page=" + strconv.FormatInt(lastPage(total, outboxPageLimit), 10)
		}
		s.writeJSONLD(w, http.StatusOK, doc, time.Minute)
		return
	}

	page, err := pageNumber(r)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err.Error())
		return
	}
	offset := (page - 1) * outboxPageLimit

	items, _, err := s.store.List(ctx, store.ListOptions{Limit: outboxPageLimit, Offset: offset})
	if err != nil {
		s.log.Error("could not read the outbox", "error", err)
		s.fail(w, http.StatusInternalServerError, "could not read the outbox")
		return
	}

	doc := collectionPage{
		Context:      contextURL,
		ID:           outboxURL + "?page=" + strconv.Itoa(page),
		Type:         "OrderedCollectionPage",
		PartOf:       outboxURL,
		TotalItems:   total,
		OrderedItems: make([]any, 0, len(items)),
	}
	for _, b := range items {
		doc.OrderedItems = append(doc.OrderedItems, s.CreateActivity(b))
	}
	if int64(offset+len(items)) < total {
		doc.Next = outboxURL + "?page=" + strconv.Itoa(page+1)
	}
	if page > 1 {
		doc.Prev = outboxURL + "?page=" + strconv.Itoa(page-1)
	}
	s.writeJSONLD(w, http.StatusOK, doc, time.Minute)
}

// ServeFollowers serves the follower collection.
//
// The count is public — it is on the instance's own page, and every server
// shows one — but the list of who they are is not served: a follower's
// identity is theirs, not this instance's to publish, and nothing in the
// protocol needs it. The collection is therefore advertised with its real
// total and empty pages, which is what Mastodon does with a hidden follower
// list and what remote servers already handle.
func (s *Service) ServeFollowers(w http.ResponseWriter, r *http.Request) {
	total, err := s.store.CountFollowers(r.Context())
	if err != nil {
		s.log.Error("could not count followers", "error", err)
		s.fail(w, http.StatusInternalServerError, "could not read the followers collection")
		return
	}

	followersURL := s.cfg.BaseURL + "/ap/followers"
	if r.URL.Query().Get("page") == "" {
		s.writeJSONLD(w, http.StatusOK, collection{
			Context:    contextURL,
			ID:         followersURL,
			Type:       "OrderedCollection",
			TotalItems: total,
			First:      followersURL + "?page=1",
		}, time.Minute)
		return
	}

	s.writeJSONLD(w, http.StatusOK, collectionPage{
		Context:      contextURL,
		ID:           followersURL + "?page=1",
		Type:         "OrderedCollectionPage",
		PartOf:       followersURL,
		TotalItems:   total,
		OrderedItems: []any{},
	}, time.Minute)
}

// ServeFollowing serves the empty collection of accounts this instance
// follows. It follows nobody — it is a feed, not a reader — but the actor
// document advertises the collection, so it has to exist.
func (s *Service) ServeFollowing(w http.ResponseWriter, r *http.Request) {
	followingURL := s.cfg.BaseURL + "/ap/following"
	if r.URL.Query().Get("page") == "" {
		s.writeJSONLD(w, http.StatusOK, collection{
			Context:    contextURL,
			ID:         followingURL,
			Type:       "OrderedCollection",
			TotalItems: 0,
			First:      followingURL + "?page=1",
		}, time.Hour)
		return
	}
	s.writeJSONLD(w, http.StatusOK, collectionPage{
		Context:      contextURL,
		ID:           followingURL + "?page=1",
		Type:         "OrderedCollectionPage",
		PartOf:       followingURL,
		TotalItems:   0,
		OrderedItems: []any{},
	}, time.Hour)
}

// ServeNote serves one bookmark as a Note, at the id its activities refer to.
//
// A server that received a Create and later wants to check the object, or that
// saw an Announce of it from somewhere else, fetches this. Without it those
// activities point at a 404 and some implementations drop them.
func (s *Service) ServeNote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		id = strings.TrimPrefix(r.URL.Path, "/ap/bookmarks/")
	}
	if !validBookmarkID(id) {
		s.fail(w, http.StatusNotFound, "no bookmark with id "+id)
		return
	}

	b, err := s.store.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		// A Tombstone would be more informative, but this instance keeps no
		// record of a deleted bookmark, so it cannot honestly claim one ever
		// existed here.
		s.fail(w, http.StatusNotFound, "no bookmark with id "+id)
		return
	}
	if err != nil {
		s.log.Error("could not read a bookmark for federation", "id", id, "error", err)
		s.fail(w, http.StatusInternalServerError, "could not read the bookmark")
		return
	}
	s.writeJSONLD(w, http.StatusOK, s.Note(b, true), 5*time.Minute)
}

// pageNumber reads and bounds a ?page parameter.
func pageNumber(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("page")
	page, err := strconv.Atoi(raw)
	if err != nil || page < 1 {
		return 0, errors.New("page must be a positive whole number")
	}
	// Bounded so a crawler cannot ask for page 10^9 and make this instance
	// compute a vast offset against SQLite.
	if page > 10_000 {
		return 0, errors.New("page is beyond the end of this collection")
	}
	return page, nil
}

// lastPage is the page number holding the oldest items.
func lastPage(total int64, perPage int) int64 {
	if total <= 0 {
		return 1
	}
	return (total + int64(perPage) - 1) / int64(perPage)
}

// validBookmarkID matches the contract's id shape before anything is looked up.
func validBookmarkID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
