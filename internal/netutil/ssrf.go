// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package netutil provides SSRF-safe outbound HTTP helpers.
package netutil

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/idna"
)

const (
	// HTTP2ReadIdleTimeout is how long an HTTP/2 connection may receive
	// nothing before it is pinged.
	HTTP2ReadIdleTimeout = 30 * time.Second
	// HTTP2PingTimeout is how long an HTTP/2 health-check ping may go
	// unanswered before the connection is closed.
	HTTP2PingTimeout = 15 * time.Second
	// lookupTimeout bounds the name resolution of a URL check. The system
	// resolver gives up only after every server, attempt and search domain has
	// timed out; this leaves room for one retry (5s per attempt by default).
	lookupTimeout = 10 * time.Second
)

// EnvAllowPrivate, when "true", permits outbound requests to private,
// loopback and link-local addresses (for on-prem upstream registries).
// Cloud metadata addresses (169.254.0.0/16, fd00:ec2::/16) remain blocked.
const EnvAllowPrivate = "OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS"

func allowPrivate() bool { return strings.EqualFold(os.Getenv(EnvAllowPrivate), "true") }

// ErrCannotResolve is returned when the host name does not resolve. Unlike
// ErrBlockedAddress it says nothing about the destination, only that the
// resolver or the network is not answering.
var ErrCannotResolve = errors.New("cannot resolve host")

// ErrBlockedAddress is returned when a destination address is not permitted.
var ErrBlockedAddress = errors.New("destination address is not allowed")

func blockedIP(ip netip.Addr) bool { return blockedIPWith(ip, allowPrivate()) }

// blockedIPWith is blockedIP with the private ranges (loopback, RFC 1918,
// CGNAT) allowed or not by the caller; metadata, link-local and the other
// always-blocked ranges stay blocked either way.
func blockedIPWith(ip netip.Addr, private bool) bool {
	ip = ip.Unmap().WithZone("")
	if blockedAddr(ip, private) {
		return true
	}

	// Transition mechanisms smuggle an IPv4 address through an IPv6 one; the
	// embedded address gets the same verdict it would get on its own.
	if emb, ok := embeddedIPv4(ip); ok {
		return blockedIPWith(emb, private)
	}

	return false
}

// dialControl is a net.Dialer Control hook that refuses, at connection time,
// any address blockedIP rejects (loopback, private, link-local and cloud
// metadata unless OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS allows the private
// ones). It runs for the address actually being dialed, after name
// resolution, so a DNS answer that changes between a check and the dial
// cannot get around the policy.
func dialControl(_, address string, _ syscall.RawConn) error {
	return dialControlWith(address, false)
}

// dialControlWith is dialControl for a client that may itself be allowed to
// reach private ranges (see ClientOptions.AllowPrivate).
func dialControlWith(address string, private bool) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}

	if blockedIPWith(ap.Addr(), private || allowPrivate()) {
		return ErrBlockedAddress
	}

	return nil
}

// safeDialer dials with a 10s timeout through dialControl.
func safeDialer() *net.Dialer {
	return &net.Dialer{Timeout: 10 * time.Second, Control: dialControl}
}

// blockedAddr applies the policy to ip itself, without looking inside
// IPv6 transition addresses. private allows the private ranges.
func blockedAddr(ip netip.Addr, private bool) bool {
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true // includes 169.254.169.254 metadata
	}

	if ip.Is4() {
		if alwaysBlocked[ip] || prefixesContain(alwaysBlockedV4, ip) {
			return true
		}
	} else if prefixesContain(alwaysBlockedV6, ip) {
		return true
	}

	if private {
		return false
	}

	return ip.IsLoopback() || ip.IsPrivate() || isCGNAT(ip)
}

func prefixesContain(ps []netip.Prefix, ip netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}

	return false
}

