package config

import (
	"context"
	"crypto/ed25519"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

const sample = `
[defaults]
interval_s = 30

[targets."Production"]
title = "Prod"

[targets."Production/cf-v4"]
host = "1.1.1.1"
address_family = "v4"
pings_per_interval = 40

[targets."Lab/gw-v6"]
host = "2001:db8::1"
address_family = "v6"
probe_mode = "spread"
`

func open(t *testing.T) *store.SQLite {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "cfg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustTree(t *testing.T, s store.Store) (*tree.Tree, map[string]tree.Target) {
	t.Helper()
	targets, err := s.ListTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tr, err := tree.New(targets)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]tree.Target{}
	for _, n := range targets {
		p, err := tr.Path(n.ID)
		if err != nil {
			t.Fatal(err)
		}
		byPath[p] = n
	}
	return tr, byPath
}

func TestImport(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	sum, err := Import(ctx, s, []byte(sample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	// Lab is auto-created as a group: 4 created (Production, Production/cf-v4,
	// Lab, Lab/gw-v6), 0 updated.
	if sum.Created != 4 || sum.Updated != 0 || sum.Disabled != 0 || sum.Deleted != 0 {
		t.Fatalf("summary = %+v", sum)
	}

	tr, byPath := mustTree(t, s)

	// Defaults landed on the root; unspecified root defaults survive.
	root := byPath["/"]
	if *root.Settings.IntervalS != 30 || *root.Settings.PingsPerInterval != 20 {
		t.Fatalf("root settings = %+v", root.Settings)
	}

	// Auto-created group.
	lab, ok := byPath["/Lab"]
	if !ok || lab.Host != nil || !lab.Enabled {
		t.Fatalf("Lab group = %+v", lab)
	}

	// Inheritance provenance: cf-v4 inherits interval from root, overrides pings.
	cf := byPath["/Production/cf-v4"]
	res, err := tr.Resolve(cf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.IntervalS.Effective != 30 || res.IntervalS.Source.Path != "/" {
		t.Fatalf("cf interval = %+v", res.IntervalS)
	}
	if res.PingsPerInterval.Effective != 40 || res.PingsPerInterval.Source.Path != "/Production/cf-v4" {
		t.Fatalf("cf pings = %+v", res.PingsPerInterval)
	}
}

func TestImportIdempotentAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(sample), false, false); err != nil {
		t.Fatal(err)
	}
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}

	// Importing the export into a fresh database yields a semantically
	// identical export.
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-import of export: %v\n%s", err, exported)
	}
	exported2, err := Export(ctx, s2)
	if err != nil {
		t.Fatal(err)
	}
	var f1, f2 File
	if err := toml.Unmarshal(exported, &f1); err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(exported2, &f2); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f1, f2) {
		t.Fatalf("export not stable across round trip:\n%s\n---\n%s", exported, exported2)
	}

	// Re-importing the same file into the same database changes nothing.
	sum, err := Import(ctx, s, []byte(sample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Created != 0 || sum.Disabled != 0 || sum.Deleted != 0 {
		t.Fatalf("second import summary = %+v", sum)
	}
}

func TestAbsenceDisablesAndPruneDeletes(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(sample), false, false); err != nil {
		t.Fatal(err)
	}

	smaller := `
[targets."Production/cf-v4"]
host = "1.1.1.1"
address_family = "v4"
`
	sum, err := Import(ctx, s, []byte(smaller), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Disabled != 2 { // Lab and Lab/gw-v6
		t.Fatalf("summary = %+v, want 2 disabled", sum)
	}
	_, byPath := mustTree(t, s)
	if byPath["/Lab/gw-v6"].Enabled || byPath["/Lab"].Enabled {
		t.Fatal("absent targets not disabled")
	}
	if !byPath["/Production"].Enabled { // still an ancestor of a file entry
		t.Fatal("kept ancestor was disabled")
	}

	sum, err = Import(ctx, s, []byte(smaller), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Deleted != 2 {
		t.Fatalf("summary = %+v, want 2 deleted", sum)
	}
	_, byPath = mustTree(t, s)
	if _, ok := byPath["/Lab"]; ok {
		t.Fatal("pruned target still present")
	}
}

func TestImportRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"host without family": "[targets.\"x\"]\nhost = \"1.1.1.1\"\n",
		"bad family":          "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"any\"\n",
		"bad probe mode":      "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\nprobe_mode = \"warp\"\n",
		"bad path":            "[targets.\"/x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n",
		"bad dscp":            "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\ndscp = 99\n",
	} {
		s := open(t)
		if _, err := Import(ctx, s, []byte(body), false, false); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

const withAlerts = `
[defaults]
interval_s = 30

[default_alerts."any loss"]
metric = "loss"
op = ">"
threshold = 5

[targets."Production/cf-v4"]
host = "1.1.1.1"
address_family = "v4"

[targets."Production/cf-v4".alerts."slow"]
metric = "p95"
op = ">"
threshold = 100
for_intervals = 5
clear_intervals = 2
`

// Alert rules are configuration too. A file that carried only half of it
// would be a trap for anyone managing this from a repository.
func TestAlertRulesImportAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	sum, err := Import(ctx, s, []byte(withAlerts), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.RulesCreated != 2 {
		t.Fatalf("created %d rules, want 2 (%+v)", sum.RulesCreated, sum)
	}

	rules, err := s.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]alert.Rule{}
	for _, r := range rules {
		byName[r.Name] = r
	}
	// The root rule landed on the root, so it covers everything.
	if r := byName["any loss"]; r.TargetID != 1 || r.Metric != alert.MetricLoss || r.Threshold != 5 {
		t.Errorf("root rule = %+v", r)
	}
	// Omitted hysteresis becomes the default rather than "fire immediately".
	if r := byName["any loss"]; r.For != 3 || r.ClearFor != 3 {
		t.Errorf("default hysteresis = for %d, clear %d; want 3 and 3", r.For, r.ClearFor)
	}
	if r := byName["slow"]; r.Metric != alert.MetricP95 || r.For != 5 || r.ClearFor != 2 {
		t.Errorf("node rule = %+v", r)
	}

	// Export must carry them back out, or the round trip silently loses them.
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-import: %v\n%s", err, exported)
	}
	again, err := s2.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 2 {
		t.Fatalf("round trip kept %d rules, want 2:\n%s", len(again), exported)
	}
	for _, r := range again {
		orig, ok := byName[r.Name]
		if !ok {
			t.Errorf("unexpected rule %q after round trip", r.Name)
			continue
		}
		if r.Metric != orig.Metric || r.Op != orig.Op || r.Threshold != orig.Threshold ||
			r.For != orig.For || r.ClearFor != orig.ClearFor || r.Enabled != orig.Enabled {
			t.Errorf("rule %q changed across the round trip: %+v vs %+v", r.Name, r, orig)
		}
	}
}

