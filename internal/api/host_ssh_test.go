package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/config"
)

type fakeHost struct{ fps []string }

func (f fakeHost) SSHHostKeyFingerprints() []string { return f.fps }

type fakeTerminals struct{}

func (fakeTerminals) Available() (bool, string) { return true, "" }
func (fakeTerminals) SocketName() string        { return "pa-test" }

// The SSH endpoint reports the host key fingerprints HostInfo reads, and none without it.
func TestHostSSHReportsTheHostKeyFingerprints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Config{}
	cfg.Terminal.SSHPort = 2222
	get := func(d Deps) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/host/ssh", nil)
		(&Server{d: d}).hostSSH(c)
		var body map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return body
	}
	fp := "256 SHA256:abc root@host (ED25519)"
	body := get(Deps{Config: cfg, Tmux: fakeTerminals{}, Host: fakeHost{[]string{fp}}})
	if fps, _ := body["host_key_fingerprints"].([]any); len(fps) != 1 || fps[0] != fp {
		t.Errorf("fingerprints %v", body["host_key_fingerprints"])
	}
	if body["port"] != float64(2222) || body["tmux_socket"] != "pa-test" {
		t.Errorf("body %v", body)
	}
	if body := get(Deps{Config: cfg, Tmux: fakeTerminals{}}); body["host_key_fingerprints"] != nil {
		t.Errorf("without HostInfo: %v, want null as before", body["host_key_fingerprints"])
	}
}
