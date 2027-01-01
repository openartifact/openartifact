// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
)

// MaxAvailabilityBatch bounds the package versions of one batch availability
// request.
const MaxAvailabilityBatch = 1000

// proxyReadConcurrency bounds the cached-metadata reads of a batch that run at
// once (one read per proxy member and distinct package).
const proxyReadConcurrency = 8

// Values of AvailabilityBatchResult.Status.
const (
	StatusAvailable = "available"
	StatusHeld      = "held"
	StatusNotFound  = "not_found"
	StatusUnknown   = "unknown"
)

// Sources of the reasons only a batch gives.
const (
	sourceNotFound = "not_found"
	sourceUnknown  = "unknown"
)

// ErrBatchFormat: the batch reads the generic package tables and the proxy's
// cached package metadata, which a registry (docker) repository has neither of.
var ErrBatchFormat = errors.New("batch availability is not supported for registry (docker) repositories")

// BatchAvailabilityStore is the part of the database ExplainAvailabilityBatch needs.
type BatchAvailabilityStore interface {
	AvailabilityStore
	ListGroupMemberRepositories(ctx context.Context, groupRepoID string) ([]*models.Repository, error)
	HostedNamesHeld(ctx context.Context, repoIDs, names []string) ([]models.HeldName, error)
	HostedVersionsStored(ctx context.Context, repoIDs []string, versions []models.NameVersion) ([]models.StoredVersion, error)
}

// ExplainAvailabilityBatch answers, for each package version, whether a client
// of repo can install it and, when it cannot, why: the answer of
// POST /api/v1/repositories/{name}/availability and of the MCP check_dependencies
// tool. The caller has already checked read access to repo and the bounds of
// queries; canRead says whether the caller may read a group member.
//
// One repository is judged like the GET judges it, and also says whether the
// version exists: a hosted repository that stores no such version answers
// not_found, a proxy whose cached metadata does not list it not_found, and so
// is a proxy whose upstream answered 404 or 410 for the package (the answer sits
// in the negative cache, proxy.Service.PackageMissing). A proxy whose metadata is
// not cached and holds no such answer, or whose format cannot list versions, is
// unknown: nothing has asked the upstream, and this check never does.
//
// A group follows the serving path (internal/group): a blocked group refuses
// everything; nested groups, members of another format, blocked members and
// members the caller cannot read are skipped; unless merge_proxy_versions is
// set, a name a hosted member holds is decided by the hosted members only
// (hosted wins); otherwise the first member in order that has the version
// decides it, held or not, because the member's 403 goes to the client. A proxy
// member whose format refuses a curated version from the request path
// (proxy.CuratesFromPath) decides a version its rules hide whether or not it has
// it: that 403 does not depend on the metadata. A proxy member
// whose upstream is known to lack the package has none of its versions and is
// passed over. Otherwise a proxy member whose cache cannot say makes the answer
// unknown: it might have the version.
//
// A go proxy lists versions from "@v/list", which a build never requests and
// which names no pseudo-version; a build caches the ".info" of each version it
// uses. So a version the cached list does not name (or with no list cached) is
// looked up by that document (proxy.ProvesVersionsAlone): cached, the member
// has the version; not cached, a pseudo-version is unknown and a release the
// cached list lacks is not there. A maven proxy is looked up the same way by the
// version's POM, also when the upstream has no maven-metadata.xml of the package.
//
// The cost does not grow with the queries by more than one cached-metadata read
// per proxy member and distinct package (and, for go and maven, one per version
// the list does not name), run at most proxyReadConcurrency at a time and only for
// queries no earlier member decided: the members, the curation rules of each
// proxy member and the hosted data (two queries) are loaded once.
func ExplainAvailabilityBatch(
	ctx context.Context, db BatchAvailabilityStore, published PublishTimeSource, repo *models.Repository,
	queries []responses.AvailabilityQuery, canRead func(*models.Repository) bool,
) (responses.AvailabilityBatchResponse, error) {
	if repotype.MountOf(repo.Format) == repotype.MountOCI {
		return responses.AvailabilityBatchResponse{}, ErrBatchFormat
	}

	unique, slot := dedupeQueries(queries)

	b := &availabilityBatch{
		db: db, published: published, repo: repo, queries: unique, now: time.Now(),
		results: make([]batchResult, len(unique)),
		cached:  map[cacheKey]cachedVersions{},
		dated:   map[versionKey]datedVersion{},
	}

	if err := b.run(ctx, canRead); err != nil {
		return responses.AvailabilityBatchResponse{}, err
	}

	out := responses.AvailabilityBatchResponse{Repository: repo.Name, Results: make([]responses.AvailabilityBatchResult, len(queries))}
	for i, q := range queries {
		res := b.results[slot[i]].out
		res.Package, res.Version = q.Package, q.Version
		out.Results[i] = res
	}

	return out, nil
}

