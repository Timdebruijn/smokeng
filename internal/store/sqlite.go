package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	_ "modernc.org/sqlite"

	"github.com/timdebruijn/smokeng/internal/losspattern"
	"github.com/timdebruijn/smokeng/internal/report"
	"github.com/timdebruijn/smokeng/internal/series"
	"github.com/timdebruijn/smokeng/internal/store/enc"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// Schema version 1 (DESIGN.md §3.1). The root target row and the 'local'
// agent are seeded here so a fresh database is immediately valid: the root
// carries the complete set of inheritable defaults that tree.New requires.
const schemaV1 = `
CREATE TABLE targets (
  id             INTEGER PRIMARY KEY,
  parent_id      INTEGER REFERENCES targets(id),
  name           TEXT NOT NULL,
  host           TEXT,
  address_family TEXT CHECK (address_family IN ('v4','v6')),
  title          TEXT,
  notes          TEXT,
  hidden         INTEGER NOT NULL DEFAULT 0,
  enabled        INTEGER NOT NULL DEFAULT 1,
  sort_order     INTEGER NOT NULL DEFAULT 0,
  interval_s         INTEGER,
  pings_per_interval INTEGER,
  probe_mode         TEXT CHECK (probe_mode IN ('burst','spread')),
  burst_gap_ms       INTEGER,
  timeout_ms         INTEGER,
  packet_size        INTEGER,
  dscp               INTEGER,
  agents             TEXT,
  UNIQUE (parent_id, name)
);

CREATE TABLE measurements (
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL DEFAULT 0,
  ts        INTEGER NOT NULL,
  sent      INTEGER NOT NULL,
  received  INTEGER NOT NULL,
  flags     INTEGER NOT NULL DEFAULT 0,
  samples   BLOB NOT NULL,
  PRIMARY KEY (target_id, agent_id, ts)
) WITHOUT ROWID;

CREATE TABLE agents (
  id        INTEGER PRIMARY KEY,
  name      TEXT NOT NULL UNIQUE,
  pubkey    BLOB,
  enabled   INTEGER NOT NULL DEFAULT 1,
  last_seen INTEGER
);

CREATE TABLE resolutions (
  target_id INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  address   TEXT NOT NULL,
  PRIMARY KEY (target_id, ts)
);

INSERT INTO targets (id, parent_id, name, interval_s, pings_per_interval,
                     probe_mode, burst_gap_ms, timeout_ms, packet_size, dscp, agents)
VALUES (1, NULL, '', 60, 20, 'burst', 10, 1000, 56, 0, 'local');


INSERT INTO agents (id, name) VALUES (0, 'local');
`

// SQLite implements Store on a single SQLite database file.
type SQLite struct {
	db *sql.DB
	// treeWrites admits one ChangeTargets at a time before it takes a connection.
	// Its callback reads through the pool while its transaction holds one, so
	// with as many waiting writers as connections none could finish.
	treeWrites chan struct{}
	// detect is whether writing an interval also tests its series for loss at
	// fixed send positions. See DetectPositionalLoss.
	detect atomic.Bool
}

var _ Store = (*SQLite)(nil)

// Open opens (creating and migrating if needed) the database at path.
func Open(path string) (*SQLite, error) {
	if err := secureDatabase(path); err != nil {
		return nil, err
	}
	dsn := "file:" + escapePath(path) +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(10000)" +
		// Every transaction here writes. A deferred one reads first and takes
		// the write lock only at its first write, and in WAL mode that upgrade
		// fails at once with BUSY_SNAPSHOT when another writer committed in
		// between: the busy timeout does not apply to it. Taking the lock at
		// BEGIN makes the transaction wait its turn instead.
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Bound the pool. database/sql opens connections without limit by default,
	// and every concurrent caller that finds none free gets a new one: a browser
	// opening several graph requests at once, agents polling for assignments,
	// alert evaluation and baselines all read through this handle. A slow spell
	// then grows the pool instead of queueing on it, and each connection is a
	// SQLite connection with its own page cache.
	//
	// Not the prober: its writer is a single goroutine flushing synchronously,
	// so a slow write blocks that loop and the ticker drops the tick rather than
	// starting a second writer.
	//
	// The number matters far less than having one: writes serialise on SQLite's
	// own lock whatever it is, and readers wait out the busy_timeout above.
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)
	s := &SQLite{db: db, treeWrites: make(chan struct{}, 1)}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	secureSidecars(path)
	return s, nil
}

// escapePath makes a filesystem path safe inside a URI DSN, which is what
// modernc.org/sqlite takes: the characters that would otherwise break URI
// parsing are percent-encoded.
// "?" and "#" as well: a path with either was cut there as a URI, so
// "a?b.db" opened a database called "a" with none of the pragmas, and
// "a#b.db" the same, silently, in rollback-journal mode.
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", " ", "%20", "?", "%3F", "#", "%23").Replace(path)
}

// OpenReadOnly opens an existing database for reading only, for a command that
// runs next to a live server. It does not migrate, create the file or touch its
// permissions: a second process doing any of that to a database the server owns
// is how a read-only tool ends up changing things, so a schema that is not the
// one this binary knows is refused instead of upgraded.
func OpenReadOnly(path string) (*SQLite, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("store: open %s read-only: %w", path, err)
	}
	// No journal_mode pragma: setting WAL is a write, and the server has
	// already put the file in it.
	dsn := "file:" + escapePath(path) +
		"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &SQLite{db: db, treeWrites: make(chan struct{}, 1)}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: read schema version of %s: %w", path, err)
	}
	if version != len(migrations) {
		db.Close()
		return nil, fmt.Errorf("store: %s is at schema v%d, this binary expects v%d: "+
			"run this command with the same smokeng version as the server", path, version, len(migrations))
	}
	return s, nil
}

