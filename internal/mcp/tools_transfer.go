// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"context"
	"errors"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/middleware"
)

// copy_artifacts and move_artifacts run the copy and move of the REST routes
// (api.CopyMoveHandler.Transfer): the same permission checks, refusals, audit
// events and webhooks. Unlike the REST body, dry_run defaults to true, so a
// write needs an explicit dry_run: false; force is not offered.

var errTransferUnavailable = errors.New("copy and move are not available on this server")

// transferItemIn is one item of copy_artifacts and move_artifacts.
//
//nolint:lll // jsonschema descriptions must stay on the tag line
type transferItemIn struct {
	Package string `json:"package,omitempty" jsonschema:"Package name, with version: every live file of that package version"`
	Version string `json:"version,omitempty" jsonschema:"Package version, with package"`
	SHA256  string `json:"sha256,omitempty"  jsonschema:"Instead of package and version: the sha256 of one artifact (for docker the manifest digest)"`
	Path    string `json:"path,omitempty"    jsonschema:"With sha256: the path of the artifact when several share the digest (for docker a tag)"`
}

// transferIn is the input of copy_artifacts and move_artifacts.
//
//nolint:lll // jsonschema descriptions must stay on the tag line
type transferIn struct {
	Repository string           `json:"repository"        jsonschema:"Source repository name (hosted)"`
	Target     string           `json:"target"            jsonschema:"Target repository name (hosted, same format as the source)"`
	Items      []transferItemIn `json:"items"             jsonschema:"1 to 500 items, each a package and version or a sha256 with an optional path"`
	DryRun     *bool            `json:"dry_run,omitempty" jsonschema:"Default true: report what would happen and change nothing. Pass false only after the user confirmed the dry-run report."`
}

// transferResult is the report of copy_artifacts and move_artifacts.
type transferResult struct {
	provenance
	api.TransferResponse
}

func (s *Server) registerTransferTools() {
	addTool(s, &sdk.Tool{
		Name:  "copy_artifacts",
		Title: "Copy artifacts",
		Description: "Copy package versions or artifacts from a hosted repository into another hosted repository of the same " +
			"format, for example to promote a build from staging to releases. dry_run defaults to true: the call reports what " +
			"would happen and changes nothing. Show that report to the user and call again with dry_run=false only once they " +
			"confirm. The report counts copied, existing (the target already holds the same content; nothing is written) and " +
			"replaced artifacts, and lists them per item. All items succeed or none does. Different content at the same " +
			"coordinates in the target is a conflict and nothing is changed; replacing it is left to an administrator in the " +
			"UI or CLI. Proxy and group repositories, another format, quarantined sources and license policies of the target " +
			"are refused. Requires read on the source at each artifact's path and write on the target.",
		Annotations: &sdk.ToolAnnotations{
			Title:           "Copy artifacts",
			ReadOnlyHint:    false,
			DestructiveHint: new(false),
			IdempotentHint:  true, // the same content again is reported as existing
			OpenWorldHint:   new(false),
		},
	}, true, func(ctx context.Context, in transferIn) (transferResult, error) { return s.transfer(ctx, in, false) })

	addTool(s, &sdk.Tool{
		Name:  "move_artifacts",
		Title: "Move artifacts",
		Description: "Move package versions or artifacts from a hosted repository into another hosted repository of the same " +
			"format: they are copied, then the source files go to the source repository's trash (restorable within its " +
			"retention), in one transaction. dry_run defaults to true: the call reports what would happen and changes nothing. " +
			"Show that report to the user and call again with dry_run=false only once they confirm. The report is the one of " +
			"copy_artifacts plus moved, the number of source artifacts taken out. Refused, with nothing changed, when a " +
			"sealed release bundle holds a file, when the version is a release of a source with immutable releases, and in " +
			"every case copy_artifacts refuses. Requires read and delete on the source at each artifact's path and write on " +
			"the target.",
		Annotations: &sdk.ToolAnnotations{
			Title:           "Move artifacts",
			ReadOnlyHint:    false,
			DestructiveHint: new(true), // the source files go to the trash
			IdempotentHint:  false,
			OpenWorldHint:   new(false),
		},
	}, true, func(ctx context.Context, in transferIn) (transferResult, error) { return s.transfer(ctx, in, true) })
}

func (s *Server) transfer(ctx context.Context, in transferIn, move bool) (transferResult, error) {
	if s.copyMover == nil {
		return transferResult{}, errTransferUnavailable
	}

	items := make([]api.CopyItemInput, len(in.Items))
	for i, it := range in.Items {
		items[i] = api.CopyItemInput{Package: it.Package, Version: it.Version, SHA256: it.SHA256, Path: it.Path}
	}

	resp, err := s.copyMover.Transfer(ctx, middleware.PrincipalFromContext(ctx), api.TransferRequest{
		Source: in.Repository, Target: in.Target, Items: items, Move: move, DryRun: in.DryRun == nil || *in.DryRun,
	})
	if err != nil {
		return transferResult{}, s.transferToolError(err)
	}

	return transferResult{provenance: newProvenance(), TransferResponse: *resp}, nil
}

// transferToolError turns a refusal into a tool error the model can explain: the
// REST error code and message. Internal failures were logged by Transfer and
// stay generic.
func (s *Server) transferToolError(err error) error {
	te, ok := errors.AsType[*api.TransferError](err)
	if !ok {
		return s.internalError("transfer", err)
	}

	if te.Status >= http.StatusInternalServerError && te.Status != http.StatusInsufficientStorage {
		return errInternal
	}

	return errors.New(te.Code + ": " + te.Message) //nolint:err113 // the message is the answer to the model
}
