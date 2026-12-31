// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/gpgresolver"

	pkgapk "github.com/M0Rf30/pkgformat/apk"
	"github.com/M0Rf30/pkgformat/gpg"
	"github.com/M0Rf30/pkgformat/pacman"
	pkgrpm "github.com/M0Rf30/pkgformat/rpm"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	formatapk "github.com/openartifact/openartifact/internal/format/apk"
	"github.com/openartifact/openartifact/internal/group"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/workq"
	"github.com/openartifact/openartifact/pkg/logger"
	"golang.org/x/sync/singleflight"
)

const (
	// groupPartialRetry is how soon a generation that could not read every
	// proxy member (an upstream failure, not a missing file) is redone.
	groupPartialRetry = time.Minute
	// groupMinRefresh bounds how often proxy members' upstream metadata is
	// re-read, whatever their cache TTL is configured to.
	groupMinRefresh = time.Minute
	// groupLockPoll is how often an on-demand generation retries a lock another
	// generation holds.
	groupLockPoll = 250 * time.Millisecond
	// groupOwnerChunk is the number of owner rows inserted per statement.
	groupOwnerChunk = 5000
	// defaultGroupGenerationTimeout is the longest one generation may run until
	// WithGenerationTimeout says otherwise.
	defaultGroupGenerationTimeout = 15 * time.Minute
)

var errGroupWorkerStopped = errors.New("group metadata worker is stopped")

// MemberOpener reads files of a proxy member as the proxy serves them
// (proxy.Service).
type MemberOpener interface {
	Open(ctx context.Context, repo *models.Repository, relPath string) (io.ReadCloser, error)
}

// RPMPackageLoader returns every package of a hosted rpm repository with the
// data its metadata needs (RPMetadataWorker.PackagesForMetadata).
type RPMPackageLoader interface {
	PackagesForMetadata(ctx context.Context, repoID string) ([]pkgrpm.Package, error)
}

// GroupMetadataStore is the part of the database GroupMetadataWorker needs.
type GroupMetadataStore interface {
	metadataBlobsStore
	BeginTx(ctx context.Context) (database.Transaction, error)
	GetDebianArchitecturesByDist(ctx context.Context, distID string) ([]models.DebianArchitecture, error)
	GetDebianComponentsByDist(ctx context.Context, distID string) ([]models.DebianComponent, error)
	GetDebianDistributionsByRepo(ctx context.Context, repoID string) ([]models.DebianDistribution, error)
	GetGroupMetadataState(ctx context.Context, groupID string) (*models.GroupMetadataState, error)
	GetRepoMetadataByPath(ctx context.Context, repositoryID string, path string) (*models.RepoMetadata, error)
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	ListApkPackages(ctx context.Context, repoID string) ([]*models.ApkPackage, error)
	debStanzaStore
	ListGroupMemberRepositories(ctx context.Context, groupRepoID string) ([]*models.Repository, error)
	ListMetadataGroupsOfMember(ctx context.Context, memberRepoID string) ([]string, error)
	ListPacmanFileLists(ctx context.Context, repoID string) (map[string]string, error)
	ListPacmanPackages(ctx context.Context, repoID string) ([]*models.PacmanPackage, error)
	ListStaleMetadataGroups(ctx context.Context) ([]string, error)
	MarkGroupMetadataStale(ctx context.Context, groupID string) error
}

// GroupMetadataWorker generates the metadata of apk, deb, pacman and rpm group
// repositories: the Release/Packages indexes, repodata, APKINDEX or databases a client needs, merged
// across the group's hosted and proxy members in member order, plus the table
// of which member owns which file so downloads are served from the member
// whose checksum the index lists.
//
// The result is stored in the group's own repository_metadata rows. It is
// regenerated, through a coalescing queue, whenever a member (or the group)
// changes (NotifyStale, NotifyMemberChanged), and refreshed in the background
// once a proxy member's cached upstream metadata may have changed.
type GroupMetadataWorker struct {
	db        GroupMetadataStore
	blobStore storage.BlobStore
	opener    MemberOpener
	rpm       RPMPackageLoader
	signers   gpgresolver.Resolver
	// apkSigners resolves the key that signs apk groups' indexes (nil: unsigned).
	apkSigners ApkSignerResolver
	// stanzas keeps the rendered Packages stanzas of hosted deb members.
	stanzas *debStanzaCache
	log     *logger.Logger
	q       *regenQueue[string]
	// genTimeout bounds one generation, whoever asked for it.
	genTimeout time.Duration
	// inflight coalesces on-demand generations of the same request.
	inflight singleflight.Group
	// detached tracks the on-demand generations running outside the queue so
	// Stop waits for them; stopping refuses new ones.
	detachedMu sync.Mutex
	detached   sync.WaitGroup
	stopping   bool
}

