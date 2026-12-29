// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package ocimanifest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPlatformChildren(t *testing.T) {
	got := PlatformChildren([]byte(`{"manifests":[
		{"digest":"sha256:a","platform":{"os":"linux","architecture":"arm","variant":"v7"}},
		{"digest":"sha256:a","platform":{"os":"linux","architecture":"arm","variant":"v7"}},
		{"digest":"sha256:b","platform":{"os":"unknown","architecture":"unknown"}},
		{"digest":"sha256:c","annotations":{"vnd.docker.reference.type":"attestation-manifest"}},
		{"digest":"sha256:d"}]}`))

	assert.Equal(t, []Child{{Digest: "sha256:a", Platform: "linux/arm/v7"}, {Digest: "sha256:d", Platform: "sha256:d"}}, got)
	assert.Empty(t, PlatformChildren([]byte(`{"config":{"digest":"sha256:e"},"layers":[]}`)))
}
