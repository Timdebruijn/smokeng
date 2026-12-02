package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/auth"
)

type eventsBody struct {
	Events []struct {
		Rule string `json:"rule"`
		TS   int64  `json:"ts"`
	} `json:"events"`
}

// target_id narrows the history to one target in the query, ahead of the limit:
// limit=1 is the newest event of that target even when other targets have newer
// ones. The caller's scope still applies, and says nothing about a target they
// cannot see.
func TestAlertEventsFilterByTargetBeforeTheLimit(t *testing.T) {
	f := tenants(t)
	ctx := context.Background()
	// The fixture has one event each, at now-60. Give A an older one and B a newer one.
	if err := f.st.RecordAlertEvents(ctx, []alert.Event{
		{TS: f.now - 600, RuleID: f.ruleA, TargetID: f.hostA, Firing: false, RuleName: "older-of-A", Describes: "d"},
		{TS: f.now - 10, RuleID: f.ruleB, TargetID: f.hostB, AgentID: f.agentB, Firing: false, RuleName: "newer-of-B", Describes: "d"},
	}); err != nil {
		t.Fatal(err)
	}
	get := func(h http.Handler, query string) (int, eventsBody) {
		t.Helper()
		code, body := call(t, h, "GET", "/api/v1/alert-events"+query, nil)
		var out eventsBody
		if code == http.StatusOK {
			decode(t, body, &out)
		}
		return code, out
	}
	admin := New(f.st, Options{Auth: &fakeAuth{session: &auth.Session{Subject: "a", Role: auth.RoleAdmin, Expires: 1 << 40}}, Alerts: f.mgr}, fstest.MapFS{})
	a := strconv.FormatInt(f.hostA, 10)

	// Without the parameter nothing changes: all four, newest first.
	if _, got := get(admin, ""); len(got.Events) != 4 || got.Events[0].Rule != "newer-of-B" {
		t.Errorf("no target_id: %+v", got.Events)
	}
	// Only A's two, newest first.
	if _, got := get(admin, "?target_id="+a); len(got.Events) != 2 || got.Events[0].Rule != "event-of-A" || got.Events[1].Rule != "older-of-A" {
		t.Errorf("target_id=A: %+v", got.Events)
	}
	// The limit counts A's events: B's newer one must not use it up.
	if _, got := get(admin, "?target_id="+a+"&limit=1"); len(got.Events) != 1 || got.Events[0].Rule != "event-of-A" {
		t.Errorf("target_id=A&limit=1: %+v", got.Events)
	}
	for _, bad := range []string{"abc", "0", "-3", "1.5"} {
		if code, _ := get(admin, "?target_id="+bad); code != http.StatusBadRequest {
			t.Errorf("target_id=%s = %d, want 400", bad, code)
		}
	}

	// A caller granted A's subtree: their own target works, B's is an empty list
	// and not an error, so that it does not say whether B exists.
	teamA := f.server(t, "team-a", f.groupA, "viewer")
	if _, got := get(teamA, "?target_id="+a); len(got.Events) != 2 {
		t.Errorf("scoped, own target: %+v", got.Events)
	}
	if code, got := get(teamA, "?target_id="+strconv.FormatInt(f.hostB, 10)); code != http.StatusOK || len(got.Events) != 0 {
		t.Errorf("scoped, other customer's target = %d %+v, want an empty list", code, got.Events)
	}
	if code, got := get(teamA, "?target_id=99999"); code != http.StatusOK || len(got.Events) != 0 {
		t.Errorf("scoped, unknown target = %d %+v, want an empty list", code, got.Events)
	}
}
