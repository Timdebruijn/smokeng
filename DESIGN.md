# smokeng — Design Document

Status: **agreed 2026-08-29** (including trade-off #9). Implementation follows this
document; deviations require explicit sign-off first.

## 1. Premise

smokeng keeps the full RTT distribution per measurement interval, forever, at full
resolution, and renders it as actual density. Every design decision below is subordinate
to that: if a choice makes the distribution cheaper but lossy, it is the wrong choice.
No consolidation, no rollup, no pre-aggregation in storage: what is written is what is
kept, at every age. Drawing pools, and only drawing: a pixel column shows every sample of
every interval it covers, and the median is taken over those samples — never a median of
medians, never a stored summary (§7.2, §8.4).

## 2. Architecture overview

One Go binary, frontend embedded via `embed`. Modes:

- `smokeng serve` — the master: scheduler + probing engine + SQLite + HTTP API + web UI.
  In a single-host deployment this is the entire system.
- `smokeng agent` (v0.4) — a remote prober that runs the same probing engine and pushes
  signed measurement batches to the master. Not built until v0.4, but the wire format and
  schema are fixed now (§9).

**The prober is separable from the UI, and this is how.** `smokeng agent run` pointed at
loopback is a prober in its own process on the master's own host — the same signed path a
prober in another datacentre uses, deliberately not a second local-only mechanism. It buys
restarting the UI without interrupting measurement, and keeping the ICMP permission off
the half that serves web pages; it costs a signed HTTP round trip where there was a shared
writer, and a second unit to operate. One process stays the default because it is the
right shape for one host.

It also buys accuracy, but only for the types that need it. `icmp` is unaffected by
construction — kernel timestamps are taken as the packet crosses the wire, so no amount of
userspace work can move them, which is the whole reason §5.2 takes them there. The
userspace-timed types include scheduler delay in the RTT by definition, and a measured
comparison (Appendix A) put their p99 3–4× lower in a separate process under load,
with the median almost unchanged. That is the signature of GC and scheduler contention, and
on an instrument built to keep the distribution, a tail inflated by the prober itself is
the one kind of error the design cannot tolerate.

**A separate prober *binary* was considered and rejected.** Measured, it saves 2.7 MB of
18 — modernc.org/sqlite (~4.3 MB) and Arrow (~2.4 MB) dominate, and the agent needs both:
it buffers to SQLite and speaks Arrow ingest. The embedded frontend is 564 KB. Unused code
costs disk, not measurement: it never executes, so it cannot contend for anything. The
separation worth having is the process, not the artifact — and a second artifact would add
a version-skew axis for a 15% download.

What splitting processes does *not* fix is a panic taking everything down, since that
would only move it. Panics are contained where they happen instead: on the per-target loop
and on the per-probe goroutines, which hold no shared lock — narrow on purpose, because a
process that survives a panic into a deadlock is worse off than one that crashed. Systemd
restarts a crash and cannot see a wedge. Contained panics are counted in
`smokeng_probe_panics_total` and the target is rescheduled within `specRefresh`.

Data flow:

```
scheduler ──▶ probing engine ──▶ batch writer ──▶ SQLite
                                                    │
browser ◀── Arrow IPC ◀── HTTP API ◀────────────────┘
   │
   └─▶ Web Worker: density render → OffscreenCanvas
```

**Terminology decision.** The kickoff brief uses "probe" for two unrelated concepts: the
measurement method (SmokePing's probe: burst ICMP, continuous ICMP, …) and the remote
measurement node. This document uses:

- **probe mode** — how a target is measured (burst / spread), an inheritable target setting;
- **agent** — a measurement node. The master's built-in prober is agent 0, "local".

Wire headers accordingly become `X-Agent-Id` etc. This is a rename of the brief's
`X-Probe-Id` scheme, done now because the wire format must not break later.

## 3. Data model

### 3.1 Tables

```sql
CREATE TABLE targets (
  id             INTEGER PRIMARY KEY,
  parent_id      INTEGER REFERENCES targets(id),   -- NULL = root
  name           TEXT NOT NULL,
  host           TEXT,                              -- NULL for group nodes
  address_family TEXT CHECK (address_family IN ('v4','v6','both')),  -- NULL for groups; the column is last in the table since v30
  title          TEXT,                              -- display name; falls back to name
  notes          TEXT,                              -- free-form remark, shown in UI
  hidden         INTEGER NOT NULL DEFAULT 0,        -- measured but not shown; ≠ enabled
  enabled        INTEGER NOT NULL DEFAULT 1,
  sort_order     INTEGER NOT NULL DEFAULT 0,
  -- Inheritable settings. NULL = inherit from parent. The root row must have
  -- all of these non-NULL (enforced at the application layer).
  interval_s         INTEGER,
  pings_per_interval INTEGER,
  probe_mode         TEXT CHECK (probe_mode IN ('burst','spread')),
  burst_gap_ms       INTEGER,   -- inter-ping gap within a burst
  timeout_ms         INTEGER,   -- per-ping reply timeout
  packet_size        INTEGER,   -- ICMP payload size in bytes (default 56)
  dscp               INTEGER,   -- DSCP value on outgoing pings (QoS path testing)
  agents             TEXT,      -- space-separated agent names measuring this subtree;
                                -- root default 'local'. See §9.
  UNIQUE (parent_id, name)
);

CREATE TABLE measurements (
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL DEFAULT 0,
  family    INTEGER NOT NULL,             -- schema v28; 4, 6, or 0 = unknown (see below)
  ts        INTEGER NOT NULL,             -- interval start, unix seconds, UTC-aligned
  sent      INTEGER NOT NULL,
  received  INTEGER NOT NULL,             -- invariant: == sample count in blob
  flags      INTEGER NOT NULL DEFAULT 0,  -- see §3.4
  samples    BLOB NOT NULL,               -- encoded sorted RTTs, see §3.3
  icmp_error INTEGER,                     -- schema v2; see §3.4
  loss_mask  BLOB,                        -- schema v25; see §3.4, NULL = not recorded
  PRIMARY KEY (target_id, agent_id, family, ts)
) WITHOUT ROWID;

CREATE TABLE positional_loss (            -- schema v26; see §3.4, one row per flagged interval
  target_id INTEGER NOT NULL,
  agent_id  INTEGER NOT NULL,
  family    INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  p         REAL    NOT NULL,
  intervals INTEGER NOT NULL,
  lost      INTEGER NOT NULL,
  counts    BLOB    NOT NULL,
  PRIMARY KEY (target_id, agent_id, family, ts)
) WITHOUT ROWID;

CREATE TABLE agents (                     -- reserved now, used from v0.4
  id        INTEGER PRIMARY KEY,          -- row 0 = 'local'
  name      TEXT NOT NULL UNIQUE,
  pubkey    BLOB,                         -- Ed25519, NULL for 'local'
  enabled   INTEGER NOT NULL DEFAULT 1,
  last_seen INTEGER,
  features  TEXT                          -- schema v33; X-Agent-Features at the last pull, NULL = never said
);

CREATE TABLE resolutions (                -- DNS change log, written only on change
  target_id INTEGER NOT NULL,
  family    INTEGER NOT NULL,             -- schema v28; the family of the address
  ts        INTEGER NOT NULL,
  address   TEXT NOT NULL,
  PRIMARY KEY (target_id, family, ts)
);
```

A series is `(target_id, agent_id, family)`. The address family is in the key (schema v28)
so that the two families of one target can never overwrite or be pooled with each other.
Rows from before v28 were given the family their target has, with one exception: where the
`resolutions` log shows the target's family was changed, only the master's own rows from
the change on are certain, and the rest are stored as family 0, unknown, rather than
guessed. Rows of a target that no longer exists are unknown too.

Alerting follows the same key (schema v29): an alert's state is kept per
`(rule, target, agent, family)`, events and baselines record the family they are about (given
to old rows by the same rule as above, judged at the event's or the baseline's time), a
silence may be scoped to one family, and the webhook carries it as the `family` label.

Schema v30 widens the CHECK of `targets.address_family` to admit `both`. A CHECK cannot be
altered, and `targets` is not rebuilt (grants and silences reference it with cascading foreign
keys), so the column is added anew with the wider CHECK, filled, the old one dropped and the new
one renamed. The column ends up last; every reader names its columns.

Notes:

- `measurements` is `WITHOUT ROWID`: the table is clustered on the primary key, so the
  dominant query (range scan of one series over `[from, to)`) is a sequential B-tree walk.
- The database is the single source of truth for targets from v0.1 on. TOML is an
  import/export format (§7.3), never a file the server watches or patches.
- Address families are separate series, never averaged or pooled. A dual-stack host is one
  target with `address_family = 'both'` (schema v30; it needs a hostname, since a literal
  address has one family) or two targets, one per family. A `both` target is measured by the
  master's prober as two series with the same target id. A remote agent measures it
  over both families when its target request carries `X-Agent-Features: both` (not signed, like
  `X-Agent-Version`), and the assignment endpoint then sends `both`; to any other agent it sends
  `v4`, since an older agent refuses a family it does not know and drops its whole target sync.
- `received` is deliberately denormalized (derivable from the blob) so loss queries never
  decode blobs. On any discrepancy the blob is authoritative.
- 100% loss still writes a row (`received = 0`, empty sample section) — the loss rail
  needs those intervals.

### 3.2 Probe modes

Two modes, both v0.1, modeled as the inheritable `probe_mode` setting:

- **burst** — all N pings back-to-back with `burst_gap_ms` spacing (SmokePing-classic).
  The distribution is a snapshot of one moment in the interval.
- **spread** — N pings evenly spaced across the interval (20 pings / 60 s = one per 3 s).
  The distribution samples the whole interval; with a short interval this is effectively
  SmokePing's continuous ping probe.

Measuring one host both ways = two sibling targets (same pattern as address families).

**Further probe types are built** (decided 2026-08-29, revising the kickoff brief's
"no probe buffet" ban; landed 2026-08-30). The seam was already in place —
`measurements` is protocol-agnostic (sent / received / sorted RTT samples) — so it was
the additive migration §13 #6 predicted. The guardrail that replaces the ban: every
probe type must produce an RTT distribution of N samples per interval. A check that
yields a single scalar or an up/down status does not belong here, ever — that is the
road to a generic uptime dashboard. See §3.2b.

### 3.2b Probe types (v0.7)

`probe_mode` says *when* the N probes of an interval go out. `probe_type` says *what*
they are. It is inheritable like every other setting, defaults to `icmp`, and a host
measured two ways is two sibling targets — the same pattern address families already use.

**The guardrail from §3.2 is the admission test, and it is not negotiable:** a probe type
must produce a distribution of N round-trip times per interval. A check yielding one
number, or up/down, does not belong here however useful it might be elsewhere. That is
what keeps this a latency instrument rather than a monitoring suite.

Ten types, all built:

| Type | What it times | Why it earns its place |
| --- | --- | --- |
| `icmp` | Echo request to reply | The baseline, and kernel-timestamped |
| `dns` | Query sent to answer received | A resolver going slow looks like a healthy network on ICMP; kernel-timestamped |
| `tcp` | SYN to the handshake completing | Sees firewalls, SYN drops and a port closing, which ICMP cannot |
| `http` / `https` | Request to response headers | Service latency including TLS, for the thing users actually wait on |
| `irtt` | A UDP session against `irtt server` | Ordinary UDP: not control-plane rate-limited like ICMP, and never answered by a middlebox |
| `ntp` | An NTP client request to a time server you run, less the server's hold time | Says how far a time server's clock is out, and whether it still has a time; kernel-timestamped |
| `doh` | A DNS query over HTTPS (RFC 8484), on a fresh connection, to the answer read | Resolvers are moving to encrypted transport, and a resolver can be fast on UDP port 53 while its DoH front end is slow or serves an expired certificate |
| `stamp` | A STAMP session (RFC 8762, unauthenticated) against a reflector, less the reflector's hold time | A router answers ICMP on its control plane; a reflector stamps arrival and departure, so the time it held the packet can be taken out. Kernel-timestamped |
| `quic` | One QUIC Version Negotiation round trip (RFC 9000 section 6) to a QUIC server that answers one | A `tcp` target on 443 cannot tell whether UDP 443 is queued, limited or filtered differently; kernel-timestamped. It shows that a QUIC stack answers, not that a handshake, the certificate or HTTP/3 works |

**ntp times the exchange and keeps four decisions out of the way of the number.** The request
carries a random nonce as its Transmit Timestamp, not our clock: the server echoes it as the
Origin Timestamp, which is how a reply is known to be ours, and our send time stays local. The
sample is the NTP delay, `(T4 - T1) - (T3 - T2)`: the network part, as irtt's is, because the
server's two stamps are on one clock and need no synchronisation. The correction is all or
nothing per interval: if the hold time fits inside the round trip for every probe that gave a
sample, every sample is corrected and `server_processing` and `clock_offset` are recorded
(`clock_offset` is `((T2 - T1) + (T3 - T4)) / 2`, signed, good to within half the round trip);
if it does not for one, none is corrected and both series are absent, so that an absent series
always means the interval's round trips include the server's hold time. A far end whose two
stamps are the same reading in every reply of an interval has not measured a hold time, so
`server_processing` is absent then too, as irtt refuses stamps taken at the midpoint; the
offset does not depend on it and stays. `finalize` does this
from a per-ping hold value, which a later probe type with a far-end hold time can reuse. NTP
servers rate-limit clients (an ntpd with `limited` discards packets under two seconds apart),
so `validateSpec` refuses an `ntp` target whose probes are less than 2 s apart rather than
record the limiter's work as loss, and it is shown as not measured, on the Targets screen and on
the target's page (the API's `not_measured`). A Kiss-o'-Death (stratum 0,
checked before the leap indicator, since a kiss packet also has leap 3) and a server that says
it has no time (leap 3, or stratum 16 or more) are loss with a probe error, as a DNS answer
other than NOERROR is; a `RATE` is recorded every time and the probe does not back off. It is
the first type in `tree.LaterProbeTypes`.

