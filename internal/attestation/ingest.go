// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package attestation

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/attest"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ociref"
)

// Event is a manifest that was pushed to a hosted docker repository.
type Event struct {
	RepositoryID string
	// Image is the image inside the repository ("" for the default image).
	Image string
	// Tag is the reference the manifest was pushed under; empty for a push by digest.
	Tag string
	// Digest is the manifest's digest ("sha256:<hex>").
	Digest string
	// Raw is the manifest body.
	Raw []byte
}

// attachment says how a manifest relates to its subject.
type attachment int

const (
	attachSignature attachment = iota // cosign ".sig" tag
	attachAttestation
	attachSBOM
	attachReferrer // OCI referrer holding a Sigstore bundle or a DSSE envelope
)

// Artifact types of referrers that carry a signed envelope.
func isEnvelopeArtifact(t string) bool {
	switch t {
	case mediaTypeBundle, mediaTypeDSSE, mediaTypeInToto:
		return true
	}

	return false
}

// classify finds out whether the pushed manifest is an attachment and of which subject.
func classify(ev Event, m *manifestDoc) (string, attachment, bool) {
	if subject, kind, ok := ociref.ParseCosignTag(ev.Tag); ok {
		switch kind {
		case ociref.KindSignature:
			return subject, attachSignature, true
		case ociref.KindAttestation:
			return subject, attachAttestation, true
		case ociref.KindSBOM:
			return subject, attachSBOM, true
		case ociref.KindReferrersIndex, ociref.KindSource:
			return "", 0, false
		}
	}

	if m.Subject != nil && m.Subject.Digest != "" && isEnvelopeArtifact(m.artifactType()) {
		return m.Subject.Digest, attachReferrer, true
	}

	return "", 0, false
}

// Ingest indexes and verifies the attachments of a pushed manifest. A manifest
// that is no attachment is ignored. Every envelope is judged on its own, by each
// signature over it; the first error is returned after the rest were processed.
func (s *Service) Ingest(ctx context.Context, ev Event) error {
	m, ok := parseManifest(ev.Raw)
	if !ok {
		return nil
	}

	subject, att, ok := classify(ev, &m)
	if !ok {
		return nil
	}

	_, err := s.ingestManifest(ctx, ev, &m, subject, func(descriptor) attachment { return att }, nil)

	return err
}

// candidate is one layer that may carry a signature over an envelope.
type candidate struct {
	layer descriptor
	att   attachment
}

// groupLayers collects the attachment layers of a manifest by envelope digest,
// in manifest order, keeping the digests in only unless it is nil.
func groupLayers(layers []descriptor, att func(descriptor) attachment, only map[string]bool) ([]string, map[string][]candidate) {
	var order []string

	groups := map[string][]candidate{}

	for _, l := range layers[:min(len(layers), maxSignatureLayers)] {
		a := att(l)
		if (only != nil && !only[l.Digest]) || (a != attachSBOM && !wantsLayer(a, l.MediaType)) {
			continue
		}

		if _, ok := groups[l.Digest]; !ok {
			if len(order) == maxManifestLayers {
				continue
			}

			order = append(order, l.Digest)
		}

		groups[l.Digest] = append(groups[l.Digest], candidate{layer: l, att: a})
	}

	return order, groups
}

// ingestManifest indexes the envelopes of a manifest, those in only unless it
// is nil, and returns their digests.
func (s *Service) ingestManifest(
	ctx context.Context, ev Event, m *manifestDoc, subject string, att func(descriptor) attachment, only map[string]bool,
) ([]string, error) {
	trust, err := s.trust(ctx, ev.RepositoryID)
	if err != nil {
		return nil, err
	}

	row, err := s.db.GetDockerManifest(ctx, ev.RepositoryID, ev.Image, ev.Digest)
	if err != nil {
		return nil, fmt.Errorf("look up manifest %s: %w", ev.Digest, err)
	}

	if row == nil {
		return nil, fmt.Errorf("%w: %s", errManifestMissing, ev.Digest)
	}

	order, groups := groupLayers(m.Layers, att, only)

	var errs []error

	for _, digest := range order {
		pushed := func(seen *sightings) (*models.OCIAttestation, error) {
			return s.judge(ctx, ev.RepositoryID, subject, digest, groups[digest], trust, seen)
		}
		if err := s.indexEnvelope(ctx, ev, row.ID, subject, digest, trust, pushed); err != nil {
			errs = append(errs, fmt.Errorf("layer %s: %w", digest, err))
		}
	}

	return order, errors.Join(errs...)
}

