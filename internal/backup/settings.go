// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/dtrack"
)

// An archive carries the endpoints of services but not their credentials. A
// restore must not pair an archived endpoint with a credential this server
// already holds, the rule the admin API applies to a configuration change.

// restoreSystemSettings restores the server settings as one set, since whether
// an endpoint may be taken over depends on all of them.
func (e *Engine) restoreSystemSettings(ctx context.Context, r io.Reader, st *restoreState) error {
	settings := map[string]string{}

	for row, err := range decodeEach[*struct{ Key, Value string }](r) {
		if err != nil {
			return fmt.Errorf("failed to decode %s: %w", tableSystemSettings, err)
		}

		if row != nil {
			settings[row.Key] = row.Value
		}
	}

	e.guardAIEndpoint(ctx, settings)
	e.guardDependencyTrackEndpoint(ctx, settings)

	for _, key := range slices.Sorted(maps.Keys(settings)) {
		k, _ := json.Marshal(key)           //nolint:errchkjson // a string always marshals
		v, _ := json.Marshal(settings[key]) //nolint:errchkjson // a string always marshals
		e.restoreConfigRow(ctx, st, tableSystemSettings, map[string]json.RawMessage{"key": k, "value": v})
	}

	return nil
}

// dependencyTrackEndpoint is the URL of a stored global Dependency-Track
// configuration and whether it holds an API key.
func dependencyTrackEndpoint(value string) (string, bool) {
	var s dtrack.Settings
	if value != "" && json.Unmarshal([]byte(value), &s) != nil {
		return "", true // unreadable: assume there is a key to protect
	}

	return strings.TrimRight(s.BaseURL, "/"), s.APIKey != ""
}

func (e *Engine) storedDependencyTrack(ctx context.Context) (string, bool) {
	value, err := e.db.GetSystemSetting(ctx, dtrack.SettingGlobal)
	if err != nil {
		e.log.Warnw("failed to read the Dependency-Track settings", "error", err)
		return "", true
	}

	return dependencyTrackEndpoint(value)
}

// guardDependencyTrackEndpoint keeps this server's Dependency-Track
// configuration when the archived one names another endpoint than the one its
// API key is for.
func (e *Engine) guardDependencyTrackEndpoint(ctx context.Context, settings map[string]string) {
	archived, ok := settings[dtrack.SettingGlobal]
	if !ok {
		return
	}

	current, hasKey := e.storedDependencyTrack(ctx)
	if next, _ := dependencyTrackEndpoint(archived); hasKey && next != current {
		delete(settings, dtrack.SettingGlobal)
		e.log.Warnw("the archived Dependency-Track settings name another endpoint than the one the stored API key is for; " +
			"keeping this server's settings")
	}
}

// guardDependencyTrackOverride stops a repository override from sending the
// global API key, which it inherits, to an endpoint of its own.
func (e *Engine) guardDependencyTrackOverride(ctx context.Context, row map[string]json.RawMessage) {
	var baseURL string
	if json.Unmarshal(row["base_url"], &baseURL) != nil || baseURL == "" {
		return
	}

	current, hasKey := e.storedDependencyTrack(ctx)
	if !hasKey || strings.TrimRight(baseURL, "/") == current {
		return
	}

	delete(row, "base_url")
	row["enabled"] = json.RawMessage("false")

	e.log.Warnw("a Dependency-Track override names another endpoint than the one the global API key is for; "+
		"restoring it disabled and without the endpoint", "repository_id", string(row["repository_id"]))
}
