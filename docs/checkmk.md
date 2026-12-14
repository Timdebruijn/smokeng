# Checkmk

The Checkmk package gives an existing Checkmk site one service per smokeng series: `smokeng /Home/gateway`,
with the state smokeng decided and the round trip and loss as metrics. It reads
[`GET /api/v1/status`](api.md#status-stable). The one thing it can change in smokeng, if you set it up, is
an acknowledgement: [acknowledge a service in Checkmk](#acknowledgements) and smokeng acknowledges the
alerts firing on that series.

- **State** is smokeng's: it follows the alert rules, so tune thresholds in smokeng, not in Checkmk.
- **Summary** is smokeng's one-line text; the service details list the probe type, agent, when the
  last interval started, every firing alert (acknowledged and silenced marked) and a link to the target.
- **Metrics:** median, p95 and spread as seconds, loss as a percentage, each present only when smokeng
  could compute it. There is a graph "smokeng round trip" and a loss perfometer.

## Requirements

- Checkmk **2.5 or later**, Community (formerly Raw) and the commercial editions.
- smokeng v0.38.0 or later (it has `/api/v1/status` and API tokens), and a Checkmk site that can reach it over HTTP(S).
  Passing acknowledgements on needs v0.39.0 or later.

## Install

Download `smokeng-checkmk-<version>.mkp` from the release page; it is listed in `SHA256SUMS`.

Community (formerly Raw), as the site user:

```sh
mkp add smokeng-checkmk-<version>.mkp
mkp enable smokeng
```

Commercial editions can do the same, or use Setup > Extension packages > Upload package. The agent needs
no extra Python packages; it runs with the site's own Python.

## Connect it

1. In smokeng, open the **Access** tab and create an API token (an admin does this). Give it the
   `status` capability and a scope: the whole tree, or one target and everything under it. A token is
   a viewer of its scope and nothing more, so Checkmk sees only that part. Copy the token, it is shown once.
   An instance on loopback without OIDC needs no token.
2. In Checkmk, add a host that stands for smokeng (for example `smokeng`). Set its **IP address family**
   to "No IP" and **Checkmk agent / API integrations** to "Configured API integrations, no Checkmk agent".
   Under Setup > Agents > Other integrations, create a rule **smokeng latency monitor** for that host:
   - **smokeng URL**: `https://smokeng.example.org`.
   - **API token**: pick it from the password store or enter it; the token is passed as a password store
     reference and is not on the command line or in the process list.
   - **Verify the TLS certificate**: on by default. Turn it off only for a self-signed test instance.
   - **Timeout**: 10 seconds by default.
   - **Piggyback**: see below.
3. Run service discovery on that host and activate the changes.

## Piggyback

By default every service lands on the host that has the rule. With **Piggyback** the services land on
other Checkmk hosts, one per target:

- **By the target's host**: the series' `host` (the address or name smokeng probes) names the Checkmk host.
- **By target name**: the last part of the path (`/Home/gateway` is `gateway`).

The Checkmk host has to exist under that name; give it "No API integrations, no Checkmk agent" and
piggyback data "Always use and expect piggyback data" if smokeng is all it gets. If your names differ, use the rule
"Host name translation for piggybacked hosts" to map them. A series whose host is empty
stays on the host with the rule.

## What the states mean

`ok`, `warning`, `critical` map to OK, WARN, CRIT. `unknown` is UNKNOWN, with the reason in the details
(`not_measured`, `no_data`, `stale`, `no_probes_sent`). The order smokeng decides in is in
[the API reference](api.md#status-stable). An acknowledged alert still counts there.

The item is the series name, so **anything that changes the name creates a new service**: renaming or moving
the target, giving it a second agent (the name gains ` @agent`), switching it to both address families (it gains
` v4` / ` v6`), or giving the token another scope (names are relative to the scope). The old service goes
UNKNOWN ("Item not found in monitoring data") and loses its history; run discovery and remove it.

## Acknowledgements

With a notification rule, acknowledging a smokeng service in Checkmk acknowledges the alerts firing on
that series in smokeng, recorded as `<token name>: <Checkmk user>`. It goes one way only: an acknowledgement
made in smokeng does not reach Checkmk, and removing one in Checkmk does not clear it in smokeng.

1. Give the token the `ack` capability as well as `status` (Access tab; `ack` is not ticked by default),
   or create a second token with `ack` alone. Name it after the tool, for example `checkmk`: the name is
   what smokeng shows as the acknowledger.
2. After upgrading the package, open the service discovery of each host with smokeng services, choose
   **Accept all** and activate the changes. That gives each service the label `smokeng/key`, which says
   which series it is; notifications only see it once the changes are active. Discovery that only adds new
   services (`cmk -I`) leaves the labels of existing ones as they were.
3. Under Setup > Events > Notifications, add a rule:
   - **Notification method**: "smokeng: pass acknowledgements on", with the smokeng URL, the token
     (from the password store), TLS verification and a timeout. Use `https://`: over `http://` the token
     travels in clear text.
   - **Contact selection**: one user with notifications enabled, for example yourself. The method runs
     once per contact, so with several it sends the same acknowledgement several times; smokeng keeps
     the first.
   - **Conditions**: check type `smokeng`, and as service event type only "Acknowledgement of problem".
     The method ignores every other notification, so a wider rule does no harm, but it does no good either.
     With more than one smokeng reporting to the site, make a rule per smokeng and limit each to its hosts:
     the label holds smokeng's own ids, which mean nothing to another smokeng.

The method exits as Checkmk expects: done; try again later (smokeng unreachable, timing out, busy or
answering 5xx); or give up (any other refusal, a redirect, an answer that is not smokeng's, an unreadable
token, or a service without the `smokeng/key` label). Its line in `var/log/notify.log` says which.

## Troubleshooting

Run the agent the way the site does, on the Checkmk server as the site user:

```sh
cmk -d smokeng          # the raw output of the special agent for this host
cmk -vv --detect-plugins=smokeng smokeng
```

- `agent_smokeng: token rejected (HTTP 401)`: the token is wrong, expired, revoked, or lacks the `status`
  capability. smokeng answers all of these alike; its log says which.
- `unsupported status schema`: smokeng is newer than the package. Install the package from the same release.
- `cannot reach ...`: URL, firewall, TLS verification or the timeout. Try `curl -m8 -H "Authorization: Bearer ..."`
  against `/api/v1/status` from the Checkmk server.
- Services missing after discovery: the section is only read from the host with the rule (or the piggyback
  host); check the piggyback host exists in Checkmk.
- An acknowledgement does not reach smokeng: look for `smokeng:` in `var/log/notify.log`. "has no smokeng/key
  label" means discovery has not been accepted since the upgrade; "HTTP 401" a token without `ack`;
  "HTTP 404" a series outside the token's scope or gone, a smokeng older than v0.39.0, or a label from
  before the target was recreated (Accept all in the discovery refreshes it).
