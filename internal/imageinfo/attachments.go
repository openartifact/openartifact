// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/imagesbom"
)

// Kinds of Attachment.Kind.
const (
	KindSBOM        = "sbom"
	KindProvenance  = "provenance"
	KindVEX         = "vex"
	KindSignature   = "signature"
	KindAttestation = "attestation"
)

const (
	// BuildKit lists the attestations of an image beside it in the index, as a
	// manifest with these annotations whose layers are in-toto statements.
	annotationReferenceType   = "vnd.docker.reference.type"
	annotationReferenceDigest = "vnd.docker.reference.digest"
	referenceTypeAttestation  = "attestation-manifest"
	annotationInToto          = "in-toto.io/predicate-type"

	annotationBundlePredicate = "dev.sigstore.bundle.predicateType"
	// annotationOwnKind marks what OpenArtifact attached itself: "sbom" or "vex".
	annotationOwnKind = "dev.openartifact.attestation.kind"

	slsaProvenance = "https://slsa.dev/provenance/"
	openVEX        = "https://openvex.dev/ns"

	// maxListed bounds the attestation manifests read of one index, and the
	// statements read of one attestation manifest.
	maxListed = 32
)

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Attachment is a document attached to an image: an SBOM, the provenance of its
// build, a VEX document, a signature or another attestation.
type Attachment struct {
	// Digest names the document, or the manifest that carries it.
	Digest string `json:"digest"`
	// Subject is the image it is about: the one asked for, or one of its platforms.
	Subject string `json:"subject"`
	// Platform is the platform of Subject, "" for the image asked for.
	Platform      string `json:"platform"`
	Kind          string `json:"kind"`
	PredicateType string `json:"predicate_type"`
	// Signed is false for a document nobody signed; Verified then is too.
	Signed     bool        `json:"signed"`
	Verified   bool        `json:"verified"`
	CreatedAt  *time.Time  `json:"created_at"`
	Provenance *Provenance `json:"provenance"`
}

// Provenance is what an SLSA provenance says of a build; a field it leaves out is empty.
type Provenance struct {
	Builder   string `json:"builder"`
	BuildType string `json:"build_type"`
	// Source is the repository the image was built from, Revision its commit.
	Source     string     `json:"source"`
	Revision   string     `json:"revision"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// Reference is a manifest or blob about an image.
type Reference struct {
	Digest string
	// Subject is the image, of an attestation manifest.
	Subject string
	// PredicateType is that of the statement, of a layer.
	PredicateType string
}

type annotated struct {
	Digest      string            `json:"digest"`
	Annotations map[string]string `json:"annotations"`
}

//nolint:tagliatelle // the OCI image-spec wire format is camelCase
type artifactDoc struct {
	ArtifactType string            `json:"artifactType"`
	Annotations  map[string]string `json:"annotations"`
	Config       struct {
		MediaType string `json:"mediaType"`
	} `json:"config"`
	Layers    []annotated `json:"layers"`
	Manifests []annotated `json:"manifests"`
}

// BuildAttestations returns the attestation manifests a BuildKit index lists.
func BuildAttestations(index []byte) []Reference {
	var m artifactDoc
	if json.Unmarshal(index, &m) != nil {
		return nil
	}

	var out []Reference

	for _, d := range m.Manifests {
		subject := d.Annotations[annotationReferenceDigest]
		if d.Annotations[annotationReferenceType] == referenceTypeAttestation && digestRe.MatchString(d.Digest) &&
			digestRe.MatchString(subject) && len(out) < maxListed {
			out = append(out, Reference{Digest: d.Digest, Subject: subject})
		}
	}

	return out
}

// Statements returns the in-toto statements of a BuildKit attestation manifest.
func Statements(manifest []byte) []Reference {
	var m artifactDoc
	if json.Unmarshal(manifest, &m) != nil {
		return nil
	}

	var out []Reference

	for _, l := range m.Layers {
		if t := l.Annotations[annotationInToto]; t != "" && digestRe.MatchString(l.Digest) && len(out) < maxListed {
			out = append(out, Reference{Digest: l.Digest, PredicateType: t})
		}
	}

	return out
}

// Referrer returns the kind of a manifest whose subject is an image, and the
// type it declares for its content.
func Referrer(manifest []byte) (string, string) {
	var m artifactDoc
	if json.Unmarshal(manifest, &m) != nil {
		return KindAttestation, ""
	}

	declared := m.Annotations[annotationBundlePredicate]
	if declared == "" {
		declared = m.Annotations[annotationInToto]
	}

	if declared == "" {
		declared = m.ArtifactType
	}

	if declared == "" {
		declared = m.Config.MediaType
	}

	if own := m.Annotations[annotationOwnKind]; own == KindSBOM || own == KindVEX {
		return own, declared
	}

	return KindOf(declared), declared
}

// KindOf returns the kind of a predicate, artifact or media type.
func KindOf(t string) string {
	lower := strings.ToLower(t)

	switch {
	case imagesbom.IsSBOMPredicate(t), imagesbom.IsSBOMArtifactType(t):
		return KindSBOM
	case IsProvenance(t):
		return KindProvenance
	case strings.HasPrefix(t, openVEX), strings.Contains(lower, "openvex"), strings.Contains(lower, "csaf"):
		return KindVEX
	case strings.Contains(lower, "cosign/sign"), strings.Contains(lower, "signature"),
		strings.Contains(lower, "cosign.simplesigning"), strings.Contains(lower, "cosign.artifact.sig"):
		return KindSignature
	}

	return KindAttestation
}

// IsProvenance reports whether a predicate type is an SLSA provenance.
func IsProvenance(predicateType string) bool { return strings.HasPrefix(predicateType, slsaProvenance) }

// wireProvenance is the union of the SLSA v0.2 and v1 predicates, with what
// BuildKit adds to them.
//
//nolint:tagliatelle // the SLSA wire format is camelCase
type wireProvenance struct {
	// v0.2
	Builder struct {
		ID string `json:"id"`
	} `json:"builder"`
	BuildType  string `json:"buildType"`
	Invocation struct {
		ConfigSource wireSource `json:"configSource"`
	} `json:"invocation"`
	Metadata struct {
		Started  *time.Time `json:"buildStartedOn"`
		Finished *time.Time `json:"buildFinishedOn"`
		BuildKit wireVCS    `json:"https://mobyproject.org/buildkit@v1#metadata"`
	} `json:"metadata"`
	// v1
	Definition struct {
		BuildType string `json:"buildType"`
		External  struct {
			ConfigSource wireSource `json:"configSource"`
			Workflow     struct {
				Repository string `json:"repository"`
			} `json:"workflow"`
		} `json:"externalParameters"`
		Resolved []wireSource `json:"resolvedDependencies"`
	} `json:"buildDefinition"`
	Run struct {
		Builder struct {
			ID string `json:"id"`
		} `json:"builder"`
		Metadata struct {
			Started  *time.Time `json:"startedOn"`
			Finished *time.Time `json:"finishedOn"`
			BuildKit wireVCS    `json:"buildkit_metadata"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

type wireSource struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest"`
}

