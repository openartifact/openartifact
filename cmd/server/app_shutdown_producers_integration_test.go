// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

import (
	"bytes"
	"net/http"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

// What an optional service (federation pull among them) reports while it is
// being stopped is still regenerated: they stop before the metadata workers.
func TestShutdownRegeneratesWhatStoppingServicesReport(t *testing.T) {
	s := newHostnameServer(t)

	org := systemOrg
	repo := &models.Repository{Name: "mvn", Format: "maven", RepoType: "hosted", ProjectID: &org}

	if err := s.a.db.CreateRepository(t.Context(), repo); err != nil {
		t.Fatal(err)
	}

	admin, err := s.a.db.GetUserByUsername(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}

	token, _, err := auth.CreateToken(t.Context(), s.a.db, auth.TokenKindAccess, "upload", admin.ID, []string{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut,
		"http://"+s.addr+"/repos/maven/mvn/com/acme/lib/1.0/lib-1.0.jar", bytes.NewReader([]byte("jar")))
	if err != nil {
		t.Fatal(err)
	}

	req.SetBasicAuth("admin", token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload = %d", resp.StatusCode)
	}

	generated := func() bool {
		md, err := s.a.db.GetRepoMetadataByPath(t.Context(), repo.ID, "com/acme/lib/maven-metadata.xml")
		if err != nil {
			t.Fatal(err)
		}

		return md != nil
	}

	for deadline := time.Now().Add(30 * time.Second); !generated(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the upload's maven-metadata.xml was never generated")
		}
	}

	s.a.extraStops = append(s.a.extraStops, func() {
		if _, err := s.a.db.GetDB().
			ExecContext(t.Context(), `DELETE FROM repository_metadata WHERE repository_id = $1`, repo.ID); err != nil {
			t.Error(err)
		}

		s.a.workers.maven.NotifyStale(repo.ID, "com.acme", "lib")
	})
	s.a.stopWorkers()

	if !generated() {
		t.Error("the change reported during shutdown was dropped")
	}
}
