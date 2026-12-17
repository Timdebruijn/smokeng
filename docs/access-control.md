# Access control

For admins deciding who may see or edit which part of the tree. Sign-in itself is in
[Authentication](authentication.md).

smokeng has three roles and one way of scoping them.

| Role | Where it comes from | What it permits |
| --- | --- | --- |
| `admin` | The identity provider, via `--oidc-admin-value` | Everything, everywhere |
| `editor` | A grant | Read and write inside one subtree, minus the exceptions under [What a grant never confers](#what-a-grant-never-confers) |
| `viewer` | A grant, or `--default-role` | Read inside one subtree, or everywhere |

`admin` is global and is not grantable. Everything else is a **grant**.

## Grants

A grant gives an OIDC group a role on a target node and everything beneath it —
the same inheritance every other setting on the tree uses.

```toml
[[grants]]
group = "gemeente-x-beheer"
path  = "Klanten/GemeenteX"
role  = "viewer"

[[grants]]
group = "noc"
path  = "Klanten"
role  = "editor"
```

Or in the UI under **Access**, as an admin.

On the **Targets** screen an editor gets edit controls on the nodes their grant covers: adding,
changing and deleting targets there. A node they can see but not change, under a `viewer` grant
or `--default-role viewer`, stays read-only, and its panel says so. The settings a grant never
confers (`dscp` and `retention_s`, below) stay disabled on their own nodes too, with a note saying
why, and TOML import and export are not offered. The topmost node of a scoped view is shown as
the root, so it cannot be renamed or deleted from the UI: telling it apart from the real root
would tell them there is something above it. The header still shows `viewer`: that is the
global role, and a grant does not change it.

Grants are keyed on **groups**, never on individuals. One person is a group of
one in your provider. Group membership is read from the same claim as
`--oidc-admin-claim`, with the same rules (an array, or a comma-separated string; a
space is part of a name; see [Authentication](authentication.md)). The `group` in a grant
must equal what that claim contains, which is a GUID on Entra. Membership is fixed at
login. Authorisation lives here, next to the tree it applies to, rather than in a
provider-specific claim you would have to go and read during an incident.

## API tokens

A monitoring tool that polls smokeng uses an [API token](api.md#api-tokens), not a grant. A token
is scoped like a grant, to one node and its subtree or to the whole tree, but it is always a
viewer, it is not tied to a person, and it works only on the integration routes. The one thing
it may change is the acknowledgement of a firing alert in its scope, and only with the `ack`
capability. It never confers anything listed under
[What a grant never confers](#what-a-grant-never-confers).

A global admin manages tokens on the Access tab, under the grants: a name, a scope (the whole tree
or one node), the capabilities `status` and `ack` (only `status` is ticked by default) and an
optional expiry date, which works to the end of that day. The token is shown once, when it is
created; the list afterwards shows only its last four characters, when it was last used and, if
it has passed its expiry, that it has expired.

## Isolation is total

A scoped user's subtree is presented as though it were the whole installation.
They do not see what is above it or beside it — not the nodes, not the names,
not the fact that there are any. A municipality does not learn that other
municipalities are customers.

Concretely:

- Paths are rendered relative to their grant. Someone granted
  `Klanten/GemeenteX` sees `/GemeenteX` and `/GemeenteX/gw`.
- A parent they cannot see is not named in the response. That holds for every
  place a path or a name appears: a setting's source, a firing alert, an
  availability report. Each is rendered as the caller sees it. No scoped read
  route names anything above their grant, beside it, or measuring something else.
- Every list is filtered: targets, alert rules, firing alerts, agents.
- An id works the same way. For every route that takes a target, rule or silence
  id, one belonging to someone else is answered exactly as one that does not
  exist, status and body, so trying numbers tells a caller nothing. Agent ids are
  global and are not part of that; what an agent id reveals is its name, which is
  shown only for agents in the caller's scope.
- A target outside their scope is answered as **absent**, not forbidden.
  "You may not read that" would confirm there is something to read.

### Settings inherited from outside

A node inherits from ancestors a scoped user may not know exist. Such a value is
reported with its source as `outside`: the effective value, honestly labelled,
with no path. Naming the ancestor would disclose a node they should not know
about; withholding the value would show them a number they cannot account for.

So a scoped user sees "interval 60s, inherited from outside your scope" and can
override it on their own node, which is exactly what they need to know.

## What a grant never confers

However wide the subtree, a grant does not reach:

- **Agents and enrolment tokens.** Agents are global infrastructure. A scoped
  user sees the *names* and liveness of the agents that measure targets they can
  see — otherwise "from ams-01" on their own graph is unreadable — and no public
  keys, no tokens, and no evidence that other agents exist.

  An editor may set a target's `agents` to those same agents and no others: the set the
  agent picker offers. An agent sitting in another customer's network is a vantage point
  into it, and naming one is not something a grant on a subtree should allow. Naming any
  other is refused with a message that does not say whether the agent exists, and that
  lists none. A global admin may name any enrolled agent, and is told which exist when
  they get one wrong. Changing a node's title is not refused because of an agent the node
  already carries: the list is checked when a request sets it.
- **`dscp` and `retention_s`**, on any node. `dscp` marks the prober's traffic on the
  operator's network, and a positive `retention_s` deletes history. Their effect leaves the
  subtree, so an editor who sets either gets a 403 naming the setting.
- **irtt HMAC keys.** A key belongs to an irtt server (`host:port`), not to a node, so
  targets in different subtrees that measure the same server share it, and whoever holds it
  can use that server. Setting, reading and removing one, through `/api/v1/irtt-keys` or the
  key panel on the Targets screen, is global admin; an editor of an irtt target does not see
  the panel. A key from the `--irtt-hmac-keys` file is not returned by the API to anyone.
- **The root defaults.**
- **`/metrics`**, which counts and names things across the whole installation.
- **`config import` and `config export`**, which are declarative over the entire
  tree and cannot express a partial apply.

Those are all global admin.

## Turning it on

Adding a grant changes nothing by itself. What an authenticated user holding no
grant may do is a separate, explicit setting:

```bash
smokeng serve --default-role viewer   # the default: everyone authenticated reads everything
smokeng serve --default-role none     # only grants confer access
```

It is deliberately a setting rather than a consequence. A security change that
happens as a side effect of unrelated configuration is a change nobody
reviewed — so you write your grants first, check them, and then flip
`--default-role` to `none` when you mean to.

The corollary is worth stating plainly, because it is the step people miss:
**while `--default-role` is `viewer`, a grant restricts nothing.** Every
authenticated user already reads the whole tree, and a grant can only add to
that. Someone granted `viewer` on one subtree still sees every other subtree,
because they see it as a default-role viewer, not as a grantee. The Access page
says so in place while that is the case. In the Ansible role this is
`smokeng_default_role`.

## Grants in TOML

Grants round-trip through `config export` and `config import` like the rest of
the tree, so they can live in Git.

They are more declarative than targets are, in one specific way: **a grant
absent from the file is removed**, with no `--prune` to ask for it. A target is
disabled rather than deleted because its measurements are the product and
destroying them would be the damaging act. A grant holds no data, and for
authorisation the damaging direction is the other one — leaving access in place
that the file no longer says should exist.

The exception: a file with **no `grants` key at all** leaves grants untouched.
Otherwise importing a targets-only file would silently revoke everyone.

## Auditing

`GET /api/v1/grants` lists every grant with the path it applies to. There is no
separate audit log; the grant table is the record of who may see what, and it is
exportable, diffable and reviewable as text.
