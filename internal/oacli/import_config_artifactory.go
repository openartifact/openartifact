// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// artifactoryConfigFormats maps an Artifactory package type to an OpenArtifact
// format; a type that is missing has no equivalent.
//
//nolint:gochecknoglobals // immutable lookup table
var artifactoryConfigFormats = map[string]string{
	"maven": "maven", "gradle": "maven", "ivy": "ivy", "sbt": "sbt", "npm": "npm", "pypi": "pypi", "docker": "docker",
	"generic": "raw", "debian": "deb", "rpm": "rpm", "nuget": "nuget", "gems": "rubygems", "helm": "helm", "helmoci": "helm",
	"go": "go", "cargo": "cargo", "conda": "conda", "conan": "conan", "cran": "cran", "cocoapods": "cocoapods",
	"gitlfs": "gitlfs", "composer": "composer", "huggingfaceml": "huggingface", "ansible": "ansible", "alpine": "apk",
	"pub": "pub", "swift": "swift", "terraform": "terraform", "terraformbackend": "terraform",
}

// artifactoryConfig reads the configuration of an Artifactory server.
type artifactoryConfig struct{ http *sourceHTTP }

type jfrogRepoEntry struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	PackageType string `json:"packageType"`
}

type jfrogRepoDetail struct {
	Rclass                         string   `json:"rclass"`
	Description                    string   `json:"description"`
	URL                            string   `json:"url"`
	Username                       string   `json:"username"`
	Repositories                   []string `json:"repositories"`
	DefaultDeploymentRepo          string   `json:"defaultDeploymentRepo"`
	MaxUniqueSnapshots             int      `json:"maxUniqueSnapshots"`
	RetrievalCachePeriodSecs       int      `json:"retrievalCachePeriodSecs"`
	MissedRetrievalCachePeriodSecs int      `json:"missedRetrievalCachePeriodSecs"`
}

type jfrogUserDetail struct {
	Name   string   `json:"name"`
	Email  string   `json:"email"`
	Admin  bool     `json:"admin"`
	Groups []string `json:"groups"`
	Realm  string   `json:"realm"`
}

type jfrogGroupDetail struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	Realm           string `json:"realm"`
	AdminPrivileges bool   `json:"adminPrivileges"`
}

type jfrogPermission struct {
	Name string `json:"name"`
	Repo struct {
		Repositories    []string `json:"repositories"`
		IncludePatterns []string `json:"include-patterns"`
		ExcludePatterns []string `json:"exclude-patterns"`
		Actions         struct {
			Users  map[string][]string `json:"users"`
			Groups map[string][]string `json:"groups"`
		} `json:"actions"`
	} `json:"repo"`
	Build *struct {
		Repositories []string `json:"repositories"`
	} `json:"build"`
}

// jfrogBuiltinUsers are not exported: every instance has them.
var jfrogBuiltinUsers = []string{"admin", "anonymous", "access-admin"} //nolint:gochecknoglobals // immutable list

var anonAccessRe = regexp.MustCompile(`<anonAccessEnabled>\s*true\s*</anonAccessEnabled>`)

func (a *artifactoryConfig) get(ctx context.Context, path string, v any) error {
	return a.http.getJSON(ctx, a.http.resolve(path), v)
}

func (a *artifactoryConfig) read(ctx context.Context) (*foreignResult, error) {
	res := &foreignResult{}

	var entries []jfrogRepoEntry
	if err := a.get(ctx, "/api/repositories", &entries); err != nil {
		return nil, fmt.Errorf("listing Artifactory repositories: %w", err)
	}

	repos := make([]srcRepo, 0, len(entries))

	for _, e := range entries {
		repos = append(repos, a.repo(ctx, e))
	}

	exported := buildRepos(res, repos)

	users, groups, err := a.principals(ctx, res)
	if err != nil {
		return nil, err
	}

	targets, anonymous, err := a.permissions(ctx, res, exported)
	if err != nil {
		return nil, err
	}

	if anonymous != nil && a.anonymousEnabled(ctx) {
		markPublic(res, anonymous)
	}

	buildSecurity(res, users, groups, targets)

	return res, nil
}

