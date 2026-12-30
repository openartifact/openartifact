// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package group serves group repositories: a read-only view over an ordered
// list of hosted and proxy member repositories of the same format. A request
// is answered by the first member that has the file; Maven metadata is merged
// across all members.
package group

import (
	"time"

	"net/http"

	"context"
	"io"

	"github.com/openartifact/openartifact/internal/database/models"
	formatapk "github.com/openartifact/openartifact/internal/format/apk"
	"github.com/openartifact/openartifact/internal/format/base"
	formatnix "github.com/openartifact/openartifact/internal/format/nix"
	"github.com/openartifact/openartifact/internal/httpx"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Backend is what a group needs from the rest of the server to resolve a
// request against one member.
type Backend struct {
	// Authorize reports whether the caller may read relPath of member. A
	// member the caller cannot read behaves exactly like a member without the
	// file, so a public group never exposes a private member. An error means
	// the answer is not known: the request is then refused, as leaving the
	// member out could let a proxy answer for a name it holds.
	Authorize func(r *http.Request, member *models.Repository, relPath string) (bool, error)

	// ServeMember serves a GET/HEAD for relPath from member into w, the way a
	// direct request to that member would (404 when it has no such file).
	ServeMember func(w http.ResponseWriter, r *http.Request, member *models.Repository, relPath string)

	// Challenge answers 401 with the login challenge of the group's format. It
	// is set only for an anonymous caller of a group with login_challenge, and
	// takes the place of a 404 when the caller cannot read a member.
	Challenge func(w http.ResponseWriter, r *http.Request)
}

// HandlerStore is the part of the database Handler needs.
type HandlerStore interface {
	GetGroupMetadataState(ctx context.Context, groupID string) (*models.GroupMetadataState, error)
	GetGroupPackageOwner(ctx context.Context, groupID string, path string) (string, bool, error)
	GetRepoMetadataByPath(ctx context.Context, repositoryID string, path string) (*models.RepoMetadata, error)
	HasCondaPackageName(ctx context.Context, repoID string, name string) (bool, error)
	HostedNamesHeld(ctx context.Context, repoIDs, names []string) ([]models.HeldName, error)
	IvyModuleExists(ctx context.Context, repoID string, organisation string, module string) (bool, error)
	ListCondaPackageNames(ctx context.Context, repoID string) ([]string, error)
	ListGroupMemberRepositories(ctx context.Context, groupRepoID string) ([]*models.Repository, error)
	ListRubyGems(ctx context.Context, repoID string) ([]*models.RubyGem, error)
	SBTModuleExists(ctx context.Context, repoID string, groupID string, artifactID string) (bool, error)
}

// Handler resolves requests for group repositories.
type Handler struct {
	log     *logger.Logger
	db      HandlerStore
	baseURL string

	// packuments bounds concurrent npm packument merges.
	packuments base.Gate

	// condaMerges bounds concurrent conda repodata merges, which spool to disk.
	condaMerges base.Gate

	// blobs and metadata serve deb, pacman and rpm groups (WithMetadata).
	blobs    storage.BlobStore
	metadata MetadataGenerator
	// metadataWait is how long a request waits for an on-demand generation
	// (WithMetadataWait).
	metadataWait time.Duration
	// apkKeys serves the public key of an apk group (WithApkKeys).
	apkKeys formatapk.KeyProvider
	// nixKeys signs the narinfo a nix group serves (WithNixKeys).
	nixKeys formatnix.KeyProvider
}

// NewHandler creates the group handler.
func NewHandler(log *logger.Logger, db HandlerStore) *Handler {
	return &Handler{
		log: log, db: db, metadataWait: defaultMetadataWait,
		packuments:  base.NewGate(maxConcurrentMerges),
		condaMerges: base.NewGate(maxConcurrentCondaMerges),
	}
}

// Serve answers a request for relPath (below the repository root) of group
// grp. Groups are read-only: anything but GET/HEAD is refused, and a blocked
// group answers 403 whatever its members hold.
//
// Hosted wins (dependency confusion): unless grp.MergeProxyVersions is set, a
// package name that any readable hosted member holds is served from the hosted
// members only — proxy members' versions, metadata entries and files of that
// name are hidden (see applyHostedWins and hostedwins.go for how each format
// recognizes a name and for the fail-closed rules). Names no readable hosted
// member holds are served by the proxies as before. A hosted member the caller
// cannot read counts as absent. Raw groups merge nothing: the first member in
// order wins.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request, grp *models.Repository, relPath string, be Backend) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")

		if hk, ok := Lookup(grp.Format); ok && hk.MethodNotAllowed != nil {
			hk.MethodNotAllowed(w)
		} else {
			http.Error(w, "group repositories are read-only", http.StatusMethodNotAllowed)
		}

		return
	}

	if grp.Blocked {
		http.Error(w, "repository is blocked", http.StatusForbidden)
		return
	}

	members, blocked, err := h.members(r, grp)
	if err != nil {
		h.logFailure(r, "failed to load group members", grp, err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	hk, _ := Lookup(grp.Format)

	authPath := func(m *models.Repository) string { return hk.authPath(m, relPath) }

	w, readable, err := authorizeMembers(w, r, members, be, authPath)
	if err == nil {
		blocked, err = readableOf(r, blocked, be, authPath)
	}

	if err != nil {
		h.logFailure(r, "failed to authorize group members", grp, err)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "member authorization unavailable", http.StatusServiceUnavailable)

		return
	}

	// The handlers that merge an index need to know which names the hosted
	// members hold, blocked members included.
	r = withBlockedOwners(r, blocked)

	readable, done := h.applyHostedWins(w, r, grp, hk, readable, blocked, relPath, be)
	if done {
		return
	}

	if hk.serveMerged(h, w, r, grp, relPath, readable, be) {
		return
	}

	h.serveFirstHit(w, r, readable, relPath, be)
}

