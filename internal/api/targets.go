package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// handleTargets returns the full tree. Every inheritable setting is a
// {local, effective, source} object (DESIGN.md §4.2) — never a flat value, so
// the UI can say "20 pings, inherited from Production" and offer an override.
func (s *server) handleTargets(w http.ResponseWriter, r *http.Request) {
	sc, targets, ok := s.withScope(w, r)
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(targets))
	for i := range targets {
		if !sc.Visible(targets[i].ID) {
			continue
		}
		body, err := targetJSON(sc, &targets[i])
		if err != nil {
			internalError(w, err)
			return
		}
		out = append(out, body)
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

func targetJSON(sc *Scope, n *tree.Target) (map[string]any, error) {
	res, err := sc.tr.Resolve(n.ID)
	if err != nil {
		return nil, err
	}
	// Rendered relative to the caller's scope root, so a scoped caller sees
	// their subtree as though it were the whole installation.
	path, err := sc.PathIn(n.ID)
	if err != nil {
		return nil, err
	}
	// A parent the caller cannot see must not be named, or the tree they are
	// shown would hang off an id they can learn nothing else about — and that
	// id is itself a fact about what exists.
	parent := n.ParentID
	if parent != nil && !sc.Visible(*parent) {
		parent = nil
	}
	body := map[string]any{
		"id":             n.ID,
		"parent_id":      parent,
		"name":           n.Name,
		"path":           path,
		"host":           n.Host,
		"address_family": n.AddressFamily,
		"title":          n.Title,
		"notes":          n.Notes,
		"hidden":         n.Hidden,
		"enabled":        n.Enabled,
		"sort_order":     n.SortOrder,
		"is_group":       n.Host == nil,
		// Whether this caller may change this node, so the UI offers edit controls
		// where the server will accept them. A grant is per subtree, so the global
		// role in /api/v1/me cannot say this: an editor of one subtree is a viewer
		// everywhere else. It is the caller's own permission on a node they can
		// already see, and says nothing about any other.
		"writable": sc.CanWrite(n.ID),
		"settings": map[string]any{
			"interval_s":         settingJSON(sc, n.ID, res.IntervalS),
			"pings_per_interval": settingJSON(sc, n.ID, res.PingsPerInterval),
			"probe_mode":         settingJSON(sc, n.ID, res.ProbeMode),
			"burst_gap_ms":       settingJSON(sc, n.ID, res.BurstGapMS),
			"timeout_ms":         settingJSON(sc, n.ID, res.TimeoutMS),
			"packet_size":        settingJSON(sc, n.ID, res.PacketSize),
			"dscp":               settingJSON(sc, n.ID, res.DSCP),
			"agents":             settingJSON(sc, n.ID, res.Agents),
			"trace_interval_s":   settingJSON(sc, n.ID, res.TraceIntervalS),
			"retention_s":        settingJSON(sc, n.ID, res.RetentionS),
			"graph_series":       settingJSON(sc, n.ID, res.GraphSeries),
			"positional_loss":    settingJSON(sc, n.ID, res.PositionalLoss),
			"probe_type":         settingJSON(sc, n.ID, res.ProbeType),
			"probe_port":         settingJSON(sc, n.ID, res.ProbePort),
			"dns_query":          settingJSON(sc, n.ID, res.DNSQuery),
			"dns_rr_type":        settingJSON(sc, n.ID, res.DNSRRType),
			"http_path":          settingJSON(sc, n.ID, res.HTTPPath),
			"tls_skip_verify":    settingJSON(sc, n.ID, res.TLSSkipVerify),
		},
	}
	// Why the prober refuses this target, when it does. It is derived from the
	// settings above, which this caller can already see, so it discloses
	// nothing and needs no check of its own. A group is never probed, so it
	// has nothing to refuse.
	if n.Host != nil {
		if why := probe.NotMeasured(res); why != "" {
			body["not_measured"] = why
		}
	}
	return body, nil
}

// settingJSON renders one resolved setting: source is the literal string
// "local" when the node sets the value itself, else the providing ancestor.
//
// When that ancestor is above the caller's scope it becomes the literal string
// "outside" — the effective value, honestly labelled, with no path. Naming the
// ancestor would disclose a node they may not know exists; withholding the
// value instead would show them a number they cannot account for.
func settingJSON[T any](sc *Scope, nodeID int64, v tree.Value[T]) map[string]any {
	src := any("local")
	switch {
	case v.Source.ID == nodeID:
	case !sc.Visible(v.Source.ID):
		src = "outside"
	default:
		// The source's own path runs from the real root, through every node
		// above the caller's grant. Rendered as the caller sees it, like every
		// other path in a response.
		path, err := sc.PathIn(v.Source.ID)
		if err != nil {
			path = ""
		}
		src = tree.Source{ID: v.Source.ID, Name: v.Source.Name, Path: path}
	}
	return map[string]any{"local": v.Local, "effective": v.Effective, "source": src}
}

// changeTargets runs one write to the tree as a single transaction: the tree is
// read, fn decides what to write against exactly what was read, and it is
// applied together or not at all. The caller's scope is worked out inside it,
// against that same tree, so a move that lands between two requests cannot
// shift the boundary a check was made against.
//
// fn refuses a request by returning refuse(respond), which records what to say
// and returns the error that abandons the write; changeTargets says it, and
// reports false. Any other error is an internal one.
//
// This replaced reading the tree, validating, and writing as separate steps. Two
// requests validated against the same snapshot, both passed, and both wrote:
// moving A under B and B under A are each fine alone and a cycle together, and a
// cycle makes tree.New fail on every request until the database is edited by
// hand.
func (s *server) changeTargets(w http.ResponseWriter, r *http.Request,
	fn func(current []tree.Target, sc *Scope, refuse func(func()) error) (store.TargetChange, error)) bool {
	var respond func()
	refuse := func(f func()) error { respond = f; return store.ErrAbort }
	err := s.st.ChangeTargets(r.Context(), func(current []tree.Target) (store.TargetChange, error) {
		tr, err := tree.New(current)
		if err != nil {
			return store.TargetChange{}, err
		}
		sc, err := s.scopeFor(r, tr)
		if err != nil {
			return store.TargetChange{}, err
		}
		return fn(current, sc, refuse)
	})
	if respond != nil {
		respond()
		return false
	}
	if err != nil {
		internalError(w, err)
		return false
	}
	return true
}

// handleCreateTarget adds a node. Settings absent from the payload stay NULL,
// which means "inherit".
func (s *server) handleCreateTarget(w http.ResponseWriter, r *http.Request) {
	body, err := decodeObject(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	n := tree.Target{Enabled: true}
	if err := applyPatch(&n, body); err != nil {
		badRequest(w, err)
		return
	}
	// Creation is a write to the parent: the new node does not exist yet, so
	// there is nothing else to hold a role on.
	if n.ParentID == nil {
		badRequestMsg(w, "a new target needs a parent")
		return
	}
	parent := *n.ParentID
	if !s.changeTargets(w, r, func(targets []tree.Target, sc *Scope, refuse func(func()) error) (store.TargetChange, error) {
		if !sc.CanWrite(parent) {
			return store.TargetChange{}, refuse(func() { sc.deny(w, parent) })
		}
		if respond := refuseAdminOnly(w, sc, body); respond != nil {
			return store.TargetChange{}, refuse(respond)
		}
		mayName, err := sc.agentsInScope(targets)
		if err != nil {
			return store.TargetChange{}, err
		}
		if err := s.checkAgentNames(r.Context(), mayName, n.Settings.Agents); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		// After authorisation, so a refusal says nothing about what the caller may
		// not see. A new node has no before, so every field is held to the limits.
		if err := tree.CheckLimits(nil, &n); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		// Validate the whole resulting tree before writing anything. The new node
		// gets a synthetic id so inheritance and structure can be checked.
		planned := append(append([]tree.Target(nil), targets...), n)
		planned[len(planned)-1].ID = synthID(targets)
		if _, err := tree.New(planned); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		if err := tree.CheckTreeLimits(targets, planned); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		return store.TargetChange{Upsert: []*tree.Target{&n}}, nil
	}) {
		return
	}
	s.respondTarget(w, r, n.ID, http.StatusCreated)
}

// handleUpdateTarget applies a partial update. A setting given as null is
// cleared to NULL, which reverts it to inheritance (DESIGN.md §4.2).
func (s *server) handleUpdateTarget(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		badRequest(w, errors.New("bad target id"))
		return
	}
	body, err := decodeObject(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	if !s.changeTargets(w, r, func(targets []tree.Target, sc *Scope, refuse func(func()) error) (store.TargetChange, error) {
		if !sc.CanWrite(id) {
			return store.TargetChange{}, refuse(func() { sc.deny(w, id) })
		}
		if respond := refuseAdminOnly(w, sc, body); respond != nil {
			return store.TargetChange{}, refuse(respond)
		}
		// A move is checked at both ends. Checking only the node would make
		// "change your parent" a way to carry a target across a boundary, in
		// either direction.
		if raw, moving := body["parent_id"]; moving && !isNull(raw) {
			var dest int64
			if err := json.Unmarshal(raw, &dest); err != nil {
				return store.TargetChange{}, refuse(func() { badRequest(w, err) })
			}
			if !sc.CanWrite(dest) {
				return store.TargetChange{}, refuse(func() { sc.deny(w, dest) })
			}
		}
		idx := slices.IndexFunc(targets, func(t tree.Target) bool { return t.ID == id })
		if idx < 0 {
			return store.TargetChange{}, refuse(func() { notFound(w) })
		}
		if targets[idx].ParentID == nil {
			if _, moving := body["parent_id"]; moving {
				return store.TargetChange{}, refuse(func() {
					badRequest(w, errors.New("the root target cannot be reparented"))
				})
			}
		}

		updated := targets[idx]
		if err := applyPatch(&updated, body); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		// Only when the request touches it. Re-checking an unchanged list would
		// refuse an editor changing a title because an admin once gave the node an
		// agent that is not among the ones they are offered.
		if touchesAgents(body) {
			mayName, err := sc.agentsInScope(targets)
			if err != nil {
				return store.TargetChange{}, err
			}
			if err := s.checkAgentNames(r.Context(), mayName, updated.Settings.Agents); err != nil {
				return store.TargetChange{}, refuse(func() { badRequest(w, err) })
			}
		}
		// Only what this request changes is held to the limits: a node that predates
		// one is not refused an unrelated edit for it.
		if err := tree.CheckLimits(&targets[idx], &updated); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		planned := append([]tree.Target(nil), targets...)
		planned[idx] = updated
		if _, err := tree.New(planned); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		if err := tree.CheckTreeLimits(targets, planned); err != nil {
			return store.TargetChange{}, refuse(func() { badRequest(w, err) })
		}
		return store.TargetChange{Upsert: []*tree.Target{&updated}}, nil
	}) {
		return
	}
	s.respondTarget(w, r, id, http.StatusOK)
}

// handleDeleteTarget removes a node. Measurements are never deleted: history
// outlives the target row. A node with children needs ?recursive=true.
func (s *server) handleDeleteTarget(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		badRequest(w, errors.New("bad target id"))
		return
	}
	var order []int64
	if !s.changeTargets(w, r, func(targets []tree.Target, sc *Scope, refuse func(func()) error) (store.TargetChange, error) {
		if !sc.CanWrite(id) {
			return store.TargetChange{}, refuse(func() { sc.deny(w, id) })
		}
		byID := map[int64]*tree.Target{}
		children := map[int64][]int64{}
		for i := range targets {
			byID[targets[i].ID] = &targets[i]
			if p := targets[i].ParentID; p != nil {
				children[*p] = append(children[*p], targets[i].ID)
			}
		}
		n, ok := byID[id]
		if !ok {
			return store.TargetChange{}, refuse(func() { notFound(w) })
		}
		if n.ParentID == nil {
			return store.TargetChange{}, refuse(func() {
				badRequest(w, errors.New("the root target cannot be deleted"))
			})
		}
		// Collect the subtree, deepest first, so foreign keys stay satisfied.
		order = nil
		var walk func(int64)
		walk = func(cur int64) {
			for _, c := range children[cur] {
				walk(c)
			}
			order = append(order, cur)
		}
		walk(id)
		// A recursive delete is a write to every node it removes. Roles only grow
		// down the tree, so a writable node has writable descendants today and
		// this cannot fire; it keeps the delete from outrunning the scope if that
		// ever changes. It stays before the count below, which would say how many
		// there are.
		for _, victim := range order {
			if !sc.CanWrite(victim) {
				return store.TargetChange{}, refuse(func() { sc.deny(w, victim) })
			}
		}
		if len(order) > 1 && r.URL.Query().Get("recursive") != "true" {
			count := len(order) - 1
			return store.TargetChange{}, refuse(func() {
				badRequest(w, fmt.Errorf("target %d has %d descendant(s); pass ?recursive=true to delete them too", id, count))
			})
		}
		return store.TargetChange{Delete: order}, nil
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": order})
}

func (s *server) respondTarget(w http.ResponseWriter, r *http.Request, id int64, status int) {
	sc, targets, ok := s.withScope(w, r)
	if !ok {
		return
	}
	for i := range targets {
		if targets[i].ID == id {
			body, err := targetJSON(sc, &targets[i])
			if err != nil {
				internalError(w, err)
				return
			}
			writeJSON(w, status, body)
			return
		}
	}
	internalError(w, fmt.Errorf("api: target %d vanished after write", id))
}

// checkAgentNames refuses an `agents` list that names an agent the caller may
// not use. The UI offers a picker so it cannot happen there, but the API is the
// API, and the failure it prevents is a target measured by nobody (DESIGN.md
// §4.4).
//
// A global admin may name any enrolled agent, and is told which ones exist when
// they get one wrong. Anyone else may name only the agents in their scope (see
// agentsInScope), and is told only that a name is not available: not whether it
// exists, not what else does. The two failures read the same on purpose, since
// an agent that exists and one that does not are indistinguishable to someone
// who has no business knowing.
func (s *server) checkAgentNames(ctx context.Context, set agentSet, agents *string) error {
	if agents == nil {
		return nil
	}
	if !set.all {
		var unavailable []string
		for _, want := range strings.Fields(*agents) {
			if !set.has(want) {
				unavailable = append(unavailable, strconv.Quote(want))
			}
		}
		if len(unavailable) > 0 {
			return fmt.Errorf("agent %s is not available for targets in your part of the tree",
				strings.Join(unavailable, ", "))
		}
		return nil
	}
	records, err := s.st.ListAgents(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{store.LocalAgentName: true}
	names := make([]string, 0, len(records)+1)
	names = append(names, store.LocalAgentName)
	for _, a := range records {
		if a.ID == store.LocalAgentID {
			continue
		}
		known[a.Name] = true
		names = append(names, a.Name)
	}
	var unknown []string
	for _, want := range strings.Fields(*agents) {
		if !known[want] {
			unknown = append(unknown, strconv.Quote(want))
		}
	}
	if len(unknown) > 0 {
		slices.Sort(names)
		return fmt.Errorf("no enrolled agent named %s; enrolled agents are: %s",
			strings.Join(unknown, ", "), strings.Join(names, ", "))
	}
	return nil
}

// touchesSetting reports whether a patch sets the named setting. Settings are
// nested under "settings" in the payload, so this looks there; a check on a
// top-level key would never match and the setting would go unchecked.
func touchesSetting(body map[string]json.RawMessage, name string) bool {
	raw, ok := body["settings"]
	if !ok {
		return false
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(raw, &settings); err != nil {
		return false // applyPatch reports the malformed payload
	}
	_, touched := settings[name]
	return touched
}

func touchesAgents(body map[string]json.RawMessage) bool { return touchesSetting(body, "agents") }

// adminOnlySettings are what a grant on a subtree does not confer, because their
// effect leaves the subtree. dscp marks the prober's traffic on the network it
// runs on, which is the operator's network and not a customer's: an editor could
// mark a flood as network control. retention_s deletes history, and the
// measurements are the product; a positive value is the one setting that makes a
// request able to destroy what smokeng exists to keep. Both stay with a global
// admin, as agents, tokens and grants do.
var adminOnlySettings = []string{"dscp", "retention_s"}

// refuseAdminOnly answers 403 if the request sets one of adminOnlySettings and
// the caller is not a global admin, and reports whether it did. It names the
// setting, which is theirs to know: it is on the node they are editing.
func refuseAdminOnly(w http.ResponseWriter, sc *Scope, body map[string]json.RawMessage) func() {
	if sc.IsGlobalAdmin() {
		return nil
	}
	for _, name := range adminOnlySettings {
		if touchesSetting(body, name) {
			return func() {
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error": name + " is a setting only a global administrator may change: its effect reaches beyond a subtree",
				})
			}
		}
	}
	return nil
}

// applyPatch mutates n with the fields present in body. A key that is absent
// leaves the field alone; a key explicitly set to null clears it. That
// distinction is the whole point of the override UI, so the payload is
// decoded key-by-key rather than into a struct.
func applyPatch(n *tree.Target, body map[string]json.RawMessage) error {
	if raw, ok := body["parent_id"]; ok {
		if isNull(raw) {
			return errors.New("parent_id may not be null; there is exactly one root")
		}
		var v int64
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("parent_id: %w", err)
		}
		n.ParentID = &v
	}
	if raw, ok := body["name"]; ok {
		if isNull(raw) {
			return errors.New("name may not be null")
		}
		if err := json.Unmarshal(raw, &n.Name); err != nil {
			return fmt.Errorf("name: %w", err)
		}
	}
	for _, f := range []struct {
		key string
		dst **string
	}{{"host", &n.Host}, {"address_family", &n.AddressFamily}, {"title", &n.Title}, {"notes", &n.Notes}} {
		if raw, ok := body[f.key]; ok {
			if err := patch(f.key, raw, f.dst); err != nil {
				return err
			}
		}
	}
	for key, dst := range map[string]*bool{"hidden": &n.Hidden, "enabled": &n.Enabled} {
		if raw, ok := body[key]; ok {
			var v bool
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			*dst = v
		}
	}
	if raw, ok := body["sort_order"]; ok {
		var v int
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("sort_order: %w", err)
		}
		n.SortOrder = v
	}

	if raw, ok := body["settings"]; ok {
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(raw, &settings); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		ints := map[string]**int{
			"interval_s":         &n.Settings.IntervalS,
			"pings_per_interval": &n.Settings.PingsPerInterval,
			"burst_gap_ms":       &n.Settings.BurstGapMS,
			"timeout_ms":         &n.Settings.TimeoutMS,
			"packet_size":        &n.Settings.PacketSize,
			"dscp":               &n.Settings.DSCP,
			"trace_interval_s":   &n.Settings.TraceIntervalS,
			"retention_s":        &n.Settings.RetentionS,
			"probe_port":         &n.Settings.ProbePort,
		}
		bools := map[string]**bool{
			"tls_skip_verify": &n.Settings.TLSSkipVerify,
		}
		strs := map[string]**string{
			"probe_mode":  &n.Settings.ProbeMode,
			"agents":      &n.Settings.Agents,
			"probe_type":  &n.Settings.ProbeType,
			"dns_query":   &n.Settings.DNSQuery,
			"dns_rr_type": &n.Settings.DNSRRType,
			"http_path":   &n.Settings.HTTPPath,
			// The UI sends this as an array of series names, handled below; a
			// space-separated string still works and means the same thing.
			"graph_series":    &n.Settings.GraphSeries,
			"positional_loss": &n.Settings.PositionalLoss,
		}
		for key, raw := range settings {
			// graph_series travels as an array of series names, which is what
			// a set of checkboxes naturally produces. An empty array is not
			// null: it means draw none, while null means inherit.
			if key == "graph_series" && !isNull(raw) {
				var list []string
				if err := json.Unmarshal(raw, &list); err == nil {
					joined := strings.Join(list, " ")
					n.Settings.GraphSeries = &joined
					continue
				}
			}
			// The UI sends agents as an array; a string still works and means
			// the same thing.
			if key == "agents" && !isNull(raw) {
				var list []string
				if err := json.Unmarshal(raw, &list); err == nil {
					joined := strings.Join(list, " ")
					n.Settings.Agents = &joined
					continue
				}
			}
			var err error
			switch {
			case ints[key] != nil:
				err = patch("settings."+key, raw, ints[key])
			case bools[key] != nil:
				err = patch("settings."+key, raw, bools[key])
			case strs[key] != nil:
				err = patch("settings."+key, raw, strs[key])
			default:
				err = fmt.Errorf("settings.%s: unknown setting", key)
			}
			if err != nil {
				return err
			}
		}
	}
	if n.Name != "" {
		n.Name = strings.TrimSpace(n.Name)
	}
	return nil
}

// patch sets *dst from raw: null clears it, anything else decodes into a T.
func patch[T any](key string, raw json.RawMessage, dst **T) error {
	if isNull(raw) {
		*dst = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*dst = &v
	return nil
}

func isNull(raw json.RawMessage) bool {
	return string(raw) == "null"
}

func decodeObject(r *http.Request) (map[string]json.RawMessage, error) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	return body, nil
}

// synthID returns an id no existing target uses, for validating a node that
// has not been written yet.
func synthID(targets []tree.Target) int64 {
	maxID := int64(0)
	for _, t := range targets {
		maxID = max(maxID, t.ID)
	}
	return maxID + 1
}
