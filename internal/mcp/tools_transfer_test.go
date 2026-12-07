// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/api"
	oaauth "github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/promote"
)

// fakeCopyMover records the request and answers resp or err.
type fakeCopyMover struct {
	got    api.TransferRequest
	caller string
	resp   *api.TransferResponse
	err    error
}

func (f *fakeCopyMover) Transfer(_ context.Context, p *oaauth.Principal, req api.TransferRequest) (*api.TransferResponse, error) {
	f.got, f.caller = req, p.Username
	if f.err != nil {
		return nil, f.err
	}

	return f.resp, nil
}

func transferArgs(dryRun *bool) map[string]any {
	args := map[string]any{
		"repository": "staging",
		"target":     "releases",
		"items": []any{
			map[string]any{"package": "acme-billing", "version": "2.1.0"},
			map[string]any{"sha256": "sha256:ABC", "path": "v1"},
		},
	}
	if dryRun != nil {
		args["dry_run"] = *dryRun
	}

	return args
}

// TestTransferToolsPreviewUnlessDryRunIsFalse: both tools hand the request to
// the REST copy for the caller, preview by default, write only on an explicit
// dry_run=false and never force.
func TestTransferToolsPreviewUnlessDryRunIsFalse(t *testing.T) {
	for _, tc := range []struct {
		tool       string
		move       bool
		dryRun     *bool
		wantDryRun bool
	}{
		{"copy_artifacts", false, nil, true},
		{"copy_artifacts", false, new(true), true},
		{"copy_artifacts", false, new(false), false},
		{"move_artifacts", true, nil, true},
		{"move_artifacts", true, new(false), false},
	} {
		h := newHarness(t, fixtureDB())
		fake := &fakeCopyMover{resp: &api.TransferResponse{
			Operation: "copy",
			Source:    "staging",
			Target:    "releases",
			DryRun:    tc.wantDryRun,
			Copied:    1,
			Items: []promote.ItemReport{
				{Package: "acme-billing", Version: "2.1.0", Format: "npm", Copied: []promote.Artifact{{Name: "acme-billing"}}},
			},
		}}
		h.s.SetCopyMover(fake)

		out := h.callJSON(t, tc.tool, transferArgs(tc.dryRun))

		want := api.TransferRequest{
			Source: "staging", Target: "releases", Move: tc.move, DryRun: tc.wantDryRun,
			Items: []api.CopyItemInput{{Package: "acme-billing", Version: "2.1.0"}, {SHA256: "sha256:ABC", Path: "v1"}},
		}
		if fake.caller != "jane" || fake.got.Source != want.Source || fake.got.Target != want.Target ||
			fake.got.Move != want.Move || fake.got.DryRun != want.DryRun || fake.got.Force ||
			len(fake.got.Items) != 2 || fake.got.Items[0] != want.Items[0] || fake.got.Items[1] != want.Items[1] {
			t.Errorf("%s dry_run=%v: request %+v by %q, want %+v by jane", tc.tool, tc.dryRun, fake.got, fake.caller, want)
		}

		if out["content_trust"] != trustUntrusted || out["copied"] != float64(1) || out["dry_run"] != tc.wantDryRun {
			t.Errorf("%s: result %v", tc.tool, out)
		}
	}
}

// TestTransferToolsRefusals: a refusal reaches the model with its code and
// message, an internal failure stays generic.
func TestTransferToolsRefusals(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			"conflict",
			&api.TransferError{Status: http.StatusConflict, Code: "artifact_conflict", Message: "the target holds other content"},
			"artifact_conflict: the target holds other content",
		},
		{
			"forbidden",
			&api.TransferError{
				Status:  http.StatusForbidden,
				Code:    "forbidden",
				Message: "write access to the target repository is required",
			},
			"forbidden: write access to the target repository is required",
		},
		{
			"internal",
			&api.TransferError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "database error"},
			msgInternal,
		},
		{"unexpected", errors.New("pq: connection refused"), msgInternal},
	}

	for _, tc := range tests {
		h := newHarness(t, fixtureDB())
		h.s.SetCopyMover(&fakeCopyMover{err: tc.err})

		text, isErr := h.call(t, "copy_artifacts", transferArgs(nil))
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s: %q (isError %v), want an error with %q", tc.name, text, isErr, tc.want)
		}
	}

	h := newHarness(t, fixtureDB())
	fake := &fakeCopyMover{resp: &api.TransferResponse{}}
	h.s.SetCopyMover(fake)

	forced := transferArgs(new(false))
	forced["force"] = true

	if _, isErr := h.call(t, "copy_artifacts", forced); !isErr || fake.caller != "" {
		t.Errorf("force is not an argument of the tool: isError %v, transfer called by %q", isErr, fake.caller)
	}

	h = newHarness(t, fixtureDB())

	if text, isErr := h.call(t, "move_artifacts", transferArgs(nil)); !isErr || !strings.Contains(text, errTransferUnavailable.Error()) {
		t.Errorf("without a copyMover: %q (isError %v)", text, isErr)
	}
}
