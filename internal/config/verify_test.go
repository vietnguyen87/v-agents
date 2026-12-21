package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	load := func(verify string) (Config, error) {
		t.Helper()
		yaml := "workspace:\n  repositories:\n    my-app:\n      verify:\n" + verify
		if err := os.WriteFile(file, []byte(yaml), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}

	cfg, err := load("        command: '  scripts/gate.sh fast '\n")
	if err != nil {
		t.Fatal(err)
	}
	if v := cfg.Workspace.Repositories["my-app"].Verify; v == nil || v.Command != "scripts/gate.sh fast" || v.TimeoutSeconds != DefaultVerifyTimeout {
		t.Fatalf("defaults: %+v", v)
	}
	for _, seconds := range []string{"10", "3600"} {
		cfg, err := load("        command: make test\n        timeout_seconds: " + seconds + "\n")
		if err != nil || cfg.Workspace.Repositories["my-app"].Verify.TimeoutSeconds == 0 {
			t.Errorf("timeout %s: %v", seconds, err)
		}
	}

	for name, verify := range map[string]string{
		"no command":      "        timeout_seconds: 60\n",
		"blank command":   "        command: '   '\n",
		"two lines":       "        command: \"make test\\nmake lint\"\n",
		"too long":        "        command: " + strings.Repeat("x", 201) + "\n",
		"timeout too low": "        command: make test\n        timeout_seconds: 9\n",
		"timeout too big": "        command: make test\n        timeout_seconds: 3601\n",
		"negative":        "        command: make test\n        timeout_seconds: -1\n",
	} {
		if _, err := load(verify); err == nil || !strings.Contains(err.Error(), "workspace.repositories.my-app.verify") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if cfg, err := Load(""); err != nil || len(cfg.Workspace.Repositories) != 0 {
		t.Fatalf("no verify by default: %v %+v", err, cfg.Workspace.Repositories)
	}
}
