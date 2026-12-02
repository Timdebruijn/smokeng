# Choosing a probe

For a network engineer who has something to watch and has to pick probe types for it. It
answers: which types go on this thing, and what does each tell you that the others cannot?

[Probes](probes.md) is the reference for what each type times and when it misleads. This page
works from the other side: from the thing you watch to the types. One type rarely says enough.
Two types on the same host, as sibling targets, show where the difference lies.

## What you are watching

| You watch | Put on it | The pair shows |
| --- | --- | --- |
| A host you do not control | [`icmp`](probes.md#icmp) and [`tcp`](probes.md#tcp) on a port it serves, `probe_mode = "spread"` | Whether the path treats ICMP differently from TCP. A service that is slow while ICMP is clean |
| A router | [`icmp`](probes.md#icmp), [`stamp`](probes.md#stamp) if it runs a reflector, and [`tcp`](probes.md#tcp) or [`irtt`](probes.md#irtt) on the same path | The router's control plane (`icmp`) against the path with the router's hold time taken out (`stamp`) |
| A link with your software at both ends | [`irtt`](probes.md#irtt) and [`icmp`](probes.md#icmp) | Jitter per direction and the far end's hold time (`irtt`), against the plain round trip |
| A resolver | [`dns`](probes.md#dns) on UDP 53 and [`doh`](probes.md#doh) on its DoH front end | A resolver fast on UDP 53 and slow, or broken, behind HTTPS |
| A web service | [`tcp`](probes.md#tcp) and [`https`](probes.md#http-and-https), and [`quic`](probes.md#quic) if it serves HTTP/3 | The handshake (the path) against the request to the response headers (the path plus the service), and whether the path treats UDP 443 differently from TCP 443 |
| A time server | [`ntp`](probes.md#ntp) and [`icmp`](probes.md#icmp) | The server's hold time and clock offset, and whether loss is the server's rate limiter or the path |
| A TCP service that is not HTTP | [`tcp`](probes.md#tcp) and [`icmp`](probes.md#icmp) | The host answering against the service answering |

Use `address_family = "both"` on a name to get IPv4 and IPv6 as two series. A name that
resolves to several addresses is measured at one of them, whichever DNS put first; see
[Dual stack](probes.md#dual-stack-and-what-a-name-resolves-to).

## Two types on one target

Siblings under one group, same `host`, different `probe_type`. Each is its own series, so
they share a time axis and you read the difference by eye, or with the median overlay
([Compare](reading-graphs.md#compare)). Each costs its own load (see
[Politeness](probes.md#politeness-how-much-load-a-target-gets)).

**`icmp` beside `tcp`.** ICMP and TCP can be queued differently along a path
([ICMP](probes.md#icmp)). If `icmp` is clean and `tcp` is not, something on the path treats
the two differently, and the reference says to believe the one that matches your traffic. The
other way round, `tcp` is clean and `icmp` is lossy: a router or a host that rate-limits
echo. A refused connection counts as loss for `tcp`, so a closed port reads as loss, not as a
fast answer.

**`dns` beside `doh`.** A `dns` sample is one UDP packet. A `doh` sample is a cold client: TCP
handshake, TLS handshake, the `POST` and the answer. So a `doh` band above a `dns` band is not
a finding until you have subtracted that. Put a `tcp` target on the DoH port too, and `doh`
minus `tcp` is what the TLS handshake and the query add. What `dns` cannot see is a DoH front
end that is slow or serves an expired certificate while UDP 53 is fast.

**`tcp` beside `https`, with the phase series.** An `https` sample includes the server's
think time. The phase plots ([Phase plots](reading-graphs.md#phase-plots-for-http-and-https))
split it: `phase_connect` is one round trip to the target and nothing of the service,
`phase_tls` is the TLS handshake, `phase_wait` is one round trip plus the server's think time.
A slow application shows in wait and leaves connect flat. A slow path moves both. Medians do
not add up, so the three plots will not sum to the round trip.

**`icmp` beside `stamp` on a router.** A router answers echo on its control plane, rate
limited and at low priority. A STAMP or TWAMP Light reflector stamps each packet when it
arrives and when it leaves, and smokeng takes that hold time out of the sample. If `icmp` is
wide and `stamp` is not, the width is the router's handling of echo and not the path. The
hold time has its own plot ([Hold time plot](reading-graphs.md#hold-time-plot-for-stamp)).
This has not been measured against a router; see [Limits](#limits-to-know-before-trusting-it).

**`tcp` beside `quic` on 443.** Both sample the path to the service, over different
transports. UDP 443 is queued, rate limited and filtered differently from TCP 443, so a `quic`
band that is wider or lossier than the `tcp` one beside it is the path treating UDP 443
differently, or a QUIC stack that is slow to answer. `quic` times one Version Negotiation round
trip, with no handshake, certificate or HTTP/3 in it ([QUIC](probes.md#quic)), so it cannot say
that HTTP/3 works; put `https` on the same host for the service.

**`ntp` beside `icmp`.** `ntp` reports the round trip less the server's hold time, plus
`server_processing` and `clock_offset`
([Clock offset plot](reading-graphs.md#clock-offset-plot-for-ntp)).
The reference measured a chrony server limiting to one answer in four seconds: 20 of 60
probes answered, and an `icmp` target to the same host lost nothing. A loss on `ntp` that
`icmp` does not share points at the server's limiter. The offset is good to within half the
round trip and is relative to the prober's own clock; it does not replace `chronyc` or `ntpq`.

## Worked examples

One group per case. A node with `host` and `address_family` is a target; one with neither is a
group ([The target tree](configuration.md#the-target-tree)). Addresses are documentation
addresses.

```toml
# A host you do not control: spread, because a third party may rate-limit a burst.
[targets."Third-party/host"]
title = "A host we do not control"
probe_mode = "spread"                # inherited by both targets below
pings_per_interval = 10

[targets."Third-party/host/icmp"]
host = "203.0.113.10"                # echo, kernel-timestamped
address_family = "v4"

[targets."Third-party/host/tcp"]
host = "203.0.113.10"                # same host, a port it serves
address_family = "v4"
probe_type = "tcp"
probe_port = 443

# A router: its control plane against its reflector against the path.
[targets."Edge/router"]
title = "Edge router"

[targets."Edge/router/icmp"]
host = "192.0.2.1"                   # control plane, rate limited
address_family = "v4"

[targets."Edge/router/stamp"]
host = "192.0.2.1"                   # must be the address the reflector answers from
address_family = "v4"
probe_type = "stamp"                 # port 862 unless probe_port says otherwise
probe_mode = "spread"                # a burst may be policed; not measured

[targets."Edge/router/tcp"]
host = "192.0.2.1"                   # a port the router listens on
address_family = "v4"
probe_type = "tcp"
probe_port = 22

# A web service that serves HTTP/3: TCP 443 against UDP 443.
[targets."Web/shop/tcp"]
host = "198.51.100.20"
address_family = "v4"
probe_type = "tcp"
probe_port = 443

[targets."Web/shop/quic"]
host = "198.51.100.20"
address_family = "v4"
probe_type = "quic"                  # port 443 unless probe_port says otherwise

# A link with irtt server at the far end.
[targets."Links/site-b"]
title = "Link to site B"

[targets."Links/site-b/irtt"]
host = "198.51.100.20"               # jitter per direction, the far end's hold time
address_family = "v4"
probe_type = "irtt"
probe_mode = "burst"
burst_gap_ms = 10                    # irtt in burst mode needs a gap above zero

[targets."Links/site-b/icmp"]
host = "198.51.100.20"               # the plain round trip beside it
address_family = "v4"

# A resolver and its DoH front end.
[targets."Resolver/internal"]
title = "Internal resolver"
dns_query = "example.com"            # both types ask this, inherited
dns_rr_type = "A"

[targets."Resolver/internal/dns"]
host = "192.0.2.53"                  # one UDP packet to port 53
address_family = "v4"
probe_type = "dns"

[targets."Resolver/internal/doh"]
host = "doh.example.net"             # a cold client: two handshakes per sample
address_family = "v4"
probe_type = "doh"
http_path = "/dns-query"
probe_mode = "spread"
pings_per_interval = 5

[targets."Resolver/internal/doh-tcp"]
host = "doh.example.net"             # doh minus this is what TLS and the query add
address_family = "v4"
probe_type = "tcp"
probe_port = 443

# A web service.
[targets."Web/portal"]
title = "Portal"

[targets."Web/portal/tcp"]
host = "www.example.com"             # the handshake: the path
address_family = "v4"
probe_type = "tcp"
probe_port = 443

[targets."Web/portal/https"]
host = "www.example.com"             # the request, with phase_connect, phase_tls, phase_wait
address_family = "v4"
probe_type = "https"
http_path = "/health"

# A time server you operate.
[targets."Time/ntp1"]
title = "Time server"
probe_mode = "spread"
interval_s = 60
pings_per_interval = 10              # 60 / 10 = 6 s apart; ntp needs 2 s or more

[targets."Time/ntp1/ntp"]
host = "192.0.2.123"                 # hold time and clock offset
address_family = "v4"
probe_type = "ntp"

[targets."Time/ntp1/icmp"]
host = "192.0.2.123"                 # tells the limiter from the path
address_family = "v4"

# A TCP service that is not HTTP.
[targets."Services/database"]
title = "Database"

[targets."Services/database/tcp"]
host = "2001:db8::5432"              # a refused connection counts as loss
address_family = "v6"
probe_type = "tcp"
probe_port = 5432

[targets."Services/database/icmp"]
host = "2001:db8::5432"              # the host, apart from the service
address_family = "v6"
```

## What each needs at the far end, and what it costs it

**Nothing beyond what is already there:** `icmp`, `tcp`, `http`, `https`, `dns`, and `doh`
against a resolver that already offers DoH.

**Something you run, or the device must offer:**

- `irtt` needs an `irtt server` at the far end ([irtt](probes.md#irtt)). An exposed server
  should require an HMAC key.
- `stamp` needs a STAMP Session-Reflector or a TWAMP Light reflector, default port 862, with
  the prober's address allowed ([STAMP](probes.md#stamp)). smokeng is the sender only, in the
  unauthenticated mode.
- `quic` needs a QUIC server that answers Version Negotiation, default port 443, and nothing
  else. A server should answer and may limit how often; one that does not reads as loss
  ([QUIC](probes.md#quic)).
- `ntp` is meant for time servers you operate ([NTP](probes.md#ntp)). The public pool is not a
  measurement target.

**Load.**

- A `quic` sample is 1200 octets out and a few tens back, so it amplifies nothing; a default burst
  is twenty packets of 1200 octets.
- Every `https` and `doh` sample is a new connection with its handshakes, and there is no
  keep-alive. A burst of `doh` at the default settings is twenty new TLS connections in a fifth
  of a second, which a resolver or its load balancer may limit.
- `ntp` is refused unless its probes are at least 2 s apart (`spread`: `interval_s /
  pings_per_interval` of 2 or more; `burst`: `burst_gap_ms` of 2000 or more). A server with
  `limited` also takes an average of one packet per 8 seconds, so unless the prober is
  exempted at most `interval_s / 8` probes of an interval get through.
- A burst of `icmp` may trip a rate limiter, and the loss is then the limiter's. For third-party
  targets use `spread` ([Politeness](probes.md#politeness-how-much-load-a-target-gets)).

## What is kernel-timestamped and what is not

`icmp`, `dns`, `ntp`, `stamp` and `quic` are timestamped by the kernel on Linux. `tcp`, `http`,
`https`, `doh` and `irtt` are timed around a userspace call and carry the `userspace TX/RX`
flag on every measurement ([Timing accuracy](probes.md#timing-accuracy)). So when you put a
kernel-stamped type beside a userspace one, a wider userspace band is not automatically the
network: a busy prober widens it. The reference measured `tcp` about thirteenfold wider under
heavy load while `icmp` and `dns` did not move. Read the badge row first
([Quality badges](reading-graphs.md#quality-badges)).

## Limits to know before trusting it

- `stamp` has been measured against twampy as a TWAMP Light responder, and against no router
  ([STAMP](probes.md#stamp)). Try it on one target beside `icmp` or `tcp` first.
- `quic` shows that a QUIC stack answers Version Negotiation and how long the path takes. It
  does not show that a handshake, the certificate or HTTP/3 works: a server that answers and
  then refuses every handshake reads as healthy. It has been measured against
  `golang.org/x/net/quic`, Cloudflare and Google, and not against other QUIC stacks, nor over
  IPv6. Whether a server limits Version Negotiation under a burst is not known
  ([QUIC](probes.md#quic)).
- A reflector that answers from another address than the one asked reads as 100% loss with no
  reason. Point the target at the address the reflector answers from.
- A burst against a router's reflector may be policed, and that reads as loss on the path. If
  `stamp` loses what `icmp` does not, use [`smokeng diag loss-pattern`](cli.md#diag-loss-pattern)
  and try `probe_mode = "spread"`.
- `doh` in burst mode against a public resolver has not been measured. Use `spread` and few
  probes for a resolver you do not run.
- An agent older than the master is not sent the newer types (`ntp`, `doh`, `stamp`, `quic`) and is
  shown as unable to measure them ([Remote agents](agents.md#versions)).
- An `http` or `https` target stores three to four times what an `icmp` target does, because
  of the phase series ([DESIGN.md section 3.5](../DESIGN.md#35-storage-size-honestly)).
