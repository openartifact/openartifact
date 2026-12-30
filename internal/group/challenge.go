// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"io"
	"maps"
	"net/http"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/httpx"
)

// challengeHidden returns the writer the group answers r with. When the caller
// is to be challenged (be.Challenge) and cannot read one of the members, it is a
// writer that turns a 404 into the challenge. Members are judged as a whole (the
// empty path), never by the requested path, so that which names get the
// challenge says nothing about what a member holds.
func challengeHidden(
	w http.ResponseWriter, r *http.Request, members []*models.Repository, be Backend,
) (http.ResponseWriter, error) {
	if be.Challenge == nil {
		return w, nil
	}

	for _, m := range members {
		ok, err := be.Authorize(r, m, "")
		if err != nil {
			return nil, err //nolint:wrapcheck // caller logs
		}

		if !ok {
			return &challengeWriter{real: w, header: w.Header().Clone(), r: r, challenge: be.Challenge}, nil
		}
	}

	return w, nil
}

// challengeWriter holds the headers of an answer back until its status is known.
// A 404 is replaced by the challenge, with none of its headers or body; any
// other answer goes out unchanged.
type challengeWriter struct {
	real      http.ResponseWriter
	header    http.Header
	r         *http.Request
	challenge func(http.ResponseWriter, *http.Request)

	wroteHeader bool
	replaced    bool
}

func (c *challengeWriter) Header() http.Header {
	if c.wroteHeader && !c.replaced {
		return c.real.Header()
	}

	return c.header
}

func (c *challengeWriter) WriteHeader(code int) {
	if c.wroteHeader {
		return
	}

	c.wroteHeader = true

	if code == http.StatusNotFound {
		c.replaced = true
		c.real.Header().Set("Cache-Control", "no-store")
		c.challenge(c.real, c.r)

		return
	}

	dst := c.real.Header()
	clear(dst)
	maps.Copy(dst, c.header)
	c.real.WriteHeader(code)
}

func (c *challengeWriter) Write(b []byte) (int, error) {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}

	if c.replaced {
		return len(b), nil
	}

	return c.real.Write(b)
}

// ReadFrom keeps sendfile(2) reachable for the files a member streams.
func (c *challengeWriter) ReadFrom(r io.Reader) (int64, error) {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}

	if c.replaced {
		return io.Copy(io.Discard, r) //nolint:wrapcheck // transparent writer wrapper
	}

	return httpx.ReadFrom(c.real, r) //nolint:wrapcheck // transparent writer wrapper
}

// Flush forwards to the real writer once an answer is going out.
func (c *challengeWriter) Flush() {
	if f, ok := c.real.(http.Flusher); ok && c.wroteHeader {
		f.Flush()
	}
}
