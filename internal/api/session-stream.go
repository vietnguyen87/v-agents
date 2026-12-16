package api

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"github.com/vietnguyen87/v-agents/internal/config"
)

// Session stream protocol (JSON text frames), GET /api/v1/sessions/{id}/stream:
//
//	client → {"type":"auth","token":"pat_…","lines":1000,"ansi":true}   first frame, within 10 s
//	server → {"type":"hello","version":"…"}                               version: hostd + web app build
//	server → {"type":"screen","from":N,"lines":[…],"live":bool,"alive":bool}
//	server → {"type":"heartbeat"}                                        every heartbeat interval
//	server → {"type":"error","error":"…"}                                then the stream closes
//
// A screen frame is sent on connect and whenever the captured terminal changed. The
// terminal is a list of lines: the client keeps its lines [0, from) and replaces the rest
// with `lines`, so an idle terminal costs nothing and a growing log sends only its tail.
// live is false once the tmux session is gone (the frame then carries its saved output
// and is the last one); alive is false once the agent process has exited.
// Typing stays on the audited POST /sessions/{id}/input.
const (
	sessionStreamTick     = 250 * time.Millisecond // how often hostd looks at the terminal
	sessionStreamLines    = 1000                   // default scrollback, as the polling endpoint's client asks
	sessionStreamMaxLines = 10000                  // same cap as GET /sessions/{id}/output
	aliveCheckEvery       = time.Second            // the agent's process state changes rarely
)

type wsScreen struct {
	Type  string   `json:"type"`
	From  int      `json:"from"`
	Lines []string `json:"lines"`
	Live  bool     `json:"live"`
	Alive bool     `json:"alive"`
}

// screenLines splits captured output into lines, dropping trailing blank lines (the
// web Terminal never showed them).
func screenLines(out string) []string {
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

// screenDelta compares the previous and the current screen. from is the number of
// leading lines they share; tail is everything after them in cur. changed is false when
// the screens are identical.
func screenDelta(prev, cur []string) (from int, tail []string, changed bool) {
	for from < len(prev) && from < len(cur) && prev[from] == cur[from] {
		from++
	}
	return from, cur[from:], from != len(prev) || from != len(cur)
}

func (s *Server) sessionStream(c *gin.Context) {
	ctx := c.Request.Context()
	conn, hello, _, ok := s.wsHandshake(c)
	if !ok {
		return
	}
	defer conn.Close()
	id := c.Param("id")
	lines := hello.Lines
	if lines <= 0 || lines > sessionStreamMaxLines {
		lines = sessionStreamLines
	}

	done := make(chan struct{})
	go func() { // reader: close detection
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	write := func(v any) error {
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}
	if err := write(wsOut{Type: "hello", Version: s.build}); err != nil {
		return
	}

	var (
		prev       []string
		sent       bool
		alive      bool
		aliveAt    time.Time
		prevLive   bool
		prevAlive  bool
		ended      bool // the session is gone: its saved output was sent and cannot change
		tick       = time.NewTicker(sessionStreamTick)
		heartbeat  = time.NewTicker(config.Seconds(max(s.d.Config.Events.HeartbeatIntervalSeconds, 1)))
		sendScreen = func() bool {
			out, live, err := s.d.Tasks.Output(ctx, id, lines, true)
			if err != nil {
				write(wsOut{Type: "error", Error: err.Error()})
				return false
			}
			cur := screenLines(out)
			if live && (time.Since(aliveAt) >= aliveCheckEvery || !sent) {
				if st, err := s.d.Tasks.LiveSession(ctx, id); err == nil {
					alive = st.Alive
				}
				aliveAt = time.Now()
			} else if !live {
				alive = false
			}
			from, tail, changed := screenDelta(prev, cur)
			if sent && !changed && live == prevLive && alive == prevAlive {
				return true
			}
			if err := write(wsScreen{Type: "screen", From: from, Lines: tail, Live: live, Alive: alive}); err != nil {
				return false
			}
			prev, sent, prevLive, prevAlive = cur, true, live, alive
			ended = !live
			return true
		}
	)
	defer tick.Stop()
	defer heartbeat.Stop()

	if !sendScreen() {
		return
	}
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			if !ended && !sendScreen() {
				return
			}
		case <-heartbeat.C:
			now := time.Now().UTC()
			if err := write(wsOut{Type: "heartbeat", Time: &now}); err != nil {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
