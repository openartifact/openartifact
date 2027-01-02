// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func hexDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// TestAddBaseFromBuildKit reads what "docker buildx build --provenance=mode=max"
// wrote for an image on debian:13-slim.
func TestAddBaseFromBuildKit(t *testing.T) {
	provenance, err := os.ReadFile("testdata/provenance-max.json")
	if err != nil {
		t.Fatal(err)
	}

	const debian, curl = "sha256:9ecb652be573c707bd41b8b97f2597c2edd52a5ca421b966f5c8fc8a118ba6ed",
		"sha256:173e3cc3ac38682787415eeb1a918e4e995ddcc3edfff9bf808b3afc0555152f"

	img := &Image{Steps: []Step{{Digest: debian}, {Digest: curl}, {}}}
	img.AddBase(provenance)

	want := Base{
		Name:   "mirror.gcr.io/library/debian:13-slim",
		Digest: "sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979", Steps: 1,
	}
	if img.Base == nil || *img.Base != want {
		t.Errorf("base = %+v, want %+v", img.Base, want)
	}

	other := &Image{Steps: []Step{{Digest: curl}}}
	if other.AddBase(provenance); other.Base != nil {
		t.Errorf("base of an image without the layers = %+v, want none", other.Base)
	}
}

// provenanceV1 names three images: "a", with the first layer of the others,
// "same", with the layers of the base, and "more", with those of the whole image.
// Only the base "b" is what the result, step8, starts from: the command mounts
// the files of "more", the file operation copies from "a", and the merge lays
// "same" on top.
const provenanceV1 = `{"predicate":{"buildDefinition":{"internalParameters":{"buildConfig":{"llbDefinition":[
	{"id":"step0","op":{"Op":{"source":{"identifier":"docker-image://more:1"}}}},
	{"id":"step1","op":{"Op":{"source":{"identifier":"docker-image://same:1"}}}},
	{"id":"step2","op":{"Op":{"source":{"identifier":"docker-image://a:1@sha256:aa"}}}},
	{"id":"step3","op":{"Op":{"source":{"identifier":"docker-image://b:1@sha256:bb"}}}},
	{"id":"step4","inputs":["step0:0","step3:0"],"op":{"Op":{"exec":{"mounts":[
		{"dest":"/m","output":-1},{"dest":"/c","input":-1,"output":-1},{"dest":"/","input":1}]}}}},
	{"id":"step5","inputs":["step2:0","step4:0"],"op":{"Op":{"file":{"actions":[
		{"input":1,"secondaryInput":-1,"output":-1},{"input":2,"secondaryInput":0,"output":0}]}}}},
	{"id":"step6","inputs":["step5:0","step1:0"],"op":{"Op":{"merge":{"inputs":[{},{"input":1}]}}}},
	{"id":"step7","inputs":["step6:0"],"op":{"Op":{"exec":{"mounts":[{"dest":"/"}]}}}},
	{"id":"step8","inputs":["step7:0"],"op":{"Op":{}}}]}}},
	"runDetails":{"metadata":{"buildkit_metadata":{"layers":{
	"step0:0":[[{"digest":"l1"},{"digest":"l2"},{"digest":"l3"}]],"step1:0":[[{"digest":"l1"},{"digest":"l2"}]],
	"step2:0":[[{"digest":"l1"}]],"step3:0":[[{"digest":"l1"}],[{"digest":"l1"},{"digest":"l2"}]]}}}}}}`

const provenanceV02 = `{"predicate":{"buildConfig":{"llbDefinition":[
	{"id":"step0","op":{"Op":{"source":{"identifier":"docker-image://a:1@sha256:aa"}}}},
	{"id":"step1","inputs":["step0:0"],"op":{"Op":{}}}]},
	"metadata":{"https://mobyproject.org/buildkit@v1#metadata":{"layers":{"step0:0":[[{"digest":"l1"}]]}}}}}`

// provenanceOf is a build of the given steps after an image source step0 with the layer l1.
func provenanceOf(steps string) string {
	return `{"predicate":{"buildConfig":{"llbDefinition":[
	{"id":"step0","op":{"Op":{"source":{"identifier":"docker-image://a:1"}}}},` + steps + `]},
	"metadata":{"https://mobyproject.org/buildkit@v1#metadata":{"layers":{"step0:0":[[{"digest":"l1"}]]}}}}}`
}

const provenanceMin = `{"predicate":{"buildDefinition":{"resolvedDependencies":[{"uri":"pkg:docker/a@1","digest":{"sha256":"aa"}}]}}}`

