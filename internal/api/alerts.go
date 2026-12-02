package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// handleAlertRules lists every rule with the node it is defined on. Which
// rules apply to a given target is inheritance, resolved server-side by the
// alert manager; the list here is the definitions themselves.
func (s *server) handleAlertRules(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := s.withScope(w, r)
	if !ok {
		return
	}
	rules, err := s.st.ListAlertRules(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(rules))
	for i := range rules {
		// A rule names the node it is defined on, so an unfiltered list would
		// enumerate the tree for anyone allowed to read any of it.
		if !sc.Visible(rules[i].TargetID) {
			continue
		}
		out = append(out, ruleJSON(&rules[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": out})
}

func ruleJSON(r *alert.Rule) map[string]any {
	return map[string]any{
		"id":              r.ID,
		"target_id":       r.TargetID,
		"name":            r.Name,
		"metric":          string(r.Metric),
		"op":              string(r.Op),
		"threshold":       r.Threshold,
		"for_intervals":   r.For,
		"clear_intervals": r.ClearFor,
		"enabled":         r.Enabled,
		"mode":            string(r.Mode),
		"baseline":        string(r.Baseline),
		"severity":        string(r.Severity),
		"describes":       r.Describe(),
	}
}

// rulePayload is the wire form of a rule. Defaults are deliberate: a rule
// created without hysteresis would flap, so `for_intervals` and `clear_intervals` default to
// three intervals rather than one.
type rulePayload struct {
	TargetID  *int64          `json:"target_id"`
	Name      *string         `json:"name"`
	Metric    *alert.Metric   `json:"metric"`
	Op        *alert.Op       `json:"op"`
	Threshold *float64        `json:"threshold"`
	For       *int            `json:"for_intervals"`
	ClearFor  *int            `json:"clear_intervals"`
	Enabled   *bool           `json:"enabled"`
	Mode      *alert.Mode     `json:"mode"`
	Baseline  *alert.Baseline `json:"baseline"`
	Severity  *alert.Severity `json:"severity"`
}

func (p *rulePayload) applyTo(r *alert.Rule) {
	set(&r.TargetID, p.TargetID)
	set(&r.Name, p.Name)
	set(&r.Metric, p.Metric)
	set(&r.Op, p.Op)
	set(&r.Threshold, p.Threshold)
	set(&r.For, p.For)
	set(&r.ClearFor, p.ClearFor)
	set(&r.Enabled, p.Enabled)
	set(&r.Mode, p.Mode)
	set(&r.Baseline, p.Baseline)
	set(&r.Severity, p.Severity)
}

// set overwrites *dst with *src when the payload carried the field.
func set[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// noSuchRule is the one answer for a rule the caller may not know about, which
// is also the answer for a rule that does not exist. They used to differ — a
// missing rule was "not found" and an invisible one was refused as a target the
// caller could not see — so asking for rule ids one after another told them
// which ones were real, and whose.
func noSuchRule(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such rule"})
}

// ruleFor finds the rule an endpoint addresses and authorises the caller
// against the node it is defined on, before anything else about it is said. A
// rule on a node they cannot see is answered as absent; one they can see but
// not change is forbidden, if the endpoint writes.
func (s *server) ruleFor(w http.ResponseWriter, r *http.Request, id int64, write bool) (*alert.Rule, *Scope, bool) {
	sc, _, ok := s.withScope(w, r)
	if !ok {
		return nil, nil, false
	}
	rules, err := s.st.ListAlertRules(r.Context())
	if err != nil {
		internalError(w, err)
		return nil, nil, false
	}
	for i := range rules {
		if rules[i].ID != id {
			continue
		}
		rule := &rules[i]
		if !sc.Visible(rule.TargetID) {
			break
		}
		if write && !sc.CanWrite(rule.TargetID) {
			sc.deny(w, rule.TargetID)
			return nil, nil, false
		}
		return rule, sc, true
	}
	noSuchRule(w)
	return nil, nil, false
}

func (s *server) handleCreateAlertRule(w http.ResponseWriter, r *http.Request) {
	var p rulePayload
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&p); err != nil {
		badRequest(w, err)
		return
	}
	rule := alert.Rule{For: 3, ClearFor: 3, Enabled: true, Severity: alert.SeverityWarning}
	p.applyTo(&rule)
	if rule.TargetID == 0 {
		badRequest(w, errors.New("target_id is required: a rule is defined on a tree node"))
		return
	}
	if err := rule.Validate(); err != nil {
		badRequest(w, err)
		return
	}
	// A rule is defined on a tree node, so writing one is a write to that node.
	if _, ok := s.requireWrite(w, r, rule.TargetID); !ok {
		return
	}
	if err := s.st.UpsertAlertRule(r.Context(), &rule); err != nil {
		upsertRuleError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ruleJSON(&rule))
}

// upsertRuleError answers a refused rule write. A taken name and a node that
// does not exist are the caller's mistake, a 400 like the other refusals of
// this kind; any other database error is ours, so it goes to the log and the
// caller gets "internal error".
func upsertRuleError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrRuleNameTaken) || errors.Is(err, store.ErrRuleNodeMissing) {
		badRequest(w, err)
		return
	}
	internalError(w, err)
}

func (s *server) handleUpdateAlertRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		badRequest(w, errors.New("bad rule id"))
		return
	}
	rule, _, ok := s.ruleFor(w, r, id, true)
	if !ok {
		return
	}
	var p rulePayload
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&p); err != nil {
		badRequest(w, err)
		return
	}
	// Where a rule applies, what it measures and what a shape rule is compared
	// against are fixed once it exists. What the rule has accumulated belongs to
	// them: its firing state and streaks, a shape rule's history, a captured
	// golden reference. Changed underneath, a loss alert would go on firing with
	// a latency rule's condition, and a reference taken on one node would judge
	// the targets of another. A request that restates them unchanged is fine.
	node, metric, baseline := rule.TargetID, rule.Metric, rule.Baseline
	p.applyTo(rule)
	if rule.TargetID != node || rule.Metric != metric || rule.Baseline != baseline {
		badRequest(w, errors.New("target_id, metric and baseline of a rule cannot be changed: delete the rule and create a new one"))
		return
	}
	if err := rule.Validate(); err != nil {
		badRequest(w, err)
		return
	}
	if err := s.st.UpsertAlertRule(r.Context(), rule); err != nil {
		upsertRuleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ruleJSON(rule))
}

