// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"errors"
	"path"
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

func ParseRepositoryPath(repoPath string) (string, string, string, string, error) {
	parts := strings.Split(repoPath, "/")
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

// SplitMetadataPath splits the path of a maven-metadata.xml or of one of its
// checksum files into the path of the document and the checksum suffix ("" for
// the document itself); ok is false for any other path.
func SplitMetadataPath(p string) (string, string, bool) {
	p = strings.TrimPrefix(p, "/")

	for _, suffix := range []string{"", ".md5", ".sha1", ".sha256", ".sha512"} {
		if doc, found := strings.CutSuffix(p, suffix); found && path.Base(doc) == "maven-metadata.xml" {
			return doc, suffix, true
		}
	}

	return "", "", false
}
