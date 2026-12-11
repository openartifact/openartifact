// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// TestAttestationTlogColumns stores the transparency log result of an attachment,
// reads it back through every listing, and checks that the provenance lookup
// only counts rows whose inclusion proof verified when the log is required.
func TestAttestationTlogColumns(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "att-tlog", "docker")

	subject := "sha256:" + strings.Repeat("a", 64)
	manifest := seedManifest(s, "app", "sha256:"+strings.Repeat("b", 64), false)
	predicate := "https://slsa.dev/provenance/v1"

	integrated := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	index := int64(100000000)

	row := func(digest, status string, verified bool, idx *int64, at *time.Time) *models.OCIAttestation {
		return &models.OCIAttestation{
			RepositoryID: s.repo, Image: "app", SubjectDigest: subject, AttestationDigest: "sha256:" + strings.Repeat(digest, 64),
			ManifestID: manifest, PredicateType: predicate, Kind: models.AttestationKindAttestation, Verified: verified,
			TlogStatus: status, TlogLogIndex: idx, TlogIntegratedAt: at,
		}
	}

	has := func(requireTlog bool) bool {
		t.Helper()

		ok, err := pg.HasVerifiedOCIAttestation(ctx, s.repo, subject, []string{predicate}, requireTlog)
		if err != nil {
			t.Fatalf("HasVerifiedOCIAttestation: %v", err)
		}

		return ok
	}

	if has(false) || has(true) {
		t.Fatal("an image without attachments has verified provenance")
	}

	// Verified, but its log entry was never checked: counts only when the log is not required.
	unchecked := row("c", "", true, nil, nil)
	if err := pg.UpsertOCIAttestation(ctx, unchecked); err != nil {
		t.Fatal(err)
	}

	// Not verified, with a good log entry: never counts.
	rejected := row("d", models.TlogVerified, false, &index, &integrated)
	if err := pg.UpsertOCIAttestation(ctx, rejected); err != nil {
		t.Fatal(err)
	}

	if !has(false) || has(true) {
		t.Fatalf("unchecked log: has(false) = %v, has(true) = %v, want true, false", has(false), has(true))
	}

	timestamp := row("e", models.TlogSignedTimestamp, true, &index, &integrated)
	if err := pg.UpsertOCIAttestation(ctx, timestamp); err != nil {
		t.Fatal(err)
	}

	if has(true) {
		t.Fatal("a signed timestamp without an inclusion proof satisfies the required log")
	}

	logged := row("f", models.TlogVerified, true, &index, &integrated)
	if err := pg.UpsertOCIAttestation(ctx, logged); err != nil {
		t.Fatal(err)
	}

	if !has(true) {
		t.Fatal("a verified inclusion proof does not satisfy the required log")
	}

	checkTlogRoundTrip(t, pg, s.repo, subject, logged, unchecked, index, integrated)
}

func checkTlogRoundTrip(
	t *testing.T, pg *PostgresDB, repo, subject string, logged, unchecked *models.OCIAttestation, index int64, integrated time.Time,
) {
	t.Helper()

	ctx := context.Background()
	manifest, predicate := unchecked.ManifestID, unchecked.PredicateType

	got, err := pg.ListOCIAttestations(ctx, repo, subject, "app")
	if err != nil || len(got) != 4 {
		t.Fatalf("ListOCIAttestations = %d rows, %v", len(got), err)
	}

	byDigest := map[string]*models.OCIAttestation{}
	for _, a := range got {
		byDigest[a.AttestationDigest] = a
	}

	a := byDigest[logged.AttestationDigest]
	if a.TlogStatus != models.TlogVerified || a.TlogLogIndex == nil || *a.TlogLogIndex != index ||
		a.TlogIntegratedAt == nil || !a.TlogIntegratedAt.Equal(integrated) {
		t.Fatalf("logged row = %+v", a)
	}

	if u := byDigest[unchecked.AttestationDigest]; u.TlogStatus != "" || u.TlogLogIndex != nil || u.TlogIntegratedAt != nil {
		t.Fatalf("unchecked row = %+v", u)
	}

	// Verifying the same envelope again replaces the log result and keeps the row.
	again := &models.OCIAttestation{
		RepositoryID: repo, Image: "app", SubjectDigest: subject, AttestationDigest: unchecked.AttestationDigest,
		ManifestID: manifest, PredicateType: predicate, Kind: models.AttestationKindAttestation, Verified: true,
		TlogStatus: models.TlogMissing,
	}
	if err := pg.UpsertOCIAttestation(ctx, again); err != nil {
		t.Fatal(err)
	}

	if again.ID != unchecked.ID {
		t.Fatalf("upsert made a new row: %s, want %s", again.ID, unchecked.ID)
	}

	page, err := pg.ListOCIAttestationsPage(ctx, repo, "00000000-0000-0000-0000-000000000000", 10)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range page {
		if p.ID == unchecked.ID && p.TlogStatus != models.TlogMissing {
			t.Fatalf("status after the second upsert = %q", p.TlogStatus)
		}
	}
}