//nolint:gochecknoglobals // read-only tables
var (
	// Blocked even with private upstreams allowed (which re-allows CGNAT,
	// where Alibaba's metadata endpoint lives).
	alwaysBlockedV4 = mustPrefixes(
		"0.0.0.0/8",     // "this network"
		"192.0.0.0/24",  // IETF protocol assignments
		"198.18.0.0/15", // benchmarking
		"240.0.0.0/4",   // reserved, incl. 255.255.255.255
	)
	alwaysBlockedV6 = mustPrefixes(
		"fd00:ec2::/32", // AWS IMDS over IPv6
		"100::/64",      // discard-only
		"2001::/32",     // Teredo: embedded addresses are obfuscated
	)

	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour  = netip.MustParsePrefix("2002::/16")
	v4Compat   = netip.MustParsePrefix("::/96")
	v6Loopback = netip.MustParseAddr("::1")
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}

	return out
}

// embeddedIPv4 extracts the IPv4 address carried by an IPv6 NAT64, 6to4 or
// IPv4-compatible address.
func embeddedIPv4(ip netip.Addr) (netip.Addr, bool) {
	if !ip.Is6() {
		return netip.Addr{}, false
	}

	b := ip.As16()

	switch {
	case nat64.Contains(ip), v4Compat.Contains(ip) && ip != v6Loopback:
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case nat64Local.Contains(ip):
		// RFC 6052 /48 layout: bits 48-63 and 72-87 (byte 8 is reserved).
		return netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]}), true
	case sixToFour.Contains(ip):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}

	return netip.Addr{}, false
}

var errBadNetwork = errors.New("invalid IP or CIDR")

//nolint:gochecknoglobals // read-only table
var alwaysBlocked = map[netip.Addr]bool{
	netip.MustParseAddr("168.63.129.16"):   true, // Azure wire server
	netip.MustParseAddr("100.100.100.200"): true, // Alibaba Cloud metadata
}

// ParseNetworks parses CIDR blocks, accepting bare IPs as /32 (/128). Blank
// entries are skipped; any unparsable entry is an error.
func ParseNetworks(entries []string) ([]*net.IPNet, error) {
	var out []*net.IPNet

	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}

		if !strings.Contains(e, "/") {
			ip := net.ParseIP(e)
			if ip == nil {
				return nil, fmt.Errorf("%w %q", errBadNetwork, e)
			}

			bits := 128
			if ip4 := ip.To4(); ip4 != nil {
				ip, bits = ip4, 32
			}

			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})

			continue
		}

		_, n, err := net.ParseCIDR(e)
		if err != nil {
			return nil, fmt.Errorf("%w %q: %w", errBadNetwork, e, err)
		}

		out = append(out, n)
	}

	return out, nil
}

func isCGNAT(ip netip.Addr) bool {
	return ip.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

var (
	errSchemeNotAllowed = errors.New("URL scheme must be http or https")
	errHostRequired     = errors.New("URL host is required")
	errTooManyRedirects = errors.New("too many redirects")
	errRedirectScheme   = errors.New("redirect to unsupported scheme")
	errRedirectBody     = errors.New("redirect would send the request body to another origin")
)

// ValidateOutboundURLContext checks scheme, host and (resolved) addresses of
// raw, resolving the host under ctx.
func ValidateOutboundURLContext(ctx context.Context, raw string) error {
	return ValidateOutboundURLContextWith(ctx, raw, false)
}

// ValidateOutboundURLContextWith is ValidateOutboundURLContext for a caller
// that may reach private, loopback and CGNAT addresses (private); metadata and
// link-local addresses stay refused.
func ValidateOutboundURLContextWith(ctx context.Context, raw string, private bool) error {
	private = private || allowPrivate()

	host, err := outboundHost(raw)
	if err != nil {
		return err
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if blockedIPWith(ip, private) {
			return ErrBlockedAddress
		}
		return nil
	}
	// The transport connects to the ASCII (IDNA) form of a Unicode name, so
	// that is the name resolved and checked here too.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	ips, err := lookupHost(ctx, &net.Resolver{}, host)
	if err != nil {
		return err
	}
	for _, ipAddr := range ips {
		if a, ok := netip.AddrFromSlice(ipAddr.IP); ok && blockedIPWith(a, private) {
			return ErrBlockedAddress
		}
	}
	return nil
}

// lookupHost resolves host with r, waiting at most lookupTimeout.
func lookupHost(ctx context.Context, r *net.Resolver, host string) ([]net.IPAddr, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	ips, err := r.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("%w %q", ErrCannotResolve, host)
	}

	return ips, nil
}

