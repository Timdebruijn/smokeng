import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fmtDateTime, fmtTime, chartFigures, chartSummary, compareSummary, errorField, fmtDuration, fmtPositions, parseDuration, readDuration, positionalTitle, replyLines } from './format.ts'

test('a duration takes a whole number and an optional unit, and a bare number is seconds', () => {
  assert.equal(parseDuration('90'), 90)
  assert.equal(parseDuration('90s'), 90)
  assert.equal(parseDuration('5m'), 300)
  assert.equal(parseDuration('12h'), 43200)
  assert.equal(parseDuration('30d'), 2592000)
  assert.equal(parseDuration('2w'), 1209600)
  assert.equal(parseDuration('0'), 0)
  assert.equal(parseDuration('0d'), 0)
  assert.equal(parseDuration(' 30 D '), 2592000)
  assert.equal(parseDuration('5 M'), 300)
})

test('a duration refuses everything else', () => {
  for (const bad of ['', ' ', 'm', '-5', '-5m', '1.5h', '1,5h', '+5', '1h30m', '5 min', '5x', '1e3', '0x10', 'abc']) {
    assert.equal(parseDuration(bad), null, bad)
  }
  // Past what a number holds exactly, a silently rounded value would be stored.
  assert.equal(parseDuration(String(Number.MAX_SAFE_INTEGER)), Number.MAX_SAFE_INTEGER)
  assert.equal(parseDuration(String(Number.MAX_SAFE_INTEGER + 1)), null)
  assert.equal(parseDuration('99999999999999w'), null)
})

test('a duration is shown in the largest unit that divides it exactly', () => {
  assert.equal(fmtDuration(0), '0')
  assert.equal(fmtDuration(90), '90s')
  assert.equal(fmtDuration(300), '5m')
  assert.equal(fmtDuration(3600), '1h')
  assert.equal(fmtDuration(86400), '1d')
  assert.equal(fmtDuration(2592000), '30d')
  assert.equal(fmtDuration(604800), '1w')
  assert.equal(fmtDuration(315360000), '3650d')
  assert.equal(fmtDuration(3601), '3601s')
})

test('showing a duration and reading it back is stable', () => {
  for (const s of [0, 1, 59, 60, 90, 300, 3600, 3660, 86400, 604800, 2592000, 315360000]) {
    assert.equal(parseDuration(fmtDuration(s)), s)
    assert.equal(fmtDuration(parseDuration(fmtDuration(s))!), fmtDuration(s))
  }
})

test('a plot says what it shows: intervals, the range of the median line, loss', () => {
  assert.equal(
    chartFigures({ medians: [1000, 3000, 2000], intervals: 3, sent: [10, 10, 10], received: [10, 9, 10] }),
    '3 intervals, median between 1.0ms and 3.0ms, loss 3.3%',
  )
})

test('the text alternative of a plot is its name, its window and its figures', () => {
  assert.equal(
    chartSummary('router v4', '10:00 – 11:00', chartFigures({ medians: [1000], intervals: 1, sent: [10], received: [10] })),
    'router v4, 10:00 – 11:00: 1 interval, median 1.0ms, loss 0.0%.',
  )
})

test('a median line that reads the same at both ends is one figure, and gaps are not counted', () => {
  assert.equal(chartFigures({ medians: [1000, NaN, 1004], intervals: 3 }), '3 intervals, median 1.0ms')
})

test('an empty plot says there is no data, and an all-lost one says no replies', () => {
  assert.equal(chartFigures({ medians: [], intervals: 0, sent: [], received: [] }), 'no data in this window')
  assert.equal(
    chartFigures({ medians: [NaN, NaN], intervals: 2, sent: [5, 5], received: [0, 0] }),
    '2 intervals, no replies, loss 100.0%',
  )
  assert.equal(
    chartFigures({ medians: [NaN], intervals: 1, sent: [0], received: [0] }),
    '1 interval, no replies, nothing sent',
  )
})

test('the compare summary names every line, also one without replies', () => {
  assert.equal(
    compareSummary('10:00 – 11:00', [
      { label: 'a', medians: [1000, null, 3000], sent: [20, 20, 20] },
      { label: 'e', medians: [2000, 2004], sent: [20, 20] },
      { label: 'b', medians: [null], sent: [20] },
      { label: 'c', medians: [null, null], sent: [0, 0] },
      { label: 'd', medians: [], sent: [] },
    ]),
    'Compare pooled medians, 10:00 – 11:00. a: median between 1.0ms and 3.0ms. e: median 2.0ms. b: no replies. c: no data. d: no data.',
  )
  assert.equal(compareSummary('w', []), 'Compare, w: no series selected.')
})

test('send positions are written as ranges, runs joined and gaps kept', () => {
  assert.equal(fmtPositions([16, 17, 18, 19, 20]), '16–20')
  assert.equal(fmtPositions([8]), '8')
  assert.equal(fmtPositions([4, 8, 12, 16, 20]), '4, 8, 12, 16, 20')
  assert.equal(fmtPositions([1, 2, 5, 6, 7, 9]), '1–2, 5–7, 9')
  assert.equal(fmtPositions([]), '')
})

