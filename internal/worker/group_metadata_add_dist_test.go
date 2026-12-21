// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"testing"
	"time"
)

// A pinned owner is never moved; whether another member's entry may share its
// file depends on the stored checksum.
func TestClaimAgainstPinnedOwners(t *testing.T) {
	t.Parallel()

	const path = "pool/main/f/foo/foo_1.0_amd64.deb"

	for _, tc := range []struct {
		name   string
		owner  groupOwner
		member string
		sum    string
		want   bool
	}{
		{"same content from another member", groupOwner{member: "a", sha256: "x", pinned: true}, "b", "x", true},
		{"other content from another member", groupOwner{member: "a", sha256: "x", pinned: true}, "b", "y", false},
		{"no stored checksum, same member", groupOwner{member: "a", pinned: true}, "a", "y", true},
		{"no stored checksum, another member", groupOwner{member: "a", pinned: true}, "b", "x", false},
		// Unpinned, the first claim with content takes an owner that had none.
		{"unpinned without checksum", groupOwner{member: "a"}, "b", "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := &groupJob{owners: map[string]groupOwner{path: tc.owner}}

			if got := j.claim(path, tc.member, tc.sum); got != tc.want {
				t.Errorf("claim = %v, want %v", got, tc.want)
			}

			if tc.owner.pinned && j.owners[path] != tc.owner {
				t.Errorf("pinned owner became %+v", j.owners[path])
			}
		})
	}
}

// A queued regeneration outlasts a generation holding the group lock, and its
// backoff stays positive however many retries it makes.
func TestGroupLockRetriesOutlastTheGeneration(t *testing.T) {
	t.Parallel()

	for _, d := range []time.Duration{time.Minute, 15 * time.Minute, 2 * time.Hour} {
		w := NewGroupMetadataWorker(nil, nil, nil, nil, nil, testLogger(t)).WithGenerationTimeout(d)

		var total time.Duration

		for n := 1; n <= w.q.maxRetries; n++ {
			delay := w.q.retryDelay(n)
			if delay <= 0 || delay > maxRegenRetryBackoff {
				t.Fatalf("timeout %v: retry %d waits %v", d, n, delay)
			}

			total += delay
		}

		if total < d {
			t.Errorf("timeout %v: %d retries wait %v in all", d, w.q.maxRetries, total)
		}
	}
}
