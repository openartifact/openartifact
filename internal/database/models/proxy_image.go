// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// ProxyImageOptions selects a page of the images a docker proxy has cached.
type ProxyImageOptions struct {
	RepoID string
	// Query is a case-insensitive substring of the image name or a tag.
	Query string
	// ByPulled sorts by the last pull instead of by name.
	ByPulled   bool
	Descending bool
	Page       int
	Limit      int
	// MaxManifests is how many manifests are read of each image.
	MaxManifests int
}

// ProxyImage is an image a docker proxy has cached.
type ProxyImage struct {
	Name     string
	TagCount int64
	// SizeBytes is the size of the cached layers and configs.
	SizeBytes    int64
	LastPulledAt time.Time
	// Manifests are the cached tags, last pulled first, and after them the
	// manifests cached by digest.
	Manifests []ProxyImageManifest
}

// ProxyImageManifest is a cached manifest of an image.
type ProxyImageManifest struct {
	// ID is the id of the cached file.
	ID string
	// Ref is the tag or digest it was pulled by.
	Ref          string
	IsTag        bool
	Digest       string
	MediaType    string
	LastPulledAt time.Time
}
