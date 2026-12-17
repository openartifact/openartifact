// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"testing"
	"time"
)

// Counts of a failed flush merge into the downloads recorded meanwhile: the
// counts add up and the later download time wins, whichever side it is on.
func TestRestoreDownloadCountsKeepsTheLatestDownload(t *testing.T) {
	early := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)

	p := &core{}
	p.downloads.pending = map[string]pendingDownloads{
		"newer": {n: 1, last: late},
		"older": {n: 2, last: early},
	}

	p.restoreDownloadCounts([]string{"newer", "older", "absent"}, map[string]pendingDownloads{
		"newer":  {n: 4, last: early},
		"older":  {n: 8, last: late},
		"absent": {n: 16, last: early},
	})

	want := map[string]pendingDownloads{
		"newer":  {n: 5, last: late},
		"older":  {n: 10, last: late},
		"absent": {n: 16, last: early},
	}
	for id, w := range want {
		if got := p.downloads.pending[id]; got != w {
			t.Errorf("pending[%s] = %+v, want %+v", id, got, w)
		}
	}
}
