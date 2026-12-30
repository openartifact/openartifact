// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package curation

import (
	"strings"
	"testing"
	"time"
)

func glob(pattern, s string) bool { return globRunes([]rune(pattern), []rune(s)) }

func TestGlob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		pattern, s string
		want       bool
	}{
		{"left-pad", "left-pad", true},
		{"left-pad", "left-pads", false},
		{"*", "", true},
		{"*", "anything/at:all", true},
		{"@types/*", "@types/node", true},
		{"@types/*", "@babel/core", false},
		{"org.apache.*:commons-*", "org.apache.commons:commons-lang3", true},
		{"1.?.0", "1.2.0", true},
		{"1.?.0", "1.12.0", false},
		{"?", "", false},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXbYY", false},
		{"*-rc*", "2.0.0-rc.1", true},
		{"**", "x", true},
		{"a*", "A", false},
		{"é?", "éx", true},
		{"", "", true},
		{"", "x", false},
	}

	for _, tt := range tests {
		if got := glob(tt.pattern, tt.s); got != tt.want {
			t.Errorf("glob(%q, %q) = %v, want %v", tt.pattern, tt.s, got, tt.want)
		}
	}
}

func TestGlobIsLinearEnough(t *testing.T) {
	t.Parallel()

	start := time.Now()

	if glob(strings.Repeat("a*", 40)+"b", strings.Repeat("a", 4000)) {
		t.Fatal("unexpected match")
	}

	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("pathological pattern took %v", d)
	}
}

func TestNormalizePackage(t *testing.T) {
	t.Parallel()

	tests := []struct{ format, in, want string }{
		{"pypi", "Django_REST.framework", "django-rest-framework"},
		{"pypi", "a--b__c", "a-b-c"},
		{"npm", "@Scope/Name", "@scope/name"},
		{"cargo", "Serde_Json", "serde-json"},
		{"nuget", "Newtonsoft.Json", "newtonsoft.json"},
		{"swift", "Mona.LinkedList", "mona.linkedlist"},
		{"go", "github.com/Foo/Bar", "github.com/Foo/Bar"},
		{"maven", "org.Apache:Commons", "org.Apache:Commons"},
		{"helm", "Nginx", "Nginx"},
	}

	for _, tt := range tests {
		if got := NormalizePackage(tt.format, tt.in); got != tt.want {
			t.Errorf("NormalizePackage(%q, %q) = %q, want %q", tt.format, tt.in, got, tt.want)
		}
	}
}

func TestValidateRule(t *testing.T) {
	t.Parallel()

	good := Rule{Action: ActionBlock, Package: "left-pad", Version: "1.*", Reason: "supply chain incident"}
	if err := ValidateRule(&good); err != nil {
		t.Fatalf("valid rule rejected: %v", err)
	}

	tests := map[string]func(r *Rule){
		"action":        func(r *Rule) { r.Action = "deny" },
		"empty package": func(r *Rule) { r.Package = "  " },
		"long package":  func(r *Rule) { r.Package = strings.Repeat("a", MaxPackagePattern+1) },
		"long version":  func(r *Rule) { r.Version = strings.Repeat("1", MaxVersionPattern+1) },
		"long reason":   func(r *Rule) { r.Reason = strings.Repeat("r", MaxReason+1) },
		"space":         func(r *Rule) { r.Package = "left pad" },
		"control":       func(r *Rule) { r.Version = "1.0\n" },
		"reason ctrl":   func(r *Rule) { r.Reason = "a\x00b" },
	}

	for name, mutate := range tests {
		r := good
		mutate(&r)

		if err := ValidateRule(&r); err == nil {
			t.Errorf("%s: invalid rule accepted", name)
		}
	}
}

func rules(rs ...Rule) []Rule { return rs }

func block(pkg, version string) Rule {
	return Rule{ID: "b-" + pkg + version, Action: ActionBlock, Package: pkg, Version: version, Reason: "no"}
}

func allow(pkg, version string) Rule {
	return Rule{ID: "a-" + pkg + version, Action: ActionAllow, Package: pkg, Version: version}
}

