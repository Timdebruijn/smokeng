# Probes

For anyone who has to say what a smokeng graph measures, and when it misleads. It answers: what
does each probe type time, what counts as loss, and what does that number not tell you?

Every probe type produces a distribution of N round-trip times per interval. Pick the type with
`probe_type`; the settings are in [Configuration](configuration.md#probe-settings-reference).
Which types to put on a router, a resolver, a web service or a time server, and how to read two
of them side by side, is in [Choosing a probe](choosing-a-probe.md).

| Type | Timer starts | Timer stops | Loss is |
| --- | --- | --- | --- |
| `icmp` | echo request handed to the kernel | echo reply received | no reply within `timeout_ms` |
| `dns` | UDP query written | a reply with the same query ID arrives | no reply within `timeout_ms`, or a reply whose response code is not NOERROR |
| `tcp` | `connect()` called | handshake complete | timeout, or connection refused |
| `http` / `https` | request started (new connection) | response headers received | timeout, refused or reset, TLS rejected, status 400 or higher |
| `irtt` | per packet, by the irtt client | reply for that packet | packet without a reply |
| `ntp` | NTP client request written | a reply carrying our nonce arrives, less the server's hold time | no reply within `timeout_ms`, a Kiss-o'-Death, or a server that says it has no time |
| `doh` | request started (new connection) | the complete DNS answer has been read | timeout, refused or reset, TLS rejected, an HTTP status other than 200, an answer that is not a DNS response, or a response code other than NOERROR |
| `stamp` | STAMP packet written (one session per interval) | a reply for that packet arrives, less the reflector's hold time | no reply within `timeout_ms`, or a refusal from the socket |
| `quic` | QUIC Version Negotiation request written | a Version Negotiation reply carrying our connection IDs arrives | no reply within `timeout_ms`, or a refusal from the socket |

Path discovery (traceroute) is not a probe type; see [Path discovery](#path-discovery).

## What loss means

A probe is lost when it was sent and no usable answer came back. A **local failure** is not the
target's fault and is recorded differently: the probe counts as sent and is flagged as a *send
failure* with a reason. The loss rail shows it labelled as smokeng's side, not the network's.

| Event | Counted as |
| --- | --- |
| Timeout (any type) | loss |
| `http`/`https` status 400 or higher | loss, with the status as the probe error |
| `doh` HTTP status other than 200 (a redirect included) | loss, with the status as the probe error |
| `doh` answer that is not a DNS response to this query (wrong content type, shorter than a DNS header, not a response, another ID) | loss, with the probe error `answered, but not what was asked` |
| `tcp`, `http(s)` or `doh` connection refused, reset, timed out, rejected in TLS, closed without a response, or without a route | loss, with which of those as the probe error |
| ICMP error for an echo (unreachable, prohibited) | loss, with the error named on the graph |
| `dns` or `doh` reply whose response code is not NOERROR (SERVFAIL, REFUSED, NXDOMAIN, …) | loss, with the response code as the probe error; see [DNS](#dns) |
| Out of file descriptors, ports or buffers on the prober (`tcp`, `http`, `doh`) | send failure |
| Query or request that could not be built or written | send failure |
| `ntp` Kiss-o'-Death (`RATE`, `DENY`, `RSTR` or another code), or a server that says it is unsynchronised | loss, with which as the probe error; see [NTP](#ntp) |
| `stamp` socket refusal (an ICMP port unreachable) | loss for the packets sent so far with no reply, with `connection refused` as the probe error; later packets are still sent; see [STAMP](#stamp) |
| `quic` socket refusal (an ICMP port unreachable) | loss, with `connection refused` as the probe error; see [QUIC](#quic) |
| `irtt` session that never opened | send failure for every probe of the interval |
| A lookup that fails for any reason on a name that never resolved, or that gives no address of the target's family. A name that resolved earlier in this run of the prober keeps being probed at its last address while the resolvers fail, and is no data once the resolvers answer that the record is gone and none of them has it. After a restart nothing is remembered, so a name that does not resolve then is no data | **no data**, reason `no address to send to`; nothing is sent |
| The prober's routing table has no route to the target's address, asked once per interval before any probe is sent | **no data**, reason `no route to the target` |
| `irtt` session that paced fewer packets than asked | not counted at all; the interval is narrower |
| Receive queue overflow on the ICMP socket | interval flagged `dropped replies`; some loss is ours |

**The probe error** says why `tcp`, `http(s)`, `doh`, `dns`, `ntp`, `quic` and `stamp` probes failed at the service. Each
interval keeps the commonest one, like the ICMP error and the send reason. The graph shows it as
a badge beside the plot with a count, the overview row names it under the host, and the target's
page lists it above the figures. It is in the CSV download and the measurements API as
`probe_error`. A probe abandoned by a shutdown or a settings change gets none, since nothing was
learned about the far end. Intervals measured before this release have none, and so do intervals
from an agent older than it, which does not record one.

**No data is neither loss nor a clean interval.** In the two no-data rows the prober could not
ask the target anything, for a reason that lies with its own host, so the interval says nothing
about the target. It is stored as an interval with no probes sent and no replies, flagged `not
sent` with the reason, and drawn as a gap. It applies to every probe type.

The no-route row is decided once per interval, before any probe is sent: the prober asks its
own routing table for a route to the target's address, by connecting a UDP socket of the
family to it, which sends nothing. No route means no data for that interval and nothing is sent.
That is measured, on Linux: with no default route, or the uplink administratively down, that
connect fails with `ENETUNREACH`, and so do ICMP, TCP and UDP sends. With a dead gateway or a
lost carrier the routes stay in place, the sends succeed, nothing answers and the interval is
ordinary loss by timeout. The probes' own errors are not used for this, because they do not
prove it: when this host has a route and a router on the path has none, the UDP connect
succeeds, but a TCP connect fails with the same `ENETUNREACH`. That is loss on the path and
stays loss, as does `EHOSTUNREACH`, flagged `not sent` wherever it was. Any other outcome of the
route check, including any other error, probes the interval as usual.

Badges and how to read them: [Reading graphs](reading-graphs.md).

## ICMP

**Times** the echo request to its reply. Kernel timestamps are used where the kernel provides
them, so the number is the network and not the prober.

- **A router is a bad subject.** A router answers echo requests on its control plane, rate
  limits them and serves them at low priority. Loss or a wide band to a router's own address is
  not forwarding loss. Measure a host behind it, use a [`stamp`](#stamp) target if the router
  runs a STAMP or TWAMP Light reflector (it takes the router's hold time out), or compare with a
  `tcp` or `irtt` target on the same path.
- A middlebox can answer for a dead host. An echo reply says an address answered, not that the
  service is up.
- ICMP and TCP/UDP can be queued differently along a path. If they disagree, believe the one
  that matches your traffic.

Settings: `packet_size`, `dscp`, `timeout_ms`.

## DNS

**Times** one UDP query to the target, which is the resolver being measured, from the write to
the reply. The reply is matched on its ID, and its response code is read; the answer section
is not inspected.

- **The same query goes out every interval**, so a recursive resolver answers from cache after
  the first one. You are measuring the cache, not the resolver's upstream work. To test the
  upstream, query an authoritative server, or a name you control with a short TTL.
- Without `dns_query` the probe asks `.` NS, the smallest question any resolver can answer.
  `dns_rr_type` defaults to `A` for a named query.
- **Only a NOERROR reply is a success.** Any other response code is loss, with the code as the
  probe error, for the reason an HTTP status of 400 or more is: a resolver that answers SERVFAIL
  fast would otherwise look fast and healthy. NXDOMAIN counts too: the probe asks one fixed name,
  and a resolver saying it does not exist is not the answer it is set up to time. Only the four
  bits in the header are read, so an EDNS extended response code is not seen. UDP only; there is
  no TCP fallback.
- **Probers before this release counted a reply of any kind as a success**, SERVFAIL and
  NXDOMAIN included. The rule is the prober's, so it follows the binary that measures: the master
  for `local`, and each agent for its own targets. A `dns` target's loss can rise at the upgrade
  without anything changing on the resolver, and while agents are upgraded one by one the same
  target can show loss from an upgraded agent and none from one that is not. Before upgrading,
  check that each `dns` target's `dns_query` and record type get NOERROR from its resolver (a
  name that does not exist now reads as total loss), and look at loss-based alert rules on `dns`
  targets, which will fire on it. The probe error says which response code it was.
- A resolver going slow is invisible to ICMP.

Settings: `dns_query`, `dns_rr_type`, `probe_port` (default 53), `dscp`, `timeout_ms`.

## DoH

**Times** one DNS query to the target, a DNS-over-HTTPS resolver (RFC 8484), on a fresh
connection: TCP handshake, TLS handshake, the `POST` and the answer. The timer starts where the
`http` probe's does and stops when the complete DNS message has been read. Unlike `https`, the
body is read: here the answer is the body, and it is one small message.

- **Every sample is a cold client, two handshakes included.** A `dns` target is one UDP packet.
  The two types measure different things, so a `doh` band sitting above a `dns` band on the same
  resolver is not a finding until you have subtracted that. Beside a `tcp` target on the same
  port, `doh` shows what the TLS handshake and the query add.
- **What `dns` cannot see.** A resolver can be fast on UDP port 53 while its DoH front end is
  slow, or serves an expired certificate. That is what this type is for.
- **A burst is twenty new TLS connections in a fifth of a second.** That is what the default
  settings send, and a resolver or the load balancer in front of it may limit new connections
  from one address; the loss you then see is the limiter's. For a resolver you do not run, use
  `probe_mode = "spread"` and few probes per interval, as for any third-party target (see
  [Politeness](#politeness-how-much-load-a-target-gets)). This has not been measured against a
  public resolver in burst mode.
- **Loss, in the order it is judged:** a failed connection, a timeout, or a TLS or certificate
  rejection, with which of those as the probe error; an HTTP status other than 200, a redirect
  included, with the status; a 200 that is not a DNS answer to this query (the content type is
  not `application/dns-message`, the body is shorter than a DNS header or longer than 65535
  octets, it is not a response, or its ID is not the one sent), with a probe error that says the
  far end answered, but not what was asked (a captive portal or a wrong path does this); and
  a response code other than NOERROR, with the code, exactly as for [`dns`](#dns). Only a
  NOERROR answer is a sample.
- **The request** is `POST https://<host>:<port><path>` with `Content-Type` and `Accept` set to
  `application/dns-message` and the smokeng `User-Agent`. The path is `http_path`, or
  `/dns-query` when that is unset. The query has ID 0, as RFC 8484 asks of a client. Redirects are
  not followed.
- **HTTP/2 is used where the server offers it.** Resolvers such as Quad9 answer DoH over
  HTTP/1.1 with a 505, so the probe asks for HTTP/2 in the TLS handshake. A server that offers
  nothing else is still measured, over HTTP/1.1.
- **The query is the same one every interval**, as for `dns`: a recursive resolver answers it
  from cache after the first. Without `dns_query` the probe asks `.` NS, and `dns_rr_type`
  defaults to `A` for a named query.
- smokeng resolves the name itself and dials that address; the certificate is verified against
  the target's `host`. See [Internal certificates](#internal-certificates).
- Timed in userspace on both sides, like `https`, and flagged so. No extra series are recorded.

Settings: `probe_port` (default 443), `dns_query`, `dns_rr_type`, `http_path` (default
`/dns-query`), `tls_skip_verify`, `dscp`, `timeout_ms`.

## TCP

**Times** the handshake: `connect()` until the kernel completes it. The connection is then
aborted with a reset, so the prober does not pin ephemeral ports in TIME_WAIT.

- It goes through a queue ICMP does not share, so it catches a router that deprioritises ICMP.
- **A refused connection counts as loss.** The host answered, but the service did not, and the
  service is what a `tcp` target asks about. The probe error tells a refusal from a timeout or a
  reset.
- It measures the handshake, not the service. To ask "does it serve", use `http`.
- `probe_port` has no default. A `tcp` target without it is not measured at all; the log and
  the target's page say so.
- The handshake completes inside the kernel, so the measurement carries the `userspace TX/RX`
  flag. See [Timing accuracy](#timing-accuracy).

Settings: `probe_port` (required), `dscp`, `timeout_ms`.

## HTTP and HTTPS

**Times** a `GET` on a fresh connection, from the start of the request to the **response
headers**: TCP handshake, TLS handshake for `https`, request, and the server's processing.

- **Server think time is in the number.** A slow application looks like a slow network. The
  `phase_wait` series (below) says how much of the time was the wait for the answer; comparing
  with a `tcp` target on the same port also separates the two.
- Timing stops at the headers. The body is not read, so transfer speed does not widen the band.
- There is no keep-alive: every probe includes the handshakes, so every sample is a cold client.
- **Status 400 or higher is loss**, with the status as the probe error. 1xx to 3xx are good
  measurements. A failed connection is loss too, and the probe error says whether it was refused,
  reset, timed out or rejected in TLS.
- **Redirects are not followed.** A 3xx is one round trip to this host and is recorded as such.
- smokeng resolves the name itself and dials that address. The URL, and so virtual hosting and
  certificate verification, use the target's `host`.
- Certificates are verified, and one that cannot be verified reads as total loss. See
  [Internal certificates](#internal-certificates).
- The request carries `User-Agent: smokeng (+https://github.com/timdebruijn/smokeng)`.

Beside the round trip, each successful probe records where its time went, as three series in
microseconds:

- `phase_connect`: from the TCP connect starting to the handshake completing. One round trip to
  the target, and nothing of the service.
- `phase_tls`: from the TLS handshake starting to its end. `https` only; `http` has no such
  series.
- `phase_wait`: from the request being written to the first byte of the response. One round trip
  plus the server's think time.

Only a probe that produced a sample contributes, so the series and the round trip describe the
same requests; a failed probe, or one counted as loss, adds nothing. A phase that could not be
timed for a probe is left out for that probe, never stored as zero: for instance when the
answer was already in before the prober had noted that the request was written, which a busy
prober can do to a very fast answer. A server that sends an interim response (a 1xx) ends
`phase_wait` there, before the final headers the round trip waits for. All three are timed in
userspace, like the sample, so they include the prober's own scheduling. The sample itself is
unchanged. An agent older than this release sends none of them, and the graph then says "not
measured". See [`graph_series`](configuration.md#graph_series) for drawing them.

Settings: `http_path` (default `/`), `probe_port` (default 80, or 443 for `https`),
`tls_skip_verify`, `dscp`, `timeout_ms`.

## irtt

**Times** each packet of one UDP session against an
[`irtt server`](https://github.com/heistp/irtt) at the far end, so it works only where you run
both sides. There is one session per interval; the far end paces the train and reports each
packet.

- Ordinary UDP: it is not subject to the control-plane rate limits of ICMP, and no middlebox
  answers it for the target.
- It honours `probe_mode`. In burst mode `burst_gap_ms` must be above zero, or the target is
  refused.
- Besides the round trip, smokeng stores `ipdv_send`, `ipdv_receive` (inter-packet delay
  variation per direction) and `server_processing`. `graph_series` chooses which are drawn;
  see [Configuration](configuration.md#graph_series).
- **Absolute one-way delay needs synchronised clocks.** It subtracts one machine's wall clock
  from another's, so it measures NTP as much as the network. smokeng does not graph it. IPDV
  compares consecutive packets on one monotonic clock, so the offset cancels and it holds
  without sync.
- `packet_size` sets the irtt packet length. `timeout_ms` is not a per-packet timeout: the
  session ends at the end of the interval plus `timeout_ms`.

Settings: `packet_size`, `probe_port` (default 2112), `dscp`, `timeout_ms`.

### Authenticating to an irtt server

An open irtt server is a UDP reflection and amplification vector, and UDP is spoofable. A server
you expose should require an HMAC key: `irtt server --hmac=<secret>`. It then drops any packet
without a valid HMAC. The HMAC authenticates the packets; it does not encrypt them.

The key is a shared secret, so it is **not** a target setting and never appears in the target
list or the exported TOML. It belongs to the irtt endpoint (`host:port` as written in the
target). There are two places to put it.

**In the web UI or API (master only).** A global admin can generate a key or set one for an
endpoint (`PUT /api/v1/irtt-keys/{endpoint}`, see [API](api.md)). It is stored in the database,
so **a database backup holds your irtt keys**. It applies to the master's own probes within
seconds, without a restart. A generated key is 43 characters; copy it to
`irtt server --hmac=<key>`.

**In a keyfile on the host that runs the probe.** This still works and wins: if an endpoint is
in the keyfile, the key set in the UI for it is ignored and the API refuses to set one. A
remote agent only reads its own keyfile; keys set in the UI are not sent to agents.

```toml
# /var/lib/smokeng/irtt-hmac-keys.toml: mode 0600, deploy from a vault
"resolver.gemeentex.nl:2112" = "the-shared-secret"
"10.30.0.5:2112"             = "another-secret"
```

```bash
smokeng serve --irtt-hmac-keys /var/lib/smokeng/irtt-hmac-keys.toml
```

The endpoint is the target's configured host and port as written in the target, not its
resolved address, so the mapping survives DNS changes. An endpoint with no entry is probed
without HMAC. If its server requires one, the session is refused and recorded as a flagged send
failure: that tells you the key is missing, not that the server is down. The Ansible role
renders the file from `smokeng_irtt_hmac_keys`; keep the values in a vault. A remote agent needs
its own keyfile; see [Remote agents](agents.md).

A key is read the way irtt reads `--hmac`: text starting `0x` is hex (`0xdeadbeef` is four
bytes), anything else is used as is. An empty key, or bad hex after `0x`, is refused.

## NTP

**Read this first: an NTP server rate-limits its clients, and this probe is meant for servers
you operate.** An ntpd with `restrict ... limited` discards a packet that comes within two
seconds of the previous one from the same address, so smokeng's defaults (20 probes 10 ms apart)
would read as loss the limiter made. A target with `probe_type = "ntp"` is therefore refused,
and shown as not measured (on the Targets screen and on the target's page, with the reason),
unless its probes are at least 2 seconds apart: in `spread` mode
`interval_s / pings_per_interval` must be 2 or more, in `burst` mode `burst_gap_ms` must be 2000
or more. The rule is per target: two targets that point at the same server from the same prober,
or two agents on one host, each keep to it and can still trip the server's limiter together. A server with `limited` also enforces an average of one packet per 8 seconds, so
unless the prober is exempted (an ntpd `restrict` line for its address without `limited`), at most `interval_s / 8` probes of an interval get through
and the rest are lost. Do not point it at servers you do not operate: the public pool is not a
measurement target, and an unwelcome client is what a `RATE` or `DENY` is for.

**Times** one NTP client request (RFC 5905, mode 3) to the target, which is a time server, on a
UDP socket of its own so the kernel can stamp it, as for `dns`. The request carries a random
nonce in its Transmit Timestamp, not the prober's clock; a reply is ours when it is at least 48
octets, is a server reply (mode 4) and echoes the nonce as its Origin Timestamp. Anything else
on the socket is ignored and the probe goes on waiting until its timeout.

- **The sample is the network part of the round trip.** The server stamps when it received the
  request (T2) and when it replied (T3). The sample is `(T4 - T1) - (T3 - T2)`: the round trip
  less the time the server held the request, the NTP delay. Both of the server's stamps are on
  one clock, microseconds apart, so no clock needs to be synchronised for this. It is what the
  `irtt` probe stores too.
- **All or nothing per interval.** The hold time is plausible for a probe when it is not
  negative and not longer than its round trip. If it is plausible for every probe of an interval
  that gave a sample, every sample is corrected and the two series below are recorded. If it is
  not for even one, no sample of that interval is corrected, both series are absent, and the log
  says so once per interval. A server that writes one reading as both stamps in every reply of
  an interval gives no hold time either: `server_processing` is absent for it, with nothing in
  the log because it is how that server stamps and not an event, while `clock_offset`, which
  does not depend on it, is recorded. In both cases nothing was taken out, so an absent
  `server_processing` always means that interval's round trips include the server's hold time. A round trip longer than `timeout_ms` is lost, measured before the
  correction.
- **Loss** is no accepted reply within `timeout_ms` (a refusal, when an ICMP port unreachable
  comes back, is named as such), and these replies, which are answers that carry no time:
  - **A Kiss-o'-Death** (stratum 0): the probe error says `RATE`, `DENY`, `RSTR` or another
    kiss code (the code is in the log). The probe does not back off after a `RATE`; it records
    it every time. A limiter drops most of what it refuses and answers only some of it with a
    kiss, so an interval's probe error, which is the commonest one, usually reads timed out
    while the log names the `RATE`. Measured against chrony limiting to one answer in four
    seconds with probes two seconds apart: 20 of 60 answered, every interval's probe error
    timed out, and an `icmp` target to the same host lost nothing.
  - **A server that says it has no time** (leap indicator 3, or stratum 16 or more): the probe
    error says unsynchronised.
- Besides the sample, each probe that gave one records two series, in microseconds:
  `server_processing`, the hold time `T3 - T2`, and `clock_offset`, the server's clock minus the
  prober's, `((T2 - T1) + (T3 - T4)) / 2`. It is signed: positive means the server is ahead. A
  value that does not fit 32 bits (about 35 minutes) is left out for that probe, not clamped, and the
  log says how many of an interval's probes were left out.
  An interval whose probes were all lost has both series present and empty.
- **The offset is relative to the prober's own clock and good to within half the round trip.**
  It assumes both directions take equally long, so a path that is slower one way shifts it by
  half the difference. A prober whose clock is off shifts every server it measures by the same
  amount. It is a way of seeing a server drift, not a replacement for `chronyc` or `ntpq`
  on the server.
- The kernel stamps the prober's send and receive times where the platform allows it (Linux).
  Both are wall-clock times, which the offset needs; elsewhere the userspace clock is used and
  the measurement is flagged `userspace TX/RX`.

Settings: `probe_port` (default 123), `dscp`, `timeout_ms`; `packet_size` does not apply, since
a request is always 48 octets. An agent older than this release is not sent `ntp` targets;
see [Remote agents](agents.md#versions).

## STAMP

**Read this first: this probe has not been measured against a router.** The packet formats are
from RFC 8762. Beside reflectors written for it, it has been measured against one
implementation written elsewhere: Nokia's twampy 1.3.2 as a TWAMP Light responder, where it
read 20.13 ms and 40.30 ms beside `icmp` at 20.04 ms and 40.05 ms, and the same loss. twampy
writes one reading as both of its stamps, so it gives no hold time (see below) and the tenth of
a millisecond it spends on a packet stays in the sample. No router has answered this probe so
far, and none is claimed to work. Try it on one target and compare it with an `icmp` or `tcp`
target on the same path before trusting it.

**What it needs at the far end.** A STAMP Session-Reflector (RFC 8762), or a TWAMP Light
reflector, which RFC 8762 section 4.6 says a STAMP sender can work against. The target's host
is the reflector, and the default port is 862. smokeng is the Session-Sender only: it never
reflects. It speaks the unauthenticated mode; there is no authentication (HMAC) and no setting
for a key.

**Why it exists.** A router answers an echo request on its control plane, rate-limited and at low
priority, which is why [a router is a bad subject](#icmp) for `icmp`. A reflector stamps each
packet when it arrives (T2) and when it leaves (T3), so the time it held the packet can be taken
out.

**Times** one session per interval: packet `i` goes out at the interval's `i`th send time, so
`probe_mode` and `burst_gap_ms` mean what they do for `icmp`, and replies are read until the
interval is closed.

- **One session, one socket per interval.** All the packets of an interval go from one UDP
  socket connected to the reflector: one 5-tuple, with a new source port the next interval. A
  socket per packet would be one session per packet to a reflector that keeps state per
  session, and a router keeps that state in a table with limits.
- **What is sent.** 44 octets: a sequence number counting from 0 in each interval, the send time
  in NTP format, an Error Estimate of `0x0001` (NTP format, multiplier 1; RFC 4656 says a receiver
  should discard a packet whose multiplier is 0), and zeros. The IP TTL (IPv6 hop limit) is
  255, as RFC 5357 says a sender sets it.
- **A reply is ours** when it is at least 36 octets, answers a sequence number of this interval
  that has no reply yet, and repeats the timestamp that packet carried. A STAMP reflector
  replies with 44 octets and a TWAMP Light one with 41 or more; 36 is where the last field
  read here ends, and twampy replies with 38 unless told to pad. Anything else is ignored, and
  a second reply for the same packet too.
- **The sample is the network part of the round trip.** It is `(T4 - T1) - (T3 - T2)`: the round
  trip less the time the reflector held the packet. T3 and T2 are read in the format the reply
  says it uses, NTP (32 bits of seconds, 32 of fraction) or PTPv2 truncated (32 bits of seconds,
  32 of nanoseconds). Both stamps are on the reflector's one clock, so it need not be
  synchronised with anything.
- **All or nothing per interval,** as for [NTP](#ntp). The hold time is plausible for a probe when
  it is not negative and not longer than its round trip, and a reply without usable stamps (zero)
  is not. If it is plausible for every probe of an interval that gave a sample, every sample is
  corrected and `server_processing` is recorded, in microseconds. If it is not for even one, no
  sample of that interval is corrected, the series is absent, and the log says so once per
  interval. A reflector that writes one reading as both stamps in every reply of an interval,
  or whose clock is too coarse to tell arrival from departure, gives no hold time either: there
  is nothing to take out and the series is absent, with nothing in the log because it is how
  that reflector stamps and not an event. One such reply among others is a short hold and is
  kept. In both cases nothing was taken out, so an absent `server_processing` always means
  that interval's round trips include the reflector's hold time. A round trip longer than
  `timeout_ms` is lost, measured before the correction. An interval whose probes were all lost
  has the series present and empty.
- **The correction is as fine as the reflector's stamps.** What is taken out is what the
  reflector says, in the steps its clock has. A reflector that stamps in milliseconds moves a
  sample by up to a millisecond when a packet crosses a tick, and one that stamps in software
  leaves the time between the wire and its stamp in the sample. The Error Estimate a reply
  carries is not read.
- **Loss** is no accepted reply within `timeout_ms`: the interval is closed `timeout_ms` after
  it ends, as for `icmp`. Beside that:
  - **A refusal.** An ICMP port unreachable (or any other ICMP error about a packet sent) comes
    back as an error from the socket, once, from the next read or the next write; it does not
    say which packet drew it. Every packet sent so far that has no reply is recorded as lost with the
    probe error `connection refused` (or `no route to host`), and the interval goes on: later packets are
    still sent. A reply that does arrive for such a packet counts.
  - **A write that returns the pending error.** On Linux the next write returns it and that
    datagram is not sent. The error belongs to earlier packets, so they are recorded as above and
    that packet is written again. It is a send failure, with reason `refused`, only if the error
    comes back on every one of those writes.
  - **Any other failed write** is a send failure for that packet with its reason, as for `dns`.
  - **A socket that cannot be opened or connected** is a send failure for every packet of the
    interval.
- **What it records.** `server_processing` only. There is no clock offset: a router's clock is
  often not synchronised to anything, and the plan is to show the path, not the clock. There is
  no jitter per direction either, because the reflector stamps on its own wall clock, which is
  why [irtt refuses wall-clock jitter](#irtt).
- **Kernel timestamps** are used as for `dns` and `icmp`: receive stamps arrive with each reply and
  transmit stamps come back from the socket, matched to the packet by a counter. After a write on
  the socket has failed, the counter cannot be trusted, so the later packets of that interval
  use the userspace stamp and the measurement is flagged `userspace TX`. Where the platform has no
  kernel stamps the userspace clock is used and flagged.
- **A reflector is not an amplifier here.** An unauthenticated reflector sends back packets the
  size of those it receives, so this probe gains nothing by spoofing. Who may use a reflector is
  still the operator's access list: allow the prober's address.
- **The reply has to come from the address that was asked.** The socket is connected to the
  target's address and port, and the kernel hands it nothing from anywhere else. A reflector
  that answers from another of its addresses (a loopback, the egress interface) reads as 100%
  loss with no reason, exactly like one that is not there. Point the target at the address the
  reflector answers from.

**Left out.** Authentication (HMAC); packets larger than 44 octets, which need the Extra Padding
TLV of RFC 8972; loss per direction; jitter per direction; and the forward hop count that the
Session-Sender TTL in a reply carries.

Settings: `probe_port` (default 862), `dscp`, `timeout_ms`; `packet_size` does not apply, since
a packet is always 44 octets. Whether a burst is fine depends on the reflector, and has not been
measured against a router: one that polices test packets drops the tail of a burst, and that
reads as loss on the path. If `stamp` loses packets that `icmp` to the same host does not,
[look at where in the send order they fell](cli.md#diag-loss-pattern) and try
`probe_mode = "spread"`. An agent older than this release is not sent `stamp` targets; see
[Remote agents](agents.md#versions).

## Path discovery

Path discovery is not a probe type. It runs beside whatever the target's `probe_type` is, every
`trace_interval_s` seconds (default 300, `0` is off), and answers one question: did the path
change when the smoke changed?

- **What it sends.** One ICMP echo per TTL, from 1 up to 30 hops, on a socket of its own. It
  waits up to 2 seconds per hop (this is not `timeout_ms`) and stops when the destination
  answers with an echo reply. It is ICMP even for an `https` target, so a path that filters
  ICMP ends in stars.
- **What is stored.** The hop list as text: addresses separated by commas, with `*` for a hop
  that did not answer. Per-hop latency is not measured.
- **When it is stored.** Only when the hop list differs from the last stored one. A path-change
  mark on the graph therefore means *the hop list differed*, not *the route changed*.
- **False marks.** One lost time-exceeded reply turns an address into `*` and makes a mark.
  Load balancing (ECMP) that sends consecutive echoes through different routers can do the same
  without any routing change. Many routers rate-limit time-exceeded replies. Be suspicious of
  a lone mark; look for it to repeat or to persist.
- **Linux only**, on the master's prober and on remote agents alike; each vantage point records
  its own path. Elsewhere no path is recorded, rather than a wrong one. An agent needs a master
  of v0.26.0 or later to send them.
- `dscp` and `packet_size` do not apply.

## QUIC

**Read this first: this probe does not make a QUIC connection.** It sends one packet and times
the server's refusal to speak the version in it. It shows that a QUIC stack answers on the port
and how long the path takes. It does not show that a handshake, the certificate or HTTP/3 works,
and a server that answers Version Negotiation and then refuses every handshake reads as healthy.
Use [`https`](#http-and-https) for the service and `quic` for the path to its UDP port.

**What it needs at the far end.** A QUIC server that answers Version Negotiation, on the port it
listens on (UDP 443 for HTTP/3). Nothing is installed or enabled for it, and the answer costs
the server no cryptography. RFC 9000 section 5.2.2 says a server SHOULD answer a version it does
not know this way and MAY limit how many such answers it sends. **A server, or something in
front of it, that does not answer or that limits them reads here as loss on a healthy service.**
Three stacks were measured (below); try it on one target beside `tcp` or `https` before trusting
it on another.

**Times** one round trip, on a UDP socket of its own so the kernel can stamp it, as for `dns`
and `ntp`. The packet is exactly 1200 octets, because RFC 9000 section 5.2.2 has a server drop
a smaller packet of a version it does not support: a long header (first octet `0xc0`) with a
version of the reserved pattern `0x?a?a?a?a` (RFC 9000 section 15, so never a real version), a
random 8-octet Destination Connection ID, a random 8-octet Source Connection ID, then zeros. The
IDs and the version are new for every probe, from the system's random source.

- **A reply is ours** when it is a long header packet with version 0 (Version Negotiation,
  RFC 9000 section 17.2.1), its Destination Connection ID is our Source Connection ID and its
  Source Connection ID is our Destination Connection ID (the server swaps them, RFC 8999
  section 6), and it lists at least one version, in whole 4-octet entries, none of them the one
  we sent (RFC 9000 section 6.2: a client discards one that does). Anything else is ignored and
  the probe goes on waiting until its timeout; a connected socket limits who may write to us,
  not what they write.
- **The sample is the round trip, with the server's own handling in it.** Nothing is taken
  out: a Version Negotiation reply needs no cryptography, but a QUIC server runs in userspace,
  and the time it takes to be scheduled, read the packet and answer is part of the sample and
  cannot be told apart from the path. Against one server on a quiet machine that was 0.03 ms
  (below); a loaded server will show more. There is no hold time and no extra series.
- **Loss** is no accepted reply within `timeout_ms`. An ICMP port unreachable (nothing
  listening on the port) is loss with the probe error `connection refused`, not a send failure;
  a failed write is a send failure with its reason, as for `ntp`.
- **What it tells you that `tcp` on 443 does not.** UDP 443 can be queued, rate limited and
  filtered differently from TCP 443. The two side by side show whether the path treats them
  alike ([Choosing a probe](choosing-a-probe.md)).

**Why not a handshake.** A prototype on 2026-12-02 timed "first Initial out, first server
packet in" through a QUIC library. Against www.google.com, where the path was 8 ms, it read
about 96 ms; a Version Negotiation round trip beside it read 8.27 ms and a TCP connect 9.2 ms.
It depended on whether the ClientHello fitted one datagram or went in two, and under 10% loss a
retransmitted Initial read as a 1020 ms sample instead of as loss. The Version Negotiation round
trip read 8.42 ms to cloudflare.com and 8.27 ms to www.google.com beside TCP connects of 9.1 and
9.2 ms; in that prototype run 40 of 40 were answered, by a `golang.org/x/net/quic` server,
Cloudflare and Google, with replies of 27, 27 and 35 octets.

**Measured** with the finished probe on Linux, behind a router with `netem` delay, against a `golang.org/x/net/quic`
server, with `icmp` to the same address as the reference: `quic` read 20.08 ms and 40.06 ms
beside `icmp` at 20.05 ms and 40.04 ms, with the same spread within an interval (0.06 ms beside
0.05 ms), and a `tcp` target to the same host 20.23 ms and 40.15 ms. With 10% loss one way it
lost 11 of 100 where `icmp` lost 9. A burst of twenty packets 10 ms apart was answered 120 of
120. To cloudflare.com and www.google.com, 110 of 110 each were answered, at 8.3 to 8.7 ms
beside `tcp` targets at 6.6 to 7.8 ms. Every interval carried kernel stamps in both directions.

**Load.** 1200 octets out and a few tens back per probe. The reply is smaller than the request,
so the probe amplifies nothing. A default burst is twenty packets of 1200 octets, 10 ms apart,
each from a new source port. **For a server you do not run, use `probe_mode = "spread"`:** a
server may limit Version Negotiation (above), and a burst is where a limit bites. Unlike `ntp`
the prober does not refuse a short step, because no limit has been measured to set it by.

**What the far end may make of this packet.** None of this has been measured:

- To a firewall or an intrusion detection system it is unsolicited QUIC of an unknown version
  to port 443, from a new source port each time. A firewall that inspects QUIC, or a DDoS
  mitigation service, may drop it or count it as a flood.
- Each probe is a new UDP flow, so a burst is twenty new entries in every stateful firewall
  and NAT on the path, as for `dns` and `ntp`.
- A load balancer that routes by connection ID sees a random one it cannot decode, and may
  send the packet to any backend or drop it.

Each of these reads as loss. The reason to run `quic` beside `tcp` is to see UDP 443 treated
differently; the probe's own packet can be what is treated differently.

**Not measured.** QUIC stacks other than the three named above; whether a server limits Version
Negotiation under a burst, which would read as loss on the path; IPv6.

Settings: `probe_port` (default 443), `dscp`, `timeout_ms`; `packet_size` does not apply, since
a packet is always 1200 octets, and neither do the TLS settings, since there is no TLS. An
agent older than this release is not sent `quic` targets; see
[Remote agents](agents.md#versions).

## Which settings apply

| Setting | Applies to | Notes |
| --- | --- | --- |
| `packet_size` | `icmp`, `irtt` | Payload bytes for `icmp`, packet length for `irtt`; 12 to 9000 on write |
| `dscp` | `icmp`, `dns`, `tcp`, `http`, `https`, `irtt`, `ntp`, `doh`, `stamp`, `quic` | Not path discovery. **Admin only** to set |
| `timeout_ms` | all | Per probe for `dns`, `tcp`, `http`, `https`, `doh`, `ntp`, `quic`. For `icmp`, `irtt` and `stamp`, an interval is closed `timeout_ms` after it ends |

`dscp` marks the prober's traffic on the network it runs on, so only a global admin can set it:
a user with an edit grant on a subtree is refused (`internal/api/targets.go`). `retention_s` is
admin-only for the same reason. Use `dscp` to measure one traffic class: the same host as two
targets, with `dscp = 46` and `0`, shows whether the network treats them differently.

## Privileges

- **ICMP and path discovery** need unprivileged ping sockets. The one sysctl covers IPv4 and
  IPv6:

  Setup, with the recommended service-gid-only range, is in
  [Getting started](getting-started.md). The wide range (`0 2147483647`) lets every local user
  open ICMP sockets.

  Without it, `icmp` falls back to a raw socket if the process may open one (root or
  `CAP_NET_RAW`), flagged `raw socket`. Path discovery has no fallback: without the sysctl no
  path is recorded.
- `dns`, `ntp`, `stamp`, `quic`, `tcp`, `http`, `https`, `doh` and `irtt` use ordinary UDP and TCP sockets and need no
  privilege. `stamp` sets the IP TTL of its packets to 255, which needs none either.

## Dual stack and what a name resolves to

IPv4 and IPv6 are separate series, on purpose: they take different paths and fail
independently. A target with `address_family = "both"` is measured over each, as two series, and a
host with no route for one family, or a name with no record of it, shows that family as no data
while the other is measured normally. A hostname resolves **one address per family**. `v4` takes an A record, `v6` an
AAAA record (`internal/probe/dnscache/dnscache.go`).

- The first matching record in the answer is the one measured. smokeng honours the record's TTL
  with a floor of 30 seconds and a ceiling of 24 hours, and refreshes in the background.
- **A multi-A, anycast or CDN name measures one endpoint**: the one DNS put first at that
  moment. It can change when the TTL expires and the answer comes back in another order. The
  graph describes that endpoint, not the service as a whole. To watch several, create one
  target per address with a literal IP.
- A literal IP bypasses DNS.
- Names are resolved with the resolvers in `/etc/resolv.conf` of the probing host.

## No source address or interface

There is no setting for the source address or the interface. Probes leave by whatever route the
OS picks. On a multihomed host, pin them from outside smokeng: run the prober in a network
namespace, or use a policy rule (`ip rule`) on the prober's UID.

## Politeness: how much load a target gets

The load on one target is `pings_per_interval / interval_s` probes per second, and twice that for
a target with `address_family = "both"`: each family is probed on its own, at the same host, and
the limits below count both. The defaults, 20
per 60 s, are one probe every three seconds. smokeng refuses configuration above 100 probes per
second or 500 000 bytes per second for one target, and above 5000 probes per second in total
([Limits](configuration.md#limits)).

The two modes spend that load differently:

| Mode | Packets go out | It answers |
| --- | --- | --- |
| `burst` | `pings_per_interval` packets, `burst_gap_ms` apart (default 10 ms) | How is the network *at one moment*? |
| `spread` | evenly across the whole interval | How is the network *over the interval*? |

- **Burst puts N packets within N x `burst_gap_ms`**: 20 at 10 ms is 200 ms. Many routers and
  hosts rate-limit ICMP, and a burst trips that limit, so the loss you see can be produced by
  the burst. If loss looks like a limit, switch the target to `spread` and compare.
- Use `burst` for the SmokePing-style picture of a path and for your own equipment. Use `spread`
  for third-party and public targets, or anything that rate-limits.
- A burst must fit in its interval: `pings_per_interval x burst_gap_ms` must be less than
  `interval_s x 1000`.

## Rate limiting, and burst or spread

A target, its CPE or a router's control plane may rate-limit the ICMP it answers: it replies to
the first probes of a burst and drops the rest. On a graph that reads as loss. DNS resolvers with
response rate limiting behave the same way.

`probe_mode = "burst"`, the default, is what exposes this and also what triggers it: 20 probes
10 ms apart arrive faster than a limiter lets through. `spread` sends the same probes across the
interval and usually stays under the limit. The price is that the interval no longer measures the
path at one instant. smokeng does not change the mode by itself; you do, per target.

smokeng marks intervals whose loss sits at fixed send positions with the `positional loss` badge,
and `smokeng diag loss-pattern` shows the evidence. The badge says the loss does not fit loss that
falls where it happens to, not what causes it. It does not touch the loss figures. Alert rules on
`loss` read such intervals as loss-free by default, which a setting turns off: see
[Alerting](alerting.md#loss-at-fixed-send-positions). What the detection needs and cannot see:
[Troubleshooting](troubleshooting.md#loss-on-a-graph-that-might-be-rate-limiting).

## Internal certificates

Most `https` and `doh` targets worth watching are internal, and an internal certificate is signed by a CA
the host does not trust. There are two ways out. They are not equivalent.

**Trust the CA.** Verification stays on.

```bash
smokeng serve --tls-ca-file /etc/ssl/certs/gemeentex-root.pem
```

The flag takes a comma-separated list and each file may hold several certificates. They are
added to the system roots rather than replacing them. A file that parses to no certificate is
an error.

A file may hold **only** certificates. A master hands every file to its agents, so a bundle
with a private key appended is refused at startup, with the block type named and none of its
contents. What agents receive is the certificates, parsed and encoded again, never the file as
it was written.

It is a flag and not a target setting because a CA belongs to the deployment, not to one
measurement.

**Remote agents get these CAs from the master**, delivered with their assignments, so a
rotation reaches every agent within a poll. They apply to `https` and `doh` probes only, never to an
agent's own connection to its master. An agent can add its own with `--tls-ca-file` or refuse
the master's with `--no-remote-cas`; see [Remote agents](agents.md).

**Or turn verification off for one target.**

```toml
[targets."Klanten/GemeenteX/oud-apparaat"]
host = "10.20.0.9"
address_family = "v4"
probe_type = "https"
tls_skip_verify = true
```

It is inheritable, so it can cover a subtree; avoid that. A measurement taken this way says
that something answered on the port, not that it was the service the target names. The target's
page and the graph show it. There is no instance-wide switch.

## Timing accuracy

`icmp`, `dns`, `ntp`, `stamp` and `quic` are kernel-timestamped, so what they report is the network and not the
network plus whatever delayed the prober. `tcp`, `http`, `https`, `doh` and `irtt` are timed around a
userspace call and carry the `userspace TX/RX` flag on every measurement. A band widened by a
busy prober must never be readable as a slow service.

Under heavy load the userspace-timed `tcp` band widened about thirteenfold while the
kernel-timed `icmp` and `dns` did not move (`ntp`, `stamp` and `quic` are stamped the same way as `dns`); the numbers are in [DESIGN.md](../DESIGN.md). If this
matters for your `tcp` and `http` targets, run the prober as its own process; see
[Operations](operations.md).

`tcp`, `http`, `https` and `doh` cannot be stamped by the kernel: the handshake completes inside the
kernel and userspace only sees the call return.
