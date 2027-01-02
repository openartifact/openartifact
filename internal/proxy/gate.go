// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/blockreason"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
)

// The version gate.
//
// Two settings of a proxy repository keep versions of an upstream package from
// its clients:
//
//   - the minimum age (min_age_hours): a version the upstream published less
//     than that long ago is held back, because a freshly published malicious
//     release is usually found and pulled within hours or days;
//   - package curation (curation_mode and its rules, internal/curation): an
//     administrator's denylist or allowlist of packages and versions. A matching
//     allow rule also exempts a version from the minimum age, the path of an
//     urgent security fix.
//
// Both are one question to every format, asked of a versionGate built once per
// request (Service.gateFor) from the repository, its rules and the time: is
// this version of this package unavailable, and why (Hidden, checkGate). A
// format that knows the versions of a package from the metadata it renders
// applies the gate twice:
//
//   - in the metadata it renders, the versions that are unavailable are left out
//     (and pointers such as npm's dist-tags move to the newest version left),
//     so resolvers pick another release on their own;
//   - in the locate hook of a download, a file of an unavailable version answers
//     the error of checkGate (403 with the reason), so a client that kept or
//     guessed the file's URL gets no further.
//
// The minimum age needs a publish time; a version whose publish time the
// upstream does not state passes it (the gate only holds back what it can
// date). Curation needs only the package name and the version. A file already
// in the cache is served without asking again only when the gate is inactive:
// a download of a cached file still goes through the format's locate hook, which
// re-checks the gate before the cache is read.

// versionGate is the per-request gate; see curation.Gate.
type versionGate = curation.Gate

var (
	// errTooNew marks a version held back by the minimum age.
	errTooNew = errors.New("version is younger than the repository's minimum age")
	// errCurated marks a version unavailable under the repository's curation.
	errCurated = errors.New("version is not available under the repository's curation rules")
	// errNoCuration is returned when a repository has curation on but the
	// service has no rule source: the request fails instead of serving
	// everything.
	errNoCuration = errors.New("curation rules are not available")
)

// CurationSource supplies the curation rules of a repository (the database).
type CurationSource interface {
	ListCurationRules(ctx context.Context, repoID string) ([]curation.Rule, error)
}

// WithCuration sets where the curation rules of proxy repositories are read
// from. Without it a repository whose curation is on fails its requests closed.
// It must be called before the service serves requests.
func (s *Service) WithCuration(src CurationSource) *Service {
	s.curation = src
	return s
}

// gateFor builds the gate of repo at now. The rules are read only when the
// repository's curation is on; a failure to read them is an error, never an
// open gate.
func (s *Service) gateFor(ctx context.Context, repo *models.Repository, now time.Time) (versionGate, error) {
	var rules []curation.Rule

	if repo != nil && repo.CurationMode != "" && repo.CurationMode != curation.ModeOff {
		if s.curation == nil {
			return versionGate{}, errNoCuration
		}

		var err error

		rules, err = s.curation.ListCurationRules(ctx, repo.ID)
		if err != nil {
			return versionGate{}, fmt.Errorf("load curation rules: %w", err)
		}
	}

	return newGate(repo, rules, now), nil
}

// newGate is the gate of repo with the given rules (nil when its curation is off).
func newGate(repo *models.Repository, rules []curation.Rule, now time.Time) versionGate {
	if repo == nil {
		return versionGate{Now: now}
	}

	return curation.NewGate(repo.Format, repo.CurationMode, rules, repo.MinAgeHours, now)
}

// gateError is the refusal of a download by the gate.
type gateError struct {
	pkg, version string
	hold         curation.Hold
}

func (e *gateError) Error() string {
	return fmt.Sprintf("%s %s: %s", e.pkg, e.version, e.hold.Detail)
}

// Is makes the error match the sentinel of its source.
func (e *gateError) Is(target error) bool {
	switch target {
	case errTooNew:
		return e.hold.Source == curation.SourceMinAge
	case errCurated:
		return e.hold.Source == curation.SourceCuration
	}

	return false
}

// checkGate is nil when version of pkg is available, else the *gateError that
// answers a download of it with 403. published is zero when the upstream does
// not state it.
func checkGate(g versionGate, pkg, version string, published time.Time) error {
	if hidden, hold := g.Hidden(pkg, version, published); hidden {
		return &gateError{pkg: pkg, version: version, hold: hold}
	}

	return nil
}

// writeGateError answers a gateError with the policy refusal (see
// internal/blockreason); false when err is not one. A minimum-age refusal keeps
// its fixed message.
func writeGateError(w http.ResponseWriter, err error) bool {
	var ge *gateError
	if !errors.As(err, &ge) {
		return false
	}

	ge.block().Write(w)

	return true
}

