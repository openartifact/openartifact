// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"io"
	"os"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/telemetry"
)

type countingReader struct {
	r     io.Reader
	count int64
	// viaFile is the size of the file a store took over directly (VerifiedFile)
	// instead of reading it through r.
	viaFile int64
}

// VerifiedFile forwards the wrapped reader's file so the store below still
// sees the upload spool; the bytes it takes from the file count as written.
func (cr *countingReader) VerifiedFile() (string, string, int64, bool) {
	path, sha, size, ok := verifiedFileOf(cr.r)
	if ok {
		cr.viaFile = size
	}

	return path, sha, size, ok
}

// written is the number of bytes the store consumed.
func (cr *countingReader) written() int64 {
	if cr.count == 0 {
		return cr.viaFile
	}

	return cr.count
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	cr.count += int64(n)

	return n, err
}

// MetricsBlobStore times and counts the calls of the store it wraps. Staging
// and multipart staging calls pass straight through (StagingForwarder); only
// the bytes read through OpenStaging are counted.
type MetricsBlobStore struct {
	StagingForwarder

	inner BlobStore
	reg   *metrics.Registry
}

func NewMetricsBlobStore(inner BlobStore, reg *metrics.Registry) *MetricsBlobStore {
	return &MetricsBlobStore{
		StagingForwarder: NewStagingForwarder(func() BlobStore { return inner }),
		inner:            inner,
		reg:              reg,
	}
}

// observe times one blob store call: it feeds the operation latency histogram
// and, under a sampled request, a "storage.<operation>" span, so the object
// store shows up as its own step in a trace instead of a gap between queries.
// It returns the function that records the outcome.
func (m *MetricsBlobStore) observe(ctx context.Context, operation string) (context.Context, func(err error)) {
	start := time.Now()
	ctx, end := telemetry.StartSpan(ctx, "storage."+operation, attribute.String("blob.operation", operation))

	return ctx, func(err error) {
		end(err)

		result := "ok"
		if err != nil {
			result = "error"
		}

		m.reg.BlobOperationDurationSeconds.WithLabelValues(operation, result).Observe(time.Since(start).Seconds())
	}
}

func (m *MetricsBlobStore) Put(ctx context.Context, data io.Reader, metadata map[string]string) (string, error) {
	cr := &countingReader{r: data}

	ctx, done := m.observe(ctx, "put")
	id, err := m.inner.Put(ctx, cr, metadata)
	done(err)

	if err == nil {
		m.reg.BlobBytesTotal.WithLabelValues("put").Add(float64(cr.written()))
	}

	return id, err
}

func (m *MetricsBlobStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	ctx, done := m.observe(ctx, "get")
	rc, err := m.inner.Get(ctx, id)
	done(err)

	if err != nil {
		return nil, err
	}

	return &countingReadCloser{ReadCloser: rc, reg: m.reg}, nil
}

// GetFrom forwards a ranged read (see OpenAt), counted and timed like Get.
func (m *MetricsBlobStore) GetFrom(ctx context.Context, id string, offset int64) (io.ReadCloser, error) {
	ctx, done := m.observe(ctx, "get")
	rc, err := OpenAt(ctx, m.inner, id, offset)
	done(err)

	if err != nil {
		return nil, err
	}

	return &countingReadCloser{ReadCloser: rc, reg: m.reg}, nil
}

func (m *MetricsBlobStore) Delete(ctx context.Context, id string) error {
	ctx, done := m.observe(ctx, "delete")
	err := m.inner.Delete(ctx, id)
	done(err)

	return err
}

func (m *MetricsBlobStore) Exists(ctx context.Context, id string) (bool, error) {
	ctx, done := m.observe(ctx, "exists")
	ok, err := m.inner.Exists(ctx, id)
	done(err)

	return ok, err
}

func (m *MetricsBlobStore) GetMetadata(ctx context.Context, id string) (map[string]string, error) {
	ctx, done := m.observe(ctx, "metadata")
	md, err := m.inner.GetMetadata(ctx, id)
	done(err)

	return md, err
}

func (m *MetricsBlobStore) List(ctx context.Context, token string, limit int) ([]string, string, error) {
	return m.inner.List(ctx, token, limit)
}

func (m *MetricsBlobStore) GetSize(ctx context.Context, id string) (int64, error) {
	ctx, done := m.observe(ctx, "size")
	n, err := m.inner.GetSize(ctx, id)
	done(err)

	return n, err
}

func (m *MetricsBlobStore) ExistsBySHA256(ctx context.Context, sha256 string) (string, bool, error) {
	ctx, done := m.observe(ctx, "exists_by_sha256")
	key, ok, err := m.inner.ExistsBySHA256(ctx, sha256)
	done(err)

	return key, ok, err
}

func (m *MetricsBlobStore) PresignURL(ctx context.Context, sha256 string, ttl time.Duration) (string, error) {
	return m.inner.PresignURL(ctx, sha256, ttl)
}

type countingReadCloser struct {
	io.ReadCloser

	reg   *metrics.Registry
	count int64
}

// PrefixDiscarded passes on what the wrapped reader says of its opening.
func (c *countingReadCloser) PrefixDiscarded() bool { return PrefixDiscarded(c.ReadCloser) }

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)

	c.count += int64(n)
	if err == io.EOF {
		c.reg.BlobBytesTotal.WithLabelValues("get").Add(float64(c.count))
	}

	return n, err
}

// WriteTo sends the rest of the blob to w. A blob on the local filesystem goes
// to a destination with ReadFrom (the net/http response) as the *os.File
// itself, which is what lets the kernel move it with sendfile(2) instead of
// copying it through user space; this wrapper would otherwise hide the file.
// The bytes are counted like the Read path counts them.
func (c *countingReadCloser) WriteTo(w io.Writer) (int64, error) {
	var (
		n   int64
		err error
	)

	if f, ok := c.ReadCloser.(*os.File); ok {
		if rf, ok := w.(io.ReaderFrom); ok {
			n, err = rf.ReadFrom(f)
			c.done(n, err)

			return n, err //nolint:wrapcheck // transparent reader wrapper
		}
	}

	n, err = iocopy.Copy(struct{ io.Writer }{w}, struct{ io.Reader }{c.ReadCloser})
	c.done(n, err)

	return n, err //nolint:wrapcheck // transparent reader wrapper
}

// done accounts n bytes moved by WriteTo; like Read, only a complete transfer
// is added to the byte counter.
func (c *countingReadCloser) done(n int64, err error) {
	c.count += n

	if err == nil {
		c.reg.BlobBytesTotal.WithLabelValues("get").Add(float64(c.count))
	}
}

// PresignGet forwards to the wrapped store when it can sign download URLs.
func (m *MetricsBlobStore) PresignGet(ctx context.Context, sha256 string, ttl time.Duration, opts PresignGetOptions) (string, error) {
	p, ok := m.inner.(Presigner)
	if !ok {
		return "", ErrPresignNotSupported
	}

	return p.PresignGet(ctx, sha256, ttl, opts)
}

// OpenStaging forwards to the wrapped store and counts the bytes read.
func (m *MetricsBlobStore) OpenStaging(ctx context.Context, id, version string) (io.ReadCloser, error) {
	rc, err := m.StagingForwarder.OpenStaging(ctx, id, version)
	if err != nil {
		return nil, err
	}

	return &countingReadCloser{ReadCloser: rc, reg: m.reg}, nil
}

// HealthCheck probes the store this one wraps.
func (m *MetricsBlobStore) HealthCheck(ctx context.Context) error {
	return CheckHealth(ctx, m.inner)
}
