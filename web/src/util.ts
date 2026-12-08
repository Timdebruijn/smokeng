// Small functions with a rule worth testing, kept free of React so a test can
// load them with nothing but Node.
import { fmtDateTime } from './format.ts'
import { icmpErrorName, probeErrorName, sendReasonLabel, type Target } from './api.ts'

/**
 * The smallest and largest of the numbers in values, or null if there are none.
 * Not a number is not a value and is skipped, where Math.min would make the
 * whole answer NaN.
 *
 * Math.min(...xs) is not an option for data: each element becomes an argument,
 * and the engine throws a RangeError past about 125,000, which a golden
 * reference can exceed. Rendering threw, and the whole page went blank.
 */
export function minMax(values: ArrayLike<number>): { lo: number; hi: number } | null {
  let lo = Infinity
  let hi = -Infinity
  let any = false
  for (let i = 0; i < values.length; i++) {
    const v = values[i]
    if (v !== v) continue // NaN
    any = true
    if (v < lo) lo = v
    if (v > hi) hi = v
  }
  return any ? { lo, hi } : null
}

/**
 * One CSV cell. A number is written as itself, and as nothing at all if it is
 * not finite. Text is quoted, with a leading apostrophe where it starts with a
 * character a spreadsheet reads as the start of a formula (= + - @, tab,
 * return): a target name is whatever an editor typed, and a formula can run a
 * command or send the sheet's contents somewhere.
 */
export function csvCell(v: string | number): string {
  if (typeof v === 'number') return Number.isFinite(v) ? String(v) : ''
  const safe = /^[=+\-@\t\r]/.test(v) ? `'${v}` : v
  return `"${safe.replace(/"/g, '""')}"`
}

// How often the live screens refresh. One value, so "live" means the same thing
// on Overview as on Graphs.
export const REFRESH_MS = 10_000

const REPO_URL = 'https://github.com/Timdebruijn/smokeng'

/**
 * Where the guide to reading a plot lives. A release links to the guide as it
 * was at that tag, so the page matches the screen; a build that is not a
 * release (dev, a commit hash, v0.35.0-3-gabc) has no tag to point at, so it
 * links to main.
 */
export function guideURL(version?: string): string {
  const tag = /^v?(\d+\.\d+\.\d+)$/.exec(version ?? '')
  return `${REPO_URL}/blob/${tag ? `v${tag[1]}` : 'main'}/docs/reading-graphs.md`
}

export const RANGES: { label: string; seconds: number }[] = [
  { label: '15m', seconds: 900 },
  { label: '1h', seconds: 3600 },
  { label: '6h', seconds: 21600 },
  { label: '24h', seconds: 86400 },
  { label: '7d', seconds: 7 * 86400 },
  { label: '30d', seconds: 30 * 86400 },
]

/**
 * What the overview can honestly say about its figures. "Nothing measured"
 * (no targets, or every series read fine and sent nothing) is not "nothing
 * shown" (the family filter emptied the list) and not "nothing learned" (every
 * read failed); each needs its own words, and none may read as a clean result.
 */
export function overviewState(
  targets: number,
  shown: { sent: number; failed: boolean }[],
): 'unmeasured' | 'hidden' | 'unread' | 'measured' {
  if (targets === 0) return 'unmeasured'
  if (shown.length === 0) return 'hidden'
  if (shown.every((r) => r.failed)) return 'unread'
  return shown.some((r) => r.sent > 0) ? 'measured' : 'unmeasured'
}

/**
 * What a row says when its window holds no interval at all: a target added a
 * moment ago reports after its first interval, and a blank row says nothing. The
 * frontend does not know a target's age (Target has no creation time), so the
 * sentence has to be true of an old target whose agent died as well.
 */
export function noDataNote(intervalS: number): string {
  const every = intervalS > 0 ? ` (${rangeWords(intervalS)})` : ''
  return `no measurements in the last hour; a target that was just added reports after its first interval${every}`
}

/**
 * 21600 -> "6 hours": the spoken form of a window's length, exact to the
 * second. A RANGES button comes out as one unit; a window reached by zooming
 * out says every unit it has: 4440 -> "1 hour 14 minutes".
 */
export function rangeWords(seconds: number): string {
  let rest = Math.round(seconds)
  const parts: string[] = []
  for (const [size, unit] of [[86400, 'day'], [3600, 'hour'], [60, 'minute'], [1, 'second']] as const) {
    const n = Math.floor(rest / size)
    rest -= n * size
    if (n) parts.push(`${n} ${unit}${n === 1 ? '' : 's'}`)
  }
  return parts.join(' ') || '0 seconds'
}

/**
 * How often a trailing window of `rangeS` seconds refreshes: every REFRESH_MS,
 * or about once per pixel column of a 1000-pixel plot if that is longer. A month
 * moves by one column in 43 minutes, and redrawing it every ten seconds would
 * only re-read the same month.
 */
export function refreshMs(rangeS: number): number {
  // One column of a thousand is rangeS/1000 seconds, which is rangeS milliseconds.
  return Math.max(REFRESH_MS, rangeS)
}

/**
 * The window twice as wide around the same centre. One that would reach past
 * `now` becomes a trailing window of that width instead (rangeS), so zooming
 * out of the present keeps it live rather than freezing it.
 */
export function zoomOut(from: number, to: number, now: number): { from: number; to: number } | { rangeS: number } {
  const span = to - from
  const centre = from + span / 2
  if (centre + span >= now) return { rangeS: 2 * span }
  return { from: Math.floor(centre - span), to: Math.ceil(centre + span) }
}