// NewGroupMetadataWorker creates the worker. signers resolves the key that signs
// each group's metadata (nil, or a nil result, for an unsigned group); it is
// asked per generation so a key change takes effect.
func NewGroupMetadataWorker(
	db GroupMetadataStore,
	blobStore storage.BlobStore,
	opener MemberOpener,
	rpm RPMPackageLoader,
	signers gpgresolver.Resolver,
	log *logger.Logger,
) *GroupMetadataWorker {
	w := &GroupMetadataWorker{db: db, blobStore: blobStore, opener: opener, rpm: rpm, signers: signers, log: log,
		stanzas: newDebStanzaCache(debStanzaCacheBytes), genTimeout: defaultGroupGenerationTimeout}
	w.q = newRegenQueue("group", log, func(ctx context.Context, groupID string) error {
		ctx, cancel := context.WithTimeout(ctx, w.genTimeout)
		defer cancel()

		err := w.generate(ctx, groupID, "", false, nil)
		if errors.Is(err, group.ErrNoRepodata) {
			// Nothing to merge is a property of the members, not a failure;
			// requests for the index explain it.
			w.log.Infow("group metadata not generated", "group_id", groupID, "reason", err.Error())
			return nil
		}

		return err
	})
	w.q.setCodec(stringRegenCodec())
	w.q.maxRetries = w.groupLockRetries(w.genTimeout)

	return w
}

// ForwardTo makes NotifyStale and Refresh write a worker request to s instead of
// scheduling the regeneration here (server.role=web); see RegenRemote.
func (w *GroupMetadataWorker) ForwardTo(s *workq.Store) { w.q.forwardTo(s) }

// ServeFrom makes the worker regenerate what the requests claimed by c ask for.
func (w *GroupMetadataWorker) ServeFrom(c *workq.Consumer) { w.q.serveFrom(c, nil) }

// WithApkSigners enables apk groups' signed indexes: signers resolves the key of
// each group (an apk key, not a GPG one).
func (w *GroupMetadataWorker) WithApkSigners(signers ApkSignerResolver) *GroupMetadataWorker {
	w.apkSigners = signers
	return w
}

// WithDebounce sets the coalescing delay of NotifyStale.
func (w *GroupMetadataWorker) WithDebounce(d time.Duration) *GroupMetadataWorker {
	w.q.setDebounce(d)
	return w
}

// WithGenerationTimeout bounds how long one generation may run (d > 0): the
// queued regenerations and the on-demand ones alike.
func (w *GroupMetadataWorker) WithGenerationTimeout(d time.Duration) *GroupMetadataWorker {
	if d > 0 {
		w.genTimeout = d
		w.q.maxRetries = w.groupLockRetries(d)
	}

	return w
}

// groupLockRetries is how many times a queued regeneration retries a busy group
// lock: enough for the backoff to outlast a generation of at most d, the time
// the holder may keep the lock. A retry is one lock attempt and holds no
// regeneration slot while it waits, and a retry that finds the index up to date
// does nothing (upToDate), so outlasting a long generation costs little; giving
// up would leave a change unpublished until the next request or change.
func (w *GroupMetadataWorker) groupLockRetries(d time.Duration) int {
	n, wait := 0, time.Duration(0)

	for wait < d {
		n++

		step := w.q.retryDelay(n)
		if step <= 0 {
			break
		}

		wait += step
	}

	return max(n, defaultRegenMaxRetries)
}

// WithMetrics records regeneration counts and durations in reg.
func (w *GroupMetadataWorker) WithMetrics(reg *metrics.Registry) *GroupMetadataWorker {
	w.q.setMetrics(reg)
	return w
}

// WithRegenLimiter shares a concurrency limiter with the other metadata workers.
func (w *GroupMetadataWorker) WithRegenLimiter(l *RegenLimiter) *GroupMetadataWorker {
	w.q.setLimiter(l)
	return w
}

// Stop drains pending regenerations and waits for running ones (bounded).
func (w *GroupMetadataWorker) Stop() {
	w.detachedMu.Lock()
	w.stopping = true
	w.detachedMu.Unlock()

	// Let on-demand generations finish within the drain window, then cancel
	// what is left (the queue cancels its base context) and wait for it to
	// release its slot and its advisory lock connection.
	w.waitDetached()
	w.q.Stop()
	w.waitDetached()
}

// waitDetached waits, bounded by the drain timeout, for the detached
// generations.
func (w *GroupMetadataWorker) waitDetached() {
	done := make(chan struct{})

	go func() {
		w.detached.Wait()
		close(done)
	}()

	timer := time.NewTimer(w.q.drainTimeout)
	defer timer.Stop()

	select {
	case <-done:
	case <-timer.C:
		w.log.Warnw("group metadata generations did not finish at shutdown")
	}
}

// beginDetached registers a detached generation; false once Stop was called.
func (w *GroupMetadataWorker) beginDetached() bool {
	w.detachedMu.Lock()
	defer w.detachedMu.Unlock()

	if w.stopping {
		return false
	}

	w.detached.Add(1)

	return true
}

// NotifyStale records that the group's metadata is out of date and schedules a
// coalesced regeneration.
func (w *GroupMetadataWorker) NotifyStale(groupID string) {
	if err := w.db.MarkGroupMetadataStale(context.Background(), groupID); err != nil {
		w.log.Errorw("group worker: failed to mark metadata stale", "group_id", groupID, "error", err)
	}

	w.q.Notify(groupID)
}

// NotifyMemberChanged marks every deb, pacman or rpm group that lists repoID as a member
// stale. It is the hook of the hosted workers' NotifyStale: uploads, deletes,
// trash and restores of a member all end up there.
func (w *GroupMetadataWorker) NotifyMemberChanged(repoID string) {
	ids, err := w.db.ListMetadataGroupsOfMember(context.Background(), repoID)
	if err != nil {
		w.log.Errorw("group worker: failed to list groups of member", "repo_id", repoID, "error", err)
		return
	}

	for _, id := range ids {
		w.NotifyStale(id)
	}
}

// Refresh schedules a regeneration unless one is already waiting or running.
func (w *GroupMetadataWorker) Refresh(groupID string) { w.q.notifyIfIdle(groupID) }

