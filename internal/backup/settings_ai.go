// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package backup

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/ai"
)

// aiEnvironment is the env/YAML AI configuration of this server.
type aiEnvironment struct{ env ai.Settings }

// SetAIEnv tells the engine the env/YAML AI configuration, which a restore
// needs to know where the key in force is sent.
func (e *Engine) SetAIEnv(env ai.Settings) { e.ai.env = env }

// restoredSettings reads the archived settings over the stored ones, with AI
// switched on so that every stored field counts.
type restoredSettings struct {
	stored   ai.SettingReader
	archived map[string]string
}

func (r restoredSettings) GetSystemSetting(ctx context.Context, key string) (string, error) {
	if key == ai.SettingEnabled {
		return "true", nil
	}

	// An archived empty value is written too.
	if v, ok := r.archived[key]; ok {
		return v, nil
	}

	return r.stored.GetSystemSetting(ctx, key)
}

// guardAIEndpoint keeps the AI provider and base URL of this server, and
// switches AI off, when it has an API key and the archived ones are another
// endpoint than the key is for.
func (e *Engine) guardAIEndpoint(ctx context.Context, settings map[string]string) {
	// Without an AI setting in the archive, the restore changes nothing here.
	if !slices.ContainsFunc(slices.Collect(maps.Keys(settings)), func(k string) bool { return strings.HasPrefix(k, "ai.") }) {
		return
	}

	before, errBefore := ai.LoadSettingsChecked(ctx, e.db, e.ai.env)
	after, errAfter := ai.LoadSettingsChecked(ctx, restoredSettings{stored: e.db, archived: settings}, e.ai.env)

	unreadable := errBefore != nil || errAfter != nil
	moved := ai.EffectiveBaseURL(after.Config.Provider, after.Config.BaseURL) !=
		ai.EffectiveBaseURL(before.Config.Provider, before.Config.BaseURL)

	hasKey := before.Config.APIKey != "" || after.Config.APIKey != ""

	if !unreadable && (!hasKey || !moved) {
		return
	}

	e.keepAIEndpoint(ctx, settings)

	e.log.Warnw("the archived AI endpoint differs from the one this server's API key is for; " +
		"keeping this server's endpoint and leaving AI disabled")
}
