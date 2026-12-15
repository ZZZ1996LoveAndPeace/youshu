// Package mcp exposes YouShu core as an MCP (Model Context Protocol)
// streamable-HTTP server with permission-scoped bearer tokens:
//
//	mail:read     – list/search/read, folders, attachments
//	mail:organize – mark/star/move/archive/delete-to-trash + sync + drafts
//	mail:send     – send_mail/send_draft direct sending, high risk
//	mail:purge    – purge_message permanent expunge, irreversible;
//	                deliberately not implied by mail:send
//	contacts:read – list/search the address book; never implied by
//	                mail permissions or legacy scopes
//
// AI sending defaults to draft-then-human-approval: create_draft only
// needs mail:organize and lands in the UI draft box; direct sending
// requires the explicit mail:send permission.
//
// Legacy read/organize/send scopes map onto these permissions.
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

// authPermissions resolves the bearer token to its permission set.
func (h *Handler) authPermissions(r *http.Request) (map[string]bool, bool) {
	auth := r.Header.Get("Authorization")
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == "" || token == auth {
		return nil, false
	}
	// Env-provided tokens (handy for packaging/first run).
	for env, scope := range map[string]string{
		"YOUSHU_MCP_TOKEN_READ":     "read",
		"YOUSHU_MCP_TOKEN_ORGANIZE": "organize",
		"YOUSHU_MCP_TOKEN_SEND":     "send",
		"YOUSHU_MCP_TOKEN_PURGE":    "purge",
	} {
		if v := os.Getenv(env); v != "" && v == token {
			return permSet(core.ScopePermissions(scope)), true
		}
	}
	if v := os.Getenv("YOUSHU_MCP_TOKEN_CONTACTS"); v != "" && v == token {
		return permSet([]string{core.PermContactsRead}), true
	}
	perms, ok := h.svc.Store.MCPTokenPermissions(HashToken(token))
	if !ok {
		return nil, false
	}
	return permSet(perms), true
}

