// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration && !noai

package backup

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/ai"
	"github.com/openartifact/openartifact/internal/storage"
)

func (d policyDB) exec(t *testing.T, query string, args ...any) {
	t.Helper()

	_, err := d.sql.ExecContext(context.Background(), query, args...)
	must(t, err)
}

// Credentials the target holds stay with the endpoints they were given for, and
// storage tiers follow a backend the target already has under the same name.
func TestRestoreKeepsTheTargetsCredentialsAndBackends(t *testing.T) {
	src, dst := newPolicyDB(t), newPolicyDB(t)

	store, err := storage.NewFilesystemStore(t.TempDir())
	must(t, err)

	const setting = `INSERT INTO system_settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`

	src.exec(t, setting, "ai.enabled", "true")
	src.exec(t, setting, "ai.base_url", "https://ai.archive.example/v1")
	src.exec(t, setting, "dependency_track.global", `{"enabled":true,"base_url":"https://dt.archive.example"}`)

	repo := src.repo(t, "files", "raw", "hosted")
	src.exec(t, `INSERT INTO repository_dependency_track (repository_id, base_url, enabled)
		VALUES ($1, 'https://dt.override.example', true)`, repo.ID)

	const backend = `INSERT INTO storage_backends (name, kind) VALUES ('cold', 'filesystem')`

	src.exec(t, backend)
	src.exec(t, `INSERT INTO storage_tiers (name, backend_id, rank)
		SELECT 'cold', id, 1 FROM storage_backends WHERE name = 'cold'`)
	dst.exec(t, backend)

	const targetDT = `{"enabled":true,"base_url":"https://dt.target.example","api_key":"sealed"}`

	dst.exec(t, setting, "dependency_track.global", targetDT)

	transfer(t, src, dst, store, func(e *Engine) {
		e.SetAIEnv(ai.Settings{Config: ai.Config{Provider: "openai", APIKey: "from-env"}})
	})

	for _, tc := range []struct{ name, query, want string }{
		{"AI base URL is not taken over", `SELECT count(*)::text FROM system_settings WHERE key = 'ai.base_url'`, "0"},
		{"AI is left disabled", `SELECT value FROM system_settings WHERE key = 'ai.enabled'`, "false"},
		{"Dependency-Track keeps the target settings", `SELECT value FROM system_settings WHERE key = 'dependency_track.global'`, targetDT},
		{"override loses its endpoint", `SELECT base_url || ':' || enabled::text FROM repository_dependency_track`, ":false"},
		{"tier follows the existing backend", `SELECT b.name FROM storage_tiers t JOIN storage_backends b ON b.id = t.backend_id`, "cold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dst.one(t, tc.query); got != tc.want {
				t.Errorf("%s = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}
