package alert_test

import (
	"context"
	"crypto/ed25519"
	"testing"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// setAgents sets which agents measure the leaf.
func setAgents(t *testing.T, st *store.SQLite, leaf int64, agents string) {
	t.Helper()
	ctx := context.Background()
	targets, err := st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range targets {
		if targets[i].ID == leaf {
			targets[i].Settings.Agents = ptr(agents)
			if err := st.UpsertTarget(ctx, &targets[i]); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no target %d", leaf)
}

// inputFrom is input() for a series measured by the given agent.
func inputFrom(targetID, agentID int64, step, sent, received int) alert.Input {
	in := input(targetID, step, sent, received)
	in.AgentID = agentID
	return in
}

// firingFrom lists what is firing, by the agent that measured it.
func firingFrom(m *alert.Manager) map[int64]alert.Alert {
	out := map[int64]alert.Alert{}
	for _, a := range m.Firing() {
		out[a.AgentID] = a
	}
	return out
}

// noFiringRowFor fails when the store still holds a firing state that matches.
func noFiringRowFor(t *testing.T, st *store.SQLite, what string, match func(alert.State) bool) {
	t.Helper()
	states, err := st.ListAlertStates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if s.Firing && match(s) {
			t.Errorf("the store still holds a firing state of %s: %+v", what, s)
		}
	}
}

// agentManager is a manager with a loss rule (fires after two bad intervals)
// on the group and a leaf measured by the master and by one agent, firing from
// both. It returns the agent's id.
func agentManager(t *testing.T) (*store.SQLite, *alert.Manager, int64, int64, alert.Rule) {
	t.Helper()
	ctx := context.Background()
	st, groupID, leafID := setup(t)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.AddAgent(ctx, "ams-01", pub)
	if err != nil {
		t.Fatal(err)
	}
	setAgents(t, st, leafID, "local ams-01")
	rule := alert.Rule{
		TargetID: groupID, Name: "loss", Metric: alert.MetricLoss, Op: alert.OpGreater,
		Threshold: 20, For: 2, ClearFor: 2, Enabled: true, Severity: alert.SeverityWarning,
	}
	if err := st.UpsertAlertRule(ctx, &rule); err != nil {
		t.Fatal(err)
	}
	m := alert.NewManager(st, nil)
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for step := range 2 {
		m.Observe(ctx, []alert.Input{
			inputFrom(leafID, store.LocalAgentID, step, 10, 0),
			inputFrom(leafID, agent.ID, step, 10, 0),
		})
	}
	if got := firingFrom(m); len(got) != 2 {
		t.Fatalf("setup: %d alerts firing, want one from the master and one from the agent", len(got))
	}
	return st, m, leafID, agent.ID, rule
}

// Protects against an alert that can never clear, the way
// TestChangingBothToV4EndsWhatWasFiringOnV6 does for a family. A target
// measured by the master and by an agent is changed to the master alone while a
// rule is firing on the agent's series: the agent is sent the target no longer,
// so no interval will ever advance that state again. The reload that sees the
// change ends it, in memory and in the store, and leaves the master's alert,
// whose series is still measured.
func TestTakingAnAgentOffATargetEndsWhatWasFiringFromIt(t *testing.T) {
	ctx := context.Background()
	st, m, leaf, agentID, rule := agentManager(t)

	setAgents(t, st, leaf, "local")
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := firingFrom(m); len(got) != 1 || got[store.LocalAgentID].Rule == nil {
		t.Errorf("after taking the agent off, firing %+v, want the master's alert alone", got)
	}
	// A batch that passed the ingest check just before the change can still
	// reach the manager. It must not start a state nothing could clear.
	m.Observe(ctx, []alert.Input{inputFrom(leaf, agentID, 2, 10, 0), inputFrom(leaf, agentID, 3, 10, 0)})
	if got := firingFrom(m); len(got) != 1 {
		t.Errorf("late intervals of the agent changed what is firing: %+v", got)
	}
	// An Observe that took its snapshot before the reload saves it afterwards,
	// which puts the firing row back in the store. The next reload ends it again.
	stale := alert.State{RuleID: rule.ID, TargetID: leaf, AgentID: agentID, Family: tree.FamilyV4,
		Firing: true, Since: 1_756_400_060, LastTS: 1_756_400_060, Value: 100}
	if err := st.SaveAlertStates(ctx, []alert.State{stale}); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := firingFrom(m); len(got) != 1 {
		t.Errorf("a firing row of the agent put back in the store came back to life: %+v", got)
	}
	// A restart reads the store, and must not find the agent's state firing.
	m2 := alert.NewManager(st, nil)
	if err := m2.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := firingFrom(m2); len(got) != 1 || got[store.LocalAgentID].Rule == nil {
		t.Errorf("after a restart firing %+v, want the master's alert alone", got)
	}
	noFiringRowFor(t, st, "the agent", func(s alert.State) bool { return s.AgentID == agentID })

	// Put back on the target, the agent is evaluated again. Its state does not
	// carry on from where it was ended: the first interval comes after a gap and
	// counts for nothing, and the rule fires after two more, as for any series.
	setAgents(t, st, leaf, "local ams-01")
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	m.Observe(ctx, []alert.Input{inputFrom(leaf, agentID, 4, 10, 0), inputFrom(leaf, agentID, 5, 10, 0)})
	if got := firingFrom(m); len(got) != 1 {
		t.Errorf("back on the target, the agent's series fired before its rule's two intervals: %+v", got)
	}
	m.Observe(ctx, []alert.Input{inputFrom(leaf, agentID, 6, 10, 0)})
	if got := firingFrom(m); len(got) != 2 {
		t.Errorf("the agent's series, measured again, does not fire: %+v", got)
	}
}

// Protects against the alert of a rule that no longer reaches the target. Rules
// replace rather than accumulate, so a rule added on the leaf takes the group's
// rule away from it: the group's rule is not evaluated for the leaf again, and
// what it had firing there would stay for good.
func TestARuleThatNoLongerReachesATargetStopsFiringThere(t *testing.T) {
	ctx := context.Background()
	st, m, leaf, _, groupRule := agentManager(t)
	leafRule := alert.Rule{
		TargetID: leaf, Name: "heavy loss", Metric: alert.MetricLoss, Op: alert.OpGreater,
		Threshold: 99, For: 2, ClearFor: 2, Enabled: true, Severity: alert.SeverityWarning,
	}
	if err := st.UpsertAlertRule(ctx, &leafRule); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Firing(); len(got) != 0 {
		t.Errorf("the group's rule still fires on a leaf with rules of its own: %+v", got)
	}
	noFiringRowFor(t, st, "the group's rule", func(s alert.State) bool { return s.RuleID == groupRule.ID })
}

// Protects against the alert of a disabled rule. A disabled rule is not
// evaluated, so nothing counts towards clearing what it had firing.
func TestDisablingARuleEndsWhatItHadFiring(t *testing.T) {
	ctx := context.Background()
	st, m, leaf, _, rule := agentManager(t)
	rule.Enabled = false
	if err := st.UpsertAlertRule(ctx, &rule); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Firing(); len(got) != 0 {
		t.Errorf("a disabled rule still fires: %+v", got)
	}
	noFiringRowFor(t, st, "the disabled rule", func(s alert.State) bool { return s.RuleID == rule.ID })

	// Enabled again, it starts from a clean state rather than from the old one.
	rule.Enabled = true
	if err := st.UpsertAlertRule(ctx, &rule); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	m.Observe(ctx, []alert.Input{inputFrom(leaf, store.LocalAgentID, 2, 10, 0)})
	if got := m.Firing(); len(got) != 0 {
		t.Errorf("one bad interval after enabling fired at once: %+v", got)
	}
}