// dedupeQueries returns the distinct package versions of queries and, for each
// query, the index of its distinct version.
func dedupeQueries(queries []responses.AvailabilityQuery) ([]models.NameVersion, []int) {
	index := make(map[models.NameVersion]int, len(queries))
	unique := make([]models.NameVersion, 0, len(queries))
	slot := make([]int, len(queries))

	for i, q := range queries {
		nv := models.NameVersion{Name: q.Package, Version: q.Version}

		j, seen := index[nv]
		if !seen {
			j = len(unique)
			index[nv] = j
			unique = append(unique, nv)
		}

		slot[i] = j
	}

	return unique, slot
}

// cacheKey names one cached-metadata read: a proxy member and a package.
type cacheKey struct {
	repoID, pkg string
}

// versionKey names the read of the cached document of one version of a
// package in a proxy member, for the formats that date a version from a
// document of its own (proxy.ProvesVersionsAlone).
type versionKey struct {
	repoID, pkg, version string
}

// cacheNeed is the cached metadata a round of decideAll still has to read.
type cacheNeed struct {
	lists    map[cacheKey]*models.Repository
	versions map[versionKey]*models.Repository
}

// datedVersion is what the cached document of one version says: ok is false
// when it is not cached (or states no time).
type datedVersion struct {
	published time.Time
	ok        bool
	// failed is true when the cache could not be read: ok says nothing then.
	failed bool
}

// cachedVersions is what the cached metadata of a proxy says about a package:
// the versions it lists by proxy.VersionKey, each in the spelling the metadata
// uses; ok is false when it cannot say (not cached, or the format lists no
// versions). missing is true when ok is false because the upstream answered
// 404 or 410 for the package and the negative cache still holds that answer:
// the proxy has no version of it.
type cachedVersions struct {
	versions map[string]listedVersion
	ok       bool
	missing  bool
}

// listedVersion is a version the cached metadata lists, as it spells it.
type listedVersion struct {
	spelled   string
	published time.Time
}

// storedKey names a stored version of a hosted member.
type storedKey struct {
	index  int
	repoID string
}

// batchResult is the answer for one distinct package version while the batch
// runs: cursor is the next member to consult.
type batchResult struct {
	decided bool
	cursor  int
	out     responses.AvailabilityBatchResult
}

// availabilityBatch is one run of ExplainAvailabilityBatch.
type availabilityBatch struct {
	db        BatchAvailabilityStore
	published PublishTimeSource
	repo      *models.Repository
	queries   []models.NameVersion
	now       time.Time

	// members are the repositories consulted in order: repo itself, or the
	// group members serving consults. hosted are the hosted ones among them.
	members []*models.Repository
	hosted  []*models.Repository
	gates   map[string]curation.Gate // by proxy member id
	// owned marks the queries whose name a hosted member holds (hosted wins).
	owned   map[int]bool
	stored  map[storedKey]models.VersionHolds
	cached  map[cacheKey]cachedVersions
	dated   map[versionKey]datedVersion
	results []batchResult
}

func (b *availabilityBatch) isGroup() bool { return b.repo.RepoType == repotype.Group }

// run loads what the batch needs once and decides every query.
func (b *availabilityBatch) run(ctx context.Context, canRead func(*models.Repository) bool) error {
	if b.repo.Blocked {
		for i := range b.results {
			b.decide(i, b.repo.Name, StatusHeld, blockedResponse())
		}

		return nil
	}

	if err := b.loadMembers(ctx, canRead); err != nil {
		return err
	}

	if err := b.loadGates(ctx); err != nil {
		return err
	}

	if err := b.loadHosted(ctx); err != nil {
		return err
	}

	return b.decideAll(ctx)
}

// loadMembers sets the members consulted: the repository itself, or the members
// of a group the way group.Handler.members and the dispatcher's read check
// select them.
func (b *availabilityBatch) loadMembers(ctx context.Context, canRead func(*models.Repository) bool) error {
	if !b.isGroup() {
		b.members = []*models.Repository{b.repo}
	} else {
		repos, err := b.db.ListGroupMemberRepositories(ctx, b.repo.ID)
		if err != nil {
			return fmt.Errorf("list group members: %w", err)
		}

		for _, m := range repos {
			if m.RepoType == repotype.Group || m.Format != b.repo.Format || m.Blocked || !canRead(m) {
				continue
			}

			b.members = append(b.members, m)
		}
	}

	for _, m := range b.members {
		if m.RepoType == repotype.Hosted {
			b.hosted = append(b.hosted, m)
		}
	}

	return nil
}