/**
 * The window halved around `centre`, slid back inside [from, to] at either edge.
 * Never narrower than MIN_ZOOM_S, the least a brush drag can pick. Null when the
 * window is already that narrow: there is nothing to zoom in to.
 */
export const MIN_ZOOM_S = 5
export function zoomIn(from: number, to: number, centre: number): { from: number; to: number } | null {
  const span = Math.max(MIN_ZOOM_S, Math.floor((to - from) / 2))
  if (span >= to - from) return null
  const lo = Math.floor(Math.min(Math.max(centre - span / 2, from), to - span))
  return { from: lo, to: lo + span }
}

/** Unix seconds as the value of a datetime-local input, in local time. */
export function toLocalInput(unixSeconds: number): string {
  const d = new Date(unixSeconds * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}

/** A datetime-local value (local time) as unix seconds, or null if it is not one. */
export function fromLocalInput(value: string): number | null {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(value)) return null
  const ms = new Date(value).getTime()
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : null
}

/**
 * Depth-first, indented order, so a tree reads as a tree even where it is
 * drawn as a flat list or a <select>.
 */
export function orderedTargets(targets: Target[]): { target: Target; depth: number }[] {
  const children = new Map<number | null, Target[]>()
  for (const t of targets) {
    const list = children.get(t.parent_id) ?? []
    list.push(t)
    children.set(t.parent_id, list)
  }
  for (const list of children.values()) {
    list.sort((a, b) => a.sort_order - b.sort_order || a.name.localeCompare(b.name))
  }
  const out: { target: Target; depth: number }[] = []
  const walk = (parent: number | null, depth: number) => {
    for (const t of children.get(parent) ?? []) {
      out.push({ target: t, depth })
      walk(t.id, depth + 1)
    }
  }
  walk(null, 0)
  return out
}

/** The items by group, in tree order (groups by first appearance), headed by
 *  their parent path, "Top level" directly under the root. `grouped` is false
 *  when everything sits at the top level, so the page can stay flat. */
export function graphGroups(items: Target[], tree: Target[]): { grouped: boolean; groups: { label: string; items: Target[] }[] } {
  const rank = new Map(orderedTargets(tree).map((o, i) => [o.target.id, i]))
  const sorted = [...items].sort((a, b) => (rank.get(a.id) ?? 0) - (rank.get(b.id) ?? 0))
  const by = groupBy(sorted, (t) => groupOfPath(t.path))
  return { grouped: by.some((g) => g.key !== ''), groups: by.map((g) => ({ label: g.key || 'Top level', items: g.items })) }
}

export type Family = 'v4' | 'v6'

/** What the header's family filter can say: one family, or both. */
export type FamilyChoice = Family | 'both'

/**
 * A stored or typed choice as a choice. Anything else, including nothing at
 * all, is "both": a filter that hid series because of a garbled value would be
 * a page that silently shows less than is measured.
 */
export function parseFamilyChoice(raw: string | null | undefined): FamilyChoice {
  return raw === 'v4' || raw === 'v6' ? raw : 'both'
}

/**
 * The families a target is drawn in, one entry per series family: `v4` then
 * `v6` for a target measured over both, and a single unset entry for any other,
 * whose one series needs no family on the wire or on screen.
 */
export function seriesFamilies(t: Target): (Family | undefined)[] {
  return t.address_family === 'both' ? ['v4', 'v6'] : [undefined]
}

/**
 * Whether the filter lets a series of this target through. A series without a
 * family belongs to the one family of a single-family target (v6 only for
 * `v6`), or, when it stands for a `both` target as a whole, to both of them.
 */
export function showsFamily(choice: FamilyChoice, t: Target, family?: Family): boolean {
  if (choice === 'both') return true
  if (family) return family === choice
  if (t.address_family === 'both') return true
  return (t.address_family === 'v6' ? 'v6' : 'v4') === choice
}

/** The families of `t` that the filter lets through; see seriesFamilies. */
export function shownFamilies(t: Target, choice: FamilyChoice): (Family | undefined)[] {
  return seriesFamilies(t).filter((f) => showsFamily(choice, t, f))
}

/** What identifies one series on screen: React keys and legend keys. */
export function seriesKey(targetId: number, agentId: number | null, family?: Family): string {
  return `${targetId}-${agentId ?? 'unresolved'}${family ? `-${family}` : ''}`
}

/**
 * One target seen from one agent, in one family. `agentId` is null when the
 * target's configured agent name(s) name nobody enrolled: there is no series to
 * draw, and that absence is itself the thing to show.
 */
export interface PlotSeries {
  target: Target
  agentId: number | null
  /** The agent to attribute the series to, or the unresolved names verbatim. */
  agentName?: string
  /** Set only for a target measured over both families. */
  family?: Family
}

/** The series the filter lets through. */
export function filterByFamily(series: PlotSeries[], choice: FamilyChoice): PlotSeries[] {
  return series.filter((s) => showsFamily(choice, s.target, s.family))
}

