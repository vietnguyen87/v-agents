package sqlite

import (
	"context"
	"strconv"

	"gorm.io/gorm"
)

// AckRepo remembers each client's last acknowledged event cursor in application_settings,
// under the key "ack:<client id>".
type AckRepo struct{ db *gorm.DB }

func NewAckRepo(db *gorm.DB) *AckRepo { return &AckRepo{db: db} }

// Save stores seq as clientID's cursor, replacing an older one. GORM stamps UpdatedAt.
func (r *AckRepo) Save(ctx context.Context, clientID string, seq int64) error {
	return conn(ctx, r.db).Save(&settingRow{Key: "ack:" + clientID, Value: strconv.FormatInt(seq, 10)}).Error
}
