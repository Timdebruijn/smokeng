# Reading the graphs

A smokeng plot shows one target's latency over time. Every measurement interval
contributes its **entire distribution** — all twenty (or sixty, or two hundred) round-trip
times, not a summary of them.

![The graphs view: several targets stacked on a shared time axis, each showing its RTT
distribution as density smoke with a loss rail beneath, and a sidebar listing the target
tree](images/graphs.png)

*The graphs view. Each target's smoke is its full RTT distribution over time; the sidebar
is the target tree, and the toolbar sets the time range, log scale, live follow, and the
compare overlay.*

The same summary, in a few lines, is behind **help** in the toolbar of the graphs view and
beside the range buttons of the detail view, with a link to this page.

## The smoke

Each pixel column pools every measurement whose interval overlaps that column, deposits
each individual round-trip time at its own height, and blurs the result vertically. Dense
regions are opaque; sparse ones are faint.

This is what the band actually means:

- **A thin, dark band** — every ping came back at nearly the same latency. The path is
  stable.
- **A tall, faint haze** — the round-trip times are scattered. Jitter, a congested queue,
  a wireless link, a CPU-starved middlebox.
- **A dark band with a faint tail above it** — most pings are fine and a few are slow.
  This is the shape that means "intermittent", and it is the shape an average erases.
- **Two separate bands** — the classic signature of load balancing across two paths of
  different length, or of a failover that is flapping.

The opacity is normalised per column, so a column pooling 200 samples is comparable to one
pooling 20. Density is mapped to alpha as `1 − exp(−k·fraction)`, which keeps a single
outlier visible without letting the bulk saturate to a solid block.

The smoke never gets coarser with age. A minute recorded last March is still a minute, with
the same distribution the prober recorded then. There are no consolidation windows and no
averaged-away RRAs. Retention, if you set it, deletes old intervals whole; see
[Operations](operations.md).