// loadGates builds the gate of every proxy member, loading its curation rules once.
func (b *availabilityBatch) loadGates(ctx context.Context) error {
	b.gates = map[string]curation.Gate{}

	for _, m := range b.members {
		if m.RepoType != repotype.Proxy {
			continue
		}

		var rules []curation.Rule

		if m.CurationMode != "" && m.CurationMode != curation.ModeOff {
			var err error

			if rules, err = b.db.ListCurationRulesUncached(ctx, m.ID); err != nil {
				return fmt.Errorf("list curation rules: %w", err)
			}
		}

		b.gates[m.ID] = curation.NewGate(m.Format, m.CurationMode, rules, m.MinAgeHours, b.now)
	}

	return nil
}

// loadHosted reads, in one query each, which names the hosted members hold (only
// a group that does not merge proxy versions needs it) and which of the queried
// versions they store, with their holds. Both ask for the name as a hosted
// repository stores it (HostedNameKey), which is the same for every member.
func (b *availabilityBatch) loadHosted(ctx context.Context) error {
	b.owned, b.stored = map[int]bool{}, map[storedKey]models.VersionHolds{}

	if len(b.hosted) == 0 {
		return nil
	}

	ids := make([]string, len(b.hosted))
	for i, m := range b.hosted {
		ids[i] = m.ID
	}

	names := make([]string, len(b.queries))
	versions := make([]models.NameVersion, len(b.queries))

	for i, q := range b.queries {
		names[i] = HostedNameKey(b.repo.Format, q.Name)
		versions[i] = models.NameVersion{Name: names[i], Version: q.Version}
	}

	if b.isGroup() && !b.repo.MergeProxyVersions {
		held, err := b.db.HostedNamesHeld(ctx, ids, names)
		if err != nil {
			return fmt.Errorf("hosted names held: %w", err)
		}

		for _, h := range held {
			b.owned[h.Index] = true
		}
	}

	stored, err := b.db.HostedVersionsStored(ctx, ids, versions)
	if err != nil {
		return fmt.Errorf("hosted versions stored: %w", err)
	}

	for _, s := range stored {
		b.stored[storedKey{s.Index, s.RepoID}] = s.VersionHolds
	}

	return nil
}

// decideAll walks every query through its members, reading the cached metadata
// of the proxy members a query reaches in rounds, until every query is decided.
func (b *availabilityBatch) decideAll(ctx context.Context) error {
	for {
		need := cacheNeed{lists: map[cacheKey]*models.Repository{}, versions: map[versionKey]*models.Repository{}}

		for i := range b.results {
			if !b.results[i].decided {
				b.advance(i, need)
			}
		}

		if len(need.lists)+len(need.versions) == 0 {
			return nil
		}

		if err := b.readCached(ctx, need); err != nil {
			return err
		}
	}
}

// candidates are the members that may decide query i: the hosted members alone
// when one of them holds the name (hosted wins), otherwise every member.
func (b *availabilityBatch) candidates(i int) []*models.Repository {
	if b.owned[i] {
		return b.hosted
	}

	return b.members
}

