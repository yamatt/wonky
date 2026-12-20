package activitypub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// deliveryQueueSize bounds how many POSTs may be waiting. Past it, delivery is
// dropped rather than blocking the request that caused it: saving a bookmark
// must not wait on the fediverse.
const deliveryQueueSize = 512

// delivery is one activity bound for one inbox.
type delivery struct {
	inbox    string
	activity Activity
	// describe says what this is, for the log line when it fails. A follower
	// never seeing a bookmark is worth a sentence somebody can act on.
	describe string
}

// workerGroup tracks the delivery workers so shutdown can wait for them.
type workerGroup struct {
	wg        sync.WaitGroup
	startOnce sync.Once
	stopOnce  sync.Once
}

// Start launches the delivery workers. ctx bounds them: cancelling it stops
// them once the POST in flight finishes.
func (s *Service) Start(ctx context.Context, workers int) {
	s.workers.startOnce.Do(func() {
		if workers < 1 {
			workers = 1
		}
		for i := 0; i < workers; i++ {
			s.workers.wg.Add(1)
			go func() {
				defer s.workers.wg.Done()
				for {
					select {
					case <-ctx.Done():
						return
					case d, ok := <-s.deliveries:
						if !ok {
							return
						}
						s.deliver(ctx, d)
					}
				}
			}()
		}
	})
}

// Stop closes the queue and waits for deliveries in flight.
func (s *Service) Stop() {
	s.workers.stopOnce.Do(func() { close(s.deliveries) })
	s.workers.wg.Wait()
}

// enqueue schedules one delivery. It never blocks.
func (s *Service) enqueue(d delivery) {
	defer func() {
		// Enqueueing after Stop would panic on a closed channel. A dropped
		// delivery at shutdown is not worth taking the process down for.
		if r := recover(); r != nil {
			s.log.Debug("delivery queue closed, dropping", "inbox", d.inbox)
		}
	}()

	select {
	case s.deliveries <- d:
	default:
		s.log.Warn("delivery queue is full, dropping",
			"inbox", d.inbox, "activity", d.describe)
	}
}

// Announce broadcasts an activity to every follower, one POST per distinct
// inbox. It returns as soon as the work is queued.
func (s *Service) Announce(ctx context.Context, activity Activity, describe string) {
	targets, err := s.store.DeliveryTargets(ctx)
	if err != nil {
		s.log.Error("could not list delivery targets", "error", err)
		return
	}
	if len(targets) == 0 {
		return
	}

	s.log.Debug("broadcasting", "activity", describe, "inboxes", len(targets))
	for _, inbox := range targets {
		s.enqueue(delivery{inbox: inbox, activity: activity, describe: describe})
	}
}

// AnnounceCreate broadcasts a newly saved bookmark.
func (s *Service) AnnounceCreate(ctx context.Context, b store.Bookmark) {
	s.Announce(ctx, s.CreateActivity(b), "Create of bookmark "+b.ID)
}

// AnnounceUpdate tells followers a bookmark has changed.
func (s *Service) AnnounceUpdate(ctx context.Context, b store.Bookmark) {
	s.Announce(ctx, s.UpdateActivity(b, time.Now().UTC()), "Update of bookmark "+b.ID)
}

// AnnounceDelete retracts a bookmark.
//
// Called with the id rather than the bookmark because by the time this runs
// the row is gone — which is the point: a bookmark removed here should not go
// on being shown by every server that received it.
func (s *Service) AnnounceDelete(ctx context.Context, id string) {
	s.Announce(ctx, s.DeleteActivity(id, time.Now().UTC()), "Delete of bookmark "+id)
}

// deliver POSTs one activity to one inbox.
//
// Fire and forget: one attempt, and a failure is logged rather than retried.
// A follower whose server was unreachable has /ap/outbox and /feed.xml to
// catch up from.
func (s *Service) deliver(ctx context.Context, d delivery) {
	// Detached from the request that caused it, but still bounded: a bookmark
	// save has already returned, and a hanging POST should not outlive the
	// worker.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.EnrichTimeout+10*time.Second)
	defer cancel()

	body, err := json.Marshal(d.activity)
	if err != nil {
		s.log.Error("could not encode an activity for delivery",
			"activity", d.describe, "error", err)
		return
	}

	if err := s.post(ctx, d.inbox, body); err != nil {
		s.log.Warn("delivery failed, not retrying",
			"inbox", d.inbox, "activity", d.describe, "error", err)
		return
	}
	s.log.Debug("delivered", "inbox", d.inbox, "activity", d.describe)
}

// post signs and sends one activity.
func (s *Service) post(ctx context.Context, inbox string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, inbox, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ContentType)
	req.Header.Set("Accept", TypeActivity)
	req.Header.Set("User-Agent", s.userAgent())

	// The body must be exactly the bytes the signature's Digest covers, which
	// is why it is marshalled once and passed through rather than re-encoded.
	if err := s.signer.SignPOST(req, body); err != nil {
		return err
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Drain so the connection can be reused for the next follower on this
	// server, which with a shared inbox is often the very next delivery.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("inbox returned %s", resp.Status)
	}
	return nil
}

// hashID makes a short, stable identifier out of arbitrary text, for activity
// ids that have to be derived from something rather than random.
func hashID(from string) string {
	sum := sha256.Sum256([]byte(from))
	return hex.EncodeToString(sum[:])[:16]
}
