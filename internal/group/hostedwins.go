// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/repotype"
	pkghelm "github.com/openartifact/openartifact/pkg/helm"
)

// Hosted wins is the group's defence against dependency confusion: when an
// internal package name is also published upstream, a group of a hosted and a
// proxy member must not let the proxy's (often higher) versions or files of
// that name reach a client. Unless Repository.MergeProxyVersions is set, a
// package name that any readable hosted member holds is served from the hosted
// members only; proxies keep serving every name no hosted member holds. A
// hosted member the caller cannot read is absent (the list passed in is the
// already authorized one), so it neither owns a name nor hides the proxies.
//
// A hosted member "holds" a name when it answers a package-level document with
// 200 (404 means it does not). The batch availability check answers the same
// question from the database (database.HostedNamesHeld: a live version with a
// live file); keep the two equal. The document, per format:
//
//	npm     <name>, scoped as @scope%2fname      (the packument)
//	pypi    simple/<project>/                    (project page; files too)
//	go      <module>/@v/list                     (200 with at least a version)
//	cargo   index/<path of the crate>            (downloads: the lowercased crate)
//	nuget   v3/package/<id>/index.json           (registrations and flat container)
//	maven   <g>/<a>[/<v>]/maven-metadata.xml     (file paths: <g>/<a>/maven-metadata.xml)
//	helm    index.yaml of each hosted member     (charts/<file> only; index.yaml is
//	                                              filtered in serveHelm instead)
//	conan   v2/conans/search?q=<name>/*          (a result named <name>; files too)
//	conda   package names of the hosted members  (package files only: a name held in
//	                                              any platform hides the proxies' files
//	                                              of that name; repodata.json is
//	                                              merged in serveConda with the proxies'
//	                                              entries of those names left out)
//	terraform <name>/<system>/versions, <type>/versions
//	                                             (a module or a provider type; downloads
//	                                              are files, version details are metadata)
//	ansible api/v3/collections/<ns>/<name>/      (the collection document; version lists,
//	                                              version documents and downloads)
//	pub     api/packages/<name>                  (the package document; version
//	                                              documents and archives)
//	composer p2/<name>.json, p2/<name>~dev.json  (either document; versions are merged
//	                                              in serveComposer, dists are files)
//	docker  <image>/tags/list                    (manifests, blobs and tags)
//	ivy/sbt <group>/<module> of the file path     (any live file of the module in the
//	                                              member's table; no document to probe)
//	raw     none: no versions are merged, the first member in order wins.
//
// Requests for a file of an owned name are answered by the hosted members
// alone: a file no hosted member has is 404 (502 if one failed), never a
// proxy's. Requests for package metadata of an owned name are merged over the
// hosted members only. If no hosted member owns the name but one could not be
// asked (5xx), the request fails closed with 502: serving the proxies then
// could hand out the very versions that must be hidden.
//
// A hosted member keeps the names it holds while it can serve no version of
// them: versions quarantined (go) or yanked (rubygems) are still stored, which
// the database answers where the package document does not (PkgRef.storedNames),
// and a blocked member is asked like any other but serves nothing.
//
// Names that only index lists (cargo config.json, the nuget service index,
// pypi simple/ index) are merged unchanged: they reveal no versions.

