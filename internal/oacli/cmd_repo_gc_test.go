// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
)

func TestContractRepoGC(t *testing.T) {
	const (
		route  = "POST /api/v1/repositories/{name}/registry-gc"
		report = `{"repository":"r","manifests_deleted":1,"blobs_freed":1,"bytes_freed":2048,` +
			`"manifests":[{"image":"app","digest":"sha256:abc","size":2048}],"blobs":[]}`
	)

	const preview = `{"repository":"r","dry_run":true,"grace_period_seconds":86400,"manifests_deleted":2,"manifests_expired":1,` +
		`"manifests":[{"image":"app","digest":"sha256:abc","size":2048}],"blobs":[]}`

	const rootImage = `{"repository":"images","manifests":[{"image":"","digest":"sha256:def","size":1}]}`

	post := func(body m) []call {
		return []call{{method: "POST", pattern: "/api/v1/repositories/{name}/registry-gc", body: body}}
	}

	runCases(t, []contractCase{
		{
			name:    "dry run asks nothing",
			args:    []string{"repo", "gc", "r", "--dry-run"},
			replies: map[string]reply{route: ok(preview)},
			calls:   post(m{"dry_run": true}),
			out:     "Would delete 2 manifests (1 expired)",
		},
		{
			name:    "default image is named after the repository",
			args:    []string{"repo", "gc", "images", "--dry-run"},
			replies: map[string]reply{route: ok(rootImage)},
			calls:   post(m{"dry_run": true}),
			out:     "images  sha256:def",
		},
		{
			name:    "yes with a grace period",
			args:    []string{"repo", "gc", "r", "--yes", "--grace", "90m"},
			replies: map[string]reply{route: ok(report)},
			calls:   post(m{"dry_run": false, "grace_period_seconds": float64(5400)}),
			out:     "Deleted 1 manifests",
		},
		{
			name: "no confirmation without a terminal",
			args: []string{"repo", "gc", "r"},
			fail: "pass --yes",
		},
		{
			name: "fraction of a second is not rounded to no grace",
			args: []string{"repo", "gc", "r", "--yes", "--grace", "500ms"},
			fail: "whole seconds",
		},
		{
			name: "already running",
			args: []string{"repo", "gc", "r", "--yes"},
			replies: map[string]reply{route: {
				status: http.StatusConflict,
				body:   `{"error":"garbage collection is already running for this repository","code":"conflict"}`,
			}},
			calls: post(m{"dry_run": false}),
			fail:  "already running",
		},
	})
}

func TestConfirmGCNamesExpiredImages(t *testing.T) {
	var asked strings.Builder

	err := confirmGC("r", false, true, bufio.NewReader(strings.NewReader("yes\n")), func(s string) { asked.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(asked.String(), "quay.expires-after time are deleted too, even when tagged or younger than the grace period") {
		t.Errorf("prompt = %q", asked.String())
	}
}