**doh is its own type, not a setting on dns, because it times something else.** `dns` is one
kernel-stamped UDP packet; `doh` is a cold connection, with a TCP handshake, a TLS handshake and
then the query, the same difference as between `tcp` and `https`. The two cannot share a band, so
they cannot share a type. It is built like `https` (a connection per probe, a dial to the address
we resolved, the certificate checked against the target's host, no redirect), with four decisions.
It asks for HTTP/2 (`ForceAttemptHTTP2`): a transport with its own TLS config and dialer speaks
HTTP/1.1 otherwise, and Quad9 answers DoH over HTTP/1.1 with a 505, where Cloudflare, Google and
Quad9 all answer over HTTP/2; ALPN still lets a server that only offers HTTP/1.1 be measured. The
request is built by hand, because the DNS library's `dnshttp.NewRequest` always appends
`/dns-query` to the URL and so cannot carry a path the target configured (measured: it asked for
`/dns-query/dns-query` and got a 404). Unlike `https` the body is read and the timer stops after
it, since the answer is the body. And the query has ID 0, as RFC 8484 section 4.1 asks of a client.
An answer counts only if it is a DNS response to that query (content type, length, QR bit, ID),
and its response code is judged as `dns` judges it. It is the second type in
`tree.LaterProbeTypes`, and userspace-timed on both sides.

**quic is one Version Negotiation round trip, not a handshake.** The probe is a 1200-octet
long-header packet (RFC 9000 section 5.2.2: a server drops a smaller one of an unsupported
version) of a version of the reserved pattern `0x?a?a?a?a` (section 15), with fresh random
connection IDs. A QUIC server should answer with Version Negotiation (section 5.2.2: SHOULD, and
it MAY limit them, so a server that does not reads as loss), which costs it no cryptography, and a
reply is ours when its version is 0, its IDs are ours swapped (RFC 8999 section 6) and it lists
versions without the one we sent (section 6.2). It is `udpRoundTrip` with a different `accept`,
kernel-stamped as dns and ntp are, with no hold time and no extra series. What it cannot say is
stated in the docs: no handshake, certificate or HTTP/3.

Why not time a handshake. Measured in a prototype on 2026-12-02: timing "first Initial out, first
server packet in" through a QUIC library read about 96 ms against www.google.com where the path
was 8 ms (a Version Negotiation round trip 8.27 ms, a TCP connect 9.2 ms beside it); it depended
on whether the ClientHello was one datagram or two; and under 10% loss a retransmitted Initial
read as a 1020 ms sample instead of loss. The Version Negotiation round trip read 8.42 ms to
cloudflare.com and 8.27 ms to www.google.com beside TCP connects of 9.1 and 9.2 ms; 40 of 40
were answered (a `golang.org/x/net/quic` server, Cloudflare, Google), with replies of 27, 27 and
35 octets. It is the fourth type in `tree.LaterProbeTypes`.

**stamp is a session, and keeps six decisions.** It is the Simple Two-Way Active Measurement
Protocol (RFC 8762), unauthenticated mode, and smokeng is the Session-Sender only: it never
reflects, and it works against a STAMP reflector or a TWAMP Light one (RFC 8762 section 4.6).
Its reason to exist is what `icmp` cannot do for a router: a router answers echo requests on its
control plane, and a reflector stamps a packet when it arrives (T2) and when it leaves (T3), so
the time it held it can be taken out.

- *One session per interval.* One UDP socket connected to the reflector, a new source port the
  next interval, and one goroutine in `runTarget`, as for irtt. A socket per packet would be N
  sessions to a stateful reflector, and a router keeps per-session state with limits. Unlike irtt
  the engine's own schedule paces it: the session is handed the send times and the time the
  bucket finalizes, so `probe_mode` and `burst_gap_ms` apply unchanged, and it returns at that
  time or when its context is done, because `finalize` waits for it.
- *The hold time is taken out as for ntp and irtt.* The sample is `(T4 - T1) - (T3 - T2)`, with
  T2 and T3 read in the format the reply says (the Z bit: NTP 32.32 or PTPv2 truncated, 32 bits
  of nanoseconds), all or nothing per interval through the same per-ping hold value that ntp
  uses, and recorded as `server_processing`.
- *No clock offset, and no jitter per direction.* A router's clock is often not synchronised to
  anything, and the plan is to show the path, not the clock. The reflector stamps on its wall
  clock, which is why `trustFrom` makes irtt refuse wall-clock jitter, and it is why stamp has
  none.
- *Kernel stamps on a socket of its own,* matched by the transmit counter, which is the send
  index until a write fails: whether a failed write consumed a counter value is unknowable, so
  after one the later packets use the userspace stamp, flagged, as on the shared icmp socket.
- *TTL 255, and an Error Estimate multiplier of 1.* RFC 5357 has a sender set the TTL to 255,
  and RFC 4656 says a receiver should discard a packet whose multiplier is 0.
- *A refusal belongs to earlier packets.* The ICMP port unreachable comes back as an error from
  the next read or write and does not say which packet drew it; on a write Linux does not send
  that datagram. It is recorded against the packets sent so far with no reply, and a write that
  returned it is repeated. Not authenticated, no larger packets (RFC 8972 Extra Padding), no
  per direction figures.

It has been measured against twampy 1.3.2 as a TWAMP Light responder and not against a router:
the packet formats are from the RFC.
It is the third type in `tree.LaterProbeTypes`.

**IRTT's absolute one-way delays are not stored; what holds without synchronised clocks is.**
The type was admitted partly because it can say *which* direction is slow. Beside the round
trip smokeng keeps the inter-packet delay variation of each direction and the time the far end
held each packet, as extra series in a table of their own (`measurement_series`), so a
measurement's row is still one distribution. Absolute one-way delay is left out: it subtracts
one host's wall clock from another's, and is wrong by however far the two have drifted.

**IRTT is also the one type that is not N independent probes.** It is a session: the far
end paces the train and reports every packet, so the engine calls it once per interval
rather than once per probe. It still honours `probe_mode` — switching a target between
`icmp` and `irtt` changes what the packets are, not when they leave.

**http and https also record where a request's time went.** Three extra series in µs,
`phase_connect`, `phase_tls` (https only) and `phase_wait`, are stamped by `httptrace` hooks
around the same request; the sample is still the span from the start of the request to the
headers and does not depend on them. The stamps live on the probe's ping and `finalize`
builds the series from exactly the pings whose sample it kept, so a probe dropped as too slow
or as a clock step takes its phases with it. A phase that did not fire or came out negative is
left out of that probe, never stored as zero. For these types an interval that was probed
always has the series, empty when every probe was lost; an interval stored as no data (nothing
could be sent) has none, and neither has one from an agent that predates this, which reads as
not measured. DNS is not traced: smokeng resolves the name itself.

**An irtt server can require an HMAC key, and smokeng keeps it out of the tree.** An open
irtt server is a UDP reflection/amplification vector; `--hmac` on the server closes it to
all but key-holders. The key is a shared secret, so putting it in the target tree — where it
would travel through the target list and the exported TOML — is exactly wrong. It is keyed
on the target's configured `host:port` instead, in two places. A keyfile on a prober host,
loaded with `--irtt-hmac-keys`, works on the master and on agents. On the master a global
admin can also set or generate a key in the web UI; it is stored in the database (table
`irtt_keys`), so a database backup holds it. On one endpoint the keyfile wins. The master
does **not** hand keys down to agents (assignments carry only data), so an agent measuring an
HMAC-protected endpoint gets its own keyfile. Keying on the configured host rather than the
resolved address keeps the mapping stable across DNS changes and lets different servers hold
different keys. Key text is read as irtt reads `--hmac`: `0x` prefix is hex, else raw bytes.

**`icmp`, `dns`, `ntp`, `stamp` and `quic` are kernel-timestamped; the rest are not.** dns (and ntp and quic, through the same
UDP round trip) runs on a socket of our
own rather than the library's, precisely so SO_TIMESTAMPING can be set on it — a resolver's
latency deserves the same standard as a ping's. `tcp`, `http`, `https`, `doh` and `irtt` carry
`FlagUserspaceTX|FlagUserspaceRX` unconditionally (§5.2), and cannot be fixed the same way:
their handshakes complete inside the kernel and userspace only observes the call returning,
so there is no packet of ours left to stamp.

The gap is measured, on a two-core Debian VM under load from the instance's own API, as
spread within an interval — the width of the band the graph draws. icmp 8 µs idle and 8 µs
loaded; dns 46 µs and 41 µs; tcp 139 µs and 1764 µs. The kernel-stamped types do not move
at all. That is the whole argument for taking the timestamp in the kernel, in one table.

**Two failure modes are recorded as loss rather than as a sample**, because the alternative
draws a healthy band over an outage. An HTTP response of 400 or above, and a refused TCP
connection. Both are named once per interval in the log, so "100% loss" does not send an
operator looking at the network for a fault in the application.

**Certificate trust is split deliberately into two unequal halves.** Adding a CA
(`--tls-ca-file`, process-wide, additive to the system roots) keeps verification on and is
the answer for an internal PKI. Turning verification off (`tls_skip_verify`, inheritable,
per target) is the escape hatch, and is shown on the target's page and beside its graph —
such a measurement says something answered, not that it was the right service, and that is
a thing the reader has to be told rather than left to find in a settings table.

The asymmetry is the point. The CA is a deployment fact, so it is a flag: a PEM in the
target tree would mean shipping certificates through the API and inheriting them down the
tree. Skipping verification is a decision about one endpoint, so it is a setting, and there
is deliberately **no instance-wide switch** for it — one flag that quietly weakened every
https target at once is not a decision anyone reviewed.

**Agents receive the master's CAs with their assignments** (§9), replaced rather than
accumulated so a withdrawal reaches them, and logged with subject and fingerprint on every
change. This is the one place assignments carry something other than "what to measure", so
it is bounded explicitly: the pool reaches https probes only and never an agent's own
connection to its master, which verifies against the host's trust store. A master therefore
cannot use it to vouch for itself, and there is a test in internal/agent that pins the
separation. The residual capability a compromised master gains — making an agent report a
green measurement for an intercepted endpoint — is over endpoints whose address it already
dictates. `--no-remote-cas` declines the whole arrangement.

**`tcp` has no default port and none is guessed.** A `tcp` target with no `probe_port`
resolved is refused by `validateSpec` before it is ever scheduled, named in the log once,
and flagged on its page in the UI. Guessing 80 would produce a graph of something nobody
asked for.

**Per-type settings** are columns, not a JSON blob, so they inherit and carry provenance
like everything else — a value shown in the UI must be able to say where it came from.
Shared where the meaning genuinely coincides:

- `probe_port` — dns 53, tcp required, http 80, https 443, irtt 2112, ntp 123, doh 443, stamp 862, quic 443
- `dns_query`, `dns_rr_type` — what to ask for (dns and doh); the target's host is the server
- `http_path` — what to request (http, https; doh, default `/dns-query`); the target's host is the server

A setting belonging to an inactive type is inherited and stored as usual, and simply not
read. The UI shows only the ones the active type uses, because a form offering
`dns_rr_type` on an ICMP target invites a change that does nothing.

**Accuracy is reported, not assumed.** Only `icmp` can carry kernel timestamps: a DNS
query or a TCP handshake is timed around a userspace call, and its RTT therefore includes
scheduler jitter in exactly the way §5.2 describes. Those measurements carry
`FlagUserspaceTX` and `FlagUserspaceRX` from the start. Drawing them without the flags
would imply an accuracy the method cannot deliver, and the whole point of the flags is
that a widened band always has an attributable cause.

`irtt` is the exception in the other direction: it timestamps in the remote agent as well
as locally, which is what lets it separate the two directions — and it needs an irtt
server at the far end, so it is only usable towards hosts the operator runs.

**Load is not symmetrical across types.** Twenty ICMP echoes a minute is nothing; twenty
HTTPS requests a minute to someone else's service is a decision, not a default. Types
carry their own sensible `pings_per_interval` default rather than inheriting the ICMP
one blindly, and the documentation says plainly what each one costs the other end.

### 3.3 Sample encoding

Blob layout, format version 1:

```
byte 0        version (0x01)
varint        first RTT, in MICROSECONDS (1 µs units)
varint*       deltas to each next RTT (non-negative by construction: sorted ascending)
```

- Unit is 1 µs, not the brief's 10 µs: LAN/homelab targets sit at 100–500 µs RTT, where
  10 µs quantization produces visible banding in the smoke. 1 µs is below the noise floor
  of even kernel timestamping, so nothing renderable is lost. Kernel timestamps (ns) are
  rounded to µs at encode time.
- Sample count is implicit (varints are self-delimiting; decode to end of blob) and must
  equal `received`.
- The version byte costs ~3% and buys format evolution without a table migration
  (e.g. a future ns-unit flag).
- Typical size at 20 pings: 1 + ~3 (first value, e.g. 20 ms = 20000 µs) + 19 × ~1.5
  (deltas) ≈ **32 bytes**. No upper bound on RTT, no precision cliff.

Nothing fancier (bit-packing, per-blob compression) is worth it at ~32 bytes; sorted
delta-varint is effectively optimal for this shape of data.

### 3.4 Measurement flags

Bitfield recording *how* the measurement was taken, so degraded accuracy is observable
per row rather than silent (brief requirement):

- bit 0 — TX timestamp from userspace (kernel TX timestamping unavailable)
- bit 1 — RX timestamp from userspace
- bit 2 — raw-socket fallback (datagram ICMP socket not permitted)
- bit 3 — the socket's receive queue overflowed: some loss is ours, not the network's
- bit 4 — at least one probe drew an ICMP error; `icmp_error` names which
- bit 5 — the wall clock stepped during the interval, so its RTTs are unreliable
- bit 6 — the local stack refused to transmit some probes (no route, local firewall)
- bit 7 — the interval was finalized before its window closed (shutdown, settings change)

Added after the design was agreed (2026-08-29), on the same principle as the original
three: a measurement is worth what its conditions are worth, and every way it can mean
less than it appears to is recorded rather than inferred. `icmp_error` (schema v2) holds
the ICMP type and code most often reported in the interval, packed as `type<<8 | code`,
and is NULL when nothing was refused. It exists because total loss with a stated reason
("administratively prohibited") and total loss in silence are different findings that
call for different responses; collapsing them, as the first cut did, throws that away.
A probe the kernel declines to send counts as attempted and lost — otherwise an
unreachable target renders as an empty graph rather than as a failing one.

The frontend can badge series rendered from degraded data.

**Loss mask.** Samples are stored sorted, so which probes were lost, and where in the send
order, is gone once an interval is written; ICMP rate limiting at a target shows up
exactly there (the tail of a burst). `loss_mask` (schema v25) keeps it: one header byte,
bit 0 set when the probes were sent in `spread` mode and clear for `burst`, bits 1–7
reserved and zero; then `ceil(sent/8)` bytes in which probe *i* in send order is bit
`i%8` (least significant first) of byte *i/8*, set when it got no valid reply within the
timeout. Bits past the last probe are zero, and a reader refuses a mask whose length,
reserved bits, padding or number of set bits (`sent − received`) are wrong. NULL means not
recorded, which is the case for every interval before v25 and for any interval where the
mask would mislead or say nothing: probe type `irtt` (its result order is not verified to
be the send order); an interval where not every configured probe was attempted and
counted; one flagged send-failed, truncated, socket-overflow or clock-step (some of the
loss is ours, at an unknown position); and one with no loss or total loss (the mask would
be all zeros or all ones, and the counts already say so). It is not served to the browser.

**Positional loss.** `positional_loss` (schema v26) has one row per interval that the
master found to lose probes at fixed places in the send order, keyed like `measurements`:
the test's p-value for the window ending at that interval (an upper bound on it for a
strong pattern, which is settled without counting), how many intervals and lost
probes the window held, and per send position how many of them lost it (one uvarint each).
No row means not flagged. The test itself is `internal/losspattern`; it is not restated here.

