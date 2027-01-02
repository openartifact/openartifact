// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// azureMaxPutBlob is the largest body of a single Put Blob (x-ms-version
	// 2019-12-12 and later).
	azureMaxPutBlob int64 = 5000 << 20

	// azureListPageSize is the page size of the staging walk.
	azureListPageSize = 5000

	// azureCopyPollInterval is the first wait between polls of a pending copy;
	// it doubles up to azureCopyPollMax.
	azureCopyPollInterval = 250 * time.Millisecond
	azureCopyPollMax      = 5 * time.Second

	// azureCopyMaxWait bounds how long a promotion waits for a copy to finish.
	azureCopyMaxWait = time.Hour

	// azureCopyAttempts bounds how often a promotion looks at the blob again
	// because another writer changed it in the meantime.
	azureCopyAttempts = 5

	// azurePartListCap is how many part numbers an incomplete-upload error lists.
	azurePartListCap = 10

	azureCopyStatusHeader = "X-Ms-Copy-Status"
	azureCopySuccess      = "success"
	azureCopyPending      = "pending"

	// azureContentType is the content type of every blob.
	azureContentType = "application/octet-stream"
)

// ErrAzureCopyFailed is returned when Azure reports a server-side copy as
// failed or aborted.
var ErrAzureCopyFailed = errors.New("azure: server-side copy failed")

// errAzureCopyCondition reports that nothing was copied, because the source or
// the target of the copy is no longer what it was when it was looked at. Not
// every server says which of the two.
var errAzureCopyCondition = errors.New("azure: copy condition not met")

var (
	_ StagingStore          = (*AzureBlobStore)(nil)
	_ MultipartStagingStore = (*AzureBlobStore)(nil)
)

// StagingSupported reports that the Azure backend has a staging area: the
// blobs under staging/ in the same container.
func (a *AzureBlobStore) StagingSupported() bool { return true }

// PresignStagingPut returns a SAS URL (permissions create + write) for a single
// Put Blob of the staging object id. A SAS cannot sign the body length, so the
// size is checked against the staging object by the caller (StatStaging).
// Objects above the Put Blob limit need a multipart upload.
func (a *AzureBlobStore) PresignStagingPut(ctx context.Context, id string, size int64, ttl time.Duration) (PresignedPut, error) {
	key, err := stagingKey(id)
	if err != nil {
		return PresignedPut{}, err
	}

	if size > azureMaxPutBlob {
		return PresignedPut{}, fmt.Errorf(
			"%w: %d bytes exceed the Azure Put Blob limit of %d",
			ErrSingleUploadTooLarge,
			size,
			azureMaxPutBlob,
		)
	}

	expires := a.now().Add(ClampStagingTTL(ttl)).UTC().Truncate(time.Second)

	u, err := a.sasURL(ctx, azureSAS{blob: key, permissions: "cw", expiry: expires}, nil)
	if err != nil {
		return PresignedPut{}, err
	}

	return PresignedPut{
		URL:     u,
		Headers: map[string]string{"x-ms-blob-type": "BlockBlob"},
		Expires: expires,
	}, nil
}

// StatStaging describes a staging object; its ETag is the version. Properties
// and metadata the uploader gave it are dropped first (resetStaged), so that the
// version the caller verifies and promotes is free of them.
func (a *AzureBlobStore) StatStaging(ctx context.Context, id string) (StagedObject, error) {
	key, err := stagingKey(id)
	if err != nil {
		return StagedObject{}, err
	}

	obj, h, err := a.statBlob(ctx, key)
	if errors.Is(err, ErrBlobNotFound) {
		return StagedObject{}, ErrStagingNotFound
	}

	if err != nil {
		return StagedObject{}, err
	}

	if obj.Version, err = a.resetStaged(ctx, key, h); err != nil {
		return StagedObject{}, err
	}

	return obj, nil
}

// statBlob describes the blob key (size and ETag) and returns the headers it
// was read from; a missing blob is an error wrapping ErrBlobNotFound.
func (a *AzureBlobStore) statBlob(ctx context.Context, key string) (StagedObject, http.Header, error) {
	h, err := a.headBlob(ctx, key)
	if err != nil {
		return StagedObject{}, nil, err
	}

	size, err := azureContentLength(h)
	if err != nil {
		return StagedObject{}, nil, fmt.Errorf("azure: head %s: %w", key, err)
	}

	etag := h.Get("ETag")
	if etag == "" {
		return StagedObject{}, nil, fmt.Errorf("%w: head %s returned no ETag", ErrAzureUnexpectedStatus, key)
	}

	return StagedObject{Size: size, Version: etag}, h, nil
}

