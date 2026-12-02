// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const githubCacheService = "/twirp/github.actions.results.api.v1.CacheService/"

type githubCacheAPI struct {
	base      *url.URL
	token     string
	client    *http.Client
	version   string
	readPace  githubCachePace
	writePace githubCachePace
}

type githubCachePace struct {
	mu       sync.Mutex
	interval time.Duration
	limiter  *rate.Limiter
}

func (p *githubCachePace) wait(ctx context.Context, maxWait time.Duration) error {
	p.mu.Lock()
	if p.interval == 0 {
		p.mu.Unlock()
		return ctx.Err()
	}
	if p.limiter == nil {
		p.limiter = rate.NewLimiter(rate.Every(p.interval), 1)
	}
	limiter := p.limiter
	p.mu.Unlock()
	waitCtx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	// Wait cancels its reservation if waitCtx ends; abandoned requests cannot
	// push the queue's next usable slot indefinitely into the future.
	return limiter.Wait(waitCtx)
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

func (a *githubCacheAPI) call(ctx context.Context, method string, in githubCacheRequest) (githubCacheResponse, error) {
	// Retry transient service responses with the same immutable key/version.
	// A lost reservation response is handled by the publisher's verified lookup.
	var out githubCacheResponse
	var err error
	for attempt := range 3 {
		var retry time.Duration
		out, retry, err = a.callOnce(ctx, method, in)
		if retry == 0 || attempt == 2 {
			return out, err
		}
		// Jitter only schedules retries; it is not used for secrets or identifiers.
		timer := time.NewTimer(retry + githubRetryJitter())
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		case <-timer.C:
		}
	}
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
		return out, 0, cacheTransportError(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Service messages can contain URLs or credentials. Status is sufficient.
		var retry time.Duration
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			retry = time.Second
			if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
				retry = min(time.Duration(seconds)*time.Second, time.Minute)
			} else if at, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil && at.After(time.Now()) {
				retry = min(time.Until(at), time.Minute)
			}
		}
		return out, retry, fmt.Errorf("%w: %s HTTP %d", ErrGitHubCacheTransfer, method, resp.StatusCode)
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

func cacheTransportError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// net/url.Error includes its full signed URL; never return it.
	return ErrGitHubCacheTransfer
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

func (a *githubCacheAPI) publish(ctx context.Context, key string, file *os.File, size int64) error {
	in := githubCacheRequest{Key: key, Version: a.version}
	out, err := a.call(ctx, "CreateCacheEntry", in)
	if err != nil {
		return err
	}
	if !out.OK {
		return fmt.Errorf("%w: cache reservation refused", ErrGitHubCacheTransfer)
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
func (a *githubCacheAPI) upload(ctx context.Context, location string, file *os.File, size int64) error {
	if err := validateCacheTransferURL(location); err != nil {
		return err
	}
	if size == 0 {
		return a.put(ctx, location, http.NoBody, 0, http.Header{"X-Ms-Blob-Type": {"BlockBlob"}})
	}
	const blockSize = int64(8 << 20)
	var blocks []string
	for offset := int64(0); offset < size; offset += blockSize {
		id := base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "%08d", len(blocks)))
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
		blocks = append(blocks, "<Latest>"+id+"</Latest>")
	}
	list := "<?xml version=\"1.0\" encoding=\"utf-8\"?><BlockList>" + strings.Join(blocks, "") + "</BlockList>"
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

func (a *githubCacheAPI) put(ctx context.Context, location string, data io.Reader, size int64, headers http.Header) error {
	if headers == nil {
		headers = make(http.Header)
	}
	headers.Set("X-Ms-Version", "2021-12-02")
	headers.Set("X-Ms-Date", time.Now().UTC().Format(http.TimeFormat))
	for attempt := range 3 {
		if attempt > 0 && data != http.NoBody {
			seeker, ok := data.(io.Seeker)
			if !ok {
				return ErrGitHubCacheTransfer
			}
			if _, err := seeker.Seek(0, io.SeekStart); err != nil {
				return ErrGitHubCacheTransfer
			}
		}
		resp, err := a.transfer(ctx, http.MethodPut, location, data, size, headers)
		if err != nil {
			return err
		}
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status == http.StatusCreated {
			return nil
		}
		if attempt == 2 || (status != http.StatusTooManyRequests && status < 500) {
			return fmt.Errorf("%w: upload HTTP %d", ErrGitHubCacheTransfer, status)
		}
		timer := time.NewTimer(time.Second + githubRetryJitter())
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ErrGitHubCacheTransfer
}

func githubRetryJitter() time.Duration {
	var value [1]byte
	if _, err := rand.Read(value[:]); err != nil {
		return 0
	}
	return time.Duration(value[0]) * time.Millisecond
}
