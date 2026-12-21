// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Tells overlapping async loads apart: `start()` returns a check that stays true only until the next `start()`,
 * so a load that was superseded while it ran can drop its results instead of overwriting the newer ones.
 */
export function latestOnly(): () => () => boolean {
  let generation = 0
  return () => {
    const mine = ++generation
    return () => mine === generation
  }
}