The master runs it at write time, for each interval it stores that carries a mask, inside
the write's transaction: over that series' latest sixty masked intervals no older than a
day, read through the partial index `measurements_masked`. That holds for its own prober
and for what agents push (an interval an agent resubmits is kept as it was and is not
judged again). An agent's local buffer does not run it. The rows are derived data the
master computes: an agent cannot submit one, and the protocol has no field for it. It is a
table and not a quality-flag bit because all eight bits of `flags` are taken and its width
is fixed in the agent protocol and in the browser reader, and because a bit could not say
which positions. Pruning deletes a measurement's row with it, in the same transaction;
nothing is flagged retroactively for intervals stored before v26.

### 3.5 Storage size, honestly

Per series at 1-min intervals: 525 600 rows/yr × ~55 B (blob + key + B-tree overhead)
≈ **28 MB/yr**. So:

- 100 targets, one agent: ~3 GB/yr. Trivial.
- 300 agents × 50 targets = 15 000 series: ~420 GB/yr and ~250 inserts/s. Writes are fine
  (batched inserts, §6), but a single SQLite file at that size is past its comfort zone.

**The extra series come on top of that, and for some probe types they are most of it.** Each
is a row of its own in `measurement_series`, keyed by its name. Measured on Linux with two
databases written side by side for the same 70 intervals of an `http` and an `https` target,
ten probes an interval, one build with the phase series and one without: 20 480 B more for
350 series rows, about **58 B a row** (the page size makes that ±12 B). An `http` interval
therefore stores about 117 B beside its measurement row and an `https` interval about 175 B,
so such a target takes three to four times what the figure above says; an `irtt` target has
three series rows as well. Count a series that carries them as three or four.

