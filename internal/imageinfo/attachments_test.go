// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import "testing"

func TestParseProvenance(t *testing.T) {
	for _, tt := range []struct {
		name, predicate string
		want            Provenance
	}{
		{
			"BuildKit v0.2",
			`{"builder":{"id":"b"},"buildType":"t","metadata":{"https://mobyproject.org/buildkit@v1#metadata":{"vcs":{"source":"git@host:a/b.git","revision":"r"}}}}`,
			Provenance{Builder: "b", BuildType: "t", Source: "git@host:a/b.git", Revision: "r"},
		},
		{
			"a remote build context",
			`{"invocation":{"configSource":{"uri":"https://host/a.git#main","digest":{"sha1":"r"}}}}`,
			Provenance{Source: "https://host/a.git#main", Revision: "r"},
		},
		{
			"GitHub's own builder",
			`{"buildDefinition":{"externalParameters":{"workflow":{"repository":"https://github.com/a/b"}},
				"resolvedDependencies":[{"uri":"git+https://github.com/a/b@refs/heads/main","digest":{"gitCommit":"r"}}]}}`,
			Provenance{Source: "https://github.com/a/b", Revision: "r"},
		},
		{
			"credentials in the source",
			`{"invocation":{"configSource":{"uri":"https://x:token@host/a.git"}}}`,
			Provenance{Source: "https://host/a.git"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseProvenance([]byte(tt.predicate)); got == nil || *got != tt.want {
				t.Errorf("ParseProvenance = %+v, want %+v", got, tt.want)
			}
		})
	}

	for _, other := range []string{"", "[]", `{"bomFormat":"CycloneDX"}`} {
		if got := ParseProvenance([]byte(other)); got != nil {
			t.Errorf("ParseProvenance(%q) = %+v, want nil", other, got)
		}
	}
}

func TestReferrer(t *testing.T) {
	for _, tt := range []struct{ name, manifest, kind, declared string }{
		{"SBOM", `{"artifactType":"application/spdx+json"}`, KindSBOM, "application/spdx+json"},
		{"bundle", `{"artifactType":"x","annotations":{"dev.sigstore.bundle.predicateType":"https://openvex.dev/ns/v0.2.0"}}`, KindVEX, "https://openvex.dev/ns/v0.2.0"},
		{
			"CycloneDX VEX of the server",
			`{"annotations":{"dev.sigstore.bundle.predicateType":"https://cyclonedx.org/bom","dev.openartifact.attestation.kind":"vex"}}`,
			KindVEX, "https://cyclonedx.org/bom",
		},
		{"notation", `{"artifactType":"application/vnd.cncf.notary.signature"}`, KindSignature, "application/vnd.cncf.notary.signature"},
		{"config type", `{"config":{"mediaType":"application/vnd.example"}}`, KindAttestation, "application/vnd.example"},
		{"no manifest", `x`, KindAttestation, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if kind, declared := Referrer([]byte(tt.manifest)); kind != tt.kind || declared != tt.declared {
				t.Errorf("Referrer = %q, %q; want %q, %q", kind, declared, tt.kind, tt.declared)
			}
		})
	}
}