// block is the refusal of the download the error stands for.
func (e *gateError) block() blockreason.Block {
	msg := e.hold.Detail
	if e.hold.Source == curation.SourceMinAge {
		msg = errTooNew.Error()
	}

	// The sources of a hold are named like the policies of a refusal.
	return blockreason.Block{Policy: blockreason.Policy(e.hold.Source), Package: e.pkg, Version: e.version, Message: msg}
}

// PublishTime is the publish time the upstream states for version of pkg in
// proxy repository repo, read from the metadata already in the cache (it never
// fetches). ok is false when the format has no publish time, the metadata is
// not cached or it does not date the version. The REST availability
// explanation uses it to evaluate the minimum age.
func (s *Service) PublishTime(ctx context.Context, repo *models.Repository, pkg, version string) (time.Time, bool) {
	h, found := hooks.Lookup(repo.Format)
	if !found || h.Published == nil {
		return time.Time{}, false
	}

	return h.Published(s, ctx, repo, pkg, version)
}

// CuratesFromPath reports whether a proxy repository of format refuses the
// download of a version its curation rules hide before it knows whether the
// upstream has that version: the formats gated in Service.Serve
// (Hooks.Coordinates) and the ones whose own Serve checks the path first
// (Hooks.CurationFromPath). For these a curation hold needs no cached metadata,
// and in a group the 403 ends the request even when a later member has the
// version. The batch availability check relies on it.
func CuratesFromPath(format string) bool {
	h, found := hooks.Lookup(format)

	return found && (h.Coordinates != nil || h.CurationFromPath)
}

// CachedVersions lists every version of pkg the CACHED metadata of proxy
// repository repo names, with the publish time it states, without the gate's
// verdict: the batch availability check evaluates the gate itself, with the
// rules it loaded once for the repository. It never fetches. ok is false when
// the format cannot list versions or the metadata is not cached (or not
// readable): whether the upstream has the version is then unknown.
func (s *Service) CachedVersions(ctx context.Context, repo *models.Repository, pkg string) ([]DatedVersion, bool) {
	h, found := hooks.Lookup(repo.Format)
	if !found || h.Versions == nil {
		return nil, false
	}

	return h.Versions(s, ctx, repo, pkg)
}

// PackageMissing reports whether the upstream of proxy repository repo is known
// to have no package pkg: the negative cache holds a fresh answer, 404 or 410,
// to the fetch of the document that lists its versions (Hooks.PackageKeys). It
// reads the cache alone and never fetches, so it is false when nothing was
// asked of the upstream yet, when the answer has expired, when the repository
// negative-caches nothing and for a format with no such document. A failure to reach the upstream is never recorded, so
// it never makes a package missing.
func (s *Service) PackageMissing(ctx context.Context, repo *models.Repository, pkg string) bool {
	h, found := hooks.Lookup(repo.Format)
	if !found || h.PackageKeys == nil {
		return false
	}

	now := time.Now()

	for _, key := range h.PackageKeys(s, ctx, repo, pkg) {
		entry, err := s.db.GetProxyCacheEntry(ctx, repo.ID, key)
		if err == nil && entry != nil && entry.StatusCode == http.StatusNotFound && entry.ExpiresAt.After(now) {
			return true
		}
	}

	return false
}

// VersionKey is the form two spellings of one version of format share, by
// which a version a client names is looked up among those the metadata lists
// (Hooks.VersionKey); version itself for a format that spells each version one
// way.
func VersionKey(format, version string) string {
	if h, found := hooks.Lookup(format); found && h.VersionKey != nil {
		return h.VersionKey(version)
	}

	return version
}

// ProvesVersionsAlone reports whether a cached document of one version of format
// shows that the proxy has it even when CachedVersions does not list it
// (Hooks.VersionDated, Hooks.VersionCached): the batch availability check then
// asks CachedVersion about a version the list does not name, or when no list is
// cached.
func ProvesVersionsAlone(format string) bool {
	h, found := hooks.Lookup(format)

	return found && (h.VersionCached != nil || h.VersionDated && h.Published != nil)
}

// OutlivesPackage reports whether a cached version of format still exists when
// the upstream has no list of its package (PackageMissing).
func OutlivesPackage(format string) bool {
	h, found := hooks.Lookup(format)

	return found && h.VersionCached != nil
}

// CachedVersion is what the cached document of one version says, for the
// formats of ProvesVersionsAlone; ok is false when it is not cached. It never
// fetches. The time is zero when the format states no publish time. An error
// means the cache could not be read, which says nothing about the version.
func (s *Service) CachedVersion(ctx context.Context, repo *models.Repository, pkg, version string) (time.Time, bool, error) {
	h, found := hooks.Lookup(repo.Format)

	switch {
	case !found:
		return time.Time{}, false, nil
	case h.VersionCached != nil:
		ok, err := h.VersionCached(s, ctx, repo, pkg, version)

		return time.Time{}, ok, err
	case h.VersionDated && h.Published != nil:
		published, ok := h.Published(s, ctx, repo, pkg, version)

		return published, ok, nil
	}

	return time.Time{}, false, nil
}