Practical ceiling for the SQLite backend: **low thousands of series** (~30–60 GB/yr).
Beyond that, the `Store` interface (§6) is the migration seam — a columnar backend
(ClickHouse, or DuckDB-over-Parquet partitions) slots in without touching prober or API.
Not built now; designed for.

## 4. Inheritance and provenance

### 4.1 Resolution

Effective value of an inheritable setting = first non-NULL walking from the node up to
the root. The root is required to be complete, so resolution always terminates with a
value. The tree is small (hundreds of nodes); it is loaded into memory once, resolved
there, and invalidated on any target write. No recursive CTEs on the hot path.

Non-inheritable, therefore plain NOT NULL/nullable-with-meaning columns: `name`, `host`,
`address_family`, `title`, `notes`, `hidden`, `enabled`, `sort_order`.

`agents` is the one multi-valued inheritable setting (SmokePing's per-target `slaves`
list, same semantics: which agents measure this subtree). It is a space-separated TEXT
column rather than a join table precisely so it participates in the NULL=inherit model
and gets provenance like every other setting; the master's built-in prober simply skips
targets whose effective agent list does not include `local` (SmokePing's `nomasterpoll`,
for free).

### 4.2 API shape

The API never returns a flattened effective config. Every inheritable field is an object:

```json
{
  "id": 42, "name": "cloudflare-v4", "host": "1.1.1.1", "address_family": "v4",
  "settings": {
    "pings_per_interval": {
      "local": null,
      "effective": 20,
      "source": { "id": 7, "name": "Production", "path": "/Production" }
    },
    "interval_s": {
      "local": 30,
      "effective": 30,
      "source": "local"
    }
  }
}
```

This is exactly what the admin UI needs for "20 pings, inherited from Production
[override]". Setting `local` to null via the API reverts to inheritance.

### 4.3 Alert rules

Alert rules are rows attached to tree nodes, inheriting downward. The open question —
does a child's rules *replace* or *add to* the parent's — is **decided (2026-08-29):
replace**. The nearest ancestor that defines any rules defines the whole set for its
subtree. Two reasons, pulling the same way: it is how every other inheritable setting in
this system behaves, so there is one rule to learn rather than two; and it is what
SmokePing does, so an imported configuration keeps its meaning. Accumulation would also
raise a question with no good answer — how does a child *remove* an inherited rule?

A rule tests one metric (`loss`, `median`, `p95`, `spread`) against a threshold, and
carries its own hysteresis: `for_intervals` consecutive matching intervals to fire,
`clear_intervals` consecutive non-matching to clear. `p95` and `spread` exist only because the full
distribution is kept; a tool storing one RTT per interval cannot express them.

Two properties matter more than the DSL. Continuity is literal: a gap in the series
resets the streak rather than bridging intervals nobody measured. And the quality flags
of §3.4 gate evaluation — a measurement taken while our own receive queue overflowed
does not count towards a loss rule, and one taken across a clock step does not count
towards a latency rule. Alerting on those would page someone about smokeng rather than
about the network.

### 4.4 Agent assignment (revised v0.6)

`agents` names the vantage points that measure a node and its subtree. It was a
space-separated string matched by exact equality against agent names, validated
nowhere. A typo produced a target that no agent measured, with no error, no badge and no
metric — an empty graph indistinguishable from a target that is measured and answering
nothing. That is the one place smokeng hid something it knew, and it contradicts the rest
of the design.

It becomes referential:

- The TOML form is an array: `agents = ["local", "ams-01"]`. A space-separated string is
  still accepted and means the same thing, because existing configs use it.
- `local` stays reserved for the master's own prober and cannot be an agent's name.
- Every name is checked against the enrolled agents at import and on every API write. An
  unknown name is an error that names the offender and lists what does exist.
- `config import --allow-unknown-agents` downgrades that to a warning, for the case where
  the tree is applied before the agents that will serve it are enrolled. It is a flag
  rather than the default because the common case is a typo, not a bootstrap.
- A target whose effective agent set resolves to nothing measurable is a config error, and
  `smokeng_targets_unmeasured` counts any that slip through anyway.

Inheritance stays replace-not-accumulate, for the reason §4.3 gives: a node's effective
set should be readable in one place instead of reconstructed from four ancestors. No
`agents_add`/`agents_remove`. The ergonomic problem that would solve — "everything from
local, and this subtree also from ams-01" — is a UI problem, and is solved in the UI: the
field is a multi-select pre-filled with the inherited set, so adding one vantage point is
one click that writes the whole list.

## 5. Probing engine

### 5.1 Sockets

- One ICMP datagram socket per **(address family, DSCP)** pair (`SOCK_DGRAM` +
  `IPPROTO_ICMP` / `IPPROTO_ICMPV6`), not one per family: a DSCP marking is set with
  `setsockopt` on the whole socket, so two targets that want different traffic classes
  cannot share one. Unprivileged via `net.ipv4.ping_group_range` (documented in README).
  In datagram mode the kernel owns the echo ID; demux is by sequence number, with a
  random per-ping token in the payload as a validity check. DSCP is six bits and there
  are two families, so the set is bounded at 128 sockets regardless of how the tree is
  edited; sockets are opened lazily and never closed.
- Fallback: raw socket with a clear error message explaining the sysctl, and flags bit 2
  set on all measurements (§3.4).
- Sequence allocation: single 16-bit counter per socket, pending-map `seq → (target, tx
  state)`. 65 536 in-flight pings per address family is far above any realistic load.

### 5.2 Timestamping

Full kernel timestamping on Linux, both directions, from v0.1 — not the half version:

- RX: `SO_TIMESTAMPING` (`SOF_TIMESTAMPING_RX_SOFTWARE`), timestamp read from the control
  message alongside the reply.
- TX: `SOF_TIMESTAMPING_TX_SOFTWARE`, timestamp read back from the socket error queue
  (`MSG_ERRQUEUE`), correlated to the ping by the errqueue's returned packet data. This is
  the fiddliest part of the prober and is isolated in its own package with a
  userspace-clock implementation behind the same interface.
- macOS (development platform): no `SO_TIMESTAMPING`; the userspace implementation is
  used and flags bits 0+1 are set. Dev on darwin works; accuracy claims are Linux-only.
- NIC hardware timestamping (`SOF_TIMESTAMPING_RAW_HARDWARE`) is a possible later
  refinement behind the same interface; not in scope.

### 5.3 Scheduling and interval alignment

- Interval buckets are wall-clock aligned, UTC: `ts = floor(now / interval_s) * interval_s`.
  Every agent computes the same bucket timestamps independently, so with hundreds of
  agents the shared crosshair and cross-agent comparisons align by construction — no
  clock negotiation protocol needed (agents just need sane NTP, which is a documented
  requirement anyway for a latency tool).
- Per-target phase offset within the bucket, derived deterministically from
  `hash(target_id)`: burst mode starts its burst at `bucket_start + offset`; spread mode
  shifts its evenly-spaced train by a sub-spacing offset. This prevents 100 targets
  from firing synchronized bursts while keeping recorded `ts` globally aligned.
- A bucket is finalized and written at `bucket_end + timeout_ms` (late replies within the
  timeout still count; after finalization a reply is dropped and counted in a metrics
  counter, never mutated into a written row).

### 5.4 DNS

- Hostname targets are resolved with direct DNS queries (miekg/dns against the system
  resolver) because `net.Resolver` does not expose TTLs.
- The resolved address is cached and re-resolved when its TTL expires (clamped to
  [30 s, 24 h]), asynchronously — the ping loop never blocks on DNS; it keeps using the
  previous address until a new resolution succeeds.
