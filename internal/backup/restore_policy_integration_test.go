// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/openartifact/openartifact/internal/bundlemanifest"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

type policyDB struct {
	*database.PostgresDB

	sql *sql.DB
}

func newPolicyDB(t *testing.T) policyDB {
	t.Helper()

	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL not set in CI; integration services are required")
		}

		t.Skip("TEST_DATABASE_URL not set")
	}

	admin, err := sql.Open("pgx", dsn)
	must(t, err)
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("oa_backup_%d", time.Now().UnixNano())
	_, err = admin.ExecContext(context.Background(), `CREATE DATABASE `+name)
	must(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})

	u, err := url.Parse(dsn)
	must(t, err)

	port, _ := strconv.Atoi(u.Port())
	pw, _ := u.User.Password()
	cfg := database.DatabaseConfig{
		Host: u.Hostname(), Port: port, User: u.User.Username(), Password: pw,
		Database: name, SSLMode: "disable", MaxOpenConns: 8, MaxIdleConns: 8,
	}

	log, err := logger.New("error", "json", "stdout")
	must(t, err)

	pg, err := database.NewPostgresDB(cfg, log)
	must(t, err)
	t.Cleanup(func() { _ = pg.Close() })

	must(t, pg.Migrate(context.Background()))

	return policyDB{PostgresDB: pg, sql: pg.GetDB()}
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func (d policyDB) one(t *testing.T, query string, args ...any) string {
	t.Helper()

	var s string
	if err := d.sql.QueryRowContext(context.Background(), query, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", query, err)
	}

	return s
}

func (d policyDB) repo(t *testing.T, name, format, repoType string) *models.Repository {
	t.Helper()

	project := "00000000-0000-0000-0000-000000000001" // the seeded system project
	r := &models.Repository{Name: name, Format: format, RepoType: repoType, ProjectID: &project}
	if repoType == "proxy" {
		r.UpstreamURL = "https://upstream.example"
	}

	must(t, d.CreateRepository(context.Background(), r))

	return r
}

func (d policyDB) hold(t *testing.T, repoID, artifactID string) {
	t.Helper()

	must(t, d.CreateVulnScanResult(context.Background(), &models.VulnScanResult{
		RepositoryID: repoID, ArtifactID: artifactID, Scanner: "osv", ScanStatus: "completed", Quarantined: true,
	}))
}

func (d policyDB) held(t *testing.T, repoID, key string) {
	t.Helper()

	held, err := d.IsArtifactQuarantined(context.Background(), repoID, []string{key})
	must(t, err)

	if !held {
		t.Errorf("artifact %s of repository %s is not quarantined", key, repoID)
	}
}

// fixture ids of the source server that the assertions look up after restore.
type policyFixture struct {
	blobDigest, manifestDigest string
}

