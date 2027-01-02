// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// azureSASTimeFormat is the ISO 8601 UTC form of the st and se SAS fields.
const azureSASTimeFormat = "2006-01-02T15:04:05Z"

var _ Presigner = (*AzureBlobStore)(nil)

// azureSAS describes a service SAS for one blob.
type azureSAS struct {
	// blob is the blob name inside the container.
	blob string
	// permissions are the sp letters in the fixed order racwd ("r", "w", "cw").
	permissions string
	// expiry is when the SAS stops working (second precision).
	expiry time.Time
	// contentDisposition and contentType override the response headers (rscd, rsct).
	contentDisposition string
	contentType        string
}

// azureSASResource is the signed resource (sr) of a blob SAS.
const azureSASResource = "b"

// sasQuery returns the query parameters of a blob service SAS (sv 2020-10-02)
// signed with the account key (or a user delegation key under Entra ID). Only HTTPS is accepted (spr) when the endpoint
// is HTTPS.
//
// String to sign for sv >= 2018-11-09 and < 2020-12-06 ("Create a service SAS"):
//
//	sp \n st \n se \n canonicalizedResource \n si \n sip \n spr \n sv \n sr \n
//	snapshot \n rscc \n rscd \n rsce \n rscl \n rsct
//
// The canonicalized resource is /blob/<account>/<container>/<blob> whatever the
// addressing of the endpoint (Azurite's path-style account segment is not part
// of it, unlike for Shared Key). Fields are URL-decoded.
func (a *AzureBlobStore) sasQuery(ctx context.Context, s azureSAS) (url.Values, error) {
	if a.tokens != nil {
		return a.userDelegationSASQuery(ctx, s)
	}

	expiry := s.expiry.UTC().Format(azureSASTimeFormat)

	protocol := ""
	if strings.HasPrefix(a.baseURL, "https://") {
		protocol = "https"
	}

	stringToSign := strings.Join([]string{
		s.permissions,
		"", // st: valid from now on
		expiry,
		"/blob/" + a.accountName + "/" + a.containerName + "/" + s.blob,
		"", // si
		"", // sip
		protocol,
		azureAPIVersion,
		azureSASResource,
		"",                   // snapshot
		"",                   // rscc
		s.contentDisposition, // rscd
		"",                   // rsce
		"",                   // rscl
		s.contentType,        // rsct
	}, "\n")

	q := url.Values{
		"sv":  {azureAPIVersion},
		"sr":  {azureSASResource},
		"sp":  {s.permissions},
		"se":  {expiry},
		"sig": {a.sign(stringToSign)},
	}

	if protocol != "" {
		q.Set("spr", protocol)
	}

	if s.contentDisposition != "" {
		q.Set("rscd", s.contentDisposition)
	}

	if s.contentType != "" {
		q.Set("rsct", s.contentType)
	}

	return q, nil
}

// sasURL returns the URL of the blob with the SAS query and any extra request
// parameters (comp=block&blockid=...) appended.
func (a *AzureBlobStore) sasURL(ctx context.Context, s azureSAS, extra url.Values) (string, error) {
	q, err := a.sasQuery(ctx, s)
	if err != nil {
		return "", err
	}

	maps.Copy(q, extra)

	return a.blobURL(s.blob) + "?" + q.Encode(), nil
}

// PresignURL returns a SAS URL for direct blob download.
func (a *AzureBlobStore) PresignURL(ctx context.Context, sha256 string, ttl time.Duration) (string, error) {
	return a.PresignGet(ctx, sha256, ttl, PresignGetOptions{})
}

// PresignGet returns a read-only SAS URL for the blob with a clamped TTL (a
// TTL <= 0 selects the store's configured presign TTL). The response overrides
// in opts are part of the signature. Signing is local: no request is made.
func (a *AzureBlobStore) PresignGet(ctx context.Context, sha256 string, ttl time.Duration, opts PresignGetOptions) (string, error) {
	if err := ValidateBlobID(sha256); err != nil {
		return "", err
	}

	if ttl <= 0 {
		ttl = a.presignTTL
	}

	return a.sasURL(ctx, azureSAS{
		blob:               azureBlobKey(sha256),
		permissions:        "r",
		expiry:             a.now().Add(clampTTL(ttl)),
		contentDisposition: opts.ContentDisposition,
		contentType:        opts.ContentType,
	}, nil)
}

// azureDelegationKey is a user delegation key: an Entra-authorized signing key
// valid for a time window, used instead of the account key.
type azureDelegationKey struct {
	XMLName       xml.Name `xml:"UserDelegationKey"`
	SignedOID     string   `xml:"SignedOid"`
	SignedTID     string   `xml:"SignedTid"`
	SignedStart   string   `xml:"SignedStart"`
	SignedExpiry  string   `xml:"SignedExpiry"`
	SignedService string   `xml:"SignedService"`
	SignedVersion string   `xml:"SignedVersion"`
	Value         string   `xml:"Value"`

	expiry time.Time
	secret []byte
}

// azureDelegationCache holds the current user delegation key.
type azureDelegationCache struct {
	mu  sync.Mutex
	key *azureDelegationKey
}