/**
 * One series per (target, agent, family): the same target seen from two vantage
 * points is two different measurements, and averaging them would destroy the
 * very thing that makes a second vantage point worth having. The same goes for
 * the two families of a target measured over both: a host that answers over v4
 * and not over v6 is the finding.
 *
 * No fallback to the local agent. Querying agent 0 for a target assigned to
 * someone else attributes one vantage point's measurements to another, and it
 * made a target nobody measures look measured. The server counts these in
 * smokeng_targets_unmeasured; the screen should agree with it. Dropping the
 * target instead would only move the lie: a missing plot reads as "not
 * selected", and the misconfiguration that nothing measures this target is
 * precisely what the operator needs to see. So it keeps its place, with no
 * agent and a reason, and once: it is the same absence in either family.
 */
export function resolveSeries(t: Target, byName: Map<string, number>, sep = ' '): PlotSeries[] {
  const names = (t.settings.agents.effective || 'local').split(/\s+/).filter(Boolean)
  const resolved = names
    .map((n) => ({ name: n, id: byName.get(n) }))
    .filter((a): a is { name: string; id: number } => a.id !== undefined)
  if (resolved.length === 0) return [{ target: t, agentId: null, agentName: names.join(sep) }]
  return resolved.flatMap((a) =>
    seriesFamilies(t).map((family) => ({
      target: t,
      agentId: a.id,
      agentName: resolved.length > 1 ? a.name : undefined,
      family,
    })),
  )
}

export type ScreenName = 'overview' | 'graphs' | 'targets' | 'alerts' | 'agents' | 'access' | 'detail' | 'signin'

/** The document title of a screen. Detail is named after its target; until that
 *  is loaded it says "Target" rather than a title that would be wrong. */
export function screenTitle(screen: ScreenName, detailName?: string | null): string {
  const name =
    screen === 'detail' ? detailName || 'Target' : screen === 'signin' ? 'Sign in' : screen[0].toUpperCase() + screen.slice(1)
  return `${name} - smokeng`
}

/** Which screen is shown; detailId is set on the detail screen only. */
export type Route = { view: Exclude<ScreenName, 'signin'>; detailId: number | null }

/** The screens of the tab bar, in its order. Access is for admins only. */
export const TABS = ['overview', 'graphs', 'targets', 'alerts', 'agents', 'access'] as const

/** The screen a query string names: ?target=12 is that target's detail screen,
 *  ?view=graphs a tab. Anything else is the overview, so a stale or mistyped
 *  link still lands somewhere. */
export function parseRoute(search: string): Route {
  const p = new URLSearchParams(search)
  const id = Number(p.get('target'))
  if (Number.isSafeInteger(id) && id > 0) return { view: 'detail', detailId: id }
  return { view: TABS.find((t) => t === p.get('view')) ?? 'overview', detailId: null }
}

/** The inverse of parseRoute. The overview is the bare path. */
export function routeSearch(r: Route): string {
  if (r.detailId !== null) return `?target=${r.detailId}`
  return r.view === 'overview' ? '' : `?view=${r.view}`
}

/** Whether a click on a link is for the page to handle. With a modifier key, or
 *  from a button other than the primary one, the browser's own behaviour is
 *  what was asked for: a new tab or window, a download. */
export function isPlainClick(e: { button: number; metaKey: boolean; ctrlKey: boolean; shiftKey: boolean; altKey: boolean }): boolean {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey
}

/** The trailing window a screen starts with, and the one the URL leaves out. */
export const DEFAULT_RANGE_S = 3600

export type Zoom = { from: number; to: number }

/** Sets or removes parameters and keeps every other one as it is. Commas stay
 *  readable, so a hide list reads ?hide=3,7. */
function setParams(search: string, changes: Record<string, string | null>): string {
  const p = new URLSearchParams(search)
  for (const [k, v] of Object.entries(changes)) {
    if (v === null) p.delete(k)
    else p.set(k, v)
  }
  const s = p.toString().replaceAll('%2C', ',')
  return s ? `?${s}` : ''
}

function positiveInt(v: string | null): number | null {
  if (v === null || !/^\d+$/.test(v)) return null
  const n = Number(v)
  return Number.isSafeInteger(n) && n > 0 ? n : null
}

/** The time window a query string names: ?range=900 is a trailing window of
 *  that many seconds, ?from=…&to=… (epoch seconds) a fixed one. Anything
 *  invalid is ignored, as in parseRoute, and the default window is shown. */
export function parseWindow(search: string): { rangeS: number; zoom: Zoom | null } {
  const p = new URLSearchParams(search)
  const rangeS = positiveInt(p.get('range')) ?? DEFAULT_RANGE_S
  const from = positiveInt(p.get('from'))
  const to = positiveInt(p.get('to'))
  return { rangeS, zoom: from !== null && to !== null && from < to ? { from, to } : null }
}

/** The inverse of parseWindow, applied to the current search: defaults are
 *  left out and other parameters stay. range is kept beside from and to, so
 *  that resetting the zoom goes back to it. A trailing window never writes
 *  from and to: they move on every refresh. */
export function windowSearch(search: string, w: { rangeS: number; zoom: Zoom | null }): string {
  return setParams(search, {
    range: w.rangeS === DEFAULT_RANGE_S ? null : String(w.rangeS),
    from: w.zoom ? String(w.zoom.from) : null,
    to: w.zoom ? String(w.zoom.to) : null,
  })
}

/** The log scale of the plots on a screen: on unless ?log=0. Graphs and a
 *  detail screen read it the same way, so a link can say "linear" on either. */
export function parseLog(search: string): boolean {
  return new URLSearchParams(search).get('log') !== '0'
}

/** The inverse of parseLog, with the same rules as windowSearch. */
export function logSearch(search: string, log: boolean): string {
  return setParams(search, { log: log ? null : '0' })
}