A window longer than the plot is wide — a week, a month — holds more intervals than there are
pixel columns, so each column pools every interval that starts in it. The server does that
pooling when it reads the window, from the stored intervals; nothing coarser is kept. See
[Long windows](#long-windows).

### What N means

Each interval holds `pings_per_interval` samples, 20 by default. Read the picture with that
number in mind:

- With 20 samples, one lost packet is 5 % loss. Two is 10 %. A single stray ping is not a
  trend.
- The p5 and p95 figures are order statistics of the pooled samples (the value at position
  `floor(p × N)` in the sorted list, no interpolation). With 20 samples, p95 is the 20th
  value of 20, so it is the maximum. It becomes a stable number only over many intervals,
  which is why the detail view pools the whole window.
- A short window pools few samples. 15 minutes at the default 60 s step is 300 samples; a
  1 % loss claim needs more than that.

## The median line

The solid line is the median of the samples pooled into that column — a true median of the
underlying round-trip times, never a median of per-interval medians. It **breaks at gaps**
rather than interpolating across them: a discontinuity means smokeng has no data there,
and it will not draw a line implying otherwise. The line has a thin edge in the colour of the
card, which keeps it apart from the smoke where the smoke is dense.

Under each plot on Graphs, and under each extra series on a target's detail, a line of text
gives the window in figures: how many intervals it holds, the lowest and the highest point of
the median line ("median between 353µs and 615µs"), and the loss over everything sent. It says
where the line runs, not where it usually is: one spike sets the upper figure. For the median,
p95 and spread of every sample in the window, open the target's detail.

## The loss rail

The thin strip beneath the plot, labelled `loss`, colours packet loss per column. The further
the colour is from the background, the more loss: in the light theme from teal for a little
loss to dark purple for total loss, in the dark theme from teal to yellow. Both are part of
the viridis scale, the part that stands out against that theme's background. Zero loss stays
background-coloured, so a healthy target has a silent rail and any mark on it is worth looking
at.

Loss and latency are shown together on purpose: "slow" and "lossy" are different faults
with different causes, and the pair distinguishes them at a glance.

### What the rail counts

Loss is `1 − received / sent` per interval. Probes that never went out because of a local
failure are still drawn as loss, with a `not sent` badge naming the reason (see the badges
below), so an unreachable target is not an empty graph. The exception is an interval in which
nothing could be sent at all, because the hostname gave no address or this host has no route:
that is drawn as a gap, like a missing interval, and left out of the loss figures. Loss under 0.1 % is shown as
`<0.1%`, never as `0.0%`. What counts as lost for each probe type is in [Probes](probes.md).

## With more contrast

**Higher contrast** in the `Aa` menu, or a system that asks for more contrast, changes how a
plot is drawn. The smoke loses its gradual fade: it is drawn in four flat steps, and the
faintest of them stands out plainly against the background. A late reply on its own, which is
a breath of colour in the plain rendering, is a solid mark here, a few pixels taller than the
time it stands for. That holds while its column has up to a few hundred samples; in a column
that pools more, one reply is too thin to draw in either rendering. What is lost is the fine
difference between two densities that fall in the same step. The median line, the axis
labels, the crosshair and the readout are drawn in the text colour, and the readout and,
where they fit, the labels are larger.

## Path change marks

If `trace_interval_s` is non-zero, smokeng periodically runs a TTL-limited traceroute and
stores the result **only when the hop list differs from the last one stored**. Each change is
drawn as a dashed amber line on the time axis, so "the route changed at 14:02" sits directly
beside "the smoke widened at 14:03" without switching views. Hovering names the route in
force at that instant.

A mark says the hop list differed. It does not say the new path is worse, and a hop that
stopped answering traceroute can look like a change. Each vantage point traces from where it
stands, so a target seen from a remote agent shows that agent's path, not the master's.

Hops are found with TTL-limited probes, reading each router's address from the ICMP
time-exceeded reply on the socket error queue. That needs Linux; on other platforms no
route is recorded, rather than a wrong one.

## Interaction

- **Hover** — a crosshair follows the cursor across every plot at once, with a readout of
  the interval under it: time, median, replies received out of sent, and any ICMP error. On a
  long window it is the pixel column under it instead; see [Long windows](#long-windows).
- **Drag** — select a time span to zoom every plot on the screen to it (at least five
  seconds). `reset zoom` returns to the trailing window. The detail view takes a drag too,
  for its own plot.
- **Keyboard** — Tab puts the focus on a plot. The arrow keys, Home and End move a cursor
  through its intervals and read each one out. On a target's plot, Enter zooms every plot in
  to half the window around that interval (around the middle without a cursor), down to five
  seconds; `zoom out` and `reset zoom` lead back.
- **Range buttons** — 15m, 1h, 6h, 24h, 7d, 30d; `log` toggles between logarithmic and
  linear latency, and `live` follows the present. A trailing window refreshes every ten
  seconds, or about once per pixel column when that is longer: a month every 43 minutes.
- **custom** — type a start and end. Any window, as far back as the data goes.
- **zoom out** — twice as much time around the same centre. A window that would reach past
  now becomes a live, trailing one.

The address holds the window and the choices on the graphs view. `range` is the trailing
window in seconds (left out at 1h), `from` and `to` a fixed window in epoch seconds, `log=0`
linear latency, `compare=1` compare, and `hide=3,7` the targets unticked in the list. A
detail view takes `range`, `from`, `to` and `log=0` too, and opening a detail view from the
graphs view or from another detail view carries them along. Copying the address shares
exactly that view, and it survives a reload and a trip to another tab; choosing a window
adds no history entries. A trailing window is not frozen in the address, only its length.

The graphs view and the detail view have the same controls for the window: the range buttons,
`log`, `live`, `custom`, `zoom out`, a label that says which window is on screen, and
`reset zoom` while zoomed. Only the graphs view has `compare` and the target list.

Logarithmic is the default because latency is multiplicative: the difference between 1 ms
and 4 ms matters as much as the one between 100 ms and 400 ms, and a linear axis hides the
first. In linear mode the top 0.5 % is clipped so a single outlier cannot flatten
everything else.

### Long windows

When a window holds more intervals than the plot has pixel columns, each column pools the
intervals that start in it:

- the smoke is drawn from the pooled samples (up to 256 of them per column, as evenly spaced
  ranks past that), and the median line is the median of all of them, not a median of
  per-interval medians;
- the loss rail is lost probes over sent probes for the whole column;
- the hover readout gives the column's span, its median, replies out of sent, and how many
  intervals it holds, with coverage against the target's current interval. A column whose
  intervals are missing reads as low coverage, and one with none is a gap;
- quality flags are listed without counts: a column knows which flags its intervals carried,
  not how many of each. Of the ICMP errors, send reasons and probe errors it keeps the
  commonest of its intervals, so those are named, also without counts, and the hover says
  "mostly" before them. `positional loss` is listed without a count and without the positions.
  Zoom in to see the intervals themselves.

The detail view's median, p95, spread and loss are taken over the whole window the same way,
pooled into one column. The irtt plots (IPDV, server processing) pool their series per column
too, and **compare** draws each line's median per pixel column, from all of that column's
samples.

One read walks at most 10 million rows, about thirty days of a one-second target (an irtt
target's series rows count too). A longer window of such a target is refused with a message
that says so; ask for less.

### Reaching the data outside the UI

- **Availability** covers 7 and 30 days in the detail view, and `GET /api/v1/availability`
  takes any `from` and `to` (Unix seconds). This includes the outage list.
- **Raw intervals** come from `GET /api/v1/measurements?target_id=…&agent_id=…&from=…&to=…`
  as an Arrow IPC stream (`application/vnd.apache.arrow.stream`), not CSV. One request is
  refused when the window could hold more than 200 000 intervals, worked out at one interval
  per second, so ask for a day or so at a time. The sample lists are in microseconds. With
  `columns=N` the same request returns the window pooled as the graphs see it; see
  [API](api.md#pooled-measurements).
- **Path changes** for a window come from `GET /api/v1/paths` with the same query.

Whatever protects the UI protects the API, and there are no API tokens. See
[Authentication](authentication.md).

## A target measured over both families

A target with `address_family = "both"` is two series per vantage point, and the graphs draw
them as two plots, v4 directly above v6. Each plot names its family in its title row. They
share the time axis and the crosshair, so a point in time reads the same on both. The overview
has a row per family, with the family in front of the host.

The **family** buttons in the header, `v4`, `v6` and `v4 + v6` (a drop-down on a narrow
screen), choose which series are shown.
`v6` hides every IPv4 series, including those of targets that are only measured over IPv4, and
`v4` the other way round; `v4 + v6` is the default. The choice applies to the graphs, the
overview, the detail view and the compare overlay, not to the alert views or the Targets page,
and it is remembered in this browser. When it hides everything a page would show, the page says
so.

A host or network without one of the families shows that family as no data: a gap in the smoke
with the `not sent` badge, not an empty plot and not loss.

## The detail view

Clicking a target opens it (a target is an ordinary link, so Ctrl- or Cmd-click, middle click or
"Open in new tab" puts several side by side to compare) at length: the pooled median, p95 and spread (p95 − p5) over the
window on screen, computed from the same samples the plot draws, above a full-height smoke
plot and the target's effective settings, alert rules and vantage points. For a target
measured over both families the figures, the plot, any extra plots, the route-change marks and
the availability are shown once per family, each labelled `v4` or `v6`.

![A target's detail page: median, p95 and spread figures above a large density-smoke plot of
a target whose latency keeps splitting into two bands](images/detail.png)

*The detail view. p95 and the spread are the two numbers a median cannot give you, and the
reason the whole distribution is kept. Availability and coverage sit below, as two figures
rather than one.*

## Availability

The detail page also reports **availability** over a period — 24 hours, 7 days or 30 days —
per vantage point, which is what an SLA review or an incident write-up asks for. It reports
two numbers, and keeps them apart on purpose:

- **Availability** is uptime over the intervals there *is* data for. An interval is up when
  at least one probe came back, and down when every probe was lost. A **down threshold**
  chooses how strict that is: `100% loss` counts only a total blackout as down; `>50% loss`
  counts heavy loss as down too, for an SLA defined that way.
- **Coverage** is how much of the period was actually measured. A gap — smokeng not
  running, an agent offline — is **unknown** time: never counted as up, and never as down.
  Availability of 100% over 60% coverage is a different claim from 100% over 99%, and the
  two numbers side by side refuse to let the first pass for the second.

Beneath them is the list of **outages**: each contiguous run of down intervals, with its
start, end and duration — the evidence, not just the headline. **Download CSV** exports the
per-vantage-point summary for a report.

The CSV has one row per vantage point (per vantage point and family, with a family column, for
a target measured over both): target, agent, availability, coverage, and up, down
and unknown seconds, plus the number of outages. It does not list the outages; those are on
the page and in the API response.

The same report is at `GET /api/v1/availability?target_id=…`, with `from`, `to` and
`down_threshold` query parameters. To use it as evidence, see
[Proving a problem](proving-a-problem.md).

## Jitter plots for irtt

A target with `probe_type = "irtt"` gets extra plots under its round-trip smoke in the detail
view, on the same time cursor: jitter towards the target (`ipdv_send`), jitter on the way
back (`ipdv_receive`) and the time the far end held each packet (`server_processing`). Which
ones draw is set by `graph_series`; see [Configuration](configuration.md).

The jitter plots are the difference between consecutive packets, so the sign is kept: a
packet that caught up with its predecessor is below zero. The two ends' clocks need not agree.
A series the far end returned no timestamps for reads as "not measured", not as zero. ICMP,
DNS, HTTP, TCP and QUIC targets have no jitter plots.

## Phase plots for http and https

An `http` target gets two extra plots under its round-trip smoke, an `https` target three:
the time to connect (`phase_connect`), the time in the TLS handshake (`phase_tls`, `https`
only) and the time waiting for the answer (`phase_wait`). They split the round trip into where
it went. The round trip itself is unchanged, and the parts of one probe fit inside that probe's
round trip. The plots draw a median per interval, and medians do not add up: the three
medians together can be more than the median round trip.

Connect is the path: a TCP handshake is one round trip to the target and touches nothing of the
service. Wait minus connect is roughly the server's think time, since wait is one round trip
plus the time the server took. TLS includes the cryptography on both ends, the prober's own
included, so a slow prober shows there too. A slow application shows in wait and leaves connect
flat; a slow path moves both. Intervals from before the phases existed, or from an agent older
than the master, read as "not measured", not as zero.

## Clock offset plot for ntp

An `ntp` target gets two extra plots under its round-trip smoke: the time the server held each
request (`server_processing`) and the offset of its clock (`clock_offset`). The round trip
itself has the hold time taken out, so it is the network and not the server.

The offset is the server's clock minus the prober's, so above zero the server is ahead and
below zero it is behind. It is good to within half the round trip: the calculation assumes both
directions take equally long, and a path that is slower one way shifts it by half the
difference, so on a 40 ms path a few milliseconds of offset is not yet a finding. The prober's
own clock is the reference, so a prober with a wrong clock moves the offset of every server it
measures by the same amount: if all of them step together, suspect the prober, and compare
with a second vantage point. An interval where the server's timestamps did not fit inside the
round trip has neither plot and reads as "not measured", as does one from an agent older than
the master. A server that writes one reading as both of its stamps has measured no hold time:
that plot reads as "not measured" and the offset plot is drawn.

## Hold time plot for stamp

A `stamp` target gets one extra plot under its round-trip smoke: the time the reflector held each
packet (`server_processing`). The round trip itself has the hold time taken out, so it is the
network and not the router's reflector. There is no clock offset plot, because the reflector's
clock is not compared with the prober's, and no jitter per direction. An interval where a
reply's stamps were missing or did not fit inside the round trip, or where every reply carried
one reading as both stamps, has no plot and reads as "not measured", as does one from an agent
older than the master.

## Compare

The **compare** button overlays the pooled medians of the shown targets on one axis, which
the stacked plots cannot do — they answer "what is this target doing", not "which of these
is worse". Only the median is drawn; the distribution stays in the plots below.

![The compare overlay: two targets' pooled median lines, each from two vantage points, on one
shared axis in distinct colours, with a legend naming them](images/compare.png)

*Compare. Vantage points are never averaged — a target measured from two agents is two
lines, exactly as it is two plots. The two families of a target measured over both are two
lines too, each labelled `v4` or `v6` in the legend.*

## Quality badges

smokeng records *how well it was able to measure* alongside *what it measured*, and shows
it beside the target name rather than leaving you to infer it. A badge with a count like
`(3/166)` affected only some intervals in view.

The dot before a plot's target name is the same mark as on the overview and on a target's page,
with the same shape, colour and word: a grey ring for no data, a red square for loss, a yellow
triangle when a badge is there, a green circle when none is. No data is decided first, then loss,
then badges. Two badges do not count: `positional loss`, which says something about the target and
not about the measurement, and `userspace TX` / `userspace RX` on a `tcp`, `http(s)`, `doh` or
`irtt` target, where they are on every interval that got a reply. The plot's dot describes the window the
plot shows, from 15 minutes to 30 days or a zoom; the overview counts over its last hour, so the
two can differ for the same target. Until a plot has loaded once, and when its load failed, there
is no dot; while another window loads the dot is still that of the one before, like the plot
under it. A target assigned to an agent that is not enrolled has the no data dot. The overview's
"Flagged" figure counts series by the same rule.

A flagged row on the overview says by what under its host: each badge that counts, in how
many of the hour's intervals, and when the last of them started, for example `cut short in 1
of 12 intervals, last at 22:25`. A target's own page lists the badges in its window above the
figures, each with what it means, and the mark before its name follows the overview's rule:
a row that is yellow there is yellow there too.

Both name what a badge leaves as a category. The overview row names each ICMP error and each
reason probes were not sent, instead of `ICMP errors` and `not sent`, for example `host prohibited
on some probes in 3 of 12 intervals` or `not sent: no route on some probes in 11 of 12 intervals`; the target's
page names the commonest of each in its window. An ICMP error of a v6 series is read as ICMPv6,
whose types are numbered differently (3/0 there is `hop limit exceeded`). Intervals flagged
before codes were stored, or by an older agent, keep the bare `ICMP errors` or `not sent`,
counted on their own. Both also name the probe errors, which explain
loss rather than flag it, for example `HTTP 503 on some probes in 11 of 12 intervals, last at 22:25`, and
positional loss, which says something about the target: the overview row in how many intervals,
the target's page in how many intervals of its window.

A reason counts an interval when at least one lost probe had it (the commonest, for a code), so it
does not say every probe was lost: `timed out on some probes in every interval` can sit beside a
median and a loss of 95%. Only when no probe got a reply in any interval does the row say `timed
out in every interval, every probe lost`. A `not sent` line says `on some probes` only if an
interval it counts sent something, as with a refused write; for intervals in which nothing was sent
at all, as with no address or no route, there are no probes to count among, and the row says only
`not sent: no route in 1 of 4 intervals, last at 22:25`, or `in every interval`.

| Badge | Meaning | What to do |
| --- | --- | --- |
| `userspace TX` / `userspace RX` | Timestamps were taken in userspace, not by the kernel. Scheduler jitter is included in the measurement, so the smoke is wider than the network really is. On Linux, `tcp`, `http(s)`, `doh` and `irtt` targets always carry both badges, because those probes are timed in userspace. On `icmp`, `dns`, `ntp`, `stamp` and `quic` targets on Linux it means kernel timestamping was unavailable. Expected for everything on macOS. | Expect it on tcp, http(s) and irtt. On icmp or dns, check the host for scheduler load before blaming the path. |
| `raw socket` | Unprivileged datagram ICMP was unavailable, so smokeng fell back to a raw socket. Accuracy is unaffected; it means the sysctl is not set. See [Getting started](getting-started.md). | Set the sysctl; see Getting started. |
| `dropped replies` | The kernel receive queue overflowed and discarded replies. **Some of the loss shown is smokeng's, not the network's.** | Do not quote the loss as network loss. Raise the receive buffer or cut the ping rate, then measure again. |
| `clock step` | The wall clock jumped during these intervals. The affected round-trip times cannot be trusted. | Ignore those intervals' latency. Check NTP on the prober. |
| `cut short` | The interval ended early, after a restart or a settings change. smokeng finishes an interval in progress when what is left of it takes at most 30 seconds, so after a restart a burst almost always comes through whole, and a `spread` interval or an irtt session is usually cut short. Its loss figure is not comparable with a whole interval. | Leave it out of any loss figure you quote. |
| `not sent`, with a reason | The probes never went out: a refused write, an irtt session that never opened. They still draw as loss, so an unreachable target is not an empty graph. The reason says whether the cause was local or the far end. On an interval without data (reasons `no address to send to` and `no route to the target`) nothing was asked of the target: the interval is a gap in the smoke, the median line and the loss rail, and is in no loss figure or median. The hover says `no data`. | Read the reason first. A local cause is yours to fix; a refusal from the far end is evidence. With no data, the problem is the prober's DNS or routing, not the target. |
| A probe error: `connection refused`, `timed out`, `TLS or certificate rejected`, `HTTP 503`, `DNS SERVFAIL`, … | Why `tcp`, `http(s)`, `dns`, `doh`, `ntp`, `quic` and `stamp` probes failed at the service, with how many intervals had it as their commonest. These probes are the loss on the plot; the badge says what kind. It is about the target, not about how well it was measured, so it does not turn the dot yellow. A pooled view names them without counts. | A refusal or a 5xx is the service; a timeout is the service or the path; a TLS rejection is the certificate (see [Internal certificates](probes.md#internal-certificates)); NXDOMAIN is usually `dns_query`. |
| ICMP error | The target or a router answered with an ICMP error rather than an echo reply. The specific error (host unreachable, admin prohibited, TTL exceeded) appears in the hover readout. | Quote the exact error. It names who refused the traffic. |
| `positional loss` | The loss in these intervals sits at fixed places in the send order, which loss that falls where it happens to does not do. Hover for the positions and the number of intervals it rests on. It is consistent with rate limiting by the target, a router or a CPE, and does not show that. The loss itself is drawn and counted as before. | Run `smokeng diag loss-pattern` to see the evidence ([Troubleshooting](troubleshooting.md#loss-on-a-graph-that-might-be-rate-limiting), which also says what the flag cannot see). If it is rate limiting, `probe_mode = "spread"` usually stays under the limit: [Probes](probes.md#rate-limiting-and-burst-or-spread). |

The point of these badges is that a widened band always has an attributable cause. If
smokeng degraded its own measurement, it says so, on the graph, next to the data it
affected — rather than letting you spend an afternoon debugging a router that was fine.
