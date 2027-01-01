// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/licensemeta"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

// maxParentRescan bounds how many unresolved poms one parent upload re-evaluates.
const maxParentRescan = 500

// pomSourcesStore is the part of the database pomSources needs.
type pomSourcesStore interface {
	ListGroupMemberRepositories(ctx context.Context, groupRepoID string) ([]*models.Repository, error)
	ListGroupsOfMember(ctx context.Context, memberRepoID string) ([]*models.Repository, error)
}

// pomSources lists, in lookup order, the repositories a parent pom of a pom in
// repoID may come from: the repository itself, then the other members of every
// group it belongs to in each group's priority order. Proxy members count only
// through what they have already cached.
func pomSources(ctx context.Context, db pomSourcesStore, repoID string) ([]*models.Repository, error) {
	sources := []*models.Repository{{ID: repoID, RepoType: repotype.Hosted}}
	seen := map[string]struct{}{repoID: {}}

	groups, err := db.ListGroupsOfMember(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("list groups of repository: %w", err)
	}

	for _, g := range groups {
		members, err := db.ListGroupMemberRepositories(ctx, g.ID)
		if err != nil {
			return nil, fmt.Errorf("list group members: %w", err)
		}

		for _, m := range members {
			if _, dup := seen[m.ID]; dup || m.Format != "maven" {
				continue
			}

			seen[m.ID] = struct{}{}
			sources = append(sources, m)
		}
	}

	return sources, nil
}

// repoPOMLookupStore is the part of the database repoPOMLookup needs.
type repoPOMLookupStore interface {
	pomSourcesStore
	sourcePOMBlobStore
}

// repoPOMLookup returns a licensemeta.POMLookup that reads a parent pom from the
// stored artifacts of the repository, then from the other members of its groups
// (hosted members' stored poms, proxy members' cached poms). It never reaches
// outside the registry: a parent that is not stored or already cached is "not
// available", and the child's license stays unresolved until it is.
func repoPOMLookup(db repoPOMLookupStore, blobs storage.BlobStore, repoID string) licensemeta.POMLookup {
	var sources []*models.Repository

	return func(ctx context.Context, groupID, artifactID, version string) (*pkgmaven.POM, error) {
		if blobs == nil {
			return nil, nil
		}

		if sources == nil {
			var err error

			if sources, err = pomSources(ctx, db, repoID); err != nil {
				return nil, err
			}
		}

		path := pkgmaven.RepositoryPath(pkgmaven.Coordinate{
			GroupID: groupID, ArtifactID: artifactID, Version: version, Extension: "pom",
		})

		for _, src := range sources {
			sha, err := sourcePOMBlob(ctx, db, src, groupID, artifactID, version, path)
			if err != nil {
				return nil, err
			}

			if sha == "" {
				continue
			}

			if pom, err := readStoredPOM(ctx, blobs, sha); err != nil || pom != nil {
				return pom, err
			}
		}

		return nil, nil
	}
}

// sourcePOMBlobStore is the part of the database sourcePOMBlob needs.
type sourcePOMBlobStore interface {
	GetLatestSnapshotFile(
		ctx context.Context,
		repoID string,
		groupID string,
		artifactID string,
		version string,
		classifier string,
		extension string,
	) (*models.MavenArtifact, error)
	GetMavenArtifactByPath(ctx context.Context, repoID string, path string) (*models.MavenArtifact, error)
	GetProxyCacheEntry(ctx context.Context, repoID string, cacheKey string) (*models.ProxyCacheEntry, error)
}

// sourcePOMBlob returns the blob digest of the pom at path in src, or "" when
// src does not hold it.
func sourcePOMBlob(
	ctx context.Context,
	db sourcePOMBlobStore,
	src *models.Repository,
	groupID, artifactID, version, path string,
) (string, error) {
	if src.RepoType == repotype.Proxy {
		entry, err := db.GetProxyCacheEntry(ctx, src.ID, path)
		if err != nil {
			return "", fmt.Errorf("get cached parent pom: %w", err)
		}

		if entry == nil || entry.StatusCode != http.StatusOK {
			return "", nil
		}

		return entry.BlobKey, nil
	}

	art, err := db.GetMavenArtifactByPath(ctx, src.ID, path)
	if err != nil {
		return "", fmt.Errorf("get parent pom: %w", err)
	}

	if art == nil && pkgmaven.IsSnapshot(version) {
		art, err = db.GetLatestSnapshotFile(ctx, src.ID, groupID, artifactID, version, "", "pom")
		if err != nil {
			return "", fmt.Errorf("get parent snapshot pom: %w", err)
		}
	}

	if art == nil {
		return "", nil
	}

	return art.SHA256, nil
}

