// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/publicurl"
)

// maxMemberTags caps the tag listing read from one member.
const maxMemberTags = 16 << 20

// maxMemberTagPages bounds the pages followed for one member's tag listing.
const maxMemberTagPages = 1000

const referrersMediaType = "application/vnd.oci.image.index.v1+json"
const maxGroupReferrers = 16 << 20

var referrerDigestRE = regexp.MustCompile(`^(?:sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`)
var referrerArtifactRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/-]{0,254}$`)

// ServeOCI answers a /v2/ request addressed to the docker group grp. req is the
// parsed path and relPath the part below the group's name ("<image>/manifests/
// <ref>"): the group is a read-only view, so only pulls are served. A manifest
// or blob comes from the first member that has it (members the caller cannot
// read behave as if they did not); a tag listing is the union of every readable
// member's tags. A blocked group answers 403 DENIED.
//
// Hosted wins (unless grp.MergeProxyVersions): an image that a readable hosted
// member holds (it answers <image>/tags/list with 200) is served from the
// hosted members only — its tag list is theirs alone and a manifest or blob
// they lack is unknown, never a proxy's. Images no hosted member holds are
// served by the proxies; if a hosted member could not say, the request is
// refused with UNAVAILABLE rather than risk serving the proxy's image.
func (h *Handler) ServeOCI(
	w http.ResponseWriter,
	r *http.Request,
	grp *models.Repository,
	req ocipath.Request,
	relPath string,
	be Backend,
) {
	if ocipath.RejectNonPull(w, r, req.Kind) {
		return
	}

	if grp.Blocked {
		ocipath.WriteError(w, http.StatusForbidden, "DENIED", "repository is blocked")
		return
	}

	if req.Kind == ocipath.KindReferrers {
		if !referrerDigestRE.MatchString(req.Ref) {
			ocipath.WriteError(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
			return
		}

		if at := r.URL.Query().Get("artifactType"); at != "" && !referrerArtifactRE.MatchString(at) {
			ocipath.WriteError(w, http.StatusBadRequest, "UNSUPPORTED", "invalid artifactType")
			return
		}
	}

	members, blocked, err := h.members(r, grp)
	if err != nil {
		h.logFailure(r, "failed to load group members", grp, err)
		ocipath.WriteError(w, http.StatusInternalServerError, "UNKNOWN", "internal error")

		return
	}

	authPath := func(*models.Repository) string { return relPath }

	w, readable, err := authorizeMembers(w, r, members, be, authPath)
	if err == nil {
		blocked, err = readableOf(r, blocked, be, authPath)
	}

	if err != nil {
		h.logFailure(r, "failed to authorize group members", grp, err)
		w.Header().Set("Cache-Control", "no-store")
		ocipath.WriteError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "member authorization unavailable")

		return
	}

	readable, done := h.applyHostedWinsOCI(w, r, grp, readable, blocked, req, relPath, be)
	if done {
		return
	}

	if req.Kind == ocipath.KindTags {
		h.serveTags(w, r, readable, req, relPath, be)
		return
	}

	if req.Kind == ocipath.KindReferrers {
		h.serveReferrers(w, r, readable, relPath, be)
		return
	}

	served, memberFailed := firstHit(w, r, readable, func(*models.Repository) string { return relPath }, be)
	if served {
		return
	}

	if memberFailed {
		ocipath.WriteError(w, http.StatusBadGateway, "UNAVAILABLE", "member repository error")
		return
	}

	code, msg := ocipath.NotFoundCode(req.Kind)
	ocipath.WriteError(w, http.StatusNotFound, code, msg)
}

type referrerDescriptor struct {
	Digest       string `json:"digest"`
	MediaType    string `json:"mediaType"` //nolint:tagliatelle // OCI Image Specification requires this exact camelCase field.
	Size         *int64 `json:"size"`
	ArtifactType string `json:"artifactType"` //nolint:tagliatelle // OCI Image Specification requires this exact camelCase field.
}

type referrerUnion struct {
	all    []json.RawMessage
	seen   map[string]referrerDescriptor
	budget int
}

func (u *referrerUnion) add(raw json.RawMessage, filter string) bool {
	var d referrerDescriptor
	if json.Unmarshal(raw, &d) != nil || !referrerDigestRE.MatchString(d.Digest) ||
		d.MediaType == "" || d.Size == nil || *d.Size < 0 {
		return false
	}

	if filter != "" && d.ArtifactType != filter {
		return true
	}

	if prev, ok := u.seen[d.Digest]; ok {
		return prev.MediaType == d.MediaType && *prev.Size == *d.Size
	}

	// Bound the accumulated copy even though the per-member capture slot is
	// released between upstream reads.
	u.budget -= len(raw) + 1
	if u.budget < 0 {
		return false
	}

	u.seen[d.Digest] = d
	u.all = append(u.all, raw)

	return true
}

// serveReferrers merges the readable members selected by the hosted-wins
// policy. An incomplete listing is an error, not evidence of absent signatures.
func (h *Handler) serveReferrers(w http.ResponseWriter, r *http.Request, members []*models.Repository, relPath string, be Backend) {
	mr := memberGetRequest(r)
	filter := r.URL.Query().Get("artifactType")
	mr.URL.RawQuery = ""
	if filter != "" {
		mr.URL.RawQuery = url.Values{"artifactType": {filter}}.Encode()
	}

	sess := h.newSession(r.Context())
	defer sess.release()

	u := referrerUnion{
		all: make([]json.RawMessage, 0), seen: make(map[string]referrerDescriptor), budget: maxGroupReferrers,
	}
	found := false
	w.Header().Set("Cache-Control", "no-store")

	for _, m := range members {
		mfound, mfailed := h.memberReferrers(sess, mr, m, relPath, filter, &u, be)
		sess.release()

		if mfailed {
			ocipath.WriteError(w, http.StatusBadGateway, "UNAVAILABLE", "member repository error")
			return
		}

		if mfound {
			found = true
		}
	}

	if !found {
		code, msg := ocipath.NotFoundCode(ocipath.KindReferrers)
		ocipath.WriteError(w, http.StatusNotFound, code, msg)

		return
	}

	body, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": referrersMediaType, "manifests": u.all})
	if err != nil {
		ocipath.WriteError(w, http.StatusInternalServerError, "UNKNOWN", "internal error")
		return
	}

	if filter != "" {
		w.Header().Set("Oci-Filters-Applied", "artifactType")
	}

	w.Header().Set("Content-Type", referrersMediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// memberReferrers reads every referrer of one member. A member that paginates
// (a proxy forwarding a registry's first page) answers with a rel="next" Link;
// it is followed until exhausted so the merged list is never silently cut.
func (h *Handler) memberReferrers(
	sess *mergeSession,
	mr *http.Request,
	m *models.Repository,
	relPath, filter string,
	u *referrerUnion,
	be Backend,
) (bool, bool) {
	pageReq := mr.Clone(mr.Context())
	budget := maxMemberTags
	last := ""
	found := false

	for range maxMemberTagPages {
		rec := sess.capture(budget)
		be.ServeMember(rec, pageReq, m, relPath)

		switch rec.code() {
		case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
			return found, found
		case http.StatusOK:
		default:
			return found, true
		}

		var doc struct {
			SchemaVersion int               `json:"schemaVersion"` //nolint:tagliatelle // OCI Image Specification requires this exact camelCase field.
			MediaType     string            `json:"mediaType"`     //nolint:tagliatelle // OCI Image Specification requires this exact camelCase field.
			Manifests     []json.RawMessage `json:"manifests"`
		}

		if rec.overflow || json.Unmarshal(rec.body.Bytes(), &doc) != nil ||
			doc.SchemaVersion != 2 || (doc.MediaType != "" && doc.MediaType != referrersMediaType) || doc.Manifests == nil {
			return found, true
		}

		found = true
		for _, raw := range doc.Manifests {
			if !u.add(raw, filter) {
				return found, true
			}
		}

		budget -= rec.body.Len()

		query, more := nextPageQuery(rec.header.Get("Link"))
		if !more {
			return found, false
		}

		next := query.Get("last")
		if next == "" || next == last || !referrerDigestRE.MatchString(next) {
			return found, true
		}

		last = next
		pageQuery := url.Values{}
		if filter != "" {
			pageQuery.Set("artifactType", filter)
		}

		for _, k := range []string{"n", "last"} {
			if v := query.Get(k); v != "" {
				pageQuery.Set(k, v)
			}
		}

		pageReq.URL.RawQuery = pageQuery.Encode()
	}

	h.log.Warnw("group member referrer list has too many pages", "group_member", m.Name)

	return found, true
}

// serveTags merges the tags of every member that knows the image, paginating
// the union (n, last) the way a single registry would.
func (h *Handler) serveTags(
	w http.ResponseWriter,
	r *http.Request,
	members []*models.Repository,
	req ocipath.Request,
	relPath string,
	be Backend,
) {
	// Members are read in full; pagination applies to the merged list.
	// Always with GET: a HEAD to a member carries no body to merge, and the
	// group drops the body itself when answering HEAD.
	mr := memberGetRequest(r)
	mr.URL.RawQuery = ""

	var (
		tags   []string
		found  bool
		failed bool
	)

	sess := h.newSession(r.Context())
	defer sess.release()

	for _, m := range members {
		mt, mfound, mfailed := h.memberTags(sess, mr, m, relPath, be)
		failed = failed || mfailed

		if mfound {
			found = true
			tags = append(tags, mt...)
		}
	}

	sess.release()

	if !found {
		if failed {
			ocipath.WriteError(w, http.StatusBadGateway, "UNAVAILABLE", "member repository error")
			return
		}

		ocipath.WriteError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")

		return
	}

	if failed {
		// A member erred or its listing could not be read to the end: this
		// union may be missing tags, so no cache may keep it.
		w.Header().Set("Cache-Control", "no-store")
	}

	slices.Sort(tags)
	tags = slices.Compact(tags)

	name := publicurl.ClientName(r.Context(), req.Name)

	page, next, ok := paginateTags(tags, r.URL.Query().Get("last"), r.URL.Query().Get("n"))
	if !ok {
		ocipath.WriteError(w, http.StatusBadRequest, "PAGINATION_NUMBER_INVALID", "invalid n")
		return
	}

	if next != "" {
		q := url.Values{"last": {next}, "n": {strconv.Itoa(len(page))}}
		w.Header().Set("Link", "</v2/"+name+"/tags/list?"+q.Encode()+`>; rel="next"`)
	}

	body, err := json.Marshal(map[string]any{"name": name, "tags": page})
	if err != nil {
		ocipath.WriteError(w, http.StatusInternalServerError, "UNKNOWN", "internal error")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)

	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// memberTags reads every tag of one member. A member that paginates by default
// (a proxy forwarding a registry's first page) answers with a rel="next" Link;
// it is followed until exhausted so the merged list is never silently cut. found
// reports that the member knows the image; failed that the list may be
// incomplete or the member erred.
func (h *Handler) memberTags(
	sess *mergeSession,
	mr *http.Request,
	m *models.Repository,
	relPath string,
	be Backend,
) ([]string, bool, bool) {
	var (
		tags  []string
		found bool
	)

	pageReq := mr.Clone(mr.Context())
	budget := maxMemberTags
	last := ""

	for range maxMemberTagPages {
		rec := sess.capture(budget)
		be.ServeMember(rec, pageReq, m, relPath)

		switch {
		case rec.code() == http.StatusOK && !rec.overflow:
		case rec.code() == http.StatusOK || rec.code() >= http.StatusInternalServerError:
			return tags, found, true
		case found:
			return tags, found, true // a later page vanished
		default:
			return nil, false, false // unknown to this member or not readable
		}

		var doc struct {
			Tags []string `json:"tags"`
		}

		if json.Unmarshal(rec.body.Bytes(), &doc) != nil {
			return tags, found, true
		}

		found = true
		tags = append(tags, doc.Tags...)
		budget -= rec.body.Len()

		query, more := nextPageQuery(rec.header.Get("Link"))
		if !more {
			return tags, found, false
		}

		// A next page that does not move forward would loop forever.
		next := query.Get("last")
		if next == "" || next == last {
			return tags, found, true
		}

		last = next
		pageReq.URL.RawQuery = query.Encode()
	}

	h.log.Warnw("group member tag list has too many pages", "group_member", m.Name)

	return tags, found, true
}

var linkNextRE = regexp.MustCompile(`^<([^>]*)>\s*;\s*rel="?next"?`)

// nextPageQuery returns the n/last query of a rel="next" Link; more is false
// when the listing has no further page. A Link that cannot be followed comes
// back with more set and no "last", which the caller treats as a failure.
func nextPageQuery(link string) (url.Values, bool) {
	m := linkNextRE.FindStringSubmatch(strings.TrimSpace(link))
	if m == nil {
		return nil, false
	}

	u, err := url.Parse(m[1])
	if err != nil {
		return nil, true
	}

	q := u.Query()
	out := url.Values{}

	for _, k := range []string{"n", "last"} {
		if v := q.Get(k); v != "" {
			out.Set(k, v)
		}
	}

	return out, true
}

// paginateTags applies the registry pagination parameters to the sorted tags:
// only tags after last, at most n of them. next is the last tag of a page that
// has more after it.
func paginateTags(tags []string, last, nStr string) ([]string, string, bool) {
	if last != "" {
		i, _ := slices.BinarySearch(tags, last)
		if i < len(tags) && tags[i] == last {
			i++
		}

		tags = tags[i:]
	}

	if nStr == "" {
		return nonNil(tags), "", true
	}

	n, err := strconv.Atoi(nStr)
	if err != nil || n < 0 {
		return nil, "", false
	}

	switch {
	case n == 0:
		return []string{}, "", true
	case n >= len(tags):
		return nonNil(tags), "", true
	}

	return tags[:n], tags[n-1], true
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}
