package api

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/ingest"
	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// statusSchema is the version of the GET /api/v1/status contract. Fields are
// only ever added; anything else bumps it (docs/api.md, "Status (stable)").
const statusSchema = 1

// statusStaleAfter is how many cadences without a new interval make a series
// stale, as agentLateAfter does for an agent.
const statusStaleAfter = 2

// State and reason words of the contract. A monitoring tool maps on these.
const (
	stateOK, stateWarning, stateCritical, stateUnknown = "ok", "warning", "critical", "unknown"

	reasonNotMeasured, reasonStale, reasonNoData, reasonNoProbesSent = "not_measured", "stale", "no_data", "no_probes_sent"
)

type statusSeries struct {
	Key        string          `json:"key"`
	Name       string          `json:"name"`
	Path       string          `json:"path"`
	Host       string          `json:"host"`
	TargetID   int64           `json:"target_id"`
	Agent      string          `json:"agent"`
	AgentID    int64           `json:"agent_id"`
	Family     string          `json:"family"`
	ProbeType  string          `json:"probe_type"`
	IntervalS  int             `json:"interval_s"`
	State      string          `json:"state"`
	Summary    string          `json:"summary"`
	Reason     string          `json:"reason,omitempty"`
	Detail     string          `json:"detail,omitempty"`
	MeasuredAt *int64          `json:"measured_at,omitempty"`
	Metrics    statusMetrics   `json:"metrics"`
	Rules      int             `json:"rules"`
	Alerts     []statusAlert   `json:"alerts"`
	URL        string          `json:"url"`
	sortKey    store.SeriesKey // not serialised
}

type statusMetrics struct {
	MedianMS *float64 `json:"median_ms,omitempty"`
	P95MS    *float64 `json:"p95_ms,omitempty"`
	SpreadMS *float64 `json:"spread_ms,omitempty"`
	LossPct  *float64 `json:"loss_pct,omitempty"`
}

type statusAlert struct {
	RuleID   int64   `json:"rule_id"`
	Rule     string  `json:"rule"`
	Metric   string  `json:"metric"`
	Severity string  `json:"severity"`
	Value    float64 `json:"value"`
	Since    int64   `json:"since,omitempty"`
	Acked    bool    `json:"acked"`
	AckedBy  *string `json:"acked_by,omitempty"`
	Silenced bool    `json:"silenced"`

	short string // condition and value for the summary
}

// handleStatus lists one entry per series (target, agent, family) the caller
// can see, each with a state a monitoring tool can turn into a service. It is
// the first route of classIntegrationRead and a stable contract.
//
// The series are the ones the engine and ingest measure: every enabled host
// target, from each enrolled and enabled agent its agent list names, over each
// family it is measured over (Target.Families). A hidden target is included:
// hidden only keeps a target out of the graph list ("measured but not shown"),
// and it is still probed and alerted on. Nothing here calls the session: a
// token has none, and scopeFor already knows which of the two the caller is.
//
// ponytail: every call reads all rules and resolves them over the whole tree,
// and decodes one interval per series; fine for hundreds of series polled each
// minute. Cache the resolved rules on the manager if thousands ever poll.
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	sc, targets, ok := s.withScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	agents, err := s.st.ListAgents(ctx)
	if err != nil {
		internalError(w, err)
		return
	}
	rules, err := s.st.ListAlertRules(ctx)
	if err != nil {
		internalError(w, err)
		return
	}
	// The rules that reach each target: the nearest node that defines any.
	resolved, err := alert.Resolve(targets, rules)
	if err != nil {
		internalError(w, err)
		return
	}
	firing := map[store.SeriesKey][]alert.Alert{}
	for _, a := range s.alerts.Firing() {
		k := store.SeriesKey{TargetID: a.TargetID, AgentID: a.AgentID, Family: a.Family}
		firing[k] = append(firing[k], a)
	}
	byName := map[string]store.AgentRecord{}
	for _, a := range agents {
		byName[a.Name] = a
	}

	now := time.Now()
	var out []*statusSeries
	var keys []store.SeriesKey
	for i := range targets {
		n := &targets[i]
		if n.Host == nil || !n.Enabled || !sc.Visible(n.ID) {
			continue
		}
		res, err := sc.tr.Resolve(n.ID)
		if err != nil {
			internalError(w, err)
			return
		}
		path, err := sc.PathIn(n.ID)
		if err != nil {
			internalError(w, err)
			return
		}
		var measuring []store.AgentRecord
		for _, name := range strings.Fields(res.Agents.Effective) {
			if a, ok := byName[name]; ok && a.Enabled {
				measuring = append(measuring, a)
			}
		}
		enabledRules := 0
		for _, rule := range resolved[n.ID].Rules {
			if rule.Enabled {
				enabledRules++
			}
		}
		notMeasured := probe.NotMeasured(res)
		for _, a := range measuring {
			fams := familiesFrom(n, a)
			for _, f := range fams {
				name := path
				if len(measuring) > 1 {
					name += " @" + a.Name
				}
				// Said whenever the target is set to both families, even for an
				// agent that measures one of them: "@old v4" says what it is.
				if len(n.Families()) > 1 {
					name += " " + f.String()
				}
				sr := &statusSeries{
					Key: fmt.Sprintf("%d:%d:%s", n.ID, a.ID, f), Name: name, Path: path, Host: *n.Host,
					TargetID: n.ID, Agent: a.Name, AgentID: a.ID, Family: f.String(),
					ProbeType: res.ProbeType.Effective, IntervalS: res.IntervalS.Effective,
					Rules: enabledRules, Alerts: []statusAlert{},
					URL:     s.externalURL + "/?target=" + strconv.FormatInt(n.ID, 10),
					sortKey: store.SeriesKey{TargetID: n.ID, AgentID: a.ID, Family: f},
				}
				switch {
				case notMeasured != "":
					sr.unknown(reasonNotMeasured, notMeasured, "not measured: "+notMeasured)
				case a.ID != store.LocalAgentID && cannotMeasure(a.Features, res.ProbeType.Effective):
					d := fmt.Sprintf("agent %s has not announced that it can measure probe type %s", a.Name, res.ProbeType.Effective)
					sr.unknown(reasonNotMeasured, d, "not measured: "+d)
				default:
					keys = append(keys, sr.sortKey)
				}
				out = append(out, sr)
			}
		}
	}

	latest, err := s.st.LatestIntervals(ctx, keys)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, sr := range out {
		if sr.State == stateUnknown {
			continue // already not_measured
		}
		cadence := int64(sr.IntervalS)
		if sr.AgentID != store.LocalAgentID {
			cadence += int64(ingest.PushEvery / time.Second)
		}
		m, has := latest[sr.sortKey]
		sr.judge(sc, firing[sr.sortKey], m, has, cadence, now)
	}

	slices.SortFunc(out, func(a, b *statusSeries) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	if out == nil {
		out = []*statusSeries{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"schema": statusSchema, "generated_at": now.Unix(), "series": out,
	})
}

