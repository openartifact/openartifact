// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// nexusConfigFormats maps a Nexus 3 repository format to an OpenArtifact one;
// a format that is missing has no equivalent.
//
//nolint:gochecknoglobals // immutable lookup table
var nexusConfigFormats = map[string]string{
	"maven2": "maven", "npm": "npm", "pypi": "pypi", "docker": "docker", "raw": "raw", "apt": "deb", "yum": "rpm",
	"nuget": "nuget", "rubygems": "rubygems", "helm": "helm", "go": "go", "cargo": "cargo", "conda": "conda",
	"conan": "conan", "r": "cran", "p2": "p2", "cocoapods": "cocoapods", "gitlfs": "gitlfs", "composer": "composer",
	"huggingfacerepo": "huggingface", "huggingface": "huggingface", "ansiblegalaxy": "ansible", "apk": "apk",
}

// nexusConfig reads the configuration of a Nexus 3 server.
type nexusConfig struct{ http *sourceHTTP }

type nexusRepoEntry struct {
	Name       string `json:"name"`
	Format     string `json:"format"`
	Type       string `json:"type"`
	Attributes struct {
		Proxy struct {
			RemoteURL string `json:"remoteUrl"`
		} `json:"proxy"`
	} `json:"attributes"`
}

type nexusRepoDetail struct {
	Storage struct {
		WritePolicy string `json:"writePolicy"`
	} `json:"storage"`
	Cleanup *struct {
		PolicyNames []string `json:"policyNames"`
	} `json:"cleanup"`
	Proxy struct {
		RemoteURL      string `json:"remoteUrl"`
		ContentMaxAge  int    `json:"contentMaxAge"`
		MetadataMaxAge int    `json:"metadataMaxAge"`
	} `json:"proxy"`
	NegativeCache struct {
		Enabled bool `json:"enabled"`
		TTL     int  `json:"timeToLive"`
	} `json:"negativeCache"`
	HTTPClient struct {
		Authentication *struct {
			Username string `json:"username"`
		} `json:"authentication"`
	} `json:"httpClient"`
	Group struct {
		MemberNames    []string `json:"memberNames"`
		WritableMember string   `json:"writableMember"`
	} `json:"group"`
}

type nexusUser struct {
	UserID       string   `json:"userId"`
	FirstName    string   `json:"firstName"`
	LastName     string   `json:"lastName"`
	EmailAddress string   `json:"emailAddress"`
	Source       string   `json:"source"`
	Status       string   `json:"status"`
	Roles        []string `json:"roles"`
}

type nexusRole struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Privileges  []string `json:"privileges"`
	Roles       []string `json:"roles"`
}

type nexusPrivilege struct {
	Type            string   `json:"type"`
	Name            string   `json:"name"`
	Actions         []string `json:"actions"`
	Format          string   `json:"format"`
	Repository      string   `json:"repository"`
	ContentSelector string   `json:"contentSelector"`
	Pattern         string   `json:"pattern"`
}

const nexusAPI = "/service/rest/v1"

// nexusBuiltinUsers are not exported: every instance has them.
var nexusBuiltinUsers = []string{"admin", "anonymous"} //nolint:gochecknoglobals // immutable list

func (n *nexusConfig) get(ctx context.Context, path string, v any) error {
	return n.http.getJSON(ctx, n.http.resolve(path), v)
}