func TestSetEvaluate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		format      string
		mode        string
		rules       []Rule
		pkg, ver    string
		hidden      bool
		exemptByID  string
		blockedByID string
	}{
		{name: "off ignores rules", format: "npm", mode: ModeOff, rules: rules(block("*", "")), pkg: "x", ver: "1"},
		{name: "denylist blocks one version", format: "npm", mode: ModeDenylist, rules: rules(block("left-pad", "1.3.0")),
			pkg: "left-pad", ver: "1.3.0", hidden: true, blockedByID: "b-left-pad1.3.0"},
		{name: "denylist keeps other version", format: "npm", mode: ModeDenylist, rules: rules(block("left-pad", "1.3.0")),
			pkg: "left-pad", ver: "1.2.0"},
		{name: "empty version pattern blocks all", format: "npm", mode: ModeDenylist, rules: rules(block("left-pad", "")),
			pkg: "left-pad", ver: "9.9.9", hidden: true, blockedByID: "b-left-pad"},
		{name: "denylist glob package", format: "npm", mode: ModeDenylist, rules: rules(block("@evil/*", "")),
			pkg: "@evil/thing", ver: "1.0.0", hidden: true, blockedByID: "b-@evil/*"},
		{name: "block beats allow in denylist", format: "npm", mode: ModeDenylist,
			rules: rules(allow("left-pad", ""), block("left-pad", "1.3.0")), pkg: "left-pad", ver: "1.3.0",
			hidden: true, blockedByID: "b-left-pad1.3.0"},
		{name: "allow exempts in denylist", format: "npm", mode: ModeDenylist, rules: rules(allow("left-pad", "1.4.*")),
			pkg: "left-pad", ver: "1.4.1", exemptByID: "a-left-pad1.4.*"},
		{name: "allowlist hides unlisted", format: "npm", mode: ModeAllowlist, rules: rules(allow("left-pad", "")),
			pkg: "lodash", ver: "4.0.0", hidden: true},
		{name: "allowlist serves listed", format: "npm", mode: ModeAllowlist, rules: rules(allow("left-pad", "")),
			pkg: "left-pad", ver: "1.0.0", exemptByID: "a-left-pad"},
		{name: "allowlist empty hides all", format: "npm", mode: ModeAllowlist, pkg: "left-pad", ver: "1", hidden: true},
		{name: "block beats allow in allowlist", format: "npm", mode: ModeAllowlist,
			rules: rules(allow("left-pad", ""), block("left-pad", "1.3.0")), pkg: "left-pad", ver: "1.3.0",
			hidden: true, blockedByID: "b-left-pad1.3.0"},
		{name: "pypi normalizes name", format: "pypi", mode: ModeDenylist, rules: rules(block("Django_Rest", "")),
			pkg: "django-rest", ver: "1", hidden: true, blockedByID: "b-Django_Rest"},
		{name: "pypi normalizes candidate", format: "pypi", mode: ModeDenylist, rules: rules(block("django-rest", "")),
			pkg: "Django.REST", ver: "1", hidden: true, blockedByID: "b-django-rest"},
		{name: "go is case sensitive", format: "go", mode: ModeDenylist, rules: rules(block("github.com/Foo/*", "")),
			pkg: "github.com/foo/bar", ver: "v1.0.0"},
		{name: "go version keeps v", format: "go", mode: ModeDenylist, rules: rules(block("github.com/foo/bar", "v1.*")),
			pkg: "github.com/foo/bar", ver: "v1.2.3", hidden: true, blockedByID: "b-github.com/foo/barv1.*"},
		{
			name:        "maven coordinates",
			format:      "maven",
			mode:        ModeDenylist,
			rules:       rules(block("org.apache.logging.log4j:log4j-core", "2.14.*")),
			pkg:         "org.apache.logging.log4j:log4j-core",
			ver:         "2.14.1",
			hidden:      true,
			blockedByID: "b-org.apache.logging.log4j:log4j-core2.14.*",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v := NewSet(tt.format, tt.mode, tt.rules).Evaluate(tt.pkg, tt.ver)
			if v.Hidden != tt.hidden {
				t.Fatalf("hidden = %v, want %v (%+v)", v.Hidden, tt.hidden, v)
			}

			if tt.blockedByID != "" && (v.Rule == nil || v.Rule.ID != tt.blockedByID) {
				t.Errorf("blocking rule = %+v, want %s", v.Rule, tt.blockedByID)
			}

			if tt.exemptByID != "" && (!v.ExemptMinAge || v.AllowRule == nil || v.AllowRule.ID != tt.exemptByID) {
				t.Errorf("exemption = %+v, want rule %s", v, tt.exemptByID)
			}

			if tt.exemptByID == "" && v.ExemptMinAge {
				t.Errorf("unexpected exemption: %+v", v)
			}
		})
	}
}