// familiesFrom is what the agent is told to measure the target over, as
// assignedFamily tells it: both families only to an agent that announced it
// can, else the target's default. Listing v6 for an agent that measures v4
// alone would leave a series that never gets data, unknown forever.
func familiesFrom(n *tree.Target, a store.AgentRecord) []tree.Family {
	if a.ID == store.LocalAgentID || a.Features != nil && slices.Contains(strings.Split(*a.Features, ","), "both") {
		return n.Families()
	}
	return []tree.Family{n.Family()}
}

func (sr *statusSeries) unknown(reason, detail, summary string) {
	sr.State, sr.Reason, sr.Detail, sr.Summary = stateUnknown, reason, detail, summary
}

// judge sets the state, in the order docs/api.md promises: no data, stale, no
// probes sent, then the worst alert that is firing and not silenced.
func (sr *statusSeries) judge(sc *Scope, firing []alert.Alert, m store.Measurement, has bool, cadence int64, now time.Time) {
	sr.Alerts = alertsOf(sc, firing)
	if !has {
		sr.unknown(reasonNoData, "", "no data yet")
		return
	}
	ts := m.TS
	sr.MeasuredAt = &ts
	// m.TS is when the interval started; it is written once it has ended, so
	// the age counts from its end. Counted from the start, a healthy series
	// would turn stale at every write that came a moment late.
	if age := now.Unix() - (m.TS + int64(sr.IntervalS)); age > statusStaleAfter*cadence {
		sr.unknown(reasonStale, "", "no data for "+humanAge(age))
		return
	}
	if m.Sent == 0 {
		sr.unknown(reasonNoProbesSent, "", "no probes were sent in the latest interval")
		return
	}

	in := m.AlertInput()
	var figures []string
	if in.RTTTrusted {
		if v, ok := metricValue(&in, alert.MetricMedian); ok {
			sr.Metrics.MedianMS = &v
			figures = append(figures, "median "+figure(v)+" ms")
		}
		sr.Metrics.P95MS = valuePtr(&in, alert.MetricP95)
		sr.Metrics.SpreadMS = valuePtr(&in, alert.MetricSpread)
	}
	if in.LossTrusted {
		if v, ok := metricValue(&in, alert.MetricLoss); ok {
			sr.Metrics.LossPct = &v
			figures = append(figures, "loss "+figure(v)+"%")
		}
	}
	if len(figures) == 0 {
		figures = append(figures, "the latest interval is not trustworthy")
	}

	sr.State = stateOK
	var active, muted []string
	for i := range sr.Alerts {
		a := &sr.Alerts[i]
		text := strings.ToUpper(shortSeverity(a.Severity)) + ": " + a.short
		switch {
		case a.Acked && a.AckedBy != nil && *a.AckedBy != "":
			text += " (acked by " + *a.AckedBy + ")"
		case a.Acked:
			text += " (acked)"
		}
		if a.Silenced {
			muted = append(muted, text)
			continue
		}
		active = append(active, text)
		switch a.Severity {
		case string(alert.SeverityCritical):
			sr.State = stateCritical
		case string(alert.SeverityInfo):
		default:
			if sr.State != stateCritical {
				sr.State = stateWarning
			}
		}
	}
	parts := active
	if sr.State == stateOK {
		parts = append([]string{strings.Join(figures, ", ")}, active...)
	}
	if len(muted) > 0 {
		parts = append(parts, "silenced: "+strings.Join(muted, ", "))
	}
	sr.Summary = strings.Join(parts, "; ")
	if sr.State == stateOK && sr.Rules == 0 {
		sr.Summary += "; no alert rules"
	}
}

