package domain

import "errors"

// ErrInvalidState means an operation is not allowed in the task's current state.
var ErrInvalidState = errors.New("operation not allowed in the task's current state")
