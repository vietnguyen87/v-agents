package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// MaxRefLength bounds a start point the user types ("Branch from").
const MaxRefLength = 200

// ValidateRef refuses start points git could read as an option or that are not a plain
// revision: empty, too long, starting with '-', or containing spaces or control characters.
func ValidateRef(ref string) error {
	switch {
	case ref == "":
		return errors.New("start point is empty")
	case len(ref) > MaxRefLength:
		return fmt.Errorf("start point is longer than %d characters", MaxRefLength)
	case strings.HasPrefix(ref, "-"):
		return fmt.Errorf("start point %q may not start with '-'", ref)
	case strings.IndexFunc(ref, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return fmt.Errorf("start point %q may not contain spaces or control characters", ref)
	}
	return nil
}