// ValidateOutboundURLLiteral is ValidateOutboundURLContext without name
// resolution: it checks the scheme and host, and refuses a literal blocked
// address, but lets a host name through. It is for requests that a forward
// proxy resolves (the local resolver may not know public names at all, and
// whatever it answers is not where the proxy connects); a name sent direct is
// still checked where the connection is made.
func ValidateOutboundURLLiteral(raw string) error {
	host, err := outboundHost(raw)
	if err != nil {
		return err
	}
	if ip, err := netip.ParseAddr(host); err == nil && blockedIP(ip) {
		return ErrBlockedAddress
	}
	return nil
}

// outboundHost parses raw and returns its host (no port), requiring an http or
// https scheme and a host.
func outboundHost(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errSchemeNotAllowed
	}
	host := u.Hostname()
	if host == "" {
		return "", errHostRequired
	}
	return host, nil
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

// crossOriginHeaders are the only request headers that survive a redirect to
// another origin: they describe what the caller can accept or resume and carry
// no secret. Everything else (Authorization, Cookie, X-Api-Key, PRIVATE-TOKEN,
// signatures, ...) is dropped, so a credential header the code adds later is
// safe without anyone having to remember to list it.
//
//nolint:gochecknoglobals // read-only table
var crossOriginHeaders = map[string]bool{
	"Accept":              true,
	"Accept-Encoding":     true,
	"Accept-Language":     true,
	"User-Agent":          true,
	"Range":               true,
	"If-Range":            true,
	"If-Match":            true,
	"If-None-Match":       true,
	"If-Modified-Since":   true,
	"If-Unmodified-Since": true,
}

// stripCredentials drops every header that is not in crossOriginHeaders. Go's
// own client forwards the initial request's headers on redirects and only
// drops the well-known sensitive ones on a cross-domain hop, so a custom
// credential header (X-Api-Key) or a scheme downgrade on the same host would
// otherwise leak them.
func stripCredentials(h http.Header) {
	for k := range h {
		if !crossOriginHeaders[http.CanonicalHeaderKey(k)] {
			delete(h, k)
		}
	}
}

// SafeHTTPClient returns a client that refuses to connect to blocked
// addresses (checked at dial time, defeating DNS rebinding) and caps and
// re-validates redirects, dropping every header but a small allowlist (and
// refusing to replay a request body) on cross-origin redirects.
func SafeHTTPClient(timeout time.Duration) *http.Client {
	return SafeHTTPClientWithHeaderTimeout(timeout, 0)
}

// SafeHTTPClientWithHeaderTimeout is SafeHTTPClient with an additional bound
// on the wait between sending a request and receiving the response headers
// (0 means unbounded, leaving only the overall timeout). Body transfer is not
// covered by it, so large downloads are unaffected.
func SafeHTTPClientWithHeaderTimeout(timeout, responseHeaderTimeout time.Duration) *http.Client {
	return SafeHTTPClientWithStallTimeout(timeout, responseHeaderTimeout, 0)
}

// SafeHTTPClientWithStallTimeout is SafeHTTPClientWithHeaderTimeout with a
// no-progress bound on response bodies: a body read that stays blocked for
// stallTimeout without receiving a byte fails with ErrBodyStalled and the
// request is cancelled (0 disables it). The timer only runs while a Read is
// waiting for the upstream, so a slow consumer is never mistaken for a stalled
// upstream, and large downloads that keep making progress are unaffected.
//
// HTTP/2 connections are health-checked: an idle connection is pinged, and one
// that does not answer is closed, so requests on a dead connection fail fast
// instead of waiting for TCP retransmit exhaustion.
func SafeHTTPClientWithStallTimeout(timeout, responseHeaderTimeout, stallTimeout time.Duration) *http.Client {
	return newSafeHTTPClient(timeout, responseHeaderTimeout, stallTimeout, ClientOptions{})
}

