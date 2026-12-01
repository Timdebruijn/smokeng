package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/ingest"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// maxIngestBody caps a submission. A batch is a few tens of bytes per
// measurement, so this is orders of magnitude above any honest agent.
const maxIngestBody = 8 << 20

// maxConcurrentDecodes bounds the batches being decoded at once. A decode can
// hold tens of megabytes beyond the body, only an enrolled agent reaches it, and
// there are as many agents as an operator enrols, so without a bound the memory
// is the number of agents sending together times that.
const maxConcurrentDecodes = 4

// agentAuth verifies a signed agent request and returns the agent it came
// from. A rejection is answered with one generic status: telling a caller
// which check failed hands them an oracle for guessing at the next one.
func (s *server) agentAuth(w http.ResponseWriter, r *http.Request) (ingest.Agent, []byte, bool) {
	parsed, err := ingest.Parse(r, maxIngestBody)
	if err != nil {
		log.Printf("ingest: rejected a request from %s: %v", s.clientIP(r), err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "rejected"})
		return ingest.Agent{}, nil, false
	}
	agent, err := s.verifier.Check(parsed, time.Now())
	if err != nil {
		// The reason goes to the log, with the agent id, exactly as designed.
		log.Printf("ingest: %v (from %s)", err, s.clientIP(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "rejected"})
		return ingest.Agent{}, nil, false
	}
	return agent, parsed.Body, true
}