func seedPolicySource(t *testing.T, src policyDB, store storage.BlobStore) policyFixture {
	t.Helper()

	ctx := context.Background()
	put := func(body, mediaType string) (string, string) {
		sum, err := store.Put(ctx, strings.NewReader(body), nil)
		must(t, err)

		id, err := src.EnsureBlob(ctx, sum, mediaType, int64(len(body)))
		must(t, err)

		return sum, id
	}

	hosted := src.repo(t, "files", "raw", "hosted")
	pkg := src.one(t, `INSERT INTO packages (repository_id, format, name, name_key)
		VALUES ($1, 'raw', 'tool', 'tool') RETURNING id::text`, hosted.ID)
	version := src.one(t, `INSERT INTO package_versions (package_id, repository_id, version, version_key)
		VALUES ($1, $2, '1', '1') RETURNING id::text`, pkg, hosted.ID)
	sum, blobID := put("file body", "application/octet-stream")
	file := src.one(t, `INSERT INTO package_files (version_id, repository_id, path, filename, blob_id)
		VALUES ($1, $2, 'tool/1/tool.bin', 'tool.bin', $3) RETURNING id::text`, version, hosted.ID, blobID)
	_ = sum
	src.hold(t, hosted.ID, file)

	proxy := src.repo(t, "mirror", "raw", "proxy")
	entry := &models.ProxyCacheEntry{
		RepositoryID: proxy.ID, CacheKey: "dist/pkg-1.0.tgz", BlobKey: "k", StatusCode: 200, ExpiresAt: time.Now().Add(time.Hour),
		Upstream: models.ProxyUpstream{URL: proxy.UpstreamURL},
	}
	must(t, src.UpsertProxyCacheEntry(ctx, entry))
	src.hold(t, proxy.ID, src.one(t, `SELECT id::text FROM proxy_cache_entries WHERE repository_id = $1`, proxy.ID))

	images := src.repo(t, "images", "docker", "hosted")
	layerSum, layerID := put("layer", "application/octet-stream")
	layer := "sha256:" + layerSum
	must(t, src.CreateDockerBlob(ctx, &models.DockerBlob{
		RepositoryID: images.ID, Digest: layer, Size: 5, BlobSHA256: layerSum, MediaType: "application/octet-stream",
	}))
	_ = layerID

	body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"` + layer + `","size":5}]}`
	manifestSum, manifestBlob := put(body, "application/vnd.oci.image.manifest.v1+json")
	manifest := "sha256:" + manifestSum
	must(t, src.CreateDockerManifest(ctx, &models.DockerManifest{
		RepositoryID: images.ID, Image: "app", Digest: manifest, MediaType: "application/vnd.oci.image.manifest.v1+json",
		BlobID: manifestBlob, BlobSHA256: manifestSum, Size: int64(len(body)),
	}))

	tag := &models.DockerTag{RepositoryID: images.ID, Image: "app", Name: "v1", ManifestDigest: manifest}
	must(t, src.UpsertDockerTag(ctx, tag))
	src.hold(t, images.ID, src.one(t, `SELECT id::text FROM docker_tags WHERE repository_id = $1`, images.ID))

	seedPolicies(t, src, hosted.ID)
	seedSignedBundle(t, src, hosted.ID, file, sum)

	return policyFixture{blobDigest: layer, manifestDigest: manifest}
}

func seedPolicies(t *testing.T, src policyDB, repoID string) {
	t.Helper()

	ctx := context.Background()
	_, err := src.CreateCurationRule(ctx, &curation.Rule{RepositoryID: repoID, Action: curation.ActionBlock, Package: "bad*"})
	must(t, err)
	must(t, src.CreateLicensePolicy(ctx, &models.LicensePolicy{
		Name: "no-agpl", Action: "block", DeniedLicenses: []string{"AGPL-3.0"}, Enabled: true,
	}))
	must(t, src.CreateStoragePolicy(ctx, &models.StoragePolicy{
		ID: "11111111-1111-4111-8111-111111111111", Name: "keep-hot", Enabled: true,
		TargetTierID: src.one(t, `SELECT id::text FROM storage_tiers WHERE name = 'hot'`),
	}))

	for _, q := range []string{
		`INSERT INTO repository_attestation_trust (repository_id, config) VALUES ($1, '{}')`,
		`INSERT INTO repository_dependency_track (repository_id, api_key, enabled) VALUES ($1, 'very-secret', true)`,
	} {
		_, err := src.sql.ExecContext(ctx, q, repoID)
		must(t, err)
	}

	_, err = src.sql.ExecContext(ctx, `INSERT INTO system_settings (key, value)
		VALUES ('ai.api_key', 'very-secret'), ('ai.model', 'm1'), ('auth.hmac_key', 'very-secret')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
	must(t, err)
}

func seedSignedBundle(t *testing.T, src policyDB, repoID, fileID, sha string) {
	t.Helper()

	ctx := context.Background()
	key, signature := "ABCDEF", "signature"
	b := &models.ReleaseBundle{Name: "rel", Version: "1", State: models.BundleStateSealed, GPGKeyID: &key, GPGSignature: &signature}
	must(t, src.CreateReleaseBundle(ctx, b))
	_, err := src.sql.ExecContext(ctx, `INSERT INTO release_bundle_items
		(bundle_id, source_repo_id, sha256, artifact_path, format, size_bytes)
		VALUES ($1, $2, $3, $4, 'raw', 9)`, b.ID, repoID, sha, fileID)
	must(t, err)
}