/** What the Graphs screen shows besides the window: the log scale (see
 *  parseLog), compare (?compare=1) and the targets unticked in the list (?hide=3,7). */
export function parseGraphsChoices(search: string): { log: boolean; compare: boolean; hidden: number[] } {
  const p = new URLSearchParams(search)
  const hidden = (p.get('hide') ?? '').split(',').map(positiveInt).filter((n) => n !== null)
  return { log: parseLog(search), compare: p.get('compare') === '1', hidden }
}

/** The inverse of parseGraphsChoices, with the same rules as windowSearch. */
export function graphsChoicesSearch(search: string, c: { log: boolean; compare: boolean; hidden: number[] }): string {
  return setParams(logSearch(search, c.log), {
    compare: c.compare ? '1' : null,
    hide: c.hidden.length ? c.hidden.join(',') : null,
  })
}

/**
 * The search string for a change of screen. A detail screen opened from a plot
 * shows the window and the log scale that plot showed. Graphs comes back as it was left, from
 * `graphsMemory`, when there is one. Every other screen is the bare route.
 */
export function nextSearch(current: string, from: Route, to: Route, graphsMemory: string | null): string {
  if (to.detailId !== null) {
    const carries = from.view === 'graphs' || from.view === 'detail'
    return carries ? logSearch(windowSearch(routeSearch(to), parseWindow(current)), parseLog(current)) : routeSearch(to)
  }
  if (to.view === 'graphs' && graphsMemory !== null) return graphsMemory
  return routeSearch(to)
}

/**
 * Pooled over the whole window, from the samples themselves. With no replies
 * every quantile would otherwise read as 0 — not "unknown", but a specific,
 * wrong number that looks exactly like a suspiciously fast link — so the
 * latency figures are null then. Loss is still known (it is the whole story).
 */
export function summarise(s: {
  values: Uint32Array
  sent: Float64Array
  received: Float64Array
  flags: Uint8Array
}) {
  const all = s.values.toSorted()
  const q = (p: number) =>
    all.length ? all[Math.min(all.length - 1, Math.floor(p * all.length))] : null
  let sent = 0
  let received = 0
  let flags = 0
  for (let i = 0; i < s.sent.length; i++) {
    sent += s.sent[i]
    received += s.received[i]
    flags |= s.flags[i]
  }
  const p5 = q(0.05)
  const p95 = q(0.95)
  return {
    median: q(0.5),
    p95,
    spread: p5 === null || p95 === null ? null : p95 - p5,
    loss: sent > 0 ? 100 * (1 - received / sent) : 0,
    // Kept alongside loss: loss alone cannot tell "nothing sent" from "sent and
    // lost".
    sent,
    received,
    flags,
  }
}

/**
 * What identifies one firing alert. A target measured over both families can
 * fire one rule twice, so the family is part of the key: without it two rows
 * collide and an action on one reads as an action on the other.
 */
export function alertKey(a: {
  rule_id: number
  target_id: number
  agent_id: number
  family: string
}): string {
  return `${a.rule_id}/${a.target_id}/${a.agent_id}/${a.family}`
}

/** "local · v4": the vantage point and family as text, either part optional. */
export function seriesLabel(agent: string | undefined, family: string | undefined): string {
  return [agent, family].filter((x) => x).join(' · ')
}

/**
 * A label as what follows a name, " · local · v4", and nothing at all when
 * there is no label, so that a row never ends in a separator with nothing
 * after it.
 */
export function afterName(label: string | undefined): string {
  return label ? ` · ${label}` : ''
}

/** What a control that opens a target's detail screen is called: its visible path, plus what it does. */
export const openTargetName = (path: string) => `Open ${path}`

/** "loss on /Production/web, local · v4": one alert, named for a control that acts on it. */
export function alertName(a: { rule: string; target: string; agent?: string; family?: string }): string {
  const series = seriesLabel(a.agent, a.family)
  return `${a.rule} on ${a.target}${series ? `, ${series}` : ''}`
}

/** store.FlagUserspaceTX | store.FlagUserspaceRX. */
const USERSPACE_FLAGS = 0b11

/**
 * The flags that count against how cleanly a series was measured: all of them,
 * less the userspace pair on a probe type that carries it on every interval
 * with a reply.
 * tcp, http(s), doh and irtt are timed around a userspace call or handed a duration,
 * so the pair is how they work, and a dot that can never be green says
 * nothing. icmp, dns, ntp, stamp and quic are stamped by the kernel: there the pair means
 * that failed, and it counts.
 */
export function countedFlags(flags: number, probeType: unknown): number {
  return ['tcp', 'http', 'https', 'doh', 'irtt'].includes(String(probeType)) ? flags & ~USERSPACE_FLAGS : flags
}

/**
 * What a firing row adds when the value it shows no longer breaks its rule, or
 * null. The value is the last interval the server evaluated; an alert clears
 * only after `clear_intervals` of them in a row fail the condition, so until
 * then it is still firing beside a figure that is fine. Said only for the
 * metrics that are a plain comparison: a shape or bimodality rule judges the
 * value against a baseline, which this screen does not have.
 */
export function clearingNote(
  rule: { metric: string; op: '>' | '<'; threshold: number; clear_intervals: number } | undefined,
  value: number,
): string | null {
  if (!rule || !['loss', 'median', 'p95', 'spread'].includes(rule.metric)) return null
  if (rule.op === '>' ? value > rule.threshold : value < rule.threshold) return null
  const n = rule.clear_intervals
  return `back within the rule; clears after ${n} ${n === 1 ? 'interval' : 'intervals'} like this in a row`
}