- On address change: log line + row in `resolutions` (§3.1). This makes anycast/failover
  flips visible in the UI later without storing anything per measurement.
- `address_family` strictly selects A vs AAAA. Never "whatever resolves". `both` is two loops,
  one per family, each resolving, checking its route and logging its resolutions on its own:
  `LastResolution` is per family, so one loop's address is never the other's previous one. A lookup that gives
  no address is logged and the interval is stored as no data with the reason `no address`
  (§8.2), not skipped silently. A lookup that fails for any reason on a name that never
  resolved is no address. A name that resolved earlier in this run of the prober keeps being
  probed at its last address while the resolvers fail, and becomes no data once a resolver
  answers that the record is gone (NOERROR or NXDOMAIN without a record of that type) and no
  other resolver has it. The cache does not outlive the process.

## 6. Storage engine

**Target, agent and alert-rule ids are never reused.** History, traceroute hops, alert
state and baselines are deliberately kept when a target or agent is deleted, and a silence
names a rule by id with no foreign key, so an id that came back would hand the next target,
agent or rule the previous one's history, or silences. The id spaces come from an
AUTOINCREMENT counter table (`target_ids`, `agent_ids`, `rule_ids`) rather than from the
rowid of the table itself, which SQLite reuses; rebuilding `targets` to add AUTOINCREMENT would mean
copying it while other tables hold foreign keys into it, inside the migration's
transaction. The counter starts above every id found anywhere in the database, deleted or
not.

**SQLite, and it is genuinely sufficient — with numbers.** The write load is hundreds of
rows *per minute* single-host, and even the hundreds-of-agents scenario is ~250 rows/s,
which batched transactions handle with an order of magnitude of headroom. The concern
"is SQLite suited for this many points" conflates row count with write rate: the row
count only costs disk (§3.5), and the query pattern (clustered range scan per series) is
exactly what a B-tree is good at. Time-series databases earn their complexity through
compression, downsampling and high-cardinality ingest — the first two are things this
project *refuses to do on principle* (downsampling) or already does better in the
application layer (the delta-varint blob is domain-specific compression a generic TSDB
cannot match), and the third is not our load profile.

Alternatives considered and rejected for now:

- **VictoriaMetrics / Prometheus-family** — one float per sample; the distribution dies
  at write time. Disqualified by the premise, not by taste.
- **ClickHouse / TimescaleDB** — a second server process; kills the single-binary
  deployment. Correct future backend at >1000s of series, reachable via `Store`.
- **DuckDB** — embedded and columnar, but optimized for analytical reads over bulk data,
  weaker at continuous small-batch ingest, and drags in CGO.

Concrete SQLite setup:

- WAL mode; `synchronous=NORMAL`; single dedicated writer goroutine; inserts batched in
  one transaction per flush tick (~1 s) — readers are never blocked (WAL).
- The local prober's writes are idempotent: `INSERT OR REPLACE` keyed on the PK, so a
  prober restart is a no-op. Remote agent batches (§9) are the opposite on purpose:
  `INSERT … ON CONFLICT DO NOTHING`, first write wins, so a replay is a no-op and an agent
  cannot rewrite history it has already reported.
- Driver: `modernc.org/sqlite` (pure Go) so the single static binary cross-compiles
  without CGO. Escape hatch: if batch-insert or range-scan throughput measures >2× worse
  than mattn/go-sqlite3 in a real benchmark, swap drivers behind `database/sql` — no
  schema or code impact.
- Backup story for ops: the WAL setup is Litestream-compatible out of the box; documented
  in the README, not built in.

The `Store` interface stays narrow and concrete — roughly: write measurement batch, read
series range, target CRUD, agent CRUD. No speculative abstraction beyond what the API
and prober actually call.

## 7. HTTP API

### 7.1 Endpoints (v0.1)

```
GET  /api/v1/targets                            tree incl. provenance objects (§4.2)
GET  /api/v1/measurements?target_id=&agent_id=&from=&to=
                                                Arrow IPC stream (§7.2)
GET  /healthz
GET  /metrics                                   Prometheus metrics about smokeng itself
POST /api/v1/ingest                             v0.4, signed (§9); 404 until then
```

Target CRUD (POST/PATCH/DELETE) arrives with the admin UI in v0.2; until then the tree
is mutated via TOML import. `/metrics` exposes operational health only (write latency,
socket errors, pending pings, DNS failures, per-agent last_seen) — measurement data never
goes through Prometheus, by design.

One request per target series; the frontend fetches stacked plots in parallel. A batched
multi-series endpoint is a later optimization if HTTP overhead ever measures as real.

v0.1 ships without auth: default listen `127.0.0.1:8080`; binding non-loopback without
`--i-know-this-is-unauthenticated` refuses to start. OIDC lands in v0.3 (coreos/go-oidc,
session cookie, viewer/admin from a configurable claim).

### 7.2 Arrow schema

The server decodes sample blobs and serves real Arrow — the varint encoding is a storage
detail that never crosses the API boundary:

```
ts          Timestamp(second, UTC)
sent        UInt16
received    UInt16
flags       UInt8
samples     List<UInt32>        -- RTTs in µs, sorted ascending
icmp_error  UInt16, nullable    -- type<<8|code; null when nothing was refused (§3.4)
```

Content type `application/vnd.apache.arrow.stream`, record batches of ~8k rows streamed
as they are read. (A plot asks with `columns=` and may get a pooled read instead; see
below.) A month of 1-min data is ~43k rows / ~900k sample values ≈ 4–5 MB on
the wire, landing in typed arrays browser-side after one linear read of the buffers. Decode cost
server-side is a linear varint walk — negligible against I/O.

The browser reads exactly this and nothing else (`web/src/arrow.ts`): a schema of
integer, timestamp and list-of-integer columns, record batches, and the end-of-stream
marker, which it requires, so a response cut short is an error and not a shorter series.
Every length it takes from a header is compared with the bytes it describes before
anything is allocated from it; buffers have to lie one after the other, so no two columns
read the same bytes and what is allocated is a small multiple of what was received; a
column that holds fewer values than it claims rows is refused (it used to read as NaN,
and a NaN loss as 0.0%); a null in a column every interval has is refused, not read as
the zero in its slot; and every column the server writes has to be there, in the width
and signedness the server writes it, with times in seconds, so a column cannot read as
"nothing was refused" or as other values because a byte of the schema changed. The tests read streams the
server's own writer produced (`web/testdata`, regenerated and checked by a Go test), and
corrupt them byte by byte. What it cannot notice is a changed value: there is no
checksum.

