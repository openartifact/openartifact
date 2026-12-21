// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { ApiError } from '../../api/client'
import { paced } from '../paced'

/** Virtual clock: `sleep` parks until `run` advances time to its deadline, so no real time passes. */
function clock() {
  let now = 0
  const sleepers: { at: number; wake: () => void }[] = []
  return {
    now: () => now,
    sleep: (ms: number) => new Promise<void>((wake) => sleepers.push({ at: now + ms, wake })),
    async run<T>(work: Promise<T>): Promise<T> {
      let done = false
      void work.then(
        () => (done = true),
        () => (done = true),
      )
      while (!done) {
        // Let every ready continuation run before time moves.
        for (let i = 0; i < 50; i++) await Promise.resolve()
        if (done) break
        sleepers.sort((a, b) => a.at - b.at)
        const next = sleepers.shift()
        if (!next) break
        now = Math.max(now, next.at)
        next.wake()
      }
      return work
    },
  }
}

/** The server's limiter: `rps` tokens refilled per second, capacity `rps`, 429 with `Retry-After: 1` when empty. */
function bucket(rps: number, now: () => number) {
  let tokens = rps
  let last = 0
  return () => {
    tokens = Math.min(rps, tokens + ((now() - last) / 1000) * rps)
    last = now()
    if (tokens < 1) {
      const err = new ApiError('rate limit exceeded', 429)
      err.retryAfter = 1
      throw err
    }
    tokens -= 1
  }
}

describe('paced against a time-based rate limit', () => {
  it.each([[1], [2], [5], [20]])('gets every read of a 50-row fan-out through a bucket of %i req/s', async (rps) => {
    const c = clock()
    const take = bucket(rps, c.now)
    const results = await c.run(Promise.all(Array.from({ length: 50 }, (_, i) => paced(async () => (take(), i), c.sleep))))

    expect(results).toEqual(Array.from({ length: 50 }, (_, i) => i))
  })
})
