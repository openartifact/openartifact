// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"encoding/json"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The fake holds no configuration rows, proxy cache or docker reference index.

func (d *fakeDB) ExportConfigRows(context.Context, string, func([]byte) error) error { return nil }

func (d *fakeDB) GetSystemSetting(context.Context, string) (string, error) { return "", nil }

func (d *fakeDB) ProxyCacheKeys(context.Context, string, []string) (map[string]string, error) {
	return nil, nil
}

func (d *fakeDB) RestoreConfigRow(context.Context, string, json.RawMessage) (string, error) {
	return "", errNotImplemented
}

func (d *fakeDB) RestoredRowExists(context.Context, string) (bool, error) { return false, nil }

func (d *fakeDB) ListUnindexedDockerManifests(context.Context, string, []string, int) ([]*models.DockerGCManifest, error) {
	return nil, nil
}

func (d *fakeDB) SetDockerManifestRefs(context.Context, string, *models.DockerGCManifest, models.DockerManifestRefs) error {
	return nil
}
