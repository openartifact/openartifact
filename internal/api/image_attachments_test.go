// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/imageinfo"
)

// The attachments of a multi-platform image as docker buildx pushes it (an
// attestation manifest per platform, listed in the index), with a signed
// provenance and a VEX document of its own; and those of one platform, asked
// for by its own digest.
func TestGetImageAttachments(t *testing.T) {
	const (
		slsa = "https://slsa.dev/provenance/v1"
		spdx = "https://spdx.dev/Document"
		vex  = "application/vnd.openvex+json"
	)

	index, amd, build, gone := testDigest("a"), testDigest("b"), testDigest("c"), testDigest("d")
	sbomDoc, provDoc, vexDoc := testDigest("1"), testDigest("2"), testDigest("3")
	signedDoc, otherDoc := testDigest("4"), testDigest("5")
	statement := func(digest, predicate string) string {
		return `{"mediaType":"application/vnd.in-toto+json","digest":"` + digest + `","annotations":{"in-toto.io/predicate-type":"` + predicate + `"}}`
	}
	attestation := func(digest string) string {
		return `{"digest":"` + digest + `","platform":{"os":"unknown","architecture":"unknown"},"annotations":{
			"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` + amd + `"}}`
	}

	db := imageContent{
		repo: &models.Repository{ID: "r", Name: "images", Format: "docker", RepoType: "hosted"},
		data: map[string]string{
			index: `{"manifests":[{"digest":"` + amd + `","platform":{"os":"linux","architecture":"amd64"}},` +
				attestation(build) + `,` + attestation(gone) + `]}`,
			build: `{"artifactType":"application/vnd.docker.attestation.manifest.v1+json","layers":[` + statement(
				sbomDoc,
				spdx,
			) + `,` + statement(
				provDoc,
				slsa,
			) + `]}`,
			provDoc: `{"predicateType":"` + slsa + `","predicate":{"runDetails":{"builder":{"id":"ci"},"metadata":{
				"buildkit_metadata":{"vcs":{"source":"https://user:token@git.example.com/app.git","revision":"abc"}}}}}}`,
			amd:       `{"config":{"digest":"` + testDigest("9") + `"},"layers":[{"digest":"` + testDigest("8") + `","size":1}]}`,
			vexDoc:    `{"artifactType":"` + vex + `","layers":[]}`,
			otherDoc:  `{"artifactType":"application/vnd.example","layers":[]}`,
			signedDoc: `{"artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`,
		},
		referrers: map[string][]*models.DockerManifest{
			index: {{ID: "vex", Digest: vexDoc}, {ID: "signed", Digest: signedDoc}},
			// Newer buildx also gives its attestation manifest a subject: it is listed once.
			amd: {{ID: "build", Digest: build}, {ID: "other", Digest: otherDoc}},
		},
		signed: signedAttachments{
			rows: map[string][]*models.OCIAttestation{index: {{
				ManifestID: "signed", AttestationDigest: signedDoc, SubjectDigest: index,
				Kind: "attestation", PredicateType: slsa, Verified: true,
			}}},
			predicate: `{"buildDefinition":{"buildType":"signed"}}`,
		},
	}

	for _, tt := range []struct {
		name, digest string
		want         []string
	}{
		{"the index", index, []string{
			"sbom linux/amd64 " + spdx,
			"provenance linux/amd64 " + slsa + " https://git.example.com/app.git@abc",
			"provenance  " + slsa + " verified @signed",
			"vex  " + vex,
			"attestation linux/amd64 application/vnd.example",
		}},
		{"one platform", amd, []string{
			"sbom  " + spdx,
			"provenance  " + slsa + " https://git.example.com/app.git@abc",
			"attestation  application/vnd.example",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if lines := attachmentLines(t, db, tt.digest); !slices.Equal(lines, tt.want) {
				t.Errorf("attachments =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// attachmentLines describes each attachment of an image in a line.
func attachmentLines(t *testing.T, db imageContent, digest string) []string {
	t.Helper()

	w := serveImageOf(t, db, imagePackages{}, false, digest)

	var got struct {
		Attachments []imageinfo.Attachment `json:"attachments"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s (%v)", w.Code, w.Body, err)
	}

	lines := make([]string, 0, len(got.Attachments))

	for _, a := range got.Attachments {
		line := strings.Join([]string{a.Kind, a.Platform, a.PredicateType}, " ")
		if a.Verified && a.Signed {
			line += " verified"
		}

		if a.Provenance != nil {
			line += " " + a.Provenance.Source + "@" + a.Provenance.Revision + a.Provenance.BuildType
		}

		lines = append(lines, line)
	}

	return lines
}
