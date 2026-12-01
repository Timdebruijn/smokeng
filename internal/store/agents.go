package store

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/timdebruijn/smokeng/internal/store/enc"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// AgentRecord is an enrolled measurement node. The master stores only the
// public key, so a compromise of this database does not let an attacker
// impersonate an agent.
type AgentRecord struct {
	ID       int64
	Name     string
	PubKey   ed25519.PublicKey // nil for the built-in local agent
	Enabled  bool
	LastSeen int64 // unix seconds, 0 if it has never reported
	// Version is what the agent said it was running, last time it reported.
	// Empty for the local prober, and for an agent that has never been heard
	// from or predates version reporting.
	Version string
	// Features is what the agent announced when it last pulled its targets,
	// comma-separated. nil means it has never said (it has not pulled from a
	// master of this version or later); "" means it pulled and announced nothing.
	Features *string
}

func (s *SQLite) ListAgents(ctx context.Context) ([]AgentRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, pubkey, enabled, last_seen, version, features FROM agents ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRecord
	for rows.Next() {
		var a AgentRecord
		var pub []byte
		var lastSeen sql.NullInt64
		var version, features sql.NullString
		if err := rows.Scan(&a.ID, &a.Name, &pub, &a.Enabled, &lastSeen, &version, &features); err != nil {
			return nil, err
		}
		if features.Valid {
			a.Features = &features.String
		}
		a.Version = version.String
		if len(pub) > 0 {
			a.PubKey = ed25519.PublicKey(pub)
		}
		a.LastSeen = lastSeen.Int64
		out = append(out, a)
	}
	return out, rows.Err()
}

// AgentNames returns every enrolled agent's name keyed by id, including the
// built-in local agent (id 0). It exists for callers, like the alert
// manager, that only need the name and must not import AgentRecord's package
// to get it (internal/alert cannot import internal/store: store already
// imports alert for the rule types it persists).
func (s *SQLite) AgentNames(ctx context.Context) (map[int64]string, error) {
	records, err := s.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(records))
	for _, a := range records {
		out[a.ID] = a.Name
	}
	return out, nil
}

// validAgentName refuses a name that cannot be told apart in the places it is
// used. A target names its agents in one space-separated string, so a name with
// a space is two names the moment it is written there: RenameAgent to "b c"
// rewrote a target's list from "ams-01" into two agents, neither of which
// exists. The same goes for the characters that are not text.
func validAgentName(name string) error {
	if name == "" || name == LocalAgentName {
		return fmt.Errorf("store: %q is not a usable agent name", name)
	}
	if utf8.RuneCountInString(name) > 64 || !utf8.ValidString(name) {
		return fmt.Errorf("store: an agent name is at most 64 characters of valid UTF-8")
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("store: agent name %q contains whitespace or a control character (U+%04X)", name, r)
		}
	}
	return nil
}

// AddAgent enrols an agent by name and public key directly. This is the
// manual path used by `smokeng agent add`; the token flow
// (RedeemEnrolmentToken, in enrol.go) inserts the agent itself, in the same
// transaction as spending the token, rather than calling this.
func (s *SQLite) AddAgent(ctx context.Context, name string, pub ed25519.PublicKey) (AgentRecord, error) {
	if err := validAgentName(name); err != nil {
		return AgentRecord{}, err
	}
	if len(pub) != ed25519.PublicKeySize {
		return AgentRecord{}, fmt.Errorf("store: public key is %d bytes, want %d",
			len(pub), ed25519.PublicKeySize)
	}
	id, err := allocAgentID(ctx, s.db)
	if err != nil {
		return AgentRecord{}, err
	}
	if _, err := s.db.ExecContext(ctx,
		"INSERT INTO agents (id, name, pubkey, enabled) VALUES (?, ?, ?, 1)", id, name, []byte(pub)); err != nil {
		return AgentRecord{}, err
	}
	return AgentRecord{ID: id, Name: name, PubKey: pub, Enabled: true}, nil
}

// SetAgentEnabled disables or re-enables an agent. Disabling is the reversible
// alternative to removal: measurements it already submitted stay.
func (s *SQLite) SetAgentEnabled(ctx context.Context, id int64, enabled bool) error {
	res, err := s.db.ExecContext(ctx, "UPDATE agents SET enabled = ? WHERE id = ?", enabled, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("store: no agent with id %d", id)
	}
	return nil
}

