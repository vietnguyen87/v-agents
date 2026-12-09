package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// vapidKeySetting is the application_settings key holding the PEM (PKCS#8) VAPID key.
const vapidKeySetting = "push.vapid_private_key"

// VAPIDKeyRepo implements webpush.KeyStore on application_settings.
type VAPIDKeyRepo struct{ db *gorm.DB }

func NewVAPIDKeyRepo(db *gorm.DB) *VAPIDKeyRepo { return &VAPIDKeyRepo{db: db} }

func (r *VAPIDKeyRepo) Get(ctx context.Context) (string, error) {
	var row settingRow
	err := conn(ctx, r.db).Where(&settingRow{Key: vapidKeySetting}).Limit(1).Find(&row).Error
	return row.Value, err
}

// InsertIfAbsent does nothing when a key is already stored, so concurrent first uses
// agree on the first key written.
func (r *VAPIDKeyRepo) InsertIfAbsent(ctx context.Context, pem string) error {
	row := settingRow{Key: vapidKeySetting, Value: pem, UpdatedAt: time.Now().UTC()}
	return conn(ctx, r.db).Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
}