// PkgRef is the package a request names and how to find out whether a hosted
// member holds it. A format's Hooks.PackageRef returns it; the zero value of
// owner (probing the document named by probe and altProbes) is what most
// formats use.
type PkgRef struct {
	// owner is the ownership strategy: how a hosted member is asked whether it
	// holds the package. Nil probes the member for probe and altProbes.
	owner ownerFunc
	// probe is the member path of a package-level document a hosted member
	// answers 200 for iff it holds the package.
	probe string
	// altProbes are further probe documents; the package is held when any of
	// them (or probe) answers 200. A rubygems file name is ambiguous between
	// gem names ("a-1-2.gem" is a-1 2 or a 1-2), so each reading is probed.
	altProbes []string
	// query is the raw query the probe is made with.
	query string
	// holds, when set, decides ownership from the probe's 200 answer: the
	// document lists the package among others (a search), so the status alone
	// does not say. An error makes the member's answer unknown.
	holds func(doc []byte) (bool, error)
	// accept is the Accept header the probe is made with, "" to keep the
	// client's.
	accept string
	// nonEmpty requires the 200 probe answer to carry a body (go: an empty
	// version list means the module has no versions).
	nonEmpty bool
	// storedNames, when set, are the package names (the alternative readings of
	// one request) a hosted member holds as soon as it stores a version of one:
	// for formats whose package document leaves out versions it will not serve.
	storedNames []string
	// condaName is set for a conda package file: ownership is then decided
	// from the hosted members' package names in the database, in any platform.
	condaName string
	// chartFile is set for a helm chart download: ownership is then decided
	// from the hosted members' index.yaml, not from a probe document.
	chartFile string
	// file is true for a request for a file of the package rather than for
	// its metadata.
	file bool
	// pathFor is the member path a file request is made with.
	pathFor func(*models.Repository) string
	// modules, when set, are the (group, module) readings of the request path:
	// a hosted member holds the package iff it has a file of any of them. Ivy
	// and sbt repositories serve plain files and have no package-level
	// document to probe.
	modules []fileModule
}

// ociRef is the image a docker request names. Referrers are files of the image
// like manifests and blobs.
func ociRef(req ocipath.Request, relPath string) (PkgRef, bool) {
	var file bool

	switch req.Kind { //nolint:exhaustive // uploads are refused before this point
	case ocipath.KindManifest, ocipath.KindBlob, ocipath.KindReferrers:
		file = true
	case ocipath.KindTags:
	default:
		return PkgRef{}, false
	}

	probe := "tags/list"
	if _, image := ocipath.SplitName(req.Name); image != "" {
		probe = image + "/tags/list"
	}

	return PkgRef{
		probe:   probe,
		file:    file,
		pathFor: func(*models.Repository) string { return relPath },
	}, true
}

// replies is how a hosted-wins decision is told to the client, which differs
// between plain HTTP formats and the registry protocol.
type replies struct {
	unavailable func(w http.ResponseWriter)
	notFound    func(w http.ResponseWriter, r *http.Request)
}

func httpReplies() replies {
	return replies{
		unavailable: func(w http.ResponseWriter) {
			http.Error(w, "member repository error", http.StatusBadGateway)
		},
		notFound: func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
	}
}

// applyHostedWins narrows readable for the package relPath names: the members
// to resolve the request against. done is true when it has answered w itself.
// See the comment above for the rules; it is a no-op for groups that merge
// proxy versions, groups without both a hosted and a proxy member, and
// requests that name no package.
func (h *Handler) applyHostedWins(
	w http.ResponseWriter,
	r *http.Request,
	grp *models.Repository,
	hk Hooks,
	readable, blocked []*models.Repository,
	relPath string,
	be Backend,
) ([]*models.Repository, bool) {
	if grp.MergeProxyVersions {
		return readable, false
	}

	ref, ok := hk.packageRef(relPath)
	if !ok {
		return readable, false
	}

	return h.resolveHostedWins(w, r, readable, blocked, ref, be, httpReplies())
}

// applyHostedWinsOCI is applyHostedWins for a docker group, answering in the
// registry's error format.
func (h *Handler) applyHostedWinsOCI(
	w http.ResponseWriter,
	r *http.Request,
	grp *models.Repository,
	readable, blocked []*models.Repository,
	req ocipath.Request,
	relPath string,
	be Backend,
) ([]*models.Repository, bool) {
	if grp.MergeProxyVersions {
		return readable, false
	}

	ref, ok := ociRef(req, relPath)
	if !ok {
		return readable, false
	}

	return h.resolveHostedWins(w, r, readable, blocked, ref, be, replies{
		unavailable: func(w http.ResponseWriter) {
			ocipath.WriteError(w, http.StatusBadGateway, "UNAVAILABLE", "member repository error")
		},
		notFound: func(w http.ResponseWriter, _ *http.Request) {
			code, msg := ocipath.NotFoundCode(req.Kind)
			ocipath.WriteError(w, http.StatusNotFound, code, msg)
		},
	})
}

