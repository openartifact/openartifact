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
	// from is the address that answered, target the Location of the answer; nil
	// when it had none. Only scheme, host and, on the same host, the path are
	// printed: the query may carry credentials.
	from, target *url.URL
}

func (e *refusedError) Error() string {
	msg := fmt.Sprintf("%s was not performed: the server answered with a redirect (HTTP %d)", e.method, e.status)
	if e.target == nil {
		return msg + "; check the configured URL"
	}

	origin := e.target.Scheme + "://" + e.target.Host

	switch {
	case !sameOrigin(e.from, e.target):
		return fmt.Sprintf("%s to %s; the request has to be sent to that address directly", msg, origin)
	case preserves(e.status):
		return fmt.Sprintf("%s to %s, and the request body cannot be sent a second time", msg, origin+e.target.EscapedPath())
	default:
		return fmt.Sprintf("%s to %s; check the path of the configured URL", msg, origin+e.target.EscapedPath())
	}
}

// preserves reports whether a redirect of this status keeps method and body.
func preserves(status int) bool {
	return status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect
}

// followed reports whether net/http follows a redirect of this status.
func followed(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		return true
	default:
		return preserves(status)
	}
}

// sameHost compares host and port, an absent port being the default one.
func sameHost(a, b *url.URL) bool {
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func sameOrigin(a, b *url.URL) bool { return a.Scheme == b.Scheme && sameHost(a, b) }

func port(u *url.URL) string {
	switch {
	case u.Port() != "":
		return u.Port()
	case u.Scheme == "https":
		return "443"
	default:
		return "80"
	}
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

		for _, reason := range []error{errLimit, errDowngrade} {
			if errors.Is(err, reason) {
				return nil, reason
			}
		}

		return nil, err
	}

	// net/http hands back a redirect it cannot follow, such as a 307 for a body
	// it cannot send again.
	if !safe(req.Method) && followed(resp.StatusCode) {
		_ = resp.Body.Close()

		target, _ := resp.Location()

		// A custom transport may leave the request of its response unset.
		from := req.URL
		if resp.Request != nil {
			from = resp.Request.URL
		}

		if target != nil {
			target = from.ResolveReference(target)
		}

		return nil, &refusedError{method: req.Method, status: resp.StatusCode, from: from, target: target}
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
	stays := sameHost(req.URL, first.URL)
	downgrade := prev.URL.Scheme == "https" && req.URL.Scheme != "https"

	if !safe(first.Method) {
		status := req.Response.StatusCode

		if !preserves(status) || !stays || downgrade {
			return &refusedError{method: first.Method, status: status, from: prev.URL, target: req.URL}
		}

		return nil
	}

	if downgrade {
		return errDowngrade
	}

	if !stays {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		req.Header.Del("X-Csrf-Token")
	}

	return nil
}
