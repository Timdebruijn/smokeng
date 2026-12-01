import assert from 'node:assert/strict'
import { test } from 'node:test'
import { SERIES_NAMES, SERIES_TABLE, seriesFor } from './series.ts'

test('seriesFor lists what a probe type measures, in table order', () => {
  assert.deepEqual(seriesFor('irtt'), ['ipdv_send', 'ipdv_receive', 'server_processing'])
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