// readStoredPOM parses the pom stored as blob sha; nil for one that does not
// parse (it declares nothing usable).
func readStoredPOM(ctx context.Context, blobs storage.BlobStore, sha string) (*pkgmaven.POM, error) {
	rc, err := blobs.Get(ctx, sha)
	if err != nil {
		return nil, fmt.Errorf("open parent pom: %w", err)
	}

	defer func() { _ = rc.Close() }()

	pom, perr := pkgmaven.ParsePOM(rc)
	if perr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("read parent pom: %w", ctxErr)
		}

		return nil, nil //nolint:nilnil // an unparsable parent declares nothing usable
	}

	return pom, nil
}

// inheritedPOMLicensesStore is the part of the database inheritedPOMLicenses needs.
type inheritedPOMLicensesStore interface {
	repoPOMLookupStore
}

// inheritedPOMLicenses resolves the licenses of a pom that declares none from
// its parent chain in the repository. resolved is false when a parent is not
// stored (yet).
func inheritedPOMLicenses(
	ctx context.Context,
	db inheritedPOMLicensesStore,
	blobs storage.BlobStore,
	repoID string,
	parent *pkgmaven.Parent,
) ([]string, bool, error) {
	return licensemeta.InheritPOMLicenses(ctx, parent, repoPOMLookup(db, blobs, repoID)) //nolint:wrapcheck // callers only log it
}

// recordPOMLicensesStore is the part of the database recordPOMLicenses needs.
type recordPOMLicensesStore interface {
	CreateLicenseScanResult(ctx context.Context, result *models.LicenseScanResult) error
	GetLicenseScanResult(ctx context.Context, repoID string, artifactID string) (*models.LicenseScanResult, error)
	ListLicensePolicies(ctx context.Context, repoID string) ([]*models.LicensePolicy, error)
}

// recordPOMLicenses stores the license scan result of an uploaded pom that
// declares no license of its own: the inherited licenses when the parent chain
// resolves, an empty (unresolved) result otherwise, which a later parent upload
// re-evaluates (reevaluateUnresolvedPOMs).
func recordPOMLicenses(
	ctx context.Context,
	db recordPOMLicensesStore,
	log *logger.Logger,
	repoID, artifactID string,
	licenses []string,
) error {
	_, _, err := licensepolicy.Record(ctx, db, log, repoID, artifactID, licenses, models.LicenseSourceArtifact)
	if err != nil {
		return fmt.Errorf("record pom licenses: %w", err)
	}

	return nil
}

// recordAnnouncedLicenses stores the license scan result of a stored file, as
// licensepolicy.Record does, and announces it (announceLicenseScan).
func recordAnnouncedLicenses(
	ctx context.Context,
	db recordPOMLicensesStore,
	log *logger.Logger,
	p webhook.Publisher,
	repo *models.Repository,
	artifactID string,
	licenses []string,
	actor string,
) (*models.LicenseScanResult, []licensepolicy.Violation, error) {
	prior, err := priorLicenseScan(ctx, db, p, repo.ID, artifactID)
	if err != nil {
		return nil, nil, fmt.Errorf("read previous license scan: %w", err)
	}

	result, violations, err := licensepolicy.Record(ctx, db, log, repo.ID, artifactID, licenses, models.LicenseSourceArtifact)
	if err != nil {
		return nil, nil, fmt.Errorf("record license scan: %w", err)
	}

	announceLicenseScan(ctx, p, repo, prior, result, actor)

	return result, violations, nil
}

// reevaluateWaitingPOMsStore is the part of the database reevaluateWaitingPOMs needs.
type reevaluateWaitingPOMsStore interface {
	pomSourcesStore
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	reevaluateUnresolvedPOMsStore
}

// reevaluateWaitingPOMs re-resolves the unresolved poms of the repository that
// stored a possible parent and of the hosted repositories that share a group
// with it (their poms may take that parent through the group). p, when set, is
// told about the results.
func reevaluateWaitingPOMs(
	ctx context.Context,
	db reevaluateWaitingPOMsStore,
	blobs storage.BlobStore,
	log *logger.Logger,
	p webhook.Publisher,
	repoID string,
) (int, error) {
	sources, err := pomSources(ctx, db, repoID)
	if err != nil {
		return 0, err
	}

	if p != nil {
		// The events name the repository; pomSources knows its id only.
		repo, err := db.GetRepositoryByID(ctx, repoID)
		if err != nil {
			return 0, fmt.Errorf("get repository: %w", err)
		}

		if repo != nil {
			sources[0] = repo
		}
	}

	total := 0

	for _, src := range sources {
		if src.RepoType == repotype.Proxy {
			continue
		}

		n, err := reevaluateUnresolvedPOMs(ctx, db, blobs, log, p, src)
		total += n

		if err != nil {
			return total, err
		}
	}

	return total, nil
}

// reevaluateUnresolvedPOMsStore is the part of the database reevaluateUnresolvedPOMs needs.
type reevaluateUnresolvedPOMsStore interface {
	LicenseStore
	mavenArtifactsByIDStore
	quarantineSiblingsStore
}