/** Alerts that still need attention: neither acknowledged nor silenced. */
export function countUnacked(alerts: { acked?: boolean; silenced?: boolean }[]): number {
  return alerts.filter((a) => !a.acked && !a.silenced).length
}

/**
 * What to say when the unacknowledged firing count is polled. `prev` is null
 * before the first poll. Only a rise is news: a fall is the user's own
 * acknowledge or an alert clearing, and an unchanged count is the 30 s poll
 * repeating itself. The first poll counts as a rise from zero, because the bell
 * button's name changes after the page was read and nothing else would tell
 * someone who just opened the page that alerts are firing.
 */
export function firingAnnouncement(prev: number | null, now: number): string | null {
  if (now <= (prev ?? 0)) return null
  return now === 1 ? '1 alert firing' : `${now} alerts firing`
}

// mayChange says whether a field on a node takes edits from this caller, the
// way the server decides it: write access comes per node from a grant, and a
// setting whose effect leaves the subtree stays with a global admin on every
// node. The global role in /api/v1/me cannot stand in for the first half: it is
// viewer for an editor of one subtree.
export function mayChange(target: Pick<Target, 'writable'>, isAdmin: boolean, adminOnly = false): boolean {
  return target.writable && (isAdmin || !adminOnly)
}

/**
 * Where a node can be moved to, in tree order: every node except itself and
 * everything beneath it (a node under its own descendant is a cycle), and
 * except where the caller may not write, because the server holds a move to a
 * write on both ends. The current parent stays in the list even when it is not
 * writable, so the select can show where the node is. Depth is left to the
 * server, which knows the limit and counts the whole subtree.
 */
export function moveTargets(targets: Target[], node: Target): Target[] {
  const below = new Set<number>([node.id])
  // orderedTargets lists a parent before its children, so one pass finds them all.
  const ordered = orderedTargets(targets)
  for (const { target } of ordered) if (target.parent_id !== null && below.has(target.parent_id)) below.add(target.id)
  return ordered
    .map((o) => o.target)
    .filter((t) => !below.has(t.id) && (t.writable || t.id === node.parent_id))
}

/** The group a target is listed under: its path minus the last segment, '' for the top level. */
export function groupOfPath(path: string): string {
  return path.split('/').filter(Boolean).slice(0, -1).join('/')
}

/** Splits items into groups by key, keeping the order given (first appearance). */
export function groupBy<T>(items: T[], key: (t: T) => string): { key: string; items: T[] }[] {
  const groups = new Map<string, T[]>()
  for (const t of items) {
    const k = key(t)
    const list = groups.get(k)
    if (list) list.push(t)
    else groups.set(k, [t])
  }
  return [...groups].map(([key, items]) => ({ key, items }))
}

/** Splits rows into groups by their target's parent, keeping the order given (first appearance). */
export function groupRows<T extends { target: { path: string } }>(rows: T[]): { path: string; rows: T[] }[] {
  return groupBy(rows, (r) => groupOfPath(r.target.path)).map((g) => ({ path: g.key, rows: g.items }))
}

export type RowStatus = 'nodata' | 'ok' | 'flagged' | 'loss'

/** How a row is coloured: nothing sent, loss, quality flags, or fine. */
export function rowStatus(r: { sent: number; loss: number }, flagged: number): RowStatus {
  return r.sent === 0 ? 'nodata' : r.loss > 0 ? 'loss' : flagged !== 0 ? 'flagged' : 'ok'
}

export const STATUS_COLOR: Record<RowStatus, string> = { nodata: 'var(--dim)', loss: 'var(--bad)', flagged: 'var(--warn)', ok: 'var(--good)' }

/**
 * What a status dot says in words, for the state rowStatus decided. Every
 * screen that draws the dot (Overview, a target's page, a plot's head on
 * Graphs, the unenrolled card) takes its word from here and its colour from
 * STATUS_COLOR; the shape follows from the colour (styles.css, .dot).
 */
export const STATUS_LABEL: Record<RowStatus, string> = { nodata: 'no data', loss: 'loss', flagged: 'flagged', ok: 'clean' }

/**
 * The status of the rows a plot shows, over its own window: the same four
 * states as the overview row, from the same rowStatus. Not the overview's
 * window (its last hour), on purpose: the mark describes what the plot shows.
 */
export function seriesStatus(s: { sent: ArrayLike<number>; received: ArrayLike<number>; flags: ArrayLike<number> }, probeType: unknown): RowStatus {
  let sent = 0
  let received = 0
  let flags = 0
  for (let i = 0; i < s.sent.length; i++) {
    sent += s.sent[i]
    received += s.received[i]
    flags |= s.flags[i]
  }
  return rowStatus({ sent, loss: sent - received }, countedFlags(flags, probeType))
}

const STATUS_RANK: RowStatus[] = ['nodata', 'ok', 'flagged', 'loss']

/** The worst of several statuses: no data < ok < flagged < loss. */
export function worstStatus(statuses: RowStatus[]): RowStatus {
  return statuses.reduce<RowStatus>((a, s) => (STATUS_RANK.indexOf(s) > STATUS_RANK.indexOf(a) ? s : a), 'nodata')
}

/**
 * Measurement-quality flags (store.Flag* in Go). A measurement is only worth
 * as much as the conditions it was taken under, so anything that weakens it
 * is surfaced next to the plot instead of being left to be inferred.
 */
