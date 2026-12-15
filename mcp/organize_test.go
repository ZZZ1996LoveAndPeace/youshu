package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/youshu/youshu/core"
)

func TestOrganizeToolsPermission(t *testing.T) {
	h, acct := setupHandler(t)
	h.svc.Store.CreateMCPTokenWithPermissions("purge", HashToken("purge-token"),
		[]string{core.PermMailRead, core.PermMailOrganize, core.PermMailPurge})
	h.svc.Store.CreateMCPTokenWithPermissions("send", HashToken("send-token"),
		[]string{core.PermMailRead, core.PermMailOrganize, core.PermMailSend})

	// organize token: sees star/move/delete/archive/list_attachments/
	// list_folders, but not purge_message.
	resp := call(t, h, "org-token", "tools/list", nil)
	raw := sprintJSON(resp["result"])
	for _, want := range []string{"mark_starred", "move_message", "delete_message",
		"archive_message", "list_attachments", "list_folders"} {
		if !strings.Contains(raw, want) {
			t.Errorf("organize token cannot see %s", want)
		}
	}
	if strings.Contains(raw, `"name":"purge_message"`) {
		t.Error("organize token can see purge_message (needs mail:purge)")
	}

	// mail:send does NOT imply purge.
	resp = call(t, h, "send-token", "tools/call", map[string]any{
		"name": "purge_message", "arguments": map[string]any{"message_id": 1},
	})
	text, isErr := toolText(t, resp)
	if !isErr || !strings.Contains(text, "mail:purge") {
		t.Errorf("send token purge = %s err=%v", text, isErr)
	}

	// read-only cannot delete/star/move.
	for _, tool := range []string{"delete_message", "mark_starred", "archive_message"} {
		resp = call(t, h, "ro-token", "tools/call", map[string]any{
			"name": tool, "arguments": map[string]any{"message_id": 1},
		})
		if _, isErr = toolText(t, resp); !isErr {
			t.Errorf("read-only token called %s", tool)
		}
	}

	// list_folders + list_attachments work read-only (empty is fine).
	resp = call(t, h, "ro-token", "tools/call", map[string]any{
		"name": "list_folders", "arguments": map[string]any{"account_id": acct.ID},
	})
	if text, isErr = toolText(t, resp); isErr || !strings.Contains(text, "folders") {
		t.Errorf("list_folders = %s err=%v", text, isErr)
	}
	resp = call(t, h, "purge-token", "tools/list", nil)
	if raw = sprintJSON(resp["result"]); !strings.Contains(raw, `"name":"purge_message"`) {
		t.Error("purge token cannot see purge_message")
	}
}

func sprintJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
