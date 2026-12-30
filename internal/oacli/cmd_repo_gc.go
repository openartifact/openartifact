// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"
)

var (
	errGCGrace        = errors.New("--grace must be a duration in whole seconds, 0 or more (for example 24h or 90m)")
	errGCNotConfirmed = errors.New("garbage collection not confirmed")
	errGCNeedsYes     = errors.New("refusing to collect without confirmation and stdin is not a terminal")
)

// gcReport is the part of the registry-gc response the table output shows.
type gcReport struct {
	DryRun               bool  `json:"dry_run"`
	GracePeriodSeconds   int64 `json:"grace_period_seconds"`
	ManifestsDeleted     int   `json:"manifests_deleted"`
	ManifestsExpired     int   `json:"manifests_expired"`
	BlobRefsDeleted      int   `json:"blob_refs_deleted"`
	BlobsFreed           int   `json:"blobs_freed"`
	BytesFreed           int64 `json:"bytes_freed"`
	Failures             int   `json:"failures"`
	ManifestsMissingBody int   `json:"manifests_missing_body"`
	ManifestsSkipped     int   `json:"manifests_skipped"`
	Manifests            []struct {
		Image  string `json:"image"`
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"manifests"`
	Blobs []struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"blobs"`
	Truncated bool `json:"truncated"`
}

func repoGCCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gc <name>",
		Short: "Run garbage collection on a hosted Docker repository (administrators)",
		Long: "Delete the untagged manifests of a hosted Docker repository and the blobs only they used. " +
			"If the repository deletes expired images (honour_quay_expiry), images past their quay.expires-after time are deleted too, " +
			"even when tagged or younger than the grace period.\n\n" +
			"Without --yes it asks before deleting and refuses to run when stdin is not a terminal. " +
			"--dry-run only reports what would be deleted. The run continues on the server if the CLI is stopped.",
		Args:              usageArgs(1, 1),
		ValidArgsFunction: positional(a.repoNames()),
	}

	dryRun := cmd.Flags().Bool("dry-run", false, "Report what would be deleted and delete nothing")
	grace := cmd.Flags().String("grace", "",
		"Only delete untagged content older than this, e.g. 24h (default: the server setting; 0 = no grace period; "+
			"expired images are deleted regardless)")
	yes := cmd.Flags().BoolP("yes", "y", false, "Do not ask for confirmation")

	flagEnum(cmd, "grace", "24h", "72h", "168h")

	cmd.Run = func(cmd *cobra.Command, args []string) {
		body := map[string]any{"dry_run": *dryRun}

		if cmd.Flags().Changed("grace") {
			seconds, err := parseGrace(*grace)
			if err != nil {
				dief("%v", err)
			}

			body["grace_period_seconds"] = seconds
		}

		if !*dryRun && !*yes {
			noGrace := body["grace_period_seconds"] == int64(0)
			if err := confirmGC(args[0], noGrace, stdinIsTerminal(), stdinReader, stderrPrompt); err != nil {
				dief("%v", err)
			}
		}

		repoGC(a.client, args[0], a.outFmt, body)
	}

	return cmd
}

// parseGrace reads --grace as the API's whole seconds. A fraction is refused:
// rounding 500ms down would turn the grace period off.
func parseGrace(v string) (int64, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d%time.Second != 0 {
		return 0, errGCGrace
	}

	return int64(d / time.Second), nil
}

// confirmGC asks before a run that deletes.
func confirmGC(name string, noGrace, interactive bool, in *bufio.Reader, prompt func(string)) error {
	if !interactive {
		return fmt.Errorf("%w; pass --yes", errGCNeedsYes)
	}

	if noGrace {
		prompt("Warning: without a grace period, a push in progress and untagged manifests pulled by digest can be lost.\n")
	}

	prompt("If the repository deletes expired images, images past their quay.expires-after time are deleted too, " +
		"even when tagged or younger than the grace period.\n")

	return askYes(fmt.Sprintf("Delete the untagged manifests and unused blobs of %s?", name), errGCNotConfirmed, in, prompt)
}

func repoGC(client *Client, name, outFmt string, body map[string]any) {
	// The server answers only when the run is over, which can take far longer
	// than the default response-header timeout.
	slow := *client
	slow.httpClient = newHTTPClientWithHeaderTimeout(0)

	resp, err := slow.doJSON(http.MethodPost, repoPath(name, "registry-gc"), body)
	if err != nil {
		dief("%v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	checkOK(resp)

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		dief("reading response: %v", err)
	}

	if outFmt == formatJSON {
		printJSON(json.RawMessage(data))
		return
	}

	var report gcReport
	if err := json.Unmarshal(data, &report); err != nil {
		dief("decoding response: %v", err)
	}

	printGCReport(name, &report)
}

func printGCReport(repo string, r *gcReport) {
	w := newTabWriter()

	if len(r.Manifests) > 0 {
		_, _ = fmt.Fprintln(w, "IMAGE\tMANIFEST\tSIZE")
		for _, m := range r.Manifests {
			// The default image has no name of its own: it is pulled by the repository name.
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", printable(cmp.Or(m.Image, repo)), printable(m.Digest), humanBytes(m.Size))
		}

		_, _ = fmt.Fprintln(w)
		_ = w.Flush()
	}

	if len(r.Blobs) > 0 {
		_, _ = fmt.Fprintln(w, "BLOB\tSIZE")
		for _, b := range r.Blobs {
			_, _ = fmt.Fprintf(w, "%s\t%s\n", printable(b.Digest), humanBytes(b.Size))
		}

		_, _ = fmt.Fprintln(w)
		_ = w.Flush()
	}

	verb, freed := "Deleted", "Freed"
	if r.DryRun {
		verb, freed = "Would delete", "Would free up to"
	}

	fmt.Printf("%s %d manifests (%d expired) and %d blob records.\n", verb, r.ManifestsDeleted, r.ManifestsExpired, r.BlobRefsDeleted)
	fmt.Printf("%s %s in %d storage objects. Grace period: %s.\n",
		freed, humanBytes(r.BytesFreed), r.BlobsFreed, time.Duration(r.GracePeriodSeconds)*time.Second)

	if r.Truncated {
		fmt.Println("The lists above are truncated. The totals count more than is listed, " +
			"but a dry run counts at most 1,048,576 blob records.")
	}

	if r.Failures > 0 {
		fmt.Printf("Failures: %d (see the server log; a later cleanup pass retries storage deletions).\n", r.Failures)
	}

	if r.ManifestsMissingBody > 0 {
		fmt.Printf("Manifests with a missing body: %d. No blob is removed while any exists; "+
			"delete the manifests named in the server log.\n", r.ManifestsMissingBody)
	}

	if r.ManifestsSkipped > 0 {
		fmt.Printf("Manifests selected but not deleted: %d. They changed during the run or are tied to a manifest that stays; "+
			"the next run checks them again.\n", r.ManifestsSkipped)
	}

	if !r.DryRun && r.BlobsFreed > 0 {
		fmt.Println("The storage backend frees the bytes later, after blobDeletion.grace (24h by default).")
	}
}
