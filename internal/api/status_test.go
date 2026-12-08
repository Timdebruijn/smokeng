package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// statusEnv is a store with a manager, for building what the status route is
// asked about: targets, agents, stored intervals, rules and firing alerts.
type statusEnv struct {
	t   *testing.T
	st  *store.SQLite
	mgr *alert.Manager
	now int64
}

func newStatusEnv(t *testing.T) *statusEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "status.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &statusEnv{t: t, st: st, mgr: alert.NewManager(st, nil), now: time.Now().Unix()}
}

func (e *statusEnv) target(name string, family string, s tree.Settings) int64 {
	e.t.Helper()
	root := int64(1)
	n := tree.Target{ParentID: &root, Name: name, Host: new(name + ".example.test"), AddressFamily: &family, Enabled: true, Settings: s}
	if err := e.st.UpsertTarget(context.Background(), &n); err != nil {
		e.t.Fatal(err)
	}
	return n.ID
}

func (e *statusEnv) agent(name string, features *string) int64 {
	e.t.Helper()
	pub := make([]byte, 32)
	pub[0], pub[1] = byte(len(name)), name[0]
	rec, err := e.st.AddAgent(context.Background(), name, pub)
	if err != nil {
		e.t.Fatal(err)
	}
	if features != nil {
		if err := e.st.SetAgentFeatures(context.Background(), rec.ID, *features); err != nil {
			e.t.Fatal(err)
		}
	}
	return rec.ID
}

// measure stores one interval that started age seconds ago.
func (e *statusEnv) measure(tid, aid int64, fam tree.Family, age int64, sent, received int, flags uint8) {
	e.t.Helper()
	samples := make([]uint32, received)
	for i := range samples {
		samples[i] = uint32(10_000 + 100*i) // 10.0 ms and up
	}
	m := store.Measurement{TargetID: tid, AgentID: aid, Family: fam, TS: e.now - age, Sent: sent, Received: received, Flags: flags, Samples: samples}
	if err := e.st.WriteMeasurements(context.Background(), []store.Measurement{m}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *statusEnv) rule(tid int64, name string, metric alert.Metric, threshold float64, sev alert.Severity) int64 {
	e.t.Helper()
	r := alert.Rule{TargetID: tid, Name: name, Metric: metric, Op: alert.OpGreater, Threshold: threshold,
		For: 1, ClearFor: 1, Enabled: true, Severity: sev}
	if err := e.st.UpsertAlertRule(context.Background(), &r); err != nil {
		e.t.Fatal(err)
	}
	return r.ID
}

// fire makes every rule on the series fire by observing a fully lost interval.
// It reloads the manager, so call it after the rules exist.
func (e *statusEnv) fire(tid, aid int64, fam tree.Family) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.mgr.Reload(ctx); err != nil {
		e.t.Fatal(err)
	}
	e.mgr.Observe(ctx, []alert.Input{{TargetID: tid, AgentID: aid, Family: fam, TS: e.now - 60,
		Sent: 10, Received: 0, LossTrusted: true, RTTTrusted: true}})
}

func (e *statusEnv) handler(opts Options) http.Handler {
	e.t.Helper()
	if err := e.mgr.Reload(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	opts.Alerts = e.mgr
	return New(e.st, opts, fstest.MapFS{})
}

type statusResp struct {
	Schema      int            `json:"schema"`
	GeneratedAt int64          `json:"generated_at"`
	Series      []statusSeries `json:"series"`
	raw         map[string]any
}

func getStatus(t *testing.T, h http.Handler, bearer string) statusResp {
	t.Helper()
	rec := tokReq(h, "GET", "/api/v1/status", bearer, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/status = %d: %s", rec.Code, rec.Body)
	}
	var r statusResp
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &r.raw); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r statusResp) one(t *testing.T, name string) statusSeries {
	t.Helper()
	for _, s := range r.Series {
		if s.Name == name {
			return s
		}
	}
	var have []string
	for _, s := range r.Series {
		have = append(have, s.Name)
	}
	t.Fatalf("no series %q in %v", name, have)
	return statusSeries{}
}

func (r statusResp) names() []string {
	var out []string
	for _, s := range r.Series {
		out = append(out, s.Name)
	}
	return out
}