// A shape rule must be expressible in the file, or it cannot be managed
// declaratively at all: an import would refuse it, and one created in the UI
// would be disabled by the next import for being absent — which is exactly what
// happened on a real deployment before mode and baseline were carried here.
func TestShapeRulesRoundTripThroughTOML(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const withShape = `
[defaults]
interval_s = 60
pings_per_interval = 20

[targets."gw"]
host = "10.0.0.1"
address_family = "v4"

[targets."gw".alerts."shape shift"]
metric = "shape"
op = ">"
threshold = 4
mode = "auto"
baseline = "rolling"

[targets."gw".alerts."path split"]
metric = "bimodality"
op = ">"
threshold = 0.6
mode = "auto"
`
	if _, err := Import(ctx, s, []byte(withShape), false, false); err != nil {
		t.Fatalf("importing a shape rule: %v", err)
	}
	rules, err := s.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]alert.Rule{}
	for _, r := range rules {
		byName[r.Name] = r
	}
	if r := byName["shape shift"]; r.Metric != alert.MetricShape ||
		r.Mode != alert.ModeAuto || r.Baseline != alert.BaselineRolling || !r.Enabled {
		t.Fatalf("shape rule = %+v", r)
	}
	if r := byName["path split"]; r.Metric != alert.MetricBimodality || r.Mode != alert.ModeAuto {
		t.Fatalf("bimodality rule = %+v", r)
	}

	// And back out again: an export that dropped mode or baseline would produce
	// a file the next import refuses.
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-importing the export: %v\n%s", err, exported)
	}
	again, err := s2.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range again {
		orig := byName[r.Name]
		if r.Mode != orig.Mode || r.Baseline != orig.Baseline || r.Metric != orig.Metric {
			t.Errorf("rule %q changed across the round trip: %+v vs %+v", r.Name, r, orig)
		}
	}

	// A rule still in the file survives a re-import rather than being disabled,
	// which is the failure this whole test exists to prevent.
	if _, err := Import(ctx, s, []byte(withShape), false, false); err != nil {
		t.Fatal(err)
	}
	after, err := s.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range after {
		if !r.Enabled {
			t.Errorf("rule %q was disabled by a re-import of the file that defines it", r.Name)
		}
	}
}