// ownership is what asking a hosted member about a package yielded.
type ownership int

const (
	ownsNot     ownership = iota // the member does not hold the package
	ownsYes                      // it does
	ownsUnknown                  // it failed to say
)

func (h *Handler) resolveHostedWins(
	w http.ResponseWriter,
	r *http.Request,
	readable, blocked []*models.Repository,
	ref PkgRef,
	be Backend,
	rep replies,
) ([]*models.Repository, bool) {
	hosted, hasProxy := splitHosted(readable)
	owners := append(slices.Clip(hosted), blocked...)
	if len(owners) == 0 || !hasProxy {
		return readable, false
	}

	// A file the hosted members have is theirs, whatever the proxies hold.
	hostedFailed := false

	if ref.file && len(hosted) > 0 {
		served, failed := firstHit(w, r, hosted, ref.pathFor, be)
		if served {
			return nil, true
		}

		hostedFailed = failed
	}

	mr := probeRequest(r, ref)
	owned, unknown := false, false

	for _, m := range owners {
		switch h.owns(mr, m, ref, be) {
		case ownsYes:
			owned = true
		case ownsUnknown:
			unknown = true
		case ownsNot:
		}

		if owned {
			break
		}
	}

	switch {
	case owned && (ref.file || len(hosted) == 0):
		// The hosted members hold the package but not this file.
		if hostedFailed {
			rep.unavailable(w)
		} else {
			rep.notFound(w, r)
		}

		return nil, true
	case owned:
		return hosted, false
	case unknown:
		// A member that may hold the name did not answer: serving the proxies
		// could hand out what must stay hidden.
		rep.unavailable(w)
		return nil, true
	}

	return readable, false
}

type blockedOwnersKey struct{}

// withBlockedOwners records on r the blocked hosted members the caller can
// read, for the merges that must know which names they hold.
func withBlockedOwners(r *http.Request, blocked []*models.Repository) *http.Request {
	if len(blocked) == 0 {
		return r
	}

	return r.WithContext(context.WithValue(r.Context(), blockedOwnersKey{}, blocked))
}

func blockedOwners(r *http.Request) []*models.Repository {
	blocked, _ := r.Context().Value(blockedOwnersKey{}).([]*models.Repository)

	return blocked
}

// nameOwners returns the hosted members whose package names a listing merge
// keeps from the proxy members, the readable ones and the blocked ones (which
// contribute nothing to the listing), and whether a proxy member is in play.
func nameOwners(r *http.Request, readable []*models.Repository) ([]*models.Repository, bool) {
	hosted, hasProxy := splitHosted(readable)

	return append(hosted, blockedOwners(r)...), hasProxy
}

// splitHosted returns the hosted members of readable and whether it has a
// proxy member. Everything that is not a proxy is hosted.
func splitHosted(readable []*models.Repository) ([]*models.Repository, bool) {
	hosted := make([]*models.Repository, 0, len(readable))
	hasProxy := false

	for _, m := range readable {
		if m.RepoType == repotype.Proxy {
			hasProxy = true
		} else {
			hosted = append(hosted, m)
		}
	}

	return hosted, hasProxy
}

// probeRequest is the request hosted members are asked about a package with: a
// memberGetRequest for the probe document, without the client's query.
func probeRequest(r *http.Request, ref PkgRef) *http.Request {
	mr := memberGetRequest(r)
	mr.URL.RawQuery = ref.query

	if ref.accept != "" {
		mr.Header.Set("Accept", ref.accept)
	}

	return mr
}

// ownerFunc is an ownership strategy: it asks hosted member m whether it holds
// the package of ref. mr is the probe request (see probeRequest).
type ownerFunc func(h *Handler, mr *http.Request, m *models.Repository, ref PkgRef, be Backend) ownership