var (
	errConcurrentIngest   = errors.New("attestation: concurrent ingests kept replacing the stored result")
	errManifestUnreadable = errors.New("attestation: the stored manifest is unreadable")
)

// maxUpsertAttempts bounds how often an envelope is judged again because a
// concurrent ingest stored a verified result of another manifest.
const maxUpsertAttempts = 3

// indexEnvelope judges the signatures over one envelope that the pushed manifest
// carries and stores the result. When none verifies, those of the other
// manifests known to carry it are judged too, the row's own first: a signature
// that still verifies counts. On a row without recorded signature times its
// manifest is judged in any case, which records them before the row can move.
//
// What cannot be read does not verify: that result is stored, and the read
// errors are returned after it.
func (s *Service) indexEnvelope(
	ctx context.Context, ev Event, manifestID, subject, digest string, trust *Trust, judgePushed judgement,
) error {
	seen := &sightings{now: s.now()}

	for range maxUpsertAttempts {
		state, err := s.db.GetOCIAttestationState(ctx, ev.RepositoryID, ev.Image, subject, digest)
		if err != nil {
			return fmt.Errorf("look up indexed attachment: %w", err)
		}

		// Only the times judged against this state are stored.
		seen.state, seen.seen = state, map[string]time.Time{}

		rec, readErr := judgePushed(seen)
		// An unreadable envelope adds no row; it only withdraws a stored verdict.
		if rec == nil || (state == nil && readErr != nil) {
			return readErr
		}

		rec.ManifestID = manifestID
		replaces := []string{manifestID}

		if state != nil {
			replaces = append(replaces, state.ManifestID)

			var carrierErr error

			rec, carrierErr = s.judgeCarriers(ctx, ev.RepositoryID, subject, digest, rec, trust, seen)
			readErr = errors.Join(readErr, carrierErr)
		}

		rec.RepositoryID, rec.Image, rec.SubjectDigest = ev.RepositoryID, ev.Image, subject
		rec.AttestationDigest = digest
		rec.PayloadBlob = strings.TrimPrefix(digest, "sha256:")
		rec.SignatureSeen = seen.seen

		if err := s.db.UpsertOCIAttestation(ctx, rec, replaces); err != nil {
			return errors.Join(readErr, fmt.Errorf("store attestation: %w", err))
		}

		if rec.ID != "" {
			return readErr
		}
	}

	return errConcurrentIngest
}

// judgement judges what one manifest carries of an envelope. It returns nil when
// there is nothing to store, and an unverified result beside a read error.
type judgement func(*sightings) (*models.OCIAttestation, error)

// judgeCarriers returns rec, the judgement of the pushed manifest, or when that
// does not verify the first verified one of the other carriers of the envelope.
// A carrier that cannot be read is reported and passed over. While the row's
// manifest holds signature times that are not recorded yet and cannot be read,
// the verdict is stored without times and without moving the row away from it.
func (s *Service) judgeCarriers(
	ctx context.Context, repoID, subject, digest string, rec *models.OCIAttestation, trust *Trust, seen *sightings,
) (*models.OCIAttestation, error) {
	state, pushed := seen.state, rec.ManifestID
	current := models.OCIAttestationCarrier{ManifestID: state.ManifestID, ManifestDigest: state.ManifestDigest}
	legacy := state.SignatureSeen == nil
	unresolved := legacy && seen.lost

	var errs []error

	for i, c := range append([]models.OCIAttestationCarrier{current}, state.Others...) {
		record := i == 0 && legacy
		skip := i == 0 && state.Trashed

		if c.ManifestID == pushed || (!record && (rec.Verified || skip)) {
			continue
		}

		prev, err := s.judgeCarrier(ctx, repoID, c.ManifestDigest, subject, digest, trust, seen)
		if err != nil {
			errs = append(errs, err)

			unresolved = unresolved || record

			continue
		}

		if !rec.Verified && !skip && prev != nil && prev.Verified {
			prev.ManifestID, rec = c.ManifestID, prev
		}
	}

	if unresolved {
		rec.ManifestID, seen.seen = current.ManifestID, nil
	}

	return rec, errors.Join(errs...)
}

