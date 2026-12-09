package domain

import (
	"strings"
	"testing"
)

func TestValidateRef(t *testing.T) {
	for _, ok := range []string{"origin/master", "feat/x", "v1.2", "abc1234", "HEAD~1"} {
		if err := ValidateRef(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "--upload-pack=evil", "a b", "a\tb", "a\nb", strings.Repeat("a", MaxRefLength+1)} {
		if ValidateRef(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
