# Alerting

Alert rules are evaluated per target, per agent, once per finalised measurement interval.
They are edge-triggered with hysteresis in both directions: a rule fires only after the
condition has held for a number of consecutive intervals, and clears only after it has
stopped holding for a number of consecutive intervals. A flapping link produces one alert,
not forty.

![The Alerts page: what is firing (a bimodality rule and a latency rule), the rule list,
the silences and maintenance windows, and the transition history](images/alerts.png)

*The Alerts page. Rules, the silences that mute them for a window, and the history of every
transition — recorded whether or not a webhook was reachable.*

## Defining a rule

In TOML, under `[default_alerts.<name>]` for the whole tree or
`[targets."<path>".alerts.<name>]` for one node:

```toml
[default_alerts.loss]
metric = "loss"
op = ">"
threshold = 20
for_intervals = 3
clear_intervals = 3

[default_alerts.slow]
metric = "median"
op = ">"
threshold = 150
severity = "info"
```

Or in the web UI under **Alerts**, as an admin. A rule there can be edited as well as
disabled and deleted: Edit opens the form with the rule's values. The node, the metric and, for
a shape rule, what it is compared against are fixed in the form, because a captured golden
reference and a firing alert belong to them; to change one of those, delete the rule and add a
new one. The API holds to the same: a `PATCH` that changes `target_id`, `metric` or `baseline` is
refused. An import does it for you: a rule in the file with the name of a stored rule on the same
node but another metric or baseline replaces that rule, which then has a new id and starts
without the old one's alert state and golden reference (a silence scoped to the old rule no
longer applies). Everything else (name, comparison, threshold, mode, the two interval counts, severity)
can be changed, and the rule keeps its id, so silences scoped to it keep working.

What an edit does is applied at the next rule reload, within 30 seconds. A firing alert keeps
firing and keeps its acknowledgement; it clears, and is reported as resolved, only once the
new condition has failed for as many intervals in a row as the rule's clearing count says, and
an interval count already part-way is carried over and compared with the new numbers. A golden
reference is not touched by an edit: it stays captured and is compared against the new
threshold. Renaming is allowed (a name is unique per node); past events keep the name they were
recorded under.

A rename or another severity does reach whoever receives the webhook: the rule's name and its
severity are labels of every alert that is posted. For an alert that is firing at that moment
the next post carries the new labels, and a receiver such as Alertmanager takes that for a new
alert: it may notify again, and the alert under the old labels gets no resolve of its own and
expires there. Change those two on a rule that is quiet, or expect one extra notification.

## The metrics

| Metric | Unit | What it catches |
| --- | --- | --- |
| `loss` | percent, 0–100 | Packets that never came back |
| `median` | milliseconds | The typical round-trip time got worse |
| `p95` | milliseconds | The tail got worse, even if the median did not |
| `spread` | milliseconds | p95 − p5: the distribution got *wider* |
| `shape` | ms, or a z-score | The distribution *moved* — a shift or a growing tail |
| `bimodality` | 0–1 | The distribution *split in two* — a load-balanced or flapping path |

`spread` is the one SmokePing could never alert on, and it is the reason for keeping the
whole distribution. A link whose median is unchanged but whose spread has tripled is
degrading — a saturated uplink, a failing radio, a queue that has started to build — and
neither an average nor a p95 alone will tell you.

### Starting points

These are starting points, not recommendations. Look at the graphs for a week, then move each
threshold to just beyond what the link does on a normal day.

| Target | Rule | Why |
| --- | --- | --- |
| Uplink to the internet | `loss > 5`, `p95 > 100` ms | Loss over a few percent is already visible to users; the tail shows a filling queue first |
| LAN gateway | `loss > 1`, `median > 5` ms | A wired hop should be near-perfect; anything else is a local fault |
| Resolver | `loss > 2`, `median > 100` ms | A cached answer is fast, so a high median points at the resolver or its upstream |

Keep `for_intervals` at the default or higher on a one-minute interval. One bad interval is
noise.