// RegenerateStale schedules every group whose metadata is stale or was never
// generated; it runs once at startup (a restored backup has no generated group
// metadata, a migration may invalidate it).
func (w *GroupMetadataWorker) RegenerateStale(ctx context.Context) {
	ids, err := w.db.ListStaleMetadataGroups(ctx)
	if err != nil {
		w.log.Warnw("group worker: listing stale groups failed", "error", err)
		return
	}

	for _, id := range ids {
		w.q.Notify(id)
	}
}

// Generate synchronously generates the metadata of the group, waiting for a
// generation another process runs. hint is what a client asked for that the
// group may not serve yet: a Debian distribution, or a pacman architecture.
// group.ErrDistNotFound is returned when no member has it.
//
// readable are the IDs of the members the caller may read. The metadata a caller
// is served lists only those members' packages: when they are not all of the
// group's members, it is generated (and signed) as a variant of its own, stored
// under Scope(readable), and dropped whenever the group is regenerated.
//
// The generation does not belong to ctx: when ctx ends first (the caller's wait
// expired or it disconnected) Generate returns ctx's error and the generation
// carries on, bounded by the generation timeout and by the shared regeneration
// limiter, so a retry finds its result. Concurrent calls for the same group,
// hint and readable set share one generation.
func (w *GroupMetadataWorker) Generate(ctx context.Context, groupID, hint string, readable []string) error {
	ids := slices.Sorted(slices.Values(readable))
	key := groupID + "\x00" + hint + "\x00" + strings.Join(ids, ",")

	if readable == nil {
		key += "\x00all"
	}

	ch := w.inflight.DoChan(key, func() (any, error) {
		return nil, w.generateDetached(groupID, hint, readable)
	})

	select {
	case res := <-ch:
		return res.Err
	case <-ctx.Done():
		return fmt.Errorf("group worker: group %s: %w", groupID, ctx.Err())
	}
}

// generateDetached runs an on-demand generation under the worker's lifetime,
// within one of the shared regeneration slots and the generation timeout.
func (w *GroupMetadataWorker) generateDetached(groupID, hint string, readable []string) error {
	if !w.beginDetached() {
		return fmt.Errorf("group worker: group %s: %w", groupID, errGroupWorkerStopped)
	}

	defer w.detached.Done()

	// The deadline starts before admission, so a backlog behind the limiter
	// cannot outlive it.
	ctx, cancel := context.WithTimeout(w.q.baseCtx, w.genTimeout)
	defer cancel()

	if !w.q.limiter.acquire(ctx) {
		return fmt.Errorf("group worker: group %s: waiting for a generation slot: %w", groupID, ctx.Err())
	}

	defer w.q.limiter.release()

	return w.generate(ctx, groupID, hint, true, readable)
}

// variantPrefix prefixes the paths of the metadata variants of a group; no path
// of a deb, pacman or rpm repository starts with it.
const variantPrefix = ".oa-variant/"

// Scope returns the path prefix under which the metadata for a caller who can
// read the members with the given IDs is stored: empty when that is every
// member the group lists (the common case, one shared index), a per-subset
// prefix otherwise. ok is false when the caller can read none of them.
func (w *GroupMetadataWorker) Scope(ctx context.Context, groupID string, readable []string) (string, bool, error) {
	grp, err := w.db.GetRepositoryByID(ctx, groupID)
	if err != nil || grp == nil {
		return "", false, fmt.Errorf("group worker: loading group %s: %w", groupID, err)
	}

	members, err := w.liveMembers(ctx, grp)
	if err != nil {
		return "", false, err
	}

	subset, scope := scopeMembers(members, readable)
	serving, _ := splitBlocked(subset)

	return scope, len(serving) > 0, nil
}

// scopeMembers narrows members (in priority order) to the readable IDs and
// names the variant of that subset: "" for all of them, else a prefix keyed by
// the sorted member IDs. A nil readable means every member.
func scopeMembers(members []*models.Repository, readable []string) ([]*models.Repository, string) {
	if readable == nil {
		return members, ""
	}

	subset := make([]*models.Repository, 0, len(members))
	ids := make([]string, 0, len(members))

	for _, m := range members {
		if slices.Contains(readable, m.ID) {
			subset = append(subset, m)
			ids = append(ids, m.ID)
		}
	}

	if len(subset) == len(members) {
		return members, ""
	}

	sort.Strings(ids)

	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))

	return subset, variantPrefix + hex.EncodeToString(sum[:16]) + "/"
}

// splitBlocked separates the blocked members from the ones that serve.
func splitBlocked(members []*models.Repository) ([]*models.Repository, []*models.Repository) {
	var serving, blocked []*models.Repository

	for _, m := range members {
		if m.Blocked {
			blocked = append(blocked, m)
		} else {
			serving = append(serving, m)
		}
	}

	return serving, blocked
}