// judgeCarrier judges the signatures over the envelope that a stored manifest
// carries.
func (s *Service) judgeCarrier(
	ctx context.Context, repoID, manifestDigest, subject, digest string, trust *Trust, seen *sightings,
) (*models.OCIAttestation, error) {
	raw, err := s.manifestBody(ctx, repoID, manifestDigest)
	if err != nil {
		return nil, err
	}

	m, ok := parseManifest(raw)
	if !ok {
		return nil, nil //nolint:nilnil // nothing to judge
	}

	_, groups := groupLayers(m.Layers, layerAttachment, map[string]bool{digest: true})

	return s.judge(ctx, repoID, subject, digest, groups[digest], trust, seen)
}

// layerAttachment tells what a layer of a stored attachment manifest holds.
func layerAttachment(l descriptor) attachment {
	switch {
	case l.MediaType == mediaTypeSimpleSign:
		return attachSignature
	case isEnvelopeArtifact(l.MediaType):
		return attachAttestation
	default:
		return attachSBOM
	}
}

// judge decides what the layers of one envelope are and whether any verifies:
// the first that does wins, else the first. It returns nil when none holds an
// attachment, and an unverified result with the error when the envelope cannot
// be read.
func (s *Service) judge(
	ctx context.Context, repoID, subject, digest string, cands []candidate, trust *Trust, seen *sightings,
) (*models.OCIAttestation, error) {
	var (
		best    *models.OCIAttestation
		blob    []byte
		loaded  bool
		loadErr error
	)

	for _, c := range cands {
		var rec *models.OCIAttestation

		if c.att == attachSBOM {
			rec = sbomRecord(c.layer)
		} else {
			if !loaded {
				blob, loadErr = s.readStored(ctx, repoID, digest)
				loaded = true
			}

			switch {
			case errors.Is(loadErr, errTooLarge):
				rec = &models.OCIAttestation{Kind: kindOf(c.att), VerifyError: errTooLarge.Error()}
			case loadErr != nil:
				rec = &models.OCIAttestation{Kind: kindOf(c.att), VerifyError: "the attachment could not be read"}
			case c.att == attachSignature:
				rec = s.judgeSignature(blob, subject, c.layer, trust, seen)
			default:
				rec = s.judgeEnvelope(blob, subject, c.layer, trust, seen)
			}
		}

		if rec != nil && (best == nil || (rec.Verified && !best.Verified)) {
			best = rec
		}
	}

	if errors.Is(loadErr, errTooLarge) {
		loadErr = nil
	}

	return best, loadErr
}

func kindOf(att attachment) string {
	switch att {
	case attachSignature:
		return models.AttestationKindSignature
	case attachSBOM:
		return models.AttestationKindSBOM
	default:
		return models.AttestationKindAttestation
	}
}

// wantsLayer reports whether a layer of the media type can hold the attachment.
func wantsLayer(att attachment, mediaType string) bool {
	if att == attachSignature {
		return mediaType == mediaTypeSimpleSign
	}

	return isEnvelopeArtifact(mediaType)
}

// sightings gives the time each signature over one envelope is judged at.
type sightings struct {
	state *models.OCIAttestationState // nil when the envelope is not indexed
	now   time.Time
	seen  map[string]time.Time // keyless signatures recorded by this judgement
	lost  bool                 // the row's manifest is known to be unreadable
}

