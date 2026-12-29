// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestSelectUnreferencedManifests(t *testing.T) {
	// m builds a manifest of image "app"; digest doubles as row id.
	m := func(digest string, mutate func(*models.DockerGCManifest)) *models.DockerGCManifest {
		g := &models.DockerGCManifest{ID: digest, Image: "app", Digest: digest}
		if mutate != nil {
			mutate(g)
		}

		return g
	}
	tagged := func(g *models.DockerGCManifest) { g.Tagged = true }
	young := func(g *models.DockerGCManifest) { g.Young = true }
	children := func(c ...string) func(*models.DockerGCManifest) {
		return func(g *models.DockerGCManifest) { g.Children = c }
	}
	subject := func(s string) func(*models.DockerGCManifest) {
		return func(g *models.DockerGCManifest) { g.SubjectDigest = s }
	}

	dependentOf := func(s ...string) func(*models.DockerGCManifest) {
		return func(g *models.DockerGCManifest) { g.DependentOf = s }
	}

	tests := []struct {
		name      string
		manifests []*models.DockerGCManifest
		want      []string
	}{
		{
			name:      "untagged old manifest is collected, tagged one kept",
			manifests: []*models.DockerGCManifest{m("a", tagged), m("b", nil)},
			want:      []string{"b"},
		},
		{
			name:      "young manifest is kept",
			manifests: []*models.DockerGCManifest{m("a", young)},
		},
		{
			name: "children of a tagged index are kept",
			manifests: []*models.DockerGCManifest{
				m("idx", func(g *models.DockerGCManifest) { tagged(g); children("c1", "c2")(g) }),
				m("c1", nil), m("c2", nil), m("other", nil),
			},
			want: []string{"other"},
		},
		{
			name: "children of an untagged old index are collected with it, index first",
			manifests: []*models.DockerGCManifest{
				m("c1", nil), m("idx", children("c1")),
			},
			want: []string{"idx", "c1"},
		},
		{
			name: "nested index keeps grandchildren",
			manifests: []*models.DockerGCManifest{
				m("top", func(g *models.DockerGCManifest) { tagged(g); children("mid")(g) }),
				m("mid", children("leaf")), m("leaf", nil),
			},
		},
		{
			name: "subject of a tagged referrer is kept",
			manifests: []*models.DockerGCManifest{
				m("sig", func(g *models.DockerGCManifest) { tagged(g); subject("img")(g) }),
				m("img", nil),
			},
		},
		{
			name: "referrer of a tagged subject is kept",
			manifests: []*models.DockerGCManifest{
				m("img", tagged), m("sbom", subject("img")), m("lonely", nil),
			},
			want: []string{"lonely"},
		},
		{
			name: "untagged subject with untagged referrer are both collected",
			manifests: []*models.DockerGCManifest{
				m("img", nil), m("sbom", subject("img")),
			},
			want: []string{"img", "sbom"},
		},
		{
			name: "a young referrer keeps its old subject and that subject's other referrers",
			manifests: []*models.DockerGCManifest{
				m("img", nil), m("sbom", subject("img")), m("new", func(g *models.DockerGCManifest) { young(g); subject("img")(g) }),
			},
		},
		{
			name: "signature held only by a dependent tag follows a kept subject",
			manifests: []*models.DockerGCManifest{
				m("img", tagged), m("sig", dependentOf("img")), m("lonely", nil),
			},
			want: []string{"lonely"},
		},
		{
			name: "signature of a collected subject is collected with it",
			manifests: []*models.DockerGCManifest{
				m("img", nil), m("sig", dependentOf("img")),
			},
			want: []string{"img", "sig"},
		},
		{
			name:      "signature whose subject no longer exists is collected",
			manifests: []*models.DockerGCManifest{m("sig", dependentOf("gone"))},
			want:      []string{"sig"},
		},
		{
			name: "a signature does not keep its own subject",
			manifests: []*models.DockerGCManifest{
				m("img", nil), m("sig", func(g *models.DockerGCManifest) { dependentOf("img")(g); young(g) }),
			},
			want: []string{"img"},
		},
		{
			name: "signature of a signature follows the chain",
			manifests: []*models.DockerGCManifest{
				m("img", tagged), m("sig", dependentOf("img")), m("sigsig", dependentOf("sig")),
			},
		},
		{
			name: "dependent lookup stays inside the image",
			manifests: []*models.DockerGCManifest{
				{ID: "1", Image: "app", Digest: "img", Tagged: true},
				{ID: "2", Image: "other", Digest: "sig", DependentOf: []string{"img"}},
			},
			want: []string{"2"},
		},
		{
			name: "same digest in another image is independent",
			manifests: []*models.DockerGCManifest{
				{ID: "1", Image: "app", Digest: "d", Tagged: true},
				{ID: "2", Image: "other", Digest: "d"},
			},
			want: []string{"2"},
		},
		{
			name: "index child lookup stays inside the image",
			manifests: []*models.DockerGCManifest{
				{ID: "1", Image: "app", Digest: "idx", Tagged: true, Children: []string{"c"}},
				{ID: "2", Image: "other", Digest: "c"},
			},
			want: []string{"2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, d := range selectUnreferencedManifests(tt.manifests) {
				got = append(got, d.ID)
			}

			if !slices.Equal(got, tt.want) {
				t.Errorf("collected %v, want %v", got, tt.want)
			}
		})
	}
}