// OpenStaging reads a staging object, conditional on its ETag.
func (a *AzureBlobStore) OpenStaging(ctx context.Context, id, version string) (io.ReadCloser, error) {
	key, err := stagingKey(id)
	if err != nil {
		return nil, err
	}

	return a.openBlobIfMatch(ctx, key, version)
}

// openBlobIfMatch reads the blob key if it still has the ETag version
// (ErrStagingChanged when it has not, ErrStagingNotFound when it is gone).
func (a *AzureBlobStore) openBlobIfMatch(ctx context.Context, key, version string) (io.ReadCloser, error) {
	if version == "" {
		return nil, fmt.Errorf("%w: no version to open", ErrStagingChanged)
	}

	resp, err := a.do(ctx, azureCall{method: http.MethodGet, blob: key, header: map[string]string{"If-Match": version}})
	if err != nil {
		return nil, err
	}

	switch {
	case azureOK(resp):
		return resp.Body, nil
	case resp.StatusCode == http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, ErrStagingNotFound
	case resp.StatusCode == http.StatusPreconditionFailed:
		_ = resp.Body.Close()
		return nil, ErrStagingChanged
	}

	defer func() { _ = resp.Body.Close() }()

	return nil, azureStatusError("get", resp)
}

// PromoteStaging copies a staging object to the content-addressed blob with a
// server-side Copy Blob (the bytes never pass through OpenArtifact). The copy is
// conditional on the staging object still having the ETag that was verified
// (x-ms-source-if-match), so an overwrite through the still-valid SAS after
// verification cannot put unverified bytes under a content-addressed name.
func (a *AzureBlobStore) PromoteStaging(ctx context.Context, id, sha256, version string, metadata map[string]string) error {
	src, err := stagingKey(id)
	if err != nil {
		return err
	}

	return a.promoteBlob(ctx, src, sha256, version, metadata)
}

// promoteBlob is PromoteStaging for the object src (a staging object or a
// completed upload).
//
// The blob belongs to every upload of the same content, and another one may
// have stored and recorded it at any time. It is therefore never deleted here,
// and only written while it is absent or the leftover of a copy that failed: a
// copy still pending is awaited, whoever started it, and a stored blob is left
// alone. A failed copy stays as it is, Exists does not count it.
func (a *AzureBlobStore) promoteBlob(ctx context.Context, src, sha256, version string, metadata map[string]string) error {
	if err := ValidateBlobID(sha256); err != nil {
		return err
	}

	if version == "" {
		return fmt.Errorf("%w: no version to promote", ErrStagingChanged)
	}

	dst := azureBlobKey(sha256)
	headers := azureMetaHeaders(metadata)
	headers["x-ms-copy-source"] = a.blobURL(src)
	headers["x-ms-source-if-match"] = version

	lost := fmt.Errorf("%w: %s keeps changing", ErrAzureCopyFailed, dst)

	for range azureCopyAttempts {
		h, err := a.settledBlob(ctx, dst)

		switch {
		case errors.Is(err, ErrBlobNotFound):
			delete(headers, "If-Match")
			headers["If-None-Match"] = "*"
		case err != nil:
			return err
		case azureBlobStored(h):
			return nil
		default:
			delete(headers, "If-None-Match")
			headers["If-Match"] = h.Get("ETag")
		}

		status, err := a.startCopy(ctx, dst, headers)

		switch {
		case errors.Is(err, errAzureCopyCondition):
			if err := a.checkVersion(ctx, src, version); err != nil {
				return err
			}

			lost = err // so it was dst: look at it again
		case err != nil || status == azureCopySuccess:
			return err
		default:
			return a.awaitCopy(ctx, dst)
		}
	}

	return lost
}

// awaitCopy waits for the copy to dst that was accepted and reports whether dst
// has its content then.
func (a *AzureBlobStore) awaitCopy(ctx context.Context, dst string) error {
	h, err := a.settledBlob(ctx, dst)
	if err != nil {
		return err
	}

	if azureBlobStored(h) {
		return nil
	}

	return fmt.Errorf(
		"%w: %s to %s: %s", ErrAzureCopyFailed, h.Get(azureCopyStatusHeader), dst, h.Get("X-Ms-Copy-Status-Description"),
	)
}