// at is when the signature was first seen, so that re-pushing a manifest or
// re-verifying later does not fail short-lived certificates, and now for a new
// one. A row indexed before signatures were recorded gives its creation time to
// the certificates that were valid then.
func (g *sightings) at(signature string, leaf *x509.Certificate) time.Time {
	if leaf == nil {
		return g.now
	}

	h := sha256.New()
	h.Write([]byte(signature))
	h.Write([]byte{0})
	h.Write(leaf.Raw)
	key := hex.EncodeToString(h.Sum(nil))

	at := g.now

	if g.state != nil {
		if t, ok := g.state.SignatureSeen[key]; ok {
			return t
		}

		created := g.state.CreatedAt
		if g.state.SignatureSeen == nil && !created.Before(leaf.NotBefore) && !created.After(leaf.NotAfter) {
			at = created
		}
	}

	g.seen[key] = at

	return at
}

// sbomRecord indexes a "cosign attach sbom" layer. These SBOMs carry no signature.
func sbomRecord(l descriptor) *models.OCIAttestation {
	var predicate string

	switch mt := strings.ToLower(l.MediaType); {
	case strings.Contains(mt, "spdx"):
		predicate = attest.PredicateSPDX
	case strings.Contains(mt, "cyclonedx"):
		predicate = attest.PredicateCycloneDX
	default:
		return nil
	}

	return &models.OCIAttestation{
		Kind:          models.AttestationKindSBOM,
		PredicateType: predicate,
		VerifyError:   "unsigned SBOM (cosign attach sbom)",
	}
}

// judgeSignature verifies a cosign signature layer: the simple signing payload
// must be about the subject and the annotated signature must verify over it.
func (s *Service) judgeSignature(payload []byte, subject string, l descriptor, trust *Trust, seen *sightings) *models.OCIAttestation {
	rec := &models.OCIAttestation{Kind: models.AttestationKindSignature, PredicateType: PredicateSimpleSigning}

	var ss simpleSigning
	if err := json.Unmarshal(payload, &ss); err != nil {
		rec.VerifyError = "the signature payload is not a cosign simple signing document"
		return rec
	}

	sig, err := attest.DecodeBase64(l.Annotations[annotationSignature])
	if err != nil {
		rec.VerifyError = "the layer has no " + annotationSignature + " annotation"
		return rec
	}

	mat := annotationMaterial(l.Annotations)
	out := s.verifier.VerifyBlob(trust, payload, sig, mat, seen.at(l.Annotations[annotationSignature], mat.Leaf))

	if out.Verified && ss.Critical.Image.Digest != subject {
		out.Verified, out.Reason = false, errSubjectDig.Error()
	}

	apply(rec, out)

	return rec
}

// judgeEnvelope verifies a DSSE envelope or a Sigstore bundle layer.
func (s *Service) judgeEnvelope(blob []byte, subject string, l descriptor, trust *Trust, seen *sightings) *models.OCIAttestation {
	dec := decodeAttestationBlob(blob, l.MediaType, l.Annotations)
	rec := &models.OCIAttestation{Kind: dec.kind(), PredicateType: dec.predicate(l.Annotations)}

	if dec.env == nil || dec.st == nil {
		rec.VerifyError = dec.problem
		return rec
	}

	var sigs strings.Builder
	for _, sig := range dec.env.Signatures {
		sigs.WriteString(sig.Sig)
	}

	out := s.verifier.VerifyEnvelope(trust, dec.env, dec.mat, seen.at(sigs.String(), dec.mat.Leaf))

	if out.Verified && !covers(dec.st, subject) {
		out.Verified, out.Reason = false, errSubjectDig.Error()
	}

	apply(rec, out)

	return rec
}

func apply(rec *models.OCIAttestation, out Outcome) {
	rec.Verified, rec.SignerIdentity, rec.Issuer, rec.VerifyError = out.Verified, out.Signer, out.Issuer, out.Reason
}

