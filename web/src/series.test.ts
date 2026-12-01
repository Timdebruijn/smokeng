import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SERIES_NAMES, SERIES_TABLE, seriesFor } from './series.ts'

test('seriesFor lists what a probe type measures, in table order', () => {
  assert.deepEqual(seriesFor('irtt'), ['ipdv_send', 'ipdv_receive', 'server_processing'])
  assert.deepEqual(seriesFor('http'), ['phase_connect', 'phase_wait'])
  assert.deepEqual(seriesFor('https'), ['phase_connect', 'phase_tls', 'phase_wait'])
  assert.deepEqual(seriesFor('icmp'), [])
  assert.deepEqual(seriesFor('nonsense'), [])
})

test('the jitter series are signed and server_processing is not', () => {
  assert.equal(SERIES_TABLE.ipdv_send.signed, true)
  assert.equal(SERIES_TABLE.ipdv_receive.signed, true)
  assert.equal(SERIES_TABLE.server_processing.signed, false)
})

test('SERIES_NAMES is the table keys in order', () => {
  assert.deepEqual(SERIES_NAMES, Object.keys(SERIES_TABLE))
})

test('the phases are unsigned', () => {
  for (const n of ['phase_connect', 'phase_tls', 'phase_wait'] as const) assert.equal(SERIES_TABLE[n].signed, false)
})

test('every series has a not-measured text, and a phase does not talk about irtt', () => {
  for (const n of SERIES_NAMES) assert.ok(SERIES_TABLE[n].unmeasured.startsWith('Not measured.'), n)
  assert.doesNotMatch(SERIES_TABLE.phase_wait.unmeasured, /irtt/)
})

test('a series names its own empty interval and its own short not-measured text', () => {
  // Jitter is empty when there was no pair of replies; a phase when no probe
  // succeeded. "Session" means something for irtt only.
  for (const n of ['ipdv_send', 'ipdv_receive', 'server_processing'] as const) {
    assert.equal(SERIES_TABLE[n].empty, 'nothing to compare')
    assert.equal(SERIES_TABLE[n].unmeasuredShort, 'not measured in this session')
  }
  for (const n of ['phase_connect', 'phase_tls', 'phase_wait'] as const) {
    assert.equal(SERIES_TABLE[n].empty, 'no successful probe')
    assert.doesNotMatch(SERIES_TABLE[n].unmeasuredShort, /session/)
  }
})
