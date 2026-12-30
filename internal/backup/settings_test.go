// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/openartifact/openartifact/internal/dtrack"
)

// settingsDB is a fake with stored system settings.
type settingsDB struct {
	*fakeDB

	values map[string]string
}

func (d settingsDB) GetSystemSetting(_ context.Context, key string) (string, error) {
	return d.values[key], nil
}

func settingsEngine(t *testing.T, stored map[string]string) *Engine {
	t.Helper()

	engine, _ := newTestEngine(t, newFakeDB("dst"))
	engine.db = settingsDB{fakeDB: newFakeDB("dst"), values: stored}

	return engine
}

func TestGuardDependencyTrackEndpoint(t *testing.T) {
	const stored = `{"base_url":"https://dt.example","api_key":"sealed","project_name":"old"}`

	for _, tc := range []struct {
		name, archived, wantProject, wantKey string
		kept                                 bool
	}{
		{"same endpoint keeps the stored key", `{"base_url":"https://dt.example/","project_name":"new"}`, "new", "sealed", false},
		{"other endpoint is not restored", `{"base_url":"https://other.example"}`, "", "", true},
		{"unreadable archived value is not restored", `{`, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := map[string]string{dtrack.SettingGlobal: tc.archived}
			settingsEngine(t, map[string]string{dtrack.SettingGlobal: stored}).
				guardDependencyTrackEndpoint(context.Background(), settings)

			value, restored := settings[dtrack.SettingGlobal]
			if restored == tc.kept {
				t.Fatalf("restored settings = %q, %v", value, restored)
			}

			if tc.kept {
				return
			}

			var got dtrack.Settings
			if err := json.Unmarshal([]byte(value), &got); err != nil {
				t.Fatal(err)
			}

			if got.APIKey != tc.wantKey || got.ProjectName != tc.wantProject {
				t.Errorf("restored settings = %s", value)
			}
		})
	}
}