// covers reports whether the statement names the sha256 digest subject.
func covers(st *attest.Statement, subject string) bool {
	want, ok := strings.CutPrefix(subject, "sha256:")
	if !ok {
		return false
	}

	for _, sub := range st.Subject {
		if strings.EqualFold(sub.Digest["sha256"], want) {
			return true
		}
	}

	return false
}

// decoded is a layer read as an envelope.
type decoded struct {
	env *attest.Envelope // nil for an unsigned statement or a bundle without envelope
	st  *attest.Statement
	mat Material
	sig bool // a bundle with a message signature: a signature, not an attestation
	// problem says why the layer cannot be verified.
	problem string
}

func (d *decoded) kind() string {
	if d.sig {
		return models.AttestationKindSignature
	}

	return models.AttestationKindAttestation
}

func (d *decoded) predicate(ann map[string]string) string {
	switch {
	case d.st != nil && d.st.PredicateType != "":
		return d.st.PredicateType
	case d.sig:
		return PredicateSimpleSigning
	default:
		return ann[annotationPredicate]
	}
}

// decodeAttestationBlob reads an envelope layer: a Sigstore bundle, a DSSE
// envelope (whose certificate, if any, rides in the layer annotations), or an
// unsigned in-toto statement.
func decodeAttestationBlob(blob []byte, mediaType string, ann map[string]string) *decoded {
	d := &decoded{}

	var b bundleDoc
	if json.Unmarshal(blob, &b) == nil && (mediaType == mediaTypeBundle || b.DSSEEnvelope != nil || len(b.MessageSignature) > 0) {
		return d.fromBundle(&b)
	}

	var env attest.Envelope
	if err := json.Unmarshal(blob, &env); err != nil {
		d.problem = "the layer is not a DSSE envelope"
		return d
	}

	if env.Payload == "" {
		return d.fromStatement(blob)
	}

	d.env, d.mat = &env, annotationMaterial(ann)
	d.decodeStatement()

	return d
}

func (d *decoded) fromBundle(b *bundleDoc) *decoded {
	if b.DSSEEnvelope == nil {
		d.sig = true
		d.problem = "message signature bundles are not verified"

		return d
	}

	d.env, d.mat = b.DSSEEnvelope, b.material()
	d.decodeStatement()

	return d
}

func (d *decoded) fromStatement(blob []byte) *decoded {
	var st attest.Statement
	if json.Unmarshal(blob, &st) != nil || st.PredicateType == "" {
		d.problem = "the layer is neither a DSSE envelope nor an in-toto statement"
		return d
	}

	d.st = &st
	d.problem = "unsigned in-toto statement"

	return d
}

// decodeStatement reads the in-toto statement out of the envelope.
func (d *decoded) decodeStatement() {
	if d.env.PayloadType != attest.PayloadType {
		d.problem = "the envelope payload type is " + d.env.PayloadType + ", not an in-toto statement"
		return
	}

	payload, err := attest.DecodeBase64(d.env.Payload)
	if err != nil {
		d.problem = "the envelope payload is not base64"
		return
	}

	var st attest.Statement
	if err := json.Unmarshal(payload, &st); err != nil {
		d.problem = "the envelope payload is not an in-toto statement"
		return
	}

	d.st = &st
}

