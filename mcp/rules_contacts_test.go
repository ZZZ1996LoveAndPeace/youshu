package mcp

import (
	"strings"
	"testing"

	"github.com/youshu/youshu/core"
)

func TestRulesAndContactsToolsPermission(t *testing.T) {
	h, _ := setupHandler(t)
	h.svc.Store.CreateMCPTokenWithPermissions("contacts", HashToken("contacts-token"),
		[]string{core.PermContactsRead})
	h.svc.Store.SaveContact(&core.Contact{Name: "张三", Email: "zhangsan@x.com", Group: "同事"})

	// organize token sees rule tools, not contact tools.
	resp := call(t, h, "org-token", "tools/list", nil)
	raw := sprintJSON(resp["result"])
	for _, want := range []string{"list_rules", "create_rule", "delete_rule"} {
		if !strings.Contains(raw, `"`+want+`"`) {
			t.Errorf("organize token cannot see %s", want)
		}
	}
	for _, notWant := range []string{"list_contacts", "search_contacts"} {
		if strings.Contains(raw, `"`+notWant+`"`) {
			t.Errorf("organize token can see %s without contacts:read", notWant)
		}
	}
	// read-only cannot create/delete rules nor read contacts.
	for _, tool := range []string{"create_rule", "delete_rule", "list_rules", "list_contacts"} {
		resp = call(t, h, "ro-token", "tools/call", map[string]any{
			"name": tool, "arguments": map[string]any{"rule_id": 1},
		})
		if _, isErr := toolText(t, resp); !isErr {
			t.Errorf("read-only token called %s", tool)
		}
	}
	// create_rule via organize, then list + delete.
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "create_rule",
		"arguments": map[string]any{
			"name": "推广", "match_mode": "any",
			"conditions": []any{map[string]any{"field": "subject_contains", "value": "优惠"}},
			"actions":    []any{map[string]any{"type": "mark_read"}, map[string]any{"type": "skip_notify"}},
		},
	})
	text, isErr := toolText(t, resp)
	if isErr || !strings.Contains(text, "推广") {
		t.Fatalf("create_rule = %s err=%v", text, isErr)
	}
	rules, _ := h.svc.Store.ListRules()
	if len(rules) != 1 {
		t.Fatalf("rules=%d", len(rules))
	}
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "list_rules", "arguments": map[string]any{},
	})
	if text, isErr = toolText(t, resp); isErr || !strings.Contains(text, "subject_contains") {
		t.Errorf("list_rules = %s err=%v", text, isErr)
	}
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "delete_rule", "arguments": map[string]any{"rule_id": rules[0].ID},
	})
	if text, isErr = toolText(t, resp); isErr || !strings.Contains(text, "already-classified") {
		t.Errorf("delete_rule = %s err=%v", text, isErr)
	}
	if rules, _ = h.svc.Store.ListRules(); len(rules) != 0 {
		t.Errorf("rule not deleted: %v", rules)
	}
	// Invalid rule rejected.
	resp = call(t, h, "org-token", "tools/call", map[string]any{
		"name": "create_rule",
		"arguments": map[string]any{
			"name":       "bad",
			"conditions": []any{map[string]any{"field": "nope", "value": "x"}},
			"actions":    []any{map[string]any{"type": "star"}},
		},
	})
	if _, isErr = toolText(t, resp); !isErr {
		t.Error("invalid rule accepted")
	}
	// contacts:read token can list/search, cannot touch rules/mail.
	resp = call(t, h, "contacts-token", "tools/call", map[string]any{
		"name": "search_contacts", "arguments": map[string]any{"query": "张三"},
	})
	if text, isErr = toolText(t, resp); isErr || !strings.Contains(text, "zhangsan@x.com") {
		t.Errorf("search_contacts = %s err=%v", text, isErr)
	}
	resp = call(t, h, "contacts-token", "tools/call", map[string]any{
		"name": "list_contacts", "arguments": map[string]any{"group": "同事"},
	})
	if text, isErr = toolText(t, resp); isErr || !strings.Contains(text, "zhangsan@x.com") {
		t.Errorf("list_contacts = %s err=%v", text, isErr)
	}
	resp = call(t, h, "contacts-token", "tools/call", map[string]any{
		"name": "list_messages", "arguments": map[string]any{},
	})
	if _, isErr = toolText(t, resp); !isErr {
		t.Error("contacts-only token listed messages")
	}
}
