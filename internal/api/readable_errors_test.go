package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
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

// A global admin passes the scope checks for a node that does not exist, and the
// write then fails on the foreign key. That is the caller's mistake: a 400 that
// says so, not an "internal error" 500.
func TestRuleOnAMissingNodeIsACallersMistake(t *testing.T) {
	h, _ := newTestServer(t)
	rule := map[string]any{"target_id": 9999, "name": "a", "metric": "loss", "op": ">", "threshold": 5}
	code, body := do(t, h, "POST", "/api/v1/alert-rules", rule)
	if msg, _ := body["error"].(string); code != http.StatusBadRequest || msg != "the node this rule is for does not exist" {
		t.Errorf("create: %d %q", code, msg)
	}

	rule["target_id"] = 1
	_, made := do(t, h, "POST", "/api/v1/alert-rules", rule)
	id := int64(made["id"].(float64))
	code, body = do(t, h, "PATCH", "/api/v1/alert-rules/"+itoa(id), map[string]any{"target_id": 9999})
	if msg, _ := body["error"].(string); code != http.StatusBadRequest || msg != "the node this rule is for does not exist" {
		t.Errorf("move: %d %q", code, msg)
	}
}

// alert: and store: are package names too. A threshold out of range and an
// agent renamed to a taken name come back as the sentence alone.
func TestAlertAndStoreRefusalsHaveNoPackagePrefix(t *testing.T) {
	h, st := newTestServer(t)
	code, body := do(t, h, "POST", "/api/v1/alert-rules",
		map[string]any{"target_id": 1, "name": "a", "metric": "loss", "op": ">", "threshold": 500})
	if msg, _ := body["error"].(string); code != http.StatusBadRequest ||
		msg != "loss threshold must be a percentage between 0 and 100" {
		t.Errorf("alert refusal: %d %q", code, msg)
	}

	var ids []int64
	for _, name := range []string{"edge-1", "edge-2"} {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		a, err := st.AddAgent(context.Background(), name, pub)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
	}
	code, body = do(t, h, "PATCH", "/api/v1/agents/"+itoa(ids[1]), map[string]any{"name": "edge-1"})
	if msg, _ := body["error"].(string); code != http.StatusBadRequest ||
		msg != "an agent with that name already exists" {
		t.Errorf("store refusal: %d %q", code, msg)
	}
}

// What occurs: a prefix at the start, behind a node, and several in a row
// behind a TOML import's wrapper, where the path or rule name stays.
func TestWithoutPackagePrefixes(t *testing.T) {
	for in, want := range map[string]string{
		"tree: name is required":                                  "name is required",
		"target 8 (core): tree: host must not be empty":           "target 8 (core): host must not be empty",
		"alert: name is required":                                 "name is required",
		"store: a grant needs a group name":                       "a grant needs a group name",
		`config: "/A/b": tree: name "x" must not contain a slash`: `"/A/b": name "x" must not contain a slash`,
		`config: alert rule "r": alert: unknown metric "x"`:       `alert rule "r": unknown metric "x"`,
		"config: resulting tree invalid: tree: no root node":      "resulting tree invalid: no root node",
		"config: store: a grant needs a target":                   "a grant needs a target",
		"name: json: cannot unmarshal string into Go value":       "name: json: cannot unmarshal string into Go value",
		// Typed text is never read as a prefix: not in a quoted name, not in a node's name.
		`duplicate sibling name "a: tree: b" under target 1`:        `duplicate sibling name "a: tree: b" under target 1`,
		`target 8 (a: store: b): tree: name is required`:            `target 8 (a: store: b): name is required`,
		`config: "/A: alert: x": tree: host must not be empty`:      `"/A: alert: x": host must not be empty`,
		`config: alert rule "a: store: b": alert: name is required`: `alert rule "a: store: b": name is required`,
		// A name with the wrapper's closing character: the walk stops early and the prefix stays.
		`target 8 (a)b): tree: name is required`: `target 8 (a)b): tree: name is required`,
		`a rule named "tree: x" is fine`:         `a rule named "tree: x" is fine`,
	} {
		if got := withoutPackagePrefixes(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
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