// IngestSubject re-reads the attachments of a subject digest of an image (its
// cosign tags and its referrers) and indexes and verifies them again. It
// rebuilds the index after the manifests were restored and applies a changed
// trust configuration. It returns how many manifests it processed.
func (s *Service) IngestSubject(ctx context.Context, repoID, image, subject string) (int, error) {
	var (
		n    int
		errs []error
		done = map[string]map[string]bool{} // manifest digest -> judged envelopes
	)

	process := func(digest, tag string) {
		raw, err := s.manifestBody(ctx, repoID, digest)
		if err != nil {
			errs = append(errs, err)
			return
		}

		n++

		m, ok := parseManifest(raw)
		if !ok {
			return
		}

		ev := Event{RepositoryID: repoID, Image: image, Tag: tag, Digest: digest, Raw: raw}

		_, att, ok := classify(ev, &m)
		if !ok {
			return
		}

		judged, err := s.ingestManifest(ctx, ev, &m, subject, func(descriptor) attachment { return att }, nil)
		if err != nil {
			errs = append(errs, err)
		}

		if done[digest] == nil {
			done[digest] = map[string]bool{}
		}

		for _, envelope := range judged {
			done[digest][envelope] = true
		}
	}

	for _, kind := range []ociref.Kind{ociref.KindSignature, ociref.KindAttestation, ociref.KindSBOM} {
		tag := ociref.CosignTag(subject, kind)
		if tag == "" {
			return 0, fmt.Errorf("%w: %q is not a sha256 digest", ErrInvalidSubject, subject)
		}

		t, err := s.db.GetDockerTag(ctx, repoID, image, tag)
		if err != nil {
			errs = append(errs, fmt.Errorf("look up tag %s: %w", tag, err))
			continue
		}

		if t != nil {
			process(t.ManifestDigest, tag)
		}
	}

	refs, err := s.db.ListDockerManifestsBySubject(ctx, repoID, image, subject)
	if err != nil {
		errs = append(errs, fmt.Errorf("list referrers: %w", err))
	}

	for _, r := range refs {
		process(r.Digest, "")
	}

	carriers, err := s.reingestCarriers(ctx, repoID, image, subject, done)
	if err != nil {
		errs = append(errs, err)
	}

	return n + carriers, errors.Join(errs...)
}

// reingestCarriers judges again the rows that no tag or referrer listing led to (a replaced cosign tag), so that a changed trust
// configuration reaches them. done holds the envelopes already judged per
// manifest.
func (s *Service) reingestCarriers(ctx context.Context, repoID, image, subject string, done map[string]map[string]bool) (int, error) {
	rows, err := s.db.ListOCIAttestations(ctx, repoID, subject, &image)
	if err != nil {
		return 0, fmt.Errorf("list attestations: %w", err)
	}

	var (
		errs  []error
		order []string
		only  = map[string]map[string]bool{} // manifest digest -> envelope digests
		sboms = map[string]bool{}            // envelope digests indexed as SBOM
		// The rows and the id of each carrier, by manifest digest.
		indexed = map[string][]*models.OCIAttestation{}
		ids     = map[string]string{}
	)

	for _, r := range rows {
		state, err := s.db.GetOCIAttestationState(ctx, repoID, image, subject, r.AttestationDigest)
		if err != nil {
			errs = append(errs, fmt.Errorf("look up indexed attachment: %w", err))
			continue
		}

		if state == nil || done[state.ManifestDigest][r.AttestationDigest] {
			continue
		}

		if only[state.ManifestDigest] == nil {
			only[state.ManifestDigest] = map[string]bool{}
			order = append(order, state.ManifestDigest)
		}

		only[state.ManifestDigest][r.AttestationDigest] = true
		sboms[r.AttestationDigest] = r.Kind == models.AttestationKindSBOM
		ids[state.ManifestDigest] = state.ManifestID
		indexed[state.ManifestDigest] = append(indexed[state.ManifestDigest], r)
	}

	for _, digest := range order {
		raw, err := s.manifestBody(ctx, repoID, digest)
		m, ok := parseManifest(raw)
		if err == nil && !ok {
			err = fmt.Errorf("%w: %s", errManifestUnreadable, digest)
		}

		if err != nil {
			errs = append(errs, err)

			for _, r := range indexed[digest] {
				if err := s.judgeWithout(ctx, ids[digest], r); err != nil {
					errs = append(errs, fmt.Errorf("layer %s: %w", r.AttestationDigest, err))
				}
			}

			continue
		}

		ev := Event{RepositoryID: repoID, Image: image, Digest: digest, Raw: raw}
		// Each layer by what it holds: the manifest may carry layers of other
		// kinds than the indexed ones.
		att := func(l descriptor) attachment {
			if sboms[l.Digest] {
				return attachSBOM
			}

			return layerAttachment(l)
		}

		if _, err := s.ingestManifest(ctx, ev, &m, subject, att, only[digest]); err != nil {
			errs = append(errs, err)
		}
	}

	return len(order), errors.Join(errs...)
}

