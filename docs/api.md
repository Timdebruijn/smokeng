# API

For people who script against smokeng: what authenticates a request, which routes exist, what
they return, and what the alert webhook sends.

This is the API the web UI uses. Nothing promises it stays stable beyond what the UI needs, so
pin the smokeng version you script against. The one exception is [Status](#status-stable), which
is a contract.

## Authentication

A user route accepts two credentials: the session cookie that OIDC login sets, and, on
integration routes only, an [API token](#api-tokens). No other route reads the `Authorization`
header.

| Setup | What a script can do |
| --- | --- |
| OIDC on | Nothing without a session cookie, except on integration routes with an API token. Use the CLI on the master host (`smokeng config import` / `export`, see [cli.md](cli.md)), or put an authenticating proxy in front. |
| OIDC off | Everything, as admin, with no credentials. smokeng allows this only on loopback, and answers only to loopback host names (and the `--external-url` host) while it has no authentication. |

Against an instance without OIDC, put `localhost` or `127.0.0.1` in the URL. Any other `Host`
header gets a `403`.

### API tokens

An API token is the credential for a monitoring tool that polls smokeng and cannot hold a
session. Send it as `Authorization: Bearer smka_...`.

- **Where it works.** Only on routes of the `integration` class: `GET /api/v1/status` and
  `POST /api/v1/status/ack`. Every other route ignores the header, so a token cannot read the
  target tree, change anything else or reach the admin routes. The one change a token can make is
  an acknowledgement: the server refuses to register a change as a read integration route, and
  the ack route needs its own capability.
- **Scope.** A token is minted for one target and everything beneath it, or for the whole tree. It
  is a viewer there and never more, and it sees the tree the way a viewer of that subtree does.
  Delete the target and the token stops working.
- **Capabilities.** A token carries a list of capabilities, and a route asks for one. `status`
  lets it call `GET /api/v1/status`; `ack` lets it call `POST /api/v1/status/ack`. A tool that
  reads and passes on acknowledgements needs both; give `ack` only to one that does.
- **Refusals.** Unknown, expired, revoked and wrong-capability tokens all get the same
  `401 {"error": "rejected"}`; the reason is in the server log, with the caller's address.
  Only a bearer value starting with `smka_` is taken for a token. Any other `Authorization`
  header (a proxy's own bearer, for instance) is ignored and the session decides. A request
  with a `smka_` token is judged on the token alone, even when it also carries a session.
- **Last used.** `last_used_at` is written at most once a minute per token, so a poller does not
  cost a write per request.

Tokens are managed by a global admin, which with OIDC on means an admin's session cookie. The
plaintext is returned once, by the mint call; after that only the last four characters are
shown, and the database holds a hash.

```sh
# mint (expires_at is optional, unix seconds; target_id omitted = whole tree)
curl -X POST http://localhost:8080/api/v1/api-tokens \
  -d '{"name":"monitoring","target_id":7,"caps":["status"],"expires_at":1893456000}'
# list, then revoke
curl http://localhost:8080/api/v1/api-tokens
curl -X DELETE http://localhost:8080/api/v1/api-tokens/3
```

### The origin check on changes

Every `POST`, `PUT`, `PATCH` and `DELETE` passes an origin check. `GET`, `HEAD` and `OPTIONS` do
not. A change is refused with `403` when:

- `Sec-Fetch-Site` is present and is not `same-origin` or `none`, or
- `Origin` is present and does not match the request's `Host` (or `--external-url`).

A request with **neither header** passes. `curl` and other non-browser clients send neither, so
a script has to add nothing. If a reverse proxy rewrites `Host` and a browser gets this `403`,
set `--external-url` to the address people use.

Agents do not use sessions. They sign their requests with their own Ed25519 key; see
[agents.md](agents.md).

## Routes

The class says who may call a route:

- **public**: no session.
- **read**: a signed-in viewer. The result is limited to the caller's scope; see
  [access-control.md](access-control.md). With OIDC off, everyone is admin.
- **write**: needs editor on the node the change touches, or global admin.
- **admin**: global admin only. A grant never reaches these.
- **integration**: as **read** (or **write** for the ack), and also reachable with an
  [API token](#api-tokens) that carries the route's capability.
- **signed**: the agent protocol, authenticated by the agent's key.

| Method and path | Class | Purpose |
| --- | --- | --- |
| `GET /healthz` | public | Liveness. Always returns `ok`; it checks no database or prober. |
| `GET /api/v1/me` | public | Who the caller is, role, version. |
| `GET /metrics` | admin | Prometheus metrics. Public if `--metrics-public` is set. |
| `GET /api/v1/targets` | read | The target tree. |
| `POST /api/v1/targets` | write | Create a target. |
| `PATCH /api/v1/targets/{id}` | write | Change or move a target. |
| `DELETE /api/v1/targets/{id}` | write | Delete a target. |
| `GET /api/v1/measurements` | read | One series, as an Arrow IPC stream. |
| `GET /api/v1/availability` | read | Uptime and downtime episodes over a window. |
| `GET /api/v1/paths` | read | Route changes for one series. |
| `GET /api/v1/agents` | read | Agents, when they were last seen, and whether they report as often as they should (`report_every_s`, `state`: `reporting`, `late`, `silent` or `never`; see [Agents](agents.md#late-and-silent-agents)), and `cannot_measure`: the sorted probe types of the targets assigned to the agent that it did not announce it can measure, so the master does not send them (absent when there are none; see [Versions](agents.md#versions)). |
| `GET /api/v1/alert-rules` | read | Alert rules. |
| `POST /api/v1/alert-rules` | write | Create a rule. |
| `PATCH /api/v1/alert-rules/{id}` | write | Change a rule. Its `target_id`, `metric` and `baseline` are fixed: a request that changes one is refused with a 400, see [Alerting](alerting.md). |
| `DELETE /api/v1/alert-rules/{id}` | write | Delete a rule. |
| `GET /api/v1/alerts` | read | What is firing now. |
| `POST /api/v1/alerts/ack` | write | Acknowledge a firing alert, or clear the acknowledgement. |
| `GET /api/v1/status` | integration | One entry per measured series with a state, for a monitoring tool. A [stable contract](#status-stable). |
| `POST /api/v1/status/ack` | integration | Acknowledge every firing alert on one series, by its status key. See [Acknowledging a series](#acknowledging-a-series). |
| `GET /api/v1/alert-events` | read | Transition history (`?limit=N`, `?target_id=N`). |
| `GET /api/v1/alert-baselines` | read | Captured golden references. |
| `POST /api/v1/alert-rules/{id}/baseline` | write | Capture a golden reference. |
| `DELETE /api/v1/alert-rules/{id}/baseline` | write | Remove it. |
| `GET /api/v1/shape-reference` | read | Reference and current distribution for a shape rule. |
| `GET /api/v1/silences` | read | Silences and maintenance windows. |
| `POST /api/v1/silences` | write | Create one. |
| `DELETE /api/v1/silences/{id}` | write | Lift one early. |
| `PATCH /api/v1/agents/{id}` | admin | Rename an agent, or enable or disable it. |
| `DELETE /api/v1/agents/{id}` | admin | Remove an agent. |
| `GET /api/v1/agent-tokens` | admin | List enrolment tokens. |
| `POST /api/v1/agent-tokens` | admin | Mint an enrolment token. |
| `DELETE /api/v1/agent-tokens/{id}` | admin | Revoke one. |
| `GET /api/v1/api-tokens` | admin | List API tokens: id, name, `target_id` and `target_path`, `caps`, `last4`, `created_at`, `created_by`, `expires_at`, `last_used_at`, `expired`. Never the token or its hash. |
| `POST /api/v1/api-tokens` | admin | Body `{"name","caps":["status"],"target_id"?,"expires_at"?}`. `201` with the token in `token`; it is not shown again. |
| `DELETE /api/v1/api-tokens/{id}` | admin | Revoke one. `204`. |
| `GET /api/v1/irtt-keys/{endpoint}` | admin | Where an irtt endpoint's HMAC key comes from: `{"endpoint","source":"db"\|"keyfile"\|"none","key"}`. `key` is present only for `db`; a keyfile value is never returned. |
| `PUT /api/v1/irtt-keys/{endpoint}` | admin | Body `{"key":"…"}` or `{"generate":true}` (32 random bytes, 43 characters of base64url). Answers like GET, with the key. `409` if the keyfile on the host holds that endpoint. |
| `DELETE /api/v1/irtt-keys/{endpoint}` | admin | Remove the stored key. `204`. |
| `GET /api/v1/config` | admin | Export the tree as TOML. |
| `PUT /api/v1/config` | admin | Import TOML (`?allow_unknown_agents=1`). Never prunes; use the CLI for that. |
| `GET /api/v1/grants` | admin | List grants. |
| `POST /api/v1/grants` | admin | Create or update a grant. |
| `DELETE /api/v1/grants/{id}` | admin | Remove a grant. |
| `POST /api/v1/agent/enrol` | signed | Agent enrolment. |
| `POST /api/v1/ingest` | signed | Agent uploads measurements. |
| `GET /api/v1/agent/targets` | signed | Agent fetches its assignments. The `X-Agent-Features` header lists what it can measure (`both`, and `probe-<type>` for a probe type added later); a target needing a word it did not list is left out. |
| `POST /api/v1/agent/paths` | signed | Agent submits path changes (JSON); see [Agents](agents.md#how-the-protocol-works). |

`{endpoint}` is the target's configured `host:port`, URL-escaped (IPv6 as `%5B%3A%3A1%5D%3A2112`).
The key is up to 1024 bytes; a key starting `0x` is hex, as in `irtt server --hmac`. Keys stay
out of targets and the TOML export. See [Probes](probes.md#authenticating-to-an-irtt-server).

The last three rows above are the agent protocol, described in [agents.md](agents.md). With OIDC on,
`/auth/login`, `/auth/callback` and `/auth/logout` exist as well.

Errors are `{"error": "..."}` with the HTTP status. With OIDC on, an unauthenticated call gets
`401` and a `login` field. A target outside the caller's scope reads as `404`.

## Query parameters

`measurements` and `paths` take `target_id` (required), `agent_id` (default `0`, the master's own
prober), `from` and `to`. `availability` takes the same, plus `down_threshold`.

| Parameter | Default | Meaning |
| --- | --- | --- |
| `target_id` | required | Target id, from `/api/v1/targets`. |
| `agent_id` | `0`; for availability, every agent the target is assigned to | Vantage point. |
| `family` | the target's family; v4 for a target measured over both | `v4`, `v6` or `unknown`: which of the target's series to read; anything else is `400`. `unknown` is history whose address family could not be established when the upgrade to schema 28 filed it, for example from before the target's `address_family` was changed (see [Upgrade and rollback](operations.md#upgrade-and-rollback)). Measurements, availability and paths only; the Arrow stream does not say which family it holds. |
| `from`, `to` | `to` = now, `from` = `to` minus 3600 | Unix seconds. |
| `down_threshold` | `100` | Availability only: the loss percent at which an interval counts as down. |
| `columns` | none | Measurements only: the width of the plot the read is for, 1 to 8192. See [pooled measurements](#pooled-measurements). |

Without `columns`, a `measurements` request is refused with `400` when the window could hold more
than 200,000 intervals. The check counts one interval per second whatever the target's interval, so
a window over about 55 hours is refused even for a 60 s series. Ask for shorter windows and join
them, or pass `columns`.

## Shapes

### Measurements

An Arrow IPC stream (`application/vnd.apache.arrow.stream`), not JSON.

| Column | Type | Meaning |
| --- | --- | --- |
| `ts` | timestamp (s, UTC) | Interval start. |
| `sent`, `received` | uint16 | Packets sent and answered. |
| `flags` | uint8 | Quality bits: 0 userspace TX, 1 userspace RX, 2 raw socket, 3 socket overflow, 4 ICMP error, 5 clock step, 6 send failed, 7 truncated. |
| `samples` | list of uint32 | Round-trip times in microseconds, sorted ascending. |
| `icmp_error` | uint16, nullable | ICMP type and code (`type<<8 \| code`) behind the failures. |
| `send_error` | uint8, nullable | Why the local side could not send. |
| `probe_error` | uint16, nullable | Why the interval's failed `tcp`, `http(s)`, `dns`, `doh`, `ntp`, `quic` or `stamp` probes got no successful answer, the commonest: kind in the top four bits, detail in the low twelve. Kind 1 is the connection (1 refused, 2 reset, 3 timed out, 4 TLS or certificate rejected, 5 other, 6 closed without a response, 7 no route, 8 an answer that is not what the probe asked for), kind 2 an HTTP status, kind 3 a DNS response code (`dns` and `doh`), kind 4 an NTP reply that carries no time (1 `RATE`, 2 `DENY`, 3 `RSTR`, 4 another kiss code, 5 unsynchronised). Absent from a master before schema 32; a reader should treat absent as null. |
| `loss_positions` | list of uint16, nullable | Set when the master found the series to lose its probes at fixed places in the send order. The send positions, counted from 1, that lost clearly more than their share; an empty list when the loss leans to one end without a single position standing out. Null when the interval is not flagged. |
| `loss_window` | uint8, nullable | With `loss_positions`: how many intervals the finding rests on, at most 60. |
| `ipdv_send`, `ipdv_receive`, `server_processing`, `phase_connect`, `phase_tls`, `phase_wait`, `clock_offset` | list of int32, nullable | The extra series: irtt's three, the http and https phases, and the ntp clock offset (signed), in microseconds. `server_processing` is also the hold time of ntp and stamp, which take it out of the round trip. Null means not measured, not zero. |

```bash
curl -m30 -sf "http://localhost:8080/api/v1/measurements?target_id=7&from=1793000000&to=1793003600" \
  -o series.arrow
```

Read it with any Arrow library, for example `pyarrow.ipc.open_stream(open("series.arrow", "rb"))`.

### Pooled measurements

With `columns=N`, a window that holds at most N intervals comes back exactly as above. A window
that holds more, or whose samples are more than one raw read returns, comes back pooled: the window is cut into N equal columns, every interval goes to
the column its `ts` falls in, and each column that holds any interval is one row. A column with
none is absent, not an empty row. Tell the two shapes apart by the fields: only the pooled one has
`rounds`.

| Column | Type | Meaning |
| --- | --- | --- |
| `ts`, `ts_end` | timestamp (s, UTC) | The column, `[ts, ts_end)`. |
| `rounds` | uint32 | Intervals with data stored in the column; an interval that sent nothing (`sent` 0, flagged not sent) is not counted. Against the target's interval, this is coverage. A column of only such intervals has `rounds`, `sent` and `received` of 0, and its `flags` and `flagged` still say they were stored. |
| `sent`, `received` | uint64 | Packets sent and answered, summed over the column. Loss is `1 - received/sent`. |
| `flags` | uint8 | Every quality bit any interval in the column carried. |
| `flagged` | uint32 | How many intervals carried one. |
| `positional` | uint32 | How many intervals were flagged as losing probes at fixed send positions (`loss_positions` in a raw read). Not a quality bit, so not counted in `flagged`. |
| `quantiles` | list of uint32 | The pooled round-trip times in microseconds, sorted ascending: all of them when there are at most 256, otherwise 256 order statistics at evenly spaced ranks, each standing for an equal share of the replies. Every value is a measured sample. |
| `ipdv_send`, `ipdv_receive`, `server_processing`, `phase_connect`, `phase_tls`, `phase_wait`, `clock_offset` | list of int32, nullable | The extra series, pooled the same way. Null where no interval in the column measured the series; empty where intervals measured it with nothing to give. |
| `probe_error` | uint16, nullable | The `probe_error` most of the column's intervals that had one carried, a tie going to the lower code. Null when none had one. |
| `icmp_error` | uint16, nullable | The same for `icmp_error`, in the raw read's encoding. |
| `send_error` | uint8, nullable | The same for `send_error`. |

Nothing is averaged and nothing is stored: the column is pooled from the stored intervals when
it is read. `loss_positions` is not in a pooled read (`positional` counts the intervals it was set on), and `probe_error`, `icmp_error` and `send_error` are there only as each column's commonest; a master from v0.33.0 sends only `probe_error`, which a reader should treat as the other two absent. A read is
refused with `400` when it would walk more than 10 million rows — intervals plus their irtt series
rows; thirty days of a one-second series — or one column would pool more than 20 million samples;
ask for a shorter window, or more columns.

### Targets

```json
{
  "targets": [
    {
      "id": 7, "parent_id": 4, "name": "gateway", "path": "/Home/gateway",
      "host": "192.168.1.1", "address_family": null, "title": null, "notes": null,
      "hidden": false, "enabled": true, "sort_order": 0, "is_group": false,
      "writable": true,
      "settings": {
        "interval_s": {"local": null, "effective": 60,
                       "source": {"id": 4, "name": "Home", "path": "/Home"}},
        "pings_per_interval": {"local": 20, "effective": 20, "source": "local"}
      }
    }
  ]
}
```

`settings` holds every inheritable setting (`interval_s`, `pings_per_interval`, `probe_type`,
`agents`, `retention_s` and more) as `local`, `effective` and `source`. `source` is `"local"`,
the ancestor that provides the value, or `"outside"` when that ancestor is above the caller's
scope. A group has `is_group: true` and a null `host`.

`not_measured` is present on a target with a host when the prober refuses it as configured, and
holds the reason (the same text the log gives: a `tcp` target with no `probe_port`, an `irtt`
target with no positive send interval, an `ntp` target whose probes are under 2 s apart; a `doh`, `stamp` or `quic` target is never refused for its settings). It is
absent when the target is measured, and never on a group.

`writable` says whether the caller may change that node: true where they hold editor through a
grant on it or an ancestor, and everywhere for a global admin or without authentication. The `role`
in `/api/v1/me` is the global one and is `viewer` for an editor of a subtree, so it cannot answer
this. `dscp` and `retention_s` stay global-admin only on a writable node too.

`address_family` is `v4`, `v6` or `both`; `both` is two series of one target, and needs a hostname
in `host`: with an IP address it is `400`, with a message saying so. The series routes read the v4
series of such a target unless `family=v6` is given.

### Availability

```json
{
  "target": "/Home/gateway", "target_id": 7, "family": "v4", "from": 1793000000, "to": 1793086400,
  "interval_s": 60, "down_threshold_pct": 100,
  "agents": [
    {
      "agent_id": 0, "agent": "local",
      "report": {
        "from": 1793000000, "to": 1793086400, "interval_s": 60, "down_threshold_pct": 100,
        "window_s": 86400, "covered_s": 86400, "up_s": 86280, "down_s": 120, "unknown_s": 0,
        "up_intervals": 1438, "down_intervals": 2, "has_data": true,
        "availability": 0.9986, "coverage": 1,
        "downtime": [
          {"start_ts": 1793040000, "end_ts": 1793040120, "duration_s": 120, "intervals": 2}
        ]
      }
    }
  ]
}
```

`family` is the series the report is about. `GET /api/v1/paths` says the same: `{"family": "v4", "changes": [...]}`.

`availability` is computed over the intervals that have data. `coverage` is the share of the
window that had data. Read the two together.

### Firing alerts

`GET /api/v1/alerts`:

```json
{
  "alerts": [
    {
      "rule": "loss", "metric": "loss", "target": "/Home/gateway", "host": "192.168.1.1",
      "agent": "local", "value": 35, "describes": "loss > 20% for 3 intervals",
      "rule_id": 2, "target_id": 7, "agent_id": 0, "family": "v4",
      "acked": false, "silenced": false, "since": 1793040000
    }
  ],
  "enabled": true,
  "delivering": true
}
```

`acked_by`, `acked_at` and `silenced_until` appear when they apply. `delivering` says a webhook
is configured, not that deliveries succeed. Whether they do is in `delivery`, present for a global
admin when a webhook is configured: `ok` and `failed` count POSTs since start, and `dropped` the
batches the full queue discarded without posting;
`failing` is true when a delivery failed or a batch was dropped and none has gone through since;
`last_ok`, `last_failed_at` with `last_error`, and `last_dropped_at` are unix times, each absent
until it happens. `last_error` names the webhook by scheme and host only. To acknowledge, `POST /api/v1/alerts/ack` with
`{"rule_id": 2, "target_id": 7, "agent_id": 0}`; add `"ack": false` to clear it. An alert is
per (rule, target, agent, family): `"family"` (`v4`, `v6` or `unknown`) picks the series and
defaults to the target's current family. Any other value is a 400.

### Status (stable)

`GET /api/v1/status` is the list a monitoring tool turns into one service per series. It is the
one part of this API that is a contract: fields are only ever added, and a change that removes or
renames a field, or changes what one means, bumps `schema`. Treat a `schema` you do not know as an
error rather than reading it. An [API token](#api-tokens) with the `status` capability can call it;
so can a signed-in viewer, and both see only their scope.

```json
{
  "schema": 1,
  "generated_at": 1793040060,
  "series": [
    {
      "key": "7:0:v4",
      "name": "/Home/gateway",
      "path": "/Home/gateway", "host": "192.168.1.1", "target_id": 7,
      "agent": "local", "agent_id": 0, "family": "v4",
      "probe_type": "icmp", "interval_s": 60,
      "state": "critical",
      "summary": "CRIT: loss > 5% (12%)",
      "measured_at": 1793040000,
      "metrics": {"median_ms": 12.3, "p95_ms": 14.1, "spread_ms": 3.2, "loss_pct": 12},
      "rules": 2,
      "alerts": [
        {"rule_id": 2, "rule": "loss", "metric": "loss", "severity": "critical", "value": 12,
         "since": 1793039700, "acked": false, "silenced": false}
      ],
      "url": "https://smoke.example.org/?target=7"
    }
  ]
}
```

- **`key`** is `<target_id>:<agent_id>:<family>`, the identity of the series. Keep it as it is
  and hand it back verbatim where a later endpoint asks for one.
- **`name`** is the path as the caller sees it. ` @<agent>` follows when the target is measured
  from more than one agent, and ` v4` or ` v6` when its `address_family` is `both`, so a
  name is unique per target and a plain target has a plain name.
- **`series`** has every enabled host target the caller can see, for each enabled agent that
  measures it and each family that agent measures it over: a remote agent measures a `both`
  target over both families only once it has announced it can, and its default family until
  then. Groups, disabled targets and agents that are disabled or not enrolled are absent. A
  `hidden` target is included: hidden only keeps it out of the graph list. Sorted by `name`, then
  `key`.
- **`metrics`** come from the latest stored interval, computed as alert rules compute them
  (`median_ms`, `p95_ms`, `spread_ms`, `loss_pct`). A key is absent when it cannot be
  computed or the interval cannot be trusted for it (loss after the kernel dropped replies, RTTs
  after a clock step). They are absent as well for an `unknown` series.
  `loss_pct` is the loss measured. Under `positional_loss = "exclude"` a loss rule reads an
  interval with loss at fixed send positions as 0%, so `loss_pct` can be above a loss threshold
  without the series turning `warning` or `critical`; the state follows the rules.
- **`rules`** is the number of enabled alert rules that apply to the series. `alerts` are the
  ones firing now, with `acked_by` when acknowledged; a token sees it as an empty string, as does
  a viewer, and only whoever may change the node sees the name. `since` is absent when the
  manager has no start time. A rule inherited from a node outside the caller's scope still
  counts, but its `rule` is empty and its `rule_id` is 0, and the summary names only the metric.
- **`url`** opens the target in the UI: `--external-url` plus `/?target=<id>`, or just the path
  when that flag is not set.
- **`measured_at`** is the start of the latest interval; absent when there is none.

`state` is `ok`, `warning`, `critical` or `unknown`, decided in this order:

1. `unknown` with `reason` `not_measured`: the settings cannot be probed (a tcp target without a
   port, say) or the agent has not announced it can measure the probe type. `detail` says why.
2. `unknown`, `no_data`: nothing has been stored for the series.
3. `unknown`, `stale`: the latest interval ended more than two cadences ago. The cadence is
   the interval, plus 15 s for a remote agent, which is how the Agents page judges it too.
4. `unknown`, `no_probes_sent`: the latest interval sent nothing.
5. Otherwise the worst severity among the alerts firing on the series that are not silenced:
   `critical`, `warning`; an `info` alert leaves it `ok`. An acknowledged alert still counts, and
   the summary says it is acknowledged. A series with no firing alert is `ok`; with no rules
   at all its summary ends in `; no alert rules`.

`summary` is one line of text for a person and is not part of what a tool should parse;
`reason` and `state` are. An `unknown` series can still list firing `alerts`: they are the last
thing known, and the state says that nothing newer has come in.

#### Acknowledging a series

`POST /api/v1/status/ack` is how a monitoring tool passes on an acknowledgement made there. It
takes the series `key` exactly as `GET /api/v1/status` gives it and acknowledges every alert
firing on that series. It is part of the same contract.

```sh
curl -m8 -H "Authorization: Bearer smka_..." -H "Content-Type: application/json" \
  -d '{"key": "4:0:v4", "by": "tim"}' https://smokeng.example.org/api/v1/status/ack
# {"acked": 2, "firing": 2}
```

- `by` (optional, at most 128 bytes, no control, format or line separator characters) is who
  acknowledged it in the tool. With a token the
  acknowledgement is recorded as `<token name>: <by>`, or the token name alone, so it never passes
  for one made in smokeng. With a session `by` is ignored and the session's own name is recorded.
- It only acknowledges, all alerts of the series in one step. An alert that is already
  acknowledged keeps its acker, and clearing one is done in smokeng. Silenced alerts are
  acknowledged too. Each acknowledgement by a token is also logged with the token's name.
- `firing` is how many alerts fire on the series, `acked` how many this call acknowledged. A
  series with nothing firing answers `0` and `0`: the alert may have resolved meanwhile.
- A token needs the `ack` capability and the series in its scope; a session needs editor on the
  target, as `POST /api/v1/alerts/ack` does. A key outside the caller's scope, naming no
  target or a disabled one is `404`, a malformed key `400`.

### Alert events

`GET /api/v1/alert-events?limit=50`, newest first. `target_id=N` returns the newest `limit` events of
that target alone: the filter is applied before the limit. An id that is not a positive integer is a
400; a target the caller cannot see gives an empty list. Events are never pruned (retention only
thins measurements).

```json
{
  "events": [
    {"id": 311, "ts": 1793040000, "firing": true, "rule": "loss",
     "describes": "loss > 20% for 3 intervals", "value": 35,
     "target": "/Home/gateway", "target_id": 7, "agent_id": 0, "family": "v4"}
  ]
}
```

`target_id` is absent when the target has since been deleted.

### Alert rules and silences

A rule's JSON uses the TOML keys: `name`, `metric`, `op`, `threshold`, `for_intervals`,
`clear_intervals`, `mode`, `baseline` and `severity`, plus `target_id`. On the wire an on/off switch is
`enabled`, where TOML has `disabled`. See [alerting.md](alerting.md).

A silence takes `target_id`, `agent_id`, `rule_id` and `family` (`v4`, `v6` or `unknown`; all
optional, null or absent means all, any other family is a 400; the list returns `family` only
when one is set), a
`reason`, and either `duration_s` or `starts_at` and `ends_at` (Unix seconds). It returns
`{"id": N}`.

Golden references carry the family they were captured from: `alert-baselines` lists it as `family`.
Capturing (`POST /api/v1/alert-rules/{id}/baseline`) takes an optional `"family"` and reads that
series, by default the target's current family, and returns the family it read. `shape-reference`
takes `family=` the same way and returns it. A family that is not `v4`, `v6` or `unknown` is a 400.

## Webhook payload

With `--alert-webhook` or `--alert-webhook-file`, smokeng POSTs a JSON array in Alertmanager's v2
format with `Content-Type: application/json`. A request times out after 10 seconds, and a status
of 300 or above counts as a failure. How to set it up is in
[alerting.md](alerting.md#delivery).

Each element of the array:

| Field | Value |
| --- | --- |
| `labels.alertname` | The rule name. |
| `labels.target` | The full target path, such as `/Home/gateway`. |
| `labels.host` | The target's host. |
| `labels.agent` | The vantage point that saw it. `local` is the master's own prober. |
| `labels.family` | The address family of the series: `v4` or `v6` (`unknown` when it could not be established). |
| `labels.metric` | The rule's metric: `loss`, `median`, `p95`, `spread`, `shape` or `bimodality`. |
| `labels.severity` | The rule's `severity`: `critical`, `warning` (the default) or `info`. |
| `annotations.summary` | `<rule> on <target>: <metric> is <value><unit>`. The unit is `%` for loss and `ms` for every other metric. |
| `annotations.description` | `Rule "<name>" (<condition>) has been satisfied for <target>.` |
| `startsAt` | RFC 3339, UTC. When the condition started holding. Omitted when unknown. |
| `endsAt` | RFC 3339, UTC. Only on a resolved alert; a firing alert has none. |
| `generatorURL` | Never filled in by smokeng. |

A firing alert is sent again every `--alert-repeat` (default one minute). A resolved alert is
sent once.

```json
[
  {
    "labels": {
      "alertname": "loss", "target": "/Home/gateway", "host": "192.168.1.1",
      "agent": "local", "family": "v4", "metric": "loss", "severity": "warning"
    },
    "annotations": {
      "summary": "loss on /Home/gateway: loss is 35%",
      "description": "Rule \"loss\" (loss > 20% for 3 intervals) has been satisfied for /Home/gateway."
    },
    "startsAt": "2026-11-05T14:00:00Z"
  }
]
```

For `shape` and `bimodality` rules the summary still says `ms`, though the value is a z-score or
a coefficient. The `description` carries the real condition.
