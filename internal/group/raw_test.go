// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"net/http"
	"strings"
	"testing"
)

func TestRawGroupListingPassesOverEmptyMember(t *testing.T) {
	f := newFixture(t, "raw", member("a", "raw", "hosted"), member("b", "raw", "hosted"))
	f.set("a", "docs/", 200, "[]")
	f.set("b", "docs/", 200, `[{"path":"docs/x"}]`)
	f.set("b", "docs/x", 200, "from-b")

	w := f.get(http.MethodGet, "docs/")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "docs/x") {
		t.Errorf("docs/ = %d %q, want b's listing", w.Code, w.Body.String())
	}

	if w := f.get(http.MethodGet, "docs/x"); w.Code != 200 || w.Body.String() != "from-b" {
		t.Errorf("docs/x = %d %q, want from-b", w.Code, w.Body.String())
	}
}

func TestRawGroupEmptyListingIsEmptyArray(t *testing.T) {
	f := newFixture(t, "raw", member("a", "raw", "hosted"), member("b", "raw", "hosted"))
	f.set("a", "nothing/", 200, "null")
	f.set("b", "nothing/", 200, "[]")

	w := f.get(http.MethodGet, "nothing/")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	if got := strings.TrimSpace(w.Body.String()); got != "[]" {
		t.Errorf("body = %q, want []", got)
	}
}

func TestRawGroupListingFirstMemberWithFilesWins(t *testing.T) {
	f := newFixture(t, "raw", member("a", "raw", "hosted"), member("b", "raw", "hosted"))
	f.set("a", "docs/", 200, `[{"path":"docs/a"}]`)
	f.set("b", "docs/", 200, `[{"path":"docs/b"}]`)

	w := f.get(http.MethodGet, "docs/")
	if !strings.Contains(w.Body.String(), "docs/a") || strings.Contains(w.Body.String(), "docs/b") {
		t.Errorf("listing = %q, want only the first member", w.Body.String())
	}

	if len(f.asked) != 1 || f.asked[0] != "a" {
		t.Errorf("members asked = %v, want only [a]", f.asked)
	}
}
