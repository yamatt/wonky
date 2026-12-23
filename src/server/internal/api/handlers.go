package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	wonky "github.com/yamatt/wonky"
	"github.com/yamatt/wonky/src/server/internal/activitypub"
	"github.com/yamatt/wonky/src/server/internal/auth"
	"github.com/yamatt/wonky/src/server/internal/config"
	"github.com/yamatt/wonky/src/server/internal/enrich"
	"github.com/yamatt/wonky/src/server/internal/feed"
	"github.com/yamatt/wonky/src/server/internal/store"
)

const (
	defaultLimit = 50
	maxLimit     = 200
	// feedLimit is how many bookmarks /feed.xml and /bookmarks.gmi carry.
	feedLimit = 50
)

// Server implements the generated ServerInterface.
type Server struct {
	cfg      *config.Config
	store    *store.Store
	auth     *auth.Authenticator
	enricher *enrich.Enricher
	// fediverse may be nil, which is how the tests run without a keypair; every
	// use of it goes through the federate helpers below.
	fediverse *activitypub.Service
	log       *slog.Logger
}

var _ ServerInterface = (*Server)(nil)

// NewServer wires the handlers to their dependencies.
func NewServer(cfg *config.Config, st *store.Store, a *auth.Authenticator, e *enrich.Enricher, ap *activitypub.Service, log *slog.Logger) *Server {
	return &Server{cfg: cfg, store: st, auth: a, enricher: e, fediverse: ap, log: log}
}

// ListBookmarks returns a page of bookmarks, newest first.
func (s *Server) ListBookmarks(w http.ResponseWriter, r *http.Request, params ListBookmarksParams) {
	tag, ok := s.tagFilter(w, params.Tag)
	if !ok {
		return
	}

	limit, offset := defaultLimit, 0
	if params.Limit != nil {
		limit = int(*params.Limit)
	}
	if params.Offset != nil {
		offset = int(*params.Offset)
	}
	if limit < 1 || limit > maxLimit {
		s.fail(w, http.StatusBadRequest, "invalid limit", fmt.Sprintf("limit must be between 1 and %d", maxLimit))
		return
	}
	if offset < 0 {
		s.fail(w, http.StatusBadRequest, "invalid offset", "offset must not be negative")
		return
	}

	query := ""
	if params.Q != nil {
		query = strings.TrimSpace(*params.Q)
	}

	items, total, err := s.store.List(r.Context(), store.ListOptions{
		Tag:    tag,
		Query:  query,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		s.internal(w, "listing bookmarks", err)
		return
	}

	page := BookmarkPage{
		Items:  make([]Bookmark, 0, len(items)),
		Total:  total,
		Limit:  int32(limit),
		Offset: int32(offset),
	}
	for _, b := range items {
		converted, err := toAPI(b)
		if err != nil {
			s.internal(w, "reading bookmark metadata", err)
			return
		}
		page.Items = append(page.Items, converted)
	}
	s.writeJSON(w, http.StatusOK, page)
}

// CreateBookmark saves a bookmark and schedules background enrichment.
//
// The id is derived from the URL, so re-posting a URL merges into the existing
// bookmark rather than creating a second one.
func (s *Server) CreateBookmark(w http.ResponseWriter, r *http.Request) {
	var body BookmarkCreate
	if err := decodeJSON(r, &body); err != nil {
		s.fail(w, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}

	normalized, err := store.NormalizeURL(body.Url)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "invalid url", err.Error())
		return
	}

	submitted := map[string]any{}
	putIfSet(submitted, "title", body.Title)
	putIfSet(submitted, "description", body.Description)

	encoded, err := json.Marshal(submitted)
	if err != nil {
		s.internal(w, "encoding metadata", err)
		return
	}

	tags, err := normalizeTags(body.Tags)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "invalid tags", err.Error())
		return
	}

	candidate := store.Bookmark{
		ID:        store.IDForURL(normalized),
		URL:       normalized,
		Notes:     strings.TrimSpace(deref(body.Notes)),
		Tags:      tags,
		Metadata:  encoded,
		CreatedAt: time.Now().UTC(),
	}

	saved, created, err := s.store.Upsert(r.Context(), candidate, func(existing json.RawMessage) (json.RawMessage, error) {
		return mergeMetadata(existing, submitted)
	})
	if err != nil {
		s.internal(w, "saving bookmark", err)
		return
	}

	// Return immediately; the title, description and screenshot arrive later,
	// and so does the broadcast to followers — a federated post is worth
	// sending only once there is something in it besides the URL.
	s.enricher.Enqueue(saved.ID, created)

	converted, err := toAPI(saved)
	if err != nil {
		s.internal(w, "reading bookmark metadata", err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
		w.Header().Set("Location", strings.TrimSuffix(s.cfg.BaseURL, "/")+"/api/bookmarks/"+saved.ID)
	}
	s.writeJSON(w, status, converted)
}