// RemoveAgent deletes an agent that has reported no measurements; one with any
// is refused with ErrAgentHasHistory: history outlives the thing that produced it.
func (s *SQLite) RemoveAgent(ctx context.Context, id int64) error {
	if id == LocalAgentID {
		return fmt.Errorf("store: the local agent cannot be removed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Measurements are labelled by agent, so removing one that has reported
	// would leave a series nothing can name. This project disables targets
	// rather than deleting them for the same reason: the measurement was true
	// when it was taken and the history is the product.
	var measurements int
	if err := tx.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM measurements WHERE agent_id = ?)", id).Scan(&measurements); err != nil {
		return err
	}
	if measurements != 0 {
		return fmt.Errorf("%w: agent %d has reported measurements", ErrAgentHasHistory, id)
	}
	// A spent enrolment token records how an agent came to exist; keep the row
	// but drop the reference, so removing the agent is not blocked by its own
	// paper trail.
	if _, err := tx.ExecContext(ctx,
		"UPDATE enrolment_tokens SET agent_id = NULL WHERE agent_id = ?", id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM agents WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("store: no agent with id %d", id)
	}
	return tx.Commit()
}

// ErrAgentHasHistory reports an agent that cannot be removed because its
// measurements would be orphaned. Disabling it is the reversible equivalent.
var ErrAgentHasHistory = errors.New("store: agent has measurement history")

// TouchAgent records that an agent was heard from — so an operator can tell a
// silent agent from a busy one — and what it says it is running.
//
// The version arrives in an unsigned header. That is deliberate and worth
// knowing: the request it rides on is signed, so nobody can inject
// measurements this way, but the string itself is not covered by the
// signature. It is display metadata about an agent that has already proven
// who it is — not something to make a trust decision on.
func (s *SQLite) TouchAgent(ctx context.Context, id, at int64, version string) error {
	if version == "" {
		_, err := s.db.ExecContext(ctx, "UPDATE agents SET last_seen = ? WHERE id = ?", at, id)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE agents SET last_seen = ?, version = ? WHERE id = ?", at, version, id)
	return err
}

// SetAgentFeatures records the feature words an agent announced. It writes only
// when they differ from what is stored (IS NOT treats NULL as a value), so an
// agent pulling every minute does not rewrite its row each time.
func (s *SQLite) SetAgentFeatures(ctx context.Context, id int64, features string) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE agents SET features = ? WHERE id = ? AND features IS NOT ?", features, id, features)
	return err
}

