import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SERIES_NAMES, SERIES_TABLE, seriesFor } from './series.ts'

test('seriesFor lists what a probe type measures, in table order', () => {
  assert.deepEqual(seriesFor('irtt'), ['ipdv_send', 'ipdv_receive', 'server_processing'])
  assert.deepEqual(seriesFor('http'), ['phase_connect', 'phase_wait'])
  assert.deepEqual(seriesFor('https'), ['phase_connect', 'phase_tls', 'phase_wait'])
  assert.deepEqual(seriesFor('ntp'), ['server_processing', 'clock_offset'])
  // stamp takes the hold time out as ntp does, but records no clock offset.
  assert.deepEqual(seriesFor('stamp'), ['server_processing'])
  assert.deepEqual(seriesFor('icmp'), [])
  assert.deepEqual(seriesFor('nonsense'), [])
})

test('the jitter series and the clock offset are signed and server_processing is not', () => {
  assert.equal(SERIES_TABLE.clock_offset.signed, true)
  assert.equal(SERIES_TABLE.ipdv_send.signed, true)
  assert.equal(SERIES_TABLE.ipdv_receive.signed, true)
  assert.equal(SERIES_TABLE.server_processing.signed, false)
})

test('SERIES_NAMES is the table keys in order', () => {
  assert.deepEqual(SERIES_NAMES, Object.keys(SERIES_TABLE))
})

test('server_processing says why it can be missing for irtt, ntp and stamp', () => {
  assert.match(SERIES_TABLE.server_processing.unmeasured, /irtt/)
  assert.match(SERIES_TABLE.server_processing.unmeasured, /ntp/)
  assert.match(SERIES_TABLE.server_processing.unmeasured, /stamp/)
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
  for (const n of ['ipdv_send', 'ipdv_receive'] as const) {
    assert.equal(SERIES_TABLE[n].empty, 'nothing to compare')
    assert.equal(SERIES_TABLE[n].unmeasuredShort, 'not measured in this session')
  }
  // server_processing is shared by irtt, ntp and stamp, so its words are true of both.
  assert.equal(SERIES_TABLE.server_processing.empty, 'no reply to take it from')
  assert.equal(SERIES_TABLE.server_processing.unmeasuredShort, 'not measured')
  assert.equal(SERIES_TABLE.clock_offset.empty, 'no value')
  assert.equal(SERIES_TABLE.clock_offset.unmeasuredShort, 'not measured')
  for (const n of ['phase_connect', 'phase_tls', 'phase_wait'] as const) {
    assert.equal(SERIES_TABLE[n].empty, 'no successful probe')
    assert.doesNotMatch(SERIES_TABLE[n].unmeasuredShort, /session/)
  }
})
