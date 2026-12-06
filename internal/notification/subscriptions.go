package notification

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
)

// maxSubsPerToken caps the devices one client token may register; registering more
// replaces the oldest (a reinstalled Home Screen app gets a new endpoint).
const maxSubsPerToken = 10

// SubscriptionStore keeps push subscriptions in the database. It implements SubStore.
type SubscriptionStore struct{ db *gorm.DB }

func NewSubscriptionStore(db *gorm.DB) *SubscriptionStore { return &SubscriptionStore{db: db} }

// Upsert stores a subscription for tokenID, taking over an existing row with the same
// endpoint, and drops the token's oldest rows beyond the cap.
func (s *SubscriptionStore) Upsert(tokenID, endpoint string, p256dh, auth []byte, keyHash string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var row storage.PushSubscription
		if err := tx.Where("endpoint = ?", endpoint).Limit(1).Find(&row).Error; err != nil {
			return err
		}
		if row.ID == "" {
			row = storage.PushSubscription{ID: uuid.NewString(), Endpoint: endpoint}
		}
		// created_at is the latest registration, so the cap never evicts a phone that
		// just re-registered.
		row.CreatedAt = time.Now().UTC()
		row.TokenID, row.KeyHash = tokenID, keyHash
		row.P256dh, row.Auth = b64.EncodeToString(p256dh), b64.EncodeToString(auth)
		// A (re-)registration starts with a clean delivery record: an earlier owner's or
		// install's results say nothing about this subscription.
		row.LastSuccessAt, row.LastError, row.LastErrorAt = nil, "", nil
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		var keep []string
		if err := tx.Model(&storage.PushSubscription{}).Where("token_id = ?", tokenID).
			Order("created_at DESC").Order("id DESC").Limit(maxSubsPerToken).Pluck("id", &keep).Error; err != nil {
			return err
		}
		return tx.Where("token_id = ? AND id NOT IN ?", tokenID, keep).Delete(&storage.PushSubscription{}).Error
	})
}

// Prune deletes rows that can never be used again: made with another VAPID key, or
// owned by a revoked (or missing) token.
func (s *SubscriptionStore) Prune(keyHash string) error {
	return s.db.Where("key_hash <> ? OR token_id NOT IN (SELECT id FROM client_tokens WHERE revoked_at IS NULL)", keyHash).
		Delete(&storage.PushSubscription{}).Error
}

// Active prunes unusable rows, then returns the rest with decoded keys.
func (s *SubscriptionStore) Active(keyHash string) ([]Sub, error) {
	if err := s.Prune(keyHash); err != nil {
		return nil, err
	}
	var rows []storage.PushSubscription
	if err := s.db.Where("key_hash = ?", keyHash).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Sub, 0, len(rows))
	for _, r := range rows {
		sub, err := decodeSub(r)
		if err != nil {
			s.Delete(r.ID) // stored keys are validated on the way in; a bad row cannot work
			continue
		}
		out = append(out, sub)
	}
	return out, nil
}

func decodeSub(r storage.PushSubscription) (Sub, error) {
	p, err1 := b64.DecodeString(r.P256dh)
	a, err2 := b64.DecodeString(r.Auth)
	if err := errors.Join(err1, err2); err != nil {
		return Sub{}, err
	}
	return Sub{ID: r.ID, Endpoint: r.Endpoint, P256dh: p, Auth: a}, nil
}

// Owned returns tokenID's row for endpoint, or false when the caller does not own one.
func (s *SubscriptionStore) Owned(tokenID, endpoint string) (storage.PushSubscription, bool, error) {
	var row storage.PushSubscription
	err := s.db.Where("token_id = ? AND endpoint = ?", tokenID, endpoint).Limit(1).Find(&row).Error
	return row, err == nil && row.ID != "", err
}

// OwnedSub is Owned with decoded keys, for sending a test.
func (s *SubscriptionStore) OwnedSub(tokenID, endpoint string) (Sub, bool, error) {
	row, ok, err := s.Owned(tokenID, endpoint)
	if !ok || err != nil {
		return Sub{}, false, err
	}
	sub, err := decodeSub(row)
	return sub, err == nil, err
}

// DeleteOwned removes tokenID's row for endpoint and reports whether one existed.
func (s *SubscriptionStore) DeleteOwned(tokenID, endpoint string) (bool, error) {
	res := s.db.Where("token_id = ? AND endpoint = ?", tokenID, endpoint).Delete(&storage.PushSubscription{})
	return res.RowsAffected > 0, res.Error
}

func (s *SubscriptionStore) Delete(id string) error {
	return s.db.Delete(&storage.PushSubscription{}, "id = ?", id).Error
}

// MarkSuccess records a delivery and clears the last error.
func (s *SubscriptionStore) MarkSuccess(id string) error {
	return s.db.Model(&storage.PushSubscription{}).Where("id = ?", id).
		Updates(map[string]any{"last_success_at": time.Now().UTC(), "last_error": "", "last_error_at": nil}).Error
}

// MarkError records why the last delivery failed (never contains the endpoint).
func (s *SubscriptionStore) MarkError(id, msg string) error {
	return s.db.Model(&storage.PushSubscription{}).Where("id = ?", id).
		Updates(map[string]any{"last_error": msg, "last_error_at": time.Now().UTC()}).Error
}