// Pins the wire format: every documented field, with its JSON type, on a series
// that has all of them. A rename or a type change fails here, not in a
// monitoring tool's parser.
func TestStatusContract(t *testing.T) {
	e := newStatusEnv(t)
	tid := e.target("gateway", "v4", tree.Settings{})
	e.measure(tid, 0, tree.FamilyV4, 60, 20, 18, 0)
	rid := e.rule(tid, "loss", alert.MetricLoss, 5, alert.SeverityCritical)
	e.fire(tid, 0, tree.FamilyV4)
	if _, err := e.mgr.Acknowledge(context.Background(), rid, tid, 0, tree.FamilyV4, true, "ops@example.test"); err != nil {
		t.Fatal(err)
	}
	h := e.handler(Options{ExternalURL: "https://smoke.example.test"})

	rec := tokReq(h, "GET", "/api/v1/status", "", nil)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema      float64          `json:"schema"`
		GeneratedAt float64          `json:"generated_at"`
		Series      []map[string]any `json:"series"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Schema != 1 || doc.GeneratedAt < float64(e.now) || len(doc.Series) != 1 {
		t.Fatalf("top level: %s", rec.Body)
	}
	s := doc.Series[0]
	kinds := map[string]string{
		"key": "string", "name": "string", "path": "string", "host": "string", "target_id": "number",
		"agent": "string", "agent_id": "number", "family": "string", "probe_type": "string",
		"interval_s": "number", "state": "string", "summary": "string", "measured_at": "number",
		"metrics": "object", "rules": "number", "alerts": "array", "url": "string",
	}
	for field, want := range kinds {
		if got := jsonKind(s[field]); got != want {
			t.Errorf("series.%s is %s, want %s (in %v)", field, got, want, s)
		}
	}
	if len(s) != len(kinds) {
		t.Errorf("series has %d fields, the contract %d (reason and detail appear only when unknown): %v", len(s), len(kinds), s)
	}
	metrics := s["metrics"].(map[string]any)
	for _, f := range []string{"median_ms", "p95_ms", "spread_ms", "loss_pct"} {
		if jsonKind(metrics[f]) != "number" {
			t.Errorf("metrics.%s is %s, want number", f, jsonKind(metrics[f]))
		}
	}
	a := s["alerts"].([]any)[0].(map[string]any)
	akinds := map[string]string{
		"rule_id": "number", "rule": "string", "metric": "string", "severity": "string", "value": "number",
		"since": "number", "acked": "bool", "acked_by": "string", "silenced": "bool",
	}
	for field, want := range akinds {
		if got := jsonKind(a[field]); got != want {
			t.Errorf("alert.%s is %s, want %s (in %v)", field, got, want, a)
		}
	}
	if len(a) != len(akinds) {
		t.Errorf("alert has %d fields, the contract %d: %v", len(a), len(akinds), a)
	}
	// The values a tool keys on.
	if s["key"] != num(tid)+":0:v4" || s["name"] != "/gateway" || s["agent"] != "local" || s["family"] != "v4" ||
		s["state"] != "critical" || s["url"] != "https://smoke.example.test/?target="+num(tid) || a["acked_by"] != "ops@example.test" {
		t.Errorf("unexpected values: %v", s)
	}

	// An unknown series carries its reason, and says it instead of inventing metrics.
	e2 := newStatusEnv(t)
	e2.target("fresh", "v4", tree.Settings{})
	u := getStatus(t, e2.handler(Options{}), "").raw["series"].([]any)[0].(map[string]any)
	if u["state"] != "unknown" || u["reason"] != "no_data" || jsonKind(u["summary"]) != "string" || len(u["metrics"].(map[string]any)) != 0 {
		t.Errorf("unknown series: %v", u)
	}
	if !strings.HasPrefix(u["url"].(string), "/?target=") {
		t.Errorf("url without external-url = %v", u["url"])
	}
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "missing"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "?"
}

func TestStatusStates(t *testing.T) {
	e := newStatusEnv(t)
	local, remote := int64(0), e.agent("ams", new(""))
	fam := tree.FamilyV4

	// not_measured: the settings cannot be probed, and an agent that did not
	// announce a later probe type.
	e.target("noport", "v4", tree.Settings{ProbeType: new("tcp")})
	quicLocal := e.target("quic-local", "v4", tree.Settings{ProbeType: new("quic")})
	e.measure(quicLocal, 0, fam, 30, 20, 20, 0)
	quicRemote := e.target("quic-remote", "v4", tree.Settings{ProbeType: new("quic"), Agents: new("ams")})
	e.measure(quicRemote, remote, fam, 30, 20, 20, 0) // data does not rescue it

	e.target("nodata", "v4", tree.Settings{})

	// Age counts from the end of the interval (start + 60 s). An interval that
	// ended 140 s ago is stale for the local prober (2 x 60) and not for an
	// agent (2 x 75).
	both := e.target("both", "v4", tree.Settings{Agents: new("local ams")})
	e.measure(both, local, fam, 200, 20, 20, 0)
	e.measure(both, remote, fam, 200, 20, 20, 0)
	staleRemote := e.target("stale-remote", "v4", tree.Settings{Agents: new("ams")})
	e.measure(staleRemote, remote, fam, 230, 20, 20, 0)
	// Started 130 s ago, ended 70 s ago: the next one is a little late, which
	// is not stale.
	lateWrite := e.target("late-write", "v4", tree.Settings{})
	e.measure(lateWrite, local, fam, 130, 20, 20, 0)

	unsent := e.target("unsent", "v4", tree.Settings{})
	e.measure(unsent, local, fam, 30, 0, 0, store.FlagSendFailed)

	overflow := e.target("overflow", "v4", tree.Settings{})
	e.measure(overflow, local, fam, 30, 20, 15, store.FlagSocketOverflow)
	clockstep := e.target("clockstep", "v4", tree.Settings{})
	e.measure(clockstep, local, fam, 30, 20, 15, store.FlagClockStep)
	both2 := e.target("untrusted", "v4", tree.Settings{})
	e.measure(both2, local, fam, 30, 20, 15, store.FlagClockStep|store.FlagSocketOverflow)

	// Alerts. Each target has its own rule, and fires it.
	mk := func(name string, sev alert.Severity, extra func(tid, rid int64)) {
		tid := e.target(name, "v4", tree.Settings{})
		e.measure(tid, local, fam, 30, 10, 0, 0)
		rid := e.rule(tid, "loss", alert.MetricLoss, 5, sev)
		e.fire(tid, local, fam)
		if extra != nil {
			extra(tid, rid)
		}
	}
	mk("crit", alert.SeverityCritical, nil)
	mk("warn", alert.SeverityWarning, nil)
	mk("info", alert.SeverityInfo, nil)
	mk("acked", alert.SeverityCritical, func(tid, rid int64) {
		if _, err := e.mgr.Acknowledge(context.Background(), rid, tid, local, fam, true, "ops@example.test"); err != nil {
			t.Fatal(err)
		}
	})
	mk("silenced", alert.SeverityCritical, func(tid, _ int64) {
		_, err := e.mgr.AddSilence(context.Background(), alert.Silence{TargetID: &tid, StartsAt: e.now - 100, EndsAt: e.now + 3600, Reason: "maintenance"})
		if err != nil {
			t.Fatal(err)
		}
	})
	// Critical and warning together: the worse one wins.
	worst := e.target("worst", "v4", tree.Settings{})
	e.measure(worst, local, fam, 30, 10, 0, 0)
	e.rule(worst, "a-warn", alert.MetricLoss, 5, alert.SeverityWarning)
	e.rule(worst, "b-crit", alert.MetricLoss, 50, alert.SeverityCritical)
	e.fire(worst, local, fam)

	healthy := e.target("healthy", "v4", tree.Settings{})
	e.measure(healthy, local, fam, 30, 20, 20, 0)
	e.rule(healthy, "loss", alert.MetricLoss, 5, alert.SeverityCritical)
	norules := e.target("norules", "v4", tree.Settings{})
	e.measure(norules, local, fam, 30, 20, 20, 0)

	got := getStatus(t, e.handler(Options{}), "")

	check := func(name, state, reason string) statusSeries {
		t.Helper()
		s := got.one(t, name)
		if s.State != state || s.Reason != reason {
			t.Errorf("%s: state %q reason %q, want %q %q (summary %q)", name, s.State, s.Reason, state, reason, s.Summary)
		}
		return s
	}
	if s := check("/noport", "unknown", "not_measured"); !strings.Contains(s.Detail, "probe_port") || s.MeasuredAt != nil {
		t.Errorf("noport: %+v", s)
	}
	check("/quic-local", "ok", "") // the master measures every type it knows
	if s := check("/quic-remote", "unknown", "not_measured"); !strings.Contains(s.Detail, "ams") || !strings.Contains(s.Detail, "quic") {
		t.Errorf("quic-remote detail = %q", s.Detail)
	}
	if s := check("/nodata", "unknown", "no_data"); s.MeasuredAt != nil || s.Summary == "" {
		t.Errorf("nodata: %+v", s)
	}
	if s := check("/both @local", "unknown", "stale"); !strings.Contains(s.Summary, "2 min") || s.MeasuredAt == nil || s.Metrics != (statusMetrics{}) {
		t.Errorf("both @local: %+v", s)
	}
	check("/both @ams", "ok", "")
	check("/stale-remote", "unknown", "stale")
	check("/late-write", "ok", "")
	check("/unsent", "unknown", "no_probes_sent")

	// Untrusted figures are left out, not shown as zero.
	if m := check("/overflow", "ok", "").Metrics; m.LossPct != nil || m.MedianMS == nil || m.P95MS == nil || m.SpreadMS == nil {
		t.Errorf("overflow metrics = %+v, want RTT only", m)
	}
	if m := check("/clockstep", "ok", "").Metrics; m.LossPct == nil || *m.LossPct != 25 || m.MedianMS != nil || m.P95MS != nil || m.SpreadMS != nil {
		t.Errorf("clockstep metrics = %+v, want loss only", m)
	}
	if s := check("/untrusted", "ok", ""); s.Metrics != (statusMetrics{}) || s.Summary == "" {
		t.Errorf("untrusted: %+v", s)
	}

	if s := check("/crit", "critical", ""); len(s.Alerts) != 1 || s.Alerts[0].Severity != "critical" || s.Alerts[0].Value != 100 ||
		!strings.HasPrefix(s.Summary, "CRIT: loss > 5% (100%)") {
		t.Errorf("crit: %+v", s)
	}
	if s := check("/warn", "warning", ""); !strings.HasPrefix(s.Summary, "WARN: ") {
		t.Errorf("warn summary = %q", s.Summary)
	}
	if s := check("/info", "ok", ""); !strings.Contains(s.Summary, "INFO: ") || len(s.Alerts) != 1 {
		t.Errorf("info: %+v", s)
	}
	// An acknowledged alert still counts, and is said so.
	if s := check("/acked", "critical", ""); !s.Alerts[0].Acked || !strings.Contains(s.Summary, "(acked by ops@example.test)") {
		t.Errorf("acked: %+v", s)
	}
	// A silenced one does not count, and is still listed.
	if s := check("/silenced", "ok", ""); len(s.Alerts) != 1 || !s.Alerts[0].Silenced || !strings.Contains(s.Summary, "silenced: CRIT") {
		t.Errorf("silenced: %+v", s)
	}
	if s := check("/worst", "critical", ""); len(s.Alerts) != 2 || s.Alerts[0].Severity != "critical" || s.Rules != 2 {
		t.Errorf("worst: %+v", s)
	}
	if s := check("/healthy", "ok", ""); s.Rules != 1 || len(s.Alerts) != 0 || s.Summary != "median 11 ms, loss 0%" || s.Metrics.LossPct == nil || *s.Metrics.LossPct != 0 {
		t.Errorf("healthy: %+v", s)
	}
	if s := check("/norules", "ok", ""); s.Rules != 0 || !strings.HasSuffix(s.Summary, "; no alert rules") {
		t.Errorf("norules: %+v", s)
	}
}

func TestStatusNamesSayOnlyWhatIsAmbiguous(t *testing.T) {
	e := newStatusEnv(t)
	e.agent("ams", nil)
	e.target("one", "v4", tree.Settings{})
	e.target("fam", "both", tree.Settings{})
	e.target("agents", "v6", tree.Settings{Agents: new("local ams")})
	e.target("all", "both", tree.Settings{Agents: new("local ams")})
	e.target("amsonly", "v4", tree.Settings{Agents: new("ams")})

	got := getStatus(t, e.handler(Options{}), "")
	want := []string{
		"/agents @ams", "/agents @local",
		"/all @ams v4", "/all @local v4", "/all @local v6",
		"/amsonly", "/fam v4", "/fam v6", "/one",
	}
	if g := got.names(); strings.Join(g, "|") != strings.Join(want, "|") {
		t.Errorf("names =\n%v\nwant\n%v", g, want)
	}
	for _, s := range got.Series {
		if s.Name == "/all @local v6" && s.Key != num(s.TargetID)+":"+num(s.AgentID)+":v6" {
			t.Errorf("key = %q", s.Key)
		}
	}
}

func TestStatusLeavesOutWhatIsNotMeasured(t *testing.T) {
	e := newStatusEnv(t)
	root := int64(1)
	grp := tree.Target{ParentID: &root, Name: "grp", Enabled: true}
	if err := e.st.UpsertTarget(context.Background(), &grp); err != nil {
		t.Fatal(err)
	}
	off := e.target("off", "v4", tree.Settings{})
	hidden := e.target("hidden", "v4", tree.Settings{})
	e.agent("gone", nil)
	e.target("noagent", "v4", tree.Settings{Agents: new("gone")})
	if err := e.st.SetAgentEnabled(context.Background(), 1, false); err != nil {
		t.Fatal(err)
	}
	for id, f := range map[int64]func(*tree.Target){
		off:    func(n *tree.Target) { n.Enabled = false },
		hidden: func(n *tree.Target) { n.Hidden = true },
	} {
		targets, _ := e.st.ListTargets(context.Background())
		for _, n := range targets {
			if n.ID == id {
				f(&n)
				if err := e.st.UpsertTarget(context.Background(), &n); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	got := getStatus(t, e.handler(Options{}), "").names()
	// Hidden only hides from the graph list; it is still measured. A group, a
	// disabled target and one whose only agent is disabled are not.
	if strings.Join(got, "|") != "/hidden" {
		t.Errorf("series = %v, want only /hidden", got)
	}
}

func TestStatusScope(t *testing.T) {
	f := twoCustomers(t)
	e := &statusEnv{t: t, st: f.st, mgr: alert.NewManager(f.st, nil), now: time.Now().Unix()}
	ctx := context.Background()
	for _, id := range []int64{f.hstA, f.hstB} {
		// Three lossy intervals fire the fixture's loss rule (for 3).
		e.measure(id, 0, tree.FamilyV4, 60, 10, 0, 0)
	}
	if err := e.mgr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{f.hstA, f.hstB} {
		for i := int64(3); i >= 1; i-- {
			e.mgr.Observe(ctx, []alert.Input{{TargetID: id, Family: tree.FamilyV4, TS: e.now - 60*i, Sent: 10, LossTrusted: true, RTTTrusted: true}})
		}
	}
	rules, _ := f.st.ListAlertRules(ctx)
	for _, r := range rules {
		if _, err := e.mgr.Acknowledge(ctx, r.ID, r.TargetID, 0, tree.FamilyV4, true, "ops@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	whole := mint(t, f.st, "whole", nil, []string{store.CapStatus}, nil)
	scoped := mint(t, f.st, "scoped", &f.groupA, []string{store.CapStatus}, nil)

	build := func(sess *auth.Session) http.Handler {
		return New(f.st, Options{Alerts: e.mgr, DefaultRole: auth.RoleNone, Auth: &fakeAuth{session: sess}}, fstest.MapFS{})
	}
	ackedBy := func(r statusResp, target int64) string {
		t.Helper()
		for _, s := range r.Series {
			if s.TargetID == target {
				if len(s.Alerts) != 1 || !s.Alerts[0].Acked || s.Alerts[0].AckedBy == nil {
					t.Fatalf("target %d alerts: %+v", target, s.Alerts)
				}
				return *s.Alerts[0].AckedBy
			}
		}
		t.Fatalf("target %d not listed", target)
		return ""
	}

	// A token for a subtree: that subtree alone, nothing of the other, and no name
	// behind an acknowledgement. It has no session at all.
	h := build(nil)
	r := getStatus(t, h, scoped.Plaintext)
	if len(r.Series) != 1 || r.Series[0].TargetID != f.hstA || r.Series[0].State != "warning" {
		t.Fatalf("scoped token: %+v", r.Series)
	}
	if ackedBy(r, f.hstA) != "" {
		t.Error("a token must not learn who acknowledged")
	}
	rec := tokReq(h, "GET", "/api/v1/status", scoped.Plaintext, nil)
	if strings.Contains(rec.Body.String(), "GemeenteB") || strings.Contains(rec.Body.String(), "198.51.100.2") {
		t.Errorf("scoped token saw the other customer: %s", rec.Body)
	}
	if r := getStatus(t, h, whole.Plaintext); len(r.Series) != 2 || ackedBy(r, f.hstA) != "" {
		t.Errorf("whole-tree token: %+v", r.Series)
	}
	if rec := tokReq(h, "GET", "/api/v1/status", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d", rec.Code)
	}

	// A viewer of a subtree: that subtree, and no name. An editor of it: the name.
	g := store.Grant{Group: "team-a", TargetID: f.groupA, Role: "viewer"}
	if err := f.st.UpsertGrant(ctx, &g); err != nil {
		t.Fatal(err)
	}
	sess := &auth.Session{Subject: "u", Role: auth.RoleViewer, Groups: []string{"team-a"}, Expires: 1 << 40}
	r = getStatus(t, build(sess), "")
	if len(r.Series) != 1 || r.Series[0].TargetID != f.hstA || ackedBy(r, f.hstA) != "" {
		t.Errorf("viewer of a subtree: %+v", r.Series)
	}
	g.Role = "editor"
	if err := f.st.UpsertGrant(ctx, &g); err != nil {
		t.Fatal(err)
	}
	if r = getStatus(t, build(sess), ""); ackedBy(r, f.hstA) != "ops@example.test" {
		t.Errorf("editor of a subtree should see who acknowledged")
	}

	// A global admin: everything, with names.
	admin := &auth.Session{Subject: "a", Role: auth.RoleAdmin, Expires: 1 << 40}
	if r = getStatus(t, build(admin), ""); len(r.Series) != 2 || ackedBy(r, f.hstB) != "ops@example.test" {
		t.Errorf("admin: %+v", r.Series)
	}

	// A session with no grant sees nothing; the route answers rather than refuses.
	nobody := &auth.Session{Subject: "n", Role: auth.RoleViewer, Groups: []string{"nobody"}, Expires: 1 << 40}
	if r = getStatus(t, build(nobody), ""); len(r.Series) != 0 {
		t.Errorf("no grant: %+v", r.Series)
	}
}

func TestStatusFigure(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 0.015: "0.015", 0.5: "0.5", 12.34: "12.3", 12: "12", 99.96: "100", 150.4: "150", 33.3333: "33.3"} {
		if got := figure(in); got != want {
			t.Errorf("figure(%v) = %q, want %q", in, got, want)
		}
	}
}

// An agent that did not announce "both" measures a both-family target over its
// default family only; listing v6 for it would be a series with no data, ever.
func TestStatusFamiliesFollowWhatTheAgentMeasures(t *testing.T) {
	e := newStatusEnv(t)
	e.agent("old", new("quic"))
	e.agent("new", new("quic,both"))
	e.target("dual", "both", tree.Settings{Agents: new("local old new")})
	var names []string
	for _, s := range getStatus(t, e.handler(Options{}), "").Series {
		names = append(names, s.Name)
	}
	want := []string{"/dual @local v4", "/dual @local v6", "/dual @new v4", "/dual @new v6", "/dual @old v4"}
	if !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
}

// A rule on a node above the caller's scope fires on their series: the state
// shows it, its name and threshold do not.
func TestStatusHidesRulesFromAboveTheScope(t *testing.T) {
	e := newStatusEnv(t)
	tid := e.target("leaf", "v4", tree.Settings{})
	e.rule(1, "root-loss-rule", alert.MetricLoss, 7, alert.SeverityCritical)
	e.fire(tid, 0, tree.FamilyV4)
	e.measure(tid, 0, tree.FamilyV4, 60, 10, 0, 0)
	tok := mint(t, e.st, "leaf-only", &tid, []string{store.CapStatus}, nil)
	h := e.handler(Options{Auth: &fakeAuth{}})
	rec := tokReq(h, "GET", "/api/v1/status", tok.Plaintext, nil)
	if body := rec.Body.String(); strings.Contains(body, "root-loss-rule") || strings.Contains(body, "> 7") {
		t.Errorf("a scoped token saw a rule from above its scope: %s", body)
	}
	r := getStatus(t, h, tok.Plaintext)
	if len(r.Series) != 1 || r.Series[0].State != "critical" || len(r.Series[0].Alerts) != 1 || r.Series[0].Alerts[0].RuleID != 0 {
		t.Errorf("series = %+v", r.Series)
	}
}