// groupJob is one generation of a group.
type groupJob struct {
	w       *GroupMetadataWorker
	group   *models.Repository
	members []*models.Repository
	// blocked are the blocked hosted members: nothing of theirs is listed, but
	// their package names stay hidden from the proxy members.
	blocked []*models.Repository
	// scope is the variant prefix the files are stored under, "" for the
	// group's shared index.
	scope  string
	signer gpg.Signer
	// apkSigner signs an apk group's indexes (nil: unsigned).
	apkSigner *pkgapk.Signer
	// keep are the generated paths of an apk group that this generation could
	// not produce and leaves as they are.
	keep map[string]struct{}
	// keepDirs are the group-relative directory prefixes (with a trailing
	// slash) whose generated files and owners this generation could not
	// produce and leaves as they are.
	keepDirs []string
	// blobs are the generated files keyed by group-relative path.
	blobs map[string][]byte
	// unchanged are the files of the previous generation this one keeps as
	// they are (group-relative path -> blob checksum): their content did not
	// change, so it was not produced again.
	unchanged map[string]string
	// stored caches the checksums of the group's stored dists/ files
	// (storedDebMetadata).
	stored map[string]string
	// owners maps each file the index lists to the member serving it.
	owners map[string]groupOwner
	// partial is set when a proxy member could not be read (as opposed to
	// not having a file): the result is published but refreshed soon.
	partial bool
	// hostedNames are the package names of the hosted members, hidden from
	// proxy members unless the group merges proxy versions (deb and rpm; a
	// pacman generation applies the same rule in mergePacman).
	hostedNames map[string]struct{}
	// hostedApkNames are the same for an apk group, per directory (a package
	// hosted for one architecture does not hide the proxy's for another).
	hostedApkNames map[string]map[string]struct{}
	// dists are the Debian distributions, or (for apk: the branch/repo/arch
	// directories) the pacman architectures, the
	// generation produced.
	dists []string
	// added is the Debian distribution a generation that adds one distribution
	// to the published index produces; "" for a generation of the whole group.
	// Such a generation keeps every other file and owner as published.
	added string
}

type groupOwner struct {
	member string
	sha256 string
	// pinned marks an owner a published index already serves the file from
	// (a generation that adds one distribution keeps the others'): it is
	// never moved to another member.
	pinned bool
}

// claim registers member as the owner of path; false means another member
// already owns it for different content, so the entry must be left out.
func (j *groupJob) claim(path, member, sum string) bool {
	if strings.HasPrefix(path, variantPrefix) {
		return false
	}

	if cur, ok := j.owners[path]; ok {
		if cur.pinned {
			// An owner stored without its checksum (before the column existed)
			// can only be matched by member: the same member serves the same
			// pool file.
			if cur.sha256 == "" {
				return cur.member == member
			}

			return cur.sha256 == sum || sum == ""
		}

		if cur.sha256 == "" && sum != "" {
			// The earlier claim had no checksum: the first one with content
			// decides, so later members are compared against it.
			j.owners[path] = groupOwner{member: member, sha256: sum}

			return true
		}

		return cur.sha256 == sum || sum == ""
	}

	j.owners[path] = groupOwner{member: member, sha256: sum}

	return true
}

func (w *GroupMetadataWorker) generate(ctx context.Context, groupID, hint string, wait bool, readable []string) error {
	grp, err := w.db.GetRepositoryByID(ctx, groupID)
	if err != nil {
		return fmt.Errorf("group worker: loading group %s: %w", groupID, err)
	}

	if grp == nil || grp.DeletedAt != nil || grp.RepoType != repotype.Group || !repotype.GeneratedGroupMetadata(grp.Format) {
		return nil
	}

	all, err := w.liveMembers(ctx, grp)
	if err != nil {
		return err
	}

	members, scope := scopeMembers(all, readable)

	serving, _ := splitBlocked(members)
	if len(serving) == 0 {
		return group.ErrDistNotFound
	}

	if hint != "" {
		if err := w.checkHint(ctx, grp, hint, serving); err != nil {
			return err
		}
	}

	before := w.generatedAt(ctx, groupID)

	release, waited, err := w.lock(ctx, groupID, wait)
	if err != nil {
		return err
	}

	defer release()

	// Another generation, which this one waited for, may have produced what
	// the caller needs.
	if waited && w.freshSince(ctx, grp, hint, scope, before) {
		return nil
	}

	// A background regeneration (no caller waiting) that waited for the lock
	// may find that the generation it waited for covered it.
	if !wait && scope == "" && w.upToDate(ctx, groupID) {
		return nil
	}

	return w.run(ctx, grp, hint, members, scope)
}

// upToDate reports whether the group's index needs no regeneration: it was
// generated, no change was recorded since, and no proxy member's cache
// lifetime has run out.
func (w *GroupMetadataWorker) upToDate(ctx context.Context, groupID string) bool {
	st, err := w.db.GetGroupMetadataState(ctx, groupID)
	if err != nil || st == nil || st.GeneratedAt == nil || st.Stale {
		return false
	}

	return st.RefreshAfter == nil || time.Now().Before(*st.RefreshAfter)
}

// lock takes the group's advisory lock; with wait set it retries until ctx
// ends and reports whether it had to wait.
func (w *GroupMetadataWorker) lock(ctx context.Context, groupID string, wait bool) (func(), bool, error) {
	sqlDB := w.db.GetDB()
	if sqlDB == nil {
		return func() {}, false, nil
	}

	waited := false

	for {
		release, err := lockForRegeneration(ctx, sqlDB, "group:"+groupID)
		if err == nil {
			return release, waited, nil
		}

		if !wait || !errors.Is(err, errLockBusy) {
			return nil, waited, fmt.Errorf("group worker: group %s: %w", groupID, err)
		}

		waited = true

		select {
		case <-ctx.Done():
			return nil, waited, fmt.Errorf("group worker: group %s: %w", groupID, ctx.Err())
		case <-time.After(groupLockPoll):
		}
	}
}

