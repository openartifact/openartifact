// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/pkg/xbps"
	"github.com/openartifact/openartifact/pkg/xbps/xbpstest"
)

func TestReadProps(t *testing.T) {
	raw := xbpstest.Package(t, "hello", "1.2_3", "x86_64", xbps.Dict{"installed_size": int64(1234)})

	props, err := xbps.ReadProps(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	pkg, err := xbps.ParseProps(props)
	if err != nil {
		t.Fatal(err)
	}

	if pkg.Name != "hello" || pkg.Version != "1.2_3" || pkg.Pkgver != "hello-1.2_3" || pkg.Arch != "x86_64" {
		t.Fatalf("package = %+v", pkg)
	}

	if props.Int("installed_size") != 1234 {
		t.Fatalf("installed_size = %v", props["installed_size"])
	}
}

func TestReadPropsRejects(t *testing.T) {
	t.Run("garbage", func(t *testing.T) {
		if _, err := xbps.ReadProps(strings.NewReader("not an archive at all")); err == nil {
			t.Error("garbage accepted")
		}
	})

	t.Run("empty", func(t *testing.T) {
		if _, err := xbps.ReadProps(strings.NewReader("")); !errors.Is(err, xbps.ErrNotArchive) {
			t.Errorf("err = %v, want ErrNotArchive", err)
		}
	})

	for name, props := range map[string]xbps.Dict{
		"no pkgver":        {"architecture": "x86_64"},
		"bad arch":         {"pkgver": "a-1_1", "architecture": "X86 64"},
		"name mismatch":    {"pkgver": "a-1_1", "pkgname": "b", "architecture": "noarch"},
		"version mismatch": {"pkgver": "a-1_1", "version": "2_1", "architecture": "noarch"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := xbps.ParseProps(props); !errors.Is(err, xbps.ErrBadProps) {
				t.Errorf("err = %v, want ErrBadProps", err)
			}
		})
	}
}
