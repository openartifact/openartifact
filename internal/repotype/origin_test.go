// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package repotype

import "testing"

func TestUpstreamOriginHost(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"https://a.example":               "a.example",
		"http://A.example/":               "A.example",
		"https://a.example:443":           "a.example:443",
		"https://my_host.example:8443":    "my_host.example:8443",
		"https://xn--mnchen-3ya.example":  "xn--mnchen-3ya.example",
		"https://[2606:4700::1111]:8443/": "[2606:4700::1111]:8443",
		"":                                "",
		"a.example":                       "",
		"ftp://a.example":                 "",
		"https://":                        "",
		"https://u:p@a.example":           "",
		"https://a.example/dir":           "",
		"https://a.example?x=1":           "",
		"https://a.example?":              "",
		"https://a.example#":              "",
		"https://a.example$(id)":          "",
		"https://a.example;id":            "",
		"https://a.example&id":            "",
		"https://a.example'":              "",
	} {
		if got, ok := UpstreamOriginHost(raw); got != want || ok != (want != "") {
			t.Errorf("UpstreamOriginHost(%q) = %q, %v, want %q", raw, got, ok, want)
		}
	}
}