test('the badge title says the pattern, with and without a position that stands out', () => {
  assert.equal(
    positionalTitle([16, 17, 18, 19, 20], 43),
    'Loss concentrated at probes 16–20 of each interval, over the last 43 intervals with loss. That does not fit loss that falls where it happens to: it is consistent with rate limiting by the target, and not necessarily network loss.',
  )
  assert.equal(
    positionalTitle([], 43),
    'Loss leans to one end of the send order, over the last 43 intervals with loss. That does not fit loss that falls where it happens to: it is consistent with rate limiting by the target, and not necessarily network loss.',
  )
})

// Protects the cursor readout from describing an interval that sent nothing as
// "0/0 replies" or "no reply", which would say the target was asked.
test('the readout says no data for an interval that sent nothing, and the replies otherwise', () => {
  assert.deepEqual(replyLines(0, 0, NaN, NaN), ['no data'])
  assert.deepEqual(replyLines(10, 10, 2500, 0), ['median 2.5ms', '10/10 replies'])
  assert.deepEqual(replyLines(10, 0, NaN, 1), ['no reply', '0/10 replies · 100.0% loss'])
})

test('a server error marks the field it names, and nothing when it names none', () => {
  assert.equal(errorField('target', 'tree: name "a/b" must not contain a slash'), 'name')
  assert.equal(errorField('target', 'tree: duplicate sibling name "core" under target 3'), 'name')
  // As the running server sends it: wrapped in the node it is about.
  assert.equal(errorField('target', 'target 8 (a/b): tree: name "a/b" must not contain a slash'), 'name')
  assert.equal(errorField('target', 'target 8 (x): tree: host and address_family must be set together'), null)
  assert.equal(errorField('target', 'tree: host "not a host!!" contains \' \', which is not part of a DNS name'), 'host')
  assert.equal(errorField('target', 'tree: address_family both needs a hostname, and host "192.0.2.1" is an IP address'), 'family')
  // Names two fields: no field is marked.
  assert.equal(errorField('target', 'tree: host and address_family must be set together (a node with neither is a group)'), null)
  assert.equal(errorField('target', 'tree: 600 targets is more than the 500 smokeng will hold'), null)
  assert.equal(errorField('rule', 'alert: name is required'), 'name')
  assert.equal(errorField('rule', 'alert: `for_intervals` must be at least 1 interval'), 'for')
  assert.equal(errorField('rule', 'alert: `clear_intervals` must be at least 1 interval'), 'clear')
  assert.equal(errorField('rule', 'alert: loss threshold must be a percentage between 0 and 100'), 'threshold')
  assert.equal(errorField('silence', 'a silence needs an end after its start: set ends_at, or duration_s'), 'end')
  assert.equal(errorField('grant', 'store: a grant needs a group name'), 'group')
  assert.equal(errorField('agent', 'an agent named "edge-1" already exists'), 'name')
  assert.equal(errorField('agent', 'an enrolment token may not live longer than 24 hours'), null)
  assert.equal(errorField('agent', 'internal error'), null)
})

test('a typed duration is a value to save, no change, or an error naming the accepted forms', () => {
  assert.equal(readDuration('30d', 300), 2592000)
  assert.equal(readDuration('300', 300), 'unchanged')
  assert.equal(readDuration('5m', 300), 'unchanged')
  assert.equal(readDuration('0', 0), 'unchanged')
  const bad = readDuration('abc', 300)
  assert.ok(typeof bad === 'object' && /5m/.test(bad.error))
})

// 2026-12-02 15:08:54 UTC, and five past midnight
const AFTERNOON = Date.UTC(2026, 11, 2, 15, 8, 54) / 1000
const MIDNIGHT = Date.UTC(2026, 11, 2, 0, 5, 7) / 1000

test('a time is 24-hour whatever the language, and midnight is 00, not 24', () => {
  assert.equal(fmtTime(AFTERNOON, true, 'en-US', 'UTC'), '15:08:54')
  assert.equal(fmtTime(AFTERNOON, true, 'en-US', 'Europe/Amsterdam'), '16:08:54')
  assert.equal(fmtTime(AFTERNOON, false, 'en-US', 'UTC'), '15:08')
  assert.equal(fmtTime(MIDNIGHT, true, 'en-US', 'UTC'), '00:05:07')
  assert.equal(fmtTime(MIDNIGHT, true, 'nl-NL', 'UTC'), '00:05:07')
  assert.equal(fmtTime(AFTERNOON, true, 'nl-NL', 'UTC'), '15:08:54')
})

test('a date with a time keeps the locale order and loses only the AM/PM', () => {
  const us = fmtDateTime(AFTERNOON, { locale: 'en-US', timeZone: 'UTC' })
  assert.equal(us, '12/2/2026, 15:08:54')
  assert.doesNotMatch(us, /AM|PM/)
  assert.equal(fmtDateTime(AFTERNOON, { locale: 'nl-NL', timeZone: 'UTC' }), '2-12-2026, 15:08:54')
  assert.equal(fmtDateTime(MIDNIGHT, { locale: 'en-US', timeZone: 'UTC' }), '12/2/2026, 00:05:07')
  assert.equal(fmtDateTime(AFTERNOON, { seconds: false, locale: 'en-US', timeZone: 'UTC' }), '12/2/2026, 15:08')
  assert.equal(fmtDateTime(AFTERNOON, { short: true, seconds: false, locale: 'en-US', timeZone: 'UTC' }), '12/2/26, 15:08')
})
