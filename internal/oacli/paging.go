// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

// listPage is the paging part of a package listing answer. The server stops
// counting at 10000 matches, so Total can be too low; HasMore says whether the
// listing goes on. Servers older than the cap count exactly and send no HasMore.
type listPage struct {
	Total   int   `json:"total"`
	HasMore *bool `json:"has_more"`
}

// last reports whether a page with this many rows ends the listing, seen being
// the rows read so far, this page included.
func (p listPage) last(rows, seen int) bool {
	switch {
	case rows == 0:
		return true
	case p.HasMore != nil:
		return !*p.HasMore
	}

	return seen >= p.Total
}
