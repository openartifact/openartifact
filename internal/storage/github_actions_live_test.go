//go:build integration

// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"testing"
	"time"
)

// TestGitHubActionsLive is opt-in: other integration jobs need no cache grant.
func TestGitHubActionsLive(t *testing.T) {
	if os.Getenv("OPENARTIFACT_TEST_GITHUB_CACHE") != "1" {
		t.Skip("set OPENARTIFACT_TEST_GITHUB_CACHE=1 inside a GitHub Actions JavaScript action")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cfg := StorageConfig{
		Type: "github-actions", SpoolPath: t.TempDir(),
		Options: map[string]string{"prefix": "openartifact-native-smoke-v1", "readOnly": "false"},
	}
	writer, err := NewBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, (8<<20)+97)
	if _, err := rand.Read(body); err != nil {
		t.Fatal(err)
	}
	id := githubTestDigest(body)
	if got, err := writer.Put(ctx, bytes.NewReader(body), map[string]string{"sha256": id}); err != nil || got != id {
		t.Fatalf("publish: id=%s err=%v", got, err)
	}
	cfg.Options["readOnly"] = "true"
	reader, err := NewBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := reader.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(stream)
	_ = stream.Close()
	if err != nil || !bytes.Equal(data, body) {
		t.Fatalf("restore: correct=%t err=%v", bytes.Equal(data, body), err)
	}
	stream, err = OpenAt(ctx, reader, id, int64(len(body)-97))
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(stream)
	_ = stream.Close()
	if err != nil || !bytes.Equal(data, body[len(body)-97:]) {
		t.Fatalf("range: correct=%t err=%v", bytes.Equal(data, body[len(body)-97:]), err)
	}
	t.Log("Native Actions Cache multi-block upload, finalize, fresh-reader restore, and range passed")
}