// reevaluateUnresolvedPOMs re-resolves the poms of a repository whose license
// scan found no license, after a pom that may be their parent was stored. A pom
// whose parent chain now resolves gets its scan result rewritten with the
// inherited licenses (quarantining it, and the files stored beside it, when a
// blocking policy is violated). It returns how many results it updated.
func reevaluateUnresolvedPOMs(
	ctx context.Context,
	db reevaluateUnresolvedPOMsStore,
	blobs storage.BlobStore,
	log *logger.Logger,
	p webhook.Publisher,
	repo *models.Repository,
) (int, error) {
	repoID := repo.ID

	scans, err := db.ListUnresolvedLicenseScanResults(ctx, repoID, maxParentRescan)
	if err != nil {
		return 0, fmt.Errorf("list license scans: %w", err)
	}

	src := artifactLicenseSource{db: db, blobs: blobs, log: log}

	var (
		byID    map[string]*models.MavenArtifact
		updated int
		seen    int
	)

	for _, scan := range scans {
		if scan == nil || len(scan.Licenses) > 0 || scan.ScanStatus != "completed" {
			continue
		}

		if seen++; seen > maxParentRescan {
			break
		}

		blob, err := db.GetRepoComponentBlob(ctx, repoID, scan.ArtifactID)
		if err != nil {
			return updated, fmt.Errorf("resolve artifact: %w", err)
		}

		if blob == nil || blob.Format != "maven" || !strings.HasSuffix(strings.ToLower(blob.Filename), ".pom") {
			continue
		}

		licenses, err := src.fromFile(ctx, repoID, scan.ArtifactID)
		if err != nil {
			log.Warnw("maven parent license: re-evaluation skipped", "artifact_id", scan.ArtifactID, "error", err)
			continue
		}

		if len(licenses) == 0 {
			continue
		}

		result, violations, err := recordAnnouncedLicenses(ctx, db, log, p, repo, scan.ArtifactID, licenses, "")
		if err != nil {
			return updated, err
		}

		updated++

		if len(licensepolicy.Blocked(violations)) == 0 || !result.Quarantined {
			continue
		}

		if byID == nil {
			byID, err = mavenArtifactsByID(ctx, db, repoID)
			if err != nil {
				return updated, err
			}
		}

		if art := byID[scan.ArtifactID]; art != nil {
			quarantineSiblings(ctx, db, log, p, repo, art, licenses, "")
		}
	}

	return updated, nil
}

// mavenArtifactsByIDStore is the part of the database mavenArtifactsByID needs.
type mavenArtifactsByIDStore interface {
	ListMavenArtifactsByRepo(ctx context.Context, repoID string) ([]*models.MavenArtifact, error)
}

func mavenArtifactsByID(ctx context.Context, db mavenArtifactsByIDStore, repoID string) (map[string]*models.MavenArtifact, error) {
	arts, err := db.ListMavenArtifactsByRepo(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("list maven artifacts: %w", err)
	}

	out := make(map[string]*models.MavenArtifact, len(arts))
	for _, a := range arts {
		out[a.ID] = a
	}

	return out, nil
}

// quarantineSiblingsStore is the part of the database quarantineSiblings needs.
type quarantineSiblingsStore interface {
	CreateLicenseScanResult(ctx context.Context, result *models.LicenseScanResult) error
	GetLicenseScanResult(ctx context.Context, repoID string, artifactID string) (*models.LicenseScanResult, error)
	GetMavenArtifactsByGAV(
		ctx context.Context,
		repoID string,
		groupID string,
		artifactID string,
		version string,
	) ([]*models.MavenArtifact, error)
	ListLicensePolicies(ctx context.Context, repoID string) ([]*models.LicensePolicy, error)
}

// quarantineSiblings records the (blocked) licenses of pom against the other
// files stored for its group, artifact and version, best-effort, so the blocked
// version cannot be downloaded through them. The timestamped builds of a
// snapshot share one version but each has a pom of its own: only the files of
// the pom's build are its siblings.
func quarantineSiblings(
	ctx context.Context,
	db quarantineSiblingsStore,
	log *logger.Logger,
	p webhook.Publisher,
	repo *models.Repository,
	pom *models.MavenArtifact,
	licenses []string,
	actor string,
) {
	siblings, err := db.GetMavenArtifactsByGAV(ctx, repo.ID, pom.GroupID, pom.ArtifactCoord, pom.Version)
	if err != nil {
		log.Warnw("maven license block: failed to list sibling files", "path", pom.RepoPath, "error", err)
		return
	}

	for _, s := range siblings {
		if s.RepoPath == pom.RepoPath || s.SnapshotTimestamp != pom.SnapshotTimestamp || s.SnapshotBuildNumber != pom.SnapshotBuildNumber {
			continue
		}

		if _, _, recErr := recordAnnouncedLicenses(ctx, db, log, p, repo, s.RepoPath, licenses, actor); recErr != nil {
			log.Warnw("maven license block: failed to quarantine sibling", "path", s.RepoPath, "error", recErr)
		}
	}
}
