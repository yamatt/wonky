package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

func TestAPKeysStartAbsent(t *testing.T) {
	st := newStore(t)

	if _, err := st.APKeys(t.Context()); !errors.Is(err, store.ErrNoKeys) {
		t.Fatalf("APKeys on a fresh database returned %v, want ErrNoKeys", err)
	}
}

// TestSaveAPKeysKeepsTheFirstOneWritten is the restart and the race at once:
// a key already published at /ap/actor and cached by remote servers must not
// be replaced, or every signature made afterwards verifies against the wrong
// key.
func TestSaveAPKeysKeepsTheFirstOneWritten(t *testing.T) {
	st := newStore(t)

	first := store.Keys{PrivatePEM: "private-one", PublicPEM: "public-one"}
	saved, err := st.SaveAPKeys(t.Context(), first)
	if err != nil {
		t.Fatalf("saving keys: %v", err)
	}
	if saved != first {
		t.Fatalf("SaveAPKeys returned %+v, want the keys it was given", saved)
	}

	second := store.Keys{PrivatePEM: "private-two", PublicPEM: "public-two"}
	saved, err = st.SaveAPKeys(t.Context(), second)
	if err != nil {
		t.Fatalf("saving a second keypair: %v", err)
	}
	if saved != first {
		t.Fatalf("SaveAPKeys returned %+v, want the keypair already stored", saved)
	}

	stored, err := st.APKeys(t.Context())
	if err != nil {
		t.Fatalf("reading keys back: %v", err)
	}
	if stored != first {
		t.Fatalf("the stored keypair is %+v, want the first one written", stored)
	}
}

func TestFollowersRoundTrip(t *testing.T) {
	st := newStore(t)
	now := time.Now().UTC()

	followers := []store.Follower{
		{
			ActorID:     "https://mastodon.example/users/a",
			Inbox:       "https://mastodon.example/users/a/inbox",
			SharedInbox: "https://mastodon.example/inbox",
			CreatedAt:   now.Add(-2 * time.Hour),
		},
		{
			ActorID:   "https://gotosocial.example/users/b",
			Inbox:     "https://gotosocial.example/users/b/inbox",
			CreatedAt: now.Add(-time.Hour),
		},
	}
	for _, f := range followers {
		if err := st.AddFollower(t.Context(), f); err != nil {
			t.Fatalf("adding %s: %v", f.ActorID, err)
		}
	}

	n, err := st.CountFollowers(t.Context())
	if err != nil {
		t.Fatalf("counting followers: %v", err)
	}
	if n != 2 {
		t.Fatalf("counted %d followers, want 2", n)
	}

	got, err := st.Followers(t.Context(), 10, 0)
	if err != nil {
		t.Fatalf("listing followers: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d followers, want 2", len(got))
	}
	// Newest first, like everything else in this store.
	if got[0].ActorID != followers[1].ActorID {
		t.Errorf("first follower is %s, want the most recent %s", got[0].ActorID, followers[1].ActorID)
	}
	if got[0].SharedInbox != "" {
		t.Errorf("a follower with no shared inbox reads back %q", got[0].SharedInbox)
	}
	if got[1].SharedInbox != followers[0].SharedInbox {
		t.Errorf("shared inbox is %q, want %q", got[1].SharedInbox, followers[0].SharedInbox)
	}
}

func TestDeliveryInboxPrefersTheSharedOne(t *testing.T) {
	personal := store.Follower{
		ActorID: "https://example.test/users/a",
		Inbox:   "https://example.test/users/a/inbox",
	}
	if got := personal.DeliveryInbox(); got != personal.Inbox {
		t.Errorf("DeliveryInbox() = %q, want the personal inbox", got)
	}

	shared := personal
	shared.SharedInbox = "https://example.test/inbox"
	if got := shared.DeliveryInbox(); got != shared.SharedInbox {
		t.Errorf("DeliveryInbox() = %q, want the shared inbox", got)
	}
}

