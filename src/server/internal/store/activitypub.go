package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrNoKeys is returned when the instance has no actor keypair yet.
var ErrNoKeys = errors.New("no ActivityPub keypair has been generated")

// Follower is a remote actor that follows this instance's bookmark stream.
type Follower struct {
	ActorID string
	// Inbox is the actor's personal inbox, always present.
	Inbox string
	// SharedInbox is the server-wide inbox, where the server has one. Delivery
	// prefers it: one POST then serves every follower on that server.
	SharedInbox string
	CreatedAt   time.Time
}

// DeliveryInbox is where an activity should be POSTed for this follower.
func (f Follower) DeliveryInbox() string {
	if f.SharedInbox != "" {
		return f.SharedInbox
	}
	return f.Inbox
}

// Keys is the instance's actor keypair, in PEM.
type Keys struct {
	PrivatePEM string
	PublicPEM  string
}

// APKeys returns the stored actor keypair, or ErrNoKeys if there is none.
func (s *Store) APKeys(ctx context.Context) (Keys, error) {
	var k Keys
	err := s.db.QueryRowContext(ctx,
		`SELECT private_pem, public_pem FROM ap_keys WHERE id = 1`).
		Scan(&k.PrivatePEM, &k.PublicPEM)
	if errors.Is(err, sql.ErrNoRows) {
		return Keys{}, ErrNoKeys
	}
	if err != nil {
		return Keys{}, fmt.Errorf("reading actor keypair: %w", err)
	}
	return k, nil
}

// SaveAPKeys stores a newly generated keypair, and returns what the instance
// should actually use.
//
// Two processes booting against one database would each generate a keypair and
// race to save it. Whichever lands first wins and the other is told so, rather
// than overwriting: a key already published at /ap/actor and cached by remote
// servers must not be replaced, or every signature made after that point
// verifies against the wrong key.
func (s *Store) SaveAPKeys(ctx context.Context, k Keys) (Keys, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Keys{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ap_keys (id, private_pem, public_pem) VALUES (1, ?, ?)
		 ON CONFLICT (id) DO NOTHING`, k.PrivatePEM, k.PublicPEM); err != nil {
		return Keys{}, fmt.Errorf("saving actor keypair: %w", err)
	}

	var stored Keys
	if err := tx.QueryRowContext(ctx,
		`SELECT private_pem, public_pem FROM ap_keys WHERE id = 1`).
		Scan(&stored.PrivatePEM, &stored.PublicPEM); err != nil {
		return Keys{}, fmt.Errorf("reading actor keypair: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Keys{}, fmt.Errorf("committing actor keypair: %w", err)
	}
	return stored, nil
}

// AddFollower records a remote actor as a follower, updating its inboxes if it
// is already one. Following twice is not an error: servers resend a Follow
// when they did not see the Accept.
func (s *Store) AddFollower(ctx context.Context, f Follower) error {
	var shared any
	if f.SharedInbox != "" {
		shared = f.SharedInbox
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO ap_followers (actor_id, inbox_url, shared_inbox, created_at)
		      VALUES (?, ?, ?, ?)
		 ON CONFLICT (actor_id) DO UPDATE SET
		      inbox_url = excluded.inbox_url,
		      shared_inbox = excluded.shared_inbox`,
		f.ActorID, f.Inbox, shared, formatTime(f.CreatedAt),
	); err != nil {
		return fmt.Errorf("adding follower: %w", err)
	}
	return nil
}

// RemoveFollower drops a follower. Removing one that is not there is not an
// error: an Undo for a Follow that was never accepted is ordinary.
func (s *Store) RemoveFollower(ctx context.Context, actorID string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM ap_followers WHERE actor_id = ?`, actorID); err != nil {
		return fmt.Errorf("removing follower: %w", err)
	}
	return nil
}

// Followers lists the actors following this instance, newest first.
func (s *Store) Followers(ctx context.Context, limit, offset int) ([]Follower, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT actor_id, inbox_url, COALESCE(shared_inbox, ''), created_at
		   FROM ap_followers
		  ORDER BY created_at DESC, actor_id DESC
		  LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("listing followers: %w", err)
	}
	defer rows.Close()

	out := []Follower{}
	for rows.Next() {
		var (
			f         Follower
			createdAt string
		)
		if err := rows.Scan(&f.ActorID, &f.Inbox, &f.SharedInbox, &createdAt); err != nil {
			return nil, fmt.Errorf("reading follower: %w", err)
		}
		if t, err := parseTime(createdAt); err == nil {
			f.CreatedAt = t
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing followers: %w", err)
	}
	return out, nil
}

// CountFollowers returns how many actors follow this instance.
func (s *Store) CountFollowers(ctx context.Context) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM ap_followers`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting followers: %w", err)
	}
	return n, nil
}

// DeliveryTargets returns each distinct inbox one activity has to be POSTed
// to, preferring a server's shared inbox over the personal ones behind it.
//
// De-duplicating here rather than at the caller is what keeps a broadcast to
// two hundred followers on one Mastodon server a single request.
func (s *Store) DeliveryTargets(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT COALESCE(NULLIF(shared_inbox, ''), inbox_url)
		   FROM ap_followers`)
	if err != nil {
		return nil, fmt.Errorf("listing delivery targets: %w", err)
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var inbox string
		if err := rows.Scan(&inbox); err != nil {
			return nil, fmt.Errorf("reading delivery target: %w", err)
		}
		out = append(out, inbox)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing delivery targets: %w", err)
	}
	return out, nil
}