**Pooled reads.** A plot sends its width as `columns=N`. A window that holds at most N
intervals comes back as above, untouched. One that holds more is pooled on the way out:
the window is cut into N equal columns, every interval goes to the column its start falls
in, and a column carries the sums of sent and received, the number of intervals in it,
its flags, and the pooled samples — all of them up to 256, otherwise 256 order statistics
at evenly spaced ranks. The extra series (irtt's, and the http phases) are pooled into the same columns the same way, in
a second pass over their own table. That is what the renderer did with the raw rows anyway (§8.2),
moved before the network: the quantiles are taken over the pooled samples, so the median
is never a median of medians, and every value sent is a sample that was measured.
256 is about a plot's height in pixels, the resolution the density is drawn at. Nothing
of this is stored, so the premise (§1) holds: what is on disk is every interval, and a
narrower window shows them again.

The decision is made in one pass: rows are kept until there are more than N and then
folded into columns, since a count over this table walks the same pages as the read.
Only one column's samples are in memory at a time. What bounds the cost is the rows
walked, so a pooled read stops at 10 million, series rows included: measured on two cores of an arm64 VM, at
1000 columns, 30 days of a 60 s series took 0.07 s, a year of it 1.0 s, and 30 days of a
1 s series (2.6 million intervals) 4.7 s — about 550,000 intervals a second
(`BenchmarkQueryColumns`).

### 7.3 Config as TOML, DB as source of truth

The DB is authoritative from v0.1. TOML exists for GitOps and bootstrapping:

```
smokeng config export > targets.toml
smokeng config import targets.toml [--prune]
```

Tree representation: path-keyed tables (TOML nests poorly, paths do not):

```toml
[targets."Production"]
interval_s = 30                      # group node: settings cascade down

[targets."Production/DNS/cloudflare-v4"]
host = "1.1.1.1"
address_family = "v4"
pings_per_interval = 40              # local override
```

Import is a declarative sync: upsert by path; targets present in DB but absent from the
file are **disabled**, not deleted (measurement history is never silently destroyed);
`--prune` deletes them explicitly. Unset keys in the file mean "inherit" (NULL), matching
§4. Export writes only local values, so export→import round-trips exactly.

The SmokePing `Targets` importer (`+`/`++`/`+++` hierarchy → this tree) is v0.2, alongside
the admin UI. Import detail: a SmokePing host entry with a literal IP maps to that
family; a hostname maps to a v4 target, `--also-ipv6` duplicates to v6.

### 7.4 Scoped authorisation (v0.3)

Until v0.3 there were two roles, `viewer` and `admin`, and both were global: a viewer read
everything, an admin wrote everything. That is right for one team and wrong the moment a
customer should see their own targets and nothing else.

**Grants.** A grant is (OIDC group, target node, role). It applies to that node and its
whole subtree, the same way every other setting on this tree inherits. Roles within a
grant are `viewer` (read) and `editor` (read plus write inside the subtree). The global
`admin` role, from the existing admin claim, is unchanged and unscoped.

Grants live in smokeng's own table, are edited in the UI, and round-trip through TOML like
the target tree. The identity provider supplies group membership and nothing else. The
alternative — paths carried in an ID-token claim — was rejected: it puts authorisation in
a second place, in a provider-specific format, where it cannot be read next to the tree it
applies to, which is exactly the question one does not want to be answering during an
incident.

Grants are keyed on group, never on an individual. A single person is a group of one in
the provider. One concept.

**Isolation is total.** A scoped user's subtree is presented as though it were the whole
installation: the granted node is their root, paths are rendered relative to it, and
nothing above or beside it exists in any response. This is the requirement — a
municipality must not learn that other municipalities are customers — and it is what makes
the read side, not the write side, the hard part.

Two consequences fall out of it:

- **Provenance stops at the boundary.** The API reports every setting as
  `{local, effective, source}`, and `source` names the ancestor a value came from. Above a
  user's root that ancestor is a path they may not know. Such a value is reported with
  `source: "outside"` — the effective value, honestly labelled, with no path. Suppressing
  the value instead would be worse: they would see a number they cannot explain.
- **Agents are global infrastructure, and are not scoped by grants.** A scoped user sees
  the names and liveness of the agents that measure targets inside their scope, because
  otherwise "from ams-01" on their own graph is unreadable. They see no public keys, no
  enrolment tokens, and cannot enrol, rename, disable or remove anything. Those are
  global-admin actions. An editor may assign a target only to agents in that same set,
  since an agent inside another customer's network is a vantage point into it; the API
  accepts what the picker offers.
- **An id is never an oracle.** For every scoped route that takes a target, rule or
  silence id, one that belongs to someone else is answered exactly as one that does not
  exist, and as a 404. This is enforced by a table test over those routes rather than by
  each handler remembering to, because the handlers that forgot (rules, silences,
  baselines) were the ones that leaked. Agent ids are global; what one reveals is a name,
  and names are shown only for agents in the caller's scope.
- **A golden reference belongs to the series it was captured from**, and is shown only to
  callers who can see that series, however many other series the rule reaches. The
  reference and its source are read together, since two reads let a recapture between
  them attach one reference's source to another's samples. Asking for a reference also
  requires that the rule applies to the target, by the inheritance rules are evaluated
  with: rules replace rather than accumulate, so the rules of the nearest node that
  defines any are the whole set, and a rule on an ancestor that a nearer node overrides is
  answered as a rule that does not exist.

**What stays global admin only:** agents and enrolment tokens, the root defaults, the `dscp` and
`retention_s` settings (their effect leaves the subtree),
`/metrics` (it counts and names things across the whole installation), and `config
import`/`export`, which are declarative over the entire tree and cannot express a partial
apply.

**Writes.** An editor may create, edit and delete within their subtree. Creation and moves
check *both* endpoints: the node's current parent and its proposed parent must each be
inside the scope, or a move becomes a way to smuggle a target across a boundary.

**Atomic writes and limits.** Every tree write runs in one transaction from the read of the
tree to the commit, with the scope computed inside it; validating first and writing after
let two moves that were each fine make a cycle together. Limits on a target's settings and
on the tree (depth, count, per-target and total probe load) are checked where a write is
planned, only for fields it changes and, for load, only when it makes it worse — never in
`tree.New`, which runs on every request and must keep reading what is already stored.
Deleting a node deletes its rules and their state. Reads are bounded by what they read,
not by how wide the window is.

**The browser's side of the boundary.** A state change is refused when the browser says it
came from another site (`Sec-Fetch-Site`, else `Origin`): `SameSite=Lax` leaves sibling
subdomains in. Agents and command-line clients send neither header and are not affected;
they hold no cookie to ride. A server with no authentication that listens on loopback answers only loopback
names and its external URL, since otherwise a page that points its own name at 127.0.0.1 can read
the API through the user's browser. These, the security headers and the connection
timeouts are applied to the whole mux, not per route, so a route added later has them.

**Enforcement is at the API boundary**, not in the store. Sessions exist there and nowhere
else, and threading a scope through every query would spread the check across every layer
that can read a row. The risk this accepts is the obvious one — a new endpoint that
forgets to filter is a leak, not a bug — so it is paid for with a test that enumerates the
routes the mux actually has and fails when one is neither explicitly scoped nor explicitly
declared global. Forgetting becomes a red build rather than a disclosure.

**Migration.** Adding the first grant must not silently lock out everyone who could
already read. What an authenticated user with no grant gets is therefore an explicit
setting, `--default-role`, which is `viewer` — today's behaviour — until an operator
chooses `none`. A security change that happens as a side effect of unrelated
configuration is a change nobody reviewed.

## 8. Frontend and rendering pipeline

### 8.1 Stack

React + TypeScript + Vite, Arrow IPC reader library per §11, custom canvas rendering
(no chart library — the density renderer *is* the product). React is chosen for
maintainability of the later admin UI (forms, tree editing, OIDC flows have mature
ecosystem support), not for the plot itself, which is framework-agnostic canvas code.
State stays at React context + hooks until something measurably hurts. `npm run build`
output is embedded via `embed`; Node is a build-time dependency only.

### 8.2 Rendering pipeline

Per plot: one density canvas (transferred once to a Web Worker as `OffscreenCanvas`),
plus a DOM/SVG overlay on the main thread for axes, crosshair and brush — so interaction
never waits on a render.

Worker render pass, per pixel column:

1. **Pool** all samples of every interval overlapping the column's time span. Sorted
   per-interval runs make the pooled median a cheap k-th selection merge.
2. **Deposit** each sample as an impulse into a `Float32Array` column at its y pixel
   position (linear interpolation across the two neighboring pixels), after the y
   transform — linear or log10. Binning in *pixel* space is what makes the log axis free.
3. **Blur** the column once with a 1-D Gaussian (σ ≈ 1–2 px). Convolution is linear, so
   impulses-then-blur is mathematically identical to per-sample kernels but
   O(samples + height·kernel) instead of O(samples·kernel) — the difference dominates
   when zoomed out and a column pools thousands of samples.
4. **Map density → alpha** and write RGBA into the plot-wide `ImageData`; single
   `putImageData` for the whole plot at the end.
5. **Median line** drawn on top as a crisp stroke, from the *pooled* per-column median —
   never a median-of-medians; we have every sample and that is the point of the tool.

**Gaps are rendered as gaps.** A column whose time span contains no finalized bucket
draws nothing and breaks the median line; density and median are never interpolated
across missing data (scheduler downtime, disabled periods). RRDtool gets this right with
its UNKNOWN handling and a reimplementation that connects lines across outages would be
quietly lying.

**No data with a reason is a gap too.** An interval in which the prober could not ask the
target anything, for a reason that lies with its own host, is stored as a row with
`sent = 0`, `received = 0`, the `not sent` flag and a reason: `no address` when the hostname
gave no address of the target's family, `unreachable` when the prober's own
routing table has no route to the target's address (checked once per interval, before any probe
is sent). It is drawn as a gap in the smoke, the
median line and the loss rail, and left out of every figure that divides by `sent`: it is
neither 0% nor 100% loss. A probe's own `ENETUNREACH` or `EHOSTUNREACH` is not read as
"no route": a router on the path can cause either, and that is loss on the path. A dead gateway,
where the route stays and the sends succeed, is loss too. Alert rules read no
value from it and availability counts it as unknown.

**Variable settings over time are a feature, not a corruption case.** SmokePing fixes
`step` and `pings` into the RRD at creation — changing either means deleting history.
Here every row is self-describing (`ts`, `sent`, blob), so the renderer must assume
neither a constant interval nor a constant sample count within a range; pooling per
column and count-aware alpha normalization (§8.2) already provide that. Changing a
target's interval or ping count preserves all history by construction.

Density→alpha mapping was the one aesthetic unknown; it is decided and there is no
runtime toggle between the two options (§13):

- (a) per-column max normalization — smoke equally visible everywhere, columns not
  comparable over time. Not built.
- (b) sample-count normalization with a fixed curve `alpha = 1 − exp(−k·density)`,
  `k = 14` — comparable over time. **Shipped**, the only mode the renderer implements
  (`web/src/render.worker.ts`).

Budget check: 1600×400 px, month view ≈ 900k samples → deposit ~1M ops + blur ~6M ops,
well under a frame in a worker. Measure before reaching for WASM; the expectation is
that WASM is never needed.

### 8.3 Loss rail

Separate rail (~12 px) directly under each plot: per-column mean loss → viridis (per theme, the part of the scale that is 3:1 against the card), with 0%
rendered as background (so the rail is visually silent when nothing is wrong). Loss never
touches the median line's color channel. Hover shows exact sent/received via crosshair.

### 8.4 Interaction (all v0.1)

- **Shared crosshair** across stacked plots: one time cursor in a tiny pub/sub store;
  each plot draws its own overlay line + value readout. O(1) per mousemove (binary
  search into the column index), zero density re-renders.
- **Brush-zoom** on the overlay; on commit: refetch `[from, to)` and re-render. There is
  no in-worker cache of previously fetched ranges — every zoom and pan issues a fresh
  `fetch(..., { cache: 'no-store' })`, including zooming back out to a range already
  seen. No LOD tiers and nothing precomputed: every zoom level is read from the stored
  intervals. When the window holds more intervals than the plot has pixel columns, the
  server does the per-column pooling the renderer would otherwise do (§7.2, pooled
  reads), so a month costs what the plot is wide, not what the month holds.
- **Log y-axis** toggle per plot group (falls out of step 2 above).
- Free time ranges; no fixed day/week/month presets as the *mechanism* (quick-select
  buttons may exist as UI sugar over the free range).

## 9. Agent protocol (designed now, implemented v0.4)

Push model, Ed25519 per-agent keypair, exactly as the kickoff brief, with two hardening
changes:

**Signing input** (domain-separated, canonical):

```
smokeng-ingest-v1\n
<METHOD>\n
<PATH>\n
<agent_id>\n
<timestamp>\n
<nonce>\n
<hex(sha256(body))>
```

