// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Values of StorageConfig.AzureAuth.
const (
	// AzureAuthSharedKey signs requests with the account key (the default).
	AzureAuthSharedKey = "shared_key"
	// AzureAuthEntra tries the credential chain: client secret, workload
	// identity, then managed identity.
	AzureAuthEntra = "entra"
	// AzureAuthClientSecret uses an app registration's client secret.
	AzureAuthClientSecret = "client_secret"
	// AzureAuthWorkloadIdentity exchanges a federated (Kubernetes service
	// account) token for an Entra token.
	AzureAuthWorkloadIdentity = "workload_identity"
	// AzureAuthManagedIdentity asks the instance metadata service (or the App
	// Service identity endpoint) of the host.
	AzureAuthManagedIdentity = "managed_identity"
)

const (
	// azureStorageScope is the Entra scope of the Blob service in every cloud.
	azureStorageScope = "https://storage.azure.com/.default"
	// azureStorageResource is the same audience as a v1 resource.
	azureStorageResource = "https://storage.azure.com/"
	// azureDefaultAuthority is the public cloud's Entra authority.
	azureDefaultAuthority = "https://login.microsoftonline.com"
	// azureIMDSEndpoint is the instance metadata token endpoint of a VM / AKS node.
	azureIMDSEndpoint = "http://169.254.169.254/metadata/identity/oauth2/token"
	// azureTokenRefreshSkew is how long before expiry a cached token is replaced.
	azureTokenRefreshSkew = 5 * time.Minute
	// azureTokenTimeout bounds one token request.
	azureTokenTimeout = 30 * time.Second
	// azureJWTBearerAssertion is the client_assertion_type of a federated token.
	azureJWTBearerAssertion = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" //nolint:gosec // an OAuth type URN
)

// Sentinel errors for Entra ID authentication.
var (
	ErrAzureAuthInvalid = errors.New(
		"azure: AzureAuth must be shared_key, entra, client_secret, workload_identity or managed_identity",
	)
	ErrAzureAccountKeyForbidden = errors.New("azure: AzureAccountKey is only used with AzureAuth shared_key")
	ErrAzureEntraIncomplete     = errors.New("azure: the Entra credential is incomplete")
	ErrAzureAuthorityInvalid    = errors.New("azure: AzureAuthorityHost must be an http(s) URL without query")
	ErrAzureTokenRequest        = errors.New("azure: token request failed")
)

// azureTokenSource yields bearer tokens for the Blob service.
type azureTokenSource interface {
	token(ctx context.Context) (string, error)
}

// azureToken is a cached bearer token.
type azureToken struct {
	value   string
	expires time.Time
}

// azureTokenCache caches the token of a fetch function until shortly before it
// expires; concurrent callers share one refresh.
type azureTokenCache struct {
	fetch func(ctx context.Context) (azureToken, error)
	now   func() time.Time

	mu  sync.Mutex
	cur azureToken
}

func (c *azureTokenCache) token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cur.value != "" && c.now().Add(azureTokenRefreshSkew).Before(c.cur.expires) {
		return c.cur.value, nil
	}

	t, err := c.fetch(ctx)
	if err != nil {
		return "", err
	}

	c.cur = t

	return t.value, nil
}

// azureTokenResponse is the JSON of every Entra token endpoint.
type azureTokenResponse struct {
	AccessToken string `json:"access_token"`
	// ExpiresIn is seconds (a number on the v2 endpoint, a string on IMDS).
	ExpiresIn json.Number `json:"expires_in"`
	// ExpiresOn is unix seconds on IMDS (a string).
	ExpiresOn json.Number `json:"expires_on"`
}

// parseAzureToken reads a token endpoint answer.
func parseAzureToken(body []byte, now time.Time) (azureToken, error) {
	var r azureTokenResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return azureToken{}, fmt.Errorf("%w: decode: %w", ErrAzureTokenRequest, err)
	}

	if r.AccessToken == "" {
		return azureToken{}, fmt.Errorf("%w: no access_token in the response", ErrAzureTokenRequest)
	}

	if n, err := r.ExpiresOn.Int64(); err == nil && n > 0 {
		return azureToken{r.AccessToken, time.Unix(n, 0)}, nil
	}

	if n, err := r.ExpiresIn.Int64(); err == nil && n > 0 {
		return azureToken{r.AccessToken, now.Add(time.Duration(n) * time.Second)}, nil
	}

	return azureToken{}, fmt.Errorf("%w: no expiry in the response", ErrAzureTokenRequest)
}

