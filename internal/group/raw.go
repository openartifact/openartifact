// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package group

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
)

// maxRawListBytes bounds one member's directory listing held in memory.
const maxRawListBytes = 16 << 20

// RawHooks is the raw group: a listing comes from the first member that has
// files under the prefix; every other path is first-hit. Lists are not merged.
var RawHooks = Hooks{ //nolint:gochecknoglobals // immutable format hook value
	ServeMerged: func(
		h *Handler,
		w http.ResponseWriter,
		r *http.Request,
		grp *models.Repository,
		relPath string,
		readable []*models.Repository,
		be Backend,
	) bool {
		if !rawListingPath(relPath) {
			return false
		}

		h.serveRawListing(w, r, readable, relPath, be)

		return true
	},
}

func rawListingPath(relPath string) bool {
	return relPath == "" || strings.HasSuffix(relPath, "/")
}

// serveRawListing answers a directory listing from the first member that has
// files under the prefix. A member whose listing is empty is passed over, so a
// later member's files stay visible. When no member has files the group
// answers [], the same as a hosted repository.
func (h *Handler) serveRawListing(
	w http.ResponseWriter,
	r *http.Request,
	members []*models.Repository,
	relPath string,
	be Backend,
) {
	sess := h.newSession(r.Context())
	defer sess.release()

	failed := false

	for _, m := range members {
		a := h.askMember(sess, memberGetRequest(r), m, relPath, maxRawListBytes, be)
		if a.failed {
			failed = true
			continue
		}

		if !a.found || rawListingEmpty(a.body) {
			continue
		}

		ct := a.contentType
		if ct == "" {
			ct = "application/json"
		}

		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)

		if r.Method != http.MethodHead {
			_, _ = w.Write(a.body)
		}

		return
	}

	if failed {
		http.Error(w, "member repository error", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("[]\n"))
	}
}

func rawListingEmpty(body []byte) bool {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || bytes.Equal(body, []byte("null")) {
		return true
	}

	var items []json.RawMessage
	if err := json.Unmarshal(body, &items); err != nil {
		return false
	}

	return len(items) == 0
}