// Absence disables rather than deletes, exactly as it does for targets, so an
// import of a file that omits alerts is recoverable instead of destructive.
func TestAlertRuleAbsenceDisablesAndPruneDeletes(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(withAlerts), false, false); err != nil {
		t.Fatal(err)
	}

	onlyTargets := `
[targets."Production/cf-v4"]
host = "1.1.1.1"
address_family = "v4"
`
	sum, err := Import(ctx, s, []byte(onlyTargets), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.RulesDisabled != 2 {
		t.Fatalf("disabled %d rules, want 2 (%+v)", sum.RulesDisabled, sum)
	}
	rules, err := s.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("rules were deleted without --prune: %d remain", len(rules))
	}
	for _, r := range rules {
		if r.Enabled {
			t.Errorf("rule %q is still enabled after being omitted", r.Name)
		}
	}

	sum, err = Import(ctx, s, []byte(onlyTargets), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.RulesDeleted != 2 {
		t.Fatalf("pruned %d rules, want 2 (%+v)", sum.RulesDeleted, sum)
	}
	if rules, err := s.ListAlertRules(ctx); err != nil || len(rules) != 0 {
		t.Fatalf("rules after prune = %v (err %v)", rules, err)
	}
}

// Protects what a rule accumulated from being read under another rule's terms.
// A file that gives an existing rule another metric keeps its name, and the
// import matched on the name and kept the id: the firing state of the p95 rule
// went on as the state of a median rule. Such a rule is replaced, so what it
// had is gone with it; an edit of anything else keeps the id and the state.
func TestImportingAnotherMetricUnderTheSameNameReplacesTheRule(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(withAlerts), false, false); err != nil {
		t.Fatal(err)
	}
	ids := func() map[string]alert.Rule {
		t.Helper()
		rules, err := s.ListAlertRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]alert.Rule{}
		for _, r := range rules {
			out[r.Name] = r
		}
		return out
	}
	before := ids()
	for _, r := range before {
		st := alert.State{RuleID: r.ID, TargetID: before["slow"].TargetID, Firing: true, Since: 1_756_400_000, LastTS: 1_756_400_000, Value: 120}
		if err := s.SaveAlertStates(ctx, []alert.State{st}); err != nil {
			t.Fatal(err)
		}
	}

	edited := strings.Replace(withAlerts, `metric = "p95"`, `metric = "median"`, 1)
	edited = strings.Replace(edited, "threshold = 5", "threshold = 7", 1)
	sum, err := Import(ctx, s, []byte(edited), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.RulesUpdated != 2 || sum.RulesCreated != 0 || sum.RulesDeleted != 0 {
		t.Errorf("summary %+v, want two rules updated and nothing else", sum)
	}
	after := ids()
	if len(after) != 2 || after["slow"].Metric != alert.MetricMedian {
		t.Fatalf("rules after the import: %+v", after)
	}
	if after["slow"].ID == before["slow"].ID {
		t.Errorf("the rule with another metric kept its id %d", after["slow"].ID)
	}
	if after["any loss"].ID != before["any loss"].ID || after["any loss"].Threshold != 7 {
		t.Errorf("the rule with another threshold: %+v, want the same id %d and threshold 7", after["any loss"], before["any loss"].ID)
	}
	states, err := s.ListAlertStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].RuleID != before["any loss"].ID || !states[0].Firing {
		t.Errorf("states after the import: %+v, want only the firing one of the rule that kept its metric", states)
	}
}