func (n *nexusConfig) read(ctx context.Context) (*foreignResult, error) {
	res := &foreignResult{}

	var entries []nexusRepoEntry
	if err := n.get(ctx, nexusAPI+"/repositories", &entries); err != nil {
		return nil, fmt.Errorf("listing Nexus repositories: %w", err)
	}

	repos := make([]srcRepo, 0, len(entries))
	for _, e := range entries {
		repos = append(repos, n.repo(ctx, e))
	}

	var (
		users []nexusUser
		roles []nexusRole
		privs []nexusPrivilege
	)

	for path, dst := range map[string]any{"/security/users": &users, "/security/roles": &roles, "/security/privileges": &privs} {
		if err := n.get(ctx, nexusAPI+path, dst); err != nil {
			return nil, fmt.Errorf("reading Nexus %s (needs an administrator): %w", path, err)
		}
	}

	var anon struct {
		Enabled bool   `json:"enabled"`
		UserID  string `json:"userId"`
	}

	if err := n.get(ctx, nexusAPI+"/security/anonymous", &anon); err != nil && !errors.Is(err, errNotFound) {
		return nil, fmt.Errorf("reading the Nexus anonymous access setting: %w", err)
	}

	if anon.UserID == "" {
		anon.UserID = "anonymous"
	}

	sec := newNexusSecurity(roles, privs)
	srcFormat := map[string]string{}

	for _, e := range entries {
		srcFormat[e.Name] = e.Format
	}

	exported := buildRepos(res, repos)

	// Anonymous read access is carried as public repositories: the flag grants
	// everyone read access, which is what the anonymous user had.
	if anon.Enabled {
		var public []string

		for _, u := range users {
			if u.UserID != anon.UserID {
				continue
			}

			for _, t := range sec.targets(res, u.Roles, anon.UserID, nil) {
				if f := resolveNexusFilter(t.filter, exported, srcFormat); f != "" && slices.Contains(t.actions, actionRead) {
					public = append(public, exportedNames(exported, func(name, _ string) bool { return filterMatcher(f)(name) })...)
				}
			}
		}

		markPublic(res, public)
	}

	n.security(res, users, roles, sec, exported, srcFormat)

	return res, nil
}

func (n *nexusConfig) repo(ctx context.Context, e nexusRepoEntry) srcRepo {
	r := srcRepo{name: e.Name, srcFormat: e.Format, format: nexusConfigFormats[e.Format]}

	switch e.Type {
	case repoHosted, repoProxy, repoGroup:
		r.repoType = e.Type
	default:
		r.repoType = e.Type // reported by repoUnsupported as an unknown type
		r.format = ""
		r.srcFormat = e.Format + " (" + e.Type + ")"
	}

	var d nexusRepoDetail

	path := nexusAPI + "/repositories/" + url.PathEscape(
		strings.TrimSuffix(e.Format, "2"),
	) + "/" + url.PathEscape(
		e.Type,
	) + "/" + url.PathEscape(
		e.Name,
	)
	if err := n.get(ctx, path, &d); err != nil {
		r.notes = append(r.notes, "the repository settings could not be read ("+err.Error()+"): only the name, format and type are carried")
	}

	switch r.repoType {
	case repoProxy:
		r.upstreamURL = d.Proxy.RemoteURL
		if r.upstreamURL == "" {
			r.upstreamURL = e.Attributes.Proxy.RemoteURL
		}

		if d.HTTPClient.Authentication != nil {
			r.upstreamUser = d.HTTPClient.Authentication.Username
		}

		if d.Proxy.ContentMaxAge > 0 {
			r.cacheTTL = d.Proxy.ContentMaxAge * 60
		} else if d.Proxy.ContentMaxAge < 0 {
			r.notes = append(r.notes, "content never expires in Nexus; OpenArtifact's default cache TTL applies")
		}

		if d.NegativeCache.Enabled {
			r.negTTL = d.NegativeCache.TTL * 60
		}
	case repoGroup:
		r.members = d.Group.MemberNames
		r.deployTarget = d.Group.WritableMember
	default:
		switch d.Storage.WritePolicy {
		case "ALLOW_ONCE":
			r.immutable = true
		case "DENY":
			r.notes = append(
				r.notes,
				"read-only in Nexus (write policy DENY); OpenArtifact has no read-only flag, restrict write access by permission",
			)
		}
	}

	if d.Cleanup != nil && len(d.Cleanup.PolicyNames) > 0 {
		r.notes = append(r.notes, "cleanup policies "+strings.Join(d.Cleanup.PolicyNames, ", ")+
			" are not carried (no REST read): set cleanup_policies by hand")
	}

	return r
}