func (s *server) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		badRequest(w, errors.New("bad rule id"))
		return
	}
	if _, _, ok := s.ruleFor(w, r, id, true); !ok {
		return
	}
	if err := s.st.DeleteAlertRule(r.Context(), id); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// handleFiringAlerts reports what is currently firing, as the manager sees
// it — the same view the webhook has been told about.
func (s *server) handleFiringAlerts(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := s.withScope(w, r)
	if !ok {
		return
	}
	firing := s.alerts.Firing()
	out := make([]map[string]any, 0, len(firing))
	for _, a := range firing {
		if !sc.Visible(a.Rule.TargetID) {
			continue
		}
		// The path the manager recorded runs from the real root. Rendered as
		// this caller sees it; a target that no longer exists has no path to
		// render, and the recorded one is not a fallback for anyone but an
		// admin, who is allowed to see all of it.
		path, err := sc.PathIn(a.TargetID)
		if err != nil {
			path = ""
			if sc.IsGlobalAdmin() {
				path = a.TargetPath
			}
		}
		item := map[string]any{
			"rule":      a.Rule.Name,
			"metric":    string(a.Rule.Metric),
			"target":    path,
			"host":      a.TargetHost,
			"agent":     a.AgentName,
			"family":    a.Family.String(),
			"value":     a.Value,
			"describes": a.Rule.Describe(),
			// The identifiers the acknowledge endpoint needs — the names alone
			// cannot address one (target, agent) pair.
			"rule_id":   a.Rule.ID,
			"target_id": a.TargetID,
			"agent_id":  a.AgentID,
			"acked":     a.Acked,
			"silenced":  a.Silenced,
		}
		if !a.Since.IsZero() {
			item["since"] = a.Since.Unix()
		}
		if a.Acked {
			item["acked_by"] = sc.Who(&a.TargetID, a.AckedBy)
			if !a.AckedAt.IsZero() {
				item["acked_at"] = a.AckedAt.Unix()
			}
		}
		if a.Silenced && !a.SilencedUntil.IsZero() {
			item["silenced_until"] = a.SilencedUntil.Unix()
		}
		out = append(out, item)
	}
	body := map[string]any{
		"alerts": out, "enabled": true, "delivering": s.alerts.Delivering(),
	}
	// How the webhook is doing, for a global admin only: the receiver is the
	// operator's, installation-wide, and its error names its host.
	if s.delivery != nil && sc.IsGlobalAdmin() {
		d := s.delivery.Stats()
		delivery := map[string]any{"ok": d.OK, "failed": d.Failed, "dropped": d.Dropped, "failing": d.Failing}
		if d.LastOK != 0 {
			delivery["last_ok"] = d.LastOK
		}
		if d.LastFailedAt != 0 {
			delivery["last_failed_at"], delivery["last_error"] = d.LastFailedAt, d.LastError
		}
		if d.LastDroppedAt != 0 {
			delivery["last_dropped_at"] = d.LastDroppedAt
		}
		body["delivery"] = delivery
	}
	writeJSON(w, http.StatusOK, body)
}