func TestAlertRuleValidationRejects(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"unknown metric": "[default_alerts.\"x\"]\nmetric = \"jitter\"\nop = \">\"\nthreshold = 1\n",
		"unknown op":     "[default_alerts.\"x\"]\nmetric = \"loss\"\nop = \"~\"\nthreshold = 1\n",
		"loss over 100":  "[default_alerts.\"x\"]\nmetric = \"loss\"\nop = \">\"\nthreshold = 400\n",
	} {
		s := open(t)
		if _, err := Import(ctx, s, []byte(body), false, false); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// An import that changes nothing must report that it changed nothing.
// Anything driving this from CI or config management — Ansible, a GitOps
// pipeline — decides whether it made a change from these counters, and a
// summary that claims six updates on every run makes the whole play a lie.
func TestReimportReportsNoChange(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	first, err := Import(ctx, s, []byte(sample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Created == 0 {
		t.Fatalf("the first import created nothing: %s", first)
	}

	again, err := Import(ctx, s, []byte(sample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Created != 0 || again.Updated != 0 || again.Disabled != 0 || again.Deleted != 0 ||
		again.RulesCreated != 0 || again.RulesUpdated != 0 ||
		again.RulesDisabled != 0 || again.RulesDeleted != 0 {
		t.Fatalf("re-importing an unchanged file reported work:\n%s", again)
	}
}

// …but a real edit must still be reported, or the counters would be useless
// in the other direction.
func TestReimportReportsAnActualChange(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(sample), false, false); err != nil {
		t.Fatal(err)
	}

	edited := strings.Replace(sample, "pings_per_interval = 40", "pings_per_interval = 41", 1)
	if edited == sample {
		t.Fatal("the fixture no longer contains the value this test edits")
	}
	got, err := Import(ctx, s, []byte(edited), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Updated != 1 {
		t.Fatalf("changing one target reported %d updates:\n%s", got.Updated, got)
	}
}

const agentSample = `
[targets."Edge"]
agents = ["local", "ams-01"]

[targets."Edge/cf-v4"]
host = "1.1.1.1"
address_family = "v4"
`

// An `agents` entry that names nothing must be refused. The failure it would
// otherwise cause is silent — nobody measures the target, and the empty graph
// is indistinguishable from one that is measured and never answers.
func TestImportRejectsUnknownAgent(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	_, err := Import(ctx, s, []byte(agentSample), false, false)
	if err == nil {
		t.Fatal("an agents list naming an unenrolled agent was accepted")
	}
	// The rejection has to be actionable: which name, and what does exist.
	for _, want := range []string{"ams-01", "enrolled agents are", "local"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
}

func TestImportAcceptsEnrolledAgent(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddAgent(ctx, "ams-01", pub); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, s, []byte(agentSample), false, false); err != nil {
		t.Fatalf("an enrolled agent was refused: %v", err)
	}
}

// The bootstrap case: the tree lands before the agents that will serve it.
func TestAllowUnknownAgentsDowngradesToAWarning(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	sum, err := Import(ctx, s, []byte(agentSample), false, true)
	if err != nil {
		t.Fatalf("with AllowUnknownAgents: %v", err)
	}
	if len(sum.Warnings) == 0 {
		t.Fatal("the unknown agent passed without even a warning")
	}
	if !strings.Contains(strings.Join(sum.Warnings, "\n"), "ams-01") {
		t.Errorf("warning does not name the agent: %v", sum.Warnings)
	}
}

// Both spellings must mean the same thing: configurations written before the
// array form existed are still out there.
func TestAgentListAcceptsBothSpellings(t *testing.T) {
	ctx := context.Background()
	arrayForm := `
[defaults]
agents = ["local"]

[targets."a"]
host = "1.1.1.1"
address_family = "v4"
`
	stringForm := strings.Replace(arrayForm, `agents = ["local"]`, `agents = "local"`, 1)

	s1, s2 := open(t), open(t)
	if _, err := Import(ctx, s1, []byte(arrayForm), false, false); err != nil {
		t.Fatalf("array form: %v", err)
	}
	if _, err := Import(ctx, s2, []byte(stringForm), false, false); err != nil {
		t.Fatalf("string form: %v", err)
	}
	e1, err := Export(ctx, s1)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := Export(ctx, s2)
	if err != nil {
		t.Fatal(err)
	}
	if string(e1) != string(e2) {
		t.Errorf("the two spellings exported differently:\n--- array ---\n%s\n--- string ---\n%s", e1, e2)
	}
	// And an export writes the array form, which is what the format wants.
	// The quoting style is go-toml's business; the brackets are the point.
	if !strings.Contains(string(e1), "agents = [") {
		t.Errorf("export did not use the array form:\n%s", e1)
	}
}

const grantSample = `
[targets."Klanten"]
title = "Klanten"

[targets."Klanten/GemeenteX"]
host = "198.51.100.1"
address_family = "v4"

[[grants]]
group = "gemeente-x"
path = "Klanten/GemeenteX"
role = "viewer"
`

func TestGrantsImportAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	sum, err := Import(ctx, s, []byte(grantSample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.GrantsCreated != 1 {
		t.Fatalf("created %d grants, want 1: %s", sum.GrantsCreated, sum)
	}
	got, err := s.ListGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Group != "gemeente-x" || got[0].Role != "viewer" {
		t.Fatalf("stored grants = %+v", got)
	}

	// Re-importing the same file changes nothing, and the export re-imports
	// into an identical state.
	again, err := Import(ctx, s, []byte(grantSample), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.GrantsCreated+again.GrantsUpdated+again.GrantsRemoved != 0 {
		t.Errorf("re-import reported grant work: %s", again)
	}
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exported), "gemeente-x") {
		t.Errorf("export lost the grants:\n%s", exported)
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-import of export: %v\n%s", err, exported)
	}
	round, err := s2.ListGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(round) != 1 || round[0].Group != got[0].Group || round[0].Role != got[0].Role {
		t.Errorf("round trip changed the grants: %+v -> %+v", got, round)
	}
}

// Absence removes a grant, unlike a target, which is disabled. A target's
// measurements are the product; a grant holds no data, and the dangerous
// direction for authorisation is the one that leaves stale access in place.
func TestAbsentGrantIsRemoved(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(grantSample), false, false); err != nil {
		t.Fatal(err)
	}
	withoutGrant := strings.Split(grantSample, "[[grants]]")[0] + "\n[[grants]]\ngroup = \"other\"\npath = \"Klanten\"\nrole = \"editor\"\n"
	sum, err := Import(ctx, s, []byte(withoutGrant), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.GrantsRemoved != 1 {
		t.Errorf("removed %d grants, want 1: %s", sum.GrantsRemoved, sum)
	}
	got, err := s.ListGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Group != "other" {
		t.Errorf("grants after the second import = %+v", got)
	}
}

// A file that never mentions grants must leave them alone: importing a
// targets-only file is not a request to revoke everyone's access.
func TestFileWithoutGrantsLeavesThemAlone(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := Import(ctx, s, []byte(grantSample), false, false); err != nil {
		t.Fatal(err)
	}
	targetsOnly := strings.Split(grantSample, "[[grants]]")[0]
	if _, err := Import(ctx, s, []byte(targetsOnly), false, false); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListGrants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("a targets-only import revoked access: %d grants left", len(got))
	}
}

func TestGrantRejectsUnknownPathAndRole(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	bad := strings.Replace(grantSample, `path = "Klanten/GemeenteX"`, `path = "Klanten/Nope"`, 1)
	if _, err := Import(ctx, s, []byte(bad), false, false); err == nil {
		t.Error("a grant on a nonexistent path was accepted")
	}
	bad = strings.Replace(grantSample, `role = "viewer"`, `role = "admin"`, 1)
	if _, err := Import(ctx, s, []byte(bad), false, false); err == nil {
		t.Error("a grant of the global admin role was accepted")
	}
}

// A key smokeng does not know is a mistake. Accepting it quietly is how
// `probe_type = "dns"` ends up in a file, changes nothing, and leaves the
// operator looking at ICMP measurements wondering why the resolver looks fine.
func TestUnknownSettingIsRefusedAndNamed(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	bad := `
[targets."a"]
host = "1.1.1.1"
address_family = "v4"
dns_rrtype = "A"
`
	_, err := Import(ctx, s, []byte(bad), false, false)
	if err == nil {
		t.Fatal("a misspelled setting was accepted")
	}
	// The error has to say which key, or it is a puzzle rather than a report.
	if !strings.Contains(err.Error(), "dns_rrtype") {
		t.Errorf("error does not name the offending key:\n%v", err)
	}
}

// The probe type and its settings have to survive a round trip, or a tree
// exported and re-imported quietly reverts to ICMP.
func TestProbeSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	src := `
[targets."DNS/quad9"]
host = "9.9.9.9"
address_family = "v4"
probe_type = "dns"
probe_port = 5353
dns_query = "example.org"
dns_rr_type = "AAAA"
`
	if _, err := Import(ctx, s, []byte(src), false, false); err != nil {
		t.Fatal(err)
	}
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"probe_type = 'dns'", "probe_port = 5353",
		"dns_query = 'example.org'", "dns_rr_type = 'AAAA'"} {
		if !strings.Contains(string(exported), want) {
			t.Errorf("export lost %q:\n%s", want, exported)
		}
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-import of export: %v", err)
	}
	targets, err := s2.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.Host == nil {
			continue
		}
		if tg.Settings.ProbeType == nil || *tg.Settings.ProbeType != "dns" {
			t.Errorf("probe_type did not survive the round trip: %v", tg.Settings.ProbeType)
		}
	}
}

// H1 regression: a boolean default in [defaults] must survive an import.
//
// overlayValues copies every inheritable default from the file onto the root
// row; tls_skip_verify was the one field it omitted, so setting it in
// [defaults] and importing silently changed nothing — a security-relevant
// setting the operator believed they had turned on. This also exercises the
// full round-trip, since an exported-then-reimported file must be stable.
func TestImportDefaultsTLSSkipVerify(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	const cfg = `
[defaults]
interval_s = 60
pings_per_interval = 20
probe_mode = "burst"
burst_gap_ms = 10
tls_skip_verify = true

[targets."Svc"]
host = "192.0.2.9"
address_family = "v4"
probe_type = "https"
`
	if _, err := Import(ctx, s, []byte(cfg), false, false); err != nil {
		t.Fatal(err)
	}

	_, byPath := mustTree(t, s)
	root := byPath["/"]
	if root.Settings.TLSSkipVerify == nil || !*root.Settings.TLSSkipVerify {
		t.Fatal("[defaults] tls_skip_verify = true was dropped on import; the root still verifies")
	}

	// And the leaf inherits it, which is the whole point of setting it on the
	// root — the operator's intent was every https target under it.
	tr, _ := mustTree(t, s)
	res, err := tr.Resolve(byPath["/Svc"].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TLSSkipVerify.Effective {
		t.Fatal("the https leaf did not inherit tls_skip_verify from the root")
	}

	// Round-trip: export and re-import must preserve it.
	data, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, data, false, false); err != nil {
		t.Fatalf("re-import of exported config: %v", err)
	}
	_, byPath2 := mustTree(t, s2)
	if v := byPath2["/"].Settings.TLSSkipVerify; v == nil || !*v {
		t.Fatal("tls_skip_verify did not survive an export/import round-trip")
	}
}

// An import is held to the limits a request through the API is, for what the
// file changes: a door that skips them would make them advisory.
func TestImportIsHeldToTheLimits(t *testing.T) {
	ctx := context.Background()
	entry := func(extra string) string {
		return "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n" + extra
	}
	for name, body := range map[string]string{
		"65535 pings":                 entry("pings_per_interval = 65535\n"),
		"a flood":                     entry("pings_per_interval = 1000\ninterval_s = 1\nburst_gap_ms = 0\n"),
		"a huge packet":               entry("packet_size = 65000\n"),
		"a timeout past the interval": entry("interval_s = 5\ntimeout_ms = 6000\npings_per_interval = 2\nburst_gap_ms = 1\n"),
		"retention of 1s":             entry("retention_s = 1\n"),
		"an interval overflow":        entry("interval_s = 9223372037\n"),
		"a host with a path":          "[targets.\"x\"]\nhost = \"a/b\"\naddress_family = \"v4\"\n",
		"a host with userinfo":        "[targets.\"x\"]\nhost = \"u@h\"\naddress_family = \"v4\"\n",
		"a name with a newline":       "[targets.\"a\\nb\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n",
		"a title with an override":    entry("title = \"a\\u202eb\"\n"),
	} {
		s := open(t)
		if _, err := Import(ctx, s, []byte(body), false, false); err == nil {
			t.Errorf("%s: the import was accepted", name)
		}
	}
	// The control: a file inside every limit.
	s := open(t)
	if _, err := Import(ctx, s, []byte(entry("pings_per_interval = 50\n")), false, false); err != nil {
		t.Errorf("an ordinary file was refused: %v", err)
	}
}

// What the file leaves alone is not held to a limit it predates. Restating a
// value already stored must not start failing the day a limit is added, or every
// repository that manages its targets this way breaks at once.
func TestImportDoesNotRefuseWhatItLeavesAlone(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	body := "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n"
	if _, err := Import(ctx, s, []byte(body), false, false); err != nil {
		t.Fatal(err)
	}
	// Written before the limit existed, directly.
	targets, err := s.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range targets {
		if targets[i].Name == "x" {
			targets[i].Settings.PacketSize = ptr(20000)
			if err := s.UpsertTarget(ctx, &targets[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	restated := body + "packet_size = 20000\n"
	if _, err := Import(ctx, s, []byte(restated), false, false); err != nil {
		t.Errorf("restating a stored value that is over a limit was refused: %v", err)
	}
	// Changing it to another value over the limit is checked.
	if _, err := Import(ctx, s, []byte(body+"packet_size = 30000\n"), false, false); err == nil {
		t.Error("changing a legacy value to another one over the limit was accepted")
	}
}

// The limits that depend on inheritance are held to the same rule. A leaf that
// already sends more than one target may, and that the file restates unchanged,
// is not refused; making it send more is.
func TestImportDoesNotRefuseALoadItLeavesAlone(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	fast := "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n"
	load := "pings_per_interval = 900\ninterval_s = 2\nburst_gap_ms = 1\n" // 450 a second
	if _, err := Import(ctx, s, []byte(fast), false, false); err != nil {
		t.Fatal(err)
	}
	targets, err := s.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range targets {
		if targets[i].Name == "x" {
			targets[i].Settings.PingsPerInterval = ptr(900)
			targets[i].Settings.IntervalS = ptr(2)
			targets[i].Settings.BurstGapMS = ptr(1)
			if err := s.UpsertTarget(ctx, &targets[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := Import(ctx, s, []byte(fast+load), false, false); err != nil {
		t.Errorf("restating a load that is already stored was refused: %v", err)
	}
	if _, err := Import(ctx, s, []byte(fast+"pings_per_interval = 950\ninterval_s = 2\nburst_gap_ms = 1\n"), false, false); err == nil {
		t.Error("raising a load that was already over the limit was accepted")
	}
}

func ptr[T any](v T) *T { return &v }

// Deleting a target deletes the rules defined on it, and the summary says so,
// whether or not they were also in the file.
func TestPruningATargetCountsItsRules(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const withRule = "[targets.\"x\"]\nhost = \"1.1.1.1\"\naddress_family = \"v4\"\n" +
		"[targets.\"x\".alerts.loss]\nmetric = \"loss\"\nop = \">\"\nthreshold = 5\n"
	if _, err := Import(ctx, s, []byte(withRule), false, false); err != nil {
		t.Fatal(err)
	}
	sum, err := Import(ctx, s, []byte(""), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Deleted != 1 || sum.RulesDeleted != 1 {
		t.Errorf("pruned %d target(s) and %d rule(s), want 1 and 1 (%+v)", sum.Deleted, sum.RulesDeleted, sum)
	}
	if rules, err := s.ListAlertRules(ctx); err != nil || len(rules) != 0 {
		t.Errorf("rules after pruning their target = %v (err %v)", rules, err)
	}
}

// Defaults overlay the root: a provided key replaces, an absent one leaves the
// root's value alone, and agents given as an array arrive as the tree's string.
func TestOverlayValuesKeepsWhatIsNotProvided(t *testing.T) {
	one, two := 1, 2
	dst := tree.Settings{IntervalS: &one, PingsPerInterval: &one}
	overlayValues(&dst, Values{PingsPerInterval: &two, Agents: AgentList{"local", "ams-01"}})
	if *dst.IntervalS != 1 || *dst.PingsPerInterval != 2 {
		t.Errorf("interval_s=%d pings=%d, want 1 and 2", *dst.IntervalS, *dst.PingsPerInterval)
	}
	if dst.Agents == nil || *dst.Agents != "local ams-01" {
		t.Errorf("agents = %v, want \"local ams-01\"", dst.Agents)
	}
}

// Severity defaults to warning, round-trips when it is anything else, and a typo
// is refused rather than slipping past every route downstream.
func TestRuleSeverityRoundTripsThroughTOML(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const file = `
[defaults]
interval_s = 60
pings_per_interval = 20

[targets."gw"]
host = "10.0.0.1"
address_family = "v4"

[targets."gw".alerts."uplink down"]
metric = "loss"
op = ">"
threshold = 50
severity = "critical"

[targets."gw".alerts."slow"]
metric = "median"
op = ">"
threshold = 40
`
	if _, err := Import(ctx, s, []byte(file), false, false); err != nil {
		t.Fatal(err)
	}
	rules, err := s.ListAlertRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]alert.Severity{}
	for _, r := range rules {
		got[r.Name] = r.Severity
	}
	if got["uplink down"] != alert.SeverityCritical || got["slow"] != alert.SeverityWarning {
		t.Fatalf("severities = %v, want critical and the default warning", got)
	}

	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if out := string(exported); !strings.Contains(out, `severity = 'critical'`) ||
		strings.Count(out, "severity") != 1 {
		t.Errorf("export should name critical and leave the default out:\n%s", out)
	}

	typo := strings.Replace(file, `"critical"`, `"critcal"`, 1)
	if _, err := Import(ctx, open(t), []byte(typo), false, false); err == nil {
		t.Error("a misspelt severity was accepted")
	}
}

// Protects "both" in the TOML: it imports, it is exported as written, and
// importing the export gives the same target. A literal host with it is refused
// at import, with the hint, since the file goes through the same validation as
// the API.
func TestAddressFamilyBothImportsExportsAndRefusesALiteral(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const dual = "[targets.\"Lab/dual\"]\nhost = \"dual.example.net\"\naddress_family = \"both\"\n"
	if _, err := Import(ctx, s, []byte(dual), false, false); err != nil {
		t.Fatal(err)
	}
	_, byPath := mustTree(t, s)
	n, ok := byPath["/Lab/dual"]
	if !ok || n.AddressFamily == nil || *n.AddressFamily != "both" {
		t.Fatalf("imported target = %+v, want address_family both", n)
	}
	if got := n.Families(); !reflect.DeepEqual(got, []tree.Family{tree.FamilyV4, tree.FamilyV6}) {
		t.Errorf("Families = %v", got)
	}
	exported, err := Export(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exported), `address_family = 'both'`) && !strings.Contains(string(exported), `address_family = "both"`) {
		t.Errorf("export does not carry both:\n%s", exported)
	}
	s2 := open(t)
	if _, err := Import(ctx, s2, exported, false, false); err != nil {
		t.Fatalf("re-import of export: %v\n%s", err, exported)
	}
	if _, byPath := mustTree(t, s2); byPath["/Lab/dual"].AddressFamily == nil || *byPath["/Lab/dual"].AddressFamily != "both" {
		t.Errorf("round trip lost both: %+v", byPath["/Lab/dual"])
	}

	_, err = Import(ctx, open(t), []byte("[targets.\"x\"]\nhost = \"192.0.2.1\"\naddress_family = \"both\"\n"), false, false)
	if err == nil || !strings.Contains(err.Error(), "hostname") {
		t.Errorf("both with a literal host: %v, want the hostname hint", err)
	}
}
