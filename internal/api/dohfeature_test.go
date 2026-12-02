package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/timdebruijn/smokeng/internal/tree"
)

// An agent that announced probe-ntp but not probe-doh is sent the ntp target
// and not the doh one: each later type has its own word.
func TestADoHTargetGoesOnlyToAnAgentThatAnnouncedProbeDoH(t *testing.T) {
	h, st, agentID, key, _, _ := ingestFixture(t)
	n := ntpTarget("time", "192.0.2.7", "ams")
	d := tree.Target{ParentID: new(int64(1)), Name: "resolver", Enabled: true, Host: new("192.0.2.8"),
		AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("ams"), ProbeType: new("doh")}}
	for _, x := range []*tree.Target{&n, &d} {
		if err := st.UpsertTarget(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		features []string
		ntp, doh bool
	}{
		{"ntp only", []string{"both,probe-ntp"}, true, false},
		{"both words", []string{"both,probe-ntp,probe-doh"}, true, true},
	} {
		got := assignedFamilies(t, h, agentID, key, c.features...)
		if _, ok := got[n.ID]; ok != c.ntp {
			t.Errorf("%s: ntp target sent = %v, want %v", c.name, ok, c.ntp)
		}
		if _, ok := got[d.ID]; ok != c.doh {
			t.Errorf("%s: doh target sent = %v, want %v", c.name, ok, c.doh)
		}
	}
}

// The listing names doh, and only doh, as what an agent that announced
// probe-ntp cannot measure.
func TestAgentsListNamesDoHForAnAgentWithoutIt(t *testing.T) {
	h, st := newTestServer(t)
	ctx := t.Context()
	pub := make([]byte, 32)
	pub[0] = 1
	rec, err := st.AddAgent(ctx, "ntp-only", pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentFeatures(ctx, rec.ID, "both,probe-ntp"); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*tree.Target{
		{ParentID: new(int64(1)), Name: "resolver", Enabled: true, Host: new("192.0.2.8"),
			AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("ntp-only"), ProbeType: new("doh")}},
		func() *tree.Target { n := ntpTarget("time", "192.0.2.1", "ntp-only"); return &n }(),
	} {
		if err := st.UpsertTarget(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	code, body := do(t, h, "GET", "/api/v1/agents", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents = %d", code)
	}
	for _, a := range body["agents"].([]any) {
		m := a.(map[string]any)
		if m["name"] != "ntp-only" {
			continue
		}
		var types []string
		for _, v := range m["cannot_measure"].([]any) {
			types = append(types, v.(string))
		}
		if !slices.Equal(types, []string{"doh"}) {
			t.Errorf("cannot_measure = %v, want [doh]", types)
		}
		return
	}
	t.Fatal("agent not listed")
}
