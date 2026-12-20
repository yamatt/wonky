package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// maxBodyBytes caps a request body. Bookmarks are small; anything larger is a
// mistake or an attack.
const maxBodyBytes = 64 << 10

// toAPI converts a stored bookmark into its wire representation.
func toAPI(b store.Bookmark) (Bookmark, error) {
	tags := make([]Tag, 0, len(b.Tags))
	for _, t := range b.Tags {
		tags = append(tags, t)
	}

	out := Bookmark{
		Id:        b.ID,
		Url:       b.URL,
		Notes:     b.Notes,
		Tags:      tags,
		CreatedAt: b.CreatedAt,
	}
	// Only a search sets this, so it stays absent from every other response.
	if len(b.Snippet) > 0 {
		runs := make([]SnippetRun, 0, len(b.Snippet))
		for _, r := range b.Snippet {
			run := SnippetRun{Text: r.Text}
			if r.Match {
				match := true
				run.Match = &match
			}
			runs = append(runs, run)
		}
		out.Snippet = &runs
	}
	if len(b.Metadata) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(b.Metadata, &out.Metadata); err != nil {
		return Bookmark{}, fmt.Errorf("bookmark %s has unreadable metadata: %w", b.ID, err)
	}
	return out, nil
}

// mergeMetadata applies a patch over an existing metadata document, leaving
// fields the caller did not mention untouched.
func mergeMetadata(existing json.RawMessage, patch map[string]any) (json.RawMessage, error) {
	merged := map[string]any{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &merged); err != nil {
			// Unreadable metadata should not make a bookmark permanently
			// uneditable; start again from the patch.
			merged = map[string]any{}
		}
	}
	for k, v := range patch {
		merged[k] = v
	}
	return json.Marshal(merged)
}

// putIfSet copies a non-empty optional string into a metadata document.
func putIfSet(dst map[string]any, key string, value *string) {
	if value == nil {
		return
	}
	if v := strings.TrimSpace(*value); v != "" {
		dst[key] = v
	}
}

// decodeJSON reads a size-limited JSON body and rejects unknown fields, so a
// client that has drifted from the contract hears about it.
func decodeJSON(r *http.Request, dst any) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt := strings.TrimSpace(strings.Split(ct, ";")[0]); mt != "" && mt != "application/json" {
			return fmt.Errorf("expected application/json, got %s", mt)
		}
	}

	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("could not read JSON body: %w", err)
	}
	return nil
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.log.Error("writing response failed", "error", err)
	}
}

// fail writes an error in the shape the contract defines.
func (s *Server) fail(w http.ResponseWriter, status int, message, detail string) {
	body := Error{Error: message}
	if detail != "" {
		body.Detail = &detail
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.log.Error("writing error response failed", "error", err)
	}
}

// internal logs the cause and tells the client only that something broke.
func (s *Server) internal(w http.ResponseWriter, what string, err error) {
	s.log.Error(what+" failed", "error", err)
	s.fail(w, http.StatusInternalServerError, "internal error", "something went wrong "+what)
}

func deref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func urlQueryEscape(v string) string { return url.QueryEscape(v) }

// maxTags matches the contract's limit on how many tags a bookmark may carry.
const maxTags = 25

// normalizeTags canonicalises submitted tags and enforces the contract's limit.
func normalizeTags(raw *[]Tag) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	tags := store.NormalizeTags(*raw)
	if len(tags) > maxTags {
		return nil, fmt.Errorf("a bookmark may carry at most %d tags, got %d", maxTags, len(tags))
	}
	return tags, nil
}