// nexusSecurity resolves roles and privileges.
type nexusSecurity struct {
	roles map[string]nexusRole
	privs map[string]nexusPrivilege
}

func newNexusSecurity(roles []nexusRole, privs []nexusPrivilege) *nexusSecurity {
	s := &nexusSecurity{roles: map[string]nexusRole{}, privs: map[string]nexusPrivilege{}}
	for _, r := range roles {
		s.roles[r.ID] = r
	}

	for _, p := range privs {
		s.privs[p.Name] = p
	}

	return s
}

// flatten returns the privilege names of a role and of the roles it contains.
func (s *nexusSecurity) flatten(role string, seen map[string]bool) []string {
	if seen[role] {
		return nil
	}

	seen[role] = true
	r := s.roles[role]
	out := slices.Clone(r.Privileges)

	for _, sub := range r.Roles {
		out = append(out, s.flatten(sub, seen)...)
	}

	return out
}

// targets translates the privileges of the given roles into permission
// targets assigned to group (empty group: not assigned). Privileges that cannot
// be translated are reported once in res.
func (s *nexusSecurity) targets(res *foreignResult, roles []string, name string, groups []string) []srcTarget {
	type acc struct {
		actions map[string]bool
		notes   map[string]bool
	}

	byFilter := map[string]*acc{}

	add := func(filter string, actions []string, note string) {
		a := byFilter[filter]
		if a == nil {
			a = &acc{actions: map[string]bool{}, notes: map[string]bool{}}
			byFilter[filter] = a
		}

		for _, x := range actions {
			a.actions[x] = true
		}

		if note != "" {
			a.notes[note] = true
		}
	}

	seen := map[string]bool{}

	var privNames []string

	for _, r := range roles {
		privNames = append(privNames, s.flatten(r, seen)...)
	}

	for _, pn := range uniqSorted(privNames) {
		p, ok := s.privs[pn]
		if !ok {
			continue
		}

		filter, actions, note, why := nexusPrivilegeTarget(p)
		if why != "" {
			s.skipOnce(res, p.Name, why)
			continue
		}

		add(filter, actions, note)
	}

	filters := make([]string, 0, len(byFilter))
	for f := range byFilter {
		filters = append(filters, f)
	}

	sort.Strings(filters)

	out := make([]srcTarget, 0, len(filters))

	for i, f := range filters {
		a := byFilter[f]
		t := srcTarget{name: name, filter: f, pattern: allPattern, groups: groups}

		if len(filters) > 1 {
			t.name = fmt.Sprintf("%s-%d", name, i+1)
		}

		for act := range a.actions {
			t.actions = append(t.actions, act)
		}

		sort.Strings(t.actions)

		for note := range a.notes {
			t.notes = append(t.notes, note)
		}

		sort.Strings(t.notes)

		out = append(out, t)
	}

	return out
}

func (s *nexusSecurity) skipOnce(res *foreignResult, name, why string) {
	for _, e := range res.skipped {
		if e.Kind == kindPrivilege && e.Name == name {
			return
		}
	}

	res.skip(kindPrivilege, name, why)
}

// nexusPrivilegeTarget translates one privilege. The repository filter is
// resolved against the exported repositories later by the caller through
// resolveNexusFilter; here it is "format:repo" encoded as a marker.
func nexusPrivilegeTarget(p nexusPrivilege) (string, []string, string, string) {
	switch p.Type {
	case "repository-view", "repository-admin":
		return nexusViewTarget(p)
	case "repository-content-selector":
		return "", nil, "", "a content selector (CSEL expression) cannot be expressed as a path pattern; " +
			"recreate the restriction by hand with a path_pattern"
	case "wildcard":
		if p.Pattern == "nexus:*" {
			return allPattern, []string{actionRead, actionWrite, actionDelete, actionManage}, "", ""
		}

		return "", nil, "", "a wildcard privilege other than nexus:* has no equivalent"
	}

	return "", nil, "", "a " + p.Type + " privilege is about the Nexus server itself and has no equivalent"
}

