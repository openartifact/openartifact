// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package worker

import (
	"context"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/openartifact/openartifact/internal/telemetry"
)

// deadlines records the deadline each outbound request starts with.
type deadlines struct {
	sdktrace.SpanProcessor

	seen chan time.Duration
}

func (d deadlines) OnStart(ctx context.Context, _ sdktrace.ReadWriteSpan) {
	if at, ok := ctx.Deadline(); ok {
		d.seen <- time.Until(at)
	}
}

func (deadlines) OnEnd(sdktrace.ReadOnlySpan)      {}
func (deadlines) Shutdown(context.Context) error   { return nil }
func (deadlines) ForceFlush(context.Context) error { return nil }

// The model call is bounded by ai.timeoutSecs, above a minute too.
func TestModelCallGetsTheConfiguredTimeout(t *testing.T) {
	llm := newFakeLLM(t)
	rec := deadlines{seen: make(chan time.Duration, 4)}
	t.Cleanup(telemetry.Install(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))))

	db := newAIFakeDB()
	w := startWorker(t, db, nil)

	settings := llm.settings("m", false)
	settings.Config.TimeoutSecs = 300
	w.Configure(settings)
	w.Notify(AIAnalysisRequest{RepositoryID: testRepo, ArtifactID: "slow", ArtifactFormat: "npm", ManifestText: "x"})
	db.awaitStatus(t, "slow", "completed")

	select {
	case got := <-rec.seen:
		if got < 4*time.Minute || got > 300*time.Second {
			t.Errorf("the model call had %s, want the configured 300s", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the model call had no deadline")
	}
}