// Related manifests are deleted in one transaction, whatever the batch size.
func TestDockerGCChunksKeepRelatedManifestsTogether(t *testing.T) {
	m := func(image, digest, subject string, children, dependentOf []string) *models.DockerGCManifest {
		return &models.DockerGCManifest{Image: image, Digest: digest, SubjectDigest: subject, Children: children, DependentOf: dependentOf}
	}

	doomed := []*models.DockerGCManifest{
		m("app", "idx1", "", []string{"c1", "shared"}, nil),
		m("app", "idx2", "", []string{"shared", "gone"}, nil),
		m("app", "single1", "", nil, nil),
		m("app", "c1", "", nil, nil),
		m("app", "shared", "", nil, nil),
		m("app", "sig", "", nil, []string{"c1"}),
		m("app", "sbom", "sig", nil, nil),
		// Another image: the same digest is another manifest.
		m("web", "c1", "", nil, nil),
		m("app", "single2", "", nil, nil),
	}

	cases := []struct {
		name string
		size int
		want []string
	}{
		{"size 1", 1, []string{"app/idx1 app/idx2 app/c1 app/shared app/sig app/sbom", "app/single1", "web/c1", "app/single2"}},
		{"size 2", 2, []string{"app/idx1 app/idx2 app/c1 app/shared app/sig app/sbom", "app/single1 web/c1", "app/single2"}},
		{"size 7", 7, []string{"app/idx1 app/idx2 app/c1 app/shared app/sig app/sbom app/single1", "web/c1 app/single2"}},
		{"everything fits", 100, []string{"app/idx1 app/idx2 app/c1 app/shared app/sig app/sbom app/single1 web/c1 app/single2"}},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var got []string

			for _, chunk := range dockerGCChunks(doomed, tt.size) {
				names := make([]string, len(chunk))
				for i, c := range chunk {
					names[i] = c.Image + "/" + c.Digest
				}

				got = append(got, strings.Join(names, " "))
			}

			if !slices.Equal(got, tt.want) {
				t.Errorf("chunks = %q, want %q", got, tt.want)
			}
		})
	}

	if got := dockerGCChunks(nil, 10); len(got) != 0 {
		t.Errorf("chunks of nothing = %v", got)
	}
}

// failingSecondBatch keeps every manifest of the first batch and fails the next.
type failingSecondBatch struct {
	DockerGCDB

	calls int
}

func (f *failingSecondBatch) DeleteDockerManifestsForGC(
	context.Context, string, []string, time.Duration,
) ([]*models.DockerGCManifest, error) {
	f.calls++
	if f.calls > 1 {
		return nil, errors.New("database gone")
	}

	return nil, nil
}

// A run that fails part way still reports what its earlier batches skipped, and
// does not count the manifests it never tried.
func TestDockerGCReportsSkippedWhenALaterBatchFails(t *testing.T) {
	doomed := make([]*models.DockerGCManifest, dockerGCManifestBatch+1)
	for i := range doomed {
		id := strconv.Itoa(i)
		doomed[i] = &models.DockerGCManifest{ID: id, Image: "app", Digest: id}
	}

	r := &dockerGCRun{
		w:      &DockerGCWorker{db: &failingSecondBatch{}, log: testLogger(t)},
		repo:   &models.Repository{},
		report: &DockerGCReport{},
	}

	if err := r.deleteManifests(context.Background(), doomed); err == nil {
		t.Fatal("deleteManifests succeeded, want the second batch's error")
	}

	if got := r.report.ManifestsSkipped; got != dockerGCManifestBatch {
		t.Errorf("skipped = %d, want %d", got, dockerGCManifestBatch)
	}
}