// generatedAt is when the group's metadata was last generated, zero if never.
func (w *GroupMetadataWorker) generatedAt(ctx context.Context, groupID string) time.Time {
	st, err := w.db.GetGroupMetadataState(ctx, groupID)
	if err != nil || st == nil || st.GeneratedAt == nil {
		return time.Time{}
	}

	return *st.GeneratedAt
}

// freshSince reports whether the group's metadata (and the hinted distribution,
// if any) was generated after the instant before.
func (w *GroupMetadataWorker) freshSince(ctx context.Context, grp *models.Repository, hint, scope string, before time.Time) bool {
	if scope != "" {
		anchor := groupAnchor(grp.Format, hint)
		if anchor == "" {
			return false
		}

		meta, err := w.db.GetRepoMetadataByPath(ctx, grp.ID, scope+anchor)

		return err == nil && meta != nil
	}

	if !w.generatedAt(ctx, grp.ID).After(before) {
		return false
	}

	// A generation that added one distribution (markDistAdded) advances
	// generated_at but leaves the group stale: it did not refresh the rest.
	if hint == "" {
		st, err := w.db.GetGroupMetadataState(ctx, grp.ID)

		return err == nil && st != nil && !st.Stale
	}

	meta, err := w.db.GetRepoMetadataByPath(ctx, grp.ID, groupAnchor(grp.Format, hint))

	return err == nil && meta != nil
}

// checkHint returns group.ErrDistNotFound unless some member has what the
// client asked for: a Debian distribution, an apk directory, a pacman architecture. Rpm groups
// have no such request.
func (w *GroupMetadataWorker) checkHint(ctx context.Context, grp *models.Repository, hint string, members []*models.Repository) error {
	// The group metadata builders (checkHint, groupAnchor, run) are explicit
	// cases rather than plugin hooks: the closed set of formats whose group
	// serves generated metadata (repotype.Spec.GeneratedGroupMetadata) is
	// implemented by this worker's private job state, and
	// TestGroupMetadataCoversEveryFormat keeps the set and the Spec in step.
	switch grp.Format {
	case "apk", "deb":
		return w.checkDist(ctx, grp, hint, members)
	case "pacman":
		return w.checkArch(ctx, hint, members)
	}

	return nil
}

// groupAnchor is the generated path a request for hint (a Debian distribution,
// an apk directory or pacman arch) waits for; "" when there is none to name.
func groupAnchor(format, hint string) string {
	switch format {
	case "deb":
		return "dists/" + hint + "/Release"
	case "apk":
		if hint == "" {
			return ""
		}

		return hint + "/" + formatapk.IndexName
	case "pacman":
		if hint == "" {
			return ""
		}

		return pacmanArchPath(hint, "db.tar.gz")
	default:
		return "repodata/repomd.xml"
	}
}

// run is one locked generation of grp.
func (w *GroupMetadataWorker) run(
	ctx context.Context,
	grp *models.Repository,
	hint string,
	members []*models.Repository,
	scope string,
) error {
	if err := w.ensureState(ctx, grp.ID); err != nil {
		return err
	}

	st, err := w.db.GetGroupMetadataState(ctx, grp.ID)
	if err != nil {
		return fmt.Errorf("group worker: reading state: %w", err)
	}

	serving, blocked := splitBlocked(members)

	j := &groupJob{
		w: w, group: grp, members: serving, blocked: blocked, scope: scope,
		blobs:     make(map[string][]byte),
		unchanged: make(map[string]string),
		owners:    make(map[string]groupOwner),
		keep:      make(map[string]struct{}),
	}

	if err := j.resolveSigner(ctx); err != nil {
		return err
	}

	known := st.Dists
	if scope != "" {
		stored, err := w.storedVariantDists(ctx, grp, scope)
		if err != nil {
			return err
		}

		for _, d := range stored {
			if !slices.Contains(known, d) {
				known = append(slices.Clone(known), d)
			}
		}
	}

	dists := known
	if hint != "" && !slices.Contains(dists, hint) {
		dists = append(slices.Clone(dists), hint)
	}

	if err := j.build(ctx, st, hint, dists, known); err != nil {
		return err
	}

	refresh := j.refreshAfter(time.Now())

	if err := w.publish(ctx, j, st, refresh); err != nil {
		return err
	}

	w.log.Infow("group metadata regeneration complete", "group_id", grp.ID, "group", grp.Name, "format", grp.Format,
		"members", len(serving), "files", len(j.owners), "partial", j.partial, "added_distribution", j.added)

	return nil
}

// build produces the job's files. A Debian distribution requested for the
// first time is added to the published index on its own: the request waits for
// that distribution only, and the others are refreshed by the background
// regeneration as usual.
func (j *groupJob) build(ctx context.Context, st *models.GroupMetadataState, hint string, dists, known []string) error {
	switch j.group.Format {
	case "deb":
		if j.scope == "" && st.GeneratedAt != nil && hint != "" && !slices.Contains(known, hint) && j.publishedKeyIsCurrent(ctx) {
			if err := j.pinPublishedOwners(ctx); err != nil {
				return err
			}

			j.added = hint

			return j.addDebDist(ctx, hint)
		}

		return j.buildDeb(ctx, dists, known)
	case "rpm":
		return j.buildRPM(ctx)
	case "pacman":
		return j.buildPacman(ctx, known, hint)
	case "apk":
		return j.buildApk(ctx, dists)
	}

	return nil
}

