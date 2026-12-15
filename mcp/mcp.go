// Package mcp exposes YouShu core as an MCP (Model Context Protocol)
// streamable-HTTP server with scoped bearer tokens:
//
//	read     – list/search/read
//	organize – read + mark_read/mark_unread + sync
//	send     – organize + (future) send/draft tools
package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/youshu/youshu/core"
)

type Handler struct {
	svc *core.Service
}

func NewHandler(svc *core.Service) *Handler { return &Handler{svc: svc} }

func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// scopeRank orders scopes; a token may use tools at or below its rank.
func scopeRank(scope string) int {
	switch scope {
	case "read":
		return 1
	case "organize":
		return 2
	case "send":
		return 3
	}
	return 0
}

func (h *Handler) authScope(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == "" || token == auth {
		return "", false
	}
	// Env-provided tokens (handy for packaging/first run).
	for env, scope := range map[string]string{
		"YOUSHU_MCP_TOKEN_READ":     "read",
		"YOUSHU_MCP_TOKEN_ORGANIZE": "organize",
		"YOUSHU_MCP_TOKEN_SEND":     "send",
	} {
		if v := os.Getenv(env); v != "" && v == token {
			return scope, true
		}
	}
	scope, ok := h.svc.Store.MCPTokenScope(HashToken(token))
	return scope, ok
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg},
	})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, ok := h.authScope(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPCError(w, nil, -32700, "parse error")
		return
	}
	switch req.Method {
	case "initialize":
		sid := make([]byte, 16)
		rand.Read(sid)
		w.Header().Set("Mcp-Session-Id", hex.EncodeToString(sid))
		writeRPC(w, req.ID, map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "youshu", "version": "0.2.0"},
			"instructions":    "YouShu aggregated mailbox. Tools enforce the token scope (read/organize/send).",
		})
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, req.ID, map[string]any{})
	case "tools/list":
		writeRPC(w, req.ID, map[string]any{"tools": toolList(scope)})
	case "tools/call":
		h.callTool(w, req, scope)
	default:
		writeRPCError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	scope       string
}

func schema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

var tools = []toolDef{
	{"list_accounts", "List configured email accounts with unread counts.", schema(map[string]any{}), "read"},
	{"list_messages", "List messages, newest first. Filter by account_id and unseen_only.", schema(map[string]any{
		"account_id":  prop("integer", "account id, omit for all accounts"),
		"unseen_only": prop("boolean", "only unread messages"),
		"limit":       prop("integer", "max messages (default 50)"),
		"offset":      prop("integer", "pagination offset"),
	}), "read"},
	{"search_messages", "Full-text search across subject, sender and body.", schema(map[string]any{
		"query":       prop("string", "search keywords"),
		"account_id":  prop("integer", "account id, omit for all accounts"),
		"unseen_only": prop("boolean", "only unread messages"),
		"limit":       prop("integer", "max messages (default 50)"),
	}, "query"), "read"},
	{"read_message", "Read one message including body text.", schema(map[string]any{
		"message_id": prop("integer", "message id from list/search"),
	}, "message_id"), "read"},
	{"mark_read", "Mark a message as read; syncs \\Seen back to the mail server.", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), "organize"},
	{"mark_unread", "Mark a message as unread; syncs back to the mail server.", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), "organize"},
	{"sync_account", "Trigger an immediate sync for one account (or all when omitted).", schema(map[string]any{
		"account_id": prop("integer", "account id, omit for all"),
	}), "organize"},
}

func toolList(scope string) []map[string]any {
	var out []map[string]any
	for _, t := range tools {
		if scopeRank(scope) >= scopeRank(t.scope) {
			out = append(out, map[string]any{
				"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
			})
		}
	}
	return out
}

func toolResult(w http.ResponseWriter, id json.RawMessage, payload any, isErr bool) {
	text, _ := json.MarshalIndent(payload, "", "  ")
	writeRPC(w, id, map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(text)}},
		"isError": isErr,
	})
}

func (h *Handler) callTool(w http.ResponseWriter, req rpcRequest, scope string) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeRPCError(w, req.ID, -32602, "invalid params")
		return
	}
	var def *toolDef
	for i := range tools {
		if tools[i].Name == params.Name {
			def = &tools[i]
		}
	}
	if def == nil {
		toolResult(w, req.ID, map[string]any{"error": "unknown tool: " + params.Name}, true)
		return
	}
	if scopeRank(scope) < scopeRank(def.scope) {
		toolResult(w, req.ID, map[string]any{"error": fmt.Sprintf("tool %s requires %s scope, token has %s", def.Name, def.scope, scope)}, true)
		return
	}
	args := params.Arguments
	intArg := func(k string) int64 {
		if v, ok := args[k].(float64); ok {
			return int64(v)
		}
		return 0
	}
	boolArg := func(k string) bool { v, _ := args[k].(bool); return v }
	strArg := func(k string) string { v, _ := args[k].(string); return v }

	fail := func(err error) { toolResult(w, req.ID, map[string]any{"error": err.Error()}, true) }

	switch def.Name {
	case "list_accounts":
		accounts, err := h.svc.Store.ListAccounts()
		if err != nil {
			fail(err)
			return
		}
		type acctOut struct {
			*core.Account
			Unread int `json:"unread_count"`
		}
		out := []acctOut{}
		for _, a := range accounts {
			n, _ := h.svc.Store.UnreadCount(a.ID)
			out = append(out, acctOut{a, n})
		}
		toolResult(w, req.ID, map[string]any{"accounts": out}, false)
	case "list_messages", "search_messages":
		msgs, err := h.svc.Store.ListMessages(core.ListOptions{
			AccountID:  intArg("account_id"),
			UnseenOnly: boolArg("unseen_only"),
			Query:      strArg("query"),
			Limit:      int(intArg("limit")),
			Offset:     int(intArg("offset")),
		})
		if err != nil {
			fail(err)
			return
		}
		if msgs == nil {
			msgs = []*core.Message{}
		}
		toolResult(w, req.ID, map[string]any{"messages": msgs}, false)
	case "read_message":
		m, err := h.svc.Store.GetMessage(intArg("message_id"))
		if err != nil {
			fail(err)
			return
		}
		toolResult(w, req.ID, m, false)
	case "mark_read", "mark_unread":
		if err := h.svc.MarkSeen(intArg("message_id"), def.Name == "mark_read"); err != nil {
			fail(err)
			return
		}
		toolResult(w, req.ID, map[string]any{"ok": true}, false)
	case "sync_account":
		if id := intArg("account_id"); id > 0 {
			if err := h.svc.SyncAccount(id); err != nil {
				fail(err)
				return
			}
		} else {
			accounts, _ := h.svc.Store.ListAccounts()
			for _, a := range accounts {
				h.svc.SyncAccount(a.ID)
			}
		}
		toolResult(w, req.ID, map[string]any{"ok": true}, false)
	}
}