// migrations are applied in order; index i takes the schema from version i to
// i+1. Existing databases only run what they have not seen.
var migrations = []string{
	schemaV1,
	// v2: record the ICMP error that explains a failed ping, so refusal is
	// distinguishable from silence.
	`ALTER TABLE measurements ADD COLUMN icmp_error INTEGER`,
	// v3: alert rules, attached to tree nodes and inherited by subtree, plus
	// the per-series state that makes hysteresis survive a restart.
	`
CREATE TABLE alert_rules (
  id              INTEGER PRIMARY KEY,
  target_id       INTEGER NOT NULL REFERENCES targets(id),
  name            TEXT NOT NULL,
  metric          TEXT NOT NULL CHECK (metric IN ('loss','median','p95','spread')),
  op              TEXT NOT NULL CHECK (op IN ('>','<')),
  threshold       REAL NOT NULL,
  for_intervals   INTEGER NOT NULL DEFAULT 3,
  clear_intervals INTEGER NOT NULL DEFAULT 3,
  enabled         INTEGER NOT NULL DEFAULT 1,
  UNIQUE (target_id, name)
);

CREATE TABLE alert_state (
  rule_id   INTEGER NOT NULL REFERENCES alert_rules(id),
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL,
  firing    INTEGER NOT NULL DEFAULT 0,
  since     INTEGER,
  streak    INTEGER NOT NULL DEFAULT 0,
  last_ts   INTEGER,
  value     REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (rule_id, target_id, agent_id)
) WITHOUT ROWID;
`,
	// v4: server-side secrets that must outlive a restart, starting with the
	// session signing key — a fresh key on every start would log everyone out.
	`CREATE TABLE settings (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID`,
	// v5: an agent's outbox marker. A remote agent writes measurements to its
	// own database first and only forgets them once the master has confirmed
	// receipt, so an unreachable master costs latency rather than data. The
	// column is unused on a master, where nothing ever reads it.
	`ALTER TABLE measurements ADD COLUMN submitted INTEGER NOT NULL DEFAULT 0`,
	// v6: path correlation. Paths are stable for days and then are not, so a
	// row is written only when one differs from the last — the same
	// change-only shape the resolutions log uses, and for the same reason.
	`
CREATE TABLE paths (
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  hops      TEXT NOT NULL,
  PRIMARY KEY (target_id, agent_id, ts)
) WITHOUT ROWID;

ALTER TABLE targets ADD COLUMN trace_interval_s INTEGER;
UPDATE targets SET trace_interval_s = 300 WHERE parent_id IS NULL;
`,
	// v7: enrolment tokens (DESIGN.md §9b). Only the hash is stored: a stolen
	// database must not yield a usable credential. The name is fixed when the
	// token is minted, so an agent cannot choose what to call itself.
	`
CREATE TABLE enrolment_tokens (
  id         INTEGER PRIMARY KEY,
  token_hash BLOB NOT NULL UNIQUE,
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  used_at    INTEGER,
  agent_id   INTEGER REFERENCES agents(id)
);
`,
	// v8: scoped authorisation (DESIGN.md §7.4). A grant is (OIDC group, node,
	// role) and applies to that node and its whole subtree, the way every other
	// setting on this tree inherits. Keyed on group, never on a person: one
	// person is a group of one in the provider.
	`
CREATE TABLE grants (
  id         INTEGER PRIMARY KEY,
  group_name TEXT NOT NULL,
  target_id  INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
  role       TEXT NOT NULL CHECK (role IN ('viewer','editor')),
  UNIQUE (group_name, target_id)
);
`,
	// v9: what alerting has done, as opposed to what it is doing now.
	// alert_state holds only the present, so a transition was delivered to the
	// webhook and then forgotten: nobody could answer "when did this last
	// fire" from smokeng itself. The rule's name and description are copied in
	// rather than referenced, so history survives the rule being renamed,
	// re-thresholded or deleted — an entry that changes meaning afterwards is
	// not a record of anything.
	`
CREATE TABLE alert_events (
  id          INTEGER PRIMARY KEY,
  ts          INTEGER NOT NULL,
  rule_id     INTEGER NOT NULL,
  target_id   INTEGER NOT NULL,
  agent_id    INTEGER NOT NULL,
  firing      INTEGER NOT NULL,
  rule_name   TEXT NOT NULL,
  describes   TEXT NOT NULL,
  value       REAL NOT NULL
);
CREATE INDEX alert_events_ts ON alert_events (ts DESC);
`,
	// v10: an agent drains its outbox oldest-first every fifteen seconds, and
	// without this the query was a full scan plus a sort of a table that only
	// grows. Partial, so it costs nothing on a master, where no row is ever
	// pending.
	`CREATE INDEX measurements_pending ON measurements (ts) WHERE submitted = 0`,
	// v11: what each agent is running. A fleet upgrades one host at a time,
	// and the version an agent reports is how you tell which of them still
	// predates a fix to the measurement path — which is not a cosmetic
	// question when the fix was to the timestamps themselves.
	`ALTER TABLE agents ADD COLUMN version TEXT`,
	// v12: what a target is measured with, as opposed to when (DESIGN.md
	// §3.2b). Inheritable like every other setting, so the columns are NULL
	// where a node inherits. Per-type settings live beside it as columns
	// rather than in a blob, because a value the UI shows has to be able to
	// say which node it came from.
	`
ALTER TABLE targets ADD COLUMN probe_type TEXT;
ALTER TABLE targets ADD COLUMN probe_port INTEGER;
ALTER TABLE targets ADD COLUMN dns_query TEXT;
ALTER TABLE targets ADD COLUMN dns_rr_type TEXT;
ALTER TABLE targets ADD COLUMN http_path TEXT;
UPDATE targets SET probe_type = 'icmp' WHERE parent_id IS NULL AND probe_type IS NULL;
`,
	// v13: whether an https probe verifies the far end's certificate.
	// Inheritable, and false at the root, so turning it off is a decision
	// written on one node rather than a property of the installation.
	`
ALTER TABLE targets ADD COLUMN tls_skip_verify INTEGER;
UPDATE targets SET tls_skip_verify = 0 WHERE parent_id IS NULL AND tls_skip_verify IS NULL;
`,
	// v14: acknowledgement of a firing alert. acked_since records the firing
	// episode (its `since`) the acknowledgement applies to, so an ack mutes
	// only this episode: when the alert resolves and later re-fires with a new
	// since, the ack no longer matches and it demands attention again. acked_at
	// and acked_by are for display and audit.
	`
ALTER TABLE alert_state ADD COLUMN acked_since INTEGER;
ALTER TABLE alert_state ADD COLUMN acked_at INTEGER;
ALTER TABLE alert_state ADD COLUMN acked_by TEXT;
`,
	// v15: how long to keep a target's raw measurements, in seconds. Inheritable
	// like every other setting, and 0 at the root — meaning keep forever, the
	// default that honours the promise of full resolution kept for good. A
	// positive value is the operator's own bound: measurements older than it are
	// deleted whole, never consolidated, so history before the horizon reads as
	// absent rather than as the coarsened average this project refuses to invent.
	`
ALTER TABLE targets ADD COLUMN retention_s INTEGER;
UPDATE targets SET retention_s = 0 WHERE parent_id IS NULL AND retention_s IS NULL;
`,
	// v16: silences. A silence suppresses delivery and attention for matching
	// alerts over a time window — a maintenance window booked ahead, or a known
	// issue muted for a few hours — without touching the rule. A NULL scope
	// column is a wildcard; target_id matches a node and its subtree, and falls
	// away with the node (ON DELETE CASCADE). The window is [starts_at, ends_at).
	`
CREATE TABLE silences (
  id         INTEGER PRIMARY KEY,
  target_id  INTEGER REFERENCES targets(id) ON DELETE CASCADE,
  agent_id   INTEGER,
  rule_id    INTEGER,
  starts_at  INTEGER NOT NULL,
  ends_at    INTEGER NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX silences_window ON silences (ends_at);
`,
	// v17: distribution-shape alert metrics. The metric CHECK has to widen to
	// admit 'shape' and 'bimodality', and two columns (mode, baseline) join the
	// rule — both need rebuilding alert_rules, which alert_state references by a
	// foreign key. Rather than toggle foreign_keys (a no-op inside this
	// transaction), the live alert_state is set aside, the rebuild runs with
	// nothing referencing the old table, and the state is restored against the
	// new one, whose ids are unchanged. Firing and acknowledgement state survives.
	`
CREATE TABLE alert_state_bak AS SELECT * FROM alert_state;
DELETE FROM alert_state;
CREATE TABLE alert_rules_new (
  id              INTEGER PRIMARY KEY,
  target_id       INTEGER NOT NULL REFERENCES targets(id),
  name            TEXT NOT NULL,
  metric          TEXT NOT NULL CHECK (metric IN ('loss','median','p95','spread','shape','bimodality')),
  op              TEXT NOT NULL CHECK (op IN ('>','<')),
  threshold       REAL NOT NULL,
  for_intervals   INTEGER NOT NULL DEFAULT 3,
  clear_intervals INTEGER NOT NULL DEFAULT 3,
  enabled         INTEGER NOT NULL DEFAULT 1,
  mode            TEXT NOT NULL DEFAULT '',
  baseline        TEXT NOT NULL DEFAULT '',
  UNIQUE (target_id, name)
);
INSERT INTO alert_rules_new
  (id, target_id, name, metric, op, threshold, for_intervals, clear_intervals, enabled)
  SELECT id, target_id, name, metric, op, threshold, for_intervals, clear_intervals, enabled
  FROM alert_rules;
DROP TABLE alert_rules;
ALTER TABLE alert_rules_new RENAME TO alert_rules;
INSERT INTO alert_state SELECT * FROM alert_state_bak;
DROP TABLE alert_state_bak;
`,
	// v18: captured reference distributions for golden-baseline shape rules. One
	// per rule, replaced when recaptured, and gone with the rule. The samples are
	// stored in the same encoding measurements use, and what they were taken from
	// (the window, the series) is kept alongside so the UI can say what the
	// reference actually is rather than presenting an anonymous curve.
	`
CREATE TABLE alert_baselines (
  rule_id     INTEGER PRIMARY KEY REFERENCES alert_rules(id) ON DELETE CASCADE,
  target_id   INTEGER NOT NULL,
  agent_id    INTEGER NOT NULL,
  from_ts     INTEGER NOT NULL,
  to_ts       INTEGER NOT NULL,
  intervals   INTEGER NOT NULL,
  samples     BLOB NOT NULL,
  captured_at INTEGER NOT NULL,
  captured_by TEXT NOT NULL DEFAULT ''
);
`,
	// v19: the extra per-packet series a probe can measure beside the round
	// trip, one row per (measurement, series). A side table rather than more
	// columns on measurements: only irtt produces any of these, so columns
	// would be null for every other probe, and the set is open — irtt alone
	// offers one-way delay and server processing time beside the two kept here,
	// and adding one should not rewrite the table every measurement lives in.
	//
	// Absence is meaningful and is the only way this is recorded: a series that
	// the far end gave no timestamps for has no row, which reads as "not
	// measured" rather than as zero jitter.
	`
CREATE TABLE measurement_series (
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  series    TEXT NOT NULL,
  samples   BLOB NOT NULL,
  PRIMARY KEY (target_id, agent_id, ts, series)
) WITHOUT ROWID;
`,
	// v20: which of those series a target graphs. Display only — every series
	// measured is stored whatever this says, so switching one on shows the
	// history it already has rather than starting it from the moment somebody
	// thought to ask. The root defaults to "all": a measurement taken and not
	// shown is one nobody knows to look for.
	`
ALTER TABLE targets ADD COLUMN graph_series TEXT;
UPDATE targets SET graph_series = 'all' WHERE parent_id IS NULL AND graph_series IS NULL;
`,
	// v21: why the local side could not send. FlagSendFailed said that it
	// happened and nothing said why, so a target failing to send one probe an
	// interval was indistinguishable between a far end refusing the packets and
	// this prober never getting them out — a network fault and a bug here,
	// reported identically. Null for every interval that sent everything, and
	// for every measurement taken before this column existed.
	`ALTER TABLE measurements ADD COLUMN send_error INTEGER`,
	// v22: target and agent ids stop being reused. See ids.go.
	seedIDsMigration(),
	// v23: a severity per rule, for the webhook's severity label. Every
	// existing rule keeps what it sent before, warning.
	`ALTER TABLE alert_rules ADD COLUMN severity TEXT NOT NULL DEFAULT 'warning'
  CHECK (severity IN ('critical','warning','info'))`,
	// v24: an agent sends the path changes it discovers (§9a), so its buffer
	// has to know which it has sent. On an agent, what is already here was
	// traced before v0.26.0, at its own default rather than as the master
	// asked; that history is not shipped after the fact. The latest path per
	// target is, though: the agent compares each new traceroute with it, so
	// marked as sent it would hold back the current route until the route
	// changed, and the master would show none for that vantage point. (On a
	// master the rows are its own and nothing reads the column.)
	`ALTER TABLE paths ADD COLUMN submitted INTEGER NOT NULL DEFAULT 0;
UPDATE paths SET submitted = 1
  WHERE ts < (SELECT MAX(p.ts) FROM paths p WHERE p.target_id = paths.target_id AND p.agent_id = paths.agent_id);
CREATE INDEX paths_pending ON paths (ts) WHERE submitted = 0;`,
	// v25: which probes of an interval were lost, in send order (lossmask.go).
	// Samples are stored sorted, so without this the position of a loss is gone.
	// NULL is not recorded: every interval before this column, and every one with
	// no loss, total loss, or positions that cannot be trusted.
	`ALTER TABLE measurements ADD COLUMN loss_mask BLOB`,
	// v26: the intervals the master found to lose probes at fixed places in the
	// send order (internal/losspattern), one row each; no row means not flagged.
	// A table of its own rather than a quality-flag bit: all eight bits of flags
	// are taken, and its width is fixed in the agent protocol and in the browser
	// reader. A bit could not say which positions, either.
	//
	// The partial index is what the detector reads through. "The last sixty
	// intervals of this series that recorded a mask" is a seek into it and a walk
	// of sixty entries; without it that is a scan of up to a day of rows, since
	// most intervals carry no mask, once per lossy interval written. Nothing is
	// flagged retroactively: the rows are written as intervals arrive.
	`CREATE TABLE positional_loss (
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  p         REAL    NOT NULL,
  intervals INTEGER NOT NULL,
  lost      INTEGER NOT NULL,
  counts    BLOB    NOT NULL,
  PRIMARY KEY (target_id, agent_id, ts)
) WITHOUT ROWID;
CREATE INDEX measurements_masked ON measurements (target_id, agent_id, ts) WHERE loss_mask IS NOT NULL;`,
	// v27: whether alert rules on loss count the intervals v26 flagged. Only the
	// root is set, to exclude: loss from a target's own rate limiter is not loss
	// on the network, and a rule that pages on it pages about the target's
	// configuration. Everything below inherits, so a subtree can say flag_only.
	`ALTER TABLE targets ADD COLUMN positional_loss TEXT;
UPDATE targets SET positional_loss = 'exclude' WHERE parent_id IS NULL AND positional_loss IS NULL;`,
	// v28: the address family joins the key of every series table. A target is
	// about to be measurable over IPv4 and IPv6 at once, and those are two
	// series: keyed on (target, agent, ts) the second would overwrite the first.
	// The key changes, so the tables are rebuilt; the alert tables are not
	// touched here. See familyMigration for what each existing row is given.
	familyMigration(),
	// v29: alerting gets the address family: a rule's state is kept per series,
	// and events, baselines and silences say which family they are about. See
	// alertFamilyMigration.
	alertFamilyMigration(),
	// v30: a target may say address_family = 'both'. The column's CHECK only
	// allows v4 and v6, and a CHECK cannot be altered, so the column is replaced
	// by a new one with the wider CHECK. targets is not rebuilt: other tables
	// reference it with cascading foreign keys, and a rebuild is a drop and a
	// recreate. Dropping a column is allowed because nothing else names it: no
	// index, view, trigger, foreign key or other CHECK, and its own column-level
	// CHECK goes with it (SQLite 3.35+). The column ends up last in the table;
	// every reader names its columns (targetCols), none reads by position.
	`ALTER TABLE targets ADD COLUMN address_family_v30 TEXT CHECK (address_family_v30 IN ('v4','v6','both'));
UPDATE targets SET address_family_v30 = address_family;
ALTER TABLE targets DROP COLUMN address_family;
ALTER TABLE targets RENAME COLUMN address_family_v30 TO address_family;`,
	// v31: irtt HMAC keys set from the web UI, keyed on the endpoint the
	// target is configured with (host:port). Master only; a keyfile on the
	// host still wins over a row here.
	`CREATE TABLE irtt_keys (
  endpoint   TEXT PRIMARY KEY,
  key        TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
)`,
	// v32: why an application-level probe got no successful answer (a refused
	// connection, an HTTP status, a DNS rcode), the most frequent per interval.
	// Nullable, like send_error: older rows simply do not know.
	`ALTER TABLE measurements ADD COLUMN probe_error INTEGER`,
	// v33: the feature words an agent announced when it last pulled its targets
	// (X-Agent-Features), comma-separated. NULL means it has never said, which is
	// not the same as an empty string: that is an agent that pulled and announced
	// nothing. The master reads it to say why an agent is not measuring a target.
	`ALTER TABLE agents ADD COLUMN features TEXT`,
	// v34: the history of one target, newest first, for the alerts panel on its
	// detail screen. alert_events_ts serves only the unfiltered list; for one
	// target the query walked the whole table, which is never pruned. Column
	// order is the filter, then the query's ORDER BY, so the rows of one target
	// come out already sorted and the limit stops the read early. Building it is
	// one pass over the table inside the start-up transaction.
	`CREATE INDEX alert_events_target ON alert_events (target_id, ts DESC, id DESC)`,
	// v35: API tokens, the credential a monitoring tool presents instead of a
	// session. Only the SHA-256 of the token is kept. target_id is the subtree
	// the token may read, NULL for the whole tree; the cascade is what makes a
	// token stop working when its node is deleted, rather than silently widening
	// to nothing or to everything.
	`
CREATE TABLE api_tokens (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL UNIQUE,
  token_hash   BLOB NOT NULL UNIQUE,
  target_id    INTEGER REFERENCES targets(id) ON DELETE CASCADE,
  caps         TEXT NOT NULL,
  last4        TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  created_by   TEXT NOT NULL DEFAULT '',
  expires_at   INTEGER,
  last_used_at INTEGER
);
`,
}