// checkVersion reports whether the staging blob key still has the ETag version:
// nil, ErrStagingChanged or ErrStagingNotFound.
func (a *AzureBlobStore) checkVersion(ctx context.Context, key, version string) error {
	h, err := a.headBlob(ctx, key)

	switch {
	case errors.Is(err, ErrBlobNotFound):
		return ErrStagingNotFound
	case err == nil && h.Get("ETag") != version:
		return ErrStagingChanged
	}

	return err
}

// startCopy sends Copy Blob and returns the copy status of the response, or an
// error wrapping errAzureCopyCondition when a condition in headers does not hold
// or another copy to dst is pending.
func (a *AzureBlobStore) startCopy(ctx context.Context, dst string, headers map[string]string) (string, error) {
	resp, err := a.do(ctx, azureCall{method: http.MethodPut, blob: dst, header: headers})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", ErrStagingNotFound
	case resp.StatusCode == http.StatusConflict, resp.StatusCode == http.StatusPreconditionFailed:
		return "", fmt.Errorf("%w: %w", errAzureCopyCondition, azureStatusError("copy", resp))
	case !azureOK(resp):
		return "", azureStatusError("copy", resp)
	}

	return resp.Header.Get(azureCopyStatusHeader), nil
}

// azureBlobStored reports whether the HEAD response h is of a blob that has its
// content. The target of a copy exists from the start of the copy on, and keeps
// existing when the copy fails or is aborted.
func azureBlobStored(h http.Header) bool { return azureCopyDone(h.Get(azureCopyStatusHeader)) }

// azureCopyDone is azureBlobStored for a copy status, "" for a blob that is not
// the target of a copy.
func azureCopyDone(status string) bool { return status == "" || status == azureCopySuccess }

// settledBlob is headBlob once no copy to the blob is pending any more.
func (a *AzureBlobStore) settledBlob(ctx context.Context, blob string) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, azureCopyMaxWait)
	defer cancel()

	interval := a.copyPollInterval

	for {
		h, err := a.headBlob(ctx, blob)
		if err != nil || h.Get(azureCopyStatusHeader) != azureCopyPending {
			return h, err
		}

		timer := time.NewTimer(interval)

		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("azure: waiting for copy to %s: %w", blob, ctx.Err())
		case <-timer.C:
		}

		interval = min(interval*2, azureCopyPollMax)
	}
}

// resetStaged gives the staging blob key, as described by the HEAD response h,
// the properties Put writes (content type application/octet-stream, nothing
// else) and no metadata. The uploader chose both, and a promotion copies them to
// the blob. It returns the ETag the blob has then.
func (a *AzureBlobStore) resetStaged(ctx context.Context, key string, h http.Header) (string, error) {
	etag := h.Get("ETag")

	plain := h.Get("Content-Type") == azureContentType
	for _, name := range []string{
		"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Content-MD5",
	} {
		plain = plain && h.Get(name) == ""
	}

	if !plain {
		var err error
		if etag, err = a.putBlobComp(
			ctx,
			key,
			"properties",
			etag,
			map[string]string{"x-ms-blob-content-type": azureContentType},
		); err != nil {
			return "", err
		}
	}

	for name := range h {
		if strings.HasPrefix(name, "X-Ms-Meta-") {
			return a.putBlobComp(ctx, key, "metadata", etag, nil)
		}
	}

	return etag, nil
}

// putBlobComp sends a body-less PUT <key>?comp=<comp> (Set Blob Properties, Set
// Blob Metadata) for a staging blob that still has the ETag version, and returns
// its new ETag.
func (a *AzureBlobStore) putBlobComp(ctx context.Context, key, comp, version string, headers map[string]string) (string, error) {
	header := map[string]string{"If-Match": version}
	maps.Copy(header, headers)

	resp, err := a.do(ctx, azureCall{method: http.MethodPut, blob: key, query: url.Values{"comp": {comp}}, header: header})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", ErrStagingNotFound
	case resp.StatusCode == http.StatusPreconditionFailed:
		return "", ErrStagingChanged
	case !azureOK(resp):
		return "", azureStatusError("set blob "+comp, resp)
	}

	return resp.Header.Get("ETag"), nil
}