// PendingMeasurements returns buffered measurements an agent has not yet had
// confirmed by the master, oldest first so a backlog drains in order.
func (s *SQLite) PendingMeasurements(ctx context.Context, limit int) ([]Measurement, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT target_id, agent_id, family, ts, sent, received, flags, samples, icmp_error, send_error, loss_mask, probe_error
		FROM measurements WHERE submitted = 0 ORDER BY ts LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Measurement
	for rows.Next() {
		var m Measurement
		var blob []byte
		if err := rows.Scan(&m.TargetID, &m.AgentID, &m.Family, &m.TS, &m.Sent, &m.Received,
			&m.Flags, &blob, &m.ICMPErr, &m.SendErr, &m.LossMask, &m.ProbeErr); err != nil {
			return nil, err
		}
		if m.Samples, err = enc.Decode(blob); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachPendingSeries(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// attachPendingSeries fills in the extra per-packet distributions for the
// measurements about to be pushed. Without it an agent would measure jitter and
// then drop it on the floor at the point of submission — the master would show
// the round trip and nothing else, and only for remotely probed targets, which
// is precisely the kind of difference nobody notices for months.
//
// The rows are read in one query rather than one per measurement, scoped to the
// (target, agent, family) series the page actually holds so the primary key can serve
// it. The exact key match below discards anything else inside those spans.
func (s *SQLite) attachPendingSeries(ctx context.Context, ms []Measurement) error {
	if len(ms) == 0 {
		return nil
	}
	type key = struct {
		target, agent int64
		family        tree.Family
		ts            int64
	}
	type span = struct{ lo, hi int64 }
	byKey := make(map[key]*Measurement, len(ms))
	// One time span per series, not one for the whole page. The
	// primary key leads with target_id, agent_id and family, so a bare ts range
	// matches no index and scans the table — which is what migration v10 was
	// written to stop happening on the outbox, for the same reason: an agent
	// drains this every fifteen seconds, and a week offline leaves tens of
	// thousands of rows to scan on each of them.
	spans := make(map[seriesKey]span, 8)
	for i := range ms {
		byKey[key{ms[i].TargetID, ms[i].AgentID, ms[i].Family, ms[i].TS}] = &ms[i]
		pair := seriesKey{ms[i].TargetID, ms[i].AgentID, ms[i].Family}
		sp, seen := spans[pair]
		if !seen {
			spans[pair] = span{ms[i].TS, ms[i].TS}
			continue
		}
		if ms[i].TS < sp.lo {
			sp.lo = ms[i].TS
		}
		if ms[i].TS > sp.hi {
			sp.hi = ms[i].TS
		}
		spans[pair] = sp
	}
	// In chunks, because SQLite caps expression-tree depth at 1000 and each
	// OR'd group costs several nodes. A page of 2000 measurements can span far
	// more than a thousand targets on a large fleet, or on an agent catching up
	// after downtime, and one over-deep statement does not degrade — it errors,
	// which fails the whole drain and leaves the outbox to retry the identical
	// query every fifteen seconds forever. That is a harder failure than the
	// table scan this replaced, so the query is split rather than risked.
	for chunk := range slices.Chunk(slices.Collect(maps.Keys(spans)), pendingSeriesChunk) {
		if err := s.readPendingSeriesChunk(ctx, chunk, spans, byKey); err != nil {
			return err
		}
	}
	return nil
}

// seriesKey names a series: what a primary key leads with.
type seriesKey struct {
	target, agent int64
	family        tree.Family
}

// pendingSeriesChunk is how many series go into one statement.
// Well under the depth ceiling: a thousand pairs is where SQLite refuses, and
// there is nothing to gain from crowding it.
const pendingSeriesChunk = 100

func (s *SQLite) readPendingSeriesChunk(ctx context.Context, pairs []seriesKey,
	spans map[seriesKey]struct{ lo, hi int64 }, byKey map[struct {
		target, agent int64
		family        tree.Family
		ts            int64
	}]*Measurement) error {
	var where strings.Builder
	args := make([]any, 0, len(pairs)*5)
	for _, pair := range pairs {
		if where.Len() > 0 {
			where.WriteString(" OR ")
		}
		where.WriteString("(target_id = ? AND agent_id = ? AND family = ? AND ts >= ? AND ts <= ?)")
		sp := spans[pair]
		args = append(args, pair.target, pair.agent, pair.family, sp.lo, sp.hi)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT target_id, agent_id, family, ts, series, samples FROM measurement_series WHERE "+
			where.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k struct {
			target, agent int64
			family        tree.Family
			ts            int64
		}
		var name string
		var blob []byte
		if err := rows.Scan(&k.target, &k.agent, &k.family, &k.ts, &name, &blob); err != nil {
			return err
		}
		m := byKey[k]
		if m == nil {
			// Not an error here, unlike on the master: this range can legitimately
			// contain series for measurements outside the page the limit returned.
			continue
		}
		vals, err := enc.DecodeSigned(blob)
		if err != nil {
			return fmt.Errorf("store: pending series %q at (%d,%d,%d): %w",
				name, k.target, k.agent, k.ts, err)
		}
		if m.Series == nil {
			m.Series = make(map[string][]int32, 2)
		}
		m.Series[name] = vals
	}
	return rows.Err()
}

// DropSubmitted forgets measurements the master has confirmed. It runs only
// after a confirmed response: forgetting them any earlier would lose data
// whenever a push failed halfway.
//
// They are deleted rather than marked. This database is an outbox, not an
// archive — the master holds the history — and keeping every row forever left
// a long-running agent scanning an ever-growing table every fifteen seconds to
// find the handful that were still pending.
func (s *SQLite) DropSubmitted(ctx context.Context, ms []Measurement) error {
	if len(ms) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		"DELETE FROM measurements WHERE target_id = ? AND agent_id = ? AND family = ? AND ts = ?")
	if err != nil {
		return err
	}
	defer stmt.Close()
	// The outbox drops the series with the measurement it belongs to. An agent
	// that kept them would grow the table it was rewritten to stop growing.
	delSeries, err := tx.PrepareContext(ctx,
		"DELETE FROM measurement_series WHERE target_id = ? AND agent_id = ? AND family = ? AND ts = ?")
	if err != nil {
		return err
	}
	defer delSeries.Close()
	for _, m := range ms {
		if _, err := stmt.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS); err != nil {
			return err
		}
		if _, err := delSeries.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PathChange is a recorded route to a target at a moment in time.
type PathChange struct {
	TargetID, AgentID int64
	Family            tree.Family
	TS                int64
	Hops              string
}

// LastPath returns the most recently recorded path, or "" if none.
func (s *SQLite) LastPath(ctx context.Context, targetID, agentID int64, family tree.Family) (string, error) {
	var hops string
	err := s.db.QueryRowContext(ctx,
		"SELECT hops FROM paths WHERE target_id = ? AND agent_id = ? AND family = ? ORDER BY ts DESC LIMIT 1",
		targetID, agentID, family).Scan(&hops)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hops, err
}

// RecordPath appends a path change. Callers write only when the path differs
// from the last one: a route is stable for days and then is not, so storing
// every run would be the same list thousands of times over.
func (s *SQLite) RecordPath(ctx context.Context, targetID, agentID int64, family tree.Family, ts int64, hops string) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT OR REPLACE INTO paths (target_id, agent_id, family, ts, hops) VALUES (?, ?, ?, ?, ?)",
		targetID, agentID, family, ts, hops)
	return err
}

// PendingPaths returns the path changes an agent has not yet had confirmed by
// the master, oldest first.
func (s *SQLite) PendingPaths(ctx context.Context, limit int) ([]PathChange, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT target_id, agent_id, family, ts, hops FROM paths
		WHERE submitted = 0 ORDER BY ts LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PathChange
	for rows.Next() {
		var c PathChange
		if err := rows.Scan(&c.TargetID, &c.AgentID, &c.Family, &c.TS, &c.Hops); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PathsSubmitted records that the master confirmed these changes, and forgets
// every confirmed change but the latest per series. Unlike a measurement, the
// latest is kept: the agent decides whether a traceroute found a change by
// comparing it with the last path it recorded (LastPath), and with that gone
// every next run would look like one, and arrive at the master as a mark where
// the route did not change.
func (s *SQLite) PathsSubmitted(ctx context.Context, cs []PathChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range cs {
		if _, err := tx.ExecContext(ctx,
			"UPDATE paths SET submitted = 1 WHERE target_id = ? AND agent_id = ? AND family = ? AND ts = ?",
			c.TargetID, c.AgentID, c.Family, c.TS); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM paths WHERE target_id = ? AND agent_id = ? AND family = ? AND submitted = 1
			  AND ts < (SELECT MAX(ts) FROM paths WHERE target_id = ? AND agent_id = ? AND family = ?)`,
			c.TargetID, c.AgentID, c.Family, c.TargetID, c.AgentID, c.Family); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// IngestPaths writes the path changes a remote agent submitted, under its id.
// As with measurements, the first write wins: a replayed or retried
// submission changes nothing, and an agent cannot rewrite a change it has
// already reported. It returns how many were already there.
func (s *SQLite) IngestPaths(ctx context.Context, agentID int64, cs []PathChange) (duplicates int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, c := range cs {
		res, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO paths (target_id, agent_id, family, ts, hops, submitted) VALUES (?, ?, ?, ?, ?, 1)",
			c.TargetID, agentID, c.Family, c.TS, c.Hops)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			duplicates++
		}
	}
	return duplicates, tx.Commit()
}

// PathChanges returns the changes for one series over [from, to), plus the
// one in force when the window opened — without it a window that contains no
// change would look as though the path were unknown.
func (s *SQLite) PathChanges(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]PathChange, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, hops FROM paths
		WHERE target_id = ? AND agent_id = ? AND family = ? AND ts < ?
		  AND ts >= COALESCE((SELECT MAX(ts) FROM paths
		                      WHERE target_id = ? AND agent_id = ? AND family = ? AND ts <= ?), 0)
		ORDER BY ts`, targetID, agentID, family, to, targetID, agentID, family, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PathChange
	for rows.Next() {
		c := PathChange{TargetID: targetID, AgentID: agentID, Family: family}
		if err := rows.Scan(&c.TS, &c.Hops); err != nil {
			return nil, err
		}
		if len(out) == maxPathRows {
			return nil, tooLarge("route changes", maxPathRows)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
