//go:build integration

// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"errors"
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
	publicationMode := githubLivePublicationMode(t)
	cfg := StorageConfig{
		Type: "github-actions", Path: t.TempDir(), SpoolPath: t.TempDir(),
		Options: map[string]string{
			"prefix": "openartifact-native-smoke-v1-" + publicationMode, "publish": "true", "publishMode": publicationMode,
		},
	}
	mode := os.Getenv("OPENARTIFACT_TEST_GITHUB_CACHE_MODE")
	if mode == "read" {
		cfg.Options["publish"] = "false"
	}
	writer, err := NewBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("native-cache-v1"), (8<<20)/15+97)
	id := githubTestDigest(body)
	if mode != "read" {
		publisher, ok := writer.(*GitHubActionsBlobStore)
		if !ok {
			t.Fatal("unexpected backend")
		}
		publisher.StartPublisher()
		defer func() {
			if err := publisher.ClosePublisher(ctx); err != nil {
				t.Error(err)
			}
		}()
		if got, err := writer.Put(ctx, bytes.NewReader(body), map[string]string{"sha256": id}); err != nil || got != id {
			t.Fatalf("local commit: id=%s err=%v", got, err)
		}
		var err error
		if publicationMode == "immediate" {
			err = waitForGitHubPublication(ctx, publisher, id)
		} else {
			err = publisher.ClosePublisher(ctx)
		}
		if err != nil {
			t.Fatalf("remote publication: %v", err)
		}
		if mode == "publish" {
			t.Log("Native cache multi-block publication confirmed")
			return
		}
	}
	cfg.Path = t.TempDir()
	cfg.Options["publish"] = "false"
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

func githubLivePublicationMode(t *testing.T) string {
	t.Helper()
	switch os.Getenv("OPENARTIFACT_TEST_GITHUB_CACHE_PUBLICATION_MODE") {
	case "", "on-close":
		return "on-close"
	case "immediate":
		return "immediate"
	default:
		t.Fatal("unsupported live-test publication mode")
		return ""
	}
}

func waitForGitHubPublication(ctx context.Context, store *GitHubActionsBlobStore, id string) error {
	for {
		reader, err := store.remote.Get(ctx, id)
		if err == nil {
			return reader.Close()
		}
		if !errors.Is(err, ErrBlobNotFound) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
