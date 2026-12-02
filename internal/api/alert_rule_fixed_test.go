package api

import (
	"net/http"
	"testing"
)

// Protects what a rule has accumulated from being read under another rule's
// terms. A rule's node, its metric and what a shape rule is compared against
// are fixed in the form; a hand-made PATCH could still change them, and the
// firing state, the shape history and a captured golden reference stayed with
// the rule's id. The handler refuses, says what to do instead, and leaves the
// rule as it was. Restating the three unchanged, as a client that sends the
// whole rule back does, is not a change.
func TestARulesNodeMetricAndBaselineCannotBeChanged(t *testing.T) {
	h, _ := newTestServer(t)
	_, group := do(t, h, "POST", "/api/v1/targets", map[string]any{"parent_id": 1, "name": "other"})
	other := int64(group["id"].(float64))
	code, made := do(t, h, "POST", "/api/v1/alert-rules", map[string]any{
		"target_id": 1, "name": "smoke", "metric": "shape", "op": ">", "threshold": 4,
		"mode": "tunable", "baseline": "rolling",
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, made)
	}
	path := "/api/v1/alert-rules/" + itoa(int64(made["id"].(float64)))

	const refusal = "target_id, metric and baseline of a rule cannot be changed: delete the rule and create a new one"
	for name, body := range map[string]map[string]any{
		"another node":      {"target_id": other},
		"a node not there":  {"target_id": 9999},
		"another metric":    {"metric": "loss", "threshold": 5},
		"another baseline":  {"baseline": "golden"},
		"hidden in an edit": {"threshold": 9, "target_id": other},
	} {
		code, got := do(t, h, "PATCH", path, body)
		if msg, _ := got["error"].(string); code != http.StatusBadRequest || msg != refusal {
			t.Errorf("%s: %d %q", name, code, msg)
		}
	}
	code, got := do(t, h, "PATCH", path, map[string]any{
		"target_id": 1, "metric": "shape", "baseline": "rolling", "threshold": 6,
	})
	if code != http.StatusOK {
		t.Fatalf("restating the three with a new threshold: %d %v", code, got)
	}

	_, list := do(t, h, "GET", "/api/v1/alert-rules", nil)
	rules := list["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("%d rules, want 1", len(rules))
	}
	rule := rules[0].(map[string]any)
	if rule["target_id"] != float64(1) || rule["metric"] != "shape" || rule["baseline"] != "rolling" || rule["threshold"] != float64(6) {
		t.Errorf("after the refusals and one edit the rule is %v", rule)
	}
}
