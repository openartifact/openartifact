// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/openartifact/openartifact/internal/attestation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/imageinfo"
)

const (
	// maxStatementBytes bounds the provenance read to summarize it; a larger one
	// is listed without its details.
	maxStatementBytes = 4 << 20
	// maxImageAttachments bounds the attachments listed for one image.
	maxImageAttachments = 200
)

// imageAttestations is the index of the signed attachments of images.
type imageAttestations interface {
	List(ctx context.Context, repoID, subject string, image *string) ([]*models.OCIAttestation, error)
	Predicate(ctx context.Context, row *models.OCIAttestation) (json.RawMessage, error)
}

// attachments lists what is attached to the image with this manifest and to its
// platforms: what the build put in the index (docker buildx build --sbom
// --provenance), what is signed, and the other manifests that refer to it.
// Content the repository does not hold, as in a proxy that has not fetched it,
// is left out.
func (h *ImagesHandler) attachments(
	ctx context.Context, repoID, digest string, manifest []byte, platforms []imageinfo.Platform,
) ([]imageinfo.Attachment, error) {
	names := map[string]string{digest: ""}
	subjects := []string{digest}

	for _, p := range platforms {
		if _, seen := names[p.Digest]; !seen {
			names[p.Digest] = p.Platform
			subjects = append(subjects, p.Digest)
		}
	}

	out, listed, err := h.buildAttachments(ctx, repoID, manifest)
	if err != nil {
		return nil, err
	}

	for _, subject := range subjects {
		if len(out) >= maxImageAttachments {
			break
		}

		found, err := h.subjectAttachments(ctx, repoID, subject, listed)
		if err != nil {
			return nil, err
		}

		out = append(out, found...)
	}

	out = out[:min(len(out), maxImageAttachments)]
	for i := range out {
		out[i].Platform = names[out[i].Subject]
	}

	return out, nil
}

// buildAttachments lists the statements of the attestation manifests in an
// index, and those manifests.
func (h *ImagesHandler) buildAttachments(
	ctx context.Context, repoID string, index []byte,
) ([]imageinfo.Attachment, map[string]bool, error) {
	out, listed := []imageinfo.Attachment{}, map[string]bool{}

	for _, ref := range imageinfo.BuildAttestations(index) {
		listed[ref.Digest] = true

		body, err := h.content(ctx, repoID, ref.Digest, maxImageManifestBytes)
		if errors.Is(err, errNoImage) {
			continue
		}

		if err != nil {
			return nil, nil, err
		}

		found, err := h.statements(ctx, repoID, ref.Subject, body)
		if err != nil {
			return nil, nil, err
		}

		out = append(out, found...)
	}

	return out, listed, nil
}

// statements lists the in-toto statements of an attestation manifest BuildKit
// made for the image subject; none for another manifest.
func (h *ImagesHandler) statements(ctx context.Context, repoID, subject string, manifest []byte) ([]imageinfo.Attachment, error) {
	var out []imageinfo.Attachment

	for _, st := range imageinfo.Statements(manifest) {
		a := imageinfo.Attachment{
			Digest: st.Digest, Subject: subject, PredicateType: st.PredicateType, Kind: imageinfo.KindOf(st.PredicateType),
		}

		if a.Kind == imageinfo.KindProvenance {
			var err error
			if a.Provenance, err = h.buildProvenance(ctx, repoID, st.Digest); err != nil {
				return nil, err
			}
		}

		out = append(out, a)
	}

	return out, nil
}

func (h *ImagesHandler) buildProvenance(ctx context.Context, repoID, digest string) (*imageinfo.Provenance, error) {
	body, err := h.content(ctx, repoID, digest, maxStatementBytes)
	if errors.Is(err, errNoImage) {
		return nil, nil //nolint:nilnil // listed without its details
	}

	if err != nil {
		return nil, err
	}

	var st struct {
		Predicate json.RawMessage `json:"predicate"`
	}

	// A document that does not decode has no predicate, and so no details.
	_ = json.Unmarshal(body, &st)

	return imageinfo.ParseProvenance(st.Predicate), nil
}

// subjectAttachments lists the signed attachments of one manifest, then the
// manifests that refer to it and are neither among those nor in listed. Of an
// attestation manifest of BuildKit it lists the statements: the image was asked
// for by the digest of its platform, without the index that lists them.
func (h *ImagesHandler) subjectAttachments(
	ctx context.Context, repoID, subject string, listed map[string]bool,
) ([]imageinfo.Attachment, error) {
	referrers, err := h.images.ListDockerReferrers(ctx, repoID, subject)
	if err != nil {
		return nil, fmt.Errorf("list referrers: %w", err)
	}

	// By manifest id.
	others, built := map[string]imageinfo.Attachment{}, map[string][]imageinfo.Attachment{}

	for _, m := range referrers {
		body, err := h.content(ctx, repoID, m.Digest, maxImageManifestBytes)
		if errors.Is(err, errNoImage) {
			continue
		}

		if err != nil {
			return nil, err
		}

		kind, declared := imageinfo.Referrer(body)
		others[m.ID] = imageinfo.Attachment{
			Digest: m.Digest, Subject: subject, Kind: kind, PredicateType: declared, CreatedAt: &m.CreatedAt,
		}

		if kind == imageinfo.KindAttestation && !listed[m.Digest] {
			if built[m.ID], err = h.statements(ctx, repoID, subject, body); err != nil {
				return nil, err
			}
		}
	}

	rows, err := h.attestations.List(ctx, repoID, subject, nil)
	if err != nil {
		return nil, err //nolint:wrapcheck // says what failed
	}

	out := make([]imageinfo.Attachment, 0, len(rows)+len(others))
	indexed := map[string]bool{}

	for _, row := range rows {
		a, err := h.signedAttachment(ctx, row, others[row.ManifestID].Kind)
		if err != nil {
			return nil, err
		}

		indexed[row.ManifestID] = true

		out = append(out, a)
	}

	for _, m := range referrers {
		o, readable := others[m.ID]
		if !readable || indexed[m.ID] || listed[m.Digest] {
			continue
		}

		if len(built[m.ID]) > 0 {
			out = append(out, built[m.ID]...)
		} else {
			out = append(out, o)
		}
	}

	return out, nil
}

// signedAttachment describes an indexed attachment; kind is what its manifest
// says it is, "" when that is unknown.
func (h *ImagesHandler) signedAttachment(
	ctx context.Context, row *models.OCIAttestation, kind string,
) (imageinfo.Attachment, error) {
	a := imageinfo.Attachment{
		Digest: row.AttestationDigest, Subject: row.SubjectDigest, Kind: row.Kind, PredicateType: row.PredicateType,
		Signed: row.Kind != models.AttestationKindSBOM, Verified: row.Verified, CreatedAt: &row.CreatedAt,
	}

	if row.Kind == models.AttestationKindAttestation {
		a.Kind = imageinfo.KindOf(row.PredicateType)
		if kind == imageinfo.KindVEX {
			a.Kind = kind // a CycloneDX VEX has the predicate type of an SBOM
		}
	}

	if a.Kind != imageinfo.KindProvenance {
		return a, nil
	}

	predicate, err := h.attestations.Predicate(ctx, row)
	if err != nil && !errors.Is(err, attestation.ErrNoStatement) {
		return a, err //nolint:wrapcheck // says what failed
	}

	a.Provenance = imageinfo.ParseProvenance(predicate)

	return a, nil
}
