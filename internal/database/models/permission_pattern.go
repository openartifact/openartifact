// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// ErrEmptyPattern is returned for an empty repository filter or path pattern.
var ErrEmptyPattern = errors.New("pattern must not be empty")

// CompilePattern compiles a repository filter or path pattern exactly the way
// the evaluator matches it: "*" is shorthand for ".*", an empty pattern is
// rejected, and the expression is anchored so it must match the whole value
// ("dev" no longer matches "devops"). The API validates with this function so
// what is accepted at write time is what is enforced at request time.
func CompilePattern(pattern string) (*regexp.Regexp, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, ErrEmptyPattern
	}

	if pattern == "*" {
		pattern = ".*"
	}

	return regexp.Compile(`^(?:` + pattern + `)$`)
}

// GrantsGlobalAdmin reports whether the target makes its holders global admins:
// it grants "manage" and both patterns match the empty repository name and
// path, which is what the permission evaluator asks for a global "manage". A
// target with an unusable pattern grants nothing.
func (t *PermissionTarget) GrantsGlobalAdmin() bool {
	if !slices.Contains(t.Actions, "manage") {
		return false
	}

	for _, pattern := range []string{t.RepositoryFilter, t.PathPattern} {
		re, err := CompilePattern(pattern)
		if err != nil || !re.MatchString("") {
			return false
		}
	}

	return true
}
