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
	p.downloads.pending = map[downloadKey]pendingDownloads{
		{id: "newer"}: {n: 1, last: late},
		{id: "older"}: {n: 2, last: early},
	}

	p.restoreDownloadCounts([]downloadKey{{id: "newer"}, {id: "older"}, {id: "absent"}}, map[downloadKey]pendingDownloads{
		{id: "newer"}:  {n: 4, last: early},
		{id: "older"}:  {n: 8, last: late},
		{id: "absent"}: {n: 16, last: early},
	})

	want := map[downloadKey]pendingDownloads{
		{id: "newer"}:  {n: 5, last: late},
		{id: "older"}:  {n: 10, last: late},
		{id: "absent"}: {n: 16, last: early},
	}
	for id, w := range want {
		if got := p.downloads.pending[id]; got != w {
			t.Errorf("pending[%v] = %+v, want %+v", id, got, w)
		}
	}
}

// A download sampled earlier than the pending one adds to the count but never
// moves the last download time back.
func TestCountFileDownloadKeepsTheLatestSample(t *testing.T) {
	early := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)

	p := &core{}
	p.downloads.started.Do(func() {}) // no flusher goroutine
	p.countDownloadAt(downloadKey{id: "f"}, late)
	p.countDownloadAt(downloadKey{id: "f"}, early)

	if got, want := p.downloads.pending[downloadKey{id: "f"}], (pendingDownloads{n: 2, last: late}); got != want {
		t.Errorf("pending = %+v, want %+v", got, want)
	}
}