func TestGateMinAgeAndCuration(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Hour)
	old := now.Add(-100 * time.Hour)

	t.Run("min age only", func(t *testing.T) {
		t.Parallel()

		g := NewGate("npm", ModeOff, nil, 48, now)
		if hidden, h := g.Hidden("p", "1", fresh); !hidden || h.Source != SourceMinAge || !h.Until.Equal(fresh.Add(48*time.Hour)) {
			t.Errorf("fresh version: hidden=%v hold=%+v", hidden, h)
		}

		if hidden, _ := g.Hidden("p", "1", old); hidden {
			t.Error("old version hidden")
		}

		if hidden, _ := g.Hidden("p", "1", time.Time{}); hidden {
			t.Error("undated version hidden")
		}
	})

	t.Run("allow exempts the minimum age", func(t *testing.T) {
		t.Parallel()

		g := NewGate("npm", ModeDenylist, rules(allow("urgent", "")), 48, now)
		if hidden, _ := g.Hidden("urgent", "1", fresh); hidden {
			t.Error("allowed fresh version hidden by the minimum age")
		}

		if hidden, _ := g.Hidden("other", "1", fresh); !hidden {
			t.Error("fresh version without allow rule not hidden")
		}
	})

	t.Run("allow rules are inert in mode off", func(t *testing.T) {
		t.Parallel()

		g := NewGate("npm", ModeOff, rules(allow("urgent", "")), 48, now)
		if hidden, _ := g.Hidden("urgent", "1", fresh); !hidden {
			t.Error("mode off must not exempt")
		}
	})

	t.Run("block wins over exemption and reports a curation hold", func(t *testing.T) {
		t.Parallel()

		g := NewGate("npm", ModeDenylist, rules(allow("p", ""), block("p", "1")), 48, now)

		hidden, h := g.Hidden("p", "1", old)
		if !hidden || h.Source != SourceCuration || h.Rule == nil || !strings.Contains(h.Detail, "no") {
			t.Errorf("hidden=%v hold=%+v", hidden, h)
		}
	})

	t.Run("allowlist names the allowlist", func(t *testing.T) {
		t.Parallel()

		g := NewGate("npm", ModeAllowlist, rules(allow("p", "")), 0, now)

		hidden, h := g.Hidden("q", "1", time.Time{})
		if !hidden || h.Rule != nil || !strings.Contains(h.Detail, "allowlist") {
			t.Errorf("hidden=%v hold=%+v", hidden, h)
		}
	})
}

func TestGateStamp(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

	if got := NewGate("npm", ModeOff, nil, 0, now).Stamp(); got != "" {
		t.Errorf("inactive gate stamp = %q, want empty", got)
	}

	if NewGate("npm", ModeOff, nil, 0, now).Active() {
		t.Error("inactive gate reports Active")
	}

	age := NewGate("npm", ModeOff, nil, 24, now)
	if age.Stamp() == NewGate("npm", ModeOff, nil, 48, now).Stamp() {
		t.Error("stamp ignores the threshold")
	}

	if age.Stamp() != NewGate("npm", ModeOff, nil, 24, now.Add(StampBucket-time.Second)).Stamp() {
		t.Error("stamp changes inside a bucket")
	}

	if age.Stamp() == NewGate("npm", ModeOff, nil, 24, now.Add(StampBucket)).Stamp() {
		t.Error("stamp stays across buckets")
	}

	a := NewGate("npm", ModeDenylist, rules(block("p", "")), 0, now)
	b := NewGate("npm", ModeDenylist, rules(block("q", "")), 0, now)
	c := NewGate("npm", ModeAllowlist, rules(block("p", "")), 0, now)

	if a.Stamp() == "" || a.Stamp() == b.Stamp() || a.Stamp() == c.Stamp() {
		t.Errorf("curation stamps do not tell rule sets apart: %q %q %q", a.Stamp(), b.Stamp(), c.Stamp())
	}

	if a.Stamp() != NewGate("npm", ModeDenylist, rules(block("p", "")), 0, now.Add(time.Hour)).Stamp() {
		t.Error("curation-only stamp depends on time")
	}
}

