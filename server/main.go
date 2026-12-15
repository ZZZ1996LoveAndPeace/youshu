// Command server is the resident-service form of YouShu: core + MCP + web
// in one binary. Platform packaging (fnOS fpk, Docker, desktop…) wraps this.
//
// Environment:
//
//	YOUSHU_DATA_DIR            data directory (default ./data)
//	YOUSHU_LISTEN              TCP listen address (default 127.0.0.1:18787,
//	                           "off" disables the TCP listener)
//	YOUSHU_SOCKET              Unix socket path for the fnOS unified
//	                           gateway (optional; can coexist with TCP)
//	YOUSHU_GATEWAY_PREFIX      gateway path prefix (default /app/youshu)
//	YOUSHU_ADMIN_PASSWORD      UI password (or YOUSHU_ADMIN_PASSWORD_FILE,
//	                           or first-run setup page)
//	YOUSHU_MASTER_PASSWORD     derive auth-code encryption key from password
//	YOUSHU_MCP_TOKEN_READ / _ORGANIZE / _SEND / _PURGE   optional preset MCP tokens
//	YOUSHU_SYNC_INTERVAL_MIN   sync interval minutes (default 5)
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/youshu/youshu/core"
	"github.com/youshu/youshu/mcp"
	"github.com/youshu/youshu/web"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	dataDir := envOr("YOUSHU_DATA_DIR", "./data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	abs, _ := filepath.Abs(dataDir)
	vault, err := core.OpenVault(dataDir)
	if err != nil {
		log.Fatal(err)
	}
	store, err := core.OpenStore(dataDir, vault)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	svc := core.NewService(store)

	interval := 5 * time.Minute
	if v := os.Getenv("YOUSHU_SYNC_INTERVAL_MIN"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			interval = time.Duration(n) * time.Minute
		}
	}
	go svc.RunSyncLoop(context.Background(), interval)
	go svc.RunBackupLoop(context.Background())

	mux := http.NewServeMux()
	web.NewHandler(svc).Routes(mux)
	mux.Handle("/mcp", mcp.NewHandler(svc))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	// Two possible entries, either or both:
	//   TCP (YOUSHU_LISTEN) — direct LAN access and MCP clients,
	//     protected by the app login / MCP tokens.
	//   Unix socket (YOUSHU_SOCKET) — fnOS unified gateway, which
	//     validates the NAS session and forwards under a path prefix.
	errCh := make(chan error, 2)
	servers := 0
	if socketPath := os.Getenv("YOUSHU_SOCKET"); socketPath != "" {
		prefix := "/" + strings.Trim(envOr("YOUSHU_GATEWAY_PREFIX", "/app/youshu"), "/")
		ln, err := listenUnix(socketPath)
		if err != nil {
			log.Fatalf("gateway socket %s: %v", socketPath, err)
		}
		servers++
		log.Printf("youshu gateway listening on unix:%s prefix=%s data=%s", socketPath, prefix, abs)
		srv := &http.Server{Handler: gatewayHandler(prefix, mux), ReadHeaderTimeout: 10 * time.Second}
		go func() { errCh <- srv.Serve(ln) }()
	}
	if listen := envOr("YOUSHU_LISTEN", "127.0.0.1:18787"); listen != "off" {
		servers++
		log.Printf("youshu listening on http://%s data=%s", listen, abs)
		srv := &http.Server{Addr: listen, Handler: directHandler(mux), ReadHeaderTimeout: 10 * time.Second}
		go func() { errCh <- srv.ListenAndServe() }()
	}
	if servers == 0 {
		log.Fatal("no listener configured: set YOUSHU_LISTEN and/or YOUSHU_SOCKET")
	}
	log.Fatal(<-errCh)
}

// listenUnix binds a Unix socket, removing a stale socket file left
// by a previous run. The socket is group/world accessible so the
// fnOS gateway process (different user) can connect; the app login
// still protects the UI.
func listenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	os.Chmod(path, 0o777)
	return ln, nil
}
