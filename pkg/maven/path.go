// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

var errInvalidPath = errors.New("invalid maven repository path: need at least 3 segments")

func RepositoryPath(c Coordinate) string {
	groupPath := strings.ReplaceAll(c.GroupID, ".", "/")

	maybeClassifier := ""
	if c.Classifier != "" {
		maybeClassifier = "-" + c.Classifier
	}

	return groupPath + "/" + c.ArtifactID + "/" + c.Version + "/" +
		c.ArtifactID + "-" + c.Version + maybeClassifier + "." + c.Extension
}

func ParseRepositoryPath(path string) (string, string, string, string, error) {
	parts := strings.Split(path, "/")
	if len(parts) < 3 {
		return "", "", "", "", errInvalidPath
	}

	filename := parts[len(parts)-1]
	version := parts[len(parts)-2]
	artifactID := parts[len(parts)-3]
	groupPath := strings.Join(parts[:len(parts)-3], "/")

	return groupPath, artifactID, version, filename, nil
}

// PackageDir is the repository directory of the package "groupId:artifactId";
// ok is false for any other string, and for a name that would not stay one path
// below the repository root (an empty, "." or ".." segment, a separator or a
// control character).
func PackageDir(name string) (string, bool) {
	group, artifact, found := strings.Cut(name, ":")
	if !found || strings.ContainsAny(name, `/\`) || strings.Contains(artifact, ":") ||
		strings.ContainsFunc(name, unicode.IsControl) || artifact == "" || artifact == "." || artifact == ".." {
		return "", false
	}

	if slices.Contains(strings.Split(group, "."), "") {
		return "", false
	}

	return strings.ReplaceAll(group, ".", "/") + "/" + artifact, true
}
