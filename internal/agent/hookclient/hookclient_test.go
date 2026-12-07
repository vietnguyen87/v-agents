package hookclient

import (
	"encoding/json"
	"testing"
)

func decision(t *testing.T, out []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m["hookSpecificOutput"].(map[string]any)["decision"].(map[string]any)
}

func TestPermissionOutputCarriesUpdatedInputOnAllow(t *testing.T) {
	in := map[string]any{"questions": []any{map[string]any{"question": "Which?"}}, "answers": map[string]any{"Which?": "A"}}
	d := decision(t, PermissionOutput(Decision{Decision: "allow", UpdatedInput: in}))
	if d["behavior"] != "allow" {
		t.Fatalf("behavior = %v", d["behavior"])
	}
	got, ok := d["updatedInput"].(map[string]any)
	if !ok || got["answers"].(map[string]any)["Which?"] != "A" {
		t.Fatalf("updatedInput = %v", d["updatedInput"])
	}
}

func TestPermissionOutputPlainAllowAndDeny(t *testing.T) {
	if d := decision(t, PermissionOutput(Decision{Decision: "allow"})); d["updatedInput"] != nil {
		t.Fatalf("plain allow has updatedInput: %v", d)
	}
	// A deny never carries an input, even if one was set by mistake.
	d := decision(t, PermissionOutput(Decision{Decision: "deny", UpdatedInput: map[string]any{"x": 1}}))
	if d["behavior"] != "deny" || d["updatedInput"] != nil || d["message"] == "" {
		t.Fatalf("deny = %v", d)
	}
	if PermissionOutput(Decision{}) != nil {
		t.Fatal("no decision must print nothing")
	}
}