func permSet(perms []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		out[p] = true
	}
	return out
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
	if h.svc.Store.GetSettingDefault("mcp_enabled", "1") != "1" {
		http.Error(w, "mcp disabled in settings", http.StatusServiceUnavailable)
		return
	}
	perms, ok := h.authPermissions(r)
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
			"serverInfo":      map[string]any{"name": "youshu", "version": core.Version},
			"instructions":    "YouShu aggregated mailbox. Tools enforce token permissions (mail:read / mail:organize / mail:send / mail:purge / contacts:read). Rules auto-classify new INBOX mail; delete_rule permanently removes a rule definition (already-classified mail is unaffected) — confirm with the user before calling it. Delete moves to trash; purge is permanent and needs mail:purge. IMAP accounts sync in real time via IDLE when enabled; POP3 accounts have local-only read/star/move/delete state (no server sync) — results note this.",
		})
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, req.ID, map[string]any{})
	case "tools/list":
		writeRPC(w, req.ID, map[string]any{"tools": toolList(perms)})
	case "tools/call":
		h.callTool(w, req, perms)
	default:
		writeRPCError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	perm        string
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
	{"list_accounts", "List configured email accounts with unread counts, protocol (imap/pop3), IDLE/sync status and last new-mail time. POP3 accounts: organize state is local-only.", schema(map[string]any{}), core.PermMailRead},
	{"list_messages", "List messages, newest first. Defaults to INBOX across accounts; pass folder (raw name from list_folders, needs account_id) for a specific folder, flagged_only for starred across folders.", schema(map[string]any{
		"account_id":   prop("integer", "account id, omit for all accounts"),
		"folder":       prop("string", "raw folder name (see list_folders); requires account_id"),
		"unseen_only":  prop("boolean", "only unread messages"),
		"flagged_only": prop("boolean", "only starred messages"),
		"limit":        prop("integer", "max messages (default 50)"),
		"offset":       prop("integer", "pagination offset"),
	}), core.PermMailRead},
	{"list_folders", "List folders per account with special-use kind (inbox/sent/drafts/trash/junk/archive), unread and total counts. POP3 accounts have only local INBOX/Trash/Archive.", schema(map[string]any{
		"account_id": prop("integer", "account id, omit for all accounts"),
	}), core.PermMailRead},
	{"search_messages", "Search mail across all folders (trash/junk included only via folder:). Query supports advanced syntax combined with AND: from:x to:x subject:x has:attachment is:unread|read|starred|unstarred before:YYYY-MM-DD after:YYYY-MM-DD account:email-or-id folder:inbox|sent|drafts|trash|junk|archive|name, \"quoted phrase\", plus plain keywords matching subject/sender/recipient/body.", schema(map[string]any{
		"query":       prop("string", "keywords and/or advanced syntax, e.g. from:alice subject:账单 is:unread has:attachment after:2026-12-01"),
		"account_id":  prop("integer", "account id, omit for all accounts"),
		"unseen_only": prop("boolean", "only unread messages"),
		"limit":       prop("integer", "max messages (default 50)"),
		"offset":      prop("integer", "pagination offset"),
	}, "query"), core.PermMailRead},
	{"read_message", "Read one message including body text.", schema(map[string]any{
		"message_id": prop("integer", "message id from list/search"),
	}, "message_id"), core.PermMailRead},
	{"mark_read", "Mark a message as read; syncs \\Seen back to the mail server (POP3 accounts: local only).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"mark_unread", "Mark a message as unread; syncs back to the mail server (POP3 accounts: local only).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"mark_starred", "Star a message; syncs \\Flagged back to the mail server (POP3 accounts: local only).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"mark_unstarred", "Remove the star from a message; syncs back to the mail server (POP3 accounts: local only).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"move_message", "Move a message to another folder of the same account (POP3 accounts: local folders only, no server sync). folder accepts a raw name (list_folders), display name, or keyword inbox/sent/drafts/trash/junk/archive. Local message id may change.", schema(map[string]any{
		"message_id": prop("integer", "message id"),
		"folder":     prop("string", "destination folder"),
	}, "message_id", "folder"), core.PermMailOrganize},
	{"delete_message", "Delete a message: moves it to the account Trash folder (POP3 accounts: local Trash only, server copy untouched). If the account has no trash folder, marks \\Deleted on the server and hides it locally (still on server until expunged). Use purge_message for permanent deletion.", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"archive_message", "Move a message to the account Archive folder (created if missing and server allows; POP3 accounts: local Archive only).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailOrganize},
	{"purge_message", "PERMANENTLY delete a message from the server (expunge). Irreversible. Requires mail:purge. POP3 accounts: deletes only the local copy (server copy untouched, mail will not be re-downloaded).", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailPurge},
	{"list_attachments", "List attachment metadata (filename, size, part id) for a message. Bytes are downloaded in the web UI on demand.", schema(map[string]any{
		"message_id": prop("integer", "message id"),
	}, "message_id"), core.PermMailRead},
	{"sync_account", "Trigger an immediate sync for one account (or all when omitted).", schema(map[string]any{
		"account_id": prop("integer", "account id, omit for all"),
	}), core.PermMailOrganize},
	{"create_draft", "Create a draft for the user to review and approve in the UI (default AI sending path). Account signature and default BCC are applied. Does not send.", schema(map[string]any{
		"account_id":  prop("integer", "sender account id (see list_accounts)"),
		"to":          prop("string", "recipients, comma separated"),
		"cc":          prop("string", "cc recipients, comma separated"),
		"bcc":         prop("string", "bcc recipients, comma separated; omit to use account default"),
		"subject":     prop("string", "subject"),
		"body":        prop("string", "plain-text body"),
		"in_reply_to": prop("string", "Message-ID being replied to, if any"),
	}, "account_id", "to", "subject", "body"), core.PermMailOrganize},
	{"list_drafts", "List drafts (AI and UI) awaiting review/sending.", schema(map[string]any{
		"limit": prop("integer", "max drafts (default 100)"),
	}), core.PermMailOrganize},
	{"send_draft", "Send a stored draft immediately. Requires mail:send; prefer create_draft + human approval when possible.", schema(map[string]any{
		"draft_id": prop("integer", "draft id from create_draft/list_drafts"),
	}, "draft_id"), core.PermMailSend},
	{"send_mail", "Send mail immediately without human approval. Requires mail:send (high risk). Account signature and default BCC are applied.", schema(map[string]any{
		"account_id":  prop("integer", "sender account id (see list_accounts)"),
		"to":          prop("string", "recipients, comma separated"),
		"cc":          prop("string", "cc recipients, comma separated"),
		"bcc":         prop("string", "bcc recipients, comma separated; omit to use account default"),
		"subject":     prop("string", "subject"),
		"body":        prop("string", "plain-text body"),
		"in_reply_to": prop("string", "Message-ID being replied to, if any"),
	}, "account_id", "to", "subject", "body"), core.PermMailSend},
	{"list_rules", "List inbox classification rules in execution order (conditions, actions, hit counts). Rules run automatically on new INBOX mail only.", schema(map[string]any{}), core.PermMailOrganize},
	{"create_rule", "Create an inbox classification rule for NEW mail (no retroactive run). conditions: [{field,value}] with field in from_contains/from_equals/subject_contains/body_contains/account_id/has_attachment (value '1'/'0'); match_mode all|any. actions: [{type,folder?}] with type in move(folder required)/mark_read/star/archive/delete/skip_notify; at most one of move/archive/delete.", schema(map[string]any{
		"name":       prop("string", "rule name"),
		"enabled":    prop("boolean", "enabled (default true)"),
		"match_mode": prop("string", "all (default) or any"),
		"conditions": map[string]any{"type": "array", "description": "condition list", "items": map[string]any{"type": "object", "properties": map[string]any{"field": prop("string", "condition field"), "value": prop("string", "condition value")}, "required": []string{"field", "value"}}},
		"actions":    map[string]any{"type": "array", "description": "action list", "items": map[string]any{"type": "object", "properties": map[string]any{"type": prop("string", "action type"), "folder": prop("string", "move destination folder/keyword")}, "required": []string{"type"}}},
	}, "name", "conditions", "actions"), core.PermMailOrganize},
	{"delete_rule", "Permanently delete a classification rule definition. This does NOT undo mail already classified by it, and the rule cannot be recovered. Confirm with the user before calling; prefer asking them to disable it in settings if unsure.", schema(map[string]any{
		"rule_id": prop("integer", "rule id from list_rules"),
	}, "rule_id"), core.PermMailOrganize},
	{"list_contacts", "List address-book contacts (name, email, note, group, correspondence frequency). Requires contacts:read.", schema(map[string]any{
		"group": prop("string", "only this group"),
		"limit": prop("integer", "max contacts (default 100)"),
	}), core.PermContactsRead},
	{"search_contacts", "Search the address book by name/email/note/group substring. Requires contacts:read.", schema(map[string]any{
		"query": prop("string", "search keywords"),
		"limit": prop("integer", "max contacts (default 20)"),
	}, "query"), core.PermContactsRead},
	{"list_sent", "List sent-mail audit records (source, recipients, time, Sent-folder sync status).", schema(map[string]any{
		"limit": prop("integer", "max records (default 100)"),
	}), core.PermMailRead},
}

