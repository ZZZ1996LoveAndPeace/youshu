package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		u, ok := gatewayUserFrom(r.Context())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<a href="/">home</a><a href="/?view=unseen">unread</a>`+
			`<form method="post" action="/mark"><input type="hidden" name="back" value="/?id=1"></form>`+
			`<button formaction="/star">s</button><a href="//example.com/x">ext</a>`+
			`<script>var es=new EventSource('/events');fetch('/compose/save');location.href='/drafts';</script>`+
			`<p>path=%s user=%s/%s admin=%v trusted=%v</p>`,
			r.URL.Path, u.ID, u.Name, u.IsAdmin, ok)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "youshu_session", Value: "t", Path: "/", HttpOnly: true})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: counts\ndata: {\"unread\":1}\n\n")
		w.(http.Flusher).Flush()
	})
	return mux
}

func TestGatewayPrefixRewrite(t *testing.T) {
	srv := httptest.NewServer(gatewayHandler("/app/youshu", testMux()))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/app/youshu/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	s := string(body)
	for _, want := range []string{
		`href="/app/youshu/"`, `href="/app/youshu/?view=unseen"`,
		`action="/app/youshu/mark"`, `name="back" value="/app/youshu/?id=1"`,
		`formaction="/app/youshu/star"`, `href="//example.com/x"`,
		`EventSource('/app/youshu/events')`, `fetch('/app/youshu/compose/save')`,
		`location.href='/app/youshu/drafts'`, `path=/ `,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	if strings.Contains(s, `href="/mark"`) || strings.Contains(s, `href="/?`) {
		t.Errorf("unrewritten root URL in %s", s)
	}

	// Bare prefix (no trailing slash) also routes to /.
	resp, err = http.Get(srv.URL + "/app/youshu")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("bare prefix status = %d", resp.StatusCode)
	}

	// Outside the prefix: 404, handler not reached.
	resp, err = http.Get(srv.URL + "/other")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("outside prefix status = %d", resp.StatusCode)
	}
	// Prefix lookalike must not match.
	resp, err = http.Get(srv.URL + "/app/youshu2/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("lookalike prefix status = %d", resp.StatusCode)
	}
}

func TestGatewayRedirectAndCookie(t *testing.T) {
	srv := httptest.NewServer(gatewayHandler("/app/youshu", testMux()))
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(srv.URL + "/app/youshu/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/app/youshu/" {
		t.Errorf("Location = %q", loc)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/app/youshu" {
		t.Errorf("cookie = %+v", cookies)
	}
}

func TestGatewayIdentityTrust(t *testing.T) {
	// Socket/gateway entry: identity recorded.
	srv := httptest.NewServer(gatewayHandler("/app/youshu", testMux()))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/app/youshu/", nil)
	req.Header.Set("X-Trim-Userid", "1000")
	req.Header.Set("X-Trim-Username", "zzz")
	req.Header.Set("X-Trim-Isadmin", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "user=1000/zzz admin=true trusted=true") {
		t.Errorf("gateway identity not recorded: %s", body)
	}

	// Direct TCP entry: spoofed headers stripped, URLs untouched.
	srv2 := httptest.NewServer(directHandler(testMux()))
	defer srv2.Close()
	req, _ = http.NewRequest("GET", srv2.URL+"/", nil)
	req.Header.Set("X-Trim-Userid", "1000")
	req.Header.Set("X-Trim-Username", "zzz")
	req.Header.Set("X-Trim-Isadmin", "true")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	s := string(body)
	if !strings.Contains(s, "trusted=false") || strings.Contains(s, "user=1000") {
		t.Errorf("direct entry trusted spoofed headers: %s", s)
	}
	if !strings.Contains(s, `href="/"`) || strings.Contains(s, "/app/youshu") {
		t.Errorf("direct entry URLs rewritten: %s", s)
	}
}

func TestGatewaySSEStreams(t *testing.T) {
	srv := httptest.NewServer(gatewayHandler("/app/youshu", testMux()))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/app/youshu/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("content type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"unread":1`) {
		t.Errorf("sse body = %s", body)
	}
}

func TestListenUnix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "youshu.sock")
	ln, err := listenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: gatewayHandler("/app/youshu", testMux())}
	go srv.Serve(ln)
	defer srv.Close()

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("unix", path)
		}},
	}
	resp, err := client.Get("http://unix/app/youshu/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `href="/app/youshu/"`) {
		t.Errorf("unix gateway: status=%d body=%s", resp.StatusCode, body)
	}
}
