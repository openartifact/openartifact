// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// slowHealthStore is a healthy store whose health check answers once release
// is closed.
type slowHealthStore struct {
	storage.BlobStore

	release chan struct{}
}

func (s *slowHealthStore) HealthCheck(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release:
		return nil
	}
}

// TestPrimaryHealthOutlivesTheRequestThatStartedTheProbe: the result is shared
// with every other reader, so a closed browser tab must not turn a healthy
// store into an unreachable one.
func TestPrimaryHealthOutlivesTheRequestThatStartedTheProbe(t *testing.T) {
	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	for name, force := range map[string]bool{"list": false, "test": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &slowHealthStore{release: make(chan struct{})}
				p := &primaryStore{store: store, log: log}

				ctx, cancel := context.WithCancel(t.Context())

				go p.health(ctx, force)

				synctest.Wait()
				cancel()
				synctest.Wait()
				close(store.release)
				synctest.Wait()

				if status, _, _ := p.health(t.Context(), false); status != statusHealthy {
					t.Fatalf("status after the first request was cancelled = %q, want %q", status, statusHealthy)
				}
			})
		})
	}
}
