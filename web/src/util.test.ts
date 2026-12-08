import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { availabilityURL, fetchSeries, icmpErrorName, pathsURL, probeErrorName, sendReasonLabel, seriesURL, type Target } from './api.ts'
import { axisLabel } from './layout.ts'
import {
  graphGroups,
  targetHint,
  targetMatches,
  afterName,
  deliveryWarning,
  agentQuietNote,
  agentCannotMeasureNote,
  alertKey,
  alertName,
  openTargetName,
  RANGES,
  rulesCovering,
  relativeTime,
  expiryFromDate,
  rangeWords,
  noDataNote,
  overviewState,
  guideURL,
  countedFlags,
  countUnacked,
  csvCell,
  firingAnnouncement,
  filterByFamily,
  flagCounts,
  clearingNote,
  flagNote,
  flagsIn,
  codeCounts,
  positionalCount,
  seriesNotes,
  namedFlags,
  probeErrorCounts,
  QUALITY_FLAGS,
  groupOfPath,
  groupRows,
  rowStatus,
  worstStatus,
  mayChange,
  moveTargets,
  parseFamilyChoice,
  resolveSeries,
  TABS,
  parseRoute,
  routeSearch,
  isPlainClick,
  DEFAULT_RANGE_S,
  graphsChoicesSearch,
  logSearch,
  nextSearch,
  parseLog,
  parseGraphsChoices,
  parseWindow,
  windowSearch,
  screenTitle,
  seriesKey,
  seriesLabel,
  shownFamilies,
  showsFamily,
  summarise,
  fromLocalInput,
  STATUS_LABEL,
  seriesStatus,
  minMax,
  refreshMs,
  toLocalInput,
  zoomIn,
  zoomOut,
} from './util.ts'

// A golden reference can hold hundreds of thousands of samples. Math.min(...xs)
// passes each element as an argument, and the engine refuses past about 125,000:
// a RangeError thrown while rendering, which blanked the whole page.
test('the spread form really does fail at the sizes a reference can reach', () => {
  const big = new Float64Array(1_000_000).fill(1)
  assert.throws(() => Math.min(...big), RangeError)
})

test('minMax handles any length', () => {
  const big = new Float64Array(1_000_000)
  for (let i = 0; i < big.length; i++) big[i] = (i * 7919) % 100_003
  big[500_000] = -4
  big[999_999] = 1_000_000
  assert.deepEqual(minMax(big), { lo: -4, hi: 1_000_000 })
  assert.deepEqual(minMax([3, 1, 2]), { lo: 1, hi: 3 })
  assert.deepEqual(minMax([5]), { lo: 5, hi: 5 })
  assert.deepEqual(minMax(new Uint32Array([9, 4, 11])), { lo: 4, hi: 11 })
})

test('minMax says so when there is nothing to take a minimum of', () => {
  assert.equal(minMax([]), null)
  // Not a number is not a value: it is skipped, where Math.min would turn the
  // whole answer into NaN.
  assert.deepEqual(minMax([3, NaN, 1]), { lo: 1, hi: 3 })
  assert.equal(minMax([NaN, NaN]), null)
  assert.deepEqual(minMax([-Infinity, 2, Infinity]), { lo: -Infinity, hi: Infinity })
})

