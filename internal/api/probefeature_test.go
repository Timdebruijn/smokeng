package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// withLaterProbeType adds a probe type to the tree for one test. These tests
// must not run in parallel: they share the package variable.
func withLaterProbeType(t *testing.T, name string) {
	t.Helper()
	old := tree.LaterProbeTypes
	tree.LaterProbeTypes = append(append([]string{}, old...), name)
	t.Cleanup(func() { tree.LaterProbeTypes = old })
}

func storedFeatures(t *testing.T, st *store.SQLite, id int64) *string {
	t.Helper()
	agents, err := st.ListAgents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.ID == id {
			return a.Features
		}
	}
	t.Fatalf("no agent %d", id)
	return nil
}

// Protects the gate: an agent that did not announce the word is not sent a
// target of a later type (it would fail to validate its whole tree) and still
// gets everything else; an agent that announced it is sent it.
func TestAgentAssignmentWithholdsALaterProbeTypeFromAnAgentThatDidNotSayItCan(t *testing.T) {
	withLaterProbeType(t, "future")
	h, st, agentID, key, mine, _ := ingestFixture(t)
	later := tree.Target{ParentID: new(int64(1)), Name: "later", Enabled: true, Host: new("192.0.2.7"),
		AddressFamily: new("v4"), Settings: tree.Settings{Agents: new("ams"), ProbeType: new("future")}}
	if err := st.UpsertTarget(t.Context(), &later); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		features []string
		sent     bool
	}{
		{"no header", nil, false},
		{"both only", []string{"both"}, false},
		{"another type's word", []string{"both,probe-other"}, false},
		{"the word, spaced", []string{"both , probe-future"}, true},
		{"the word beside one this master cannot read", []string{"both,New_Thing,probe-future"}, true},
	} {
		got := assignedFamilies(t, h, agentID, key, c.features...)
		if _, ok := got[later.ID]; ok != c.sent {
			t.Errorf("%s: later-type target sent = %v, want %v", c.name, ok, c.sent)
		}
		if _, ok := got[mine]; !ok {
			t.Errorf("%s: the agent's other target was dropped: %v", c.name, got)
		}
	}
}

// Protects what is recorded from the header: the plain words as announced, a
// word that is not plain dropped on its own without costing the others, a bound
// on how many, and nil (never said) for an agent that has not pulled.
func TestAgentFeaturesAreRecordedAndSanitised(t *testing.T) {
	h, st, agentID, key, _, _ := ingestFixture(t)
	if got := storedFeatures(t, st, agentID); got != nil {
		t.Errorf("features before any pull = %q, want nil", *got)
	}
	for _, c := range []struct{ header, want string }{
		{"both,probe-future", "both,probe-future"},
		{" both , probe-future ", "both,probe-future"},
		{"", ""},
		{"Both", ""},
		{"both;drop", ""},
		{"<b>both</b>", ""},
		{"both,New_Thing,probe-future", "both,probe-future"},
		{"both," + strings.Repeat("x", 33), "both"},
		{strings.Repeat("a,", 200), strings.TrimSuffix(strings.Repeat("a,", 64), ",")},
	} {
		assignedFamilies(t, h, agentID, key, c.header)
		got := storedFeatures(t, st, agentID)
		if got == nil || *got != c.want {
			t.Errorf("header %q stored %v, want %q", c.header, got, c.want)
		}
	}
}

func TestCannotMeasure(t *testing.T) {
	withLaterProbeType(t, "future")
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name     string
		features *string
		probe    string
		want     bool
	}{
		{"never said", nil, "future", false},
		{"said nothing", str(""), "future", true},
		{"has the word", str("both,probe-future"), "future", false},
		{"lacks the word", str("both,probe-other"), "future", true},
		{"a word that merely contains it", str("probe-futures"), "future", true},
		{"core type, said nothing", str(""), "icmp", false},
		{"unknown type", str(""), "nonsense", false},
	} {
		if got := cannotMeasure(c.features, c.probe); got != c.want {
			t.Errorf("%s: cannotMeasure = %v, want %v", c.name, got, c.want)
		}
	}
}

// Protects the Agents listing's reason: cannot_measure names the types an agent
// is assigned and did not announce, sorted and once, only for an agent that has
// said what it can do, never for the local prober, and absent when empty.
func TestAgentsListNamesTheProbeTypesAnAgentCannotMeasure(t *testing.T) {
	withLaterProbeType(t, "future")
	withLaterProbeType(t, "bravo")
	h, st := newTestServer(t)
	ctx := t.Context()
	add := func(name string, features *string) {
		t.Helper()
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := st.AddAgent(ctx, name, pub)
		if err != nil {
			t.Fatal(err)
		}
		if features != nil {
			if err := st.SetAgentFeatures(ctx, rec.ID, *features); err != nil {
				t.Fatal(err)
			}
		}
	}
	str := func(s string) *string { return &s }
	add("old", str("both"))
	add("new", str("both,probe-future,probe-bravo"))
	add("unknown", nil)
	if err := st.SetAgentFeatures(ctx, store.LocalAgentID, ""); err != nil {
		t.Fatal(err)
	}
	for i, n := range []tree.Target{
		{Name: "s1", Settings: tree.Settings{ProbeType: new("future"), Agents: new("old new unknown local")}},
		{Name: "s2", Settings: tree.Settings{ProbeType: new("future"), Agents: new("old")}},
		{Name: "b1", Settings: tree.Settings{ProbeType: new("bravo"), Agents: new("old")}},
		{Name: "i1", Settings: tree.Settings{ProbeType: new("icmp"), Agents: new("old new unknown local")}},
	} {
		n.ParentID, n.Enabled = new(int64(1)), true
		n.Host, n.AddressFamily = new("192.0.2."+string(rune('1'+i))), new("v4")
		if err := st.UpsertTarget(ctx, &n); err != nil {
			t.Fatal(err)
		}
	}
	code, body := do(t, h, "GET", "/api/v1/agents", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents = %d", code)
	}
	for _, a := range body["agents"].([]any) {
		m := a.(map[string]any)
		name := m["name"].(string)
		got, present := m["cannot_measure"]
		if name == "old" {
			var types []string
			for _, v := range got.([]any) {
				types = append(types, v.(string))
			}
			if !slices.Equal(types, []string{"bravo", "future"}) {
				t.Errorf("old: cannot_measure = %v, want [bravo future]", types)
			}
		} else if present {
			t.Errorf("%s: cannot_measure = %v, want the field absent", name, got)
		}
	}
}
