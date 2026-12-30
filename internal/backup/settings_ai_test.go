// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package backup

import (
	"context"
	"maps"
	"testing"

	"github.com/openartifact/openartifact/internal/ai"
)

// The guard judges the settings as they will be written, empty values included.
func TestGuardAIEndpoint(t *testing.T) {
	const target = "https://ai.target.example/v1"

	saved := map[string]string{ai.SettingEnabled: "true", ai.SettingBaseURL: target, ai.SettingAPIKey: "sealed"}

	for _, tc := range []struct {
		name                   string
		stored, archived, want map[string]string
	}{
		{
			"an empty base URL moves the key to the default endpoint",
			saved,
			map[string]string{ai.SettingBaseURL: ""},
			map[string]string{ai.SettingEnabled: "false"},
		},
		{
			"the same endpoint is restored",
			saved,
			map[string]string{ai.SettingBaseURL: target},
			map[string]string{ai.SettingBaseURL: target},
		},
		{
			"a server without saved settings keeps the environment's endpoint",
			map[string]string{ai.SettingBaseURL: target},
			map[string]string{ai.SettingEnabled: "true"},
			map[string]string{ai.SettingEnabled: "false", ai.SettingBaseURL: ""},
		},
		{
			"a key not in use yet is cleared when its endpoint is emptied",
			map[string]string{ai.SettingBaseURL: target, ai.SettingAPIKey: "sealed"},
			map[string]string{ai.SettingEnabled: "true"},
			map[string]string{ai.SettingEnabled: "false", ai.SettingBaseURL: "", ai.SettingAPIKey: ""},
		},
		{
			"a key not in use yet is cleared when the archive moves to the environment's endpoint",
			map[string]string{ai.SettingBaseURL: target, ai.SettingAPIKey: "sealed"},
			map[string]string{ai.SettingEnabled: "true", ai.SettingBaseURL: ""},
			map[string]string{ai.SettingEnabled: "true", ai.SettingBaseURL: "", ai.SettingAPIKey: ""},
		},
		{
			"an archive without AI settings changes nothing",
			map[string]string{ai.SettingBaseURL: target},
			map[string]string{},
			map[string]string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := settingsEngine(t, tc.stored)
			engine.SetAIEnv(ai.Settings{Config: ai.Config{APIKey: "from-env"}})

			got := maps.Clone(tc.archived)
			engine.guardSettings(context.Background(), got)

			if !maps.Equal(got, tc.want) {
				t.Errorf("settings to write = %v, want %v", got, tc.want)
			}
		})
	}
}
