package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuardedPathsConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	twenty := "[" + strings.Repeat("'**/*_test.go', ", 19) + "'scripts/run all.sh'"
	for _, value := range []string{"['a/**/[']", "['']", "[null]", "[123]", "null", "gate.sh", twenty + ", extra] ", twenty + "]"} {
		if err := os.WriteFile(file, []byte("workspace:\n  repositories:\n    my-app:\n      guarded_paths: "+value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(file)
		if value == twenty+"]" {
			if err != nil || len(cfg.Workspace.Repositories["my-app"].GuardedPaths) != 20 {
				t.Fatalf("valid list: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "my-app") {
			t.Errorf("%q: %v", value, err)
		}
	}
}