func nexusViewTarget(p nexusPrivilege) (string, []string, string, string) {
	set := map[string]bool{}

	for _, a := range p.Actions {
		switch strings.ToUpper(a) {
		case "READ", "BROWSE":
			set[actionRead] = true
		case "ADD", "EDIT":
			set[actionWrite] = true
		case "DELETE":
			set[actionDelete] = true
		case "ALL":
			set[actionRead], set[actionWrite], set[actionDelete] = true, true, true
		}

		if p.Type == "repository-admin" && (strings.EqualFold(a, "EDIT") || strings.EqualFold(a, "ALL")) {
			set[actionManage] = true
		}
	}

	if len(set) == 0 {
		return "", nil, "", "it grants no action OpenArtifact has"
	}

	var actions []string

	for a := range set {
		actions = append(actions, a)
	}

	sort.Strings(actions)

	switch {
	case p.Repository != "*":
		return "\x00" + p.Repository, actions, "", ""
	case p.Format == "*" || p.Format == "":
		return allPattern, actions, "", ""
	}

	// all repositories of one format: the names are resolved by the caller
	return "\x01" + p.Format, actions, "applies to the repositories of that format that exist now; later ones need the pattern widened", ""
}

// resolveNexusFilter turns the markers of nexusPrivilegeTarget into a
// repository_filter over the exported repositories; "" when none is left.
func resolveNexusFilter(marker string, exported, srcFormat map[string]string) string {
	switch {
	case strings.HasPrefix(marker, "\x00"):
		if _, ok := exported[marker[1:]]; ok {
			return repoFilterFor([]string{marker[1:]})
		}

		return ""
	case strings.HasPrefix(marker, "\x01"):
		names := exportedNames(exported, func(name, _ string) bool { return srcFormat[name] == marker[1:] })
		if len(names) == 0 {
			return ""
		}

		return repoFilterFor(names)
	}

	return marker
}

// filterMatcher compiles a repository_filter the way the server evaluates it.
func filterMatcher(filter string) func(string) bool {
	if filter == allPattern {
		return func(string) bool { return true }
	}

	re, err := compileFullMatch(filter)
	if err != nil {
		return func(string) bool { return false }
	}

	return re.MatchString
}

// security adds users, groups and permission targets.
func (n *nexusConfig) security(
	res *foreignResult,
	users []nexusUser,
	roles []nexusRole,
	sec *nexusSecurity,
	exported, srcFormat map[string]string,
) {
	var (
		outUsers   []srcUser
		outGroups  []srcGroup
		outTargets []srcTarget
	)

	groupRole := map[string]bool{}

	for _, r := range roles {
		if strings.HasPrefix(r.ID, "nx-") {
			continue
		}

		groupRole[r.ID] = true

		outGroups = append(outGroups, srcGroup{name: r.ID, description: r.Description})

		for _, t := range sec.targets(res, []string{r.ID}, r.ID, []string{r.ID}) {
			if t.filter = resolveNexusFilter(t.filter, exported, srcFormat); t.filter == "" {
				res.skip("PermissionTarget", t.name, "none of the repositories it applies to is carried over")
				continue
			}

			outTargets = append(outTargets, t)
		}
	}

	for _, u := range users {
		if slices.Contains(nexusBuiltinUsers, u.UserID) {
			continue
		}

		if u.Source != "default" && u.Source != "" {
			res.skip("User", u.UserID, "managed by the "+u.Source+" realm: it is created on first sign-in through SSO, not migrated")
			continue
		}

		su := srcUser{
			name:     u.UserID,
			email:    u.EmailAddress,
			fullName: strings.TrimSpace(u.FirstName + " " + u.LastName),
			disabled: u.Status == "disabled",
		}

		for _, r := range u.Roles {
			switch {
			case groupRole[r]:
				su.groups = append(su.groups, r)
			case strings.HasPrefix(r, "nx-"):
				su.notes = append(su.notes, "has the built-in Nexus role "+r+", which has no OpenArtifact group")
			}
		}

		outUsers = append(outUsers, su)
	}

	buildSecurity(res, outUsers, outGroups, outTargets)
}
