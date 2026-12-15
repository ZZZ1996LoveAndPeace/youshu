package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/youshu/youshu/core"
)

func setupHandler(t *testing.T) (*Handler, *core.Account) {
	t.Helper()
	dir := t.TempDir()
	vault, err := core.OpenVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := core.OpenStore(dir, vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	acct, err := store.CreateAccountFull(core.AccountInput{
		Email: "me@qq.com", Provider: "qq", IMAPHost: "127.0.0.1", IMAPPort: 1,
		SMTPHost: "127.0.0.1", SMTPPort: 1, SMTPSecurity: "none", AuthCode: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	// organize-only token (no mail:send) and read-only token.
	store.CreateMCPTokenWithPermissions("org", HashToken("org-token"),
		[]string{core.PermMailRead, core.PermMailOrganize})
	store.CreateMCPTokenWithPermissions("ro", HashToken("ro-token"),
		[]string{core.PermMailRead})
	return NewHandler(core.NewService(store)), acct
}

func call(t *testing.T, h *Handler, token, method string, params any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("bad rpc response %q: %v", rec.Body.String(), err)
	}
	return out
}

func toolText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	result, _ := resp["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content in %v", resp)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	isErr, _ := result["isError"].(bool)
	return text, isErr
}

func TestDraftToolsPermission(t *testing.T) {
	h, acct := setupHandler(t)

	// tools/list: organize token sees create_draft but not send_mail.
	resp := call(t, h, "org-token", "tools/list", nil)
	toolsJSON, _ := json.Marshal(resp)
	if !strings.Contains(string(toolsJSON), "create_draft") {
		t.Error("organize token cannot see create_draft")
	}
	if strings.Contains(string(toolsJSON), "send_mail") {
		t.Error("organize token can see send_mail (needs mail:send)")
	}

	// create_draft works with organize.
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "create_draft",
		"arguments": map[string]any{
			"account_id": acct.ID, "to": "you@example.com",
			"subject": "草稿", "body": "正文",
		},
	})
	text, isErr := toolText(t, resp)
	if isErr || !strings.Contains(text, "awaiting_user_approval") {
		t.Errorf("create_draft = %s err=%v", text, isErr)
	}

	// send_mail denied without mail:send.
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "send_mail",
		"arguments": map[string]any{
			"account_id": acct.ID, "to": "you@example.com",
			"subject": "x", "body": "y",
		},
	})
	text, isErr = toolText(t, resp)
	if !isErr || !strings.Contains(text, "mail:send") {
		t.Errorf("send_mail without perm = %s err=%v", text, isErr)
	}

	// read-only token cannot create drafts.
	resp = call(t, h, "ro-token", "tools/call", map[string]any{
		"name": "create_draft",
		"arguments": map[string]any{
			"account_id": acct.ID, "to": "you@example.com",
			"subject": "x", "body": "y",
		},
	})
	if _, isErr = toolText(t, resp); !isErr {
		t.Error("read-only token created a draft")
	}
}
