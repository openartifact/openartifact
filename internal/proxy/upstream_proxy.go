// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

var (
	errEnvProxyOff = errors.New(
		"repository routes upstream requests through the global proxy, but workers.proxyUpstreamEnvProxy is off",
	)
	errCustomProxyDenied  = errors.New("repository's upstream proxy is not listed in workers.proxyUpstreamCustomProxies")
	errCustomProxyInvalid = errors.New("repository's upstream proxy URL is invalid")
	errCustomProxyAuth    = errors.New("repository's upstream proxy password cannot be decrypted")
	errCustomProxyPlain   = errors.New("repository's upstream proxy credentials are not sent to a plain-http proxy")
)

// customClient is the client of one custom-proxy repository, valid for the
// settings fp was derived from.
type customClient struct {
	fp     string
	client *http.Client
}

// customClients caches the clients of the custom-proxy repositories by
// repository id; an entry is replaced when the repository's proxy settings
// change.
type customClients struct {
	mu sync.Mutex
	m  map[string]customClient
}

// WithUpstreamCustomProxies sets the forward proxies a repository may name as
// its own (workers.proxyUpstreamCustomProxies). Empty allows none. It must be
// called before the service serves requests.
func (s *Service) WithUpstreamCustomProxies(entries []string) *Service {
	s.customProxies = netutil.NewProxyAllowlist(entries)

	return s
}

// outbound is the outbound check that precedes an upstream request for repo,
// and the client to send it with. The repository's upstream proxy mode decides
// both (see models.Repository.UpstreamProxyMode):
//   - inherit: the global client; a host that goes through the proxy is only
//     checked literally;
//   - direct: a client that never uses a forward proxy; full check;
//   - proxy: HTTP(S)_PROXY for every host, NO_PROXY still applying; a host the
//     proxy is used for is only checked literally;
//   - custom: the repository's own proxy, which must be on the operator's
//     allowlist now; literal check.
//
// A proxy mode that cannot be honoured is refused: the request is never sent
// directly instead.
func (s *Service) outbound(ctx context.Context, repo *models.Repository, target string) (*http.Client, error) {
	switch repo.UpstreamProxyMode {
	case models.UpstreamProxyDirect:
		return s.directClient, netutil.ValidateOutboundURLContext(ctx, target)
	case models.UpstreamProxyEnv:
		if !s.envProxy {
			return nil, errEnvProxyOff
		}

		if s.envProxied(target) {
			return s.envClient, netutil.ValidateOutboundURLLiteral(target)
		}

		return s.envClient, netutil.ValidateOutboundURLContext(ctx, target)
	case models.UpstreamProxyCustom:
		c, err := s.customClientFor(repo)
		if err != nil {
			return nil, err
		}

		return c, netutil.ValidateOutboundURLLiteral(target)
	default:
		return s.client, validateOutbound(ctx, target, s.envProxy, s.proxyHosts)
	}
}

// envProxied reports whether the environment's proxy settings send a request
// for target through a forward proxy (NO_PROXY exempts it otherwise). A target
// that does not parse counts as proxied: the outbound check rejects it either way.
func (s *Service) envProxied(target string) bool {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, http.NoBody)
	if err != nil {
		return true
	}

	choose := s.proxyFunc
	if choose == nil {
		choose = http.ProxyFromEnvironment
	}

	u, err := choose(req)

	return err != nil || u != nil
}

// customClientFor returns the client of repo's own forward proxy, building it
// when the repository's proxy settings are new or changed.
func (s *Service) customClientFor(repo *models.Repository) (*http.Client, error) {
	u, err := url.Parse(repo.UpstreamProxyURL)
	if err != nil || !s.customProxies.Allows(u) {
		if err == nil {
			s.log.Warnw("repository upstream proxy is not allowed", "repo", repo.Name, "proxy", repo.UpstreamProxyURL)

			return nil, errCustomProxyDenied
		}

		return nil, errCustomProxyInvalid
	}

	// Proxy-Authorization would travel in the clear (the API refuses to save
	// this; a repository restored or edited around it is refused here too).
	if (repo.UpstreamProxyUsername != "" || repo.UpstreamProxyPasswordEnc != "") &&
		!netutil.IsHTTPSOrLoopbackURL(repo.UpstreamProxyURL) {
		s.log.Warnw("repository upstream proxy credentials need an https proxy", "repo", repo.Name)

		return nil, errCustomProxyPlain
	}

	fp := strings.Join([]string{repo.UpstreamProxyURL, repo.UpstreamProxyUsername, repo.UpstreamProxyPasswordEnc}, "\x00")

	s.custom.mu.Lock()
	defer s.custom.mu.Unlock()

	if c, ok := s.custom.m[repo.ID]; ok && c.fp == fp {
		return c.client, nil
	}

	if repo.UpstreamProxyUsername != "" {
		password := ""

		if repo.UpstreamProxyPasswordEnc != "" {
			if password, err = crypto.Decrypt(repo.UpstreamProxyPasswordEnc); err != nil {
				s.log.Errorw("failed to decrypt repository upstream proxy password", "repo", repo.Name, "error", err)

				return nil, errCustomProxyAuth
			}
		}

		u.User = url.UserPassword(repo.UpstreamProxyUsername, password)
	}

	c := upstreamClient(s.stall, false, nil, nil, u)

	if s.custom.m == nil {
		s.custom.m = map[string]customClient{}
	}

	s.custom.m[repo.ID] = customClient{fp: fp, client: c}

	return c, nil
}
