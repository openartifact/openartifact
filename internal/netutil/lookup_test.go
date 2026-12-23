// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// A DNS server that never answers must not hold a request for longer than
// lookupTimeout.
func TestLookupHostGivesUpOnASilentResolver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)

		silent := &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			<-release
			return nil, net.ErrClosed
		}}

		start := time.Now()
		_, err := lookupHost(t.Context(), silent, "silent.example.com")

		if !errors.Is(err, ErrCannotResolve) {
			t.Errorf("err = %v, want ErrCannotResolve", err)
		}

		if got := time.Since(start); got != lookupTimeout {
			t.Errorf("gave up after %v, want %v", got, lookupTimeout)
		}
	})
}