// TestFollowingTwiceUpdatesRatherThanDuplicates: servers resend a Follow when
// they did not see the Accept, and an actor that moved inbox should be
// followed at the new one.
func TestFollowingTwiceUpdatesRatherThanDuplicates(t *testing.T) {
	st := newStore(t)

	f := store.Follower{
		ActorID:   "https://example.test/users/a",
		Inbox:     "https://example.test/users/a/inbox",
		CreatedAt: time.Now().UTC(),
	}
	if err := st.AddFollower(t.Context(), f); err != nil {
		t.Fatalf("adding follower: %v", err)
	}

	moved := f
	moved.Inbox = "https://example.test/users/a/inbox2"
	moved.SharedInbox = "https://example.test/inbox"
	if err := st.AddFollower(t.Context(), moved); err != nil {
		t.Fatalf("re-adding follower: %v", err)
	}

	n, err := st.CountFollowers(t.Context())
	if err != nil {
		t.Fatalf("counting followers: %v", err)
	}
	if n != 1 {
		t.Fatalf("counted %d followers after two Follows from one actor, want 1", n)
	}

	got, err := st.Followers(t.Context(), 10, 0)
	if err != nil {
		t.Fatalf("listing followers: %v", err)
	}
	if got[0].Inbox != moved.Inbox {
		t.Errorf("inbox is %q, want the updated %q", got[0].Inbox, moved.Inbox)
	}
	if got[0].SharedInbox != moved.SharedInbox {
		t.Errorf("shared inbox is %q, want the updated %q", got[0].SharedInbox, moved.SharedInbox)
	}
}

func TestRemoveFollowerIsForgiving(t *testing.T) {
	st := newStore(t)

	// An Undo for a Follow that was never recorded is ordinary, not an error.
	if err := st.RemoveFollower(t.Context(), "https://example.test/users/nobody"); err != nil {
		t.Fatalf("removing an unknown follower returned %v", err)
	}

	f := store.Follower{
		ActorID:   "https://example.test/users/a",
		Inbox:     "https://example.test/users/a/inbox",
		CreatedAt: time.Now().UTC(),
	}
	if err := st.AddFollower(t.Context(), f); err != nil {
		t.Fatalf("adding follower: %v", err)
	}
	if err := st.RemoveFollower(t.Context(), f.ActorID); err != nil {
		t.Fatalf("removing follower: %v", err)
	}

	n, err := st.CountFollowers(t.Context())
	if err != nil {
		t.Fatalf("counting followers: %v", err)
	}
	if n != 0 {
		t.Fatalf("counted %d followers after removing the only one", n)
	}
}

// TestDeliveryTargetsCollapsesSharedInboxes is what keeps a broadcast to a
// crowd on one server a single request.
func TestDeliveryTargetsCollapsesSharedInboxes(t *testing.T) {
	st := newStore(t)
	now := time.Now().UTC()

	for _, f := range []store.Follower{
		{
			ActorID:     "https://mastodon.example/users/a",
			Inbox:       "https://mastodon.example/users/a/inbox",
			SharedInbox: "https://mastodon.example/inbox",
			CreatedAt:   now,
		},
		{
			ActorID:     "https://mastodon.example/users/b",
			Inbox:       "https://mastodon.example/users/b/inbox",
			SharedInbox: "https://mastodon.example/inbox",
			CreatedAt:   now,
		},
		{
			ActorID:   "https://small.example/users/c",
			Inbox:     "https://small.example/users/c/inbox",
			CreatedAt: now,
		},
	} {
		if err := st.AddFollower(t.Context(), f); err != nil {
			t.Fatalf("adding %s: %v", f.ActorID, err)
		}
	}

	targets, err := st.DeliveryTargets(t.Context())
	if err != nil {
		t.Fatalf("listing delivery targets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("got %d targets for three followers across two servers, want 2: %v", len(targets), targets)
	}

	seen := map[string]bool{}
	for _, target := range targets {
		seen[target] = true
	}
	for _, want := range []string{
		"https://mastodon.example/inbox",
		"https://small.example/users/c/inbox",
	} {
		if !seen[want] {
			t.Errorf("delivery targets do not include %q: %v", want, targets)
		}
	}
}
