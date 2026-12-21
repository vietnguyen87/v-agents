package check

import "testing"

func TestRepositoryRules(t *testing.T) {
	rules := []Rule{{"scripts/gate.sh", KindTest}, {"./tools/check all", KindLint}, {"go", KindBuild}}
	for _, tc := range []struct {
		raw, kind string
		clean     bool
	}{
		{"scripts/gate.sh", KindTest, true},
		{"env CI=yes time -p ./scripts/gate.sh full", KindTest, true},
		{"tools/check all --fix", KindLint, true},
		{"scripts/gate.sh-old", "", false},
		{"tools/check allowed", "", false},
		{"bash scripts/gate.sh", "", false},
		{"scripts/gate.sh | tail", KindTest, false},
		{"echo start && scripts/gate.sh", KindTest, false},
		{"scripts/gate.sh; echo done", KindTest, false},
		{"go test ./...", KindTest, true},
	} {
		m, ok := ClassifyWithRules(tc.raw, rules)
		if ok != (tc.kind != "") || m.Kind != tc.kind || m.Clean != tc.clean {
			t.Errorf("%q: %+v, matched %v", tc.raw, m, ok)
		}
	}
}
