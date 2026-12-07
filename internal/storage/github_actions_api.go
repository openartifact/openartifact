// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const githubCacheService = "/twirp/github.actions.results.api.v1.CacheService/"

type githubCacheAPI struct {
	base      *url.URL
	token     string
	client    *http.Client
	version   string
	readPace  githubCachePace
	writePace githubCachePace
	// retries counts the requests retried after throttling, a server error or
	// a lost connection; nil until SetMetrics.
	retries prometheus.Counter
}

type githubCacheRequest struct {
	Key       string `json:"key"`
	Version   string `json:"version"`
	SizeBytes string `json:"size_bytes,omitempty"`
}

type githubCacheResponse struct {
	OK            bool   `json:"ok"`
	UploadURL     string `json:"signed_upload_url"`
	DownloadURL   string `json:"signed_download_url"`
	MatchedKey    string `json:"matched_key"`
	UploadCamel   string `json:"signedUploadUrl,omitempty"`   //nolint:tagliatelle // GitHub protobuf JSON spelling.
	DownloadCamel string `json:"signedDownloadUrl,omitempty"` //nolint:tagliatelle // GitHub protobuf JSON spelling.
	MatchedCamel  string `json:"matchedKey,omitempty"`        //nolint:tagliatelle // GitHub protobuf JSON spelling.
}

func newGitHubCacheAPI(endpoint, token string) (*githubCacheAPI, error) {
	base, err := url.Parse(endpoint)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil ||
		base.RawQuery != "" || base.Fragment != "" || token == "" {
		return nil, fmt.Errorf("%w: HTTPS ACTIONS_RESULTS_URL and ACTIONS_RUNTIME_TOKEN are required", ErrGitHubCacheConfig)
	}
	client := newStreamingHTTPClient(nil)
	// No runtime credential or signed URL may follow an arbitrary redirect.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &githubCacheAPI{base: base, token: token, client: client, version: githubCacheVersion()}, nil
}

// retry runs one operation under the shared retry policy and counts its retries.
func (a *githubCacheAPI) retry(ctx context.Context, run func() (time.Duration, error)) error {
	return retryGitHubCache(ctx, func() {
		if a.retries != nil {
			a.retries.Inc()
		}
	}, run)
}

func (a *githubCacheAPI) call(ctx context.Context, method string, in githubCacheRequest) (githubCacheResponse, error) {
	// Retry transient service responses with the same immutable key/version.
	// A lost reservation response is handled by the publisher's verified lookup.
	var out githubCacheResponse
	err := a.retry(ctx, func() (time.Duration, error) {
		var retry time.Duration
		var err error
		out, retry, err = a.callOnce(ctx, method, in)
		return retry, err
	})
	return out, err
}

func (a *githubCacheAPI) callOnce(ctx context.Context, method string, in githubCacheRequest) (githubCacheResponse, time.Duration, error) {
	var out githubCacheResponse
	pace := &a.writePace
	maxWait := time.Minute
	if method == "GetCacheEntryDownloadURL" {
		pace = &a.readPace
		maxWait = 5 * time.Second
	}
	if err := pace.wait(ctx, maxWait); err != nil {
		return out, 0, err
	}
	data, err := json.Marshal(in)
	if err != nil {
		return out, 0, err
	}
	target := a.base.ResolveReference(&url.URL{Path: githubCacheService + method})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(data))
	if err != nil {
		return out, 0, ErrGitHubCacheTransfer
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		err = cacheTransportError(ctx)
		return out, transportRetryDelay(err), err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict && method == "CreateCacheEntry" {
		return out, 0, errGitHubCacheReservation
	}
	if resp.StatusCode != http.StatusOK {
		// Service messages can contain URLs or credentials. Status is sufficient.
		return out, githubRetryDelay(resp), fmt.Errorf("%w: %s HTTP %d", ErrGitHubCacheTransfer, method, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return out, 0, fmt.Errorf("%w: invalid %s response", ErrGitHubCacheTransfer, method)
	}
	if out.UploadURL == "" {
		out.UploadURL = out.UploadCamel
	}
	if out.DownloadURL == "" {
		out.DownloadURL = out.DownloadCamel
	}
	if out.MatchedKey == "" {
		out.MatchedKey = out.MatchedCamel
	}
	return out, 0, nil
}

func (a *githubCacheAPI) lookup(ctx context.Context, key string) (string, error) {
	out, err := a.call(ctx, "GetCacheEntryDownloadURL", githubCacheRequest{Key: key, Version: a.version})
	if err != nil {
		return "", err
	}
	if !out.OK {
		return "", ErrBlobNotFound
	}
	if out.MatchedKey != key {
		return "", fmt.Errorf("%w: lookup returned a different cache key", ErrGitHubCacheTransfer)
	}
	if err := validateCacheTransferURL(out.DownloadURL); err != nil {
		return "", err
	}
	return out.DownloadURL, nil
}

func validateCacheTransferURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: invalid transfer URL", ErrGitHubCacheTransfer)
	}
	return nil
}

// errGitHubCacheConnection is a failed connection, a reset or a timeout: worth
// another attempt, unlike a refusal.
var errGitHubCacheConnection = fmt.Errorf("%w: connection failed", ErrGitHubCacheTransfer)