// ClientOptions are the per-client exceptions of SafeHTTPClientWithOptions.
type ClientOptions struct {
	// AllowPrivate lets the client connect to private, loopback and CGNAT
	// addresses (a cluster-internal issuer) without the process-wide
	// OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS. Link-local, cloud metadata and the
	// other always-blocked ranges stay refused.
	AllowPrivate bool
	// RootCAs, when set, replaces the system roots for the TLS handshakes.
	RootCAs *x509.CertPool
	// Certificates are presented to a server that asks for a client certificate.
	Certificates []tls.Certificate
	// DisableKeepAlives closes every connection after its request, for clients
	// that are built often and used rarely.
	DisableKeepAlives bool
	// EnvProxy sends requests through the forward proxy named by HTTP_PROXY,
	// HTTPS_PROXY and NO_PROXY (http.ProxyFromEnvironment), like
	// NewDownloadClient. The proxy itself is dialled without the address
	// filter, since the operator chose it and it usually has a private
	// address. A literal blocked address is refused before the proxy is asked,
	// on the first request and on every redirect; a host NO_PROXY sends direct
	// is still checked where the connection is made. A host name that goes
	// through the proxy is resolved by the proxy, so its egress policy is the
	// SSRF boundary for those requests.
	EnvProxy bool
	// ProxyHosts, with EnvProxy, limits the forward proxy to the hosts it
	// matches: every other host, on the first request and on each redirect
	// hop, is reached directly and checked where the connection is made. Nil
	// sends every host through the proxy. Ignored without EnvProxy.
	ProxyHosts *ProxyHosts
	// ProxyFunc, with EnvProxy, replaces http.ProxyFromEnvironment as the
	// choice of the forward proxy for a request, which tests use because the
	// environment is read only once per process. Nil reads the environment.
	ProxyFunc func(*http.Request) (*url.URL, error)
	// ForwardProxy sends every request through this one forward proxy,
	// whatever EnvProxy, ProxyHosts and ProxyFunc say. Its user info, if any,
	// is sent as Proxy-Authorization. Only requests sent through it dial the
	// proxy without the address filter (the caller vouches for the address, as
	// the operator allowlist does for repository proxies); a literal blocked
	// destination is refused before the proxy is asked.
	ForwardProxy *url.URL
}

// SafeHTTPClientWithOptions is SafeHTTPClient with the exceptions in opts.
func SafeHTTPClientWithOptions(timeout time.Duration, opts ClientOptions) *http.Client {
	return newSafeHTTPClient(timeout, 0, 0, opts)
}

// NewUpstreamClient is SafeHTTPClientWithStallTimeout with the exceptions in
// opts: the client of the proxy repositories, which may reach their upstreams
// through a forward proxy (opts.EnvProxy).
func NewUpstreamClient(timeout, responseHeaderTimeout, stallTimeout time.Duration, opts ClientOptions) *http.Client {
	return newSafeHTTPClient(timeout, responseHeaderTimeout, stallTimeout, opts)
}

func newSafeHTTPClient(timeout, responseHeaderTimeout, stallTimeout time.Duration, opts ClientOptions) *http.Client {
	var proxy func(*http.Request) (*url.URL, error)
	if fp := opts.ForwardProxy; fp != nil {
		proxy = func(*http.Request) (*url.URL, error) { return fp, nil }
	} else if opts.EnvProxy {
		env := opts.ProxyFunc
		if env == nil {
			env = http.ProxyFromEnvironment
		}

		proxy = selectedProxy(env, opts.ProxyHosts)
	}

	return newSafeHTTPClientProxy(timeout, responseHeaderTimeout, stallTimeout, opts, proxy)
}

// selectedProxy limits proxy to the requests whose host hosts matches (nil:
// all). The transport asks the proxy function for every request, redirect hops
// included, so each hop is routed by its own host.
func selectedProxy(proxy func(*http.Request) (*url.URL, error), hosts *ProxyHosts) func(*http.Request) (*url.URL, error) {
	if hosts == nil {
		return proxy
	}

	return func(req *http.Request) (*url.URL, error) {
		if !hosts.Match(req.URL.Hostname()) {
			return nil, nil // a nil URL means "connect directly"
		}

		return proxy(req)
	}
}

// proxyChoiceKey carries, in a request's context, the forward proxy chosen for
// that request (a *url.URL, nil for none).
type proxyChoiceKey struct{}