// authorizeMembers returns the members whose pathFor path the caller may read,
// and the writer to answer r with (see challengeHidden). On an error that writer
// is w and nothing has been written.
func authorizeMembers(
	w http.ResponseWriter,
	r *http.Request,
	members []*models.Repository,
	be Backend,
	pathFor func(*models.Repository) string,
) (http.ResponseWriter, []*models.Repository, error) {
	out, err := challengeHidden(w, r, members, be)
	if err != nil {
		return w, nil, err
	}

	readable, err := readableOf(r, members, be, pathFor)
	if err != nil {
		return w, nil, err
	}

	return out, readable, nil
}

// readableOf returns the members whose pathFor path the caller may read.
func readableOf(
	r *http.Request, members []*models.Repository, be Backend, pathFor func(*models.Repository) string,
) ([]*models.Repository, error) {
	readable := make([]*models.Repository, 0, len(members))

	for _, m := range members {
		ok, err := be.Authorize(r, m, pathFor(m))
		if err != nil {
			return nil, err //nolint:wrapcheck // caller logs
		}

		if ok {
			readable = append(readable, m)
		}
	}

	return readable, nil
}

// logFailure logs a lookup that failed a request of grp; one cut short because
// the client went away is not an error.
func (h *Handler) logFailure(r *http.Request, msg string, grp *models.Repository, err error) {
	logw := h.log.Errorw
	if r.Context().Err() != nil {
		logw = h.log.Debugw
	}

	logw(msg, "group", grp.Name, "error", err)
}

// members returns grp's members in priority order, and apart from them its
// blocked hosted members: these serve nothing but keep owning their package
// names (see applyHostedWins). Members that cannot be served from a group
// (nested groups, a different format) and blocked proxies are skipped.
func (h *Handler) members(r *http.Request, grp *models.Repository) ([]*models.Repository, []*models.Repository, error) {
	repos, err := h.db.ListGroupMemberRepositories(r.Context(), grp.ID)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // caller logs
	}

	out := make([]*models.Repository, 0, len(repos))

	var blocked []*models.Repository

	for _, m := range repos {
		switch {
		case m.RepoType == repotype.Group || m.Format != grp.Format:
		case !m.Blocked:
			out = append(out, m)
		case m.RepoType != repotype.Proxy:
			blocked = append(blocked, m)
		}
	}

	return out, blocked, nil
}

// serveFirstHit tries each member in order behind a probeWriter. A member that
// answers 404 — or fails with a 5xx — is passed over; the first other answer
// is streamed straight to the client. When nobody has the file the group
// answers 404, or 502 if a member failed (so a client does not cache "does not
// exist" for a file a broken member might have).
func (h *Handler) serveFirstHit(w http.ResponseWriter, r *http.Request, members []*models.Repository, relPath string, be Backend) {
	h.serveFirstHitAs(w, r, members, func(*models.Repository) string { return relPath }, be)
}