func (a *artifactoryConfig) repo(ctx context.Context, e jfrogRepoEntry) srcRepo {
	r := srcRepo{name: e.Key, srcFormat: e.PackageType, format: artifactoryConfigFormats[strings.ToLower(e.PackageType)]}

	var d jfrogRepoDetail

	if err := a.get(ctx, "/api/repositories/"+url.PathEscape(e.Key), &d); err != nil {
		r.notes = append(r.notes, "the repository settings could not be read ("+err.Error()+"): only the name, format and type are carried")
		d.Rclass = strings.ToLower(e.Type)
	}

	r.description = d.Description

	switch strings.ToLower(d.Rclass) {
	case "local":
		r.repoType = repoHosted
	case "federated":
		r.repoType = repoHosted

		r.notes = append(r.notes, "federated in Artifactory: carried as a plain hosted repository, the federation members are not")
	case "remote":
		r.repoType = repoProxy
		r.upstreamURL = d.URL
		r.upstreamUser = d.Username
		r.cacheTTL = d.RetrievalCachePeriodSecs
		r.negTTL = d.MissedRetrievalCachePeriodSecs
	case "virtual":
		r.repoType = repoGroup
		r.members = d.Repositories
		r.deployTarget = d.DefaultDeploymentRepo
	default:
		r.repoType = strings.ToLower(e.Type)
		r.srcFormat = e.PackageType + " (" + strings.ToLower(e.Type) + ")"
		r.format = ""
	}

	if r.repoType == repoHosted && d.MaxUniqueSnapshots > 0 {
		r.extraPolicies = append(r.extraPolicies, map[string]any{
			"name": "max-unique-snapshots", "enabled": false, "keep_last_n": d.MaxUniqueSnapshots,
		})

		r.notes = append(r.notes, fmt.Sprintf(
			"max unique snapshots (%d) became a cleanup policy that is switched off: OpenArtifact counts every version, "+
				"not only snapshots; review it before enabling", d.MaxUniqueSnapshots))
	}

	return r
}

// principals reads the local users and the groups.
func (a *artifactoryConfig) principals(ctx context.Context, res *foreignResult) ([]srcUser, []srcGroup, error) {
	var list []struct {
		Name string `json:"name"`
	}

	if err := a.get(ctx, "/api/security/users", &list); err != nil {
		return nil, nil, fmt.Errorf("reading Artifactory users (needs an administrator): %w", err)
	}

	var users []srcUser

	for _, l := range list {
		if slices.Contains(jfrogBuiltinUsers, l.Name) {
			continue
		}

		var d jfrogUserDetail
		if err := a.get(ctx, "/api/security/users/"+url.PathEscape(l.Name), &d); err != nil {
			return nil, nil, fmt.Errorf("reading Artifactory user %q: %w", l.Name, err)
		}

		if d.Realm != "" && !strings.EqualFold(d.Realm, "internal") {
			res.skip("User", l.Name, "managed by the "+d.Realm+" realm: it is created on first sign-in through SSO, not migrated")
			continue
		}

		u := srcUser{name: l.Name, email: d.Email, groups: d.Groups}
		if d.Admin {
			u.notes = append(
				u.notes,
				"is an administrator in Artifactory: grant it access by hand (add it to a group with a manage permission target)",
			)
		}

		users = append(users, u)
	}

	var glist []struct {
		Name string `json:"name"`
	}

	if err := a.get(ctx, "/api/security/groups", &glist); err != nil {
		return nil, nil, fmt.Errorf("reading Artifactory groups: %w", err)
	}

	groups := make([]srcGroup, 0, len(glist))

	for _, l := range glist {
		var d jfrogGroupDetail
		if err := a.get(ctx, "/api/security/groups/"+url.PathEscape(l.Name), &d); err != nil {
			return nil, nil, fmt.Errorf("reading Artifactory group %q: %w", l.Name, err)
		}

		g := srcGroup{name: l.Name, description: d.Description}
		if d.Realm != "" && !strings.EqualFold(d.Realm, "internal") {
			g.notes = append(
				g.notes,
				"managed by the "+d.Realm+" realm: its members here are the local ones only; map the group through the SSO provider",
			)
		}

		if d.AdminPrivileges {
			g.notes = append(g.notes, "has administrator privileges in Artifactory: grant the group a manage permission target by hand")
		}

		groups = append(groups, g)
	}

	return users, groups, nil
}