// TestPyPIVersionSpellings: pip reads many spellings as one version, and a file
// name may use any of them; a rule for a version must hold every spelling of
// it, and the local builds "==version" also selects.
func TestPyPIVersionSpellings(t *testing.T) {
	block := func(version string) *Set {
		return NewSet("pypi", ModeDenylist, []Rule{{ID: "r", Action: ActionBlock, Package: "acme", Version: version}})
	}

	for _, tc := range []struct {
		rule      string
		blocked   []string
		available []string
	}{
		// The report: a plain version.
		{"2.0.0",
			[]string{"2.0.0", "2.0", "2", "2.0.0.0", "02.0.0", "v2.0.0", "V2.0.0", "2.0.0+evil", "2.0+cpu.1"},
			[]string{"2.0.1", "2.0.0.post1", "2.0.0rc1", "2.0.0.dev1", "1!2.0.0", "20.0"}},
		// Written in a non-canonical spelling, it means the same release.
		{"v2.0", []string{"2.0.0", "2", "2.0.0+evil"}, []string{"2.0.1"}},
		{"1.0.0-RC1", []string{"1.0.0rc1", "1.0rc1", "1.0.0.RC.1", "1.0.0-rc1"}, []string{"1.0.0", "1.0.0rc2"}},
		// A local version blocks that build only.
		{"2.0.0+cpu", []string{"2.0.0+cpu", "2.0+CPU"}, []string{"2.0.0", "2.0.0+cu121"}},
		// Globs: matched against the spelling (lowercased) and the canonical
		// form. "2.0.*" keeps matching through the spelling, though the
		// canonical form drops trailing zeros; a release spelled "2.0" has
		// canonical form "2" and is not matched (documented).
		{"2.0.*", []string{"2.0.0", "2.0.5", "2.0.0.post1", "2.0.0RC1", "2.0.0+cpu"}, []string{"2.1.0", "2.0", "20.0"}},
		{"*rc*", []string{"1.0.0RC1", "1.0c1"}, []string{"1.0.0"}},
		// Not a PEP 440 version: matched as written, ignoring case.
		{"nightly", []string{"nightly", "Nightly"}, []string{"1.0", "nightly2"}},
	} {
		s := block(tc.rule)

		for _, v := range tc.blocked {
			if !s.Evaluate("acme", v).Hidden {
				t.Errorf("rule %q: %q is not blocked", tc.rule, v)
			}
		}

		for _, v := range tc.available {
			if s.Evaluate("acme", v).Hidden {
				t.Errorf("rule %q: %q is blocked", tc.rule, v)
			}
		}
	}

	// Allowlist: an allow rule admits every spelling of the release, and a
	// block rule on any spelling still wins.
	allow := NewSet("pypi", ModeAllowlist, []Rule{
		{ID: "a", Action: ActionAllow, Package: "acme", Version: "2.0.0"},
		{ID: "b", Action: ActionBlock, Package: "acme", Version: "2.0.0+evil"},
	})

	for v, hidden := range map[string]bool{"2.0": false, "v2.0.0": false, "2.0.0+evil": true, "2.0.1": true} {
		if got := allow.Evaluate("acme", v).Hidden; got != hidden {
			t.Errorf("allowlist: %q hidden = %v, want %v", v, got, hidden)
		}
	}

	// Other formats compare versions as written (composer: see
	// TestComposerVersionSpellings).
	npm := NewSet("npm", ModeDenylist, []Rule{{ID: "r", Action: ActionBlock, Package: "acme", Version: "2.0.0"}})
	if npm.Evaluate("acme", "2.0").Hidden || !npm.Evaluate("acme", "2.0.0").Hidden {
		t.Error("an npm rule is not matched as written")
	}
}

