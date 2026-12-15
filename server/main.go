// Command server is the resident-service form of YouShu: core + MCP + web
// in one binary. Platform packaging (fnOS fpk, Docker, desktop…) wraps this.
//
// Environment:
//
//	YOUSHU_DATA_DIR            data directory (default ./data)
//	YOUSHU_LISTEN              listen address (default 127.0.0.1:18787)
//	YOUSHU_ADMIN_PASSWORD      UI password (or YOUSHU_ADMIN_PASSWORD_FILE,
//	                           or first-run setup page)
//	YOUSHU_MASTER_PASSWORD     derive auth-code encryption key from password
//	YOUSHU_MCP_TOKEN_READ / _ORGANIZE / _SEND / _PURGE   optional preset MCP tokens
//	YOUSHU_SYNC_INTERVAL_MIN   sync interval minutes (default 5)
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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

	listen := envOr("YOUSHU_LISTEN", "127.0.0.1:18787")
	log.Printf("youshu listening on http://%s data=%s", listen, abs)
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