// judgeWithout judges a row again when the manifest it points to cannot be
// read: only another carrier of the envelope can make or keep it verified. A row
// that was not verified keeps its reason when none does.
func (s *Service) judgeWithout(ctx context.Context, manifestID string, r *models.OCIAttestation) error {
	trust, err := s.trust(ctx, r.RepositoryID)
	if err != nil {
		return err
	}

	lost := func(seen *sightings) (*models.OCIAttestation, error) {
		seen.lost = true

		rec := &models.OCIAttestation{
			Kind: r.Kind, PredicateType: r.PredicateType,
			VerifyError: "the manifest that carries the attachment could not be read",
		}
		if !r.Verified && r.VerifyError != "" {
			rec.SignerIdentity, rec.Issuer, rec.VerifyError = r.SignerIdentity, r.Issuer, r.VerifyError
		}

		return rec, nil
	}

	ev := Event{RepositoryID: r.RepositoryID, Image: r.Image}

	return s.indexEnvelope(ctx, ev, manifestID, r.SubjectDigest, r.AttestationDigest, trust, lost)
}

// manifestBody reads a stored manifest: manifests are kept under the hex of their digest.
func (s *Service) manifestBody(ctx context.Context, repoID, digest string) ([]byte, error) {
	key := strings.TrimPrefix(digest, "sha256:")
	if _, err := hex.DecodeString(key); err != nil {
		return nil, fmt.Errorf("manifest digest %q: %w", digest, err)
	}

	body, err := s.readBlobKey(ctx, key, 0)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s of %s: %w", digest, repoID, err)
	}

	return body, nil
}

// Reverify judges the indexed attachments again against the current trust
// configuration: of one subject digest, or, with an empty subject, of the whole
// repository. image, when not nil, narrows either to one image (the default image
// has an empty name); with a subject it also re-indexes one whose rows are gone. It returns the number of manifests processed.
func (s *Service) Reverify(ctx context.Context, repoID, subject string, image *string) (int, error) {
	if subject != "" {
		return s.reverifySubject(ctx, repoID, subject, image)
	}

	var (
		total int
		after = "00000000-0000-0000-0000-000000000000"
		seen  = map[[2]string]bool{}
	)

	for {
		rows, err := s.db.ListOCIAttestationsPage(ctx, repoID, after, reverifyPage)
		if err != nil {
			return total, fmt.Errorf("list attestations: %w", err)
		}

		for _, r := range rows {
			key := [2]string{r.Image, r.SubjectDigest}
			if seen[key] || (image != nil && r.Image != *image) {
				continue
			}

			seen[key] = true

			n, err := s.IngestSubject(ctx, repoID, r.Image, r.SubjectDigest)
			total += n

			if err != nil {
				s.log.Warnw("attestation: reverify subject", "repo_id", repoID, "subject", r.SubjectDigest, "error", err)
			}
		}

		if len(rows) < reverifyPage {
			return total, nil
		}

		after = rows[len(rows)-1].ID
	}
}

func (s *Service) reverifySubject(ctx context.Context, repoID, subject string, image *string) (int, error) {
	images := map[string]bool{}

	if image != nil {
		images[*image] = true
	} else {
		rows, err := s.List(ctx, repoID, subject, nil)
		if err != nil {
			return 0, err
		}

		images[""] = true
		for _, r := range rows {
			images[r.Image] = true
		}
	}

	var (
		total int
		errs  []error
	)

	for img := range images {
		n, err := s.IngestSubject(ctx, repoID, img, subject)
		total += n

		if err != nil {
			errs = append(errs, err)
		}
	}

	return total, errors.Join(errs...)
}