// errGitHubCacheReservation is a reservation another upload holds. The cache
// answers it with HTTP 409 or an unsuccessful CreateCacheEntry.
var errGitHubCacheReservation = fmt.Errorf("%w: %w", ErrGitHubCacheReserved, ErrGitHubCacheTransfer)

func cacheTransportError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// net/url.Error includes its full signed URL; never return it.
	return errGitHubCacheConnection
}

// transportRetryDelay is the wait before retrying err: only connection
// failures are retried.
func transportRetryDelay(err error) time.Duration {
	if errors.Is(err, errGitHubCacheConnection) {
		return githubConnectionRetryDelay
	}
	return 0
}

// download opens a signed object for reading. Throttling, server errors and
// connection failures are retried with backoff; any other status (a missing
// object, an expired grant) is returned for the caller to judge.
func (a *githubCacheAPI) download(ctx context.Context, location string) (*http.Response, error) {
	var resp *http.Response
	err := a.retry(ctx, func() (time.Duration, error) {
		r, err := a.transfer(ctx, http.MethodGet, location, nil, 0, nil)
		if err != nil {
			return transportRetryDelay(err), err
		}
		delay := githubRetryDelay(r)
		if delay == 0 {
			resp = r
			return 0, nil
		}
		_ = r.Body.Close()
		return delay, fmt.Errorf("%w: download HTTP %d", ErrGitHubCacheTransfer, r.StatusCode)
	})
	return resp, err
}

func (a *githubCacheAPI) transfer(
	ctx context.Context, method, location string, data io.Reader, size int64, headers http.Header,
) (*http.Response, error) {
	if err := validateCacheTransferURL(location); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, location, data)
	if err != nil {
		return nil, ErrGitHubCacheTransfer
	}
	req.ContentLength = size
	maps.Copy(req.Header, headers)
	// The signed URL authorizes this request; do not send the runtime bearer.
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, cacheTransportError(ctx)
	}
	return resp, nil
}

func (a *githubCacheAPI) publish(ctx context.Context, key string, file io.ReaderAt, size int64) error {
	in := githubCacheRequest{Key: key, Version: a.version}
	out, err := a.call(ctx, "CreateCacheEntry", in)
	if err != nil {
		return err
	}
	if !out.OK {
		return errGitHubCacheReservation
	}
	if err := a.upload(ctx, out.UploadURL, file, size); err != nil {
		return err
	}
	in.SizeBytes = strconv.FormatInt(size, 10)
	out, err = a.call(ctx, "FinalizeCacheEntryUpload", in)
	if err != nil {
		return err
	}
	if !out.OK {
		return fmt.Errorf("%w: cache finalization refused", ErrGitHubCacheTransfer)
	}
	return nil
}

// upload speaks the Azure block-blob protocol used by Actions Cache v2.
// Bounded sequential blocks avoid buffering image layers in memory.
func (a *githubCacheAPI) upload(ctx context.Context, location string, file io.ReaderAt, size int64) error {
	if err := validateCacheTransferURL(location); err != nil {
		return err
	}
	if size == 0 {
		return a.put(ctx, location, strings.NewReader(""), 0, http.Header{"X-Ms-Blob-Type": {"BlockBlob"}})
	}
	const blockSize = int64(azureUploadBlockSize)
	var blocks []string
	for offset := int64(0); offset < size; offset += blockSize {
		id := azureBlockID(len(blocks) + 1)
		blockURL, err := url.Parse(location)
		if err != nil {
			return ErrGitHubCacheTransfer
		}
		query := blockURL.Query()
		query.Set("comp", "block")
		query.Set("blockid", id)
		blockURL.RawQuery = query.Encode()
		n := min(blockSize, size-offset)
		if err := a.put(ctx, blockURL.String(), io.NewSectionReader(file, offset, n), n, nil); err != nil {
			return err
		}
		blocks = append(blocks, id)
	}
	list := azureBlockListBody(blocks)
	listURL, err := url.Parse(location)
	if err != nil {
		return ErrGitHubCacheTransfer
	}
	query := listURL.Query()
	query.Set("comp", "blocklist")
	listURL.RawQuery = query.Encode()
	return a.put(ctx, listURL.String(), strings.NewReader(list), int64(len(list)),
		http.Header{"Content-Type": {"application/xml"}})
}

func (a *githubCacheAPI) put(ctx context.Context, location string, data io.ReadSeeker, size int64, headers http.Header) error {
	if headers == nil {
		headers = make(http.Header)
	}
	headers.Set("X-Ms-Version", "2021-12-02")
	headers.Set("X-Ms-Date", time.Now().UTC().Format(http.TimeFormat))
	return a.retry(ctx, func() (time.Duration, error) {
		if _, err := data.Seek(0, io.SeekStart); err != nil {
			return 0, ErrGitHubCacheTransfer
		}
		resp, err := a.transfer(ctx, http.MethodPut, location, data, size, headers)
		if err != nil {
			return transportRetryDelay(err), err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusCreated {
			return 0, nil
		}
		return githubRetryDelay(resp), fmt.Errorf("%w: upload HTTP %d", ErrGitHubCacheTransfer, resp.StatusCode)
	})
}