// advance consults the members of query i from its cursor on until one decides
// it, or until a proxy member whose cached metadata has not been read yet; that
// read is added to need.
func (b *availabilityBatch) advance(i int, need cacheNeed) {
	q := b.queries[i]
	members := b.candidates(i)

	for ; b.results[i].cursor < len(members); b.results[i].cursor++ {
		m := members[b.results[i].cursor]

		if m.RepoType == repotype.Hosted {
			if holds, ok := b.stored[storedKey{i, m.ID}]; ok {
				b.decideHosted(i, m, holds)
				return
			}

			continue
		}

		// A format that refuses a curated version from the request path answers
		// 403 whether or not it has the version. A block rule holds every
		// spelling of the version, so it decides here without the cached
		// metadata; an allowlist that does not list this spelling may still list
		// the one the metadata uses, so that hold waits for the lookup below.
		hold, pathHeld := b.pathCurationHold(m, q)
		if pathHeld && hold.Rule != nil {
			b.decideCurated(i, m, hold)
			return
		}

		key := cacheKey{m.ID, q.Name}

		cv, read := b.cached[key]
		if !read {
			need.lists[key] = m
			return
		}

		// A version the cached metadata lists is judged as it spells it, as the
		// proxy does when it serves the files and as the single check does.
		if listed, has := cv.versions[proxy.VersionKey(m.Format, q.Version)]; has {
			b.decideProxy(i, m, listed)
			return
		}

		if pathHeld {
			b.decideCurated(i, m, hold)
			return
		}

		// The upstream has no such package (its 404 is in the negative cache): the
		// member has no version of it, whatever else a document of a version says,
		// unless the format's cached version outlives the list (maven's POM).
		if cv.missing && !proxy.OutlivesPackage(m.Format) {
			continue
		}

		// The list does not name the version, or is not cached. A format with a
		// document per version (go's ".info", which a build fetches without the
		// list; maven's POM) has the version when that document is cached; when
		// it is not, a version the list never names (a go
		// pseudo-version) is unknown, not missing.
		if proxy.ProvesVersionsAlone(m.Format) {
			vkey := versionKey{m.ID, q.Name, q.Version}

			dv, read := b.dated[vkey]
			if !read {
				need.versions[vkey] = m
				return
			}

			if dv.ok {
				b.decideProxy(i, m, listedVersion{spelled: q.Version, published: dv.published})
				return
			}

			if dv.failed || proxy.Unlisted(m.Format, q.Version) {
				b.decide(i, m.Name, StatusUnknown, unknownResponse())
				return
			}
		}

		if !cv.ok && !cv.missing {
			b.decide(i, m.Name, StatusUnknown, unknownResponse())
			return
		}
	}

	b.decide(i, b.repo.Name, StatusNotFound, b.notFoundResponse(i))
}

// readCached reads the cached metadata of the (proxy member, package) pairs in
// need, and the cached documents of its single versions, at most
// proxyReadConcurrency at a time. A read that cannot say (CachedVersions answers
// ok=false, CachedVersion an error) is the "unknown" state, not a failure, so the reads run under a plain WaitGroup and semaphore.
func (b *availabilityBatch) readCached(ctx context.Context, need cacheNeed) error {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, proxyReadConcurrency)
	)

	for key, m := range need.versions {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			dv := datedVersion{}

			if b.published != nil {
				var err error

				dv.published, dv.ok, err = b.published.CachedVersion(ctx, m, key.pkg, key.version)
				dv.failed = err != nil
			}

			mu.Lock()
			b.dated[key] = dv
			mu.Unlock()
		})
	}

	for key, m := range need.lists {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			cv := cachedVersions{}

			if b.published != nil {
				if list, ok := b.published.CachedVersions(ctx, m, key.pkg); ok {
					cv = cachedVersions{versions: listedVersions(m.Format, list), ok: true}
				} else {
					cv.missing = b.published.PackageMissing(ctx, m, key.pkg)
				}
			}

			mu.Lock()
			b.cached[key] = cv
			mu.Unlock()
		})
	}

	wg.Wait()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("read cached metadata: %w", err)
	}

	return nil
}

// listedVersions indexes list by proxy.VersionKey; when two spellings share a
// key, the first listed is kept.
func listedVersions(format string, list []proxy.DatedVersion) map[string]listedVersion {
	out := make(map[string]listedVersion, len(list))
	for _, v := range list {
		if _, dup := out[proxy.VersionKey(format, v.Version)]; !dup {
			out[proxy.VersionKey(format, v.Version)] = listedVersion{spelled: v.Version, published: v.Published}
		}
	}

	return out
}

func (b *availabilityBatch) decide(i int, repository, status string, resp responses.AvailabilityResponse) {
	resp.Available = status == StatusAvailable
	b.results[i] = batchResult{decided: true, out: responses.AvailabilityBatchResult{
		Status: status, Repository: repository, AvailabilityResponse: resp,
	}}
}

// decideHosted decides query i on the stored version of hosted member m.
func (b *availabilityBatch) decideHosted(i int, m *models.Repository, holds models.VersionHolds) {
	resp := responses.AvailabilityResponse{Reasons: holdsReasons(holds), MinAge: minAgeOff}

	status := StatusAvailable
	if len(resp.Reasons) > 0 {
		status = StatusHeld
	}

	b.decide(i, m.Name, status, resp)
}

