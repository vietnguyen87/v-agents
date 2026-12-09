package domain

import "time"

// CommandHistory is one executed (or refused) phone command.
type CommandHistory struct {
	ID        int64
	Input     string
	Command   string
	Args      string
	Status    string
	Result    string
	CreatedAt time.Time
}

// ApplicationSetting is a stored key/value setting.
type ApplicationSetting struct {
	Key       string
	Value     string
	UpdatedAt time.Time
}
