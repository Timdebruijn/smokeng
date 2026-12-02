import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fetchTargets, onServerAway } from './api.ts'

// A read during a restart waits for smokeng instead of failing: the browser's
// network error and the proxy's 502 are both "away", one shared poll of /me
// says when it is back, and the read is then asked again and answers.
test('a read waits out a restart and then answers', async () => {
  const real = globalThis.fetch
  const calls: string[] = []
  let meAsked = 0
  globalThis.fetch = (async (u: string) => {
    calls.push(u)
    if (u === '/api/v1/me') return new Response('{}', { status: ++meAsked < 2 ? 502 : 200 })
    if (calls.filter((c) => c === u).length === 1) throw new TypeError('Failed to fetch')
    return new Response('{"targets":[{"id":1}]}', { status: 200 })
  }) as typeof fetch
  const seen: [boolean, boolean][] = []
  const off = onServerAway((a, b) => seen.push([a, b]))
  try {
    const targets = await fetchTargets()
    assert.deepEqual(targets, [{ id: 1 }])
    assert.equal(meAsked, 2, 'polled /me until it stopped answering 502')
    assert.deepEqual(seen, [[true, false], [false, true]], 'said away while waiting, and back after')
  } finally {
    off()
    globalThis.fetch = real
  }
})