// decideProxy decides query i on proxy member m, whose cached metadata lists the
// version, with the gate of m (listed.published is zero when the metadata dates
// none).
//
// The gate judges the version as the metadata spells it, as the proxy does when
// it serves the file (a lockfile may spell it another way).
func (b *availabilityBatch) decideProxy(i int, m *models.Repository, listed listedVersion) {
	q, published := b.queries[i], listed.published
	gate := b.gates[m.ID]
	resp := responses.AvailabilityResponse{Reasons: []responses.AvailabilityReason{}, MinAge: minAgeOff}

	if !published.IsZero() {
		resp.PublishedAt = published.UTC().Format(time.RFC3339)
	}

	switch {
	case !gate.AgeActive():
	case published.IsZero():
		resp.MinAge = minAgeUnknown
	default:
		resp.MinAge = minAgeChecked
	}

	status := StatusAvailable
	if hidden, hold := gate.Hidden(q.Name, listed.spelled, published); hidden {
		resp.Reasons = append(resp.Reasons, holdReason(hold))
		status = StatusHeld
	}

	b.decide(i, m.Name, status, resp)
}

// pathCurationHold is the curation hold of proxy member m on q when the format
// of m refuses such a download from the request path alone
// (proxy.CuratesFromPath). The publish time is not passed, so only the rules
// decide, as they do in the proxy's own check.
func (b *availabilityBatch) pathCurationHold(m *models.Repository, q models.NameVersion) (curation.Hold, bool) {
	if !proxy.CuratesFromPath(m.Format) {
		return curation.Hold{}, false
	}

	hidden, hold := b.gates[m.ID].Hidden(q.Name, q.Version, time.Time{})

	return hold, hidden && hold.Source == curation.SourceCuration
}

// decideCurated decides query i as held by a curation rule of proxy member m,
// without knowing whether the upstream has the version.
func (b *availabilityBatch) decideCurated(i int, m *models.Repository, hold curation.Hold) {
	resp := responses.AvailabilityResponse{Reasons: []responses.AvailabilityReason{holdReason(hold)}, MinAge: minAgeOff}
	if b.gates[m.ID].AgeActive() {
		resp.MinAge = minAgeUnknown
	}

	b.decide(i, m.Name, StatusHeld, resp)
}

// notFoundResponse says why no member has query i.
func (b *availabilityBatch) notFoundResponse(i int) responses.AvailabilityResponse {
	detail := "no member of the group has this version"

	gone := b.missingUpstream(i)

	switch {
	case b.isGroup() && b.owned[i]:
		detail = "a hosted member holds this package but not this version; with merge_proxy_versions off, proxies are not consulted"
	case b.isGroup() && len(gone) > 0:
		detail += "; the upstream of " + strings.Join(gone, ", ") + " answered that it has no such package"
	case b.isGroup():
	case b.repo.RepoType == repotype.Hosted:
		detail = "the repository stores no such version"
	case len(gone) > 0:
		detail = "the upstream answered 404 or 410: it has no such package (the proxy remembers the answer for its negative cache TTL)"
	default:
		detail = "the cached upstream metadata does not list this version"
	}

	return responses.AvailabilityResponse{
		Reasons: []responses.AvailabilityReason{{Source: sourceNotFound, Detail: detail}}, MinAge: minAgeOff,
	}
}

// missingUpstream names the proxy members among those consulted for query i
// whose upstream is known to have no such package.
func (b *availabilityBatch) missingUpstream(i int) []string {
	var names []string

	for _, m := range b.candidates(i) {
		if m.RepoType == repotype.Proxy && b.cached[cacheKey{m.ID, b.queries[i].Name}].missing {
			names = append(names, m.Name)
		}
	}

	return names
}

func blockedResponse() responses.AvailabilityResponse {
	return responses.AvailabilityResponse{
		Reasons: []responses.AvailabilityReason{{Source: sourceRepositoryBlocked, Detail: "the repository is blocked"}}, MinAge: minAgeOff,
	}
}

func unknownResponse() responses.AvailabilityResponse {
	return responses.AvailabilityResponse{
		Reasons: []responses.AvailabilityReason{{
			Source: sourceUnknown,
			Detail: "the proxy has not cached the upstream metadata of this package (or its format lists no versions), " +
				"so whether the version exists is unknown",
		}},
		MinAge: minAgeOff,
	}
}

// holdsReasons states the quarantine and license-policy holds of a stored version.
func holdsReasons(holds models.VersionHolds) []responses.AvailabilityReason {
	reasons := []responses.AvailabilityReason{}

	if holds.Quarantined {
		reasons = append(reasons, responses.AvailabilityReason{
			Source: sourceQuarantine, Detail: "a file of the version is quarantined by a vulnerability or secret scan",
		})
	}

	if holds.LicenseBlocked {
		reasons = append(reasons, responses.AvailabilityReason{
			Source: sourceLicensePolicy, Detail: "a file of the version is held by the repository's license policy",
		})
	}

	return reasons
}
