// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/openartifact/openartifact/internal/database/models"
	pkgnpm "github.com/openartifact/openartifact/pkg/npm"
)

const latestTag = "latest"

// WithLatest returns tags with a "latest" entry. npm resolves a request without
// a version by it, so a package that has versions always needs one: when no
// live version carries the stored tag (it was deleted or trashed, or the tag was
// never set), the best of versions stands in. The stored tag is left as it is
// and applies again once its version is restored. versions are all live versions
// of the package; tags is not changed.
func WithLatest(tags map[string]string, versions []*models.NPMVersion) map[string]string {
	if tags[latestTag] != "" || len(versions) == 0 {
		return tags
	}

	out := make(map[string]string, len(tags)+1)
	maps.Copy(out, tags)

	out[latestTag] = pkgnpm.Latest(func(yield func(string, bool) bool) {
		for _, v := range versions {
			if !yield(v.Version, IsDeprecated(v.ManifestJSON)) {
				return
			}
		}
	})

	return out
}

// IsDeprecated reports whether a manifest carries a deprecation message.
func IsDeprecated(manifest []byte) bool {
	var m struct {
		Deprecated any `json:"deprecated"`
	}

	if err := json.Unmarshal(manifest, &m); err != nil {
		return false
	}

	msg, _ := m.Deprecated.(string)

	return msg != ""
}

// distTagsStore is the part of the database DistTags needs.
type distTagsStore interface {
	GetNPMDistTags(ctx context.Context, packageID string) (map[string]string, error)
	GetNPMVersionsByPackage(ctx context.Context, packageID string) ([]*models.NPMVersion, error)
}

// DistTags reads the dist-tags of a package as clients see them (WithLatest).
func DistTags(ctx context.Context, db distTagsStore, packageID string) (map[string]string, error) {
	tags, err := db.GetNPMDistTags(ctx, packageID)
	if err != nil {
		return nil, fmt.Errorf("get npm dist-tags: %w", err)
	}

	if tags[latestTag] != "" {
		return tags, nil
	}

	versions, err := db.GetNPMVersionsByPackage(ctx, packageID)
	if err != nil {
		return nil, fmt.Errorf("get npm versions: %w", err)
	}

	return WithLatest(tags, versions), nil
}