// GetBookmark returns one bookmark.
func (s *Server) GetBookmark(w http.ResponseWriter, r *http.Request, id BookmarkId) {
	b, err := s.store.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found", "no bookmark with id "+id)
		return
	}
	if err != nil {
		s.internal(w, "reading bookmark", err)
		return
	}
	converted, err := toAPI(b)
	if err != nil {
		s.internal(w, "reading bookmark metadata", err)
		return
	}
	s.writeJSON(w, http.StatusOK, converted)
}

// UpdateBookmark edits a bookmark's title, description or notes.
func (s *Server) UpdateBookmark(w http.ResponseWriter, r *http.Request, id BookmarkId) {
	var body BookmarkUpdate
	if err := decodeJSON(r, &body); err != nil {
		s.fail(w, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}

	existing, err := s.store.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found", "no bookmark with id "+id)
		return
	}
	if err != nil {
		s.internal(w, "reading bookmark", err)
		return
	}

	// Unlike create, an explicit empty value here clears the field: that is
	// how the edit form removes a note or the last tag.
	metadataPatch := map[string]any{}
	if body.Title != nil {
		metadataPatch["title"] = *body.Title
	}
	if body.Description != nil {
		metadataPatch["description"] = *body.Description
	}

	patch := store.Patch{}
	if len(metadataPatch) > 0 {
		merged, err := mergeMetadata(existing.Metadata, metadataPatch)
		if err != nil {
			s.internal(w, "merging metadata", err)
			return
		}
		patch.Metadata = merged
	}
	if body.Notes != nil {
		notes := strings.TrimSpace(*body.Notes)
		patch.Notes = &notes
	}
	if body.Tags != nil {
		tags, err := normalizeTags(body.Tags)
		if err != nil {
			s.fail(w, http.StatusBadRequest, "invalid tags", err.Error())
			return
		}
		patch.Tags, patch.SetTags = tags, true
	}

	updated, err := s.store.Update(r.Context(), id, patch)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found", "no bookmark with id "+id)
		return
	}
	if err != nil {
		s.internal(w, "updating bookmark", err)
		return
	}

	// Followers were sent this bookmark as it was; tell them what changed,
	// rather than leaving their copy showing a title or a note that has since
	// been corrected.
	if s.fediverse != nil {
		s.fediverse.AnnounceUpdate(r.Context(), updated)
	}

	converted, err := toAPI(updated)
	if err != nil {
		s.internal(w, "reading bookmark metadata", err)
		return
	}
	s.writeJSON(w, http.StatusOK, converted)
}

