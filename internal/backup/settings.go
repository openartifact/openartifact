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

	e.guardSettings(ctx, settings)

	for _, key := range slices.Sorted(maps.Keys(settings)) {
		k, _ := json.Marshal(key)           //nolint:errchkjson // a string always marshals
		v, _ := json.Marshal(settings[key]) //nolint:errchkjson // a string always marshals
		e.restoreConfigRow(ctx, st, tableSystemSettings, map[string]json.RawMessage{"key": k, "value": v})
	}

	return nil
}

// guardSettings rewrites the archived settings so that no credential this server
// holds is paired with another endpoint.
func (e *Engine) guardSettings(ctx context.Context, settings map[string]string) {
	e.guardAIEndpoint(ctx, settings)
	e.dropDormantAIKey(ctx, settings)
	e.guardDependencyTrackEndpoint(ctx, settings)
}

// dropDormantAIKey clears a stored AI key that is not in use yet when the
// restore both brings it into use, by saving ai.enabled, and changes the stored
// endpoint it was saved with.
func (e *Engine) dropDormantAIKey(ctx context.Context, settings map[string]string) {
	if _, ok := settings[settingAIEnabled]; !ok {
		return
	}

	if enabled, err := e.db.GetSystemSetting(ctx, settingAIEnabled); err != nil || enabled != "" {
		return
	}

	if key, err := e.db.GetSystemSetting(ctx, settingAIAPIKey); err != nil || key == "" {
		return
	}

	for _, field := range []string{settingAIProvider, settingAIBaseURL} {
		written, ok := settings[field]
		if !ok {
			continue
		}

		if stored, err := e.db.GetSystemSetting(ctx, field); err != nil || stored != written {
			settings[settingAIAPIKey] = ""
			e.log.Warnw("clearing the stored AI key, which was not in use: the restore changes the endpoint it was saved with")

			return
		}
	}
}

// The AI settings the guards judge and write. Builds without AI lack the ai
// package, which names them too.
const (
	settingAIEnabled  = "ai.enabled"
	settingAIProvider = "ai.provider"
	settingAIBaseURL  = "ai.base_url"
	settingAIAPIKey   = "ai.api_key"
)

// keepAIEndpoint rewrites the archived settings so that this server's provider
// and base URL stay in force, and switches AI off.
func (e *Engine) keepAIEndpoint(ctx context.Context, settings map[string]string) {
	enabled, err := e.db.GetSystemSetting(ctx, settingAIEnabled)

	for _, key := range []string{settingAIProvider, settingAIBaseURL} {
		stored, storedErr := e.db.GetSystemSetting(ctx, key)
		if err == nil && enabled == "" && storedErr == nil && stored != "" {
			// A stored field only counts once ai.enabled is saved, which happens
			// below: emptying it keeps the environment's endpoint in force.
			settings[key] = ""
		} else {
			delete(settings, key)
		}
	}

	settings[settingAIEnabled] = "false"
}

// storedDependencyTrack is this server's global Dependency-Track configuration,
// its API key still sealed.
func (e *Engine) storedDependencyTrack(ctx context.Context) (dtrack.Settings, error) {
	var s dtrack.Settings

	value, err := e.db.GetSystemSetting(ctx, dtrack.SettingGlobal)
	if err != nil {
		return s, fmt.Errorf("read the Dependency-Track settings: %w", err)
	}

	if value != "" {
		if err := json.Unmarshal([]byte(value), &s); err != nil {
			return s, fmt.Errorf("decode the Dependency-Track settings: %w", err)
		}
	}

	return s, nil
}

func sameDependencyTrackEndpoint(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

// guardDependencyTrackEndpoint keeps this server's Dependency-Track API key
// with the archived configuration when both name the same endpoint, and keeps
// this server's whole configuration otherwise.
func (e *Engine) guardDependencyTrackEndpoint(ctx context.Context, settings map[string]string) {
	archived, ok := settings[dtrack.SettingGlobal]
	if !ok {
		return
	}

	stored, err := e.storedDependencyTrack(ctx)
	if err != nil {
		delete(settings, dtrack.SettingGlobal)
		e.log.Warnw("keeping this server's Dependency-Track settings", "error", err)

		return
	}

	if stored.APIKey == "" {
		return
	}

	var next dtrack.Settings
	if archived != "" {
		err = json.Unmarshal([]byte(archived), &next)
	}

	if err != nil || !sameDependencyTrackEndpoint(next.BaseURL, stored.BaseURL) {
		delete(settings, dtrack.SettingGlobal)
		e.log.Warnw("the archived Dependency-Track settings name another endpoint than the one the stored API key is for; " +
			"keeping this server's settings")

		return
	}

	// Written from what was compared, with the key this server holds.
	next.APIKey = stored.APIKey
	merged, _ := json.Marshal(next) //nolint:errchkjson,gosec // plain struct; APIKey is the sealed value
	settings[dtrack.SettingGlobal] = string(merged)
}

// guardDependencyTrackOverride stops a repository override from sending the
// global API key, which it inherits, to an endpoint of its own.
func (e *Engine) guardDependencyTrackOverride(ctx context.Context, row map[string]json.RawMessage) {
	raw, ok := row["base_url"]
	if !ok {
		return
	}

	var baseURL string

	decodeErr := json.Unmarshal(raw, &baseURL)
	if decodeErr == nil && baseURL == "" {
		return
	}

	stored, err := e.storedDependencyTrack(ctx)
	if err == nil && (stored.APIKey == "" || (decodeErr == nil && sameDependencyTrackEndpoint(baseURL, stored.BaseURL))) {
		return
	}

	delete(row, "base_url")
	row["enabled"] = json.RawMessage("false")

	e.log.Warnw("a Dependency-Track override names another endpoint than the one the global API key is for; "+
		"restoring it disabled and without the endpoint", "archived_repository_id", string(row["repository_id"]))
}
