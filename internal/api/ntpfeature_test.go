package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/timdebruijn/smokeng/internal/tree"
)

// ntpTarget is a measurable ntp target: spread over 30 s, 3 s apart.
func ntpTarget(name, host, agents string) tree.Target {
	return tree.Target{ParentID: new(int64(1)), Name: name, Enabled: true, Host: new(host),
		AddressFamily: new("v4"), Settings: tree.Settings{
			Agents: new(agents), ProbeType: new("ntp"), ProbeMode: new("spread"),
			IntervalS: new(30), PingsPerInterval: new(10)}}
}

// An agent that did not announce probe-ntp is not sent an ntp target and still
// gets its others; one that did is sent it.
func TestAnNTPTargetGoesOnlyToAnAgentThatAnnouncedProbeNTP(t *testing.T) {
	h, st, agentID, key, mine, _ := ingestFixture(t)
	n := ntpTarget("time", "192.0.2.7", "ams")
	if err := st.UpsertTarget(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		features []string
		sent     bool
	}{
		{"no header", nil, false},
		{"both only", []string{"both"}, false},
		{"the word", []string{"both,probe-ntp"}, true},
	} {
		got := assignedFamilies(t, h, agentID, key, c.features...)
		if _, ok := got[n.ID]; ok != c.sent {
			t.Errorf("%s: ntp target sent = %v, want %v", c.name, ok, c.sent)
		}
		if _, ok := got[mine]; !ok {
			t.Errorf("%s: the agent's other target was dropped: %v", c.name, got)
		}
	}
}

// The listing names ntp as a type an agent cannot measure, and the agent's
// cadence follows only the targets it is sent: with a 30 s ntp target and a
// 120 s icmp one, an agent without probe-ntp is expected every 120 s (plus the
// push cadence), one with it every 30.
func TestAgentsListNamesNTPAndItsCadenceIgnoresIt(t *testing.T) {
	h, st := newTestServer(t)
	ctx := t.Context()
	for name, f := range map[string]string{"old": "both", "new": "both,probe-ntp"} {
		pub := make([]byte, 32)
		pub[0], pub[1] = byte(len(f)), name[0]
		rec, err := st.AddAgent(ctx, name, pub)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetAgentFeatures(ctx, rec.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	ntp := ntpTarget("time", "192.0.2.1", "old new")
	other := tree.Target{ParentID: new(int64(1)), Name: "other", Enabled: true, Host: new("192.0.2.2"),
		AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("old new"), IntervalS: new(120)}}
	for _, n := range []*tree.Target{&ntp, &other} {
		if err := st.UpsertTarget(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	code, body := do(t, h, "GET", "/api/v1/agents", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents = %d", code)
	}
	for _, a := range body["agents"].([]any) {
		m := a.(map[string]any)
		switch m["name"] {
		case "old":
			var types []string
			for _, v := range m["cannot_measure"].([]any) {
				types = append(types, v.(string))
			}
			if !slices.Equal(types, []string{"ntp"}) {
				t.Errorf("old: cannot_measure = %v, want [ntp]", types)
			}
			// 120 s plus the push cadence; the ntp target's 30 s does not count.
			if m["report_every_s"] != float64(135) {
				t.Errorf("old: report_every_s = %v, want 135", m["report_every_s"])
			}
		case "new":
			if got, ok := m["cannot_measure"]; ok {
				t.Errorf("new: cannot_measure = %v, want absent", got)
			}
			if m["report_every_s"] != float64(45) {
				t.Errorf("new: report_every_s = %v, want 45", m["report_every_s"])
			}
		}
	}
}
