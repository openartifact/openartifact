// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

type bomRestoreStore struct {
	EngineStore

	blobs    []string
	restored []models.BundleBOM
}

func (s *bomRestoreStore) UpsertBlob(_ context.Context, sha, _ string, _ int64) (string, error) {
	s.blobs = append(s.blobs, sha)
	return "blob-id", nil
}

func (s *bomRestoreStore) RestoreReleaseBundleBOM(_ context.Context, b *models.BundleBOM) error {
	s.restored = append(s.restored, *b)
	return nil
}

// A restored BOM follows its bundle to the new id and pins its blob; the BOM of
// a bundle that was not restored is left out.
func TestRestoreReleaseBundleBOMs(t *testing.T) {
	log, err := logger.New("error", "json", "stderr")
	require.NoError(t, err)

	store := &bomRestoreStore{}
	e := &Engine{db: store, log: log}
	st := &restoreState{bundleIDMap: map[string]string{"old": "new"}}

	err = e.restoreReleaseBundleBOMs(context.Background(), strings.NewReader(
		`[{"bundle_id":"old","sha256":"abc","size_bytes":3,"spec_version":"1.6","components":2},`+
			`{"bundle_id":"gone","sha256":"def","size_bytes":3}]`), st)
	require.NoError(t, err)

	require.Equal(t, []string{"abc"}, store.blobs)
	require.Len(t, store.restored, 1)
	require.Equal(t, "new", store.restored[0].BundleID)
	require.Equal(t, "abc", store.restored[0].SHA256)
	require.Equal(t, 2, store.restored[0].Components)
}