func TestAddBase(t *testing.T) {
	for _, tt := range []struct {
		name, provenance string
		layers           []string
		want             string
	}{
		{"the image the result starts from", provenanceV1, []string{"l1", "l2", "l3"}, "b:1 sha256:bb 2"},
		{"nothing added to the base", provenanceV1, []string{"l1", "l2"}, "b:1 sha256:bb 2"},
		{"the chain the image has", provenanceV1, []string{"l1", "x"}, "b:1 sha256:bb 1"},
		{"SLSA v0.2", provenanceV02, []string{"l1", "l2"}, "a:1 sha256:aa 1"},
		{"the base shares no layers", provenanceV1, []string{"x", "l1"}, ""},
		{
			"FROM scratch with files of an image",
			provenanceOf(`{"id":"step1","inputs":["step0:0"],"op":{"Op":{"file":{"actions":[{"input":-1,"secondaryInput":0,"output":0}]}}}},
				{"id":"step2","inputs":["step1:0"],"op":{"Op":{}}}`),
			[]string{"l1"}, "",
		},
		{
			"steps that read each other",
			provenanceOf(`{"id":"step1","inputs":["step1:0"],"op":{"Op":{"exec":{"mounts":[{"dest":"/"}]}}}},
				{"id":"step2","inputs":["step1:0"],"op":{"Op":{}}}`),
			[]string{"l1"}, "",
		},
		{
			"file actions that start from each other",
			provenanceOf(`{"id":"step1","inputs":["step0:0"],"op":{"Op":{"file":{"actions":[{"input":1,"output":0}]}}}},
				{"id":"step2","inputs":["step1:0"],"op":{"Op":{}}}`),
			[]string{"l1"}, "",
		},
		{"a step that is not there", provenanceOf(`{"id":"step1","inputs":["step9:0"],"op":{"Op":{}}}`), []string{"l1"}, ""},
		{"mode=min records no layers", provenanceMin, []string{"l1"}, ""},
		{"damaged", `{"predicate":[]}`, []string{"l1"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			img := &Image{}
			for _, l := range tt.layers {
				img.Steps = append(img.Steps, Step{Digest: l})
			}

			img.AddBase([]byte(tt.provenance))

			got := ""
			if b := img.Base; b != nil {
				got = fmt.Sprintf("%s %s %d", b.Name, b.Digest, b.Steps)
			}

			if got != tt.want {
				t.Errorf("base = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBaseStepsWithoutLayer: the CMD of the base belongs to it, the ENV this
// image sets before its first layer does not.
func TestBaseStepsWithoutLayer(t *testing.T) {
	old, build := time.Unix(1000, 0), time.Unix(9000, 0)
	base, cmd := Step{Digest: "l1", CreatedAt: &old}, Step{CreatedBy: "CMD", CreatedAt: &old}
	env, run := Step{CreatedBy: "ENV", CreatedAt: &build}, Step{Digest: "l2", CreatedAt: &build}

	for _, tt := range []struct {
		name  string
		steps []Step
		want  int
	}{
		{"both", []Step{base, cmd, env, run}, 2},
		{"no layer of its own", []Step{base, cmd, env}, 2},
		{"undated", []Step{base, {CreatedBy: "CMD"}, run}, 1},
		{"base alone", []Step{base}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			img := &Image{Steps: tt.steps}
			if img.AddBase([]byte(provenanceV02)); img.Base == nil || img.Base.Steps != tt.want {
				t.Errorf("base = %+v, want %d steps", img.Base, tt.want)
			}
		})
	}
}

func TestAttestations(t *testing.T) {
	entry := func(digest, kind, subject string) string {
		return `{"digest":"` + digest + `","annotations":{"vnd.docker.reference.type":"` + kind + `","vnd.docker.reference.digest":"` + subject + `"}}`
	}
	index := `{"manifests":[{"digest":"` + hexDigest("a") + `"},` + entry(hexDigest("1"), "attestation-manifest", hexDigest("a")) + `,` +
		entry(hexDigest("2"), "attestation-manifest", hexDigest("b")) + `,` + entry(hexDigest("3"), "other", hexDigest("a")) + `,` +
		entry("sha256:../x", "attestation-manifest", hexDigest("a")) + `]}`

	if got := Attestations([]byte(index), hexDigest("a")); !slices.Equal(got, []string{hexDigest("1")}) {
		t.Errorf("Attestations = %v", got)
	}

	manifest := `{"layers":[{"digest":"` + hexDigest("4") + `","annotations":{"in-toto.io/predicate-type":"https://spdx.dev/Document"}},
		{"digest":"` + hexDigest("5") + `","annotations":{"in-toto.io/predicate-type":"https://slsa.dev/provenance/v1"}}]}`
	if got := Provenance([]byte(manifest)); !slices.Equal(got, []string{hexDigest("5")}) {
		t.Errorf("Provenance = %v", got)
	}

	if Attestations([]byte(`x`), "") != nil || Provenance([]byte(`x`)) != nil {
		t.Error("a damaged document yields digests")
	}
}
