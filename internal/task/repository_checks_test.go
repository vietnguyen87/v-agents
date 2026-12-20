package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestRepositoryCheckRuns(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			m, _, _, dir := newCheckManager(t, provider)
			repo, err := wsOf(m).AddRepository(context.Background(), "my-app", dir)
			if err != nil {
				t.Fatal(err)
			}
			m.opt.RepoChecks = map[string][]check.Rule{"my-app": {{Command: "scripts/gate.sh", Kind: "lint"}}}
			if provider == "claude" {
				// A matching working directory alone does not select the repository.
				hook(t, m, provider, "PostToolUse", bash("unscoped", "scripts/gate.sh"))
				if len(checkRows(t, m)) != 0 {
					t.Fatal("recorded an unscoped check")
				}
			}
			worldOf(m).editTask("c", func(task *domain.Task) { task.RepositoryID = repo.ID })
			want := domain.CheckPass
			if provider == "claude" {
				hook(t, m, provider, "PostToolUse", bash("gate", "./scripts/gate.sh fast"))
				hook(t, m, provider, "PostToolUse", bash("pipe", "scripts/gate.sh | tail"))
				rows := checkRows(t, m)
				if len(rows) != 2 || rows[1].Result != domain.CheckUnknown || rows[1].ExitCode != nil {
					t.Fatalf("pipeline: %+v", rows)
				}
			} else {
				want = domain.CheckFail
				home := t.TempDir()
				t.Setenv("CODEX_HOME", home)
				sessions := filepath.Join(home, "sessions")
				if err := os.Mkdir(sessions, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(sessions, "rollout-gate.jsonl")
				line := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"gate","command":["/bin/zsh","-lc","scripts/gate.sh full"],"cwd":%q,"status":"failed","exit_code":1},"completed_at_ms":%d}}`, dir, time.Now().UnixMilli())
				if err := os.WriteFile(path, []byte(line+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				hook(t, m, provider, "Stop", map[string]any{"transcript_path": path})
			}
			rows := checkRows(t, m)
			if len(rows) == 0 || rows[0].Kind != "lint" || rows[0].Result != want {
				t.Fatalf("rows: %+v", rows)
			}
		})
	}
}