func (s *SQLite) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if version >= len(migrations) {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for v := version; v < len(migrations); v++ {
		if _, err := tx.Exec(migrations[v]); err != nil {
			return fmt.Errorf("store: apply schema v%d: %w", v+1, err)
		}
	}
	// PRAGMA does not take a bound parameter.
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) Close() error { return s.db.Close() }

// DetectPositionalLoss switches on, for this handle, the test for loss at fixed
// send positions: every interval written that lost some probes is judged, in
// the write's transaction, against its series' recent masks, and flagged ones
// get a positional_loss row. The master switches it on. An agent's local
// buffer does not: it would be judging its own series on the master's behalf,
// and nothing reads the result there. Call it before the handle is shared.
func (s *SQLite) DetectPositionalLoss() { s.detect.Store(true) }

// WriteMeasurements writes a batch, replacing rows at existing keys. With
// detection on it sets Positional on the elements of ms that were flagged, so
// the caller can pass the same batch on (to alerting) without asking again.
func (s *SQLite) WriteMeasurements(ctx context.Context, ms []Measurement) error {
	_, err := s.writeMeasurements(ctx, ms, true)
	return err
}

// IngestMeasurements writes what a remote agent submitted, keeping what is
// already stored: a row at an existing (target, agent, family, ts) is left exactly as
// it is, and is not among the rows returned, which are the ones stored.
//
// WriteMeasurements replaces instead, and for the local prober that is right —
// it is the writer of its own rows. For an agent it meant that a second signed
// submission for an interval it had already reported, with different values,
// silently rewrote stored history. First write wins, so a stored interval is
// the interval the agent reported at the time. A replay changes nothing either
// way, being byte-identical; what this changes is a submission that is not.
//
// The rows returned carry Positional where detection flagged them.
func (s *SQLite) IngestMeasurements(ctx context.Context, ms []Measurement) (stored []Measurement, err error) {
	return s.writeMeasurements(ctx, ms, false)
}