// DeleteStaging removes a staging object; a missing object is not an error. A
// blob that only has uncommitted blocks (an unfinished multipart upload) does
// not exist for Delete Blob: Azure discards such blocks by itself after a week.
func (a *AzureBlobStore) DeleteStaging(ctx context.Context, id string) error {
	key, err := stagingKey(id)
	if err != nil {
		return err
	}

	return a.deleteBlob(ctx, key)
}

// WalkStaging lists staging objects last modified before olderThan. Blobs
// without a readable modification time are skipped.
func (a *AzureBlobStore) WalkStaging(ctx context.Context, olderThan time.Time, fn func(ids []string) error) error {
	marker := ""

	for {
		page, err := a.listBlobs(ctx, stagingPrefix, marker, azureListPageSize)
		if err != nil {
			return err
		}

		var ids []string

		for _, b := range page.Blobs {
			modified, err := http.ParseTime(b.Properties.LastModified)
			if err != nil || !modified.Before(olderThan) {
				continue
			}

			id := strings.TrimPrefix(b.Name, stagingPrefix)
			if _, err := stagingKey(id); err != nil {
				continue
			}

			ids = append(ids, id)
		}

		if len(ids) > 0 {
			if err := fn(ids); err != nil {
				return err
			}
		}

		if page.NextMarker == "" {
			return nil
		}

		marker = page.NextMarker
	}
}

// MultipartSupported reports that the Azure backend stages multipart uploads as
// block blobs.
func (a *AzureBlobStore) MultipartSupported() bool { return true }

// InitiateMultipart opens a multipart upload. Azure needs no server-side
// upload object: blocks are staged on the blob itself, so the handle is empty.
func (a *AzureBlobStore) InitiateMultipart(_ context.Context, id string, _, _ int64) (string, error) {
	if _, err := stagingKey(id); err != nil {
		return "", err
	}

	return "", nil
}

// azureBlockID is the block id of part number: the base64 of a fixed-width
// decimal (all block ids of a blob must have the same length).
func azureBlockID(number int) string {
	return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%08d", number)))
}

// PresignStagingPart returns a SAS URL (permission write) for Put Block of part
// number of the staging object id. A SAS cannot sign the block length, so
// CompleteMultipart checks the sizes.
func (a *AzureBlobStore) PresignStagingPart(
	ctx context.Context,
	id, _ string,
	number int,
	_ int64,
	ttl time.Duration,
) (PresignedPut, error) {
	key, err := stagingKey(id)
	if err != nil {
		return PresignedPut{}, err
	}

	if number < 1 || number > MaxParts {
		return PresignedPut{}, fmt.Errorf("%w: part number %d is outside 1..%d", ErrInvalidPartPlan, number, MaxParts)
	}

	expires := a.now().Add(ClampStagingTTL(ttl)).UTC().Truncate(time.Second)
	block := url.Values{"comp": {"block"}, "blockid": {azureBlockID(number)}}

	u, err := a.sasURL(ctx, azureSAS{blob: key, permissions: "w", expiry: expires}, block)
	if err != nil {
		return PresignedPut{}, err
	}

	return PresignedPut{
		URL:     u,
		Headers: map[string]string{},
		Expires: expires,
	}, nil
}

// azureBlockList is the subset of the Get Block List response the store needs.
type azureBlockList struct {
	Uncommitted []struct {
		Name string `xml:"Name"`
		Size int64  `xml:"Size"`
	} `xml:"UncommittedBlocks>Block"`
}

// CompleteMultipart checks that every planned block was staged with its planned
// size and commits them as the staging blob (Put Block List). It is idempotent:
// a committed staging blob of the right size means a previous call did it.
func (a *AzureBlobStore) CompleteMultipart(ctx context.Context, id, _ string, size, partSize int64) error {
	key, err := stagingKey(id)
	if err != nil {
		return err
	}

	h, err := a.headBlob(ctx, key)

	switch {
	case err == nil:
		if got, lenErr := azureContentLength(h); lenErr == nil && got == size {
			return nil
		}
	case !errors.Is(err, ErrBlobNotFound):
		return err
	}

	staged, err := a.uncommittedBlocks(ctx, key)
	if err != nil {
		return err
	}

	blockIDs, err := plannedBlockIDs(staged, size, partSize)
	if err != nil {
		return err
	}

	if _, err := a.putBlockList(ctx, key, blockIDs, nil); err != nil {
		return err
	}

	h, err = a.headBlob(ctx, key)
	if err != nil {
		return fmt.Errorf("azure: verify assembled %s: %w", key, err)
	}

	got, err := azureContentLength(h)
	if err != nil {
		return fmt.Errorf("azure: verify assembled %s: %w", key, err)
	}

	if got != size {
		return fmt.Errorf("%w: the assembled object has %d bytes, want %d", ErrMultipartIncomplete, got, size)
	}

	return nil
}

