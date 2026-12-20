package activitypub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// inboundActivity is an activity as it arrives. The object is left raw because
// its shape depends entirely on the type: a Follow's object is this instance's
// actor URL, an Undo's is a whole nested activity, a Delete's is either an id
// or a Tombstone.
type inboundActivity struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Actor  json.RawMessage `json:"actor"`
	Object json.RawMessage `json:"object"`
}

// ServeInbox receives activities from other servers.
//
// This is the one endpoint on the instance that acts on an unauthenticated
// request, so the order of what follows is the security model: read a bounded
// body, find out whose key signed it, fetch that key, verify the signature
// over the body, confirm the signer is the actor the activity claims, and only
// then look at what it says.
//
// Everything it handles answers 202 Accepted, including activities it
// deliberately ignores. A 4xx tells the far server to retry or to give up on
// the follow; "received, nothing to do" is the honest answer for a Like
// arriving at a bookmark feed.
func (s *Service) ServeInbox(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxDocumentBytes))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "could not read the request body")
		return
	}

	var activity inboundActivity
	if err := json.Unmarshal(body, &activity); err != nil {
		s.fail(w, http.StatusBadRequest, "the request body is not a JSON activity")
		return
	}
	actorID := actorIDOf(activity.Actor)
	if actorID == "" {
		s.fail(w, http.StatusBadRequest, "the activity names no actor")
		return
	}

	verified, err := s.verifyInbound(r, body, actorID)
	if err != nil {
		// A server deleting itself cannot prove it: its key is already gone,
		// so the fetch that would verify the signature fails by design.
		if activity.Type == "Delete" && s.isSelfDelete(activity, actorID) {
			s.log.Info("accepting an unverifiable self-delete", "actor", actorID, "reason", err)
			if err := s.store.RemoveFollower(r.Context(), actorID); err != nil {
				s.log.Error("could not remove a departing follower", "actor", actorID, "error", err)
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		s.log.Info("rejecting an inbox activity", "type", activity.Type, "actor", actorID, "error", err)
		s.fail(w, http.StatusUnauthorized, "the request signature could not be verified: "+err.Error())
		return
	}

	s.log.Debug("inbox activity",
		"type", activity.Type, "actor", verified.Handle(), "id", activity.ID)

	switch activity.Type {
	case "Follow":
		s.handleFollow(w, r, activity, verified, body)
	case "Undo":
		s.handleUndo(w, r, activity, verified)
	case "Delete":
		// Either a remote actor removing itself, or a post of theirs being
		// removed. Nothing arriving here is stored, so only the first matters.
		if s.isSelfDelete(activity, actorID) {
			if err := s.store.RemoveFollower(r.Context(), actorID); err != nil {
				s.log.Error("could not remove a departing follower", "actor", actorID, "error", err)
			}
		}
		w.WriteHeader(http.StatusAccepted)
	case "Accept", "Reject":
		// Answers to a Follow this instance sent, which it never does.
		w.WriteHeader(http.StatusAccepted)
	default:
		// Create, Announce, Like, Update and everything else: received and
		// deliberately dropped. This instance publishes; it does not read.
		s.log.Debug("ignoring an inbox activity this instance does not consume",
			"type", activity.Type, "actor", verified.Handle())
		w.WriteHeader(http.StatusAccepted)
	}
}

// verifyInbound establishes who really sent a request.
func (s *Service) verifyInbound(r *http.Request, body []byte, claimedActor string) (RemoteActor, error) {
	keyID, err := KeyIDFrom(r)
	if err != nil {
		return RemoteActor{}, err
	}

	actor, key, err := s.remote.Actor(r.Context(), keyID)
	if err != nil {
		return RemoteActor{}, err
	}
	if actor.PublicKey.ID != "" && !sameURL(actor.PublicKey.ID, keyID) {
		return RemoteActor{}, fmt.Errorf(
			"the signature names key %s but actor %s publishes %s", keyID, actor.ID, actor.PublicKey.ID)
	}

	if err := VerifySignature(r, body, key); err != nil {
		// Most often a key this instance cached before the far server rotated
		// it. Dropping it means the next attempt fetches the current one
		// instead of failing the same way until the entry expires.
		s.remote.Forget(keyID)
		return RemoteActor{}, err
	}

	// The signature proves who sent the request. This is what ties that to
	// what the request says: without it, anyone with a valid key of their own
	// could post an activity claiming to be from somebody else, and have it
	// accepted because the signature checked out.
	if !sameURL(actor.ID, claimedActor) {
		return RemoteActor{}, fmt.Errorf(
			"the request is signed by %s but the activity claims to be from %s", actor.ID, claimedActor)
	}
	return actor, nil
}

// handleFollow records a follower and accepts, which is what makes the follow
// appear on their side.
func (s *Service) handleFollow(w http.ResponseWriter, r *http.Request, activity inboundActivity, actor RemoteActor, raw []byte) {
	// The object is who is being followed. One actor lives here, so anything
	// else is a misdelivery and accepting it would claim a follow of somebody
	// this instance cannot speak for.
	target := actorIDOf(activity.Object)
	if !sameURL(target, s.cfg.APActorID()) {
		s.fail(w, http.StatusNotFound, "this server has no actor at "+target)
		return
	}
	if actor.Inbox == "" {
		s.fail(w, http.StatusBadRequest, "actor "+actor.ID+" publishes no inbox to deliver to")
		return
	}

	if err := s.store.AddFollower(r.Context(), store.Follower{
		ActorID:     actor.ID,
		Inbox:       actor.Inbox,
		SharedInbox: actor.Endpoints.SharedInbox,
		CreatedAt:   time.Now().UTC(),
	}); err != nil {
		s.log.Error("could not record a follower", "actor", actor.ID, "error", err)
		s.fail(w, http.StatusInternalServerError, "could not record the follow")
		return
	}
	s.log.Info("new follower", "actor", actor.Handle(), "followers", s.followerCount(r.Context()))

	// Accept before replying, so the acknowledgement is on its way whatever
	// the far server makes of the status code.
	s.acceptFollow(activity, actor, raw)
	w.WriteHeader(http.StatusAccepted)
}

// acceptFollow sends the Accept that completes a follow, in the background:
// the far server is waiting on this request, not on the Accept, and the two
// should not be serialised.
func (s *Service) acceptFollow(activity inboundActivity, actor RemoteActor, raw []byte) {
	// Echo the Follow back whole rather than rebuilding it. A receiving server
	// matches the Accept against the request it sent, and the surest way to
	// describe that request is the document it sent.
	var original any
	if err := json.Unmarshal(raw, &original); err != nil {
		original = activity.ID
	}

	accept := Activity{
		Context: contextURL,
		// Derived from the Follow's own id, so a resent Follow produces an
		// Accept the far server recognises as the same one.
		ID:        s.cfg.BaseURL + "/ap/activities/accept/" + hashID(activity.ID+actor.ID),
		Type:      "Accept",
		Actor:     s.cfg.APActorID(),
		Published: time.Now().UTC().Format(time.RFC3339),
		To:        []string{actor.ID},
		Object:    original,
	}

	inbox := actor.Inbox
	if actor.Endpoints.SharedInbox != "" {
		// An Accept is addressed to one actor, but a shared inbox will route
		// it: using it keeps the connection count down.
		inbox = actor.Endpoints.SharedInbox
	}
	s.enqueue(delivery{inbox: inbox, activity: accept, describe: "Accept of a Follow from " + actor.Handle()})
}

// handleUndo reverses something. The only thing this instance holds that can
// be undone is a follow.
func (s *Service) handleUndo(w http.ResponseWriter, r *http.Request, activity inboundActivity, actor RemoteActor) {
	var nested inboundActivity
	if err := json.Unmarshal(activity.Object, &nested); err != nil {
		// An Undo whose object is a bare id: there is no way to tell what it
		// undoes, so there is nothing to do.
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if !strings.EqualFold(nested.Type, "Follow") {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	// The nested Follow must be the signer's own. Without this, a verified
	// actor could unfollow on somebody else's behalf.
	if nestedActor := actorIDOf(nested.Actor); nestedActor != "" && !sameURL(nestedActor, actor.ID) {
		s.fail(w, http.StatusForbidden, "an actor may only undo its own follow")
		return
	}

	if err := s.store.RemoveFollower(r.Context(), actor.ID); err != nil {
		s.log.Error("could not remove a follower", "actor", actor.ID, "error", err)
		s.fail(w, http.StatusInternalServerError, "could not record the unfollow")
		return
	}
	s.log.Info("follower left", "actor", actor.Handle(), "followers", s.followerCount(r.Context()))
	w.WriteHeader(http.StatusAccepted)
}

// isSelfDelete reports whether a Delete is an actor removing itself, rather
// than removing one of its posts.
func (s *Service) isSelfDelete(activity inboundActivity, actorID string) bool {
	if target := actorIDOf(activity.Object); target != "" {
		return sameURL(target, actorID)
	}
	return false
}

// followerCount is for logging, so a failure is not worth reporting.
func (s *Service) followerCount(ctx context.Context) int64 {
	n, err := s.store.CountFollowers(ctx)
	if err != nil {
		return -1
	}
	return n
}

// actorIDOf reads an id out of an ActivityStreams value, which may be a bare
// URL string, an object with an id, or an array of either. Every one of those
// is in the wild for the same field.
func actorIDOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return strings.TrimSpace(asString)
	}

	var asObject struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &asObject); err == nil && asObject.ID != "" {
		return strings.TrimSpace(asObject.ID)
	}

	var asList []json.RawMessage
	if err := json.Unmarshal(raw, &asList); err == nil && len(asList) > 0 {
		return actorIDOf(asList[0])
	}
	return ""
}
