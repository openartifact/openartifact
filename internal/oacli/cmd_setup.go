// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

// setupDoc is the answer of GET /api/v1/repositories/{name}/client-setup.
type setupDoc struct {
	Repository string `json:"repository"`
	Format     string `json:"format"`
	Type       string `json:"type"`
	BaseURL    string `json:"base_url"`
	Auth       struct {
		Secret   string `json:"secret"`
		Username string `json:"username"`
	} `json:"auth"`
	Clients []struct {
		Client      string `json:"client"`
		Configure   string `json:"configure"`
		Publish     string `json:"publish,omitempty"`
		Credentials *struct {
			Env   []string `json:"env,omitempty"`
			Files []string `json:"files,omitempty"`
			Note  string   `json:"note"`
		} `json:"credentials,omitempty"`
	} `json:"clients"`
}

func newSetupCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "setup <repo> [--client NAME]",
		Short: "Show how to point package clients at a repository",
		Long: "Print the repository's base URL and, for each client of its format (npm, pnpm and yarn for an npm " +
			"repository, pip and twine for PyPI, ...), the commands that configure and publish to it and where the " +
			"client keeps its credential. The snippets are the ones of the web UI and carry the placeholders <USERNAME> " +
			"and <TOKEN>, never a secret. --format json prints the server's document. Needs read access on the repository.",
		Example:           "  oa setup web\n  oa setup web --client npm\n  oa --format json setup pypi --client twine",
		Args:              usageArgs(1, 1),
		ValidArgsFunction: positional(a.repoNames()),
	}

	client := cmd.Flags().String("client", "", "Only this client, for example npm or twine (every client of the format by default)")

	cmd.RunE = func(c *cobra.Command, args []string) error {
		path := repoPath(args[0], "client-setup")
		if *client != "" {
			path += "?client=" + url.QueryEscape(*client)
		}

		var out setupDoc
		if err := newCIAPI(a.client).call(c.Context(), http.MethodGet, path, nil, &out); err != nil {
			return err
		}

		ciPrint(a.outFmt, out, setupText(out))

		return nil
	}

	return cmd
}

// setupText renders the document for a terminal.
func setupText(r setupDoc) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Repository %s (%s, %s)\nBase URL:   %s\n", r.Repository, r.Format, r.Type, r.BaseURL)
	fmt.Fprintf(&b, "Credential: %s; user name: %s\n", r.Auth.Secret, r.Auth.Username)

	for _, c := range r.Clients {
		fmt.Fprintf(&b, "\n== %s ==\n", c.Client)
		writeIndented(&b, c.Configure)

		if c.Publish != "" {
			b.WriteString("\nPublish:\n")
			writeIndented(&b, c.Publish)
		}

		if cr := c.Credentials; cr != nil {
			b.WriteString("\nCredential:\n")

			if len(cr.Env) > 0 {
				fmt.Fprintf(&b, "  environment: %s\n", strings.Join(cr.Env, ", "))
			}

			if len(cr.Files) > 0 {
				fmt.Fprintf(&b, "  files:       %s\n", strings.Join(cr.Files, ", "))
			}

			fmt.Fprintf(&b, "  %s\n", cr.Note)
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

// writeIndented writes text with every non-empty line indented by two spaces.
func writeIndented(b *strings.Builder, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		if line != "" {
			b.WriteString("  ")
			b.WriteString(line)
		}

		b.WriteByte('\n')
	}
}
