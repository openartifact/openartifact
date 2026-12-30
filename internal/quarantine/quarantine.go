// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package quarantine enforces artifact quarantine on the download path.
//
// An artifact is quarantined when a vulnerability or secret scan result
// anchored on it (artifact_refs.artifact_path within a repository) carries the
// quarantined flag. Scans are keyed by a caller-chosen artifact identifier —
// the package id listed by GET /repositories/{name}/packages, or the HTTP path
// the artifact is fetched from — so format handlers pass every identifier they
// know for the artifact being served (see PathKeys) and Enforce refuses the
// download when any of them is quarantined.
package quarantine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Checker answers quarantine lookups. Every caller takes one by this type, so a
// store that cannot answer fails to compile instead of silently serving
// quarantined artifacts.
type Checker interface {
	IsArtifactQuarantined(ctx context.Context, repoID string, keys []string) (bool, error)
}

// ErrNoChecker is returned when a lookup is attempted without a Checker: the
// state of the artifact is unknown, so callers must fail closed.
var ErrNoChecker = errors.New("quarantine: no checker configured")

// IsQuarantined reports whether any of keys identifies a quarantined artifact
// of the repository. A nil db is an error (ErrNoChecker), never "not
// quarantined".
func IsQuarantined(ctx context.Context, db Checker, repoID string, keys ...string) (bool, error) {
	if db == nil {
		return false, ErrNoChecker
	}

	if repoID == "" || len(keys) == 0 {
		return false, nil
	}

	blocked, err := db.IsArtifactQuarantined(ctx, repoID, keys)
	if err != nil {
		return false, fmt.Errorf("check artifact quarantine: %w", err)
	}

	return blocked, nil
}

// Reason says what holds a quarantined artifact.
type Reason string

const (
	// ReasonScan is a vulnerability or secret scan that quarantined the artifact.
	ReasonScan Reason = "quarantine"
	// ReasonLicense is a license policy that blocks the artifact.
	ReasonLicense Reason = "license"
)

// ReasonChecker is implemented by stores that can tell a license hold from a
// scan quarantine. A Checker that is not one reports every hold as ReasonScan.
type ReasonChecker interface {
	// ArtifactHoldReason is the reason the artifact identified by keys is
	// quarantined: ReasonLicense when only a license result holds it.
	ArtifactHoldReason(ctx context.Context, repoID string, keys []string) (Reason, error)
}

// Enforce refuses the request when the artifact is quarantined. It writes a 403
// (or a 500 when the quarantine state cannot be determined: the check fails
// closed) and returns true, in which case the caller MUST return without
// writing anything else.
func Enforce(w http.ResponseWriter, r *http.Request, db Checker, repoID string, keys ...string) bool {
	return EnforceWith(w, r, db, repoID, func(Reason) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"artifact is quarantined","code":"ARTIFACT_QUARANTINED"}` + "\n"))
	}, keys...)
}

// HeldManifest is a quarantined docker manifest of a proxy repository.
type HeldManifest struct {
	Sum    string // hex sha256 of its content
	Reason Reason
	Image  string // the image a record names it under, "" when none does
}

// EnforceWith is Enforce with the refusal written by refuse, which is told why
// the artifact is held. The failure to determine the state is still a 500.
func EnforceWith(w http.ResponseWriter, r *http.Request, db Checker, repoID string, refuse func(Reason), keys ...string) bool {
	blocked, err := IsQuarantined(r.Context(), db, repoID, keys...)
	if err != nil {
		http.Error(w, "unable to verify artifact quarantine state", http.StatusInternalServerError)
		return true
	}

	if !blocked {
		return false
	}

	reason := ReasonScan

	if rc, ok := db.(ReasonChecker); ok {
		if got, rerr := rc.ArtifactHoldReason(r.Context(), repoID, keys); rerr == nil {
			reason = got
		}
	}

	refuse(reason)

	return true
}

// PathKeys expands artifact paths into the spellings a scan may have been
// recorded under: as given, without a leading slash, and with a leading slash.
// Empty paths are skipped and the result has no duplicates.
func PathKeys(paths ...string) []string {
	var keys []string

	seen := map[string]struct{}{}

	add := func(k string) {
		if k == "" || k == "/" {
			return
		}

		if _, dup := seen[k]; dup {
			return
		}

		seen[k] = struct{}{}

		keys = append(keys, k)
	}

	for _, p := range paths {
		trimmed := strings.TrimPrefix(p, "/")

		add(p)
		add(trimmed)
		add("/" + trimmed)
	}

	return keys
}