## Rule fields

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `metric` | string | required | One of the metrics above |
| `op` | string | required | `>` or `<`. `shape` and `bimodality` accept only `>` |
| `threshold` | float | required | The value to compare against. For `shape` in `auto` mode it is the z cutoff; for `bimodality` it is the coefficient in either mode, see below |
| `for_intervals` | int | `3` | Consecutive breaching intervals before firing |
| `clear_intervals` | int | `3` | Consecutive non-breaching intervals before clearing |
| `disabled` | bool | `false` | Keep the rule but stop evaluating it (`enabled` in the API) |
| `mode` | string | none | `auto` or `tunable`. Required for `shape` and `bimodality`, unused otherwise |
| `baseline` | string | none | `rolling` or `golden`. Required for `shape`, unused otherwise |
| `severity` | string | `warning` | `critical`, `warning` or `info`: the webhook's `severity` label. Anything else is refused |

`mode` and `baseline` are explained [below](#alerting-on-the-shape-of-the-distribution). A TOML
rule that leaves out `for_intervals` or `clear_intervals` gets the default `3`, not `1`.

## Alerting on the shape of the distribution

Every metric above still reduces an interval to one number. `shape` and `bimodality` do
not: they compare the *distribution*, which is the thing smokeng keeps and nothing else
has. They are for the faults a threshold cannot express.

**`shape`** measures how far the current distribution has moved from a baseline, as the
Wasserstein (earth-mover) distance — the average distance the probability mass has to
travel to turn one into the other. It is sensitive to the tail, so a bulk that stays at
4 ms while a growing fraction reaches 40 ms registers as movement even though the median
never budges.

**`bimodality`** is Sarle's coefficient of the interval itself, from 0 to 1. Above about
0.6 the samples have split into two clusters, which is the signature of load-balancing
across two paths of unequal length, or of a failover that is flapping. The median sits
uselessly between the two, so no threshold on it would ever fire.

### Auto or tunable

Each shape rule picks how strict it is:

- **auto** self-calibrates. The distance is scored against the series' *own* recent
  variability (a robust z-score: median and MAD, so one past spike does not inflate the
  scale and mask the next). A jittery Wi-Fi link and a stable fibre have very different
  normal wobbles, and the same absolute distance means different things on each — auto
  handles that without a per-target threshold. For `shape`, `threshold` is the z cutoff.
  `bimodality` has no history to score against: it is a property of the interval itself,
  so its `threshold` is the coefficient in `auto` as well. The UI form sends 4 for `shape`
  and 0.6 for `bimodality`; the backend has no built-in default.
- **tunable** compares the raw measure to a threshold you set: milliseconds of movement
  for `shape`, or the coefficient itself for `bimodality`.

### Rolling or golden baseline

A `shape` rule compares against one of two things:

- **rolling** — the target's own recent history. This catches change relative to whatever
  the path has been doing lately, and needs no setup.
- **golden** — a reference you capture once, from a window you choose: *this is what good
  looks like*. A drift away from the commissioned state is what fires, however long ago
  that was. Capture it from the rule list (**Capture reference**), which records the
  distribution measured over that window, along with where it came from. **A golden rule
  with no captured reference cannot fire, and says so** rather than quietly never
  triggering.

  The button captures the last hour. Through the API a window may be chosen, but not
  wider than about 55 hours (200,000 seconds), and not holding more than two million
  samples: every sample in it is read into memory, sorted and stored as one blob. The
  first bound is on intervals at the densest a series can be; the second counts the
  samples themselves, since one interval can hold tens of thousands. A reference can only
  be captured from the node the rule is defined on or one beneath it.

### Seeing what changed

A z-score is a claim. When a `shape` rule fires, the Alerts page offers the evidence —
the reference distribution and the current one drawn together — so you can see what moved
rather than take the number on faith. It is the same commitment the graphs make.

Shape rules are ordinary rules in every other respect: they inherit down the tree, take
`for_intervals`/`clear_intervals` hysteresis, can be acknowledged and silenced, and deliver
over the same webhook. They stay quiet while warming up after a restart, and when a flat
history gives them no scale to judge by — a monitoring tool that cries wolf gets ignored, so these err
towards saying nothing.

## Hysteresis, and why gaps reset it

The consecutive-interval counter resets when smokeng cannot trust the input: a gap in the
data of more than two intervals, or an interval flagged as untrustworthy (a clock step, a
receive-queue overflow). Three things change what a rule reads: a socket overflow
is left out of loss, a clock step is left out of the round-trip metrics, and, by default, a
loss rule reads an interval flagged `positional loss` as one without loss. A probe that
failed to send for most reasons (for example local file-descriptor exhaustion) still counts as
sent and lost, so it can fire a loss alert. The exceptions are the intervals with no data: one
whose hostname gave no address, and one for which the prober's routing table had no route to
the target's address when the interval began (nothing is sent then). Those have no value for any metric, so they count neither towards
firing nor towards clearing: a firing alert stays firing through them, and, as with a gap, the
consecutive count starts again after them. A prober whose host loses its route therefore
reports no data for everything and its loss rules do not fire on that. A dead uplink with the
route still in place is still loss: the sends succeed, nothing answers, and the rule fires.

### Loss at fixed send positions

An interval whose loss sits at the same places in the send order, interval after interval,
is the signature of a target's ICMP rate limiter rather than of loss on the path; the graph
marks it `positional loss` (see [Reading the graphs](reading-graphs.md)). Loss that a target's
own rate limiter produces is not loss on the network, and a loss rule that pages on it pages
about the target's configuration. So a rule on `loss` reads such an interval as 0% loss: for
the usual `loss > x` rule it does not count towards firing, and it counts towards clearing
like any other interval under the threshold. The notification, the firing list and the
history still show the loss that was measured. The interval is still stored, drawn and counted
as loss everywhere else, in the availability figures included.

Rules on median, p95, spread, shape and bimodality are not affected: the round-trip times of
a rate-limited interval are real.

Three consequences are worth knowing before you rely on it:

- **A loss rule can still fire at the start of a rate-limited stretch.** The detector needs
  twelve intervals with lopsided loss before it flags anything. Once the flags begin the alert
  resolves after `clear_intervals` flagged intervals, while the loss on the graph goes on. The
  resolve message gives the loss that was measured; the rule resolved because it does not
  count that loss, not because the loss stopped.
- **Loss on the path can hide among it.** The flag is per interval, not per probe: while a
  series is flagged, an interval that lost some of its probes reads as having lost none, also
  when part of that loss was on the path.
- **A target that stops answering still fires.** An interval that lost every probe is never
  flagged, since total loss says nothing about position, so a loss rule reads it as it is.

On upgrading to the release that adds this, existing loss rules start reading flagged
intervals as loss-free, since `exclude` is the default. A series with no flagged intervals
behaves as before.

This is a default, not a certainty. The flag says the pattern does not fit random loss, which
rate limiting explains and does not prove. To count flagged intervals like any other for a
subtree, set `positional_loss` there (`[defaults]` or any target table; it inherits like every
other setting, and the admin page has it as "Positional loss"):

```toml
[targets."Lab"]
positional_loss = "flag_only"   # "exclude" (the default) or "flag_only"
```

Alert state is persisted, so an alert that has been firing for an hour does not resolve
and re-fire every time the service restarts.

An agent's intervals are evaluated when the master stores them, oldest first. An agent that
was cut off delivers its backlog when the link returns, so a rule can fire and clear after
the fact. The history and the webhook's `startsAt` and `endsAt` carry the times of the
intervals themselves, not of their arrival. An interval older than one the rule has already
evaluated for that series (an agent whose clock stepped back) is stored and drawn, but not
evaluated.

## Inheritance

Alert rules are inherited down the target tree, but they **replace** rather than
accumulate: if a node defines any rules of its own, those are the only rules that apply to
it, and its ancestors' rules are ignored.

This is a deliberate choice. Accumulation makes the effective rule set of a node something
you reconstruct by reading every ancestor, and makes "this one host is allowed to be
slower" impossible to express without disabling rules from a distance. With replacement,
what applies to a node is visible in one place. A target's detail screen shows it: the rules
that cover the target and where they come from, whether each is firing for it now, and its
last ten transitions. A disabled rule on a node counts as one of its own rules (it is shown as
disabled and replaces the inherited ones, but never fires; what it had firing when it was
disabled is ended at the next reload).

The practical consequence: if you want a node to keep the inherited loss rule *and* add a
latency rule, restate both on that node.

## Testing a rule before you enable it

`smokeng alerts replay` runs a rule over stored history and lists when it would have fired and
resolved. The rule can be one in the database, or one in a TOML file that you have not
imported, so a threshold can be tried against last month before it pages anyone.

The replay uses the code the live engine uses: the same hysteresis, the same quality flags, the
same shape baselines, fed the stored intervals oldest first. Nothing after an interval is
visible to it when it judges that interval.

Take a file with one rule, `rules.toml`:

```toml
[targets."Production".alerts.slow-p95]
metric = "p95"
op = ">"
threshold = 80
for_intervals = 5
```

and replay it over the last 30 days:

```bash
smokeng alerts replay --db /var/lib/smokeng/smokeng.db \
  --rules-file rules.toml --since 30d
```

```
Replay 2026-10-18 12:00Z to 2026-11-17 12:00Z (silences: report)

rule slow-p95 on /Production: p95 > 80ms for 5 intervals
  /Production/db (v4) from local: no episodes (43198 intervals)
  /Production/web (v4) from local: 3 episodes, firing 1h25m, longest 1h0m (43198 intervals)
    2026-10-24 02:10Z -> 2026-10-24 02:25Z  15m  crossed at 91.4, peak 133
    2026-11-02 14:00Z -> 2026-11-02 15:00Z  1h0m  crossed at 84.2, peak 212  [fire silenced]
    2026-11-09 08:30Z -> 2026-11-09 08:40Z  10m  crossed at 88, peak 97.5

2 series evaluated, 1 with episodes: 3 episodes (0.10 per day), 1 fired under a silence

Notes:
  - These are rule transitions, not notifications: Alertmanager grouping, repeats and routing are not simulated.
  (six more notes follow)
```

Each line under a series is one firing period: when the rule fired (the interval that
completed its `for_intervals`, not the first bad one), when it resolved (or `still firing` at
the end of the window), how long, the value that tipped it over, and the highest value
(lowest, for a `<` rule) while it fired. `[fire silenced]` means a silence covered the
moment it fired; `--silences respect` leaves those out, `--silences ignore` does not look at
silences at all. Under the default, `report`, everything is listed and marked. The report ends
with notes, which say what the output is not:

- **These are rule transitions, not notifications.** Alertmanager grouping, repeats and routing
  are not simulated. "Three episodes" is three times the rule fired, not three messages.
- **Hysteresis starts clean.** At the start of the window every rule is "not firing", so an
  alert that was already firing then appears a few intervals later. Shape baselines are the
  exception: the replay reads the intervals before the window to fill them, as the live engine
  would have had them.
- **Restarts are not known.** The live engine rebuilds shape baselines after every restart and
  stays quiet while it does; the replay assumes it never restarted.
- **Gap detection uses each target's current `interval_s`**, which may differ from what it was
  when the data was measured.
- **Deleted silences are not known.**
- **Late intervals are replayed in order.** The live engine does not evaluate an interval that
  arrives after a later one of the same series (an agent whose clock stepped back); the replay
  reads history in time order and evaluates it where it belongs.
- **Positional loss is as the master flagged it.** The intervals a loss rule reads as
  loss-free are the ones the master flagged when it stored them, under the target's current
  `positional_loss` setting.

How the rule applies is decided as after an import. A rule from the file replaces the stored
rule of the same name on the same node, keeping its captured golden baseline and its
rule-scoped silences, and a rule on a node replaces the set inherited from above (see
[Inheritance](#inheritance)). A path in the file that is not in the database is an error.
Disabled rules are replayed, which is the point; disabled targets are not. Without
`--rules-file`, `--rule NAME` replays every stored rule of that name, one block per node that
defines it.

Narrow the replay with `--target /Production/web` (a node and everything under it) and
`--vantage ams` (one agent; `local` is the master's own prober). A target and agent with no
measurements in the window are left out. Warnings go to stderr in every format, and the text
and JSON reports carry them too:
a shape rule with less history before the window than it wants (it is quiet until its
baseline fills, as live is after a restart), a golden rule with no captured reference (it
cannot fire), a reference captured inside the replayed window (that stretch is compared with
itself), and a rule that reaches no target.

`--format json` writes the report as indented JSON, and `--format csv` writes one row per
episode; see [the command-line reference](cli.md#alerts-replay).

## Delivery

Firing and resolved alerts are POSTed to a webhook in Alertmanager's v2 format:

```bash
smokeng serve --alert-webhook https://alertmanager.example.org/api/v2/alerts
```

The fields are listed in [api.md](api.md#webhook-payload). The payload is a JSON array of
alert objects, so anything that speaks Alertmanager — Alertmanager itself, Grafana OnCall,
ntfy shims, a small script — takes it unmodified.
Resolved alerts are sent as well, so receivers that track state stay in sync, and firing
alerts are repeated — once a minute by default, `--alert-repeat` sets the interval —
because Alertmanager expires an alert it stops hearing about.

**The `family` label.** Every alert carries `family`, `v4` or `v6` (`unknown` for a series whose
family could not be established): an alert is about one series, and a series is a target, an
agent and an address family. The other labels are unchanged, so routes that match on them keep
matching. Adding a label makes Alertmanager see every alert as a new one once: an alert that is
firing across the upgrade shows up a second time, and the old one expires after Alertmanager's
resolve timeout.

A rule on a target with `address_family = "both"` is evaluated per family: the v4 series and the
v6 series each have their own streak and state, fire and resolve apart, and carry their family in
the `family` label. A healthy v6 never resolves a broken v4.

**An alert that nothing can clear is ended.** An alert clears when its series sends good
intervals, so one whose rule will see no more intervals of that series would fire, and be
repeated to the webhook, until the rule was deleted. Every reload ends such an alert, the first
after a start included, so a change made while the master was stopped (an offline `config
import`) is seen when it starts:

- the series is no longer measured: the target was changed from `both` to `v4` (ends what was
  firing on v6), or an agent was taken out of its `agents` (ends what was firing from that
  agent);
- the rule no longer reaches the target: a node nearer to it got rules of its own, or the target
  was moved out from under the rule's node;
- the rule was disabled.

No resolve is sent, since nothing recovered; Alertmanager expires the alert when it stops being
repeated, and the history shows the alert firing with no line for it clearing. A late interval of
a series that is no longer measured (the master's own last one, of a family or a target it just
lost) is stored but not evaluated; what an agent submits for a target it is not assigned to is
not accepted at all. Put back, the series starts again as a new one does: the rule fires after
its own count of bad intervals, not at once.

This does not cover a series that stops for another reason: an agent that is offline or disabled
is still expected back, and what was firing from it stays firing until it reports again.

**Where the URL lives.** A webhook URL is often the credential: a token in the path, a key
in the query, a user and password before the host. `--alert-webhook` puts it in the
process list, readable by every local user, so smokeng warns when it is used; put the URL
in a file (mode 0600) and pass `--alert-webhook-file PATH` instead. Neither the startup log
nor an error names more than the scheme and host.

**Delivery does not wait on the receiver.** Batches are posted from a queue of 64 on their
own goroutine, so a receiver that is slow or down does not hold up the loop that records
measurements. If the receiver stays unreachable until the queue is full, the oldest batch is
dropped, with a log line, to keep the newest: a lost transition is logged, and a
still-firing alert is repeated on the next `--alert-repeat`. On shutdown what is queued is
delivered, for up to five seconds; a resolved alert is not announced again, so it is not
dropped lightly. `delivering` in `GET /api/v1/alerts` says a webhook is configured, not that
every batch got through.

**Delivery failures are counted and logged.** `smokeng_webhook_deliveries_total{result}` on
`/metrics` counts each POST as `ok`, `error` or `dropped` (the queue was full). A failed POST is
not retried. A firing alert is posted again on the next `--alert-repeat`, but a missed resolve is
not. The log line starts `alert: deliver`. See [operations](operations.md) for a rule that fires
on failures.

**And shown to an administrator.** While deliveries are failing, the **Alerts** page says so at
the top, in words: when the last one failed and with what error (the webhook URL reduced to its
scheme and host), when the last one went through, and how many batches were dropped since the
master started. "Failing" means a delivery failed or a batch was dropped and none has gone
through since; one that succeeds clears it. A dropped batch is not recovered by that, and may
have held a resolve that is never announced again, so for a day after a drop the page still
says when it happened. The same record is in `GET /api/v1/alerts` as
`delivery`, for a global admin only. It lives in memory and starts empty on every restart.

**Rules are evaluated whether or not `--alert-webhook` is set.** Firing state and the
transition history are live either way; a missing webhook only means a transition is
never posted anywhere. `GET /api/v1/alerts` reports `enabled` (rules are being
evaluated) and `delivering` (transitions are being posted) as separate facts, so the UI
never has to guess which one is true.

Currently firing alerts are also visible in the UI under **Alerts**, and in the bell in the
header. The target's path in each of them, on the Overview and in the history opens that
target's detail screen; in the history only while the target still exists. The bell has a
last item that opens Alerts. The count is exported to Prometheus as `smokeng_alerts_firing`.
The value in the list on Alerts is the figure of the last interval the rule was evaluated on,
so a firing alert can sit beside a figure that no longer breaks its rule, until
`clear_intervals` such intervals have followed one another. The row then adds `back within
the rule; clears after N intervals like this in a row`. It says so for loss, median, p95 and
spread, where the figure is compared with the threshold as it is; for shape and bimodality
rules, which judge it against a baseline, it says nothing extra. If you would rather alert from
Prometheus, scrape [`/metrics`](operations.md) and skip the webhook entirely.

Webhook delivery is the only notifier implemented. Email and chat integrations are
deliberately not built: every organisation already has a router for those, and it is not
smokeng's job to become a second one.

### Alertmanager example

Route on `severity`, `alertname` or `target`. This pages on `critical` rules, sends the rest
under `/Home` to a Slack channel, and everything else to the default receiver.

```yaml
route:
  receiver: default
  group_by: [alertname, target]
  routes:
    - matchers: [severity="critical"]
      receiver: pager
    - matchers: [target=~"/Home/.*"]
      receiver: slack-network
receivers:
  - name: default
  - name: pager
  - name: slack-network
    slack_configs:
      - api_url_file: /etc/alertmanager/slack-url
        channel: "#network"
        send_resolved: true
        title: '{{ .CommonLabels.alertname }} on {{ .CommonLabels.target }}'
        text: '{{ range .Alerts }}{{ .Annotations.summary }} (from {{ .Labels.agent }}){{ "\n" }}{{ end }}'
```

## Acknowledging and silencing

Two different things quiet a firing alert without touching the rule, and the difference is
the point.

An **acknowledge** mutes one firing episode's demand for attention in the UI — "seen,
handling it" — while the alert keeps firing *and keeps being delivered*: downstream still
needs to know. It is tied to the episode, so if the alert resolves and later fires again,
the new episode is unacknowledged and shouts afresh.

A **silence** suppresses both delivery and attention for matching alerts over a time
window. This is the one that stops the webhook — because a maintenance window's whole
purpose is not to page during planned work. A silence never rewrites history: the alert
still fires, still advances its hysteresis, and the transition is still recorded to the
log. Only the notification and the UI's alarm are held back; when the window closes,
whatever is still firing is re-announced.

A silence is scoped like everything else on the tree. Leave it global, or narrow it to a
node — which covers that node and its whole subtree — and optionally to one agent, one
rule or one address family (`"family": "v6"`; without it a silence covers every family). It comes in two shapes: a duration from now (the quick "silence this for two hours"
on a firing alert), or an explicit `[from, until)` window booked ahead of time, which is a
maintenance window. Both are managed under **Alerts → Silences & maintenance windows**, or
over the API. Silences are not part of the TOML file and `smokeng config export` does not
write them: they live only in the database.

Who set a silence (`created_by`), captured a baseline (`captured_by`) or acknowledged an alert
(`acked_by`) is the e-mail address from their session (or the name or subject when the identity
provider sends none). It is shown only to callers who may change that node (for an alert, the
target that fired), and for a global silence only to administrators. Everyone else sees the same
entry with the field empty.

These calls need a session, or an instance without OIDC reached on `localhost`; see
[api.md](api.md#authentication). Without OIDC they work as written, because `curl` sends no
`Origin` header.

```bash
# Silence everything under /Production for two hours, from now.
curl -m8 -X POST http://localhost:8080/api/v1/silences \
  -d '{"target_id": 4, "duration_s": 7200, "reason": "DB cluster upgrade"}'

# Book a maintenance window ahead of time.
curl -m8 -X POST http://localhost:8080/api/v1/silences \
  -d '{"target_id": 4, "starts_at": 1793000000, "ends_at": 1793007200, "reason": "planned"}'
```

If you deliver to Alertmanager, its own silences work too and may fit a cross-tool workflow
better; smokeng's are for native use and for a maintenance window booked against a node of the
target tree.
