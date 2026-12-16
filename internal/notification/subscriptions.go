package notification

import (
	"context"
	"encoding/base64"
	"errors"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// maxSubsPerToken caps the devices one client token may register; registering more
// replaces the oldest (a reinstalled Home Screen app gets a new endpoint).
const maxSubsPerToken = 10

// b64 encodes subscription keys as stored and as the browser sends them.
var b64 = base64.RawURLEncoding

// Sub is one device's push subscription, keys already decoded.
type Sub struct {
	ID       string
	Endpoint string // capability URL: never logged, never returned in errors
	P256dh   []byte // 65-byte uncompressed P-256 point
	Auth     []byte // 16-byte auth secret
}

// Subscriptions holds the rules for Web Push subscriptions: who owns an endpoint, how many
// devices a token keeps, and which rows can still be used.
type Subscriptions struct {
	repo SubscriptionRepository
	tx   domain.TxRunner
	now  domain.Clock
}

func NewSubscriptions(repo SubscriptionRepository, tx domain.TxRunner, now domain.Clock) *Subscriptions {
	return &Subscriptions{repo: repo, tx: tx, now: now}
}

// Upsert stores a subscription for tokenID, taking over an existing row with the same
// endpoint, and drops the token's oldest rows beyond the cap.
func (s *Subscriptions) Upsert(ctx context.Context, tokenID, endpoint string, p256dh, auth []byte, keyHash string) error {
	return s.tx.WithinTx(ctx, func(ctx context.Context) error {
		row, found, err := s.repo.ByEndpoint(ctx, endpoint)
		if err != nil {
			return err
		}
		if !found {
			row = domain.PushSubscription{ID: uuid.NewString(), Endpoint: endpoint}
		}
		// created_at is the latest registration, so the cap never evicts a phone that
		// just re-registered.
		row.CreatedAt = s.now()
		row.TokenID, row.KeyHash = tokenID, keyHash
		row.P256dh, row.Auth = b64.EncodeToString(p256dh), b64.EncodeToString(auth)
		// A (re-)registration starts with a clean delivery record: an earlier owner's or
		// install's results say nothing about this subscription.
		row.LastSuccessAt, row.LastError, row.LastErrorAt = nil, "", nil
		if err := s.repo.Save(ctx, row); err != nil {
			return err
		}
		return s.repo.KeepNewest(ctx, tokenID, maxSubsPerToken)
	})
}

// Prune deletes rows that can never be used again: made with another VAPID key, or
// owned by a revoked (or missing) token.
func (s *Subscriptions) Prune(ctx context.Context, keyHash string) error {
	return s.repo.DeleteUnusable(ctx, keyHash)
}

// Active prunes unusable rows, then returns the rest with decoded keys.
func (s *Subscriptions) Active(ctx context.Context, keyHash string) ([]Sub, error) {
	if err := s.Prune(ctx, keyHash); err != nil {
		return nil, err
	}
	rows, err := s.repo.WithKey(ctx, keyHash)
	if err != nil {
		return nil, err
	}
	out := make([]Sub, 0, len(rows))
	for _, r := range rows {
		sub, err := decodeSub(r)
		if err != nil {
			s.repo.Delete(ctx, r.ID) // stored keys are validated on the way in; a bad row cannot work
			continue
		}
		out = append(out, sub)
	}
	return out, nil
}

func decodeSub(r domain.PushSubscription) (Sub, error) {
	p, err1 := b64.DecodeString(r.P256dh)
	a, err2 := b64.DecodeString(r.Auth)
	if err := errors.Join(err1, err2); err != nil {
		return Sub{}, err
	}
	return Sub{ID: r.ID, Endpoint: r.Endpoint, P256dh: p, Auth: a}, nil
}

// Owned returns tokenID's row for endpoint, or false when the caller does not own one.
func (s *Subscriptions) Owned(ctx context.Context, tokenID, endpoint string) (domain.PushSubscription, bool, error) {
	return s.repo.Owned(ctx, tokenID, endpoint)
}

// OwnedSub is Owned with decoded keys, for sending a test.
func (s *Subscriptions) OwnedSub(ctx context.Context, tokenID, endpoint string) (Sub, bool, error) {
	row, ok, err := s.Owned(ctx, tokenID, endpoint)
	if !ok || err != nil {
		return Sub{}, false, err
	}
	sub, err := decodeSub(row)
	return sub, err == nil, err
}

// DeleteOwned removes tokenID's row for endpoint and reports whether one existed.
func (s *Subscriptions) DeleteOwned(ctx context.Context, tokenID, endpoint string) (bool, error) {
	return s.repo.DeleteOwned(ctx, tokenID, endpoint)
}

func (s *Subscriptions) Delete(ctx context.Context, id string) error { return s.repo.Delete(ctx, id) }

// MarkSuccess records a delivery and clears the last error.
func (s *Subscriptions) MarkSuccess(ctx context.Context, id string) error {
	return s.repo.RecordSuccess(ctx, id, s.now())
}

// MarkError records why the last delivery failed (never contains the endpoint).
func (s *Subscriptions) MarkError(ctx context.Context, id, msg string) error {
	return s.repo.RecordError(ctx, id, msg, s.now())
}