// permissions translates the permission targets. anonymous lists the exported
// repositories the anonymous user can read.
func (a *artifactoryConfig) permissions(
	ctx context.Context,
	res *foreignResult,
	exported map[string]string,
) ([]srcTarget, []string, error) {
	var targets []srcTarget

	var anonymous []string

	var list []struct {
		Name string `json:"name"`
	}

	if err := a.get(ctx, "/api/v2/security/permissions", &list); err != nil {
		return nil, nil, fmt.Errorf("reading Artifactory permissions (needs an administrator): %w", err)
	}

	for _, l := range list {
		var p jfrogPermission
		if err := a.get(ctx, "/api/v2/security/permissions/"+url.PathEscape(l.Name), &p); err != nil {
			return nil, nil, fmt.Errorf("reading Artifactory permission %q: %w", l.Name, err)
		}

		ts, anon := translatePermission(res, p, exported)
		targets = append(targets, ts...)
		anonymous = append(anonymous, anon...)
	}

	return targets, uniqSortedNil(anonymous), nil
}

func uniqSortedNil(in []string) []string {
	if len(in) == 0 {
		return nil
	}

	return uniqSorted(in)
}

// anonymousEnabled says whether the anonymous user may sign in; when the
// configuration cannot be read it counts as off, which only makes the result
// stricter.
func (a *artifactoryConfig) anonymousEnabled(ctx context.Context) bool {
	resp, err := a.http.do(ctx, http.MethodGet, a.http.resolve("/api/system/configuration"), nil, "")
	if err != nil {
		return false
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return false
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceJSONBytes))
	if err != nil {
		return false
	}

	return anonAccessRe.Match(body)
}

