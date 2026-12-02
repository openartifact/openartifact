// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package integration_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// fuzzTarget is how .clusterfuzzlite/build.sh finds a fuzz target.
	fuzzTarget = regexp.MustCompile(`(?m)^func Fuzz[A-Za-z0-9_]*\([A-Za-z_]+ \*testing\.F\)`)
	// externalTestPackage is a file build.sh deletes before it builds: the
	// OSS-Fuzz Go build compiles a package's test files as ordinary sources.
	externalTestPackage = regexp.MustCompile(`(?m)^package [A-Za-z0-9_]+_test$`)
)

// TestFuzzTargetsAreInThePackage keeps every fuzz target buildable by the
// nightly ClusterFuzzLite batch: build.sh removes the files of an external test
// package (package x_test) first, so a target declared in one vanishes and the
// whole batch build fails ("could not find the function"). Declare fuzz
// targets in the package itself.
func TestFuzzTargetsAreInThePackage(t *testing.T) {
	t.Parallel()

	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			switch d.Name() {
			case ".git", "web", "node_modules":
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		if externalTestPackage.Match(src) {
			for _, m := range fuzzTarget.FindAll(src, -1) {
				t.Errorf("%s: %s is in an external test package, which the fuzz build removes; "+
					"move it to a test file of the package itself", path, m)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