// uncommittedBlocks returns the staged, uncommitted blocks of blob by block id
// with their sizes. A blob that does not exist has none.
func (a *AzureBlobStore) uncommittedBlocks(ctx context.Context, blob string) (map[string]int64, error) {
	resp, err := a.do(ctx, azureCall{
		method: http.MethodGet,
		blob:   blob,
		query:  url.Values{"comp": {"blocklist"}, "blocklisttype": {"uncommitted"}},
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return map[string]int64{}, nil
	}

	if !azureOK(resp) {
		return nil, azureStatusError("get block list", resp)
	}

	var list azureBlockList
	if err := xml.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("azure: decode block list: %w", err)
	}

	staged := make(map[string]int64, len(list.Uncommitted))
	for _, b := range list.Uncommitted {
		staged[b.Name] = b.Size
	}

	return staged, nil
}

// plannedBlockIDs returns the block ids of parts 1..PartCount in order, or
// ErrMultipartIncomplete naming the parts that are missing or have the wrong
// size. The one empty part of an empty object has no block.
func plannedBlockIDs(staged map[string]int64, size, partSize int64) ([]string, error) {
	count := PartCount(size, partSize)
	blockIDs := make([]string, 0, count)

	var missing, wrong []int

	for n := 1; n <= count; n++ {
		want := PartLength(size, partSize, n)
		if want == 0 {
			continue
		}

		blockID := azureBlockID(n)

		switch got, ok := staged[blockID]; {
		case !ok:
			missing = append(missing, n)
		case got != want:
			wrong = append(wrong, n)
		}

		blockIDs = append(blockIDs, blockID)
	}

	if len(missing) == 0 && len(wrong) == 0 {
		return blockIDs, nil
	}

	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "missing parts "+partList(missing))
	}

	if len(wrong) > 0 {
		problems = append(problems, "parts with the wrong size "+partList(wrong))
	}

	return nil, fmt.Errorf("%w: %s", ErrMultipartIncomplete, strings.Join(problems, "; "))
}

// partList renders part numbers, the first azurePartListCap of them.
func partList(numbers []int) string {
	shown := numbers[:min(len(numbers), azurePartListCap)]
	parts := make([]string, len(shown))

	for i, n := range shown {
		parts[i] = strconv.Itoa(n)
	}

	list := strings.Join(parts, ", ")
	if more := len(numbers) - len(shown); more > 0 {
		list += " and " + strconv.Itoa(more) + " more"
	}

	return list
}

// putBlockList commits the blocks, in order, as the content of blob (Put Block
// List). Latest picks the uncommitted block of an id over a committed one. The
// extra headers (blob metadata) are sent with the commit. It returns the ETag
// of the committed blob.
func (a *AzureBlobStore) putBlockList(ctx context.Context, blob string, blockIDs []string, extra map[string]string) (string, error) {
	body := azureBlockListBody(blockIDs)

	header := map[string]string{"Content-Type": "application/xml", "x-ms-blob-content-type": azureContentType}
	maps.Copy(header, extra)

	resp, err := a.do(ctx, azureCall{
		method: http.MethodPut,
		blob:   blob,
		query:  url.Values{"comp": {"blocklist"}},
		header: header,
		body:   strings.NewReader(body),
		length: int64(len(body)),
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if !azureOK(resp) {
		return "", azureStatusError("put block list", resp)
	}

	return resp.Header.Get("ETag"), nil
}

// azureBlockListBody encodes the ordered, base64 block IDs for a Put Block List.
// Both Shared Key storage and the signed URLs used by Actions Cache use this wire format.
func azureBlockListBody(blockIDs []string) string {
	var sb strings.Builder

	sb.WriteString(`<?xml version="1.0" encoding="utf-8"?><BlockList>`)

	for _, id := range blockIDs {
		sb.WriteString("<Latest>" + id + "</Latest>")
	}

	sb.WriteString("</BlockList>")

	return sb.String()
}
