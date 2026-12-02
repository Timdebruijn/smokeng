package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/timdebruijn/smokeng/internal/tree"
)

// An agent that announced probe-ntp and probe-doh but not probe-stamp is not
// sent a stamp target, and still gets the others: each later type has its own
// word.
func TestAStampTargetGoesOnlyToAnAgentThatAnnouncedProbeStamp(t *testing.T) {
	h, st, agentID, key, _, _ := ingestFixture(t)
	n := ntpTarget("time", "192.0.2.7", "ams")
	s := tree.Target{ParentID: new(int64(1)), Name: "router", Enabled: true, Host: new("192.0.2.9"),
		AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("ams"), ProbeType: new("stamp")}}
	for _, x := range []*tree.Target{&n, &s} {
		if err := st.UpsertTarget(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		features []string
		ntp, stp bool
	}{
		{"ntp and doh", []string{"both,probe-ntp,probe-doh"}, true, false},
		{"all three words", []string{"both,probe-ntp,probe-doh,probe-stamp"}, true, true},
	} {
		got := assignedFamilies(t, h, agentID, key, c.features...)
		if _, ok := got[n.ID]; ok != c.ntp {
			t.Errorf("%s: ntp target sent = %v, want %v", c.name, ok, c.ntp)
		}
		if _, ok := got[s.ID]; ok != c.stp {
			t.Errorf("%s: stamp target sent = %v, want %v", c.name, ok, c.stp)
		}
	}
}

// The listing names stamp, and only stamp, as what an agent that announced
// probe-ntp and probe-doh cannot measure.
func TestAgentsListNamesStampForAnAgentWithoutIt(t *testing.T) {
	h, st := newTestServer(t)
	ctx := t.Context()
	pub := make([]byte, 32)
	pub[0] = 1
	rec, err := st.AddAgent(ctx, "no-stamp", pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentFeatures(ctx, rec.ID, "both,probe-ntp,probe-doh"); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*tree.Target{
		{ParentID: new(int64(1)), Name: "router", Enabled: true, Host: new("192.0.2.9"),
			AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("no-stamp"), ProbeType: new("stamp")}},
		func() *tree.Target { n := ntpTarget("time", "192.0.2.1", "no-stamp"); return &n }(),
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
		if m["name"] != "no-stamp" {
			continue
		}
		var types []string
		for _, v := range m["cannot_measure"].([]any) {
			types = append(types, v.(string))
		}
		if !slices.Equal(types, []string{"stamp"}) {
			t.Errorf("cannot_measure = %v, want [stamp]", types)
		}
		return
	}
	t.Fatal("agent not listed")
}