// alertsOf renders the firing alerts of one series, worst first.
func alertsOf(sc *Scope, firing []alert.Alert) []statusAlert {
	out := make([]statusAlert, 0, len(firing))
	for _, a := range firing {
		sev := string(a.Rule.Severity)
		if sev == "" {
			sev = string(alert.SeverityWarning)
		}
		sa := statusAlert{
			RuleID: a.Rule.ID, Rule: a.Rule.Name, Metric: string(a.Rule.Metric), Severity: sev,
			Value: a.Value, Acked: a.Acked, Silenced: a.Silenced, short: shortCondition(a.Rule, a.Value),
		}
		// A rule inherited from a node above the caller's scope still fires on
		// their series, and hiding it would report the series as fine. What the
		// rule is called and where its threshold sits belong to that node, so
		// they are left out, as handleFiringAlerts leaves the whole alert out.
		if !sc.Visible(a.Rule.TargetID) {
			sa.RuleID, sa.Rule = 0, ""
			sa.short = fmt.Sprintf("%s (%s)", a.Rule.Metric, figure(a.Value))
		}
		if !a.Since.IsZero() {
			sa.Since = a.Since.Unix()
		}
		if a.Acked {
			who := sc.Who(&a.TargetID, a.AckedBy)
			sa.AckedBy = &who
		}
		out = append(out, sa)
	}
	slices.SortStableFunc(out, func(a, b statusAlert) int {
		if c := severityRank(b.Severity) - severityRank(a.Severity); c != 0 {
			return c
		}
		return strings.Compare(a.Rule, b.Rule)
	})
	return out
}

func severityRank(s string) int {
	switch s {
	case string(alert.SeverityCritical):
		return 2
	case string(alert.SeverityInfo):
		return 0
	}
	return 1
}

func shortSeverity(s string) string {
	switch s {
	case string(alert.SeverityCritical):
		return "crit"
	case string(alert.SeverityInfo):
		return "info"
	}
	return "warn"
}

// shortCondition is the rule and what it saw: "loss > 5% (12%)".
func shortCondition(r *alert.Rule, value float64) string {
	switch r.Metric {
	case alert.MetricLoss:
		return fmt.Sprintf("loss %s %g%% (%s%%)", r.Op, r.Threshold, figure(value))
	case alert.MetricMedian, alert.MetricP95, alert.MetricSpread:
		return fmt.Sprintf("%s %s %g ms (%s ms)", r.Metric, r.Op, r.Threshold, figure(value))
	}
	return fmt.Sprintf("%s (%s)", r.Describe(), figure(value))
}

func valuePtr(in *alert.Input, m alert.Metric) *float64 {
	if v, ok := metricValue(in, m); ok {
		return &v
	}
	return nil
}

// metricValue is alert.Value rounded to a thousandth: samples are whole
// microseconds, so a millisecond figure has no more digits than that, and the
// rest is float noise (0.013000000000000001) in what a tool graphs.
func metricValue(in *alert.Input, m alert.Metric) (float64, bool) {
	v, ok := alert.Value(in, m)
	return math.Round(v*1000) / 1000, ok
}

// figure prints a number for the summary: three decimals below 1, so a LAN
// round trip of 0.015 ms does not read as 0, one below 100, none above.
func figure(v float64) string {
	prec := 0
	switch a := math.Abs(v); {
	case a < 1:
		prec = 3
	case a < 100:
		prec = 1
	}
	f := strconv.FormatFloat(v, 'f', prec, 64)
	if prec > 0 {
		f = strings.TrimRight(strings.TrimRight(f, "0"), ".")
	}
	return f
}

func humanAge(sec int64) string {
	switch {
	case sec < 120:
		return strconv.FormatInt(sec, 10) + " s"
	case sec < 2*3600:
		return strconv.FormatInt(sec/60, 10) + " min"
	case sec < 2*86400:
		return strconv.FormatInt(sec/3600, 10) + " h"
	}
	return strconv.FormatInt(sec/86400, 10) + " d"
}