func toolList(perms map[string]bool) []map[string]any {
	var out []map[string]any
	for _, t := range tools {
		if perms[t.perm] {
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

func (h *Handler) callTool(w http.ResponseWriter, req rpcRequest, perms map[string]bool) {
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
	if !perms[def.perm] {
		toolResult(w, req.ID, map[string]any{"error": fmt.Sprintf("tool %s requires permission %s", def.Name, def.perm)}, true)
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
	// pop3Note flags local-only semantics in organize results.
	pop3Note := func(messageID int64) string {
		if m, err := h.svc.Store.GetMessage(messageID); err == nil {
			if acct, err := h.svc.Store.GetAccount(m.AccountID); err == nil && acct.IsPOP3() {
				return "POP3 account: applied locally only, not synced to server"
			}
		}
		return ""
	}
	okResult := func(messageID int64, extra map[string]any) {
		out := map[string]any{"ok": true}
		for k, v := range extra {
			out[k] = v
		}
		if note := pop3Note(messageID); note != "" {
			out["note"] = note
		}
		toolResult(w, req.ID, out, false)
	}

	switch def.Name {
	case "list_accounts":
		accounts, err := h.svc.Store.ListAccounts()
		if err != nil {
			fail(err)
			return
		}
		type acctOut struct {
			*core.Account
			Unread     int                    `json:"unread_count"`
			SyncStatus core.AccountSyncStatus `json:"sync_status"`
			Note       string                 `json:"note,omitempty"`
		}
		out := []acctOut{}
		for _, a := range accounts {
			n, _ := h.svc.Store.UnreadCount(a.ID)
			note := ""
			if a.IsPOP3() {
				note = "POP3: read/star/move/delete are local-only, no server sync; sending via SMTP"
			}
			out = append(out, acctOut{a, n, h.svc.SyncStatusFor(a), note})
		}
		toolResult(w, req.ID, map[string]any{"accounts": out}, false)
	case "list_messages", "search_messages":
		opts := core.ListOptions{
			AccountID:   intArg("account_id"),
			UnseenOnly:  boolArg("unseen_only"),
			FlaggedOnly: boolArg("flagged_only"),
			Query:       strArg("query"),
			Limit:       int(intArg("limit")),
			Offset:      int(intArg("offset")),
		}
		if def.Name == "list_messages" {
			if folder := strArg("folder"); folder != "" {
				opts.Folder = folder
			} else if opts.FlaggedOnly {
				opts.ExcludeTrashJunk = true
			} else {
				opts.InboxOnly = true
			}
		}
		msgs, err := h.svc.Store.ListMessages(opts)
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
		okResult(intArg("message_id"), nil)
	case "list_folders":
		folders, err := h.svc.Store.ListFolders(intArg("account_id"))
		if err != nil {
			fail(err)
			return
		}
		if folders == nil {
			folders = []*core.Folder{}
		}
		toolResult(w, req.ID, map[string]any{"folders": folders}, false)
	case "mark_starred", "mark_unstarred":
		if err := h.svc.MarkFlagged(intArg("message_id"), def.Name == "mark_starred"); err != nil {
			fail(err)
			return
		}
		okResult(intArg("message_id"), nil)
	case "move_message":
		note := pop3Note(intArg("message_id"))
		if err := h.svc.MoveMessage(intArg("message_id"), strArg("folder")); err != nil {
			fail(err)
			return
		}
		if note == "" {
			note = "local message id may have changed; re-list to confirm"
		}
		toolResult(w, req.ID, map[string]any{"ok": true, "note": note}, false)
	case "delete_message":
		note := pop3Note(intArg("message_id"))
		if err := h.svc.DeleteMessage(intArg("message_id")); err != nil {
			fail(err)
			return
		}
		if note == "" {
			note = "moved to trash, or marked \\Deleted+hidden when the account has no trash folder"
		}
		toolResult(w, req.ID, map[string]any{"ok": true, "note": note}, false)
	case "archive_message":
		note := pop3Note(intArg("message_id"))
		if err := h.svc.ArchiveMessage(intArg("message_id")); err != nil {
			fail(err)
			return
		}
		out := map[string]any{"ok": true}
		if note != "" {
			out["note"] = note
		}
		toolResult(w, req.ID, out, false)
	case "purge_message":
		note := pop3Note(intArg("message_id"))
		if err := h.svc.PurgeMessage(intArg("message_id")); err != nil {
			fail(err)
			return
		}
		if note == "" {
			note = "permanently expunged from server"
		} else {
			note = "POP3 account: local copy deleted, server copy untouched, will not be re-downloaded"
		}
		toolResult(w, req.ID, map[string]any{"ok": true, "note": note}, false)
	case "list_attachments":
		atts, err := h.svc.EnsureAttachments(intArg("message_id"))
		if err != nil {
			fail(err)
			return
		}
		if atts == nil {
			atts = []core.AttachmentMeta{}
		}
		toolResult(w, req.ID, map[string]any{"attachments": atts}, false)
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
	case "create_draft", "send_mail":
		out, err := outgoingFromArgs(args, intArg, strArg)
		if err != nil {
			fail(err)
			return
		}
		if def.Name == "create_draft" {
			d, err := h.svc.CreateDraft(out, core.DraftSourceAI)
			if err != nil {
				fail(err)
				return
			}
			toolResult(w, req.ID, map[string]any{
				"ok": true, "draft_id": d.ID, "status": "awaiting_user_approval_in_ui",
				"to": d.To, "subject": d.Subject,
			}, false)
		} else {
			sent, err := h.svc.SendMail(out, core.SentSourceAIDirect)
			if err != nil {
				fail(err)
				return
			}
			toolResult(w, req.ID, map[string]any{
				"ok": true, "sent_id": sent.ID, "message_id": sent.MessageID,
				"append_status": sent.AppendStatus,
			}, false)
		}
	case "list_drafts":
		drafts, err := h.svc.Store.ListDrafts(int(intArg("limit")))
		if err != nil {
			fail(err)
			return
		}
		if drafts == nil {
			drafts = []*core.Draft{}
		}
		toolResult(w, req.ID, map[string]any{"drafts": drafts}, false)
	case "send_draft":
		sent, err := h.svc.SendDraft(intArg("draft_id"), false)
		if err != nil {
			fail(err)
			return
		}
		toolResult(w, req.ID, map[string]any{
			"ok": true, "sent_id": sent.ID, "message_id": sent.MessageID,
			"append_status": sent.AppendStatus,
		}, false)
	case "list_sent":
		sent, err := h.svc.Store.ListSent(int(intArg("limit")), false)
		if err != nil {
			fail(err)
			return
		}
		if sent == nil {
			sent = []*core.SentMail{}
		}
		toolResult(w, req.ID, map[string]any{"sent": sent}, false)
	case "list_rules":
		rules, err := h.svc.Store.ListRules()
		if err != nil {
			fail(err)
			return
		}
		if rules == nil {
			rules = []*core.Rule{}
		}
		toolResult(w, req.ID, map[string]any{"rules": rules}, false)
	case "create_rule":
		rule := &core.Rule{Name: strArg("name"), Enabled: true, MatchMode: strArg("match_mode")}
		if v, ok := args["enabled"].(bool); ok {
			rule.Enabled = v
		}
		if raw, err := json.Marshal(args["conditions"]); err == nil {
			json.Unmarshal(raw, &rule.Conditions)
		}
		if raw, err := json.Marshal(args["actions"]); err == nil {
			json.Unmarshal(raw, &rule.Actions)
		}
		saved, err := h.svc.Store.SaveRule(rule)
		if err != nil {
			fail(err)
			return
		}
		toolResult(w, req.ID, map[string]any{"ok": true, "rule": saved,
			"note": "applies to new INBOX mail only; existing mail is untouched"}, false)
	case "delete_rule":
		if err := h.svc.Store.DeleteRule(intArg("rule_id")); err != nil {
			fail(err)
			return
		}
		toolResult(w, req.ID, map[string]any{"ok": true,
			"note": "rule definition deleted; already-classified mail is unaffected"}, false)
	case "list_contacts", "search_contacts":
		limit := int(intArg("limit"))
		var contacts []*core.Contact
		var err error
		if def.Name == "list_contacts" {
			contacts, err = h.svc.Store.ListContacts("", strArg("group"))
			if err == nil && limit > 0 && len(contacts) > limit {
				contacts = contacts[:limit]
			}
			if err == nil && limit <= 0 && len(contacts) > 100 {
				contacts = contacts[:100]
			}
		} else {
			if limit <= 0 {
				limit = 20
			}
			contacts, err = h.svc.Store.SearchContacts(strArg("query"), limit)
		}
		if err != nil {
			fail(err)
			return
		}
		if contacts == nil {
			contacts = []*core.Contact{}
		}
		toolResult(w, req.ID, map[string]any{"contacts": contacts}, false)
	}
}

func outgoingFromArgs(args map[string]any, intArg func(string) int64, strArg func(string) string) (*core.Outgoing, error) {
	to, err := core.ParseAddressList(strArg("to"))
	if err != nil {
		return nil, err
	}
	cc, err := core.ParseAddressList(strArg("cc"))
	if err != nil {
		return nil, err
	}
	bcc, err := core.ParseAddressList(strArg("bcc"))
	if err != nil {
		return nil, err
	}
	return &core.Outgoing{
		AccountID: intArg("account_id"), To: to, Cc: cc, Bcc: bcc,
		Subject: strArg("subject"), Body: strArg("body"),
		InReplyTo: strArg("in_reply_to"), References: strArg("in_reply_to"),
	}, nil
}
