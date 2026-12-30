// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestRepositoryResponseReportsEffectiveTrashRetention(t *testing.T) {
	t.Parallel()

	own, off := 3, 0

	for name, tc := range map[string]struct {
		own        *int
		serverDays int
		want       int
	}{
		"server default":           {nil, 7, 7},
		"trash off on the server":  {nil, 0, 0},
		"server default above cap": {nil, 50000, 36500},
		"own value over default":   {&own, 0, 3},
		"own zero over the server": {&off, 7, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := (&RepositoriesHandler{}).WithTrashDefaultDays(tc.serverDays)
			resp := h.repositoryResponse(context.Background(), &models.Repository{TrashRetentionDays: tc.own}, map[string]string{})

			if got := resp.TrashRetentionEffectiveDays; got == nil || *got != tc.want {
				t.Errorf("effective retention = %v, want %d", got, tc.want)
			}
		})
	}
}
