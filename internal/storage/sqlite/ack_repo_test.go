package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAckRepoKeepsTheLatestCursorPerClient(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := NewAckRepo(db)
	ctx := context.Background()
	for _, seq := range []int64{5, 9} {
		if err := r.Save(ctx, "phone", seq); err != nil {
			t.Fatal(err)
		}
	}
	var rows []settingRow
	if err := db.Where("key LIKE ?", "ack:%").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Key != "ack:phone" || rows[0].Value != "9" || rows[0].UpdatedAt.IsZero() {
		t.Fatalf("rows %+v", rows)
	}
}
