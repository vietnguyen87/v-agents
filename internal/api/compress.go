package api

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// compressible are the response types worth gzipping: JSON and the web client's text files.
var compressible = map[string]bool{
	"application/json":          true,
	"application/manifest+json": true,
	"text/javascript":           true,
	"application/javascript":    true,
	"text/css":                  true,
	"text/html":                 true,
}

var gzipPool = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
	return w
}}

// compress gzips JSON and web client responses for clients that accept it. It decides by
// path and content type only, so nothing is buffered. Left alone: WebSocket upgrades,
// range requests, the provider hooks, and the two responses that mix text an attacker can
// influence with possible secrets (terminal output, task diff), so they never become a
// compression oracle.
func (s *Server) compress(c *gin.Context) {
	r := c.Request
	if r.Method == http.MethodHead || r.Header.Get("Upgrade") != "" || r.Header.Get("Range") != "" || skipCompression(r.URL.Path) {
		c.Next()
		return
	}
	w := &gzipWriter{ResponseWriter: c.Writer, accepts: acceptsGzip(r.Header.Get("Accept-Encoding"))}
	c.Writer = w
	defer w.close()
	c.Next()
}

func skipCompression(path string) bool {
	switch {
	case strings.HasPrefix(path, "/api/v1/hooks/"):
		return true
	case strings.HasPrefix(path, "/api/v1/sessions/"):
		return strings.HasSuffix(path, "/output") || strings.HasSuffix(path, "/stream")
	case strings.HasPrefix(path, "/api/v1/tasks/"):
		return strings.HasSuffix(path, "/diff")
	case path == "/api/v1/events/stream":
		return true
	}
	return false
}

// acceptsGzip reports whether an Accept-Encoding header admits gzip (q=0 refuses it).
func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		k, v, _ := strings.Cut(strings.TrimSpace(params), "=")
		if strings.TrimSpace(k) != "q" {
			return true
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return err == nil && q > 0
	}
	return false
}

// gzipWriter decides on the first body write, when status and content type are known.
type gzipWriter struct {
	gin.ResponseWriter
	accepts bool
	decided bool
	gz      *gzip.Writer
}

func (w *gzipWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	if w.ResponseWriter.Written() {
		return // headers already sent (Flush or WriteHeaderNow first): too late to say gzip
	}
	h := w.Header()
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	if !compressible[ct] || h.Get("Content-Encoding") != "" {
		return
	}
	// Caches must keep the encodings apart; CORS may have set Vary: Origin already.
	h.Add("Vary", "Accept-Encoding")
	switch w.Status() {
	case http.StatusNoContent, http.StatusPartialContent, http.StatusNotModified:
		return
	}
	if !w.accepts {
		return
	}
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	w.gz = gzipPool.Get().(*gzip.Writer)
	w.gz.Reset(w.ResponseWriter)
}

func (w *gzipWriter) Write(b []byte) (int, error) {
	w.decide()
	if w.gz == nil {
		return w.ResponseWriter.Write(b)
	}
	return w.gz.Write(b)
}

func (w *gzipWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// Flush pushes what gzip holds to the client before flushing the connection.
func (w *gzipWriter) Flush() {
	if w.gz != nil {
		w.gz.Flush()
	}
	w.ResponseWriter.Flush()
}

func (w *gzipWriter) close() {
	if w.gz == nil {
		return
	}
	w.gz.Close()
	w.gz.Reset(io.Discard)
	gzipPool.Put(w.gz)
	w.gz = nil
}
