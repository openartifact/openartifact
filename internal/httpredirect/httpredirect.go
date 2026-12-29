// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package httpredirect is the redirect policy of OpenArtifact's HTTP clients.
//
// GET and HEAD follow redirects (downloads may be served by an object store),
// without credentials once they leave the original host. Any other request is
// only followed by a 307 or 308 to the same host that can replay the body;
// every other redirect is an error, so a request the server did not perform is
// never reported as done. No redirect may go from https to http.
package httpredirect

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const maxRedirects = 10

var (
	errLimit     = errors.New("stopped after too many redirects")
	errDowngrade = errors.New("refusing redirect from https to http")
)

// refusedError is a redirect of a request that changes state.
type refusedError struct {
	method string
	status int
	// target is the Location of the answer; nil when it had none. Only its
	// scheme and host are printed: the rest may carry credentials.
	target *url.URL
}

func (e *refusedError) Error() string {
	msg := fmt.Sprintf("%s was not performed: the server answered with a redirect (HTTP %d)", e.method, e.status)
	if e.target == nil {
		return msg + "; check the configured URL"
	}

	origin := e.target.Scheme + "://" + e.target.Host

	return fmt.Sprintf("%s to %s; configure the URL the server redirects to (%s) and retry", msg, origin, origin)
}

// Do is c.Do under the package's redirect policy. A CheckRedirect set on c
// still applies to the redirects the policy allows.
func Do(c *http.Client, req *http.Request) (*http.Response, error) {
	guarded := *c
	guarded.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if err := check(next, via); err != nil {
			return err
		}

		if c.CheckRedirect != nil {
			return c.CheckRedirect(next, via)
		}

		return nil
	}

	resp, err := guarded.Do(req) //nolint:gosec // the URL is the one the operator configured
	if err != nil {
		// Drop net/http's *url.Error wrapper: it names the redirect target in
		// full, under the method it would have been rewritten to.
		if refused, ok := errors.AsType[*refusedError](err); ok {
			return nil, refused
		}

		return nil, err
	}

	// net/http hands back a redirect it cannot follow, such as a 307 for a body
	// it cannot send again.
	if !safe(req.Method) && resp.StatusCode/100 == 3 {
		_ = resp.Body.Close()

		target, _ := resp.Location()

		return nil, &refusedError{method: req.Method, status: resp.StatusCode, target: target}
	}

	return resp, nil
}

func safe(method string) bool {
	return method == "" || method == http.MethodGet || method == http.MethodHead
}

// check decides whether the redirect to req, after the requests in via, is
// followed. It strips credentials from a request that leaves the original host.
func check(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errLimit
	}

	first, prev := via[0], via[len(via)-1]
	sameHost := strings.EqualFold(req.URL.Host, first.URL.Host)
	downgrade := prev.URL.Scheme == "https" && req.URL.Scheme != "https"

	if !safe(first.Method) {
		status := req.Response.StatusCode
		preserved := status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect

		if !preserved || !sameHost || downgrade {
			return &refusedError{method: first.Method, status: status, target: req.URL}
		}

		return nil
	}

	if downgrade {
		return errDowngrade
	}

	if !sameHost {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		req.Header.Del("X-Csrf-Token")
	}

	return nil
}