/** store.FlagICMPError: the plot names each ICMP error rather than this bit alone. */
export const FLAG_ICMP_ERROR = 1 << 4

/** store.FlagSendFailed: probes that never went out. */
export const FLAG_SEND_FAILED = 1 << 6

export const QUALITY_FLAGS: { bit: number; label: string; title: string }[] = [
  { bit: 1 << 0, label: 'userspace TX', title: 'Send timestamps taken in userspace; scheduler jitter widens the smoke.' },
  { bit: 1 << 1, label: 'userspace RX', title: 'Receive timestamps taken in userspace; scheduler jitter widens the smoke.' },
  { bit: 1 << 2, label: 'raw socket', title: 'Unprivileged datagram ICMP was unavailable; running on raw sockets.' },
  {
    bit: 1 << 3,
    label: 'dropped replies',
    title: 'The receive queue overflowed: some loss shown here is ours, not the network’s.',
  },
  {
    bit: 1 << 5,
    label: 'clock step',
    title: 'The wall clock jumped during these intervals; affected RTTs are unreliable.',
  },
  {
    bit: 1 << 7,
    label: 'cut short',
    title:
      'This interval was finalized before its window closed — a restart or a settings change. Probes still in flight were abandoned rather than counted as lost, so its loss figure is not comparable with a whole interval.',
  },
  {
    bit: 1 << 6,
    label: 'not sent',
    // Deliberately generic. The reason badges beside the graph carry the
    // detail, and they now cover cases this title used to exclude: a far end
    // refusing the traffic, which arrives as a local error, and this prober's
    // own deadline expiring, where nothing was asked of the target at all.
    // Worded so it also reads right in a list away from those badges.
    title: 'These probes never went out, and count as lost. The reason badges on the graph say why — and whether the cause was here or at the far end.',
  },
  {
    bit: FLAG_ICMP_ERROR,
    label: 'ICMP errors',
    title: 'Probes were refused with an ICMP error rather than going unanswered.',
  },
]

/** The quality flags in an OR of flags that count against this probe type (countedFlags). */
export function flagsIn(flags: number, probeType: unknown): typeof QUALITY_FLAGS {
  return QUALITY_FLAGS.filter((f) => countedFlags(flags & f.bit, probeType) !== 0)
}

/**
 * Per counted flag in an interval-by-interval series: how many intervals carried
 * it, and when the last of them started. Not for a pooled read, whose rows are
 * columns of many intervals.
 */
export function flagCounts(
  s: { ts: ArrayLike<number>; flags: ArrayLike<number>; pooled?: unknown },
  probeType: unknown,
): { label: string; title: string; count: number; last: number }[] {
  // A pooled row is a column of many intervals: counting rows would count columns.
  if (s.pooled) return []
  return flagsIn(QUALITY_FLAGS.reduce((a, f) => a | f.bit, 0), probeType).flatMap((f) => {
    let count = 0
    let last = 0
    for (let i = 0; i < s.flags.length; i++) {
      if (!(s.flags[i] & f.bit)) continue
      count++
      last = Math.max(last, s.ts[i])
    }
    return count > 0 ? [{ label: f.label, title: f.title, count, last }] : []
  })
}

/**
 * One flag on an overview row: "cut short in 1 of 12 intervals, last at 22:25".
 *
 * A reason found on probes (`probes`) is counted per interval, and an interval
 * has it when at least one lost probe had it, and for a code when it was the
 * commonest among them. So "timed out in every interval" would read as nothing
 * getting through while replies still came: the line says "on some probes"
 * unless the read shows every probe of every interval lost, and then says so.
 */
export function flagNote(
  f: { label: string; count: number },
  intervals: number,
  lastAt: string,
  probes?: 'some' | 'all',
): string {
  if (f.count === intervals) {
    if (probes === 'all') return `${f.label} in every interval, every probe lost`
    return `${f.label}${probes ? ' on some probes' : ''} in every interval`
  }
  return `${f.label}${probes === 'some' ? ' on some probes' : ''} in ${f.count} of ${intervals} ${intervals === 1 ? 'interval' : 'intervals'}, last at ${lastAt}`
}

/**
 * What to tell an admin about webhook delivery, or null when there is nothing
 * to say. Words, not a colour, and with when, so "failing" can be told from
 * "failed once last week". A batch dropped in the last day is said even after
 * deliveries recovered: it is not recovered with them, and a resolve in it is
 * never announced again.
 */
export function deliveryWarning(
  d: { ok: number; failed: number; dropped: number; failing: boolean; last_ok?: number; last_failed_at?: number; last_error?: string; last_dropped_at?: number },
  at: (unixSeconds: number) => string = (ts) => fmtDateTime(ts),
  now = Date.now() / 1000,
): string | null {
  const drops = d.dropped > 0 ? ` ${d.dropped} ${d.dropped === 1 ? 'batch' : 'batches'} dropped since start.` : ''
  if (!d.failing) {
    if (!d.last_dropped_at || now - d.last_dropped_at > 86400) return null
    return `Alert webhook deliveries are going through again, but the queue was full at ${at(d.last_dropped_at)} and dropped a batch unsent; a transition in it was never delivered.${drops}`
  }
  const parts: string[] = []
  if (d.last_failed_at && (!d.last_dropped_at || d.last_failed_at >= d.last_dropped_at)) {
    parts.push(`The last delivery, at ${at(d.last_failed_at)}, failed: ${d.last_error ?? 'no reason given'}.`)
  } else if (d.last_dropped_at) {
    parts.push(`The delivery queue was full at ${at(d.last_dropped_at)} and dropped the oldest batch unsent.`)
  }
  parts.push(d.last_ok ? `The last one that went through was at ${at(d.last_ok)}.` : 'None has gone through since the master started.')
  return `Alert webhook deliveries are failing. ${parts.join(' ')}${drops}`
}

