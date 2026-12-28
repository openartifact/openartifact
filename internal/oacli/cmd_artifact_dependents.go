// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type dependentsOptions struct {
	version string
	paths   bool
	page    int
	limit   int
}

func artifactDependentsCmd(a *app) *cobra.Command {
	var opts dependentsOptions

	cmd := &cobra.Command{
		Use:               "dependents <repo> <id>",
		Short:             "List who declares a dependency on a Maven package",
		Args:              usageArgs(2, 2),
		ValidArgsFunction: positional(a.repoNames(), a.repoIDs("packages", "packages")),
		Run: func(_ *cobra.Command, args []string) {
			artifactDependents(a.client, args[0], args[1], opts, a.outFmt)
		},
	}

	cmd.Flags().StringVar(&opts.version, "version", "", "only declarations of this version, and unresolved ones")
	cmd.Flags().BoolVar(&opts.paths, "paths", false, "also list the chains from hosted packages")
	cmd.Flags().IntVar(&opts.page, "page", 1, "page of dependents")
	cmd.Flags().IntVar(&opts.limit, "limit", 50, "dependents per page (at most 200)")

	return cmd
}

type dependentEntry struct {
	Repository      string `json:"repository"`
	Name            string `json:"name"`
	Version         string `json:"version"`
	DeclaredVersion string `json:"declared_version"`
	Resolved        bool   `json:"resolved"`
	Scope           string `json:"scope"`
	Optional        bool   `json:"optional"`
}

type dependentsReply struct {
	Package           string             `json:"package"`
	Dependents        []dependentEntry   `json:"dependents"`
	Paths             [][]dependentEntry `json:"paths"`
	PathsTruncated    bool               `json:"paths_truncated"`
	HasMore           bool               `json:"has_more"`
	IncompleteSources int                `json:"incomplete_sources"`
}

func artifactDependents(client *Client, repo, id string, opts dependentsOptions, outFmt string) {
	q := url.Values{"page": {strconv.Itoa(opts.page)}, "limit": {strconv.Itoa(opts.limit)}}
	if opts.version != "" {
		q.Set("version", opts.version)
	}

	if opts.paths {
		q.Set("paths", "true")
	}

	path := "/api/v1/repositories/" + escape(repo) + "/packages/" + escape(id) + "/dependents?" + q.Encode()

	if outFmt == "json" {
		var raw map[string]any

		getJSON(client, path, &raw)
		printJSON(raw)

		return
	}

	var reply dependentsReply

	getJSON(client, path, &reply)
	writeDependents(os.Stdout, os.Stderr, reply, outFmt)
}

// writeDependents renders a reply: the dependents as a table on out, then the
// chains, one per line; notes go to notes.
func writeDependents(out, notes io.Writer, reply dependentsReply, outFmt string) {
	rows := make([]map[string]any, len(reply.Dependents))

	for i, d := range reply.Dependents {
		declared := d.DeclaredVersion
		if !d.Resolved {
			declared = strings.TrimSpace(declared + " (unresolved)")
		}

		scope := d.Scope
		if d.Optional {
			scope += " (optional)"
		}

		rows[i] = map[string]any{
			"repository": d.Repository, "name": d.Name, "version": d.Version, "declared": declared, "scope": scope,
		}
	}

	printTable(rows, []string{"REPOSITORY", "NAME", "VERSION", "DECLARED", "SCOPE"},
		[]string{"repository", "name", "version", "declared", "scope"}, outFmt)

	if len(reply.Paths) > 0 {
		fmt.Fprintln(out, "\nChains from hosted packages:")

		for _, chain := range reply.Paths {
			steps := make([]string, 0, len(chain)+1)
			for _, s := range chain {
				steps = append(steps, s.Repository+"/"+s.Name+":"+s.Version)
			}

			fmt.Fprintln(out, "  "+strings.Join(append(steps, reply.Package), " -> "))
		}
	}

	fmt.Fprintln(notes, "Declared in the stored poms, not a resolved build tree: mediation, exclusions and ranges are not applied.")

	if reply.HasMore {
		fmt.Fprintln(notes, "More dependents: use --page.")
	}

	if reply.PathsTruncated {
		fmt.Fprintln(notes, "The chains were cut at a size limit.")
	}

	if reply.IncompleteSources > 0 {
		fmt.Fprintf(notes, "%d poms could not be read completely; dependents may be missing.\n", reply.IncompleteSources)
	}
}