// Unlisted reports whether the version list of format never names version
// (Hooks.Unlisted), so that a list without it does not mean the upstream
// lacks it.
func Unlisted(format, version string) bool {
	h, found := hooks.Lookup(format)

	return found && h.Unlisted != nil && h.Unlisted(version)
}

// HeldBack is a version of an upstream package the repository's gate keeps from
// its clients.
type HeldBack struct {
	Version string
	// Published is the zero time when the upstream states none.
	Published time.Time
	Hold      curation.Hold
}

// ProxyVersion is a version of an upstream package named by the cached metadata,
// with what the repository's gate says about it and whether its files are cached.
type ProxyVersion struct {
	Version string
	// Published is the zero time when the upstream states none.
	Published time.Time
	// Held is true when the gate keeps the version from clients; Hold says why.
	Held bool
	Hold curation.Hold
	// Cached is true when a file of the version is in the proxy cache; only
	// meaningful when ProxyVersions.CacheKnown.
	Cached bool
}

// ProxyVersions is the version listing of one upstream package.
type ProxyVersions struct {
	// Supported is false when the format cannot list versions or the metadata is
	// not cached; Versions is then empty.
	Supported bool
	// CacheKnown is true when the format's cache keys name the version of a file,
	// so Cached of each version is real; false leaves every Cached false.
	CacheKnown bool
	// Versions is newest first (by publish time, then by version).
	Versions []ProxyVersion
}

// gatedVersions lists the versions of pkg the CACHED metadata of repo names,
// each marked with the gate's verdict, newest first. It never fetches.
func (s *Service) gatedVersions(ctx context.Context, repo *models.Repository, pkg string) ([]ProxyVersion, bool, error) {
	h, found := hooks.Lookup(repo.Format)
	if !found || h.Versions == nil {
		return nil, false, nil
	}

	g, err := s.gateFor(ctx, repo, time.Now())
	if err != nil {
		return nil, false, err
	}

	versions, ok := h.Versions(s, ctx, repo, pkg)
	if !ok {
		return nil, false, nil
	}

	out := make([]ProxyVersion, len(versions))
	for i, v := range versions {
		hidden, hold := g.Hidden(pkg, v.Version, v.Published)
		out[i] = ProxyVersion{Version: v.Version, Published: v.Published, Held: hidden, Hold: hold}
	}

	compare := h.CompareVersions
	if compare == nil {
		compare = strings.Compare
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].Published.Equal(out[j].Published) {
			return out[i].Published.After(out[j].Published)
		}

		return compare(out[i].Version, out[j].Version) > 0
	})

	return out, true, nil
}

// HeldBackVersions lists the versions of pkg the gate of proxy repository repo
// holds back (by the minimum age or the curation rules), newest first, computed
// from the metadata already cached: it never fetches. supported is false when
// the format cannot list versions or the metadata is not cached; the list is
// then empty.
func (s *Service) HeldBackVersions(ctx context.Context, repo *models.Repository, pkg string) ([]HeldBack, bool, error) {
	versions, ok, err := s.gatedVersions(ctx, repo, pkg)
	if err != nil || !ok {
		return nil, false, err
	}

	var held []HeldBack

	for _, v := range versions {
		if v.Held {
			held = append(held, HeldBack{Version: v.Version, Published: v.Published, Hold: v.Hold})
		}
	}

	return held, true, nil
}

// ListProxyVersions lists every version of pkg the cached metadata of proxy
// repository repo names, newest first, each with the gate's verdict and whether
// a file of it is already cached. Only the cache is read: it never fetches from
// the upstream.
//
// Formats that read the versions from one index of the whole repository (helm,
// conda) answer for any pkg, with no version when the index does not name it. A
// cached file is listed under its path, which is no package: it has no version
// list, and Supported is false.
func (s *Service) ListProxyVersions(ctx context.Context, repo *models.Repository, pkg string) (ProxyVersions, error) {
	versions, ok, err := s.gatedVersions(ctx, repo, pkg)
	if err != nil || !ok {
		return ProxyVersions{}, err
	}

	if len(versions) == 0 {
		if h, found := hooks.Lookup(repo.Format); found && h.IsMetadata != nil && !h.IsMetadata(pkg) {
			return ProxyVersions{}, nil
		}
	}

	out := ProxyVersions{Supported: true, Versions: versions}

	cached, known, err := s.cachedVersions(ctx, repo, pkg)
	if err != nil {
		return ProxyVersions{}, err
	}

	out.CacheKnown = known

	for i := range out.Versions {
		_, out.Versions[i].Cached = cached[versionID(repo.Format, out.Versions[i].Version)]
	}

	return out, nil
}