// A target name is whatever an editor typed, and a spreadsheet reads a cell that
// starts with = + - or @ as a formula, which can run commands or send data out.
test('csvCell quotes text and neutralises what a spreadsheet would run', () => {
  assert.equal(csvCell('plain'), '"plain"')
  assert.equal(csvCell('say "hi"'), '"say ""hi"""')
  assert.equal(csvCell('a,b\nc'), '"a,b\nc"')
  for (const risky of ['=1+1', '+1', '-1', '@SUM(A1)', '\t=1', '\r=1', '=HYPERLINK("http://x","y")']) {
    const cell = csvCell(risky)
    assert.ok(cell.startsWith(`"'`), `${JSON.stringify(risky)} became ${cell}, which a spreadsheet would still read as a formula`)
    assert.ok(cell.includes(risky.replace(/"/g, '""')), 'the text itself is kept')
  }
  // Not at the start, nothing to neutralise.
  assert.equal(csvCell('a=1'), '"a=1"')
  assert.equal(csvCell(''), '""')
})

test('csvCell leaves numbers as numbers', () => {
  assert.equal(csvCell(0.9995), '0.9995')
  assert.equal(csvCell(-3.5), '-3.5')
  assert.equal(csvCell(0), '0')
  // No number to give is an empty cell, not the text "NaN" in a numeric column.
  assert.equal(csvCell(NaN), '')
  assert.equal(csvCell(Infinity), '')
})

test('a long window refreshes about once per pixel column, a short one every ten seconds', () => {
  assert.equal(refreshMs(3600), 10_000)
  assert.equal(refreshMs(86400), 86_400)
  assert.equal(refreshMs(30 * 86400), 2_592_000)
})

test('zooming out doubles the window around its centre, and stays live at the present', () => {
  const now = 1_000_000
  assert.deepEqual(zoomOut(500_000, 600_000, now), { from: 450_000, to: 650_000 })
  // A window whose doubled end would pass now becomes a trailing window.
  assert.deepEqual(zoomOut(now - 3600, now, now), { rangeS: 7200 })
  // One whose doubled end stops short of now stays a fixed window.
  assert.deepEqual(zoomOut(now - 10_000, now - 4_000, now), { from: now - 13_000, to: now - 1_000 })
})

test('zooming in halves the window around the centre and stays inside it', () => {
  assert.deepEqual(zoomIn(1000, 2000, 1500), { from: 1250, to: 1750 })
  // At either edge the half slides back inside instead of being cut.
  assert.deepEqual(zoomIn(1000, 2000, 1000), { from: 1000, to: 1500 })
  assert.deepEqual(zoomIn(1000, 2000, 2000), { from: 1500, to: 2000 })
  // Never below what a brush drag can pick, and nothing to do at that width.
  assert.deepEqual(zoomIn(1000, 1008, 1004), { from: 1001, to: 1006 })
  assert.equal(zoomIn(1000, 1005, 1002), null)
})

test('a datetime-local value round-trips to the minute, and nonsense is refused', () => {
  const t = 1_793_911_200 // a whole minute
  assert.equal(fromLocalInput(toLocalInput(t)), t)
  assert.equal(fromLocalInput(''), null)
  assert.equal(fromLocalInput('yesterday'), null)
  assert.equal(fromLocalInput('2026-13-45T99:99'), null)
})

test('the time axis says the date once a window is longer than a day', () => {
  const t = new Date(2026, 10, 5, 14, 30).getTime() / 1000
  assert.equal(axisLabel(t, 3600), '14:30')
  assert.equal(axisLabel(t, 86400), '14:30')
  assert.equal(axisLabel(t, 2 * 86400), '5 Nov 14:30')
  assert.equal(axisLabel(t, 30 * 86400), '5 Nov')
})

test('two families of one alert have different keys', () => {
  const a = { rule_id: 1, target_id: 2, agent_id: 3, family: 'v4' }
  assert.notEqual(alertKey(a), alertKey({ ...a, family: 'v6' }))
  assert.equal(alertKey(a), alertKey({ ...a }))
})

test('seriesLabel names agent and family, whichever are known', () => {
  assert.equal(seriesLabel('local', 'v4'), 'local · v4')
  assert.equal(seriesLabel(undefined, 'v6'), 'v6')
  assert.equal(seriesLabel('local', ''), 'local')
})

test('a row never ends in a separator when it has no vantage or family to name', () => {
  assert.equal(afterName(seriesLabel('local', 'v4')), ' · local · v4')
  assert.equal(afterName(seriesLabel(undefined, undefined)), '')
  assert.equal(afterName(undefined), '')
})

test('an alert is named with its series, and without a trailing comma when it has none', () => {
  const a = { rule: 'loss', target: '/Production/web', agent: 'local', family: 'v6' }
  assert.equal(alertName(a), 'loss on /Production/web, local · v6')
  assert.equal(alertName({ rule: 'loss', target: '/Production/web' }), 'loss on /Production/web')
  assert.equal(openTargetName('/Production/web'), 'Open /Production/web')
})

// Protects the summary figures from an interval that sent nothing (no data,
// with a reason): it is left out of loss, so one such interval beside a lossy
// one does not dilute the loss and does not count as a clean one, and the flag
// it carries still reaches the series' flags.
test('summarise leaves intervals that sent nothing out of the loss', () => {
  const s = summarise({
    values: new Uint32Array([1000, 2000]),
    sent: new Float64Array([10, 0, 0]),
    received: new Float64Array([5, 0, 0]),
    flags: new Uint8Array([0, 1 << 6, 1 << 6]),
  })
  assert.equal(s.loss, 50)
  assert.equal(s.sent, 10)
  assert.equal(s.flags, 1 << 6)
})

// Protects the window that is only no data: nothing was sent, which callers read
// off `sent` (loss alone would say 0%).
test('summarise of a window with nothing sent says so by sent, with no latency', () => {
  const s = summarise({
    values: new Uint32Array(),
    sent: new Float64Array([0, 0]),
    received: new Float64Array([0, 0]),
    flags: new Uint8Array([1 << 6, 1 << 6]),
  })
  assert.equal(s.sent, 0)
  assert.equal(s.median, null)
})

// A target only as far as the series code reads it.
const target = (address_family: string | null, agents = 'local'): Target =>
  ({ id: 7, address_family, settings: { agents: { effective: agents } } }) as unknown as Target
const ids = new Map([
  ['local', 0],
  ['edge', 3],
])

test('a single-family target is one series per agent with no family', () => {
  for (const af of ['v4', 'v6', null]) {
    const s = resolveSeries(target(af), ids)
    assert.equal(s.length, 1)
    assert.equal(s[0].family, undefined)
  }
})

test('a both target is v4 then v6 for each agent', () => {
  const s = resolveSeries(target('both', 'local edge'), ids)
  assert.deepEqual(
    s.map((x) => [x.agentId, x.family]),
    [
      [0, 'v4'],
      [0, 'v6'],
      [3, 'v4'],
      [3, 'v6'],
    ],
  )
})

test('a both target nobody measures is one unresolved series, not two', () => {
  const s = resolveSeries(target('both', 'ghost'), ids)
  assert.equal(s.length, 1)
  assert.equal(s[0].agentId, null)
  assert.equal(s[0].family, undefined)
})

test('the family filter against v4-only, v6-only and both targets', () => {
  const v4 = target('v4')
  const v6 = target('v6')
  const both = target('both')
  const shows = (c: 'v4' | 'v6' | 'both', t: Target) =>
    filterByFamily(resolveSeries(t, ids), c).map((s) => s.family ?? s.target.address_family)
  assert.deepEqual(shows('both', v4), ['v4'])
  assert.deepEqual(shows('both', v6), ['v6'])
  assert.deepEqual(shows('both', both), ['v4', 'v6'])
  assert.deepEqual(shows('v4', v4), ['v4'])
  assert.deepEqual(shows('v4', v6), [])
  assert.deepEqual(shows('v4', both), ['v4'])
  assert.deepEqual(shows('v6', v4), [])
  assert.deepEqual(shows('v6', v6), ['v6'])
  assert.deepEqual(shows('v6', both), ['v6'])
  // An unresolved both target belongs to both families, so neither choice hides it.
  const ghost = resolveSeries(target('both', 'ghost'), ids)
  assert.equal(filterByFamily(ghost, 'v6').length, 1)
  assert.equal(filterByFamily(ghost, 'v4').length, 1)
  // A group-like target with no family is read as v4, the family the API defaults to.
  assert.equal(showsFamily('v6', target(null)), false)
  assert.equal(showsFamily('v4', target(null)), true)
})

test('shownFamilies is what the detail page draws', () => {
  assert.deepEqual(shownFamilies(target('both'), 'both'), ['v4', 'v6'])
  assert.deepEqual(shownFamilies(target('both'), 'v6'), ['v6'])
  assert.deepEqual(shownFamilies(target('v4'), 'both'), [undefined])
  assert.deepEqual(shownFamilies(target('v4'), 'v6'), [])
})

test('a stored family choice is read back, and anything else is both', () => {
  assert.equal(parseFamilyChoice('v4'), 'v4')
  assert.equal(parseFamilyChoice('v6'), 'v6')
  assert.equal(parseFamilyChoice('both'), 'both')
  assert.equal(parseFamilyChoice(null), 'both')
  assert.equal(parseFamilyChoice('v5'), 'both')
})

test('a series key carries the family, and is unchanged without one', () => {
  assert.equal(seriesKey(7, 3), '7-3')
  assert.equal(seriesKey(7, null), '7-unresolved')
  assert.equal(seriesKey(7, 3, 'v4'), '7-3-v4')
  assert.notEqual(seriesKey(7, 3, 'v4'), seriesKey(7, 3, 'v6'))
})

test('the requests carry family only when it is set', () => {
  assert.equal(seriesURL(7, 3, 10, 20), '/api/v1/measurements?target_id=7&agent_id=3&from=10&to=20')
  assert.equal(seriesURL(7, 3, 10, 20, 500), '/api/v1/measurements?target_id=7&agent_id=3&from=10&to=20&columns=500')
  assert.equal(seriesURL(7, 3, 10, 20, 500, 'v6'), '/api/v1/measurements?target_id=7&agent_id=3&from=10&to=20&columns=500&family=v6')
  assert.equal(pathsURL(7, 3, 10, 20), '/api/v1/paths?target_id=7&agent_id=3&from=10&to=20')
  assert.equal(pathsURL(7, 3, 10, 20, 'v6'), '/api/v1/paths?target_id=7&agent_id=3&from=10&to=20&family=v6')
  assert.equal(availabilityURL(7, 10, 20), '/api/v1/availability?target_id=7&from=10&to=20')
  assert.equal(availabilityURL(7, 10, 20, 100), '/api/v1/availability?target_id=7&from=10&to=20&down_threshold=100')
  assert.equal(availabilityURL(7, 10, 20, 100, 'v6'), '/api/v1/availability?target_id=7&from=10&to=20&down_threshold=100&family=v6')
})

test('the two families of one window are two in-flight requests', async () => {
  const urls: string[] = []
  const real = globalThis.fetch
  globalThis.fetch = (async (u: string) => {
    urls.push(u)
    return new Response('x', { status: 500 })
  }) as typeof fetch
  try {
    await Promise.allSettled([fetchSeries(7, 3, 10, 20, 5, 'v4'), fetchSeries(7, 3, 10, 20, 5, 'v6')])
  } finally {
    globalThis.fetch = real
  }
  assert.equal(urls.length, 2)
})

test('countedFlags leaves out the userspace pair only where the probe type always carries it', () => {
  // irtt, tcp, http(s) and doh are timed in userspace on every interval.
  for (const type of ['irtt', 'tcp', 'http', 'https', 'doh']) {
    assert.equal(countedFlags(0b11, type), 0, type)
    assert.equal(countedFlags(0b01, type), 0, type)
    // Anything else on the same interval still counts: dropped replies, a clock step.
    assert.equal(countedFlags(0b11 | (1 << 3), type), 1 << 3, type)
    assert.equal(countedFlags(1 << 5, type), 1 << 5, type)
  }
  // icmp, dns, ntp, stamp and quic are stamped by the kernel, so there the pair means that failed.
  for (const type of ['icmp', 'dns', 'ntp', 'stamp', 'quic', '', undefined, null]) {
    assert.equal(countedFlags(0b11, type), 0b11, String(type))
    assert.equal(countedFlags(0b10, type), 0b10, String(type))
  }
})

test('firingAnnouncement speaks only when the count rises', () => {
  assert.equal(firingAnnouncement(null, 0), null)
  assert.equal(firingAnnouncement(null, 2), '2 alerts firing')
  assert.equal(firingAnnouncement(0, 1), '1 alert firing')
  assert.equal(firingAnnouncement(1, 3), '3 alerts firing')
  assert.equal(firingAnnouncement(3, 3), null)
  assert.equal(firingAnnouncement(3, 2), null)
})

test('countUnacked skips acknowledged and silenced alerts', () => {
  assert.equal(countUnacked([{}, { acked: true }, { silenced: true }, { acked: false, silenced: false }]), 2)
})

test('STATUS_LABEL says the same four words the dot is drawn for', () => {
  assert.deepEqual(STATUS_LABEL, { nodata: 'no data', loss: 'loss', flagged: 'flagged', ok: 'clean' })
})

test('seriesStatus: no data before loss before flags before clean, over the whole window', () => {
  const f = (x: number[]) => Uint8Array.from(x)
  const n = (x: number[]) => Float64Array.from(x)
  assert.equal(seriesStatus({ sent: n([]), received: n([]), flags: f([]) }, 'icmp'), 'nodata')
  assert.equal(seriesStatus({ sent: n([0, 0]), received: n([0, 0]), flags: f([4, 0]) }, 'icmp'), 'nodata')
  assert.equal(seriesStatus({ sent: n([10, 10]), received: n([0, 0]), flags: f([0, 0]) }, 'icmp'), 'loss')
  assert.equal(seriesStatus({ sent: n([10, 10]), received: n([10, 9]), flags: f([4, 0]) }, 'icmp'), 'loss')
  assert.equal(seriesStatus({ sent: n([10, 10]), received: n([10, 10]), flags: f([0, 4]) }, 'icmp'), 'flagged')
  assert.equal(seriesStatus({ sent: n([10, 10]), received: n([10, 10]), flags: f([0, 0]) }, 'icmp'), 'ok')
})

test('seriesStatus: the userspace pair is clean on tcp and counts on icmp', () => {
  const s = { sent: Float64Array.of(10), received: Float64Array.of(10), flags: Uint8Array.of(0b11) }
  assert.equal(seriesStatus(s, 'tcp'), 'ok')
  assert.equal(seriesStatus(s, 'icmp'), 'flagged')
})

test('screenTitle names every screen, detail after its target', () => {
  assert.equal(screenTitle('overview'), 'Overview - smokeng')
  assert.equal(screenTitle('access'), 'Access - smokeng')
  assert.equal(screenTitle('signin'), 'Sign in - smokeng')
  assert.equal(screenTitle('detail', 'core/router'), 'core/router - smokeng')
  assert.equal(screenTitle('detail', null), 'Target - smokeng')
})

test('only a plain primary click on a link is handled by the page', () => {
  const click = { button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false }
  assert.equal(isPlainClick(click), true)
  for (const mod of ['metaKey', 'ctrlKey', 'shiftKey', 'altKey']) assert.equal(isPlainClick({ ...click, [mod]: true }), false, mod)
  assert.equal(isPlainClick({ ...click, button: 1 }), false)
  assert.equal(isPlainClick({ ...click, button: 2 }), false)
})

test('a route survives the trip through the URL, and junk lands on the overview', () => {
  // Spelled out, not taken from TABS: a tab dropped from that list must fail here.
  const tabs = ['overview', 'graphs', 'targets', 'alerts', 'agents', 'access'] as const
  assert.deepEqual([...TABS], tabs)
  for (const view of tabs) assert.deepEqual(parseRoute(routeSearch({ view, detailId: null })), { view, detailId: null })
  assert.deepEqual(parseRoute(routeSearch({ view: 'detail', detailId: 12 })), { view: 'detail', detailId: 12 })
  assert.equal(routeSearch({ view: 'overview', detailId: null }), '')
  assert.equal(routeSearch({ view: 'alerts', detailId: null }), '?view=alerts')
  assert.equal(routeSearch({ view: 'detail', detailId: 12 }), '?target=12')
  // A target wins over a view: the detail screen is not a tab.
  assert.deepEqual(parseRoute('?view=graphs&target=3'), { view: 'detail', detailId: 3 })
  for (const junk of ['?view=signin', '?view=detail', '?target=abc', '?target=0', '?target=-3', '?target=1.5', '?target=1e21', '?target=1abc', '?target=', '?x=1'])
    assert.deepEqual(parseRoute(junk), { view: 'overview', detailId: null }, junk)
})

test('noDataNote says why a new target is blank, and how long it takes', () => {
  assert.equal(
    noDataNote(60),
    'no measurements in the last hour; a target that was just added reports after its first interval (1 minute)',
  )
  assert.equal(noDataNote(0), 'no measurements in the last hour; a target that was just added reports after its first interval')
})

test('overviewState tells nothing measured from nothing shown and nothing read', () => {
  const ok = { sent: 10, failed: false }
  const quiet = { sent: 0, failed: false }
  const failed = { sent: 0, failed: true }
  assert.equal(overviewState(0, []), 'unmeasured')
  assert.equal(overviewState(3, []), 'hidden')
  assert.equal(overviewState(2, [failed, failed]), 'unread')
  assert.equal(overviewState(2, [quiet, quiet]), 'unmeasured')
  assert.equal(overviewState(2, [quiet, failed]), 'unmeasured')
  assert.equal(overviewState(2, [ok, quiet]), 'measured')
})

test('rangeWords speaks a range button', () => {
  assert.deepEqual(RANGES.map((r) => rangeWords(r.seconds)), ['15 minutes', '1 hour', '6 hours', '1 day', '7 days', '30 days'])
  // Twice a custom window of 37 minutes, as zooming out makes it: not rounded.
  assert.equal(rangeWords(4440), '1 hour 14 minutes')
  assert.equal(rangeWords(7200), '2 hours')
  assert.equal(rangeWords(10), '10 seconds')
  assert.equal(rangeWords(90061), '1 day 1 hour 1 minute 1 second')
})

test('mayChange follows the node, and keeps admin-only settings with an admin', () => {
  const editable = { writable: true }
  const readOnly = { writable: false }
  // An editor through a grant: global role viewer, but this node is theirs.
  assert.equal(mayChange(editable, false), true)
  assert.equal(mayChange(editable, false, true), false)
  // A node outside their grant, or a plain viewer.
  assert.equal(mayChange(readOnly, false), false)
  // An admin's listing is writable everywhere; admin-only settings are theirs.
  assert.equal(mayChange(editable, true, true), true)
  // The server's word wins over the role either way.
  assert.equal(mayChange(readOnly, true), false)
})

// root(1) > A(2) > B(3) > C(4); root > D(5); root > E(6) not writable.
const tree = (writable: (id: number) => boolean = () => true): Target[] =>
  (
    [
      [1, null, ''],
      [2, 1, 'A'],
      [3, 2, 'B'],
      [4, 3, 'C'],
      [5, 1, 'D'],
      [6, 1, 'E'],
    ] as const
  ).map(([id, parent_id, name]) => ({ id, parent_id, name, sort_order: 0, writable: writable(id) }) as unknown as Target)
const moveIds = (all: Target[], id: number) =>
  moveTargets(all, all.find((t) => t.id === id)!).map((t) => t.id)

test('a node can move anywhere except under itself or its own descendants', () => {
  const all = tree()
  assert.deepEqual(moveIds(all, 2), [1, 5, 6]) // A: not A, B, C
  assert.deepEqual(moveIds(all, 3), [1, 2, 5, 6]) // B: not B, C
  assert.deepEqual(moveIds(all, 4), [1, 2, 3, 5, 6])
  assert.deepEqual(moveIds(all, 5), [1, 2, 3, 4, 6])
})

test('a destination the caller may not write is not offered, but the current parent stays', () => {
  const all = tree((id) => id !== 6 && id !== 2)
  // D sits under the root; E and A are read-only to this caller.
  assert.deepEqual(moveIds(all, 5), [1, 3, 4])
  // B sits under the read-only A: A stays so the select shows where B is.
  assert.deepEqual(moveIds(all, 3), [1, 2, 5])
})

test('the order of the list does not matter to what counts as a descendant', () => {
  assert.deepEqual(moveIds([...tree()].reverse(), 2), [1, 5, 6])
})

test('the settings the Targets screen keeps with an admin are the ones the server refuses', () => {
  const go = readFileSync(new URL('../../internal/api/targets.go', import.meta.url), 'utf8')
  const ui = readFileSync(new URL('./Admin.tsx', import.meta.url), 'utf8')
  const server = go.match(/adminOnlySettings = \[\]string\{([^}]*)\}/)?.[1].match(/"[a-z_]+"/g)?.map((s) => s.slice(1, -1))
  const client = [...ui.matchAll(/\{[^{}]*key: '([a-z_]+)'[^{}]*adminOnly: true/g)].map((m) => m[1])
  assert.ok(server && server.length > 0, 'adminOnlySettings not found in targets.go')
  assert.deepEqual(client.sort(), server.sort())
})

test('rows are grouped by parent path, in the order given', () => {
  assert.equal(groupOfPath('/brabonet/sites/web'), 'brabonet/sites')
  assert.equal(groupOfPath('/gateway'), '')
  const rows = ['/a/x', '/gw', '/a/y', '/a/x'].map((path) => ({ target: { path } }))
  assert.deepEqual(
    groupRows(rows).map((g) => [g.path, g.rows.length]),
    [['a', 3], ['', 1]],
  )
})

test('the worst status wins: no data < ok < flagged < loss', () => {
  assert.equal(rowStatus({ sent: 0, loss: 0 }, 0), 'nodata')
  assert.equal(rowStatus({ sent: 5, loss: 0 }, 2), 'flagged')
  assert.equal(rowStatus({ sent: 5, loss: 0.1 }, 2), 'loss')
  assert.equal(worstStatus([]), 'nodata')
  assert.equal(worstStatus(['ok', 'nodata', 'flagged']), 'flagged')
  assert.equal(worstStatus(['flagged', 'loss', 'ok']), 'loss')
})

test('graphGroups groups leaves by parent path in tree order', () => {
  const t = (id: number, path: string, sort_order: number): Target =>
    ({ id, path, sort_order, name: path.split('/').pop(), parent_id: null }) as unknown as Target
  const a = t(1, '/web/b', 2)
  const b = t(2, '/web/a', 1)
  const c = t(3, '/gw', 0)
  const r = graphGroups([a, b, c], [a, b, c])
  assert.equal(r.grouped, true)
  assert.deepEqual(r.groups.map((g) => [g.label, g.items.map((i) => i.id)]), [['Top level', [3]], ['web', [2, 1]]])
  assert.equal(graphGroups([c], [c]).grouped, false)
})

test('flagsIn names the flags that count, and leaves out the userspace pair where it is expected', () => {
  const cut = 1 << 7
  const userspace = 0b11
  assert.deepEqual(flagsIn(cut | userspace, 'icmp').map((f) => f.label), ['userspace TX', 'userspace RX', 'cut short'])
  assert.deepEqual(flagsIn(cut | userspace, 'irtt').map((f) => f.label), ['cut short'])
  assert.deepEqual(flagsIn(userspace, 'https'), [])
  assert.deepEqual(flagsIn(0, 'icmp'), [])
})

test('flagCounts counts intervals per flag and keeps the start of the last one', () => {
  const cut = 1 << 7
  const notSent = 1 << 6
  const s = { ts: [100, 400, 700, 1000], flags: [0, cut | 0b11, notSent, cut] }
  assert.deepEqual(flagCounts(s, 'irtt'), [
    { label: 'cut short', title: flagsIn(cut, 'irtt')[0].title, count: 2, last: 1000 },
    { label: 'not sent', title: flagsIn(notSent, 'irtt')[0].title, count: 1, last: 700 },
  ])
  // On icmp the userspace pair counts, once.
  assert.deepEqual(flagCounts(s, 'icmp').map((f) => [f.label, f.count]), [
    ['userspace TX', 1],
    ['userspace RX', 1],
    ['cut short', 2],
    ['not sent', 1],
  ])
  assert.deepEqual(flagCounts({ ts: [1, 2], flags: [0, 0] }, 'icmp'), [])
})

test('flagNote says how many intervals of how many, and when', () => {
  assert.equal(flagNote({ label: 'cut short', count: 1 }, 12, '22:25'), 'cut short in 1 of 12 intervals, last at 22:25')
  assert.equal(flagNote({ label: 'cut short', count: 12 }, 12, '22:25'), 'cut short in every interval')
})

test('flagNote does not read a reason on some probes as total loss', () => {
  assert.equal(flagNote({ label: 'timed out', count: 9 }, 9, '22:25', 'some'), 'timed out on some probes in every interval')
  assert.equal(
    flagNote({ label: 'timed out', count: 8 }, 9, '22:25', 'some'),
    'timed out on some probes in 8 of 9 intervals, last at 22:25',
  )
  assert.equal(flagNote({ label: 'timed out', count: 9 }, 9, '22:25', 'all'), 'timed out in every interval, every probe lost')
  // Every probe lost, the reason in some intervals only: nothing more is claimed than the count.
  assert.equal(flagNote({ label: 'timed out', count: 8 }, 9, '22:25', 'all'), 'timed out in 8 of 9 intervals, last at 22:25')
})

test('clearingNote speaks only when the shown value no longer breaks a plain rule', () => {
  const loss = { metric: 'loss', op: '>' as const, threshold: 20, clear_intervals: 3 }
  assert.equal(clearingNote(loss, 0), 'back within the rule; clears after 3 intervals like this in a row')
  assert.equal(clearingNote(loss, 20), 'back within the rule; clears after 3 intervals like this in a row')
  assert.equal(clearingNote(loss, 20.1), null)
  assert.equal(clearingNote({ metric: 'median', op: '<', threshold: 5, clear_intervals: 1 }, 7), 'back within the rule; clears after 1 interval like this in a row')
  assert.equal(clearingNote({ metric: 'median', op: '<', threshold: 5, clear_intervals: 1 }, 4), null)
  assert.equal(clearingNote({ ...loss, metric: 'shape' }, 0), null)
  assert.equal(clearingNote({ ...loss, metric: 'bimodality' }, 0), null)
  assert.equal(clearingNote(undefined, 0), null)
})

test('the shared flag list names every bit of the flags byte', () => {
  // store.Flag* fills all eight bits. A bit missing here is a flag the overview
  // counts against a series without ever saying what it was.
  assert.equal(QUALITY_FLAGS.reduce((a, f) => a | f.bit, 0), 0xff)
  assert.equal(new Set(QUALITY_FLAGS.map((f) => f.bit)).size, QUALITY_FLAGS.length)
})

test('flagCounts says nothing for a pooled read, whose rows are columns', () => {
  assert.deepEqual(flagCounts({ ts: [1], flags: [1 << 7], pooled: {} }, 'icmp'), [])
})

test('flagsIn names ICMP errors, which count against a series', () => {
  assert.deepEqual(flagsIn(1 << 4, 'icmp').map((f) => f.label), ['ICMP errors'])
})

test('deliveryWarning says what failed and when, and nothing while delivery works', () => {
  const at = (ts: number) => `t${ts}`
  const base = { ok: 3, failed: 0, dropped: 0, failing: false }
  assert.equal(deliveryWarning({ ...base, failed: 2, last_failed_at: 50, last_ok: 90, last_error: 'x' }, at), null)
  assert.equal(
    deliveryWarning({ ...base, failed: 1, failing: true, last_ok: 40, last_failed_at: 50, last_error: 'webhook http://h:1/… returned 503' }, at),
    'Alert webhook deliveries are failing. The last delivery, at t50, failed: webhook http://h:1/… returned 503. The last one that went through was at t40.',
  )
  assert.equal(
    deliveryWarning({ ok: 0, failed: 0, dropped: 2, failing: true, last_dropped_at: 70 }, at),
    'Alert webhook deliveries are failing. The delivery queue was full at t70 and dropped the oldest batch unsent. None has gone through since the master started. 2 batches dropped since start.',
  )
})

test('deliveryWarning picks the newer of a failure and a drop, and says a recent drop after recovery', () => {
  const at = (ts: number) => `t${ts}`
  const failing = { ok: 1, failed: 1, dropped: 1, failing: true, last_ok: 10 }
  // A failure at the same second as a drop, or after it, is what is said.
  assert.match(deliveryWarning({ ...failing, last_failed_at: 50, last_dropped_at: 50, last_error: 'e' }, at)!, /The last delivery, at t50, failed: e\./)
  assert.match(deliveryWarning({ ...failing, last_failed_at: 40, last_dropped_at: 50 }, at)!, /queue was full at t50/)
  assert.match(deliveryWarning({ ...failing, last_failed_at: 50 }, at)!, /failed: no reason given\. .* 1 batch dropped since start\.$/)
  // Recovered: a drop in the last day is still said, an older one is not.
  const recovered = { ok: 5, failed: 0, dropped: 1, failing: false, last_ok: 200, last_dropped_at: 100 }
  assert.match(deliveryWarning(recovered, at, 100 + 3600)!, /^Alert webhook deliveries are going through again, but the queue was full at t100/)
  assert.equal(deliveryWarning(recovered, at, 100 + 86401), null)
})

test('relativeTime is coarse, and never for nothing', () => {
  assert.equal(relativeTime(undefined, 1000), 'never')
  assert.equal(relativeTime(998, 1000), 'just now')
  assert.equal(relativeTime(960, 1000), '40s ago')
  assert.equal(relativeTime(1000 - 3 * 3600, 1000), '3 hours ago')
})

test('agentQuietNote says why a silent agent leaves no data, and nothing otherwise', () => {
  const now = 100_000
  assert.equal(agentQuietNote({ name: 'ams', state: 'never', report_every_s: 75 }, now), 'ams has never reported')
  assert.equal(
    agentQuietNote({ name: 'ams', state: 'silent', report_every_s: 315, last_seen: now - 3 * 3600 }, now),
    'ams is silent: last reported 3 hours ago, expected every 5 minutes 15 seconds',
  )
  assert.match(agentQuietNote({ name: 'ams', state: 'late', report_every_s: 75, last_seen: now - 200 }, now)!, /^ams is late: /)
  assert.equal(agentQuietNote({ name: 'ams', state: 'reporting', report_every_s: 75, last_seen: now }, now), null)
  // No state: local, disabled, or measuring nothing.
  assert.equal(agentQuietNote({ name: 'local' }, now), null)
})

test('agentCannotMeasureNote names the agent, its version when known, and the type', () => {
  assert.equal(
    agentCannotMeasureNote({ name: 'ams-01', version: 'v0.35.0' }, 'stamp'),
    'ams-01 (v0.35.0) cannot measure probe_type stamp; upgrade the agent',
  )
  assert.equal(agentCannotMeasureNote({ name: 'ams-01' }, 'stamp'), 'ams-01 cannot measure probe_type stamp; upgrade the agent')
})

test('probeErrorName reads every kind, and an unknown code as its parts', () => {
  assert.equal(probeErrorName(0x1001), 'connection refused')
  assert.equal(probeErrorName(0x1004), 'TLS or certificate rejected')
  // An answer that is not what was asked is not a connection that failed.
  assert.equal(probeErrorName(0x1008), 'answered, but not what was asked')
  assert.equal(probeErrorName(0x2000 | 503), 'HTTP 503')
  assert.equal(probeErrorName(0x3002), 'DNS SERVFAIL')
  assert.equal(probeErrorName(0x3003), 'DNS NXDOMAIN')
  assert.equal(probeErrorName(0x3000 | 23), 'DNS rcode 23')
  assert.equal(probeErrorName(0x4001), 'NTP rate limited (RATE)')
  assert.equal(probeErrorName(0x4002), 'NTP access denied (DENY)')
  assert.equal(probeErrorName(0x4003), 'NTP access restricted (RSTR)')
  assert.equal(probeErrorName(0x4004), "NTP kiss-o'-death")
  assert.equal(probeErrorName(0x4005), 'NTP unsynchronised')
  assert.equal(probeErrorName(0x4000 | 99), 'NTP reason 99')
  assert.equal(probeErrorName(0x1000 | 99), 'connection error 99')
  assert.equal(probeErrorName(0x7001), 'probe error 28673')
})

test('probeErrorCounts counts rows per error, commonest first, with the last start', () => {
  const s = { ts: [100, 200, 300, 400, 500], probeErrors: [0x2000 | 503, null, 0x1001, 0x2000 | 503, 0x1003] }
  assert.deepEqual(probeErrorCounts(s), [
    { code: 0x2000 | 503, count: 2, last: 400 },
    { code: 0x1001, count: 1, last: 300 },
    { code: 0x1003, count: 1, last: 500 },
  ])
  assert.deepEqual(probeErrorCounts({ ts: [1], probeErrors: [null] }), [])
})

test('codeCounts and positionalCount count rows and keep the last start', () => {
  assert.deepEqual(codeCounts([10, 20, 30], [0x0303, null, 0x0303]), [{ code: 0x0303, count: 2, last: 30 }])
  assert.deepEqual(positionalCount({ ts: [10, 20, 30], lossPositions: [null, [16, 17], []] }), { count: 2, last: 30 })
  assert.deepEqual(positionalCount({ ts: [10], lossPositions: [null] }), { count: 0, last: 0 })
})

test('seriesNotes names the ICMP error and the send reason instead of the bare flags, and adds positional loss', () => {
  const ICMP = 1 << 4
  const NOT_SENT = 1 << 6
  const at = (ts: number) => `t${ts}`
  const s = {
    ts: [100, 200, 300, 400],
    sent: [10, 10, 10, 10],
    received: [5, 5, 5, 10],
    flags: [ICMP, ICMP, NOT_SENT, 0],
    icmpErrors: [0x030d, 0x030d, null, null],
    sendErrors: [null, null, 3, null],
    probeErrors: [null, null, null, null],
    lossPositions: [null, [18, 19, 20], null, [20]],
  }
  assert.deepEqual(seriesNotes(s, 'icmp', at), [
    'administratively filtered on some probes in 2 of 4 intervals, last at t200',
    'not sent: no route on some probes in 1 of 4 intervals, last at t300',
    'positional loss in 2 of 4 intervals, last at t400',
  ])
  // Without the codes (a read that does not carry them), the flags stay as they are.
  const bare = { ...s, icmpErrors: [null, null, null, null], sendErrors: [null, null, null, null], lossPositions: [null, null, null, null] }
  assert.deepEqual(seriesNotes(bare, 'icmp', at), [
    'not sent on some probes in 1 of 4 intervals, last at t300',
    'ICMP errors on some probes in 2 of 4 intervals, last at t200',
  ])
})

test('icmpErrorName reads ICMPv6 types for a v6 series, and an unknown code as its parts', () => {
  assert.equal(icmpErrorName(0x0300), 'network unreachable')
  assert.equal(icmpErrorName(0x0300, true), 'hop limit exceeded')
  assert.equal(icmpErrorName(0x0101, true), 'administratively prohibited')
  assert.equal(icmpErrorName(0x0104, true), 'port unreachable')
  assert.equal(icmpErrorName(0x0402, true), 'parameter problem (code 2)')
  assert.equal(icmpErrorName(0x0101), 'ICMP type 1 code 1')
  assert.equal(icmpErrorName(0x0909, true), 'ICMPv6 type 9 code 9')
  assert.equal(sendReasonLabel(3), 'no route')
  assert.equal(sendReasonLabel(99), 'reason 99')
})

test('seriesNotes names unknown codes by their parts, reads v6 as ICMPv6, and keeps uncoded intervals', () => {
  const ICMP = 1 << 4
  const NOT_SENT = 1 << 6
  const at = (ts: number) => `t${ts}`
  const s = {
    ts: [100, 200, 300, 400],
    // The last two were flagged by an older prober that stored no code.
    sent: [10, 10, 10, 10],
    received: [5, 5, 5, 5],
    flags: [ICMP, NOT_SENT, ICMP, NOT_SENT],
    icmpErrors: [0x0101, null, null, null],
    sendErrors: [null, 99, null, null],
    probeErrors: [null, null, null, null],
    lossPositions: [null, null, null, null],
  }
  assert.deepEqual(seriesNotes(s, 'icmp', at), [
    'ICMP type 1 code 1 on some probes in 1 of 4 intervals, last at t100',
    'ICMP errors on some probes in 1 of 4 intervals, last at t300',
    'not sent: reason 99 on some probes in 1 of 4 intervals, last at t200',
    'not sent on some probes in 1 of 4 intervals, last at t400',
  ])
  assert.equal(seriesNotes(s, 'icmp', at, true)[0], 'administratively prohibited on some probes in 1 of 4 intervals, last at t100')
})

test('seriesNotes says what a timeout count does not mean, and when every probe was lost', () => {
  const at = (ts: number) => `t${ts}`
  const base = {
    ts: [100, 200, 300],
    flags: [0, 0, 0],
    icmpErrors: [null, null, null],
    sendErrors: [null, null, null],
    probeErrors: [0x1003, 0x1003, 0x1003],
    lossPositions: [null, null, null],
  }
  // Replies still came in: the timeouts were of some probes.
  assert.deepEqual(seriesNotes({ ...base, sent: [10, 10, 10], received: [1, 0, 2] }, 'tcp', at), [
    'timed out on some probes in every interval',
  ])
  assert.deepEqual(seriesNotes({ ...base, probeErrors: [0x1003, 0x1003, null], sent: [10, 10, 10], received: [1, 0, 2] }, 'tcp', at), [
    'timed out on some probes in 2 of 3 intervals, last at t200',
  ])
  // Nothing at all got through.
  assert.deepEqual(seriesNotes({ ...base, sent: [10, 10, 10], received: [0, 0, 0] }, 'tcp', at), [
    'timed out in every interval, every probe lost',
  ])
  // Nothing was sent at all: there are no probes to count among, so the line
  // stands as it is. "On some probes" would say less than happened.
  const NOT_SENT = 1 << 6
  const unsent = { ...base, flags: [NOT_SENT, NOT_SENT, NOT_SENT], sendErrors: [3, 3, 3], probeErrors: [null, null, null] }
  assert.deepEqual(seriesNotes({ ...unsent, sent: [0, 0, 0], received: [0, 0, 0] }, 'icmp', at), [
    'not sent: no route in every interval',
  ])
  // Replies in other intervals, and the one flagged interval sent nothing: plain.
  const mixed = { ...unsent, flags: [0, NOT_SENT, 0], sendErrors: [null, 3, null] }
  assert.deepEqual(seriesNotes({ ...mixed, sent: [10, 0, 10], received: [5, 0, 5] }, 'icmp', at), [
    'not sent: no route in 1 of 3 intervals, last at t200',
  ])
  // The flagged interval did send (a refused write, still counted as lost): some probes.
  assert.deepEqual(seriesNotes({ ...mixed, sent: [10, 10, 10], received: [5, 0, 5] }, 'icmp', at), [
    'not sent: no route on some probes in 1 of 3 intervals, last at t200',
  ])
})

test('namedFlags drops a bare flag only where its code is named', () => {
  const flags = [{ label: 'not sent' }, { label: 'cut short' }, { label: 'ICMP errors' }]
  assert.deepEqual(namedFlags(flags, true, false).map((f) => f.label), ['not sent', 'cut short'])
  assert.deepEqual(namedFlags(flags, false, true).map((f) => f.label), ['cut short', 'ICMP errors'])
  assert.deepEqual(namedFlags(flags, false, false), flags)
})

test('the window round-trips through the search string, and defaults are left out', () => {
  assert.equal(windowSearch('', { rangeS: DEFAULT_RANGE_S, zoom: null }), '')
  assert.equal(windowSearch('', { rangeS: 900, zoom: null }), '?range=900')
  const fixed = { rangeS: 900, zoom: { from: 1000, to: 2000 } }
  assert.equal(windowSearch('', fixed), '?range=900&from=1000&to=2000')
  assert.deepEqual(parseWindow(windowSearch('', fixed)), fixed)
  assert.deepEqual(parseWindow(''), { rangeS: DEFAULT_RANGE_S, zoom: null })
  // Back to a trailing window removes from and to again.
  assert.equal(windowSearch('?range=900&from=1000&to=2000', { rangeS: 900, zoom: null }), '?range=900')
})

test('parseWindow ignores what is not a window', () => {
  const none = { rangeS: DEFAULT_RANGE_S, zoom: null }
  for (const junk of ['?from=1000', '?to=2000', '?from=2000&to=1000', '?from=1000&to=1000', '?from=a&to=5', '?from=-5&to=10', '?from=1.5&to=9', '?range=0', '?range=-3', '?range=x'])
    assert.deepEqual(parseWindow(junk), none, junk)
  assert.deepEqual(parseWindow('?range=x&from=1000&to=2000'), { rangeS: DEFAULT_RANGE_S, zoom: { from: 1000, to: 2000 } })
})

test('writing the window and the Graphs choices keeps the other parameters', () => {
  assert.equal(windowSearch('?view=graphs&foo=bar', { rangeS: 900, zoom: null }), '?view=graphs&foo=bar&range=900')
  assert.equal(windowSearch('?target=4&foo=bar&range=900', { rangeS: DEFAULT_RANGE_S, zoom: null }), '?target=4&foo=bar')
  const c = { log: false, compare: true, hidden: [3, 7] }
  assert.equal(graphsChoicesSearch('?view=graphs&range=900', c), '?view=graphs&range=900&log=0&compare=1&hide=3,7')
  assert.deepEqual(parseGraphsChoices(graphsChoicesSearch('', c)), c)
  assert.equal(graphsChoicesSearch('?view=graphs&log=0&compare=1&hide=3', { log: true, compare: false, hidden: [] }), '?view=graphs')
})

test('parseGraphsChoices defaults to log on, no compare, nothing hidden, and drops bad ids', () => {
  assert.deepEqual(parseGraphsChoices(''), { log: true, compare: false, hidden: [] })
  assert.deepEqual(parseGraphsChoices('?log=1&compare=0&hide=3,x,-2,,7'), { log: true, compare: false, hidden: [3, 7] })
})

test('nextSearch carries the window to a detail screen only from graphs or detail', () => {
  const graphs = { view: 'graphs', detailId: null } as const
  const detail = (id: number) => ({ view: 'detail', detailId: id }) as const
  const overview = { view: 'overview', detailId: null } as const
  const zoomed = '?view=graphs&range=900&from=1000&to=2000&log=0&hide=3'
  assert.equal(nextSearch(zoomed, graphs, detail(4), null), '?target=4&range=900&from=1000&to=2000&log=0')
  assert.equal(nextSearch('?target=4&from=1000&to=2000&log=0', detail(4), detail(5), null), '?target=5&from=1000&to=2000&log=0')
  assert.equal(nextSearch('?target=4&from=1000&to=2000', detail(4), detail(5), null), '?target=5&from=1000&to=2000')
  assert.equal(nextSearch('?view=graphs', graphs, detail(4), null), '?target=4')
  assert.equal(nextSearch(zoomed, overview, detail(4), null), '?target=4')
  assert.equal(nextSearch('', overview, detail(4), '?view=graphs&range=900'), '?target=4')
})

test('parseLog and logSearch: only log=0 is linear, and other parameters stay', () => {
  assert.equal(parseLog('?target=4&log=0'), false)
  assert.equal(parseLog('?target=4&log=1'), true)
  assert.equal(parseLog(''), true)
  assert.equal(logSearch('?target=4&range=900', false), '?target=4&range=900&log=0')
  assert.equal(logSearch('?target=4&log=0&range=900', true), '?target=4&range=900')
})

test('nextSearch brings Graphs back as it was left, and sends other screens to the bare route', () => {
  const graphs = { view: 'graphs', detailId: null } as const
  const alerts = { view: 'alerts', detailId: null } as const
  const overview = { view: 'overview', detailId: null } as const
  assert.equal(nextSearch('', overview, graphs, null), '?view=graphs')
  assert.equal(nextSearch('', overview, graphs, '?view=graphs&range=900'), '?view=graphs&range=900')
  // graphs -> detail -> graphs: the memory wins over the detail's own window.
  assert.equal(nextSearch('?target=4&range=60', { view: 'detail', detailId: 4 }, graphs, '?view=graphs&log=0'), '?view=graphs&log=0')
  assert.equal(nextSearch('?view=graphs&range=900', graphs, alerts, '?view=graphs&range=900'), '?view=alerts')
  assert.equal(nextSearch('?view=graphs&range=900', graphs, overview, '?view=graphs&range=900'), '')
})

// From alert/manager_test.go TestChildRulesReplaceInherited: a node's own
// rules replace the ancestor's. The disabled case is not in that test; it
// follows alert.Resolve (step.go), which asks NearestRuleNode (manager.go)
// for the nearest node with len(byNode[id]) > 0, enabled or not.
test('rulesCovering: the nearest node with any rule replaces the inherited ones', () => {
  const nodes = [
    { id: 1, parent_id: null },
    { id: 2, parent_id: 1 },
    { id: 3, parent_id: 2 },
  ]
  const group = { id: 10, target_id: 1, enabled: true }
  const leaf = { id: 11, target_id: 3, enabled: true }
  assert.deepEqual(rulesCovering(3, nodes, [group, leaf]), { from: 3, rules: [leaf] })
  assert.deepEqual(rulesCovering(3, nodes, [group]), { from: 1, rules: [group] })
  assert.deepEqual(rulesCovering(2, nodes, [group, leaf]), { from: 1, rules: [group] })
  const off = { id: 12, target_id: 3, enabled: false }
  assert.deepEqual(rulesCovering(3, nodes, [group, off]), { from: 3, rules: [off] })
  assert.deepEqual(rulesCovering(3, nodes, []), { from: null, rules: [] })
})

// The API's shape for a scoped caller: the top of their view has parent_id
// null, and the node above it is not in the list.
test('rulesCovering: a scoped view ends at its top node', () => {
  const nodes = [
    { id: 2, parent_id: null },
    { id: 3, parent_id: 2 },
  ]
  assert.deepEqual(rulesCovering(3, nodes, []), { from: null, rules: [] })
  const top = { id: 10, target_id: 2 }
  assert.deepEqual(rulesCovering(3, nodes, [top]), { from: 2, rules: [top] })
})

test('guideURL points a release at its own tag and anything else at main', () => {
  const at = (ref: string) => `https://github.com/Timdebruijn/smokeng/blob/${ref}/docs/reading-graphs.md`
  assert.equal(guideURL('v0.35.0'), at('v0.35.0'))
  assert.equal(guideURL('0.35.0'), at('v0.35.0'))
  for (const v of ['dev', 'unknown', '', undefined, 'v0.35.0-3-gabc1234', 'abc1234-dirty', 'v0.35.0-rc1', 'v0.35']) {
    assert.equal(guideURL(v), at('main'), String(v))
  }
})

test('targetMatches finds a target by title, path or host, in any case', () => {
  const t = { ...target(null), title: 'Example.org website', path: '/Internet/example-https', host: 'Example.ORG' }
  for (const q of ['website', 'internet', 'example-https', 'example.org', '']) assert.ok(targetMatches(t, q), q)
  assert.ok(!targetMatches(t, 'nope'))
  assert.ok(targetMatches({ ...t, title: null }, 'internet'))
  assert.ok(!targetMatches({ ...t, title: null }, 'website'))
  assert.ok(!targetMatches({ ...t, host: null }, 'null'))
})

test('targetHint adds the path only where a title took its place as the label', () => {
  const t = { ...target(null), title: 'Site', path: '/a/b', host: 'h.example' }
  assert.equal(targetHint(t), '/a/b · h.example')
  assert.equal(targetHint({ ...t, title: null }), 'h.example')
})

test('expiryFromDate is the end of that day, local, and refuses the past', () => {
  const now = new Date(2026, 11, 8, 12, 0, 0)
  const r = expiryFromDate('2026-12-08', now)
  assert.ok('at' in r)
  assert.equal(r.at, Math.floor(new Date(2026, 11, 8, 23, 59, 59).getTime() / 1000))
  assert.deepEqual(expiryFromDate('2026-12-07', now), { error: 'The expiry must be today or later.' })
  assert.deepEqual(expiryFromDate('2027-02-31', now), { error: 'That date does not exist.' })
  assert.deepEqual(expiryFromDate('', now), { error: 'Enter the expiry as a date.' })
})
