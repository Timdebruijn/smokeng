package api

import (
	"net/http"
	"strings"
	"testing"
)

// A second rule with a name already on the node used to answer with SQLite's
// constraint text. It must be a sentence, on create and on rename, and must not
// mention the database.
func TestDuplicateRuleNameIsASentence(t *testing.T) {
	h, _ := newTestServer(t)
	rule := func(name string) map[string]any {
		return map[string]any{"target_id": 1, "name": name, "metric": "loss", "op": ">", "threshold": 5}
	}
	if code, body := do(t, h, "POST", "/api/v1/alert-rules", rule("a")); code != http.StatusCreated {
		t.Fatalf("first rule: %d %v", code, body)
	}
	check := func(what string, code int, body map[string]any) {
		t.Helper()
		msg, _ := body["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(msg, "already exists on this node") {
			t.Errorf("%s: %d %q", what, code, msg)
		}
		for _, leak := range []string{"constraint", "UNIQUE", "alert_rules", "2067"} {
			if strings.Contains(msg, leak) {
				t.Errorf("%s: %q leaks %q", what, msg, leak)
			}
		}
	}
	code, body := do(t, h, "POST", "/api/v1/alert-rules", rule("a"))
	check("create", code, body)

	_, second := do(t, h, "POST", "/api/v1/alert-rules", rule("b"))
	id := int64(second["id"].(float64))
	code, body = do(t, h, "PATCH", "/api/v1/alert-rules/"+itoa(id), map[string]any{"name": "a"})
	check("rename", code, body)
}

// internal/tree puts "tree: " in front of its errors, for logs. A response
// does not carry it, also behind the node the tree wraps the error in.
func TestTreeRefusalHasNoPackagePrefix(t *testing.T) {
	h, _ := newTestServer(t)
	do(t, h, "POST", "/api/v1/targets", map[string]any{"parent_id": 1, "name": "G"})
	for name, body := range map[string]map[string]any{
		"limits":  {"parent_id": 1, "name": "x", "host": "not a host!", "address_family": "v4"},
		"sibling": {"parent_id": 1, "name": "G"},
		"setting": {"parent_id": 1, "name": "y", "settings": map[string]any{"interval_s": 172800}},
	} {
		code, resp := do(t, h, "POST", "/api/v1/targets", body)
		msg, _ := resp["error"].(string)
		if code != http.StatusBadRequest || msg == "" || strings.Contains(msg, "tree:") {
			t.Errorf("%s: %d %q", name, code, msg)
		}
	}
}
