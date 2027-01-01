// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package formats

import (
	"github.com/openartifact/openartifact/internal/clientsetup"
	"github.com/openartifact/openartifact/internal/format/lifecycle"
	"github.com/openartifact/openartifact/internal/format/plugin"
	"github.com/openartifact/openartifact/internal/proxy"
)

// homebrewFormat is the registration of the homebrew format: proxy repositories
// of Homebrew's package index and bottles, which keep their files in the proxy
// cache and have no package rows (so no storage descriptor, and nothing for the
// recovery journal beyond the cache entries). There are no group repositories:
// Homebrew signs the index, so a merged one would be refused by brew.
func homebrewFormat() plugin.Format {
	return plugin.Definition{
		ID:        "homebrew",
		NewHosted: func(*plugin.Deps) (plugin.Hosted, error) { return noHosted{}, nil },
		Supply:    plugin.NoAnalysis,
		Snippets:  clientsetup.HomebrewBuilder,
		Mirror:    plugin.ProxyOf(proxy.HomebrewHooks),
		Merge:     plugin.NoGroup,
		Meta:      lifecycle.None,
		Store:     plugin.NoStorage,
	}
}