// translatePermission turns one Artifactory permission into permission targets,
// one per distinct set of actions. A permission with exclude patterns is
// skipped: the patterns cannot be expressed and dropping them would grant more
// than the source did.
func translatePermission(res *foreignResult, p jfrogPermission, exported map[string]string) ([]srcTarget, []string) {
	var (
		targets   []srcTarget
		anonymous []string
	)

	if len(p.Repo.ExcludePatterns) > 0 {
		res.skip("PermissionTarget", p.Name, "has exclude patterns ("+strings.Join(p.Repo.ExcludePatterns, ", ")+
			"), which OpenArtifact cannot express: dropping them would widen access. Recreate it with narrower include patterns")

		return nil, nil
	}

	names, dropped := jfrogRepoNames(p.Repo.Repositories, exported)
	if len(names) == 0 {
		why := "none of its repositories is carried over"
		if len(p.Repo.Repositories) == 0 {
			why = "it applies to no repository (it covers builds or release bundles, which have no equivalent)"
		}

		res.skip("PermissionTarget", p.Name, why)

		return nil, nil
	}

	filter := repoFilterFor(names)
	if slices.Contains(p.Repo.Repositories, "ANY") {
		filter = allPattern
	}

	pattern, why := antPatterns(p.Repo.IncludePatterns)

	var notes []string
	if why != "" {
		res.skip("PermissionTarget", p.Name, why)

		return nil, nil
	}

	if len(dropped) > 0 {
		notes = append(notes, "repositories not carried over: "+strings.Join(dropped, ", "))
	}

	type principals struct{ users, groups []string }

	bySet := map[string]*principals{}

	set := func(actions []string, extra string) (string, []string) {
		var out []string

		for _, a := range actions {
			switch strings.ToLower(a) {
			case "read", "r":
				out = append(out, actionRead)
			case "write", "w", "deploy", "cache":
				out = append(out, actionWrite)
			case "delete", "d":
				out = append(out, actionDelete)
			case "manage", "m":
				out = append(out, actionManage)
			case "annotate", "n":
				out = append(out, actionAnnot)
			}
		}

		out = uniqSorted(out)

		return strings.Join(out, ",") + extra, out
	}

	acts := map[string][]string{}

	for u, actions := range p.Repo.Actions.Users {
		key, list := set(actions, "")
		if u == "anonymous" {
			if slices.Contains(list, actionRead) {
				anonymous = append(anonymous, matchingNames(names, filter, exported)...)
			}

			continue
		}

		if len(list) == 0 {
			continue
		}

		acts[key] = list

		if bySet[key] == nil {
			bySet[key] = &principals{}
		}

		bySet[key].users = append(bySet[key].users, u)
	}

	for g, actions := range p.Repo.Actions.Groups {
		key, list := set(actions, "")
		if len(list) == 0 {
			continue
		}

		acts[key] = list

		if bySet[key] == nil {
			bySet[key] = &principals{}
		}

		bySet[key].groups = append(bySet[key].groups, g)
	}

	keys := make([]string, 0, len(bySet))
	for k := range bySet {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	for i, k := range keys {
		t := srcTarget{
			name: p.Name, filter: filter, pattern: pattern, actions: acts[k],
			users: bySet[k].users, groups: bySet[k].groups, notes: slices.Clone(notes),
		}

		if len(keys) > 1 {
			t.name = fmt.Sprintf("%s-%d", p.Name, i+1)
			t.notes = append(t.notes, "split from the Artifactory permission "+p.Name+": its principals have different actions")
		}

		targets = append(targets, t)
	}

	if len(keys) == 0 && len(anonymous) == 0 {
		res.skip("PermissionTarget", p.Name, "no user or group is granted an action OpenArtifact has")
	}

	return targets, anonymous
}

// matchingNames returns the exported repositories among names (ANY selects all).
func matchingNames(names []string, filter string, exported map[string]string) []string {
	if filter == allPattern {
		return exportedNames(exported, func(string, string) bool { return true })
	}

	return names
}

// jfrogRepoNames resolves the repositories of a permission against what is
// exported: the keywords ANY, ANY LOCAL, ANY REMOTE and plain keys.
func jfrogRepoNames(repos []string, exported map[string]string) ([]string, []string) {
	var names, dropped []string

	for _, r := range repos {
		switch r {
		case "ANY":
			names = append(names, exportedNames(exported, func(string, string) bool { return true })...)
		case "ANY LOCAL":
			names = append(names, exportedNames(exported, func(_, t string) bool { return t == repoHosted })...)
		case "ANY REMOTE":
			names = append(names, exportedNames(exported, func(_, t string) bool { return t == repoProxy })...)
		case "ANY DISTRIBUTION":
		default:
			key := strings.TrimSuffix(r, "-cache")
			if _, ok := exported[r]; ok {
				names = append(names, r)
			} else if exported[key] == repoProxy {
				names = append(names, key)
			} else {
				dropped = append(dropped, r)
			}
		}
	}

	return uniqSorted(names), dropped
}

// antPatterns converts Artifactory include patterns (Ant style) into one
// path_pattern regular expression.
func antPatterns(includes []string) (string, string) {
	if len(includes) == 0 {
		return "", "it has no include pattern, so it matches nothing"
	}

	var alts []string

	for _, inc := range includes {
		if inc == "**" || inc == "**/*" || inc == "*" {
			return allPattern, ""
		}

		alts = append(alts, antToRegex(inc))
	}

	return strings.Join(uniqSorted(alts), "|"), ""
}

// antToRegex converts one Ant pattern: `**` crosses directories, `*` and `?`
// stay inside one path segment.
func antToRegex(p string) string {
	var b strings.Builder

	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")

			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(".*")

			i++
		case p[i] == '*':
			b.WriteString("[^/]*")
		case p[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(p[i])))
		}
	}

	return b.String()
}