// handleIngest accepts a measurement batch from a remote agent.
func (s *server) handleIngest(w http.ResponseWriter, r *http.Request) {
	agent, body, ok := s.agentAuth(w, r)
	if !ok {
		return
	}
	// Past the bound the answer is 503, which an agent reads as "keep it
	// buffered and try again" (anything but 400 is), not as a bad batch.
	select {
	case s.decodeSlots <- struct{}{}:
		defer func() { <-s.decodeSlots }()
	default:
		log.Printf("ingest: agent %q turned away, %d batches are already being decoded", agent.Name, cap(s.decodeSlots))
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy, try again"})
		return
	}
	measurements, err := ingest.DecodeBatch(body, agent.ID)
	if err != nil {
		log.Printf("ingest: agent %q sent an undecodable batch: %v", agent.Name, err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad batch"})
		return
	}

	// An agent may only submit for targets assigned to it. Without this, any
	// enrolled agent could write over any series in the system.
	assigned, err := s.assignedTargets(r.Context(), agent.Name)
	if err != nil {
		internalError(w, err)
		return
	}
	// Drop what this agent may not write, keep the rest.
	//
	// Refusing the whole batch was worse than it looked. An agent keeps a
	// submission buffered until the master confirms it and retries oldest
	// first, so a single measurement for a target that has since been
	// unassigned — an ordinary consequence of editing the tree — put the same
	// rejected batch on the wire forever and the agent never delivered
	// anything again. Skipping the offending rows preserves the property that
	// matters, which is that an agent cannot write a series it was not given,
	// without letting one stale row wedge the outbox.
	//
	// The same goes for a timestamp in the future. A measurement is the
	// interval that began at its ts, so none can honestly be later than now;
	// the allowance is the clock skew the signature check already tolerates.
	// Kept, such a row sits outside every window anyone is looking at and
	// outlives the agent being disabled, to surface later as data attributed
	// to it. Dropped rather than refused, for the reason above.
	horizon := time.Now().Add(ingest.MaxSkew).Unix()
	kept := measurements[:0]
	var skipped []int64
	var future int
	for _, m := range measurements {
		families, ok := assigned[m.TargetID]
		switch {
		case !ok:
			skipped = append(skipped, m.TargetID)
		case m.TS > horizon:
			future++
		default:
			// A row that says which family it was measured over keeps it, so a
			// backlog delivered after the target changed family is filed where it
			// belongs. One that does not (an older agent, or history the agent could
			// not place) is the target's default family today, as it always was:
			// v4 for a target measured over both, which is all an older agent
			// measures of one.
			if m.Family == tree.FamilyUnknown {
				m.Family = families[0]
			}
			kept = append(kept, m)
		}
	}
	if len(skipped) > 0 {
		log.Printf("ingest: agent %q submitted %d measurement(s) for targets not assigned to it "+
			"(%v); those were discarded and the rest of the batch accepted",
			agent.Name, len(skipped), slices.Compact(slices.Sorted(slices.Values(skipped))))
	}
	if future > 0 {
		log.Printf("ingest: agent %q submitted %d measurement(s) timestamped in the future; "+
			"those were discarded and the rest of the batch accepted (check its clock)",
			agent.Name, future)
	}
	measurements = kept

	// First write wins (see IngestMeasurements), so a replayed batch is a true
	// no-op and an agent cannot rewrite an interval it has already reported.
	// That, not the nonce cache, is the replay defense.
	stored, err := s.st.IngestMeasurements(r.Context(), measurements)
	if err != nil {
		internalError(w, err)
		return
	}
	// The rules run on what the target is measured over now. A row of another
	// family is true and stays readable, but a state kept for it would have no
	// later interval to clear it, so it is stored and not evaluated.
	current := make([]store.Measurement, 0, len(stored))
	for _, m := range stored {
		if slices.Contains(assigned[m.TargetID], m.Family) {
			current = append(current, m)
		}
	}
	s.evaluate(r.Context(), current)
	if n := len(stored) - len(current); n > 0 {
		log.Printf("ingest: agent %q submitted %d measurement(s) of a family their target is not measured over; "+
			"those were stored without being evaluated by alert rules", agent.Name, n)
	}
	dup := len(measurements) - len(stored)
	if dup > 0 {
		log.Printf("ingest: agent %q resubmitted %d measurement(s) already stored; kept as they were",
			agent.Name, dup)
	}
	// Unsigned, and only display metadata about an agent whose identity the
	// signature has already established — see TouchAgent.
	if err := s.st.TouchAgent(r.Context(), agent.ID, time.Now().Unix(),
		agentVersion(r)); err != nil {
		log.Printf("ingest: recording last_seen for %q: %v", agent.Name, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": len(stored), "duplicates": dup})
}

// evaluate runs the alert rules over what an agent's batch added, as the prober
// does for its own measurements once they are written.
//
// Only the rows that were stored: a retried batch is all duplicates, and
// counting those again would walk a rule past its for_intervals on one bad
// interval. Oldest first, because a rule counts consecutive intervals and
// notices a gap by the step from the previous one; the manager skips a row
// older than what a series has already had evaluated, so sorting is what keeps
// a batch listed newest first from losing all but its last row.
//
// Detached from the request: an agent that hangs up after the rows are stored
// must not leave a transition that happened out of the log.
func (s *server) evaluate(ctx context.Context, stored []store.Measurement) {
	if len(stored) == 0 {
		return
	}
	slices.SortStableFunc(stored, func(a, b store.Measurement) int { return cmp.Compare(a.TS, b.TS) })
	inputs := make([]alert.Input, len(stored))
	for i := range stored {
		inputs[i] = stored[i].AlertInput()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	s.alerts.Observe(ctx, inputs)
}

// handleAgentTargets hands an agent its assignments: resolved settings and
// nothing else. Pure data, pull-only, never code — the narrow distribution
// the design allows (§9), and emphatically not SmokePing's "evaluate what the
// master sends you".
func (s *server) handleAgentTargets(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentAuth(w, r)
	if !ok {
		return
	}
	// Recorded so the Agents page can say why an agent does not measure a
	// target (agentCannotMeasure). The header is unsigned, like X-Agent-Version,
	// and that is acceptable: a wrong value only changes what this same agent
	// is sent and what is shown about it, and the request is signed, so it
	// cannot be used to inject measurements or to speak for another agent.
	features := agentFeatureWords(r.Header)
	if err := s.st.SetAgentFeatures(r.Context(), agent.ID, features); err != nil {
		log.Printf("agent targets: recording features for %q: %v", agent.Name, err)
	}
	targets, err := s.st.ListTargets(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	tr, err := tree.New(targets)
	if err != nil {
		internalError(w, err)
		return
	}
	// The header is not covered by the request signature, as X-Agent-Version is
	// not: a wrong value only changes what this same agent is sent.
	canBoth := agentFeatures(r.Header, "both")
	out := []map[string]any{}
	for i := range targets {
		n := &targets[i]
		if n.Host == nil || !n.Enabled {
			continue
		}
		res, err := tr.Resolve(n.ID)
		if err != nil {
			internalError(w, err)
			return
		}
		if !assignedTo(res.Agents.Effective, agent.Name) {
			continue
		}
		// A target of a later probe type goes only to an agent that said it can
		// measure it. An agent that predates the type would store it and then
		// fail to validate the whole tree, so its other targets stop too. The
		// words are the ones just recorded, so what an agent is sent and what
		// the Agents page says about it cannot disagree.
		if cannotMeasure(&features, res.ProbeType.Effective) {
			continue
		}
		path, _ := tr.Path(n.ID)
		out = append(out, map[string]any{
			"target_id": n.ID,
			"path":      path,
			"host":      *n.Host,
			// A target measured over both goes out as both only to an agent that
			// said it can measure it. An agent of an older version refuses an
			// address_family it does not know and then drops its whole target
			// sync, so everything else gets v4, as before.
			"address_family": assignedFamily(n, canBoth),
			"interval_s":     res.IntervalS.Effective,
			"pings":          res.PingsPerInterval.Effective,
			"probe_mode":     res.ProbeMode.Effective,
			"burst_gap_ms":   res.BurstGapMS.Effective,
			"timeout_ms":     res.TimeoutMS.Effective,
			"packet_size":    res.PacketSize.Effective,
			"dscp":           res.DSCP.Effective,
			// Without these a remote agent would fall back to icmp while the
			// tree, the UI and the exported TOML all said the target was
			// measured some other way — the same measurement labelled two
			// different things depending on where you read it.
			"probe_type":      res.ProbeType.Effective,
			"probe_port":      res.ProbePort.Effective,
			"dns_query":       res.DNSQuery.Effective,
			"dns_rr_type":     res.DNSRRType.Effective,
			"http_path":       res.HTTPPath.Effective,
			"tls_skip_verify": res.TLSSkipVerify.Effective,
			// How often to discover the path, as the master's own prober would.
			// Without it an agent traced at its own root's default whatever the
			// tree said (the parity rule, DESIGN.md §9).
			"trace_interval_s": res.TraceIntervalS.Effective,
		})
	}
	// The CAs travel with the assignments rather than on an endpoint of their
	// own: an agent that has its targets but not the trust to verify them
	// would measure a wall of loss until its next poll.
	cas := make([]string, 0, len(s.agentCAs))
	for _, pem := range s.agentCAs {
		cas = append(cas, string(pem))
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out, "ca_certificates": cas})
}

// agentFeatures reports whether the comma-separated X-Agent-Features header
// lists word. Other words are ignored, so a later feature can join the list
// without an older master misreading it.
func agentFeatures(h http.Header, word string) bool {
	for _, f := range strings.Split(strings.Join(h.Values("X-Agent-Features"), ","), ",") {
		if strings.TrimSpace(f) == word {
			return true
		}
	}
	return false
}

// agentFeatureWords is the X-Agent-Features header as it is stored and as the
// gate on later probe types reads it: the words that are at most 32 lower-case
// letters, digits and '-', the first 64 of them, joined by commas. Any other
// word is dropped on its own, as agentFeatures ignores a word it does not know,
// so a later agent's new word cannot cost it the ones this master does read.
// Bounded and plain because the value is written to the database and shown in a
// UI.
func agentFeatureWords(h http.Header) string {
	var words []string
	for _, w := range strings.Split(strings.Join(h.Values("X-Agent-Features"), ","), ",") {
		w = strings.TrimSpace(w)
		plain := !strings.ContainsFunc(w, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-')
		})
		if w != "" && len(w) <= 32 && plain && len(words) < 64 {
			words = append(words, w)
		}
	}
	return strings.Join(words, ",")
}

// cannotMeasure reports whether an agent that announced features (nil: it
// never has) cannot measure probeType: the type has a feature word and the
// agent did not announce it. An agent that has never said is unknown, not
// unable.
func cannotMeasure(features *string, probeType string) bool {
	word := tree.ProbeFeature(probeType)
	return word != "" && features != nil && !slices.Contains(strings.Split(*features, ","), word)
}

// agentCannotMeasure returns, per agent name, the probe types of the enabled
// host targets the caller can see that are assigned to that agent and that it
// cannot measure, sorted and without duplicates.
func agentCannotMeasure(sc *Scope, targets []tree.Target, agents []store.AgentRecord) (map[string][]string, error) {
	features := map[string]*string{}
	for _, a := range agents {
		if a.ID != store.LocalAgentID {
			features[a.Name] = a.Features
		}
	}
	out := map[string][]string{}
	for i := range targets {
		n := &targets[i]
		if n.Host == nil || !n.Enabled || !sc.Visible(n.ID) {
			continue
		}
		res, err := sc.tr.Resolve(n.ID)
		if err != nil {
			return nil, err
		}
		pt := res.ProbeType.Effective
		for _, name := range strings.Fields(res.Agents.Effective) {
			if f, ok := features[name]; ok && cannotMeasure(f, pt) {
				out[name] = append(out[name], pt)
			}
		}
	}
	for name, types := range out {
		slices.Sort(types)
		out[name] = slices.Compact(types)
	}
	return out, nil
}

// assignedFamily is the address_family sent to an agent: both only for an
// agent that can measure it, the target's default family otherwise.
func assignedFamily(n *tree.Target, canBoth bool) string {
	if canBoth && n.AddressFamily != nil && *n.AddressFamily == tree.AddressFamilyBoth {
		return tree.AddressFamilyBoth
	}
	return n.Family().String()
}

// assignedTargets is the set a given agent may submit for, with the families
// each is measured over now (never empty; the first is the default). A
// submission that does not say which family a row was measured over is stored
// under the default, and a row that does is judged against the set to decide
// whether alert rules see it.
func (s *server) assignedTargets(ctx context.Context, agentName string) (map[int64][]tree.Family, error) {
	targets, err := s.st.ListTargets(ctx)
	if err != nil {
		return nil, err
	}
	tr, err := tree.New(targets)
	if err != nil {
		return nil, err
	}
	out := map[int64][]tree.Family{}
	for i := range targets {
		n := &targets[i]
		if n.Host == nil {
			continue
		}
		res, err := tr.Resolve(n.ID)
		if err != nil {
			return nil, err
		}
		if assignedTo(res.Agents.Effective, agentName) {
			out[n.ID] = n.Families()
		}
	}
	return out, nil
}

func assignedTo(list, name string) bool {
	return slices.Contains(strings.Fields(list), name)
}

// handleAgents lists enrolled agents for the UI.
//
// Agents are global infrastructure and grants never confer anything over them
// (DESIGN.md §7.4). A scoped caller still needs their names, or "from ams-01"
// on their own graph is unreadable — so they get the agents that measure
// something they can see, and nothing else: no public keys, and no evidence
// that other agents exist.
func (s *server) handleAgents(w http.ResponseWriter, r *http.Request) {
	sc, targets, ok := s.withScope(w, r)
	if !ok {
		return
	}
	agents, err := s.st.ListAgents(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	admin := sc.IsGlobalAdmin()
	relevant, err := sc.agentsInScope(targets)
	if err != nil {
		internalError(w, err)
		return
	}
	cadence, err := agentCadences(sc, targets, agents)
	if err != nil {
		internalError(w, err)
		return
	}
	cannot, err := agentCannotMeasure(sc, targets, agents)
	if err != nil {
		internalError(w, err)
		return
	}
	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		if !relevant.has(a.Name) {
			continue
		}
		item := map[string]any{
			"id": a.ID, "name": a.Name, "enabled": a.Enabled,
			"is_local": a.ID == store.LocalAgentID,
		}
		if a.LastSeen != 0 {
			item["last_seen"] = a.LastSeen
		}
		// Whether it is reporting as often as its targets say it should. Not for
		// the local prober, which is this process; not for a disabled agent,
		// whose batches are refused; not for one that measures nothing.
		if every, ok := cadence[a.Name]; ok && a.ID != store.LocalAgentID && a.Enabled {
			item["report_every_s"] = every
			item["state"] = agentState(a.LastSeen, every, now)
		}
		// What the agent said it was running when it last reported. A fleet
		// upgrades one host at a time, and this is how an operator sees which
		// agents still predate a fix to the measurement path.
		// The local prober is this process, so its version is known for
		// certain rather than reported — it never submits over the wire, and
		// would otherwise read as unknown on the one agent we cannot be
		// mistaken about.
		if a.ID == store.LocalAgentID {
			item["version"] = s.version
		} else if a.Version != "" {
			item["version"] = a.Version
		}
		// Probe types it was assigned and did not announce it can measure: the
		// master does not send those, so this is why nothing arrives for them.
		if types := cannot[a.Name]; len(types) > 0 {
			item["cannot_measure"] = types
		}
		// The public key is enrolment material, and belongs to whoever
		// administers agents rather than to whoever reads their graphs.
		if admin && len(a.PubKey) > 0 {
			item["pubkey"] = base64.StdEncoding.EncodeToString(a.PubKey)
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

// agentVersion reads the version an agent claims to be running. Bounded and
// stripped of anything that is not plainly a version, because it is written
// to the database and shown in a UI.
func agentVersion(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get("X-Agent-Version"))
	if len(v) > 64 {
		v = v[:64]
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '-' || c == '+' || c == '_' || c == '/' || c == ' ' || c == '(' || c == ')') {
			return ""
		}
	}
	return v
}

// The bounds on one path submission. An agent sends at most pushPaths changes
// at a time, and a traceroute stops at 30 hops; these are well above both and
// keep a submission small enough to read whole.
const (
	maxPathsPerSubmission = 1000
	maxHopsPerPath        = 64
)

// handleAgentPaths accepts the path changes a remote agent discovered (§9a),
// stored under its id so its marks show on its own series. JSON rather than a
// column in the measurement batch: a change is rare and small, and a second
// message type inside the Arrow frame would widen what that screen accepts.
// The rules are the measurement batch's: signed; only targets assigned to it;
// nothing timestamped in the future; a bad row is dropped and the rest kept;
// the first write wins.
func (s *server) handleAgentPaths(w http.ResponseWriter, r *http.Request) {
	agent, body, ok := s.agentAuth(w, r)
	if !ok {
		return
	}
	var sub struct {
		Paths []struct {
			TargetID int64    `json:"target_id"`
			TS       int64    `json:"ts"`
			Hops     []string `json:"hops"`
			// Optional "v4" or "v6". Raw, so that a value of the wrong type is read
			// as none stated rather than failing the whole submission.
			Family json.RawMessage `json:"family"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(body, &sub); err != nil || len(sub.Paths) > maxPathsPerSubmission {
		log.Printf("ingest: agent %q sent an unreadable path submission (%d paths): %v", agent.Name, len(sub.Paths), err)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad submission"})
		return
	}
	assigned, err := s.assignedTargets(r.Context(), agent.Name)
	if err != nil {
		internalError(w, err)
		return
	}
	horizon := time.Now().Add(ingest.MaxSkew).Unix()
	var kept []store.PathChange
	var dropped int
	for _, p := range sub.Paths {
		families, ok := assigned[p.TargetID]
		if !ok || p.TS > horizon || !validHops(p.Hops) {
			dropped++
			continue
		}
		family := families[0]
		if stated := pathFamily(p.Family); stated != tree.FamilyUnknown {
			family = stated
		}
		kept = append(kept, store.PathChange{TargetID: p.TargetID, Family: family, TS: p.TS, Hops: strings.Join(p.Hops, ",")})
	}
	if dropped > 0 {
		log.Printf("ingest: agent %q submitted %d path change(s) for a target not assigned to it, "+
			"timestamped in the future, or with a malformed hop list; those were discarded and the rest accepted",
			agent.Name, dropped)
	}
	dup, err := s.st.IngestPaths(r.Context(), agent.ID, kept)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": len(kept) - dup, "duplicates": dup})
}

// pathFamily reads a path change's optional family: "v4" and "v6" are
// themselves, and anything else (absent, null, a misspelling, a number) is
// none stated, so the master decides, as it does for a measurement whose
// family column it cannot read. The change is kept either way.
func pathFamily(raw json.RawMessage) tree.Family {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return tree.FamilyUnknown
	}
	if f, _ := tree.ParseFamily(s); f == tree.FamilyV4 || f == tree.FamilyV6 {
		return f
	}
	return tree.FamilyUnknown
}

// validHops is a hop list as trace.Path.String writes one: at least one hop,
// each an address or "*" for one that did not answer. Anything else would be
// stored and later drawn as a hop name.
func validHops(hops []string) bool {
	if len(hops) == 0 || len(hops) > maxHopsPerPath {
		return false
	}
	for _, h := range hops {
		if h == "*" {
			continue
		}
		if _, err := netip.ParseAddr(h); err != nil {
			return false
		}
	}
	return true
}