/** How long ago, in words: "just now", "40s ago", "3 hours ago". */
export function relativeTime(unixSeconds: number | undefined, now = Date.now() / 1000): string {
  if (unixSeconds === undefined) return 'never'
  const deltaS = Math.floor(now) - unixSeconds
  if (deltaS < 5) return 'just now'
  if (deltaS < 60) return `${deltaS}s ago`
  const m = Math.round(deltaS / 60)
  if (m < 60) return `${m} minute${m === 1 ? '' : 's'} ago`
  const h = Math.round(m / 60)
  if (h < 24) return `${h} hour${h === 1 ? '' : 's'} ago`
  const d = Math.round(h / 24)
  return `${d} day${d === 1 ? '' : 's'} ago`
}

/**
 * Why an agent's targets may have no recent data, when its silence is the
 * reason: it has never reported, or not as often as its targets say it should
 * (state and report_every_s from /api/v1/agents). null while it is reporting,
 * or when its silence means nothing.
 */
export function agentQuietNote(
  a: { name: string; state?: string; report_every_s?: number; last_seen?: number },
  now = Date.now() / 1000,
): string | null {
  if (a.state === 'never') return `${a.name} has never reported`
  if ((a.state === 'late' || a.state === 'silent') && a.report_every_s) {
    return `${a.name} is ${a.state}: last reported ${relativeTime(a.last_seen, now)}, expected every ${rangeWords(a.report_every_s)}`
  }
  return null
}

/**
 * Why an agent measures nothing for a target of this probe type: the master did
 * not send it, because the agent did not say it can measure the type. The version, when
 * the agent has reported one, tells which agent to upgrade.
 */
export function agentCannotMeasureNote(a: { name: string; version?: string }, probeType: string): string {
  return `${a.name}${a.version ? ` (${a.version})` : ''} cannot measure probe_type ${probeType}; upgrade the agent`
}

/** What a probe-error badge or note means, wherever it is shown. */
export const PROBE_ERROR_TITLE =
  'Why probes failed at the service — a refused connection, an HTTP status, a DNS response code — so they count as lost.'

/** Per probe error in a series (Series.probeErrors): see codeCounts. */
export function probeErrorCounts(s: { ts: ArrayLike<number>; probeErrors: (number | null)[] }) {
  return codeCounts(s.ts, s.probeErrors)
}

/**
 * Per code in one of a series' per-row codes (probe errors, ICMP errors, send
 * reasons): how many rows carried it, and when the last of them started;
 * commonest first, then by code.
 */
export function codeCounts(
  ts: ArrayLike<number>,
  codes: (number | null)[],
): { code: number; count: number; last: number }[] {
  const by = new Map<number, { code: number; count: number; last: number }>()
  for (let i = 0; i < codes.length; i++) {
    const code = codes[i]
    if (code === null || code === undefined) continue
    const e = by.get(code) ?? { code, count: 0, last: 0 }
    e.count++
    e.last = Math.max(e.last, ts[i])
    by.set(code, e)
  }
  return [...by.values()].sort((a, b) => b.count - a.count || a.code - b.code)
}

/** What a positional-loss note means, wherever it is shown. */
export const POSITIONAL_TITLE =
  'Probes were lost at fixed places in the send order, which is consistent with rate limiting by the target, not proof of it.'

/** How many rows of a raw read were flagged as positional loss, and when the last started. */
export function positionalCount(s: { ts: ArrayLike<number>; lossPositions: (number[] | null)[] }): { count: number; last: number } {
  let count = 0
  let last = 0
  for (let i = 0; i < s.lossPositions.length; i++) {
    if (s.lossPositions[i] === null) continue
    count++
    last = Math.max(last, s.ts[i])
  }
  return { count, last }
}

/** Whether a series' ICMP errors are ICMPv6: its own family, else its target's. */
export function isV6(family: string | undefined, target: { address_family: string | null }): boolean {
  return (family ?? target.address_family) === 'v6'
}

/**
 * The flags as a list names them, less the two a list names more exactly when
 * it has their codes: "ICMP errors" when it names the ICMP error, "not sent"
 * when it names the send reason.
 */
export function namedFlags<F extends { label: string }>(flags: F[], icmpNamed: boolean, sendNamed: boolean): F[] {
  return flags.filter((f) => !(f.label === 'ICMP errors' && icmpNamed) && !(f.label === 'not sent' && sendNamed))
}

/**
 * What an overview row says under its host, from an interval-by-interval read:
 * each counted flag, with the ICMP error and the send reason named rather than
 * left as "ICMP errors" and "not sent" when the read says which; the probe
 * errors; and positional loss. Each as "<what> in N of M intervals, last at T".
 * Intervals flagged without a code (stored before codes were, or by an older
 * agent) keep the bare flag, counted on their own.
 */
