// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "testing"

func TestPasswordChangeRequired(t *testing.T) {
	for _, flag := range []bool{false, true} {
		for _, hash := range []*string{nil, new("fixture-hash"), new("")} {
			u := &User{MustChangePassword: flag, PasswordHash: hash, ProviderSlug: new("fixture")}
			if got, want := u.PasswordChangeRequired(), flag && hash != nil; got != want {
				t.Errorf("flag=%v, local password=%v: requirement=%v, want %v", flag, hash != nil, got, want)
			}
		}
	}
}