// DeleteBookmark removes a bookmark.
func (s *Server) DeleteBookmark(w http.ResponseWriter, r *http.Request, id BookmarkId) {
	err := s.store.Delete(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found", "no bookmark with id "+id)
		return
	}
	if err != nil {
		s.internal(w, "deleting bookmark", err)
		return
	}

	// Retracting matters more than announcing: a bookmark removed here should
	// not go on being shown by every server that received it.
	if s.fediverse != nil {
		s.fediverse.AnnounceDelete(r.Context(), id)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListTags returns the tags in use with their counts, for the filter bar.
func (s *Server) ListTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.store.ListTags(r.Context())
	if err != nil {
		s.internal(w, "listing tags", err)
		return
	}

	out := TagList{Items: make([]TagCount, 0, len(tags))}
	for _, t := range tags {
		out.Items = append(out.Items, TagCount{Tag: t.Tag, Count: t.Count})
	}
	s.writeJSON(w, http.StatusOK, out)
}

// GetFederation reports the instance's fediverse identity, so the interface
// can show the handle to follow and how many already do.
func (s *Server) GetFederation(w http.ResponseWriter, r *http.Request) {
	out := Federation{
		Handle: s.cfg.APHandle(),
		Actor:  s.cfg.APActorID(),
	}
	// A count is not worth failing the request over: an instance that cannot
	// read it can still tell somebody what to follow.
	if n, err := s.store.CountFollowers(r.Context()); err != nil {
		s.log.Error("could not count followers", "error", err)
	} else {
		out.Followers = n
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	s.writeJSON(w, http.StatusOK, out)
}

// GetSite reports what the person running this instance has said it's for.
func (s *Server) GetSite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=60")
	s.writeJSON(w, http.StatusOK, Site{Description: s.cfg.SiteDescription})
}

// GetCurrentUser describes the caller's session.
func (s *Server) GetCurrentUser(w http.ResponseWriter, r *http.Request) {
	// The auth middleware already called SessionFrom for every request, not
	// just writes, and attached the result here: there is nothing left for a
	// second lookup on the same request to find that the first one did not.
	session := auth.FromContext(r.Context())

	out := Session{Authenticated: false}
	if session.Valid() {
		out.Authenticated = true
		out.Sub = &session.Sub
		expires := session.ExpiresAt
		out.ExpiresAt = &expires
		if session.Name != "" {
			name := session.Name
			out.Name = &name
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, out)
}

// Login begins the Pocket ID authorization code flow.
func (s *Server) Login(w http.ResponseWriter, r *http.Request, params LoginParams) {
	next := "/"
	if params.Next != nil {
		next = *params.Next
	}
	s.auth.Login(w, r, next)
}

// AuthCallback completes the flow and issues the session cookie.
func (s *Server) AuthCallback(w http.ResponseWriter, r *http.Request, params AuthCallbackParams) {
	next, err := s.auth.Callback(w, r, deref(params.Code), deref(params.State), deref(params.Error))
	if err != nil {
		s.log.Warn("login failed", "error", err)
		// Send the person back to the SPA with something it can show, rather
		// than stranding them on a bare error page.
		http.Redirect(w, r, "/?auth_error="+urlQueryEscape(err.Error()), http.StatusFound)
		return
	}
	if next == "" {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// Logout clears the session cookie.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	s.auth.ClearSession(w)
	w.WriteHeader(http.StatusNoContent)
}

// GetFeed renders the public RSS feed.
func (s *Server) GetFeed(w http.ResponseWriter, r *http.Request) {
	items, _, err := s.store.List(r.Context(), store.ListOptions{Limit: feedLimit})
	if err != nil {
		s.internal(w, "building feed", err)
		return
	}

	w.Header().Set("Content-Type", feed.ContentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	if err := feed.WriteRSS(w, items, feed.Options{
		Title:   s.cfg.SiteTitle,
		BaseURL: s.cfg.BaseURL,
		Version: s.cfg.Version,
	}); err != nil {
		s.log.Error("writing feed failed", "error", err)
	}
}

// GetGemtext renders the most recent bookmarks as a gemtext page.
func (s *Server) GetGemtext(w http.ResponseWriter, r *http.Request, params GetGemtextParams) {
	tag, ok := s.tagFilter(w, params.Tag)
	if !ok {
		return
	}
	items, _, err := s.store.List(r.Context(), store.ListOptions{Tag: tag, Limit: feedLimit})
	if err != nil {
		s.internal(w, "building gemtext page", err)
		return
	}

	w.Header().Set("Content-Type", feed.GemtextContentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	if err := feed.WriteGemtext(w, items, tag, feed.Options{
		Title:   s.cfg.SiteTitle,
		BaseURL: s.cfg.BaseURL,
		Version: s.cfg.Version,
	}); err != nil {
		s.log.Error("writing gemtext page failed", "error", err)
	}
}

// tagFilter reads an optional ?tag= filter, normalized the same way tags are
// stored, so ?tag=Read+Later finds what was saved as "read-later". It reports
// false, having answered the request, when the tag holds nothing usable.
func (s *Server) tagFilter(w http.ResponseWriter, raw *Tag) (string, bool) {
	if raw == nil {
		return "", true
	}
	tag := store.NormalizeTag(*raw)
	if tag == "" {
		s.fail(w, http.StatusBadRequest, "invalid tag", "that tag contains nothing usable")
		return "", false
	}
	return tag, true
}

// GetOpenapiSpec serves the contract this server was generated from.
func (s *Server) GetOpenapiSpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(wonky.OpenAPISpec)
}

// GetHealth reports whether the service and its database are up.
func (s *Server) GetHealth(w http.ResponseWriter, r *http.Request) {
	version := s.cfg.Version
	out := Health{Status: Ok, Version: &version}
	status := http.StatusOK

	if err := s.store.Ping(r.Context()); err != nil {
		s.log.Error("health check failed", "error", err)
		out.Status = Degraded
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, status, out)
}
