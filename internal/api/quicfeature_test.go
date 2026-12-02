package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/timdebruijn/smokeng/internal/tree"
)

// An agent that announced probe-ntp, probe-doh and probe-stamp but not probe-quic is not
// sent a quic target, and still gets the others: each later type has its own
// word.
func TestAQUICTargetGoesOnlyToAnAgentThatAnnouncedProbeQUIC(t *testing.T) {
	h, st, agentID, key, _, _ := ingestFixture(t)
	n := ntpTarget("time", "192.0.2.7", "ams")
	s := tree.Target{ParentID: new(int64(1)), Name: "web", Enabled: true, Host: new("192.0.2.9"),
		AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("ams"), ProbeType: new("quic")}}
	for _, x := range []*tree.Target{&n, &s} {
		if err := st.UpsertTarget(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name     string
		features []string
		ntp, qc  bool
	}{
		{"ntp, doh and stamp", []string{"both,probe-ntp,probe-doh,probe-stamp"}, true, false},
		{"all four words", []string{"both,probe-ntp,probe-doh,probe-stamp,probe-quic"}, true, true},
	} {
		got := assignedFamilies(t, h, agentID, key, c.features...)
		if _, ok := got[n.ID]; ok != c.ntp {
			t.Errorf("%s: ntp target sent = %v, want %v", c.name, ok, c.ntp)
		}
		if _, ok := got[s.ID]; ok != c.qc {
			t.Errorf("%s: quic target sent = %v, want %v", c.name, ok, c.qc)
		}
	}
}

// The listing names quic, and only quic, as what an agent that announced
// probe-ntp, probe-doh and probe-stamp cannot measure.
func TestAgentsListNamesQUICForAnAgentWithoutIt(t *testing.T) {
	h, st := newTestServer(t)
	ctx := t.Context()
	pub := make([]byte, 32)
	pub[0] = 1
	rec, err := st.AddAgent(ctx, "no-quic", pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentFeatures(ctx, rec.ID, "both,probe-ntp,probe-doh,probe-stamp"); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*tree.Target{
		{ParentID: new(int64(1)), Name: "web", Enabled: true, Host: new("192.0.2.9"),
			AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("no-quic"), ProbeType: new("quic")}},
		func() *tree.Target { n := ntpTarget("time", "192.0.2.1", "no-quic"); return &n }(),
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
		if m["name"] != "no-quic" {
			continue
		}
		var types []string
		for _, v := range m["cannot_measure"].([]any) {
			types = append(types, v.(string))
		}
		if !slices.Equal(types, []string{"quic"}) {
			t.Errorf("cannot_measure = %v, want [quic]", types)
		}
		return
	}
	t.Fatal("agent not listed")
}