// serveFirstHitAs is serveFirstHit for formats whose member paths differ by
// member type: pathFor returns the path to ask each member for.
func (h *Handler) serveFirstHitAs(
	w http.ResponseWriter,
	r *http.Request,
	members []*models.Repository,
	pathFor func(*models.Repository) string,
	be Backend,
) {
	served, memberFailed := firstHit(w, r, members, pathFor, be)

	switch {
	case served:
	case memberFailed:
		http.Error(w, "member repository error", http.StatusBadGateway)
	default:
		http.NotFound(w, r)
	}
}

// firstHit asks members in order and streams the first answer that is neither
// 404 nor a 5xx to w; served reports that one did. memberFailed reports that a
// member answered with a 5xx on the way (so a missing file may still exist).
// It writes nothing when served is false.
func firstHit(
	w http.ResponseWriter,
	r *http.Request,
	members []*models.Repository,
	pathFor func(*models.Repository) string,
	be Backend,
) (bool, bool) {
	memberFailed := false

	for _, m := range members {
		pw := newProbeWriter(w)
		be.ServeMember(pw, r, m, pathFor(m))

		switch {
		case pw.committed:
			return true, memberFailed
		case pw.failed:
			memberFailed = true
		}
	}

	return false, memberFailed
}

// probeWriter wraps the real ResponseWriter for one member attempt. It
// withholds the status and headers until WriteHeader: a 404 or 5xx marks the
// attempt as passed over and discards everything written after, so the caller
// can try the next member; any other status commits at once and streams the
// body straight through, never buffering it.
type probeWriter struct {
	real        http.ResponseWriter
	header      http.Header
	wroteHeader bool
	committed   bool
	failed      bool
}

func newProbeWriter(w http.ResponseWriter) *probeWriter {
	return &probeWriter{real: w, header: make(http.Header)}
}

func (p *probeWriter) Header() http.Header {
	if p.committed {
		return p.real.Header()
	}

	return p.header
}

func (p *probeWriter) WriteHeader(code int) {
	if p.wroteHeader {
		return
	}

	p.wroteHeader = true

	if code == http.StatusNotFound || code >= http.StatusInternalServerError {
		p.failed = code != http.StatusNotFound

		return
	}

	dst := p.real.Header()
	for k, vals := range p.header {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}

	// Group members stream stored artifacts verbatim; never let a browser
	// sniff them into HTML/script, and default to a download type.
	if dst.Get("Content-Type") == "" {
		dst.Set("Content-Type", "application/octet-stream")
	}

	dst.Set("X-Content-Type-Options", "nosniff")

	p.real.WriteHeader(code)
	p.committed = true
}

func (p *probeWriter) Write(b []byte) (int, error) {
	if !p.wroteHeader {
		p.WriteHeader(http.StatusOK)
	}

	if !p.committed {
		return len(b), nil
	}

	return p.real.Write(b)
}

// ReadFrom keeps sendfile(2) reachable for artifacts a hosted member streams
// through the group: once committed the body goes to the real writer's own
// ReadFrom; a passed-over attempt drains and discards it, like Write does.
func (p *probeWriter) ReadFrom(r io.Reader) (int64, error) {
	if !p.wroteHeader {
		p.WriteHeader(http.StatusOK)
	}

	if !p.committed {
		return io.Copy(io.Discard, r) //nolint:wrapcheck // transparent writer wrapper
	}

	return httpx.ReadFrom(p.real, r) //nolint:wrapcheck // transparent writer wrapper
}

// Flush forwards to the real writer once the attempt has committed.
func (p *probeWriter) Flush() {
	if f, ok := p.real.(http.Flusher); ok && p.committed {
		f.Flush()
	}
}

// revalidateMerged is base.Revalidate for a document merged from members. A
// document assembled while a member was failing (partial) lacks what that
// member holds, so it must not be cached or revalidated into place: it is sent
// with Cache-Control: no-store and no validator. It returns true when a 304
// was written.
func revalidateMerged(w http.ResponseWriter, r *http.Request, public bool, etag string, maxAge int, partial bool) bool {
	if partial {
		w.Header().Set("Cache-Control", "no-store")
		return false
	}

	return base.Revalidate(w, r, public, etag, maxAge)
}
