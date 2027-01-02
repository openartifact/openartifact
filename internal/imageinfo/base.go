// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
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

// buildConfig is the graph of operations of a build: every step names the
// outputs it reads ("step0:0"), and the last one, without an operation of its
// own, reads the result.
type buildConfig struct {
	//nolint:tagliatelle // BuildKit's wire format
	Steps []buildStep `json:"llbDefinition"`
}

//nolint:tagliatelle // BuildKit's wire format
type buildStep struct {
	ID     string   `json:"id"`
	Inputs []string `json:"inputs"`
	Op     struct {
		Op struct {
			Source *struct {
				Identifier string `json:"identifier"`
			} `json:"source"`
			Exec *struct {
				Mounts []opOutput `json:"mounts"`
			} `json:"exec"`
			File *struct {
				Actions []opOutput `json:"actions"`
			} `json:"file"`
			Merge *struct {
				Inputs []opOutput `json:"inputs"`
			} `json:"merge"`
		} `json:"Op"`
	} `json:"op"`
}

// opOutput is a mount of a command or an action on files: the output it writes,
// and the index of the input that output starts from. Either is negative for none.
type opOutput struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

// base returns the source the result of the build starts from and the reference
// to its output. It follows the file system each step changes, not what the step
// only reads: the files of another build stage are no base.
func (c buildConfig) base() (string, string) {
	if len(c.Steps) == 0 {
		return "", ""
	}

	byID := make(map[string]buildStep, len(c.Steps))
	for _, s := range c.Steps {
		byID[s.ID] = s
	}

	ref := c.Steps[len(c.Steps)-1].input(0)

	// A path visits a step once; the bound ends the walk of a damaged graph.
	for range c.Steps {
		id, output, _ := strings.Cut(ref, ":")

		s, ok := byID[id]
		if !ok {
			return "", ""
		}

		if s.Op.Op.Source != nil {
			return s.Op.Op.Source.Identifier, ref
		}

		n, err := strconv.Atoi(output)
		if err != nil {
			return "", ""
		}

		ref = s.startsFrom(n)
	}

	return "", ""
}

func (s buildStep) input(n int) string {
	if n < 0 || n >= len(s.Inputs) {
		return ""
	}

	return s.Inputs[n]
}

// startsFrom returns the input the step made an output from, "" when it started
// empty or the operation has no such input.
func (s buildStep) startsFrom(output int) string {
	op := s.Op.Op

	switch {
	case op.Exec != nil:
		for _, m := range op.Exec.Mounts {
			if m.Output == output {
				return s.input(m.Input)
			}
		}
	case op.File != nil:
		return s.input(fileInput(op.File.Actions, len(s.Inputs), output))
	case op.Merge != nil && len(op.Merge.Inputs) > 0:
		return s.input(op.Merge.Inputs[0].Input) // the others are laid on top of it
	}

	return ""
}

// fileInput returns the input an output of a file operation starts from. An
// input past those of the step is the result of an earlier action.
func fileInput(actions []opOutput, inputs, output int) int {
	n := slices.IndexFunc(actions, func(a opOutput) bool { return a.Output == output })

	for range actions {
		if n < 0 || n >= len(actions) {
			break
		}

		in := actions[n].Input
		if in < inputs {
			return in
		}

		n = in - inputs
	}

	return -1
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

// AddBase sets the base image a provenance statement records: the image the
// result of the build starts from, when its layers are the first layers of this
// image. An image only another build stage started from is not taken, also not
// one with the same layers.
func (i *Image) AddBase(provenance []byte) {
	var st statement
	if json.Unmarshal(provenance, &st) != nil {
		return
	}

	p := st.Predicate
	config, meta := p.BuildDefinition.InternalParameters.BuildConfig, p.RunDetails.Metadata.BuildKit

	if len(config.Steps) == 0 {
		config, meta = p.BuildConfig, p.Metadata.BuildKit
	}

	source, output := config.base()

	ref, ok := strings.CutPrefix(source, dockerSourcePrefix)
	if !ok {
		return
	}

	longest := 0

	for _, chain := range meta.Layers[output] {
		if len(chain) > longest && i.startsWith(chain) {
			longest = len(chain)
			name, digest, _ := strings.Cut(ref, "@")
			i.Base = &Base{Name: name, Digest: digest, Steps: i.baseSteps(longest)}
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