// resolveSigner finds the key that signs the group's metadata: an apk key for an
// apk group, the GPG key otherwise. A resolution failure aborts the generation:
// replacing signed metadata by unsigned metadata because of a transient error
// would make every client reject it.
func (j *groupJob) resolveSigner(ctx context.Context) error {
	w, grp := j.w, j.group

	if grp.Format == "apk" {
		if w.apkSigners == nil {
			return nil
		}

		signer, err := w.apkSigners.SignerForRepo(ctx, grp)
		if err != nil {
			return fmt.Errorf("group worker: resolving signing key of %s: %w", grp.Name, err)
		}

		j.apkSigner = signer

		return nil
	}

	if w.signers == nil {
		return nil
	}

	signer, err := w.signers.SignerForRepo(ctx, grp.ID)
	if err != nil {
		return fmt.Errorf("group worker: resolving signing key of %s: %w", grp.Name, err)
	}

	j.signer = signer

	return nil
}

// liveMembers returns the members a generation reads, in priority order: the
// ones that serve, and the blocked hosted ones for the names they hold.
func (w *GroupMetadataWorker) liveMembers(ctx context.Context, grp *models.Repository) ([]*models.Repository, error) {
	repos, err := w.db.ListGroupMemberRepositories(ctx, grp.ID)
	if err != nil {
		return nil, fmt.Errorf("group worker: listing members of %s: %w", grp.Name, err)
	}

	out := make([]*models.Repository, 0, len(repos))

	for _, m := range repos {
		if m.RepoType == repotype.Group || m.Format != grp.Format || (m.Blocked && m.RepoType == repotype.Proxy) {
			continue
		}

		out = append(out, m)
	}

	return out, nil
}

func (w *GroupMetadataWorker) ensureState(ctx context.Context, groupID string) error {
	if _, err := w.db.GetDB().ExecContext(ctx,
		`INSERT INTO group_metadata_state (repository_id) VALUES ($1) ON CONFLICT DO NOTHING`, groupID); err != nil {
		return fmt.Errorf("group worker: creating state: %w", err)
	}

	return nil
}

// refreshAfter is when the generation should be redone for proxy members:
// soon after a partial one, else when the shortest proxy cache TTL elapses.
// Nil for a group without proxy members, which only changes through
// notifications.
func (j *groupJob) refreshAfter(now time.Time) *time.Time {
	if j.partial {
		t := now.Add(groupPartialRetry)
		return &t
	}

	var shortest time.Duration

	for _, m := range j.members {
		if m.RepoType != repotype.Proxy {
			continue
		}

		ttl := time.Duration(m.CacheTTLSeconds) * time.Second
		if shortest == 0 || ttl < shortest {
			shortest = ttl
		}
	}

	if shortest == 0 {
		for _, m := range j.members {
			if m.RepoType == repotype.Proxy {
				shortest = groupMinRefresh
				break
			}
		}
	}

	if shortest == 0 {
		return nil
	}

	t := now.Add(max(shortest, groupMinRefresh))

	return &t
}

// carryOver adds to newSHA the files this generation keeps from oldSHA: the
// ones it could not produce (keep, keepDirs) and the ones whose content is the
// previous one's (unchanged), which must still hold the checksum they had.
func (j *groupJob) carryOver(oldSHA, newSHA map[string]string) error {
	for rel := range j.keep {
		if sum, ok := oldSHA[j.scope+rel]; ok {
			newSHA[j.scope+rel] = sum
		}
	}

	for path, sum := range oldSHA {
		if hasAnyPrefix(strings.TrimPrefix(path, j.scope), j.keepDirs) {
			newSHA[path] = sum
		}
	}

	// Adding a distribution leaves every file it did not produce as it is: the
	// other distributions and the variants, which it does not change.
	if j.added != "" {
		dir := "dists/" + j.added + "/"

		for path, sum := range oldSHA {
			if _, ok := newSHA[path]; !ok && !strings.HasPrefix(path, dir) {
				newSHA[path] = sum
			}
		}
	}

	for rel, sum := range j.unchanged {
		if oldSHA[j.scope+rel] != sum {
			return fmt.Errorf("group worker: %s changed while the group was generated", j.scope+rel) //nolint:err113 // dynamic context
		}

		newSHA[j.scope+rel] = sum
	}

	return nil
}

// prepareRetainedIndexes handles format-specific state before publishing the
// new index and owner table in the same transaction.
func (j *groupJob) prepareRetainedIndexes(ctx context.Context, q ownerQuerier, oldSHA map[string]string) error {
	switch j.group.Format {
	case "deb":
		if len(j.keepDirs) != 0 {
			return j.keepDebOwners(ctx, q, oldSHA)
		}
	case "apk":
		return j.addEmptyApkIndexes(oldSHA)
	}

	return nil
}

