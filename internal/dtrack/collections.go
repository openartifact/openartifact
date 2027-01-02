// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package dtrack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

const collectionLatestChildren = "AGGREGATE_LATEST_VERSION_CHILDREN"

// ErrProjectIdentity indicates invalid or unexpected project coordinates.
var ErrProjectIdentity = errors.New("dependency-track: unexpected project identity")

// ErrCollectionConflict indicates a name already used by an incompatible project.
var ErrCollectionConflict = errors.New("dependency-track: name belongs to a different project type")

// RemoteProject contains the identity and parent information needed for grouping.
type RemoteProject struct {
	UUID            string `json:"uuid"`
	Name            string `json:"name"`
	Version         string `json:"version"`
	CollectionLogic string `json:"collectionLogic"` //nolint:tagliatelle // Dependency-Track uses this exact external API field name.
	Parent          *struct {
		UUID string `json:"uuid"`
	} `json:"parent"`
}

func (p RemoteProject) identityMatches(name, version string) bool {
	id, err := uuid.Parse(p.UUID)

	return err == nil && id != uuid.Nil && p.Name == name && p.Version == version
}

// LookupProject verifies both the remote project's coordinates and UUID.
func (c *Client) LookupProject(ctx context.Context, name, version string) (RemoteProject, error) {
	q := url.Values{"name": {name}}
	if version != "" {
		q.Set("version", version)
	}

	var p RemoteProject

	if err := c.getJSON(ctx, "project lookup", "/api/v1/project/lookup", q, &p); err != nil {
		return RemoteProject{}, err
	}

	if !p.identityMatches(name, version) {
		return RemoteProject{}, ErrProjectIdentity
	}

	return p, nil
}

// EnsureVersionCollection looks up a versionless top-level collection or
// creates it. It never modifies an existing project.
func (c *Client) EnsureVersionCollection(ctx context.Context, name string) (RemoteProject, error) {
	if name == "" || strings.TrimSpace(name) != name || len(name) > maxProjectField {
		return RemoteProject{}, ErrProjectIdentity
	}

	p, err := c.LookupProject(ctx, name, "")
	if errors.Is(err, ErrNotFound) {
		p, err = c.createVersionCollection(ctx, name)
	}

	if err != nil {
		return RemoteProject{}, err
	}

	if !p.identityMatches(name, "") {
		return RemoteProject{}, ErrProjectIdentity
	}

	if p.CollectionLogic != collectionLatestChildren || p.Parent != nil {
		return RemoteProject{}, ErrCollectionConflict
	}

	return p, nil
}

func (c *Client) createVersionCollection(ctx context.Context, name string) (RemoteProject, error) {
	body, err := json.Marshal(map[string]string{"name": name, "collectionLogic": collectionLatestChildren})
	if err != nil {
		return RemoteProject{}, fmt.Errorf("encode collection: %w", err)
	}

	data, err := c.do(ctx, "create collection", http.MethodPut, c.endpoint("/api/v1/project", nil),
		bytes.NewReader(body), "application/json")

	var he *HTTPError

	if errors.As(err, &he) && he.Status == http.StatusConflict {
		return c.LookupProject(ctx, name, "")
	}

	if err != nil {
		return RemoteProject{}, err
	}

	var p RemoteProject

	if err := json.Unmarshal(data, &p); err != nil {
		return RemoteProject{}, fmt.Errorf("dependency-track create collection: decode response: %w", err)
	}

	return p, nil
}