// TestComposerVersionSpellings: Composer compares versions in normalized form,
// so a rule for a version must hold every spelling that normalizes to it.
func TestComposerVersionSpellings(t *testing.T) {
	block := func(version string) *Set {
		return NewSet("composer", ModeDenylist, []Rule{{ID: "r", Action: ActionBlock, Package: "acme/lib", Version: version}})
	}

	for _, tc := range []struct {
		rule      string
		blocked   []string
		available []string
	}{
		// The report: a plain version.
		{"1.1.0",
			[]string{"1.1.0", "v1.1.0", "V1.1.0", "1.1", "1.1.0.0", "1.1.0+build1", " 1.1.0 "},
			[]string{"1.1.1", "1.1.0-RC1", "1.1.0.1", "1.10.0", "11.0", "dev-1.1.0"}},
		// Written in another spelling, it means the same version.
		{"v1.1", []string{"1.1.0", "1.1.0.0"}, []string{"1.1.1"}},
		// Stability modifiers in any case and abbreviation.
		{"1.1.0-RC1", []string{"1.1.0-rc1", "v1.1.0RC1", "1.1.0.0-RC1"}, []string{"1.1.0", "1.1.0-rc2", "1.1.0-beta1"}},
		{"1.1.0-beta", []string{"1.1.0-b", "1.1.0-BETA"}, []string{"1.1.0"}},
		// "stable" is no modifier at all, in any case, from either side.
		{"1.1.0", []string{"1.1.0-stable", "1.1.0-STABLE", "v1.1.0-Stable"}, nil},
		{"1.1.0-STABLE", []string{"1.1.0", "1.1.0-stable", "1.1"}, []string{"1.1.0-RC1"}},
		// Branch aliases.
		{"dev-master", []string{"dev-master", "master", "DEV-master"}, []string{"dev-main"}},
		// Globs: matched against the spelling (lowercased) and the normalized
		// form.
		{"1.1.*", []string{"1.1.0", "v1.1.5", "1.1", "1.1.0-RC1"}, []string{"1.10.0", "1.2.0", "11.0"}},
		{"*-rc*", []string{"1.0.0-RC1", "v2.0RC3"}, []string{"1.0.0"}},
		// Not a Composer version: matched as written, ignoring case.
		{"not a version", []string{"not a version", "Not A Version"}, []string{"1.1.0"}},
	} {
		s := block(tc.rule)

		for _, v := range tc.blocked {
			if !s.Evaluate("acme/lib", v).Hidden {
				t.Errorf("rule %q: %q is not blocked", tc.rule, v)
			}
		}

		for _, v := range tc.available {
			if s.Evaluate("acme/lib", v).Hidden {
				t.Errorf("rule %q: %q is blocked", tc.rule, v)
			}
		}
	}

	// Allowlist: an allow rule admits every spelling of the version, and a
	// block rule on any spelling still wins.
	allow := NewSet("composer", ModeAllowlist, []Rule{
		{ID: "a", Action: ActionAllow, Package: "acme/lib", Version: "1.*"},
		{ID: "b", Action: ActionBlock, Package: "acme/lib", Version: "1.1.0"},
	})

	for v, hidden := range map[string]bool{"1.0": false, "v1.2.0": false, "v1.1.0": true, "1.1": true, "2.0.0": true} {
		if got := allow.Evaluate("acme/lib", v).Hidden; got != hidden {
			t.Errorf("allowlist: %q hidden = %v, want %v", v, got, hidden)
		}
	}
}

func TestSetCanHide(t *testing.T) {
	allow := Rule{Action: ActionAllow, Package: "lib"}
	block := Rule{Action: ActionBlock, Package: "lib", Version: "1.0.0"}

	for name, tc := range map[string]struct {
		mode             string
		rules            []Rule
		any, lib, otherP bool
	}{
		"off":                     {mode: ModeOff, rules: []Rule{block}},
		"denylist without rules":  {mode: ModeDenylist},
		"denylist of allow rules": {mode: ModeDenylist, rules: []Rule{allow}},
		"denylist with a block":   {mode: ModeDenylist, rules: []Rule{block}, any: true, lib: true},
		"allowlist without rules": {mode: ModeAllowlist, any: true, lib: true, otherP: true},
		"allowlist of all of lib": {mode: ModeAllowlist, rules: []Rule{allow}, any: true, otherP: true},
		"allowlist of lib at *":   {mode: ModeAllowlist, rules: []Rule{{Action: ActionAllow, Package: "lib", Version: "*"}}, any: true, otherP: true},
		"allowlist of lib at **":  {mode: ModeAllowlist, rules: []Rule{{Action: ActionAllow, Package: "lib", Version: "**"}}, any: true, otherP: true},
		"allowlist of lib at 1.*": {mode: ModeAllowlist, rules: []Rule{{Action: ActionAllow, Package: "lib", Version: "1.*"}}, any: true, lib: true, otherP: true},
		"allowlist, one blocked":  {mode: ModeAllowlist, rules: []Rule{allow, block}, any: true, lib: true, otherP: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewSet("npm", tc.mode, tc.rules)
			if got := [3]bool{s.CanHide(), s.CanHidePackage("lib"), s.CanHidePackage("other")}; got != [3]bool{tc.any, tc.lib, tc.otherP} {
				t.Errorf("CanHide, CanHidePackage(lib), CanHidePackage(other) = %v", got)
			}
		})
	}
}
