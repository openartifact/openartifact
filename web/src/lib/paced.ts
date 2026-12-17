// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from '../api/client'

/** Requests in flight at once for a page's fan-out: a deployment with rate limiting answers 429 to a burst of one per row. */
export const FAN_OUT_CONCURRENCY = 4
/** Retries of a request answered 429, each after the Retry-After the server sent (one second when it sent none). */
const MAX_RETRIES = 5
const MAX_WAIT_SECONDS = 10

export type Sleep = (ms: number) => Promise<void>

export const wait: Sleep = (ms) => new Promise<void>((resolve) => setTimeout(resolve, ms))

/** Calls `fn`, again after Retry-After while it is answered 429; any other error, or the last 429, is thrown. */
export async function retryOn429<T>(fn: () => Promise<T>, sleep: Sleep = wait): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    try {
      return await fn()
    } catch (err) {
      if (!(err instanceof ApiError) || err.status !== 429 || attempt >= MAX_RETRIES) throw err
      await sleep(Math.min(err.retryAfter ?? 1, MAX_WAIT_SECONDS) * 1000)
    }
  }
}

/** Runs `fn` over every item with at most `limit` calls in flight; results keep the order of `items`. */
export async function mapLimited<T, R>(items: readonly T[], limit: number, fn: (item: T) => Promise<R>): Promise<R[]> {
  const out = new Array<R>(items.length)
  let next = 0
  const worker = async () => {
    while (next < items.length) {
      const i = next++
      out[i] = await fn(items[i]!)
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker))
  return out
}