// azureTokenDo sends req and returns the parsed token. The error never carries
// the response body beyond Entra's own error text (no secret is echoed there).
func azureTokenDo(client *http.Client, req *http.Request, now time.Time) (azureToken, error) {
	resp, err := client.Do(req) //nolint:gosec // the endpoints are operator configuration
	if err != nil {
		return azureToken{}, fmt.Errorf("%w: %w", ErrAzureTokenRequest, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return azureToken{}, fmt.Errorf("%w: read: %w", ErrAzureTokenRequest, err)
	}

	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 512 {
			msg = msg[:512]
		}

		return azureToken{}, fmt.Errorf("%w: %s returned %d: %s", ErrAzureTokenRequest, req.URL.Host, resp.StatusCode, msg)
	}

	return parseAzureToken(body, now)
}

// azureEntraConfig is the resolved credential settings.
type azureEntraConfig struct {
	mode          string
	tenantID      string
	clientID      string
	clientSecret  string
	federatedFile string
	authorityHost string
	// imdsEndpoint overrides the IMDS token endpoint (tests).
	imdsEndpoint string
}

// resolveAzureEntra fills the settings the config leaves empty from the
// standard Azure environment (the variables the AKS workload identity webhook
// and the Azure SDKs use).
func resolveAzureEntra(cfg StorageConfig) azureEntraConfig {
	pick := func(v, env string) string {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}

		return strings.TrimSpace(os.Getenv(env))
	}

	return azureEntraConfig{
		mode:          cfg.AzureAuth,
		tenantID:      pick(cfg.AzureTenantID, "AZURE_TENANT_ID"),
		clientID:      pick(cfg.AzureClientID, "AZURE_CLIENT_ID"),
		clientSecret:  pick(cfg.AzureClientSecret, "AZURE_CLIENT_SECRET"),
		federatedFile: pick(cfg.AzureFederatedTokenFile, "AZURE_FEDERATED_TOKEN_FILE"),
		authorityHost: pick(cfg.AzureAuthorityHost, "AZURE_AUTHORITY_HOST"),
	}
}

// newAzureTokenSource builds the credential of c, or fails when the settings
// of the chosen mode are incomplete. In the entra chain the first credential
// whose settings are present wins; managed identity is the last resort and
// needs no settings.
func newAzureTokenSource(c azureEntraConfig, now func() time.Time) (azureTokenSource, error) {
	authority := strings.TrimRight(c.authorityHost, "/")
	if authority == "" {
		authority = azureDefaultAuthority
	}

	if u, err := url.Parse(authority); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" {
		return nil, ErrAzureAuthorityInvalid
	}

	switch c.mode {
	case AzureAuthClientSecret:
		if c.tenantID == "" || c.clientID == "" || c.clientSecret == "" {
			return nil, fmt.Errorf("%w: client_secret needs a tenant id, a client id and a client secret", ErrAzureEntraIncomplete)
		}
	case AzureAuthWorkloadIdentity:
		if c.tenantID == "" || c.clientID == "" || c.federatedFile == "" {
			return nil, fmt.Errorf(
				"%w: workload_identity needs a tenant id, a client id and a federated token file",
				ErrAzureEntraIncomplete,
			)
		}
	}

	return &azureTokenCache{fetch: azureFetchFor(c, authority, &http.Client{Timeout: azureTokenTimeout}, now), now: now}, nil
}

