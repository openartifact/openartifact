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
	enabled, enabledErr := e.db.GetSystemSetting(ctx, settingAIEnabled)

	for _, key := range []string{settingAIProvider, settingAIBaseURL} {
		archived, ok := settings[key]
		if !ok {
			continue
		}

		// A stored endpoint is only in force once ai.enabled is saved.
		stored, err := e.db.GetSystemSetting(ctx, key)
		if err == nil && enabledErr == nil && stored == archived && (archived == "" || enabled != "") {
			continue
		}

		e.keepAIEndpoint(ctx, settings)
		e.log.Warnw("keeping this server's AI endpoint and leaving AI disabled", "setting", key)

		return
	}
}
