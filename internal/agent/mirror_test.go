package agent

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"

	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

func icmpAssignment(id int64, path, probeType string) assignment {
	return assignment{TargetID: id, Path: path, Host: "192.0.2.1", AddressFamily: "v4", IntervalS: 60,
		Pings: 20, ProbeMode: "burst", BurstGapMS: 10, TimeoutMS: 1000, PacketSize: 56, ProbeType: probeType}
}

func mirrored(t *testing.T, st *store.SQLite) map[int64]tree.Target {
	t.Helper()
	all, err := st.ListTargets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]tree.Target{}
	for _, n := range all {
		out[n.ID] = n
	}
	return out
}

// Protects the agent against a target it cannot validate. One invalid node
// failed tree.New for the whole tree, so probe.Specs returned an error and no
// specs: a running agent kept its old set and a restarted one measured nothing.
// The invalid one is skipped and the others are stored and measured.
func TestMirrorSkipsATargetItCannotValidate(t *testing.T) {
	a, st, _ := newTestAgent(t, http.NotFoundHandler())
	err := a.mirror(t.Context(), []assignment{
		icmpAssignment(10, "/a", "icmp"), icmpAssignment(11, "/b", "future"), icmpAssignment(12, "/c", "tcp"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := mirrored(t, st)
	for _, id := range []int64{10, 12} {
		if n, ok := got[id]; !ok || !n.Enabled {
			t.Errorf("target %d stored = %v, enabled = %v; want stored and enabled", id, ok, n.Enabled)
		}
	}
	if _, ok := got[11]; ok {
		t.Error("the target with an unknown probe type was stored")
	}
	specs, err := probe.Specs(t.Context(), st)
	if err != nil {
		t.Fatalf("probe.Specs: %v", err)
	}
	// The tcp target has no port, so the prober skips it: one spec, from /a.
	if _, ok := specs[probe.SpecKey{TargetID: 10, Family: "v4"}]; !ok || len(specs) != 1 {
		t.Errorf("specs = %v, want the one for target 10", specs)
	}
}

// Protects the clean-up: a target mirrored earlier as icmp that now arrives
// with a type this agent cannot validate is disabled, not kept running as icmp.
func TestMirrorDisablesATargetThatTurnsInvalid(t *testing.T) {
	a, st, _ := newTestAgent(t, http.NotFoundHandler())
	if err := a.mirror(t.Context(), []assignment{icmpAssignment(10, "/a", "icmp")}); err != nil {
		t.Fatal(err)
	}
	if !mirrored(t, st)[10].Enabled {
		t.Fatal("target 10 not enabled after the first mirror")
	}
	if err := a.mirror(t.Context(), []assignment{icmpAssignment(10, "/a", "future")}); err != nil {
		t.Fatal(err)
	}
	if n, ok := mirrored(t, st)[10]; !ok || n.Enabled {
		t.Errorf("target 10 stored = %v, enabled = %v; want stored and disabled", ok, n.Enabled)
	}
}

// Protects the difference between the two failures: a store that cannot write
// aborts the sync and disables nothing, as before. The second assignment has
// the first one's path, which the store refuses (a name is unique under its
// parent); target 99 is no longer assigned and would be disabled if the sync
// went on.
func TestMirrorAbortsOnAStoreErrorAndDisablesNothing(t *testing.T) {
	a, st, _ := newTestAgent(t, http.NotFoundHandler())
	if err := a.mirror(t.Context(), []assignment{icmpAssignment(99, "/old", "icmp")}); err != nil {
		t.Fatal(err)
	}
	err := a.mirror(t.Context(), []assignment{icmpAssignment(10, "/a", "icmp"), icmpAssignment(11, "/a", "icmp")})
	if err == nil {
		t.Fatal("mirror returned no error for a store that refused a write")
	}
	if !mirrored(t, st)[99].Enabled {
		t.Error("target 99 was disabled although the sync aborted")
	}
}

// Protects the log: the problem is named once, not on every pull, and again if
// it comes back after the target was fine.
func TestMirrorLogsASkippedTargetOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	a, _, _ := newTestAgent(t, http.NotFoundHandler())
	bad := []assignment{icmpAssignment(11, "/b", "future")}
	count := func() int { return strings.Count(buf.String(), "target 11") }
	for range 2 {
		if err := a.mirror(t.Context(), bad); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 1 {
		t.Errorf("logged %d times over two identical pulls, want 1:\n%s", count(), buf.String())
	}
	if err := a.mirror(t.Context(), []assignment{icmpAssignment(11, "/b", "icmp")}); err != nil {
		t.Fatal(err)
	}
	if err := a.mirror(t.Context(), bad); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Errorf("logged %d times after the problem returned, want 2", count())
	}
}

// Protects the whole path of a later probe type over the real routes: the
// agent built from this code announces the word, the master sends the target,
// and the agent validates, mirrors and stores it.
func TestAnAgentMirrorsALaterProbeTypeItAnnounced(t *testing.T) {
	old := tree.LaterProbeTypes
	tree.LaterProbeTypes = append(append([]string{}, old...), "future")
	t.Cleanup(func() { tree.LaterProbeTypes = old })
	m := newBothMaster(t, nil)
	later := tree.Target{ParentID: new(int64(1)), Name: "later", Host: new("192.0.2.9"), AddressFamily: new("v4"),
		Enabled: true, Settings: tree.Settings{Agents: new("ams-01"), ProbeType: new("future")}}
	if err := m.st.UpsertTarget(t.Context(), &later); err != nil {
		t.Fatal(err)
	}
	if err := m.agent.pull(t.Context()); err != nil {
		t.Fatalf("pull: %v", err)
	}
	n, ok := mirrored(t, m.buf)[later.ID]
	if !ok || !n.Enabled || n.Settings.ProbeType == nil || *n.Settings.ProbeType != "future" {
		t.Errorf("mirrored later-type target = %+v (stored %v)", n, ok)
	}
}
