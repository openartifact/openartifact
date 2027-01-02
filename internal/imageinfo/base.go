// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Base is the image another one was built on.
type Base struct {
	// Name is the reference the build used, such as "docker.io/library/debian:13-slim".
	Name string `json:"name"`
	// Digest is the manifest or index digest the name stood for, empty when the
	// build did not record it.
	Digest string `json:"digest"`
	// Steps is how many of the image's first steps come from the base.
	Steps int `json:"steps"`
}

const (
	provenancePredicatePrefix = "https://slsa.dev/provenance/"
	dockerSourcePrefix        = "docker-image://"
)

var digestRe = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type descriptor struct {
	Digest      string            `json:"digest"`
	Annotations map[string]string `json:"annotations"`
}

// Attestations returns the digests of the attestation manifests BuildKit listed
// in an image index for the image subject.
func Attestations(index []byte, subject string) []string {
	var m struct {
		Manifests []descriptor `json:"manifests"`
	}

	if json.Unmarshal(index, &m) != nil {
		return nil
	}

	var out []string

	for _, d := range m.Manifests {
		if d.Annotations["vnd.docker.reference.type"] == "attestation-manifest" &&
			d.Annotations["vnd.docker.reference.digest"] == subject && digestRe.MatchString(d.Digest) {
			out = append(out, d.Digest)
		}
	}

	return out
}

// Provenance returns the digests of the SLSA provenance statements in an
// attestation manifest.
func Provenance(manifest []byte) []string {
	var m struct {
		Layers []descriptor `json:"layers"`
	}

	if json.Unmarshal(manifest, &m) != nil {
		return nil
	}

	var out []string

	for _, l := range m.Layers {
		if strings.HasPrefix(l.Annotations["in-toto.io/predicate-type"], provenancePredicatePrefix) && digestRe.MatchString(l.Digest) {
			out = append(out, l.Digest)
		}
	}

	return out
}

type buildConfig struct {
	//nolint:tagliatelle // BuildKit's wire format
	Steps []struct {
		ID string `json:"id"`
		Op struct {
			Op struct {
				Source *struct {
					Identifier string `json:"identifier"`
				} `json:"source"`
			} `json:"Op"`
		} `json:"op"`
	} `json:"llbDefinition"`
}

type buildMetadata struct {
	// Layers maps an output ("step0:0") to the layer chains it had.
	Layers map[string][][]descriptor `json:"layers"`
}

// statement is the part of BuildKit's provenance that names the sources of a
// build and their layers, in SLSA v1 and v0.2. Both are there only for a build
// with "--provenance=mode=max".
//
//nolint:tagliatelle // the in-toto, SLSA and BuildKit wire formats
type statement struct {
	Predicate struct {
		BuildDefinition struct {
			InternalParameters struct {
				BuildConfig buildConfig `json:"buildConfig"`
			} `json:"internalParameters"`
		} `json:"buildDefinition"`
		RunDetails struct {
			Metadata struct {
				BuildKit buildMetadata `json:"buildkit_metadata"`
			} `json:"metadata"`
		} `json:"runDetails"`

		BuildConfig buildConfig `json:"buildConfig"`
		Metadata    struct {
			BuildKit buildMetadata `json:"https://mobyproject.org/buildkit@v1#metadata"`
		} `json:"metadata"`
	} `json:"predicate"`
}

// AddBase sets the base image a provenance statement records: of the images the
// build read, the one whose layers are the first layers of this image. An image
// read by another build stage shares no layers with this one and is not taken.
func (i *Image) AddBase(provenance []byte) {
	var st statement
	if json.Unmarshal(provenance, &st) != nil {
		return
	}

	p := st.Predicate
	steps := append(p.BuildDefinition.InternalParameters.BuildConfig.Steps, p.BuildConfig.Steps...)
	longest := 0

	for _, s := range steps {
		if s.Op.Op.Source == nil {
			continue
		}

		ref, ok := strings.CutPrefix(s.Op.Op.Source.Identifier, dockerSourcePrefix)
		if !ok {
			continue
		}

		for _, meta := range []buildMetadata{p.RunDetails.Metadata.BuildKit, p.Metadata.BuildKit} {
			for _, chain := range meta.Layers[s.ID+":0"] {
				if len(chain) > longest && i.startsWith(chain) {
					longest = len(chain)
					name, digest, _ := strings.Cut(ref, "@")
					i.Base = &Base{Name: name, Digest: digest, Steps: i.baseSteps(longest)}
				}
			}
		}
	}
}

// startsWith reports whether the first layers of the image are those of chain.
func (i *Image) startsWith(chain []descriptor) bool {
	n := 0

	for _, s := range i.Steps {
		if s.Digest == "" {
			continue
		}

		if n == len(chain) {
			return true
		}

		if s.Digest != chain[n].Digest {
			return false
		}

		n++
	}

	return n == len(chain)
}

// baseSteps returns how many steps belong to a base of so many layers. Its last
// steps may have written no layer (CMD, ENV): they carry a date before the
// first layer of the image's own, and BuildKit dates the image's own such steps
// like that layer.
func (i *Image) baseSteps(layers int) int {
	end, own := 0, len(i.Steps)

	for n, s := range i.Steps {
		if s.Digest == "" {
			continue
		}

		if layers == 0 {
			own = n
			break
		}

		layers--
		end = n + 1
	}

	for end < own {
		at, before := i.Steps[end].CreatedAt, i.Steps[end-1].CreatedAt
		switch {
		case at == nil || before == nil:
			return end
		case own < len(i.Steps) && (i.Steps[own].CreatedAt == nil || !at.Before(*i.Steps[own].CreatedAt)):
			return end
		case own == len(i.Steps) && at.After(*before):
			return end
		}

		end++
	}

	return end
}