// azureFetchFor picks the token fetch of the configured mode.
func azureFetchFor(
	c azureEntraConfig,
	authority string,
	client *http.Client,
	now func() time.Time,
) func(context.Context) (azureToken, error) {
	hasApp := c.tenantID != "" && c.clientID != ""

	switch c.mode {
	case AzureAuthClientSecret:
		return azureClientSecretFetch(client, authority, c, now)
	case AzureAuthWorkloadIdentity:
		return azureWorkloadFetch(client, authority, c, now)
	case AzureAuthManagedIdentity:
		return azureManagedFetch(client, c, now)
	}

	switch { // AzureAuthEntra: the first credential that is configured
	case hasApp && c.clientSecret != "":
		return azureClientSecretFetch(client, authority, c, now)
	case hasApp && c.federatedFile != "":
		return azureWorkloadFetch(client, authority, c, now)
	default:
		return azureManagedFetch(client, c, now)
	}
}

// azureTenantTokenRequest posts a client-credentials grant to the tenant's v2
// token endpoint with the extra credential form fields.
func azureTenantTokenRequest(
	ctx context.Context, client *http.Client, authority string, c azureEntraConfig, extra url.Values, now time.Time,
) (azureToken, error) {
	form := url.Values{
		"grant_type": {"client_credentials"},
		"client_id":  {c.clientID},
		"scope":      {azureStorageScope},
	}
	maps.Copy(form, extra)

	endpoint := authority + "/" + url.PathEscape(c.tenantID) + "/oauth2/v2.0/token"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return azureToken{}, fmt.Errorf("%w: %w", ErrAzureTokenRequest, err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return azureTokenDo(client, req, now)
}

func azureClientSecretFetch(
	client *http.Client,
	authority string,
	c azureEntraConfig,
	now func() time.Time,
) func(context.Context) (azureToken, error) {
	return func(ctx context.Context) (azureToken, error) {
		return azureTenantTokenRequest(ctx, client, authority, c, url.Values{"client_secret": {c.clientSecret}}, now())
	}
}

func azureWorkloadFetch(
	client *http.Client,
	authority string,
	c azureEntraConfig,
	now func() time.Time,
) func(context.Context) (azureToken, error) {
	return func(ctx context.Context) (azureToken, error) {
		// The kubelet rotates the projected token: read it at every refresh.
		assertion, err := os.ReadFile(c.federatedFile)
		if err != nil {
			return azureToken{}, fmt.Errorf("%w: read federated token: %w", ErrAzureTokenRequest, err)
		}

		return azureTenantTokenRequest(ctx, client, authority, c, url.Values{
			"client_assertion_type": {azureJWTBearerAssertion},
			"client_assertion":      {strings.TrimSpace(string(assertion))},
		}, now())
	}
}

// azureManagedFetch asks the App Service / Functions identity endpoint when
// IDENTITY_ENDPOINT and IDENTITY_HEADER are set, else the IMDS of the VM or
// AKS node. A client id selects a user-assigned identity.
func azureManagedFetch(client *http.Client, c azureEntraConfig, now func() time.Time) func(context.Context) (azureToken, error) {
	return func(ctx context.Context) (azureToken, error) {
		endpoint := c.imdsEndpoint
		appService := os.Getenv("IDENTITY_ENDPOINT")
		header := os.Getenv("IDENTITY_HEADER")

		q := url.Values{"resource": {azureStorageResource}, "api-version": {"2018-02-01"}}
		hdr := http.Header{"Metadata": {"true"}}

		switch {
		case endpoint != "":
		case appService != "" && header != "":
			endpoint = appService
			q.Set("api-version", "2019-08-01")

			hdr = http.Header{"X-Identity-Header": {header}}
		default:
			endpoint = azureIMDSEndpoint
		}

		if c.clientID != "" {
			q.Set("client_id", c.clientID)
		}

		//nolint:gosec // endpoint is the IMDS or App Service identity endpoint, operator configuration
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		if err != nil {
			return azureToken{}, fmt.Errorf("%w: %w", ErrAzureTokenRequest, err)
		}

		req.Header = hdr

		return azureTokenDo(client, req, now())
	}
}

// bearer returns the Authorization header value of an Entra request.
func azureBearer(ctx context.Context, src azureTokenSource) (string, error) {
	t, err := src.token(ctx)
	if err != nil {
		return "", err
	}

	return "Bearer " + t, nil
}
