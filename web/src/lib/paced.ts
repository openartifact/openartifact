// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { ApiError } from '../api/client'

/**
 * Fan-out requests in flight at once across the whole app: a deployment with a per-IP rate limit answers 429 to a
 * burst of one per row, and pages run more than one fan-out at a time (the permission overview beside group members).
 */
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

// While a 429's Retry-After runs, every paced request waits for it instead of retrying on its own timer. The server's
// token bucket refills at a steady rate, so uncoordinated retries wake together, a few win the refilled tokens and the
// rest burn their retries; a shared pause lets them go in the order they failed.
let pause: Promise<void> | null = null

async function attempt<T>(fn: () => Promise<T>, sleep: Sleep): Promise<T> {
  for (let retries = 0; ; retries++) {
    while (pause) await pause
    try {
      return await fn()
    } catch (err) {
      if (!(err instanceof ApiError) || err.status !== 429 || retries >= MAX_RETRIES) throw err
      if (!pause) {
        const p = sleep(Math.min(err.retryAfter ?? 1, MAX_WAIT_SECONDS) * 1000).finally(() => {
          if (pause === p) pause = null
        })
        pause = p
      }
    }
  }
}

let active = 0
const waiting: (() => void)[] = []

/**
 * Runs one request of a fan-out: it waits for one of the FAN_OUT_CONCURRENCY slots every fan-out shares, then
 * retries a 429 while keeping the slot, so a rate-limited server sees fewer requests, not more.
 */
export async function paced<T>(fn: () => Promise<T>, sleep: Sleep = wait): Promise<T> {
  if (active < FAN_OUT_CONCURRENCY) active++
  else {
    // The releasing request hands its slot over, so `active` stays as it is.
    await new Promise<void>((resolve) => waiting.push(resolve))
  }
  try {
    return await attempt(fn, sleep)
  } finally {
    const next = waiting.shift()
    if (next) next()
    else active--
  }
}
