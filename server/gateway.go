package main

// fnOS unified-gateway support.
//
// On fnOS the app can register a gateway entry (app/ui/config:
// type=iframe, gatewayPrefix=/app/youshu, gatewaySocket=youshu.sock).
// fnOS then validates the NAS session and forwards requests to the
// app's Unix socket, adding X-Trim-Userid / X-Trim-Username /
// X-Trim-Isadmin headers. The forwarded path keeps the gateway
// prefix, so this layer strips it before routing and rewrites
// root-absolute URLs in HTML responses, redirect Locations and the
// session cookie path back under the prefix — the web UI itself
// stays prefix-agnostic and direct TCP access is unaffected.
//
// Trust boundary: X-Trim-* headers are only honoured on the Unix
// socket listener (reachable only through fnOS). The TCP listener
// strips them, so a LAN client cannot spoof a gateway identity.
// The app's own login password is still required on both entries;
// the gateway identity is recorded in the request context for
// future use, never as an auth bypass.

import (
	"bytes"
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// gatewayUser is the fnOS identity forwarded by the unified gateway.
type gatewayUser struct {
	ID      string
	Name    string
	IsAdmin bool
}

type gatewayCtxKey struct{}

// gatewayUserFrom returns the gateway identity, if the request came
// through the trusted Unix-socket gateway entry.
func gatewayUserFrom(ctx context.Context) (gatewayUser, bool) {
	u, ok := ctx.Value(gatewayCtxKey{}).(gatewayUser)
	return u, ok
}

var trimHeaders = []string{"X-Trim-Userid", "X-Trim-Username", "X-Trim-Isadmin"}

// directHandler wraps the TCP listener: gateway identity headers
// from untrusted clients are dropped.
func directHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range trimHeaders {
			r.Header.Del(h)
		}
		next.ServeHTTP(w, r)
	})
}

// gatewayHandler wraps the Unix-socket listener. prefix is the
// registered gateway path (e.g. /app/youshu, no trailing slash).
func gatewayHandler(prefix string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != prefix && !strings.HasPrefix(p, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(context.WithValue(r.Context(), gatewayCtxKey{}, gatewayUser{
			ID:      r.Header.Get("X-Trim-Userid"),
			Name:    r.Header.Get("X-Trim-Username"),
			IsAdmin: strings.EqualFold(r.Header.Get("X-Trim-Isadmin"), "true"),
		}))
		r2.URL.Path = strings.TrimPrefix(p, prefix)
		if r2.URL.Path == "" {
			r2.URL.Path = "/"
		}
		r2.URL.RawPath = ""
		gw := &gatewayResponseWriter{ResponseWriter: w, prefix: prefix}
		next.ServeHTTP(gw, r2)
		gw.finish()
	})
}

// gatewayResponseWriter rewrites root-absolute URLs in redirect
// Locations, cookie paths and HTML bodies so they stay under the
// gateway prefix. Non-HTML bodies (SSE, downloads, JSON) stream
// through untouched.
type gatewayResponseWriter struct {
	http.ResponseWriter
	prefix      string
	status      int
	wroteHeader bool
	buffering   bool
	buf         bytes.Buffer
}

func (g *gatewayResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.status = status
	h := g.Header()
	if loc := h.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") &&
		loc != g.prefix && !strings.HasPrefix(loc, g.prefix+"/") {
		h.Set("Location", g.prefix+loc)
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, c := range cookies {
			h.Add("Set-Cookie", rewriteCookiePath(c, g.prefix))
		}
	}
	ct := h.Get("Content-Type")
	g.buffering = strings.HasPrefix(ct, "text/html")
	if g.buffering {
		// Length changes after rewriting; drop stale headers and
		// defer the real WriteHeader until Flush.
		h.Del("Content-Length")
		return
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gatewayResponseWriter) Write(b []byte) (int, error) {
	if !g.wroteHeader {
		// Mirror net/http: sniff content type from the first chunk.
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.buffering {
		return g.buf.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

// Flush implements http.Flusher. Buffered HTML is rewritten and sent
// on the first Flush (handlers that render a page then return rely
// on finish() below); streaming responses flush straight through.
func (g *gatewayResponseWriter) Flush() {
	if g.buffering {
		g.finish()
		return
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// finish sends a buffered HTML body after URL rewriting. Called by
// gatewayHandler's caller wrapper via serveGateway.
func (g *gatewayResponseWriter) finish() {
	if !g.wroteHeader {
		g.ResponseWriter.WriteHeader(http.StatusOK)
		return
	}
	if !g.buffering {
		return
	}
	g.buffering = false
	body := rewriteHTMLURLs(g.buf.Bytes(), g.prefix)
	g.Header().Set("Content-Length", strconv.Itoa(len(body)))
	g.ResponseWriter.WriteHeader(g.status)
	g.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach the underlying writer
// (deadlines, hijack) where supported.
func (g *gatewayResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func rewriteCookiePath(cookie, prefix string) string {
	parts := strings.Split(cookie, ";")
	for i, p := range parts {
		t := strings.TrimSpace(p)
		if strings.EqualFold(t, "Path=/") {
			parts[i] = " Path=" + prefix
		}
	}
	return strings.Join(parts, ";")
}

var (
	// href="/…", action='/…', formaction="/…", src="/…" (not "//host";
	// leading boundary excludes JS location.href=, handled below)
	reAttrURL = regexp.MustCompile(`(?i)(^|[\s<])(href|action|formaction|src)=(["'])/(?:([^/])|$)`)
	// hidden redirect-back fields rendered with root-absolute values
	reBackURL = regexp.MustCompile(`(?i)(name="back" value=")/(?:([^/])|$)`)
	// fetch('/…'), EventSource('/…'), location.href='/…'
	reJSURL = regexp.MustCompile(`\b(fetch|EventSource)\((["'])/(?:([^/])|$)`)
	reLocJS = regexp.MustCompile(`\b(location\.href\s*=\s*)(["'])/(?:([^/])|$)`)
)

func rewriteHTMLURLs(body []byte, prefix string) []byte {
	body = reAttrURL.ReplaceAll(body, []byte(`$1$2=$3`+prefix+`/$4`))
	body = reBackURL.ReplaceAll(body, []byte(`$1`+prefix+`/$2`))
	body = reJSURL.ReplaceAll(body, []byte(`$1($2`+prefix+`/$3`))
	body = reLocJS.ReplaceAll(body, []byte(`$1$2`+prefix+`/$3`))
	return body
}
