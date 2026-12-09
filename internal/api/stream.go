package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"personal-ai-workspace/internal/config"
	"personal-ai-workspace/internal/event"
)

// Stream protocol (JSON text frames):
//
//	client → {"type":"auth","token":"pat_…","since":<last seq>}   first frame, within 10 s
//	server → {"type":"hello","latest_seq":N,"client":"…"}
//	server → {"type":"event","event":{…}}                        missed events first, then live, ascending seq
//	server → {"type":"heartbeat","time":…,"latest_seq":N}         every heartbeat interval
//	client → {"type":"ack","seq":N}                               optional delivery acknowledgement
//
// Clients de-duplicate by seq and keep the highest seq as their reconnect cursor.
type wsIn struct {
	Type  string `json:"type"`
	Token string `json:"token"`
	Since int64  `json:"since"`
	Seq   int64  `json:"seq"`
}

type wsOut struct {
	Type      string     `json:"type"`
	Event     *eventDTO  `json:"event,omitempty"`
	LatestSeq int64      `json:"latest_seq,omitempty"`
	Time      *time.Time `json:"time,omitempty"`
	Client    string     `json:"client,omitempty"`
	Error     string     `json:"error,omitempty"`
}

func (s *Server) stream(c *gin.Context) {
	ctx := c.Request.Context() // stays live until the handler returns, hijacked or not
	up := websocket.Upgrader{
		ReadBufferSize: 4096, WriteBufferSize: 4096,
		CheckOrigin: func(r *http.Request) bool {
			o := r.Header.Get("Origin")
			return o == "" || s.originAllowed(o, r.Host)
		},
	}
	conn, err := up.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(64 * 1024)

	// Authenticate with the first frame.
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello wsIn
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != "auth" {
		conn.WriteJSON(wsOut{Type: "error", Error: "first message must be auth"})
		return
	}
	client, err := s.d.Tokens.Verify(c.Request.Context(), hello.Token, remoteIP(c.Request))
	if err != nil {
		s.auditAuthFailure(c.Request, err)
		conn.WriteJSON(wsOut{Type: "error", Error: "authentication failed"})
		return
	}
	clientName := client.Name + "#" + client.ID[:8]
	conn.SetReadDeadline(time.Time{})

	// Subscribe before replaying so nothing published during replay is lost;
	// duplicates are dropped by seq below.
	sub := s.d.Bus.Subscribe()
	defer s.d.Bus.Unsubscribe(sub)

	done := make(chan struct{})
	go func() { // reader: acks and close detection
		defer close(done)
		for {
			var m wsIn
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type == "ack" && s.d.AckStore != nil && m.Seq > 0 {
				s.d.AckStore(client.ID, m.Seq)
			}
		}
	}()

	write := func(m wsOut) error {
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(m)
	}
	if err := write(wsOut{Type: "hello", LatestSeq: s.d.Bus.LatestSeq(ctx), Client: clientName}); err != nil {
		return
	}
	cursor := hello.Since
	replay := func() bool {
		for {
			evs, err := s.d.Bus.List(ctx, event.Query{SinceSeq: cursor, Limit: 500})
			if err != nil {
				return false
			}
			for i := range evs {
				dto := toEventDTO(evs[i])
				if err := write(wsOut{Type: "event", Event: &dto}); err != nil {
					return false
				}
				cursor = evs[i].Seq
			}
			if len(evs) < 500 {
				return true
			}
		}
	}
	if !replay() {
		return
	}

	hb := time.NewTicker(config.Seconds(max(s.d.Config.Events.HeartbeatIntervalSeconds, 1)))
	defer hb.Stop()
	for {
		select {
		case <-done:
			return
		case ev := <-sub.C:
			if ev.Seq <= cursor {
				continue // already sent during replay
			}
			dto := toEventDTO(ev)
			if err := write(wsOut{Type: "event", Event: &dto}); err != nil {
				return
			}
			cursor = ev.Seq
		case <-sub.Lagged:
			// We fell behind the live feed: resubscribe and catch up from the database.
			s.d.Bus.Unsubscribe(sub)
			sub = s.d.Bus.Subscribe()
			if !replay() {
				return
			}
		case <-hb.C:
			now := time.Now().UTC()
			if err := write(wsOut{Type: "heartbeat", Time: &now, LatestSeq: s.d.Bus.LatestSeq(ctx)}); err != nil {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
