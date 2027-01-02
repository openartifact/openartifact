// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/netutil"
)

// newTimeoutClient is the client NewClient builds for a peer served by h, with
// a request timeout of 500 ms.
func newTimeoutClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	t.Setenv(netutil.EnvAllowPrivate, "true")

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	c, err := NewClient(t.Context(), &Peer{BaseURL: srv.URL}, PeerSecrets{}, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	return c
}

func TestBlobTransferMayTakeLongerThanTheRequestTimeout(t *testing.T) {
	const chunks = 15

	c := newTimeoutClient(t, func(w http.ResponseWriter, _ *http.Request) {
		for range chunks {
			_, _ = io.WriteString(w, "0123456789")
			_ = http.NewResponseController(w).Flush()

			time.Sleep(100 * time.Millisecond) // the peer's link is slow, the transfer never stops
		}
	})

	stream, err := c.Blob(t.Context(), "unit", strings.Repeat("a", 64), 0)
	if err != nil {
		t.Fatalf("open blob: %v", err)
	}
	defer stream.Body.Close()

	got, err := io.ReadAll(stream.Body)
	if err != nil || len(got) != chunks*10 {
		t.Fatalf("read %d bytes, %v; want all %d of a blob that keeps arriving", len(got), err, chunks*10)
	}
}

func TestStalledPeerAnswersAreCut(t *testing.T) {
	c := newTimeoutClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"entries":[`)
		_ = http.NewResponseController(w).Flush()

		if strings.HasSuffix(r.URL.Path, "/blob") {
			<-r.Context().Done()

			return
		}

		for r.Context().Err() == nil { // an answer that trickles for ever
			_, _ = io.WriteString(w, " ")
			_ = http.NewResponseController(w).Flush()

			time.Sleep(20 * time.Millisecond)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	stream, err := c.Blob(ctx, "unit", strings.Repeat("a", 64), 0)
	if err != nil {
		t.Fatalf("open blob: %v", err)
	}
	defer stream.Body.Close()

	if _, err = io.ReadAll(stream.Body); !errors.Is(err, netutil.ErrBodyStalled) || !isPeerWide(err) {
		t.Errorf("stalled blob: %v (peer-wide %v), want ErrBodyStalled held against the peer", err, isPeerWide(err))
	}

	if _, err := c.Log(ctx, 0, 1); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("trickling log page: %v, want it cut by the request timeout", err)
	}

	if _, err := c.VEX(ctx); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("trickling VEX document: %v, want it cut by the request timeout", err)
	}
}