// proxyChoiceTransport picks the forward proxy of each request itself, before
// the transport runs, and hands the choice down in the request's context. The
// transport's proxy function reads it back, and so does its dialer: the proxy
// is dialled without the address filter only for a request that was sent
// through it. A dial that merely has the proxy's address (a redirect to
// "http://proxy.corp.example:3128/" that the host list or NO_PROXY sends
// direct) is an ordinary direct connection and stays filtered.
type proxyChoiceTransport struct {
	base   *http.Transport
	choose func(*http.Request) (*url.URL, error)
}

// routeThroughProxy makes tr send each request through the proxy choose picks
// for it (nil: directly), and dial that proxy with the operator's unfiltered
// dialer. filtered is the dialer for everything else.
func routeThroughProxy(tr *http.Transport, filtered *net.Dialer, choose func(*http.Request) (*url.URL, error)) http.RoundTripper {
	// The operator chose the proxy: no address filter on its address.
	operator := &net.Dialer{Timeout: 10 * time.Second}

	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		u, _ := req.Context().Value(proxyChoiceKey{}).(*url.URL)

		return u, nil
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if u, _ := ctx.Value(proxyChoiceKey{}).(*url.URL); u != nil && strings.EqualFold(proxyDialAddress(u), addr) {
			return operator.DialContext(ctx, network, addr)
		}

		return filtered.DialContext(ctx, network, addr)
	}

	return &proxyChoiceTransport{base: tr, choose: choose}
}

func (t *proxyChoiceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := t.choose(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}

		return nil, err
	}

	return t.base.RoundTrip(req.WithContext(context.WithValue(req.Context(), proxyChoiceKey{}, u)))
}

// newSafeHTTPClientProxy builds the client with proxy choosing the forward
// proxy per request (nil: none).
func newSafeHTTPClientProxy(
	timeout, responseHeaderTimeout, stallTimeout time.Duration, opts ClientOptions, proxy func(*http.Request) (*url.URL, error),
) *http.Client {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error { return dialControlWith(address, opts.AllowPrivate) },
	}
	tr := &http.Transport{
		DialContext:           d.DialContext,
		TLSClientConfig:       tlsConfigFor(opts),
		DisableKeepAlives:     opts.DisableKeepAlives,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       60 * time.Second,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: HTTP2ReadIdleTimeout,
			PingTimeout:     HTTP2PingTimeout,
		},
	}
	var rt http.RoundTripper = tr
	if proxy != nil {
		rt = routeThroughProxy(tr, d, refuseBlockedLiteral(proxy, opts.AllowPrivate))
	}
	if stallTimeout > 0 {
		rt = &stallTransport{base: rt, stall: stallTimeout}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errTooManyRedirects
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errRedirectScheme
			}
			// Go re-copies the initial request's headers on every hop, so the
			// origin is compared with both the first and the previous hop: a
			// credential dropped once is never sent again (https://a ->
			// https://b -> https://a), and a scheme change drops it too.
			if !sameOrigin(req.URL, via[0].URL) || !sameOrigin(req.URL, via[len(via)-1].URL) {
				// A 307/308 replays the body: never hand it to another origin.
				if req.Body != nil && req.Body != http.NoBody {
					return errRedirectBody
				}

				stripCredentials(req.Header)
			}
			return nil
		},
	}
}

func tlsConfigFor(opts ClientOptions) *tls.Config {
	if opts.RootCAs == nil && len(opts.Certificates) == 0 {
		return nil
	}

	return &tls.Config{RootCAs: opts.RootCAs, Certificates: opts.Certificates, MinVersion: tls.VersionTLS12}
}

// IsLoopbackHost reports whether host (no port) is "localhost" or a loopback
// IP literal. Used to allow plain http only for local development endpoints.
func IsLoopbackHost(host string) bool {
	// Host names are case-insensitive; url.URL.Hostname keeps the spelling.
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip, err := netip.ParseAddr(host)

	return err == nil && ip.IsLoopback()
}

// IsHTTPSOrLoopbackURL reports whether raw is an https URL, or an http URL
// whose host is loopback.
func IsHTTPSOrLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return u.Scheme == "https" || u.Scheme == "http" && IsLoopbackHost(u.Hostname())
}