// owns asks hosted member m whether it holds the package of ref, by the
// strategy ref names.
func (h *Handler) owns(mr *http.Request, m *models.Repository, ref PkgRef, be Backend) ownership {
	if len(ref.storedNames) > 0 {
		held, err := h.db.HostedNamesHeld(mr.Context(), []string{m.ID}, ref.storedNames)
		if err != nil {
			h.log.Warnw("hosted member package lookup failed", "member", m.Name, "error", err)
			return ownsUnknown
		}

		if len(held) > 0 {
			return ownsYes
		}
	}

	if ref.owner != nil {
		return ref.owner(h, mr, m, ref, be)
	}

	result := ownsNot

	for _, probe := range append([]string{ref.probe}, ref.altProbes...) {
		switch h.ownsProbe(mr, m, ref, probe, be) {
		case ownsYes:
			return ownsYes
		case ownsUnknown:
			result = ownsUnknown
		case ownsNot:
		}
	}

	return result
}

// ownsProbe asks hosted member m for one probe document.
func (h *Handler) ownsProbe(mr *http.Request, m *models.Repository, ref PkgRef, probe string, be Backend) ownership {
	sw := &statusWriter{header: make(http.Header)}
	be.ServeMember(sw, mr, m, probe)

	// A handler that wrote nothing answers an empty 200, as net/http does.
	if sw.status == 0 {
		sw.status = http.StatusOK
	}

	switch {
	case sw.status == http.StatusNotFound:
		return ownsNot
	case sw.status == http.StatusOK && (!ref.nonEmpty || sw.written > 0):
		return ownsYes
	case sw.status == http.StatusOK:
		return ownsNot
	}

	return ownsUnknown
}

// ownsByDoc asks hosted member m for the probe document and lets ref decide
// from its content whether the member holds the package.
func (h *Handler) ownsByDoc(mr *http.Request, m *models.Repository, ref PkgRef, be Backend) ownership {
	sess := h.newSession(mr.Context())
	defer sess.release()

	cw := sess.capture(maxConanProbeBytes)
	be.ServeMember(cw, mr, m, ref.probe)

	switch {
	case cw.code() == http.StatusNotFound:
		return ownsNot
	case cw.code() != http.StatusOK || cw.overflow:
		return ownsUnknown
	}

	held, err := ref.holds(cw.body.Bytes())
	if err != nil {
		h.log.Warnw("member probe document unreadable", "member", m.Name, "error", err)
		return ownsUnknown
	}

	if held {
		return ownsYes
	}

	return ownsNot
}

// ownsChart reports whether hosted helm member m lists a chart that ref's
// chartFile (a chart package or its .prov) belongs to.
func (h *Handler) ownsChart(mr *http.Request, m *models.Repository, ref PkgRef, be Backend) ownership {
	sess := h.newSession(mr.Context())
	defer sess.release()

	cw := sess.capture(maxHelmIndexBytes)
	be.ServeMember(cw, mr, m, "index.yaml")

	switch {
	case cw.code() == http.StatusNotFound:
		return ownsNot
	case cw.code() != http.StatusOK || cw.overflow:
		return ownsUnknown
	}

	ix, err := pkghelm.ParseIndex(cw.body.Bytes())
	if err != nil {
		h.log.Warnw("member helm index unreadable", "member", m.Name, "error", err)
		return ownsUnknown
	}

	for cv := range ix.Versions() {
		if isChartFileOf(cv.Name, ref.chartFile) {
			return ownsYes
		}
	}

	return ownsNot
}

// isChartFileOf reports whether file is named like a file of chart name:
// "<name>-<version>" with a version starting with a digit or v<digit>.
func isChartFileOf(name, file string) bool {
	rest, ok := strings.CutPrefix(file, name+"-")
	if !ok || rest == "" {
		return false
	}

	if rest[0] == 'v' {
		rest = rest[1:]
	}

	return rest != "" && rest[0] >= '0' && rest[0] <= '9'
}

// statusWriter records the status and the amount of the body a member wrote and
// drops the body: a probe only needs to know whether the member has the
// document.
type statusWriter struct {
	header  http.Header
	status  int
	written int
}

func (s *statusWriter) Header() http.Header { return s.header }

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	s.written += len(b)

	return len(b), nil
}
