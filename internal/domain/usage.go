package domain

import "time"

// AgentUsage is the provider-reported token use and cost of one agent session.
type AgentUsage struct {
	ID                  int64
	TaskID              string
	Provider            string
	SessionID           string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	CostUSD             *float64
	Source              string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}
