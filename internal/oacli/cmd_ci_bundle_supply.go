// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// bundleBOMOut describes the BOM attached to a bundle.
type bundleBOMOut struct {
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size_bytes"`
	SpecVersion string `json:"spec_version"`
	Components  int    `json:"components"`
}

// bundlePushOut is the last push of a bundle to Dependency-Track.
type bundlePushOut struct {
	State          string `json:"state"`
	Detail         string `json:"detail"`
	ProjectUUID    string `json:"project_uuid,omitempty"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	Components     int    `json:"components"`
	Latest         bool   `json:"latest"`
	UpdatedAt      string `json:"updated_at"`
}

func (p bundlePushOut) text() string {
	s := fmt.Sprintf("Dependency-Track: %s, project %s %s", p.State, p.ProjectName, p.ProjectVersion)
	if p.State == "done" {
		s += fmt.Sprintf(", %d component(s)", p.Components)
	}

	if p.Latest {
		s += ", latest"
	}

	if p.Detail != "" {
		s += "\n" + p.Detail
	}

	return s
}

func bundleSBOMCmd(a *app) *cobra.Command {
	attach := &cobra.Command{
		Use:               "attach <name> <version> <file>",
		Short:             "Attach a CycloneDX JSON BOM to a draft bundle (- reads stdin)",
		Args:              usageArgs(3, 3),
		ValidArgsFunction: positional(nothing, nothing, files),
		RunE: func(_ *cobra.Command, args []string) error {
			out, err := bundleAttachBOM(a.client.context(), newCIAPI(a.client), args[0], args[1], args[2])
			if err != nil {
				return err
			}

			ciPrint(a.outFmt, out, fmt.Sprintf("Attached CycloneDX %s BOM with %d component(s), sha256:%s",
				out.SpecVersion, out.Components, out.SHA256))

			return nil
		},
	}

	get := &cobra.Command{
		Use:               "get <name> <version>",
		Short:             "Download the BOM attached to a bundle",
		Args:              usageArgs(2, 2),
		ValidArgsFunction: bundleNameVersion(),
	}
	dest := get.Flags().StringP("output", "o", "", "Write to this file instead of stdout")
	get.RunE = func(_ *cobra.Command, args []string) error {
		return bundleGetBOM(a.client.context(), newCIAPI(a.client), args[0], args[1], *dest)
	}

	remove := &cobra.Command{
		Use:               "remove <name> <version>",
		Short:             "Remove the BOM of a draft bundle",
		Args:              usageArgs(2, 2),
		ValidArgsFunction: bundleNameVersion(),
		RunE: func(_ *cobra.Command, args []string) error {
			err := newCIAPI(a.client).call(a.client.context(), http.MethodDelete, bundleAPIPath(args[0], args[1])+"/bom", nil, nil)
			if err != nil {
				return err
			}

			ciPrint(a.outFmt, map[string]bool{"removed": true}, "BOM removed")

			return nil
		},
	}

	return parentCmd("sbom", "Manage the CycloneDX BOM of a bundle", attach, get, remove)
}

func bundleAttachBOM(ctx context.Context, api *ciAPI, name, version, file string) (bundleBOMOut, error) {
	var (
		data []byte
		err  error
		out  bundleBOMOut
	)

	if file == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(file)
	}

	if err != nil {
		return out, fmt.Errorf("reading the BOM: %w", err)
	}

	err = api.send(ctx, http.MethodPut, bundleAPIPath(name, version)+"/bom", bytes.NewReader(data), int64(len(data)),
		http.Header{"Content-Type": {"application/vnd.cyclonedx+json"}}, &out)

	return out, err
}

func bundleGetBOM(ctx context.Context, api *ciAPI, name, version, dest string) error {
	apiPath := bundleAPIPath(name, version) + "/bom"

	resp, err := api.t.request(ctx, http.MethodGet, apiPath, nil, -1, nil)
	if err != nil {
		return fmt.Errorf("GET %s: %w", apiPath, redactURLError(err))
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return serverError(resp, "GET "+apiPath)
	}

	if dest != "" && dest != "-" {
		_, err = downloadTo(resp, dest, 0o644)
		return err
	}

	_, err = io.Copy(os.Stdout, resp.Body)

	return err
}

func bundleDTrackCmd(a *app) *cobra.Command {
	push := &cobra.Command{
		Use:               "push <name> <version>",
		Short:             "Push a sealed bundle to Dependency-Track",
		Args:              usageArgs(2, 2),
		ValidArgsFunction: bundleNameVersion(),
		RunE: func(_ *cobra.Command, args []string) error {
			var out bundlePushOut

			err := newCIAPI(a.client).call(a.client.context(), http.MethodPost,
				bundleAPIPath(args[0], args[1])+"/dependency-track/push", nil, &out)
			if err != nil {
				return err
			}

			ciPrint(a.outFmt, out, out.text())

			return nil
		},
	}

	status := &cobra.Command{
		Use:               "status <name> <version>",
		Short:             "Show the last push of a bundle to Dependency-Track",
		Args:              usageArgs(2, 2),
		ValidArgsFunction: bundleNameVersion(),
		RunE: func(_ *cobra.Command, args []string) error {
			var out struct {
				Configured bool           `json:"configured"`
				Push       *bundlePushOut `json:"push"`
			}

			err := newCIAPI(a.client).call(a.client.context(), http.MethodGet,
				bundleAPIPath(args[0], args[1])+"/dependency-track", nil, &out)
			if err != nil {
				return err
			}

			text := []string{"Dependency-Track: never pushed"}
			if out.Push != nil {
				text[0] = out.Push.text()
			}

			if !out.Configured {
				text = append(text, "Dependency-Track is not configured on the server")
			}

			ciPrint(a.outFmt, out, strings.Join(text, "\n"))

			return nil
		},
	}

	return parentCmd("dtrack", "Push bundles to Dependency-Track", push, status)
}