export function seriesNotes(
  s: {
    ts: ArrayLike<number>
    sent: ArrayLike<number>
    received: ArrayLike<number>
    flags: ArrayLike<number>
    icmpErrors: (number | null)[]
    sendErrors: (number | null)[]
    probeErrors: (number | null)[]
    lossPositions: (number[] | null)[]
  },
  probeType: unknown,
  at: (unixSeconds: number) => string,
  v6 = false,
): string[] {
  const n = s.ts.length
  // Every probe lost in every interval that sent any: the one case where a
  // reason in every interval may be read as total loss, because it is.
  let sentAny = false
  let gotAny = false
  for (let i = 0; i < n; i++) {
    sentAny ||= s.sent[i] > 0
    gotAny ||= s.received[i] > 0
  }
  const probes = !sentAny ? undefined : gotAny ? 'some' : 'all'
  // "Not sent" is also an interval in which nothing went out (no address, no
  // route). That one has no probes to be some of, or to have lost: "on some
  // probes" is said only if an interval carrying the flag did send something.
  let sentWhileFailed = false
  for (let i = 0; i < n; i++) sentWhileFailed ||= !!(s.flags[i] & FLAG_SEND_FAILED) && s.sent[i] > 0
  const sendProbes = sentWhileFailed ? probes : undefined
  // The flags that are about the interval as a whole (cut short, clock step)
  // pass no `probes`; reasons found on probes do.
  const note = (label: string, e: { count: number; last: number }, found?: 'some' | 'all') =>
    flagNote({ label, count: e.count }, n, at(e.last), found)
  const icmp = codeCounts(s.ts, s.icmpErrors)
  const send = codeCounts(s.ts, s.sendErrors)
  const positional = positionalCount(s)
  // Flagged, and no code to name it by.
  const uncoded = (bit: number, codes: (number | null)[]) => {
    let count = 0
    let last = 0
    for (let i = 0; i < n; i++) {
      if (!(s.flags[i] & bit) || codes[i] !== null) continue
      count++
      last = Math.max(last, s.ts[i])
    }
    return { count, last }
  }
  const remainder = (label: string, e: { count: number; last: number }) => (e.count > 0 ? [note(label, e, label === 'not sent' ? sendProbes : probes)] : [])
  return [
    ...namedFlags(flagCounts(s, probeType), icmp.length > 0, send.length > 0).map((f) => note(f.label, f, f.label === 'not sent' ? sendProbes : f.label === 'ICMP errors' ? probes : undefined)),
    ...icmp.map((e) => note(icmpErrorName(e.code, v6), e, probes)),
    ...(icmp.length > 0 ? remainder('ICMP errors', uncoded(FLAG_ICMP_ERROR, s.icmpErrors)) : []),
    ...send.map((e) => note(`not sent: ${sendReasonLabel(e.code)}`, e, sendProbes)),
    ...(send.length > 0 ? remainder('not sent', uncoded(FLAG_SEND_FAILED, s.sendErrors)) : []),
    // Why probes failed at the service, which the loss column cannot say.
    ...probeErrorCounts(s).map((e) => note(probeErrorName(e.code), e, probes)),
    ...(positional.count > 0 ? [note('positional loss', positional)] : []),
  ]
}

/**
 * The rules that cover a target, the way alert.Resolve decides: the nearest
 * node on the way up, the target itself included, that defines any rule at all
 * defines the whole set, and the ancestors' rules are ignored. "Any" includes a
 * disabled rule: it is not skipped, it just never fires, so it silences what
 * would have been inherited. `from` is that node, null when no rule applies.
 */
export function rulesCovering<R extends { target_id: number }>(
  targetId: number,
  nodes: { id: number; parent_id: number | null }[],
  rules: R[],
): { from: number | null; rules: R[] } {
  const byId = new Map(nodes.map((n) => [n.id, n]))
  let cur = byId.get(targetId)
  while (cur) {
    const id = cur.id
    const own = rules.filter((r) => r.target_id === id)
    if (own.length > 0) return { from: id, rules: own }
    // A scoped caller's top node has parent_id null whatever is above it, so
    // the walk ends there without saying that anything lies further up.
    const up = cur.parent_id === null ? undefined : byId.get(cur.parent_id)
    if (!up) break
    cur = up
  }
  return { from: null, rules: [] }
}

/**
 * Whether a target answers to the typed text (already trimmed and lower-cased):
 * by its title, its path or its host. Graphs, Alerts and the bell show the
 * path, so a target with a title must still be found by it.
 */
export function targetMatches(t: Target, q: string): boolean {
  return [t.title, t.path, t.host].some((v) => (v ?? '').toLowerCase().includes(q))
}

/** The palette row's second line: the path as well when a title replaced it as the label. */
export function targetHint(t: Target): string {
  return t.title != null ? `${t.path} · ${t.host ?? ''}` : (t.host ?? '')
}

/**
 * The end of a day typed into a date input ("2027-03-01"), in the reader's own
 * time zone, as unix seconds: a token that "expires on the 1st" works through
 * the 1st. A malformed or past day is refused with the sentence for the form.
 */
export function expiryFromDate(date: string, now = new Date()): { at: number } | { error: string } {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  if (!m) return { error: 'Enter the expiry as a date.' }
  const end = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 23, 59, 59)
  // new Date rolls 2027-02-31 over to March; that is not the day that was typed.
  if (end.getMonth() !== Number(m[2]) - 1) return { error: 'That date does not exist.' }
  if (end.getTime() <= now.getTime()) return { error: 'The expiry must be today or later.' }
  return { at: Math.floor(end.getTime() / 1000) }
}