METHOD and PATH are added so a captured signature can never be replayed against a
different future endpoint. Headers: `X-Agent-Id`, `X-Timestamp` (unix seconds),
`X-Nonce` (16 random bytes, base64), `X-Signature` (base64).

**Validation order** (reject with one generic error, log the real reason + agent id):
agent exists and enabled → `|now − ts| ≤ 300 s` → signature over the canonical string
rebuilt from received headers + actual body hash → nonce unseen (in-memory, TTL 600 s)
→ rate limit. The two stateful checks run only after the signature, and the nonce is
checked before the rate budget is spent and stored only if the request is admitted: a
replay must not drain the bucket, and a rate-limited request must not fill the cache.
Then the body: the IPC framing is screened against the payload (every declared length
must fit in the bytes that are there; nothing compressed; a schema then record batches;
at most 10,000 rows), then decoded, and then every measurement in the batch must belong
to a target assigned to this agent and not be timestamped later than the skew allows.
A row that fails those last two, or that claims more replies than probes, is dropped and
the rest accepted — a 400 makes the agent discard its whole batch, so one bad row must not
cost the rest. The batch carries `loss_mask` (§3.4) as an optional nullable `Binary` column
beside `send_error`. So does `family` (`Uint8`, 4 or 6, null when the agent's store holds the
row as unknown): the master files a row under the family it states, and under the target's default
family (v4 for a target measured over both) when it states none or a value that is not a family; the
row is kept either way, as it is when a mask does not fit. A row of a family the target is not
measured over is stored but not handed to alerting, since a state kept for it
would have no later interval to clear it. `probe_error` (`Uint16`, store.ProbeError) is the
last field, optional and nullable too; a master ignores one of the wrong type or with a short
validity bitmap and keeps the rows, and reads a value with no kind in its top four bits as none, where a `send_error` or `family` of the wrong type refuses the
batch. The master checks each mask against its row's `sent` and `received`,
and against the part of the prober's rule a row can show (its flags, and that the loss is
partial), and drops a mask that fails either, keeping the row and logging one line per
batch. It cannot check the rest: the probe type and the configured number of probes are
not in the row.

**Replay is harmless because ingest keeps what is stored.** The nonce cache is in-memory
and empties on master restart; the timestamp window alone would then admit a captured
request for up to 300 s. A replay is byte-identical, and ingest inserts on
`(target_id, agent_id, family, ts)` and keeps what is already there (§6), so storing it again
changes nothing. The nonce cache stays (cheap, blocks log spam), but correctness does not
depend on it. The same rule means a *different* signed submission for an interval already
reported changes nothing either; an earlier design replaced on conflict, which let an
agent rewrite history it had reported.

Body: the same Arrow IPC schema as §7.2 plus a `target_id` column — one serializer,
one decoder, no second wire format. TLS required; `--insecure-allow-http` for local dev
only. Rate limit per agent id, cap body size, manual enrolment
(`smokeng agent add --name ams --pubkey <base64>`). Deliberately no mTLS. Agents buffer
locally (same SQLite store, same schema) while the master is unreachable and drain on
reconnect — offline tolerance falls out of reusing the store.

