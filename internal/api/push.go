package api

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/notification/webpush"
)

// maxEndpointLen bounds a push endpoint; real ones are a few hundred bytes.
const maxEndpointLen = 2048

// pushBody is the JSON every push route reads; the endpoint is always in the body.
type pushBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	// ApplicationServerKey is the VAPID public key (base64url) the browser subscribed
	// with; a subscription made with another key can never be delivered.
	ApplicationServerKey string `json:"application_server_key"`
}

// bindPush reads a small JSON body and canonicalises the endpoint (lowercase host, no
// default port) so one device is one row. strict applies the push host allowlist; status
// and delete skip it so owners can always look up and remove their rows.
func bindPush(c *gin.Context, strict bool) (pushBody, bool) {
	var req pushBody
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return req, false
	}
	if len(req.Endpoint) > maxEndpointLen {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "push endpoint too long"})
		return req, false
	}
	if strict {
		if err := webpush.AllowedEndpoint(req.Endpoint); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return req, false
		}
	}
	u, err := url.Parse(req.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "push endpoint must be an https URL"})
		return req, false
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	switch {
	case port != "" && port != "443":
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"): // IPv6 literal keeps its brackets
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	req.Endpoint = u.String()
	return req, true
}

// decodeKey accepts base64url with or without padding, as browsers produce it.
func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// pushHost names the push service in audit entries; the endpoint itself is a secret.
func pushHost(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func tokenID(c *gin.Context) string {
	v, _ := c.Get(ctxTokenID)
	id, _ := v.(string)
	return id
}

// pushDisabled answers 409 when the host has not enabled Web Push.
func (s *Server) pushDisabled(c *gin.Context) bool {
	if s.d.Push == nil {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "web push is disabled on this host (notifications.web_push.enabled)",
			"code": "push_disabled"})
		return true
	}
	return false
}

// pushInfo tells the app whether it can subscribe and with which key.
func (s *Server) pushInfo(c *gin.Context) {
	if s.d.Push == nil {
		c.JSON(http.StatusOK, gin.H{"enabled": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": true, "public_key": s.d.Push.PublicKey(), "key_hash": s.d.Push.KeyHash()})
}

// pushStatus reports the caller's own subscription for one endpoint.
func (s *Server) pushStatus(c *gin.Context) {
	req, ok := bindPush(c, false)
	if !ok {
		return
	}
	row, found, err := s.d.PushSubs.Owned(c.Request.Context(), tokenID(c), req.Endpoint)
	if err != nil {
		fail(c, err)
		return
	}
	if !found {
		c.JSON(http.StatusOK, gin.H{"subscribed": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscribed": true, "last_success_at": row.LastSuccessAt, "last_error": row.LastError})
}

func (s *Server) pushSubscribe(c *gin.Context) {
	if s.pushDisabled(c) {
		return
	}
	req, ok := bindPush(c, true)
	if !ok {
		return
	}
	p256dh, err := decodeKey(req.Keys.P256dh)
	if err == nil {
		_, err = ecdh.P256().NewPublicKey(p256dh)
	}
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "keys.p256dh must be an uncompressed P-256 public key"})
		return
	}
	auth, err := decodeKey(req.Keys.Auth)
	if err != nil || len(auth) != 16 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "keys.auth must be 16 bytes"})
		return
	}
	if strings.TrimRight(req.ApplicationServerKey, "=") != s.d.Push.PublicKey() {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "subscribed with another server key: turn alerts on again",
			"code": "key_changed"})
		return
	}
	if err := s.d.PushSubs.Upsert(writeCtx(c), tokenID(c), req.Endpoint, p256dh, auth, s.d.Push.KeyHash()); err != nil {
		fail(c, err)
		return
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "push.subscribe", pushHost(req.Endpoint), "")
	c.JSON(http.StatusOK, gin.H{"subscribed": true})
}

// pushUnsubscribe deletes the caller's own row; it works while push is disabled too.
func (s *Server) pushUnsubscribe(c *gin.Context) {
	req, ok := bindPush(c, false)
	if !ok {
		return
	}
	deleted, err := s.d.PushSubs.DeleteOwned(writeCtx(c), tokenID(c), req.Endpoint)
	if err != nil {
		fail(c, err)
		return
	}
	if deleted {
		s.d.Audit.Record(c.Request.Context(), actor(c), "push.unsubscribe", pushHost(req.Endpoint), "")
	}
	c.JSON(http.StatusOK, gin.H{"deleted": deleted})
}

// pushTest sends one sample alert to the caller's own subscription, without retries.
func (s *Server) pushTest(c *gin.Context) {
	if s.pushDisabled(c) {
		return
	}
	req, ok := bindPush(c, true)
	if !ok {
		return
	}
	sub, found, err := s.d.PushSubs.OwnedSub(c.Request.Context(), tokenID(c), req.Endpoint)
	if err != nil {
		fail(c, err)
		return
	}
	if !found {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "this device is not subscribed"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	err = s.d.Push.Test(ctx, sub)
	detail, msg := "ok", ""
	if err != nil {
		detail, msg = err.Error(), err.Error()
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "push.test", pushHost(req.Endpoint), detail)
	c.JSON(http.StatusOK, gin.H{"ok": err == nil, "error": msg})
}