// publish stores the generated files and the owner table and clears the stale
// flag in one transaction, then reconciles the blob store.
func (w *GroupMetadataWorker) publish(ctx context.Context, j *groupJob, st *models.GroupMetadataState, refresh *time.Time) error {
	groupID := j.group.ID
	format := j.group.Format

	tx, err := w.db.BeginTx(ctx)
	if err != nil {
		return fmt.Errorf("group worker: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	oldSHA, oldSize, err := snapshotMetadata(ctx, tx, "group worker", func() (map[string]string, error) {
		return listOldGroupMetadata(ctx, tx, groupID, j.scope)
	})
	if err != nil {
		return err
	}

	if err := j.prepareRetainedIndexes(ctx, tx, oldSHA); err != nil {
		return err
	}

	newSHA := make(map[string]string, len(j.blobs))
	changed := make(map[string][]byte, len(j.blobs))
	attrs := func(path, sum string) map[string]string {
		return map[string]string{"path": path, "format": format, "repo_id": groupID, "sha256": sum}
	}

	for rel, data := range j.blobs {
		path := j.scope + rel
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		newSHA[path] = sum

		if oldSHA[path] == sum {
			continue
		}

		changed[path] = data

		if _, err := w.blobStore.Put(ctx, bytes.NewReader(data), attrs(path, sum)); err != nil {
			return fmt.Errorf("group worker: storing blob %s: %w", path, err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO repository_metadata (id, repository_id, path, blob_sha256, blob_size, last_generated)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, now())
			ON CONFLICT (repository_id, path) DO UPDATE
			SET blob_sha256 = $3, blob_size = $4, last_generated = now()
		`, groupID, path, sum, int64(len(data))); err != nil {
			return fmt.Errorf("group worker: updating repository_metadata for %s: %w", path, err)
		}
	}

	if err := j.carryOver(oldSHA, newSHA); err != nil {
		return err
	}

	stalePaths, reclaim := supersededMetadata(oldSHA, newSHA)

	if err := dropSuperseded(ctx, tx, groupID, stalePaths, newSHA); err != nil {
		return fmt.Errorf("group worker: %w", err)
	}

	keep := j.keptPrefixes()
	if j.added != "" {
		keep = []string{""} // every published owner stays
	}

	if err := syncOwners(ctx, tx, groupID, j.scope, j.owners, keep); err != nil {
		return err
	}

	// A variant is derived from the shared index's state and does not change it.
	switch {
	case j.added != "":
		if err := markDistAdded(ctx, tx, groupID, j.added, refresh); err != nil {
			return err
		}
	case j.scope == "":
		if err := markGenerated(ctx, tx, groupID, st, j.dists, refresh); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("group worker: commit: %w", err)
	}

	blobs := metadataBlobs{db: w.db, store: w.blobStore, log: w.log, who: "group worker"}
	blobs.ensure(ctx, groupID, changed, newSHA, attrs)
	blobs.reclaim(ctx, reclaim, oldSize)

	return nil
}

// storedVariantDists are the distributions (deb), directories (apk) or
// architectures (pacman) the variant under scope has stored metadata for, so a
// variant generation keeps serving what it served before.
func (w *GroupMetadataWorker) storedVariantDists(ctx context.Context, grp *models.Repository, scope string) ([]string, error) {
	rows, err := w.db.GetDB().QueryContext(ctx,
		`SELECT path FROM repository_metadata WHERE repository_id = $1 AND starts_with(path, $2)`, grp.ID, scope)
	if err != nil {
		return nil, fmt.Errorf("group worker: listing variant metadata: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("group worker: scanning variant metadata: %w", err)
		}

		rel := strings.TrimPrefix(path, scope)

		switch grp.Format {
		case "deb":
			if name, ok := strings.CutPrefix(rel, "dists/"); ok {
				if name, ok = strings.CutSuffix(name, "/Release"); ok && ValidDistName(name) {
					out = append(out, name)
				}
			}
		case "apk":
			if dir, ok := strings.CutSuffix(rel, "/"+formatapk.IndexName); ok && validApkDir(dir) {
				out = append(out, dir)
			}
		case "pacman":
			if arch, ok := strings.CutPrefix(rel, "os/"); ok {
				if arch, ok = strings.CutSuffix(arch, "/db.tar.gz"); ok && pacman.ValidArch(arch) {
					out = append(out, arch)
				}
			}
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("group worker: listing variant metadata: %w", err)
	}

	return out, nil
}

// listOldGroupMetadata returns path -> blob sha256 of the group's generated
// rows: all of them for the shared index (so regenerating it drops the
// variants), those under scope for a variant.
func listOldGroupMetadata(ctx context.Context, tx database.Transaction, groupID, scope string) (map[string]string, error) {
	return queryMetadataSums(ctx, tx, "group worker", "repository_metadata",
		`SELECT path, blob_sha256 FROM repository_metadata WHERE repository_id = $1 AND ($2 = '' OR starts_with(path, $2))`,
		groupID,
		scope,
	)
}

// syncOwners brings the group's owner table in line with owners: it deletes the
// rows of files the generation no longer lists, inserts the new ones and
// re-points those whose owner changed. Rows that are right are not written, so
// a generation after one upload touches one row (and leaves no dead tuples
// behind) rather than rewriting the whole table. Rows under a path prefix of
// keep stay as they are; scope is the variant prefix the owners are stored
// under.
func syncOwners(ctx context.Context, tx database.Transaction, groupID, scope string, owners map[string]groupOwner, keep []string) error {
	current, err := loadOwners(ctx, tx, groupID, scope)
	if err != nil {
		return err
	}

	// This writer stores the checksum of every owner it writes, an unchanged
	// one included: the trigger of migration 045 then keeps it (it clears the
	// checksum only for a writer that does not know the column).
	if _, err := tx.ExecContext(ctx, `SET LOCAL openartifact.owner_sha256 = 'on'`); err != nil {
		return fmt.Errorf("group worker: marking the owner writer: %w", err)
	}

	var drop []string

	for path := range current {
		if _, ok := owners[strings.TrimPrefix(path, scope)]; !ok && !hasAnyPrefix(path, keep) {
			drop = append(drop, path)
		}
	}

	sort.Strings(drop)

	for len(drop) > 0 {
		n := min(groupOwnerChunk, len(drop))

		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM group_package_owners WHERE group_repo_id = $1 AND path = ANY($2::text[])`,
			groupID,
			drop[:n],
		); err != nil {
			return fmt.Errorf("group worker: deleting owners: %w", err)
		}

		drop = drop[n:]
	}

	var write []string

	for p, o := range owners {
		if cur, ok := current[scope+p]; !ok || cur.member != o.member || cur.sha256 != o.sha256 {
			write = append(write, p)
		}
	}

	sort.Strings(write)

	for len(write) > 0 {
		n := min(groupOwnerChunk, len(write))
		chunk := write[:n]
		write = write[n:]

		members := make([]string, n)
		scoped := make([]string, n)
		sums := make([]string, n)

		for i, p := range chunk {
			scoped[i] = scope + p
			members[i] = owners[p].member
			sums[i] = owners[p].sha256
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO group_package_owners (group_repo_id, path, member_repo_id, sha256)
			SELECT $1, t.p, t.m::uuid, NULLIF(t.s, '') FROM unnest($2::text[], $3::text[], $4::text[]) AS t(p, m, s)
			ON CONFLICT (group_repo_id, path) DO UPDATE SET member_repo_id = EXCLUDED.member_repo_id, sha256 = EXCLUDED.sha256
		`, groupID, scoped, members, sums); err != nil {
			return fmt.Errorf("group worker: storing owners: %w", err)
		}
	}

	return nil
}

// ownerQuerier runs the owner queries inside or outside a transaction.
type ownerQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadOwners returns the stored owners (path -> member id and checksum, "" when
// stored before the checksum was) of the group: all of them for the shared
// index (so that regenerating it drops the variants'), those under scope for a
// variant.
func loadOwners(ctx context.Context, q ownerQuerier, groupID, scope string) (map[string]groupOwner, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT path, member_repo_id, COALESCE(sha256, '') FROM group_package_owners
		 WHERE group_repo_id = $1 AND ($2 = '' OR starts_with(path, $2))`,
		groupID, scope)
	if err != nil {
		return nil, fmt.Errorf("group worker: listing owners: %w", err)
	}

	defer func() { _ = rows.Close() }()

	current := make(map[string]groupOwner)

	for rows.Next() {
		var path, member, sum string
		if err := rows.Scan(&path, &member, &sum); err != nil {
			return nil, fmt.Errorf("group worker: scanning owners: %w", err)
		}

		current[path] = groupOwner{member: member, sha256: sum}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("group worker: listing owners: %w", err)
	}

	return current, nil
}

// pinPublishedOwners seeds the job's owners with those the published shared
// index serves its files from, pinned: a generation that adds a distribution
// claims its files against them and never moves them.
func (j *groupJob) pinPublishedOwners(ctx context.Context) error {
	current, err := loadOwners(ctx, j.w.db.GetDB(), j.group.ID, "")
	if err != nil {
		return err
	}

	for path, o := range current {
		if strings.HasPrefix(path, variantPrefix) {
			continue
		}

		o.pinned = true
		j.owners[path] = o
	}

	return nil
}

func hasAnyPrefix(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

// markGenerated records the generation: the stale flag is only cleared when no
// change was recorded since the state was read (the change's own notification
// schedules the follow-up run).
func markGenerated(
	ctx context.Context,
	tx database.Transaction,
	groupID string,
	st *models.GroupMetadataState,
	dists []string,
	refresh *time.Time,
) error {
	if dists == nil {
		dists = []string{}
	}

	distJSON, err := jsonStrings(dists)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE group_metadata_state
		SET generated_at = now(), refresh_after = $2, dists = $3::jsonb, stale = (stale AND updated_at <> $4)
		WHERE repository_id = $1
	`, groupID, refresh, distJSON, st.UpdatedAt); err != nil {
		return fmt.Errorf("group worker: updating state: %w", err)
	}

	return nil
}

// markDistAdded records a generation that added dist to the published index.
// The rest of the index is as old as it was, so the stale flag stays and the
// refresh is not pushed back: it only comes earlier when dist needs it sooner
// (a partial read, a shorter cache lifetime).
func markDistAdded(ctx context.Context, tx database.Transaction, groupID, dist string, refresh *time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE group_metadata_state
		SET generated_at = now(),
			dists = CASE WHEN dists ? $2 THEN dists ELSE COALESCE(dists, '[]'::jsonb) || jsonb_build_array($2::text) END,
			refresh_after = CASE
				WHEN refresh_after IS NULL THEN $3
				WHEN $3::timestamptz IS NULL THEN refresh_after
				ELSE LEAST(refresh_after, $3)
			END
		WHERE repository_id = $1
	`, groupID, dist, refresh); err != nil {
		return fmt.Errorf("group worker: updating state: %w", err)
	}

	return nil
}

// noteFetchError classifies an error from reading a proxy member: a file the
// upstream does not have is absence, anything else a partial generation.
func (j *groupJob) noteFetchError(m *models.Repository, path string, err error) {
	if errors.Is(err, proxy.ErrNotFound) {
		return
	}

	j.partial = true

	j.w.log.Warnw("group worker: proxy member unreadable", "group", j.group.Name, "member", m.Name, "path", path, "error", err)
}

func jsonStrings(v []string) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("group worker: encoding distributions: %w", err)
	}

	return string(b), nil
}
