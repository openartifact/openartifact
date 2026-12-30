// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * The fields of an open form after its record was loaded again: a field the user changed since `initial`
 * keeps what they typed, every other field takes the value of `next`.
 */
export function keepEdits<T extends object>(form: T, initial: T, next: T): T {
  const merged = { ...next }
  for (const key of Object.keys(next) as (keyof T)[]) {
    if (JSON.stringify(form[key]) !== JSON.stringify(initial[key])) merged[key] = form[key]
  }
  return merged
}
