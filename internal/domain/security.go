package domain

import "time"

// ClientToken is a client's access token. Only the hash of the secret is stored.
type ClientToken struct {
	ID         string
	Name       string
	TokenHash  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// AuditLog is one audited action.
type AuditLog struct {
	ID        int64
	Actor     string
	Action    string
	Target    string
	Detail    string
	CreatedAt time.Time
}
