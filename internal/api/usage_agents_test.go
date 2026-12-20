package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

// stubProvider is an agent that is installed or not, with a fixed version.
type stubProvider struct {
	agent.Provider
	id, version string
	installed   bool
}

func (p stubProvider) ID() string                                    { return p.id }
func (p stubProvider) Capabilities() agent.Capabilities              { return agent.Capabilities{Provider: p.id} }
func (p stubProvider) Detect() (bool, string)                        { return p.installed, p.version }
func (p stubProvider) Usage(agent.UsageSource) (*agent.Usage, error) { return nil, nil }

// GET /usage/agents lists one card per installed agent in registry order, with the period
// asked for ("today" by default); any other period is a 400.
func TestUsageAgentsEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	reg := agent.NewRegistry()
	reg.Register(stubProvider{id: "codex", version: "0.177.3", installed: true})
	reg.Register(stubProvider{id: "claude", version: "2.1.334", installed: true})
	reg.Register(stubProvider{id: "gemini"})
	now := time.Now().UTC()
	seed(t, db, domain.AgentUsage{TaskID: "t1", Provider: "claude", SessionID: "s1", Model: "claude-opus-5-5", OutputTokens: 42,
		Source: "claude transcript", CreatedAt: now, UpdatedAt: now})
	limits := sqlite.NewLimitRepo(db)
	s := &Server{d: Deps{Providers: reg, Usage: usage.NewTracker(sqlite.NewUsageRepo(db), limits, domain.SystemClock)}}
	r := gin.New()
	r.GET("/usage/agents", s.usageAgents)

	get := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage/agents"+q, nil))
		return w
	}
	w := get("")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var resp struct {
		Period string  `json:"period"`
		Since  *string `json:"since"`
		Agents []struct {
			Provider string `json:"provider"`
			Version  string `json:"version"`
			Totals   struct {
				OutputTokens int64 `json:"output_tokens"`
			} `json:"totals"`
			ByModel []struct {
				Model string `json:"model"`
			} `json:"by_model"`
			Limits []any `json:"limits"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Period != "today" || resp.Since == nil || len(resp.Agents) != 2 {
		t.Fatalf("resp = %s", w.Body)
	}
	c, x := resp.Agents[0], resp.Agents[1]
	if c.Provider != "claude" || c.Version != "2.1.334" || c.Totals.OutputTokens != 42 || len(c.ByModel) != 1 || c.ByModel[0].Model != "claude-opus-5-5" {
		t.Errorf("claude card = %+v", c)
	}
	if x.Provider != "codex" || x.Totals.OutputTokens != 0 || x.Limits == nil {
		t.Errorf("codex card = %+v, want zero totals and an empty limit list", x)
	}

	var all map[string]any
	if w := get("?period=all"); w.Code != http.StatusOK {
		t.Fatalf("period=all: %d", w.Code)
	} else if json.Unmarshal(w.Body.Bytes(), &all); all["period"] != "all" || all["since"] != nil {
		t.Errorf("period=all: %s", w.Body)
	}
	if w := get("?period=week"); w.Code != http.StatusBadRequest {
		t.Errorf("period=week: %d, want 400", w.Code)
	}
}
