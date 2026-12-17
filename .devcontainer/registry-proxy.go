// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// oa-registry-proxy is the docker.io registry mirror of the dev container's
// Docker daemon when OA_REGISTRY_MIRROR is set. The daemon takes only a mirror
// of docker.io and only at the root of a host (`registry-mirrors` refuses a
// path), while a registry proxy such as an OpenArtifact docker proxy
// repository serves docker.io under a path (https://<mirror>/v2/docker-io/...).
// This maps one onto the other and adds the credentials:
//
//	GET /v2/library/postgres/manifests/18 -> https://<mirror>/v2/docker-io/library/postgres/manifests/18
//
// The daemon cannot authenticate to a registry mirror, so whoever reaches this
// listener reads docker.io images with the configured account. Hence: loopback
// only, pulls only (GET and HEAD), and only the paths of a pull. Built into the
// dev container image; started by registry-mirror.sh.
package main

import (
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const listenAddr = "127.0.0.1:5001"

// The requests of a pull: <image>/manifests/<tag or digest> and the like. No
// other character may pass: an encoded ".." or "?" in the decoded path would
// reach other repositories of the mirror with the account's credentials.
var pullPath = regexp.MustCompile(
	`^[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*/` +
		`(?:(?:manifests|blobs|referrers)/[A-Za-z0-9_][A-Za-z0-9._:+-]*|tags/list)$`)

// Response headers a registry client reads.
var passHeaders = []string{
	"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Docker-Content-Digest", "ETag",
	"Docker-Distribution-Api-Version", "OCI-Filters-Applied",
}

// Request headers passed upstream.
var forwardHeaders = []string{"Accept", "Range", "If-None-Match", "User-Agent"}

func main() {
	mirror := os.Getenv("OA_REGISTRY_MIRROR")
	if mirror == "" {
		log.Fatal("OA_REGISTRY_MIRROR is not set")
	}

	repo := envOr("OA_REGISTRY_MIRROR_DOCKER_IO", "docker-io")
	user, token := envOr("OA_REGISTRY_USER", "token"), os.Getenv("OA_REGISTRY_TOKEN")
	upstream := "https://" + mirror + "/v2/" + repo + "/"

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		// Blobs may be redirected to object storage: credentials stay with the mirror.
		req.Header.Del("Authorization")
		if req.URL.Scheme == "https" && strings.EqualFold(req.URL.Host, mirror) && token != "" {
			req.SetBasicAuth(user, token)
		}

		return nil
	}}

	http.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "read-only mirror", http.StatusMethodNotAllowed)
			return
		}

		rest := strings.TrimPrefix(r.URL.Path, "/v2/")
		if rest == "" { // the API version check
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)

			return
		}

		if !pullPath.MatchString(rest) {
			http.Error(w, "not a pull request", http.StatusNotFound)
			return
		}

		target := upstream + rest
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}

		req, err := http.NewRequestWithContext(r.Context(), r.Method, target, nil)
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		for _, h := range forwardHeaders {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}

		if token != "" {
			req.SetBasicAuth(user, token)
		}

		resp, err := client.Do(req)
		if err != nil {
			log.Printf("%s %s: %v", r.Method, rest, err)
			http.Error(w, "mirror unreachable", http.StatusBadGateway)

			return
		}
		defer resp.Body.Close()

		if resp.StatusCode >= 400 {
			log.Printf("%s %s: %s", r.Method, rest, resp.Status)
		}

		for _, h := range passHeaders {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}

		w.WriteHeader(resp.StatusCode)

		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, resp.Body)
		}
	})

	log.Printf("docker.io mirror on http://%s -> %s", listenAddr, upstream)

	srv := &http.Server{Addr: listenAddr, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return def
}
