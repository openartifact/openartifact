// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A file removed by retention or an administrator is fetched again.
func TestRetention_RemovedFileIsFetchedAgain(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))

	f.do(http.MethodGet, originJar)

	if err := f.db.DeleteProxyCacheEntry(context.Background(), "repo-1", originJar); err != nil {
		t.Fatal(err)
	}

	if w := f.do(http.MethodGet, originJar); w.Code != http.StatusOK || w.Body.String() != "jar-bytes" {
		t.Fatalf("after removal: %d %q", w.Code, w.Body)
	}

	if n := f.hits.Load(); n != 2 {
		t.Errorf("upstream asked %d times, want 2", n)
	}
}

// Every way of using a cached file keeps it from looking idle.
func TestRetention_EveryKindOfHitRecordsTheDownload(t *testing.T) {
	for name, send := range map[string]func(*http.Request){
		"HEAD":        func(r *http.Request) { r.Method = http.MethodHead },
		"ranged":      func(r *http.Request) { r.Header.Set("Range", "bytes=0-2") },
		"conditional": func(r *http.Request) { r.Header.Set("If-None-Match", "*") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, okBody("jar-bytes"))
			f.do(http.MethodGet, originJar)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/repos/central/"+originJar, nil)
			send(req)
			f.svc.Serve(httptest.NewRecorder(), req, f.repo, originJar)

			if f.db.entry("repo-1", originJar).LastDownloadedAt == nil {
				t.Error("last_downloaded_at not recorded")
			}
		})
	}
}

// A Hugging Face client that holds a file only asks HEAD for it.
func TestRetention_HuggingFaceHeadRecordsTheDownload(t *testing.T) {
	f := newHFFake(t)
	f.get(http.MethodGet, "acme/m/resolve/main/config.json")

	downloaded := func() bool {
		f.db.mu.Lock()
		defer f.db.mu.Unlock()

		for _, e := range f.db.entries {
			if strings.HasSuffix(e.CacheKey, "config.json") && e.LastDownloadedAt != nil {
				return true
			}
		}

		return false
	}

	if downloaded() {
		t.Fatal("the fill alone recorded a download of the file")
	}

	f.get(http.MethodHead, "acme/m/resolve/main/config.json")

	if !downloaded() {
		t.Error("HEAD of a cached file did not record a download")
	}
}

func TestIsVersionFile(t *testing.T) {
	for _, tc := range []struct {
		format, pkg, version, key string
		want                      bool
	}{
		{"npm", "left-pad", "1.0.0", "left-pad/-/left-pad-1.0.0.tgz", true},
		{"npm", "left-pad", "1.0.0", "left-pad/-/left-pad-1.0.0-rc.1.tgz", false},
		{"npm", "left-pad", "1.0.0", "left-pad", false},
		{"maven", "org.example:app", "1.0", "org/example/app/1.0/app-1.0.jar", true},
		{"maven", "org.example:app", "1.0", "org/example/app/1.0/app-1.0.pom.sha1", true},
		{"maven", "org.example:app", "1.0", "org/example/app/1.0.1/app-1.0.1.jar", false},
		{"maven", "org.example:app", "1.0", "org/example/app/maven-metadata.xml", false},
		{"go", "example.com/m", "v1.0.0", "example.com/m/@v/v1.0.0.zip", true},
		{"go", "example.com/m", "v1.0.0", "example.com/m/@v/v1.0.0.mod", true},
		{"go", "example.com/m", "v1.0.0", "example.com/m/@v/v1.0.0.info", true},
		{"go", "example.com/m", "v1.0.0", "example.com/m/@v/list", false},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.0/linux_amd64/terraform-provider-aws_5.0.0_linux_amd64.zip", true},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.0/darwin_arm64/terraform-provider-aws_5.0.0_darwin_arm64.zip", true},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.0/terraform-provider-aws_5.0.0_SHA256SUMS", true},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.0/terraform-provider-aws_5.0.0_SHA256SUMS.sig", true},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.0/download/linux/amd64", true},
		{"terraform", "aws", "5.0.0", "providers/aws/5.0.1/linux_amd64/terraform-provider-aws_5.0.1_linux_amd64.zip", false},
		{"terraform", "aws", "5.0.0", "providers/aws/versions", false},
		{"terraform", "aws/5.0.0", "linux_amd64", "providers/aws/5.0.0/linux_amd64/terraform-provider-aws_5.0.0_linux_amd64.zip", false},
		{"terraform", "vpc/aws", "1.0.0", "modules/vpc/aws/1.0.0/vpc-aws-1.0.0.zip", true},
		{"terraform", "vpc/aws", "1.0.0", "modules/vpc/aws/1.0.0/download", true},
		{"terraform", "vpc/aws", "1.0.0", "modules/vpc/aws/1.0.1/vpc-aws-1.0.1.zip", false},
		{"terraform", "vpc/aws", "1.0.0", "modules/vpc/aws/versions", false},
	} {
		if got := IsVersionFile(tc.format, tc.pkg, tc.version, tc.key); got != tc.want {
			t.Errorf("IsVersionFile(%s, %s, %s, %s) = %v, want %v", tc.format, tc.pkg, tc.version, tc.key, got, tc.want)
		}
	}
}