// writeMeasurements is the one write path. replace chooses what happens at an
// existing key: overwrite it (the owner rewriting its own row) or keep it.
// It returns the rows that were actually written, in the order given.
func (s *SQLite) writeMeasurements(ctx context.Context, ms []Measurement, replace bool) (written []Measurement, err error) {
	if len(ms) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	verb := "INSERT OR REPLACE INTO"
	suffix := ""
	if !replace {
		verb, suffix = "INSERT INTO", " ON CONFLICT DO NOTHING"
	}
	stmt, err := tx.PrepareContext(ctx, verb+` measurements (target_id, agent_id, family, ts, sent, received, flags, samples, icmp_error, send_error, loss_mask, probe_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`+suffix)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	// A measurement is replaced wholesale, so its old series rows have to go
	// with it. Without the delete, a target whose peer stopped returning
	// timestamps would keep serving the jitter it measured the last time it
	// could — the stalest possible reading, presented as current.
	delSeries, err := tx.PrepareContext(ctx, `
		DELETE FROM measurement_series WHERE target_id = ? AND agent_id = ? AND family = ? AND ts = ?`)
	if err != nil {
		return nil, err
	}
	defer delSeries.Close()
	putSeries, err := tx.PrepareContext(ctx, `
		INSERT INTO measurement_series (target_id, agent_id, family, ts, series, samples)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, err
	}
	defer putSeries.Close()
	detect := s.detect.Load()
	var history, delPositional, putPositional *sql.Stmt
	if detect {
		// Newest first, so that LIMIT keeps the newest Window. The partial
		// index measurements_masked serves it: (target, agent, family, ts) in order.
		if history, err = tx.PrepareContext(ctx, historyQuery); err != nil {
			return nil, err
		}
		defer history.Close()
		if delPositional, err = tx.PrepareContext(ctx, `
			DELETE FROM positional_loss WHERE target_id = ? AND agent_id = ? AND family = ? AND ts = ?`); err != nil {
			return nil, err
		}
		defer delPositional.Close()
		if putPositional, err = tx.PrepareContext(ctx, `
			INSERT INTO positional_loss (target_id, agent_id, family, ts, p, intervals, lost, counts)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`); err != nil {
			return nil, err
		}
		defer putPositional.Close()
	}
	for i := range ms {
		m := &ms[i]
		if m.Received != len(m.Samples) {
			return nil, fmt.Errorf("store: measurement (%d,%d,%d): received=%d but %d samples",
				m.TargetID, m.AgentID, m.TS, m.Received, len(m.Samples))
		}
		blob, err := enc.Encode(m.Samples)
		if err != nil {
			return nil, err
		}
		res, err := stmt.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS, m.Sent, m.Received,
			m.Flags, blob, m.ICMPErr, m.SendErr, m.LossMask, m.ProbeErr)
		if err != nil {
			return nil, err
		}
		// Keeping an existing row means keeping its series too: they belong to
		// the interval that was stored, not to the one that was offered.
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 0 {
			continue
		}
		if _, err := delSeries.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS); err != nil {
			return nil, err
		}
		if detect {
			// As with the series: a replaced interval is a different interval,
			// and a flag earned by the old one must not outlive it.
			m.Positional = nil
			if _, err := delPositional.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS); err != nil {
				return nil, err
			}
			if m.LossMask != nil {
				pl, err := detectPositional(ctx, history, m)
				if err != nil {
					return nil, err
				}
				if pl != nil {
					cblob := EncodePositionalCounts(pl.Counts)
					if _, err := putPositional.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS,
						pl.P, pl.Intervals, pl.Lost, cblob); err != nil {
						return nil, err
					}
					m.Positional = pl
				}
			}
		}
		written = append(written, *m)
		for _, name := range slices.Sorted(maps.Keys(m.Series)) {
			if !series.Valid(name) {
				return nil, fmt.Errorf("store: measurement (%d,%d,%d): unknown series %q",
					m.TargetID, m.AgentID, m.TS, name)
			}
			sblob, err := enc.EncodeSigned(m.Series[name])
			if err != nil {
				return nil, fmt.Errorf("store: measurement (%d,%d,%d) series %q: %w",
					m.TargetID, m.AgentID, m.TS, name, err)
			}
			if _, err := putSeries.ExecContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS, name, sblob); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return written, nil
}

// historyQuery reads a series' latest recorded masks up to a given interval.
// INDEXED BY is not decoration: left to itself the planner prefers the primary
// key, which has the same leading columns, and walks every unmasked interval of
// the day to find sixty masked ones. loss_mask IS NOT NULL is what makes the
// partial index applicable.
const historyQuery = `
	SELECT ts, sent, received, loss_mask FROM measurements INDEXED BY measurements_masked
	WHERE target_id = ? AND agent_id = ? AND family = ? AND ts <= ? AND ts >= ? AND loss_mask IS NOT NULL
	ORDER BY ts DESC LIMIT ?`

// detectPositional runs the test on the window that ends at m, which is
// already written in the transaction, as are any earlier rows of the same
// batch. It returns nil when the window is not flagged.
func detectPositional(ctx context.Context, history *sql.Stmt, m *Measurement) (*PositionalLoss, error) {
	rows, err := history.QueryContext(ctx, m.TargetID, m.AgentID, m.Family, m.TS, m.TS-losspattern.MaxAgeS, losspattern.Window)
	if err != nil {
		return nil, err
	}
	var newestFirst []losspattern.Interval
	for rows.Next() {
		var ts int64
		var sent, received int
		var mask []byte
		if err := rows.Scan(&ts, &sent, &received, &mask); err != nil {
			rows.Close()
			return nil, err
		}
		// A row that does not decode is one that was not recorded.
		spread, lost, err := DecodeLossMask(mask, sent, received)
		if err != nil {
			continue
		}
		newestFirst = append(newestFirst, losspattern.Interval{TS: ts, Spread: spread, Lost: lost})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	// The window has to end at m. If m's own mask did not decode it is not in
	// the list, and judging what is there would be judging the interval before
	// it and filing the verdict under this one.
	if len(newestFirst) == 0 || newestFirst[0].TS != m.TS {
		return nil, nil
	}
	slices.Reverse(newestFirst)
	v := losspattern.Test(newestFirst, false)
	if !v.Flagged {
		return nil, nil
	}
	return &PositionalLoss{P: v.P, Intervals: v.Intervals, Lost: v.Lost, Counts: v.Counts}, nil
}

func (s *SQLite) QueryRange(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]Measurement, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, sent, received, flags, samples, icmp_error, send_error, loss_mask, probe_error FROM measurements
		WHERE target_id = ? AND agent_id = ? AND family = ? AND ts >= ? AND ts < ?
		ORDER BY ts`, targetID, agentID, family, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Measurement
	var samples int
	for rows.Next() {
		m := Measurement{TargetID: targetID, AgentID: agentID, Family: family}
		var blob []byte
		if err := rows.Scan(&m.TS, &m.Sent, &m.Received, &m.Flags, &blob, &m.ICMPErr, &m.SendErr, &m.LossMask, &m.ProbeErr); err != nil {
			return nil, err
		}
		// Counted from the column, before the blob is decoded, so the row that
		// would cross the limit is never allocated.
		if samples += m.Received; samples > maxSamplesPerRead {
			return nil, tooLarge("samples", maxSamplesPerRead)
		}
		if m.Samples, err = enc.Decode(blob); err != nil {
			return nil, fmt.Errorf("store: measurement (%d,%d,%d): %w", targetID, agentID, m.TS, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachSeries(ctx, targetID, agentID, family, from, to, out); err != nil {
		return nil, err
	}
	if err := s.attachPositional(ctx, targetID, agentID, family, from, to, out); err != nil {
		return nil, err
	}
	return out, nil
}

// attachPositional fills in Positional for an already-read range, in one query
// rather than one per interval.
func (s *SQLite) attachPositional(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64, ms []Measurement) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, p, intervals, lost, counts FROM positional_loss
		WHERE target_id = ? AND agent_id = ? AND family = ? AND ts >= ? AND ts < ?`,
		targetID, agentID, family, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	byTS := make(map[int64]*Measurement, len(ms))
	for i := range ms {
		byTS[ms[i].TS] = &ms[i]
	}
	for rows.Next() {
		var ts int64
		var pl PositionalLoss
		var blob []byte
		if err := rows.Scan(&ts, &pl.P, &pl.Intervals, &pl.Lost, &blob); err != nil {
			return err
		}
		m := byTS[ts]
		if m == nil {
			continue // pruned together with its measurement, so only a stray
		}
		// Derived data: one that will not decode is not flagged, and the
		// interval stays readable, as with the optional series.
		if pl.Counts, err = DecodePositionalCounts(blob, m.Sent); err != nil {
			log.Printf("store: measurement (%d,%d,%d) positional loss will not decode (%v); "+
				"serving the interval unflagged", targetID, agentID, ts, err)
			continue
		}
		m.Positional = &pl
	}
	return rows.Err()
}

// attachSeries fills in the extra per-packet distributions for an already-read
// range, in one query rather than one per interval.
func (s *SQLite) attachSeries(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64, ms []Measurement) error {
	// Deliberately not skipped when the range holds no measurements. An orphan
	// arises from a measurement being deleted, so a window with nothing left in
	// it is exactly where one would sit — returning early here pointed the
	// detector away from its own most likely cause.
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, series, samples FROM measurement_series
		WHERE target_id = ? AND agent_id = ? AND family = ? AND ts >= ? AND ts < ?`,
		targetID, agentID, family, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	byTS := make(map[int64]*Measurement, len(ms))
	for i := range ms {
		byTS[ms[i].TS] = &ms[i]
	}
	for rows.Next() {
		var ts int64
		var name string
		var blob []byte
		if err := rows.Scan(&ts, &name, &blob); err != nil {
			return err
		}
		m := byTS[ts]
		if m == nil {
			// A series row with no measurement is a broken invariant, not a
			// row to skip: it means a measurement was deleted without its
			// series, and the next prune would leave it behind forever.
			return fmt.Errorf("store: series %q at (%d,%d,%d) has no measurement",
				name, targetID, agentID, ts)
		}
		vals, err := enc.DecodeSigned(blob)
		if err != nil {
			// Not fatal, unlike an orphan. These series are optional, and
			// failing the read took the whole window with them — the latency
			// graph, the loss rail, the quality flags and baseline capture all
			// returned 500 because one byte of an optional jitter distribution
			// was wrong, with no way to repair it short of sqlite3 against the
			// production database. Absence is what an undecodable distribution
			// honestly is, and it is already how the graph renders "not
			// measured". Say so in the log and keep the interval readable.
			log.Printf("store: measurement (%d,%d,%d) series %q will not decode (%v); "+
				"serving the interval without it", targetID, agentID, ts, name, err)
			continue
		}
		if m.Series == nil {
			m.Series = make(map[string][]int32, 2)
		}
		m.Series[name] = vals
	}
	return rows.Err()
}

// AvailabilitySeries returns just the reachability of each interval in the
// window — sent and received, no samples — for an availability report. It skips
// the per-sample decode QueryRange does, so a month-long window costs a scan of
// small integer columns rather than a decode of every distribution.
func (s *SQLite) AvailabilitySeries(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]report.Point, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ts, sent, received FROM measurements
		WHERE target_id = ? AND agent_id = ? AND family = ? AND ts >= ? AND ts < ?
		ORDER BY ts`, targetID, agentID, family, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []report.Point
	for rows.Next() {
		var p report.Point
		if err := rows.Scan(&p.TS, &p.Sent, &p.Received); err != nil {
			return nil, err
		}
		if len(out) == maxAvailabilityRows {
			return nil, tooLarge("intervals", maxAvailabilityRows)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

const targetCols = `id, parent_id, name, host, address_family, title, notes,
	hidden, enabled, sort_order, interval_s, pings_per_interval, probe_mode,
	burst_gap_ms, timeout_ms, packet_size, dscp, agents, trace_interval_s, probe_type, probe_port, dns_query, dns_rr_type, http_path, tls_skip_verify, retention_s, graph_series, positional_loss`

func (s *SQLite) ListTargets(ctx context.Context) ([]tree.Target, error) {
	return listTargets(ctx, s.db)
}

// listTargets reads the whole tree through anything that can query, so a write
// can read it inside the transaction that then changes it.
func listTargets(ctx context.Context, q queryer) ([]tree.Target, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+targetCols+" FROM targets ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tree.Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func scanTarget(rows *sql.Rows) (tree.Target, error) {
	var t tree.Target
	st := &t.Settings
	err := rows.Scan(&t.ID, &t.ParentID, &t.Name, &t.Host, &t.AddressFamily, &t.Title, &t.Notes,
		&t.Hidden, &t.Enabled, &t.SortOrder, &st.IntervalS, &st.PingsPerInterval, &st.ProbeMode,
		&st.BurstGapMS, &st.TimeoutMS, &st.PacketSize, &st.DSCP, &st.Agents, &st.TraceIntervalS,
		&st.ProbeType, &st.ProbePort, &st.DNSQuery, &st.DNSRRType, &st.HTTPPath, &st.TLSSkipVerify,
		&st.RetentionS, &st.GraphSeries, &st.PositionalLoss)
	return t, err
}

func (s *SQLite) UpsertTarget(ctx context.Context, t *tree.Target) error {
	return upsertTarget(ctx, s.db, t)
}

func upsertTarget(ctx context.Context, q idRunner, t *tree.Target) error {
	// A new target gets an id from the counter, never the next free rowid: a
	// deleted target's id must not come back (see ids.go).
	if t.ID == 0 {
		id, err := allocTargetID(ctx, q)
		if err != nil {
			return err
		}
		t.ID = id
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO targets (id, parent_id, name, host, address_family, title, notes,
			hidden, enabled, sort_order, interval_s, pings_per_interval, probe_mode,
			burst_gap_ms, timeout_ms, packet_size, dscp, agents, trace_interval_s,
			probe_type, probe_port, dns_query, dns_rr_type, http_path, tls_skip_verify, retention_s,
			graph_series, positional_loss)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			parent_id = excluded.parent_id, name = excluded.name,
			host = excluded.host, address_family = excluded.address_family,
			title = excluded.title, notes = excluded.notes,
			hidden = excluded.hidden, enabled = excluded.enabled,
			sort_order = excluded.sort_order,
			interval_s = excluded.interval_s,
			pings_per_interval = excluded.pings_per_interval,
			probe_mode = excluded.probe_mode,
			burst_gap_ms = excluded.burst_gap_ms,
			timeout_ms = excluded.timeout_ms,
			packet_size = excluded.packet_size,
			dscp = excluded.dscp,
			agents = excluded.agents,
			trace_interval_s = excluded.trace_interval_s,
			probe_type = excluded.probe_type,
			probe_port = excluded.probe_port,
			dns_query = excluded.dns_query,
			dns_rr_type = excluded.dns_rr_type,
			http_path = excluded.http_path,
			tls_skip_verify = excluded.tls_skip_verify,
			retention_s = excluded.retention_s,
			graph_series = excluded.graph_series,
			positional_loss = excluded.positional_loss`,
		t.ID, t.ParentID, t.Name, t.Host, t.AddressFamily,
		t.Title, t.Notes, t.Hidden, t.Enabled, t.SortOrder,
		t.Settings.IntervalS, t.Settings.PingsPerInterval,
		t.Settings.ProbeMode, t.Settings.BurstGapMS,
		t.Settings.TimeoutMS, t.Settings.PacketSize,
		t.Settings.DSCP, t.Settings.Agents,
		t.Settings.TraceIntervalS,
		t.Settings.ProbeType, t.Settings.ProbePort,
		t.Settings.DNSQuery, t.Settings.DNSRRType,
		t.Settings.HTTPPath, t.Settings.TLSSkipVerify,
		t.Settings.RetentionS, t.Settings.GraphSeries, t.Settings.PositionalLoss)
	return err
}

// PruneMeasurements deletes one target's measurements older than cutoff (a Unix
// second), across every agent that measured it, and returns how many rows went.
//
// It deletes in time slices of sliceS seconds, oldest first, rather than in one
// statement: a target that has accumulated months of data before retention is
// first switched on would otherwise hold a single write lock for the length of
// a delete of hundreds of thousands of rows, and this project will not let
// housekeeping stall the prober. Each slice is a short lock; the loop yields the
// database between them and stops as soon as the oldest surviving row is within
// the horizon. Deletion is by whole interval — a pruned measurement is gone, not
// summarised, so history before the horizon reads as absent, never as an average.
func (s *SQLite) PruneMeasurements(ctx context.Context, targetID, cutoff, sliceS int64) (int64, error) {
	if sliceS <= 0 {
		sliceS = 6 * 3600
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		var oldest sql.NullInt64
		if err := s.db.QueryRowContext(ctx,
			"SELECT MIN(ts) FROM measurements WHERE target_id = ?", targetID).Scan(&oldest); err != nil {
			return total, err
		}
		if !oldest.Valid || oldest.Int64 >= cutoff {
			return total, nil
		}
		end := min(oldest.Int64+sliceS, cutoff)
		// The measurement and its extra series go in one transaction. Deleting
		// them separately and dying in between would leave series rows whose
		// measurement is gone, which is not a tidiness problem: reading a range
		// containing one is a hard error, so a crash mid-prune would make that
		// window unreadable rather than merely untidy.
		n, err := func() (int64, error) {
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return 0, err
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM measurement_series WHERE target_id = ? AND ts < ?", targetID, end); err != nil {
				return 0, err
			}
			// Likewise the positional flags: they are derived from the intervals
			// being deleted, and one left behind describes nothing.
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM positional_loss WHERE target_id = ? AND ts < ?", targetID, end); err != nil {
				return 0, err
			}
			res, err := tx.ExecContext(ctx,
				"DELETE FROM measurements WHERE target_id = ? AND ts < ?", targetID, end)
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return 0, err
			}
			return n, tx.Commit()
		}()
		if err != nil {
			return total, err
		}
		total += n
		// end is strictly greater than the oldest row, so a slice always removes
		// at least that row; a zero here would mean the count is untrustworthy,
		// and looping on it would spin. Stop rather than risk that.
		if n == 0 {
			return total, nil
		}
	}
}

func (s *SQLite) RecordResolution(ctx context.Context, targetID int64, family tree.Family, ts int64, address string) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT OR REPLACE INTO resolutions (target_id, family, ts, address) VALUES (?, ?, ?, ?)",
		targetID, family, ts, address)
	return err
}

// LastResolution is the latest address logged for one family of the target.
// Per family because a target measured over both has two probe loops, each
// comparing the address it resolves with the last one logged. Read as the
// latest of any family, a loop that starts would take the other family's
// address for its own previous one, and log a change at its first interval
// that never happened.
func (s *SQLite) LastResolution(ctx context.Context, targetID int64, family tree.Family) (string, error) {
	var addr string
	err := s.db.QueryRowContext(ctx,
		"SELECT address FROM resolutions WHERE target_id = ? AND family = ? ORDER BY ts DESC LIMIT 1",
		targetID, family).Scan(&addr)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return addr, err
}
