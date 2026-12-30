// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package licensemeta

import "testing"

func TestParseIvyCharset(t *testing.T) {
	res, err := parseIvy(`<?xml version="1.0" encoding="ISO-8859-1"?><ivy-module><info><license name="MIT"/></info></ivy-module>`)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Licenses) != 1 || res.Licenses[0] != "MIT" {
		t.Errorf("licenses = %v, want [MIT]", res.Licenses)
	}
}