// A server restored into an empty database applies the same quarantines, rules
// and policies, keeps the bundle signature, and receives no secret.
func TestRestoreKeepsPolicies(t *testing.T) {
	ctx := context.Background()
	src, dst := newPolicyDB(t), newPolicyDB(t)

	store, err := storage.NewFilesystemStore(t.TempDir())
	must(t, err)

	fx := seedPolicySource(t, src, store)

	transfer(t, src, dst, store, nil)

	repoID := func(name string) string { return dst.one(t, `SELECT id::text FROM repositories WHERE name = $1`, name) }

	dst.held(t, repoID("files"), dst.one(t, `SELECT id::text FROM package_files WHERE path = 'tool/1/tool.bin'`))
	dst.held(t, repoID("mirror"), "dist/pkg-1.0.tgz")
	dst.held(t, repoID("images"), dst.one(t, `SELECT id::text FROM docker_tags WHERE name = 'v1'`))

	held, err := dst.DockerBlobQuarantined(ctx, repoID("images"), fx.blobDigest)
	must(t, err)

	if !held {
		t.Error("a layer of the quarantined image is downloadable")
	}

	checkRestoredPolicies(t, dst, repoID("files"))
	checkRestoredBundle(t, dst)

	// A backup of the restored server restores to a bundle that still matches
	// what was signed.
	second := newPolicyDB(t)
	transfer(t, dst, second, store, nil)
	checkRestoredBundle(t, second)
}

// transfer backs up src and restores the archive into dst, which prepare may
// configure first.
func transfer(t *testing.T, src, dst policyDB, store storage.BlobStore, prepare func(*Engine)) {
	t.Helper()

	ctx := context.Background()
	log, err := logger.New("error", "json", "stdout")
	must(t, err)

	dir := t.TempDir()
	job := &models.BackupJob{Status: "pending", Type: "full"}
	must(t, src.CreateBackupJob(ctx, job))
	must(t, NewEngine(src.PostgresDB, store, log, dir).RunBackup(ctx, job.ID, "full"))

	done, err := src.GetBackupJob(ctx, job.ID)
	must(t, err)

	restore := NewEngine(dst.PostgresDB, store, log, dir)
	if prepare != nil {
		prepare(restore)
	}

	must(t, restore.RunRestore(ctx, done.StoragePath))
}

func checkRestoredPolicies(t *testing.T, dst policyDB, repoID string) {
	t.Helper()

	ctx := context.Background()

	rules, err := dst.ListCurationRulesUncached(ctx, repoID)
	must(t, err)

	if len(rules) != 1 || rules[0].Package != "bad*" {
		t.Errorf("curation rules = %+v", rules)
	}

	for _, tc := range []struct{ name, query, want string }{
		{"license policy", `SELECT name FROM license_policies`, "no-agpl"},
		{"storage policy tier", `SELECT t.name FROM storage_policies p JOIN storage_tiers t ON t.id = p.target_tier_id`, "hot"},
		{"attestation trust", `SELECT count(*)::text FROM repository_attestation_trust`, "1"},
		{"Dependency-Track override without key", `SELECT api_key || ':' || enabled::text FROM repository_dependency_track`, ":false"},
		{"AI model", `SELECT value FROM system_settings WHERE key = 'ai.model'`, "m1"},
		{"no secrets", `SELECT count(*)::text FROM system_settings WHERE value = 'very-secret'`, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dst.one(t, tc.query); got != tc.want {
				t.Errorf("%s = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}

func checkRestoredBundle(t *testing.T, dst policyDB) {
	t.Helper()

	ctx := context.Background()

	b, err := dst.GetReleaseBundle(ctx, "rel", "1")
	must(t, err)

	if b.GPGSignature == nil || *b.GPGSignature != "signature" || b.GPGKeyID == nil || b.SignedManifest == nil {
		t.Fatalf("bundle signature not kept: %+v", b)
	}

	items, err := dst.ListBundleItems(ctx, b.ID)
	must(t, err)

	if !bundlemanifest.Matches([]byte(*b.SignedManifest), b, items) {
		t.Errorf("the signed manifest does not match the restored items: %s", *b.SignedManifest)
	}

	edited := *items[0]
	edited.ArtifactPath = "another/file"

	if bundlemanifest.Matches([]byte(*b.SignedManifest), b, []*models.ReleaseBundleItem{&edited}) {
		t.Error("the signed manifest matches an edited item")
	}

	if want := dst.one(t, `SELECT id::text FROM package_files`); len(items) != 1 || items[0].ArtifactPath != want {
		t.Errorf("bundle items = %+v, want the restored file id %s", items, want)
	}
}