func (s wireSource) revision() string { return first(s.Digest["gitCommit"], s.Digest["sha1"]) }

type wireVCS struct {
	VCS struct {
		Source   string `json:"source"`
		Revision string `json:"revision"`
	} `json:"vcs"`
}

// ParseProvenance reads the predicate of an SLSA provenance, v0.2 or v1; nil
// when it is neither.
func ParseProvenance(predicate []byte) *Provenance {
	var w wireProvenance
	if json.Unmarshal(predicate, &w) != nil {
		return nil
	}

	workflow := w.Definition.External.Workflow.Repository
	p := &Provenance{
		Builder:   first(w.Builder.ID, w.Run.Builder.ID),
		BuildType: first(w.BuildType, w.Definition.BuildType),
		Source: cleanSource(first(w.Metadata.BuildKit.VCS.Source, w.Run.Metadata.BuildKit.VCS.Source,
			w.Invocation.ConfigSource.URI, w.Definition.External.ConfigSource.URI, workflow)),
		Revision: first(w.Metadata.BuildKit.VCS.Revision, w.Run.Metadata.BuildKit.VCS.Revision,
			w.Invocation.ConfigSource.revision(), w.Definition.External.ConfigSource.revision()),
		StartedAt: w.Metadata.Started, FinishedAt: w.Metadata.Finished,
	}

	// GitHub's own builder names the commit among the dependencies.
	if i := slices.IndexFunc(w.Definition.Resolved, func(s wireSource) bool {
		return workflow != "" && strings.Contains(s.URI, workflow)
	}); i >= 0 && p.Revision == "" {
		p.Revision = w.Definition.Resolved[i].revision()
	}

	if p.StartedAt == nil {
		p.StartedAt = w.Run.Metadata.Started
	}

	if p.FinishedAt == nil {
		p.FinishedAt = w.Run.Metadata.Finished
	}

	if *p == (Provenance{}) {
		return nil
	}

	return p
}

// cleanSource drops the credentials of a source URL: a build that cloned with a
// token can have recorded it.
func cleanSource(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		if strings.Contains(s, "://") {
			return ""
		}

		return s // git@host:org/repo.git
	}

	if u.User != nil {
		u.User = nil
		return u.String()
	}

	return s
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}