**Target assignment (decided, see §13 #9).** The kickoff brief bans "config
distribution where probes fetch their configuration from the master", but target
assignments live in the master's database (`agents` setting, §3.1) and the stated goal
is hundreds of agents managed from an admin dashboard. Without any distribution, every
assignment change means hand-editing config on every agent — that does not survive
contact with 100 agents. Note that SmokePing's version of this feature is genuinely
horrifying — slaves have no local config at all and *eval Perl code sent by the master*
(remote code execution as a design pattern) — and is presumably what the ban is aimed at.
The proposed narrow version shares none of that: agents poll
`GET /api/v1/agent/targets` (authenticated with the same Ed25519 request signing; an optional
`X-Agent-Features` header lists what the agent can measure: `both`, and `probe-<type>` for
each probe type added after the six every agent knows, of which `ntp` is the first, `doh` the second, `stamp` the third and `quic` the fourth) and
receive pure data — their assigned targets with resolved effective settings, nothing
else, never code, pull-only, master remains the single source of truth. Decision
(2026-08-29): exactly this is allowed; the ban stands for everything beyond it.

**Parity (decided 2026-11-05).** An agent can do everything the master's own prober can,
and measures a target exactly as that prober would. A remote vantage point that measures
less, or differently under the same name, is a second-class one, and a reader cannot tell
from the graph which kind they are looking at. So every setting that shapes a measurement
travels in the assignment, resolved, and the agent sets each one explicitly rather than
leaving any to its own defaults. That last part is not a formality: `trace_interval_s` was
missing from the assignments, and every agent traced at its own root's default of 300 s
whatever the tree said. A test pins the rule (`internal/agent/parity_test.go`): targets
with every measuring setting away from its default go through the real assignment route
and the agent's mirror, and the agent's resolved `probe.TargetSpec` must equal the
master's field for field, with every field of the spec non-zero on some target, so a
setting added later cannot pass by being empty on both sides. Settings that do not shape
a measurement (`retention_s`, `graph_series`) are master-side and stay there. What the
prober produces travels back the same way: measurements in the Arrow batch, path changes
on their own route (§9a).

**A value an agent cannot read must never stop it.** One node that fails validation fails
`tree.New` for the whole tree, so one target of a probe type an agent predates once left it
measuring nothing. Two rules close that. The master sends a target of a later probe type
(`tree.LaterProbeTypes`) only to an agent that announced its feature word, `probe-<type>`, and
records what each agent announced (`agents.features`) so the Agents page and the target's page
can say that an agent cannot measure a type; an agent that has never said is unknown, not unable.
And an agent validates a target's own settings before it stores it, skips and logs one it cannot
(once per problem), and disables a copy mirrored earlier. That is the per-node check; the ones
`tree.New` makes over the whole tree (timing after inheritance, sibling names) still run after
storing and can still fail it, and the master makes those before it accepts a target. The header is unsigned, like `X-Agent-Version`:
a wrong value only changes what that same agent is sent and shown.

## 9a. Path correlation (v0.5)

Designed 2026-08-29; the roadmap named it, nothing specified it.

**The question this answers.** When the smoke changes shape — latency steps up, the
distribution goes bimodal, loss appears — did the path change? That is the one question
worth asking of a traceroute in a latency tool, and it is one SmokePing cannot ask at
all. Everything else a traceroute could offer is a different product.

**Scope, stated as refusals.** No standalone traceroute view, no per-hop latency graphs,
no path-quality scoring, no MTR. A route is recorded, its changes are marked on the
timeline, and the smoke is left to speak for itself.

**From every vantage point (v0.26.0).** A remote agent discovers paths as the master's
prober does (the parity rule, §9) and sends the changes on a route of their own,
`POST /api/v1/agent/paths`, as signed JSON; the master stores them under the agent's id,
so each series carries its own marks, filed under the optional `"family"` (`"v4"` or `"v6"`) of
each change, or the target's current family without one or with a value that is neither. A separate message rather than a column in the
measurement batch: changes are rare and small, and a second message type would widen
what the batch's frame screen accepts. The rules are the batch's — assigned targets only,
nothing from the future, a bad row dropped, first write wins. The agent keeps the last
path it sent per target, because its change detection compares each traceroute with it.

**How.** TTL-limited echo requests on a dedicated short-lived socket, with the hop
address read from the ICMP time-exceeded reply. This is the machinery already built for
§3.4's ICMP errors: `IP_RECVERR` puts the error on the socket error queue together with
the offending datagram, whose sequence number identifies which probe it answers. A
separate socket keeps `IP_TTL` off the measurement socket, where it would corrupt every
other target sharing it.

Where the error queue is unavailable the tracer reports no path rather than a wrong one,
and the absence is visible — the same rule the timestamping fallback follows.

**Storage: changes only.** Paths are stable for days and then are not. Recording every
run would store the same list thousands of times over, so a row is written only when the
path differs from the last one, exactly as `resolutions` already does for DNS:

```sql
paths(target_id, agent_id, family, ts, hops TEXT)   -- schema v6; family since v28
```

`hops` is the comma-separated hop list, `*` for a hop that did not answer. Text, because
it is diffed far more often than parsed, and being readable in a `sqlite3` session is
worth more here than bytes.

**Frequency.** A separate inheritable `trace_interval_s` (0 disables), defaulting to
something in the minutes: a traceroute costs a round trip per hop, and a path that
changes between two runs is caught by the next one either way. It is emphatically not
per measurement interval.

**Rendering.** Path changes are vertical marks on the time axis and the path is named in
the crosshair readout. That places "the path changed at 14:02" next to "the smoke
widened at 14:03" without needing a second view, which is the whole point.

## 9b. Enrolment tokens (v0.6)

Enrolling an agent meant copying an Ed25519 public key from the agent host to the master
by hand and running a CLI command there. That is fine for two agents and hostile for
twenty, and it cannot be done from the UI at all.

A token flow replaces it, without weakening what the keypair guarantees:

1. An admin mints a token **for a chosen name**: `POST /api/v1/agent-tokens {name}`. The
   master returns the plaintext once and stores only `sha256(token)`. The token is
   `smk_` + 32 random bytes, base64url — recognisable in a log or a secret scanner.
2. On the agent: `smokeng agent run --master https://… --token smk_…`. It generates its
   keypair if absent and calls `POST /api/v1/agent/enrol {token, pubkey}`.
3. The master verifies the hash, creates the agent under the name the token carries, marks
   the token spent in the same transaction, and returns the agent id. The agent persists
   the id and proceeds exactly as before.

Decisions worth stating, because they are not the only defensible ones:

- **The token carries the name, the agent does not choose it.** An agent that named itself
  could claim a name a target is already assigned to. Naming is an administrative act.
- **Single use, and short-lived** (default one hour, set at mint time). A reusable
  enrolment token is precisely the credential that ends up in a wiki. Provisioning twenty
  agents means minting twenty tokens through the API, which a loop does fine.
- **Spending is atomic with agent creation.** A token that half-enrolled an agent would be
  worse than no token.
- **A name collision rejects and does not spend the token**, so the admin can retry with a
  different name rather than mint again.
- The endpoint is unauthenticated by design — the token *is* the authentication — so it is
  the one place a plain-HTTP master leaks a usable credential. The agent already refuses a
  non-HTTPS master without `--insecure-allow-http`; that refusal now matters more than it
  did, and the flag's help says so.

Nothing about the steady-state protocol changes: after enrolment an agent is the same
signed-request client §9 describes, and the paste-the-public-key path (`smokeng agent add`)
stays for anyone who would rather not have a token in flight at all.

## 10. Package layout

```
cmd/smokeng/            main; subcommands: serve, config, agent, version
internal/
  tree/                 target tree, inheritance resolution, provenance
  probe/                scheduler, ICMP engine, seq/pending tracking
  probe/timestamp/      SO_TIMESTAMPING (linux) + userspace fallback, one interface
  probe/dnscache/       TTL-respecting resolver (miekg/dns)
  probe/trace/          TTL-limited path discovery, ICMP time-exceeded on the error queue
  store/                Store interface + SQLite implementation, migrations
  store/enc/            samples blob codec (encode/decode, versioned)
  api/                  HTTP handlers, Arrow serialization
  auth/                 OIDC login flow, session cookies
  alert/                rule evaluation, hysteresis, webhook notification
  agent/                remote agent mode: pull assignments, probe, push measurements
  metrics/              /metrics Prometheus exposition (smokeng's own health, never data)
  config/               TOML import/export; smokeping importer
  ingest/               signed ingest: canonical string, verification
web/                    Vite + React app; dist/ embedded via embed
```

`store/enc` and `probe/timestamp` are deliberately tiny leaf packages: they are the two
places with subtle correctness requirements, and they get focused unit tests (golden
blobs; a fake clock/socket).

## 11. Toolchain & dependencies

Verified against upstream on 2026-08-28 (not from memory):

**Go side** — Go 1.27 (2026-08). Dependencies, all confirmed actively maintained:

| Dependency | Version | Note |
|---|---|---|
| `golang.org/x/net` | v0.58.0 | `icmp` package present and maintained; ≥ v0.55 for security fixes |
| `golang.org/x/sys` | v0.50.x | `SO_TIMESTAMPING` / `MSG_ERRQUEUE` constants and cmsg parsing |
| `codeberg.org/miekg/dns` | v2 | **moved off GitHub** — the github.com v1 module is unsupported; import the Codeberg v2 path |
| `modernc.org/sqlite` | v1.44.x | embeds SQLite 3.51.x; pure Go, no CGO |
| `github.com/apache/arrow-go/v18` | v18.5.0 | correct current module path (moved out of the apache/arrow monorepo) |
| `github.com/pelletier/go-toml/v2` | v2.2.x | BurntSushi/toml is stale (no release since 2018) — do not use |
| `github.com/coreos/go-oidc/v3` | v3.18 | v0.3 timeframe; re-verify then (zitadel/oidc is the alternative if requirements grow) |

Escape hatch `github.com/mattn/go-sqlite3` (v1.14.x) is alive but slow-cadence and needs
CGO — only if the modernc benchmark gate (§6) trips. Litestream (v0.5.x, Fly.io) is
actively maintained, so the backup story in §6 holds.

**Frontend** — React 19.2 · Vite 8 (Rolldown) · TypeScript 7 · a reader of its own for
the Arrow IPC stream (`web/src/arrow.ts`, §7.2; flechette was used until a corrupt byte in
a response was found to fill the heap and kill the tab). Tailwind 4 enters with the admin
UI in v0.2, not before.

**Browser support constraint**: `OffscreenCanvas` + 2D in workers is fine everywhere
(Safari ≥ 16.4, Firefox ≥ 105), but Firefox still does not support *module* workers.
Non-issue in practice — Vite bundles worker code into a single classic-compatible file
(`worker.format: 'iife'`) — but it is a hard constraint: no `type: "module"` workers at
runtime, enforced by config, documented here so nobody "modernizes" it into a Firefox
breakage.

## 12. Roadmap — where this stands

The original two-weekend v0.1 grew by explicit choice (config in DB from day one, both
probe modes, full TX+RX timestamping, full interaction set), and the project has kept
growing since. Releases through **v0.4.0** have shipped (`git tag --list`); the sections
below describe what each cut delivered, and what has landed on top of it.

- **v0.1 — core**: prober (burst + spread, full kernel timestamping with observable
  fallback), SQLite store, targets in DB + TOML import/export, Arrow API, frontend with
  density smoke, median, loss rail, stacked plots, shared crosshair, brush-zoom, log axis.
- **v0.2 — admin**: target tree editor with provenance/override UI, target CRUD API,
  SmokePing `Targets` importer, referential agent assignment (§4.4), and manual agent
  enrolment (`smokeng agent add`).
- **v0.3 — access & alerting**: OIDC (viewer/admin), scoped authorisation — grants,
  viewer/editor roles on a subtree, total isolation (§7.4) — and webhook alerting
  (Alertmanager-compatible payload, edge-triggered with hysteresis per §4.3). Full
  distributions make rules on percentiles/spread possible, which SmokePing cannot do.
- **v0.4 — distributed, and the current UI**: `smokeng agent`, signed ingest, per-agent
  series; one-time enrolment tokens (§9b) alongside manual enrolment; a persisted alert
  transition log (`GET /api/v1/alert-events`) on top of the live firing state; and a
  reworked frontend — overview and per-target detail screens, a command palette, TOML
  import/export from the UI — replacing the original v0.1 layout.
- **Path correlation** (§9a): TTL-limited traceroute, recorded on change and marked on
  the time axis, has also shipped.

What is not built: additional latency probe types beyond ICMP (§3.2 designs the seam;
TCP-connect is not implemented), and NIC hardware timestamping (§5.2). Unchanged from
the original brief: no non-latency checks or status probes, no notification matrix, no
user management, no RRD import, no config distribution beyond the narrow agent-target
pull (§9), no multi-tenancy.

## 13. Open trade-offs

| # | Decision | Options | Recommendation |
|---|----------|---------|----------------|
| 1 | "probe" naming | brief's probe-as-node vs probe-mode + **agent** | agent (§2) — rename is free now, breaking later |
| 2 | Density→alpha default | per-column max vs count-normalized `1−exp(−k·d)` | **decided**: count-normalized, `k = 14`, the only mode built — no runtime toggle |
| 3 | SQLite driver | modernc.org/sqlite (pure Go) vs mattn (CGO) | modernc; benchmark escape hatch (§6) |
| 4 | Arrow JS reader | apache-arrow (large) vs flechette (small, read-only) vs a reader of our own | **resolved, revised**: flechette 2.5 at first; replaced by a reader of the one stream the server writes (§7.2), because a general library trusts lengths in the stream that a response can lie about |
| 5 | Sample unit | 1 µs vs 1 ns | µs — below timestamping noise; version byte keeps ns possible |
| 6 | Probe modes modeling | inheritable `probe_mode` vs `probe_defs` table | inheritable column; `probe_type` and its per-type settings landed 2026-08-30 as the predicted additive migration, with no change to `measurements` (§3.2b) |
| 7 | Multi-series endpoint | per-target requests vs batched | per-target now; batch only if measured overhead |
| 8 | Alert rule inheritance | child replaces vs child adds | **decided 2026-08-29**: replace, consistently with every other setting and with SmokePing (§4.3) |
| 9 | Agent target assignment | hand-configured per agent vs narrow pull of assigned targets from master | **agreed 2026-08-29**: pull (data-only, signed, pull-only — see §9) |
| 10 | Alternative hierarchies | SmokePing `parents`/multi-hierarchy vs single-parent tree | single-parent only — inheritance and provenance hang on the tree; alternative *views* (tags/saved selections) can come later as presentation, never as a second parent axis |

## Appendix A. Operations benchmarks and provenance

Moved here from `docs/operations.md`, which keeps only the decision rules.

### Hardening score provenance

The directives in the example unit are those of the Ansible role's units. They were tried on a
Fedora CoreOS host (systemd 259, kernel 7.1) with `ping_group_range` narrowed to the service
group, as the role does: the master measuring `icmp`, `tcp`, `http` and `dns` targets with path
discovery running, and the prober measuring an `icmp` target through the master. Every interval
arrived, none was lost, nothing was refused, and a target with `dscp = 46` measured as before.
`systemd-analyze security` rated the role's units 2.9; the directives they carried before scored
5.8, and none scored 9.2. The score differs between systemd versions, and the example unit in
the docs was not scored separately. `ProcSubset=pid` was tried and rejected: it hides
`/proc/net`, and smokeng logs `drop counter unavailable`.

### Separate prober: accuracy by probe type

Two-core Debian VM, loopback targets so the network contributes almost nothing, the machine
under heavy load from the instance's own API in the loaded column, and the load still running
when collection stopped:

| spread within an interval | idle | prober in the master process, under load |
| --- | --- | --- |
| `icmp` (kernel-stamped) | 8 µs | 8 µs |
| `dns` (kernel-stamped) | 46 µs | 41 µs |
| `tcp` (userspace-timed) | 139 µs | 1764 µs |

The kernel-stamped types do not move, because their timestamps are taken as the packet crosses
the wire. `tcp` widens thirteenfold and its p99 goes from 277 µs to 4484 µs; none of that is
the network, it is GC and scheduler contention inside the prober. The figures are one machine
and a deliberately hard load: they show the direction of the effect, not its size elsewhere.
An earlier version of this experiment left one arm on an idle machine and measured the
opposite sign, because CPU frequency scaling swamped everything. If you repeat it, keep the
machine equally busy in both arms and keep the load running until collection ends.
