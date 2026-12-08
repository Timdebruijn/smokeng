// A time zone far from UTC, so an implementation that works in UTC instead of
// the reader's local time fails here even on a runner set to UTC. Node reads TZ
// again when it changes, and runs each test file in its own process.
process.env.TZ = 'Pacific/Auckland'

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { expiryFromDate } from './util.ts'

test('expiryFromDate is the end of that day in local time, and refuses the past', () => {
  const now = new Date(2026, 11, 8, 12, 0, 0)
  // 2026-12-08 23:59:59 in Auckland (UTC+13 in December) is 10:59:59 UTC.
  assert.deepEqual(expiryFromDate('2026-12-08', now), { at: 1796727599 })
  assert.deepEqual(expiryFromDate('2026-12-07', now), { error: 'The expiry must be today or later.' })
  assert.deepEqual(expiryFromDate('2027-02-31', now), { error: 'That date does not exist.' })
  assert.deepEqual(expiryFromDate('', now), { error: 'Enter the expiry as a date.' })
})
