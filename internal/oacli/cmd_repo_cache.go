// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"
)

var errCacheDays = errors.New("expected a number of days of at least 1, or off")

// parseCacheDays maps a --cache-max-*-days value to its JSON form: null for off.
func parseCacheDays(v string) (any, error) {
	if v == "off" {
		return nil, nil //nolint:nilnil // nil is the JSON null that switches the setting off
	}

	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return nil, errCacheDays
	}

	return n, nil
}

// repoCacheCmd administers the cache of a proxy repository.
func repoCacheCmd(a *app) *cobra.Command {
	return parentCmd("cache", "Manage the cached files of a proxy repository",
		repoCachePreviewCmd(a),
		repoCacheRemoveCmd(a),
	)
}

func repoCachePreviewCmd(a *app) *cobra.Command {
	var maxAge, maxIdle int

	cmd := leafCmd("preview <repo>", "Count the cached files retention would delete now (nothing is changed)",
		1, 1, []completer{a.repoNames()}, nil)
	cmd.Flags().IntVar(&maxAge, "max-age-days", 0, "Try this cache_max_age_days instead of the stored settings")
	cmd.Flags().IntVar(&maxIdle, "max-idle-days", 0, "Try this cache_max_idle_days instead of the stored settings")
	cmd.Run = func(cmd *cobra.Command, args []string) {
		body := map[string]any{}
		if cmd.Flags().Changed("max-age-days") {
			body["cache_max_age_days"] = maxAge
		}

		if cmd.Flags().Changed("max-idle-days") {
			body["cache_max_idle_days"] = maxIdle
		}

		res := sendJSON(a.client, http.MethodPost, repoPath(args[0], "proxy-cache/retention/dry-run"), body, http.StatusOK)
		printCacheCount(res, a.outFmt, "Would delete")
	}

	return cmd
}

func repoCacheRemoveCmd(a *app) *cobra.Command {
	var pkg, version string

	cmd := leafCmd("rm <repo> [<file-id>]",
		"Remove one cached file (its id from 'oa repo packages'), or every cached file of --package and --version",
		1, 2, []completer{a.repoNames()}, nil)
	cmd.Flags().StringVar(&pkg, "package", "", "Package whose cached files to remove")
	cmd.Flags().StringVar(&version, "version", "", "Version of --package")
	cmd.Run = func(_ *cobra.Command, args []string) {
		var path string

		switch {
		case len(args) == 2 && pkg == "" && version == "":
			path = repoPath(args[0], "proxy-cache/"+escape(args[1]))
		case len(args) == 1 && pkg != "" && version != "":
			path = repoPath(args[0], "proxy-cache") + "?" + url.Values{"package": {pkg}, "version": {version}}.Encode()
		default:
			dief("give either a file id, or both --package and --version")
		}

		printCacheCount(sendJSON(a.client, http.MethodDelete, path, nil, http.StatusOK), a.outFmt, "Removed")
	}

	return cmd
}

func printCacheCount(res map[string]any, outFmt, verb string) {
	if outFmt == "json" {
		printJSON(res)
		return
	}

	fmt.Printf("%s %s cached files, %s bytes.\n", verb, cell(res["files"]), cell(res["bytes"]))
}
