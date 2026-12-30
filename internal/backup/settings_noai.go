// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build noai

package backup

import "context"

type aiEnvironment struct{}

// guardAIEndpoint keeps the AI endpoint of this server: a build without AI
// cannot tell which key a later build would send to an archived one.
func (e *Engine) guardAIEndpoint(ctx context.Context, settings map[string]string) {
	for _, key := range []string{"ai.provider", "ai.base_url"} {
		archived, ok := settings[key]
		if !ok {
			continue
		}

		if stored, err := e.db.GetSystemSetting(ctx, key); err == nil && stored == archived {
			continue
		}

		delete(settings, key)
		settings["ai.enabled"] = "false"

		e.log.Warnw("keeping this server's AI endpoint and leaving AI disabled", "setting", key)
	}
}