const (
	// azureDelegationLifetime is how long a fetched delegation key is requested
	// to live, at least; the SAS URLs it signs must expire before it does.
	azureDelegationLifetime = 2 * time.Hour
	// azureDelegationMaxLifetime is the service's cap on a key.
	azureDelegationMaxLifetime = 7 * 24 * time.Hour
	// azureDelegationBackdate absorbs clock skew between this host and Azure.
	azureDelegationBackdate = 5 * time.Minute
)

// delegationKey returns a key valid from now until at least until, fetching one
// (Get User Delegation Key) when the cached key does not cover that window.
func (a *AzureBlobStore) delegationKey(ctx context.Context, until time.Time) (*azureDelegationKey, error) {
	a.delegation.mu.Lock()
	defer a.delegation.mu.Unlock()

	now := a.now().UTC()
	if k := a.delegation.key; k != nil && k.expiry.After(until) && k.expiry.After(now.Add(azureTokenRefreshSkew)) {
		return k, nil
	}

	expiry := now.Add(azureDelegationLifetime)
	if end := until.Add(time.Hour); end.After(expiry) {
		expiry = end
	}

	if expiry.After(now.Add(azureDelegationMaxLifetime)) {
		expiry = now.Add(azureDelegationMaxLifetime)
	}

	expiry = expiry.Truncate(time.Second)
	body := "<?xml version=\"1.0\" encoding=\"utf-8\"?><KeyInfo><Start>" +
		now.Add(-azureDelegationBackdate).Format(azureSASTimeFormat) + "</Start><Expiry>" +
		expiry.Format(azureSASTimeFormat) + "</Expiry></KeyInfo>"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		a.serviceURL+"?"+url.Values{"restype": {"service"}, "comp": {"userdelegationkey"}}.Encode(), strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("azure: create request: %w", err)
	}

	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("X-Ms-Date", now.Format(http.TimeFormat))
	req.Header.Set("X-Ms-Version", azureAPIVersion)

	if err := a.authorize(ctx, req); err != nil {
		return nil, err
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("azure: user delegation key request: %w", err)
	}
	defer resp.Body.Close()

	if !azureOK(resp) {
		return nil, azureStatusError("Get User Delegation Key", resp)
	}

	var k azureDelegationKey
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&k); err != nil {
		return nil, fmt.Errorf("azure: decode user delegation key: %w", err)
	}

	if k.secret, err = base64.StdEncoding.DecodeString(k.Value); err != nil || len(k.secret) == 0 {
		return nil, fmt.Errorf("%w: user delegation key has no valid value", ErrAzureUnexpectedStatus)
	}

	if k.expiry, err = time.Parse(azureSASTimeFormat, k.SignedExpiry); err != nil {
		return nil, fmt.Errorf("%w: user delegation key expiry: %w", ErrAzureUnexpectedStatus, err)
	}

	a.delegation.key = &k

	return &k, nil
}

// userDelegationSASQuery returns the query parameters of a blob SAS signed with
// a user delegation key. String to sign for sv 2020-02-10 .. 2020-10-02 ("Create
// a user delegation SAS"):
//
//	sp \n st \n se \n canonicalizedResource \n skoid \n sktid \n skt \n ske \n
//	sks \n skv \n saoid \n suoid \n scid \n sip \n spr \n sv \n sr \n snapshot \n
//	rscc \n rscd \n rsce \n rscl \n rsct
func (a *AzureBlobStore) userDelegationSASQuery(ctx context.Context, s azureSAS) (url.Values, error) {
	expiryTime := s.expiry.UTC()

	k, err := a.delegationKey(ctx, expiryTime)
	if err != nil {
		return nil, err
	}

	expiry := expiryTime.Format(azureSASTimeFormat)

	protocol := ""
	if strings.HasPrefix(a.baseURL, "https://") {
		protocol = "https"
	}

	stringToSign := strings.Join([]string{
		s.permissions,
		"", // st
		expiry,
		"/blob/" + a.accountName + "/" + a.containerName + "/" + s.blob,
		k.SignedOID,
		k.SignedTID,
		k.SignedStart,
		k.SignedExpiry,
		k.SignedService,
		k.SignedVersion,
		"", // saoid
		"", // suoid
		"", // scid
		"", // sip
		protocol,
		azureAPIVersion,
		azureSASResource,
		"", // snapshot
		"", // rscc
		s.contentDisposition,
		"", // rsce
		"", // rscl
		s.contentType,
	}, "\n")

	mac := hmac.New(sha256.New, k.secret)
	mac.Write([]byte(stringToSign))

	q := url.Values{
		"sv":    {azureAPIVersion},
		"sr":    {azureSASResource},
		"sp":    {s.permissions},
		"se":    {expiry},
		"skoid": {k.SignedOID},
		"sktid": {k.SignedTID},
		"skt":   {k.SignedStart},
		"ske":   {k.SignedExpiry},
		"sks":   {k.SignedService},
		"skv":   {k.SignedVersion},
		"sig":   {base64.StdEncoding.EncodeToString(mac.Sum(nil))},
	}

	if protocol != "" {
		q.Set("spr", protocol)
	}

	if s.contentDisposition != "" {
		q.Set("rscd", s.contentDisposition)
	}

	if s.contentType != "" {
		q.Set("rsct", s.contentType)
	}

	return q, nil
}