// handleAlertEvents reports what alerting has done, as opposed to what it is
// doing now. It is filtered by scope for the same reason the rule list is: an
// event names the node it happened on.
func (s *server) handleAlertEvents(w http.ResponseWriter, r *http.Request) {
	sc, targets, ok := s.withScope(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	// 0 is every target. A filter on one is applied by the query, before the
	// limit, so that limit means that many of its events.
	var onlyTarget int64
	if v := r.URL.Query().Get("target_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			badRequestMsg(w, "target_id must be a positive integer")
			return
		}
		onlyTarget = id
	}
	events, err := s.st.ListAlertEventsFor(r.Context(), onlyTarget, limit)
	if err != nil {
		internalError(w, err)
		return
	}
	paths := map[int64]string{}
	for i := range targets {
		if p, err := sc.PathIn(targets[i].ID); err == nil {
			paths[targets[i].ID] = p
		}
	}
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		if !sc.Visible(e.TargetID) {
			continue
		}
		ev := map[string]any{
			"id": e.ID, "ts": e.TS, "firing": e.Firing,
			"rule": e.RuleName, "describes": e.Describes, "value": e.Value,
			"target": paths[e.TargetID], "agent_id": e.AgentID, "family": e.Family.String(),
		}
		// Only for a target that still exists, so a link built from it never
		// leads to a screen for something that has been deleted.
		if _, ok := paths[e.TargetID]; ok {
			ev["target_id"] = e.TargetID
		}
		out = append(out, ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// handleAckAlert marks a firing alert acknowledged, or clears the mark. The
// alert keeps firing and delivery is untouched — this only quiets the UI's own
// attention, so a person can say "seen, handling it" without editing the rule
// or waiting for the condition to resolve.
func (s *server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RuleID   int64 `json:"rule_id"`
		TargetID int64 `json:"target_id"`
		AgentID  int64 `json:"agent_id"`
		// Family is the series' family; absent means the target's current one.
		Family *tree.Family `json:"family"`
		Ack    *bool        `json:"ack"` // absent means acknowledge; false clears it
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		badRequest(w, err)
		return
	}
	// Write on the target the alert is about: acknowledging is an operational
	// action on shared state, so an editor of that subtree may do it and a
	// viewer may not.
	sc, ok := s.requireWrite(w, r, body.TargetID)
	if !ok {
		return
	}
	family := sc.tr.FamilyOf(body.TargetID)
	if body.Family != nil {
		family = *body.Family
	}
	ack := body.Ack == nil || *body.Ack
	changed, err := s.alerts.Acknowledge(r.Context(), body.RuleID, body.TargetID, body.AgentID, family, ack, s.callerName(r))
	if err != nil {
		internalError(w, err)
		return
	}
	if !changed {
		// Nothing firing for that (rule, target, agent, family) — it may have resolved
		// between the page loading and the click. Say so rather than imply an
		// ack landed on a problem that is over.
		notFound(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"acked": ack})
}

// callerName is a human label for the acknowledging user, for display and
// audit. Empty on an unauthenticated instance, where there is no identity to
// record and none is claimed.
func (s *server) callerName(r *http.Request) string {
	if s.auth == nil {
		return ""
	}
	sess, ok := s.auth.SessionFrom(r)
	if !ok {
		return ""
	}
	if sess.Email != "" {
		return sess.Email
	}
	if sess.Name != "" {
		return sess.Name
	}
	return sess.Subject
}
