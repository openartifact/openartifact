// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package formats

import (
	"github.com/openartifact/openartifact/internal/clientsetup"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/lifecycle"
	"github.com/openartifact/openartifact/internal/format/plugin"
	"github.com/openartifact/openartifact/internal/format/storage"
	formatxbps "github.com/openartifact/openartifact/internal/format/xbps"
	"github.com/openartifact/openartifact/internal/proxy"
)

// xbpsFormat is the registration of the xbps (Void Linux) format: hosted and
// proxy repositories. There are no group repositories: a merged index would have
// to be re-signed under a key of the group.
func xbpsFormat() plugin.Format {
	return plugin.Definition{
		ID: "xbps",
		NewHosted: func(d *plugin.Deps) (plugin.Hosted, error) {
			h := formatxbps.NewHTTPHandler(d.Log, d.DB, d.Served, d.BaseURL)
			if d.XbpsKeys != nil {
				h.SetKeys(d.XbpsKeys)
			}

			if regen, ok := lifecycle.Worker[formatxbps.Regenerator](d.Workers, "xbps"); ok {
				h.SetRegenerator(regen)
			}

			return h, nil
		},
		Supply:   plugin.NoAnalysis,
		Snippets: clientsetup.XbpsBuilder,
		Mirror:   plugin.ProxyOf(proxy.XbpsHooks),
		Merge:    plugin.NoGroup,
		Meta:     repoLifecycle("xbps", false),
		Store:    xbpsStorage(),
	}
}

// xbpsStorage describes how the generic engines treat xbps rows: the version
// metadata is the package's props.plist as JSON.
func xbpsStorage() storage.Storage {
	return storage.Storage{
		Trash:   storage.Trash{Kind: string(models.TrashKindXbps)},
		Cleanup: storage.Cleanup{VersionExpr: keyHead},
		Detail: storage.Detail{
			Description: fromV("short_desc"), License: fromV("license"), Homepage: fromV("homepage"),
			Info: []storage.InfoField{
				entry("architecture", fromV("architecture")), entry("maintainer", fromV("maintainer")),
				entry("installed_size", fromV("installed_size")), entry("pkgver", fromV("pkgver")),
			},
		},
		Promotion: storage.Promotion{Regen: storage.RegenXbps, Licenses: licenseList("sv.metadata->'license'")},
		Backup:    storage.Backup{Regen: storage.RegenXbps},
	}
}
