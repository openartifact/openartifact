// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/pkg/declarative"
)

// `oa import config nexus|artifactory` reads the repository topology, the local
// users, the groups and the permissions of a Nexus 3 or Artifactory server
// through its REST API and writes them as `oa apply` manifests plus a mapping
// report, like `oa import config openartifact` does for 0.14. The source is
// only read.
//
// The translation is deliberately conservative: where a source permission
// cannot be expressed without granting more than it did (Artifactory exclude
// patterns, Nexus content selectors), the object is skipped and reported, never
// widened.

const (
	repoHosted = "hosted"
	repoProxy  = "proxy"
	repoGroup  = "group"

	actionRead   = "read"
	actionWrite  = "write"
	actionDelete = "delete"
	actionManage = "manage"
	actionAnnot  = "annotate"

	allPattern = "*"

	// cache TTL bounds of the Repository kind, in seconds.
	maxCacheTTLSeconds = 30 * 24 * 3600
	maxNegTTLSeconds   = 24 * 3600

	kindPrivilege = "Privilege"
)

// foreignOutOfScope is what the Nexus and Artifactory migrations do not carry,
// on top of configOutOfScope.
//
//nolint:gochecknoglobals // immutable list
var foreignOutOfScope = []mappingOutOfScope{
	{
		"externally managed users (LDAP, SAML, OAuth, crowd)",
		"only local accounts are created; external users appear on first SSO login and join groups through the SSO provider",
	},
	{
		"storage quotas and cleanup policies",
		"Nexus defines cleanup policies and blob store quotas through internal APIs and Artifactory quotas are global; " +
			"set `quota` and `cleanup_policies` in the repository manifests by hand",
	},
	{
		"blob stores, routing rules, realms, tasks, replication, layouts, property sets, Xray policies, build info",
		"server-level configuration with no declarative kind; set it up on the new instance",
	},
	{"webhooks and notifications of the source", "recreate them as Webhook manifests"},
}

// foreignObj is one object to write as a manifest.
type foreignObj struct {
	kind, name string
	spec       map[string]any
	// approx are the reasons the object is an approximation of the source.
	approx []string
}

// foreignResult is what a source translated to.
type foreignResult struct {
	objs    []*foreignObj
	skipped []mappingEntry
}

func (r *foreignResult) add(kind, name string, spec map[string]any) *foreignObj {
	o := &foreignObj{kind: kind, name: name, spec: spec}
	r.objs = append(r.objs, o)

	return o
}

func (r *foreignResult) skip(kind, name string, reasons ...string) {
	r.skipped = append(r.skipped, mappingEntry{Kind: kind, Name: name, Status: mapSkipped, Reasons: reasons})
}

func (o *foreignObj) note(reason string) { o.approx = append(o.approx, reason) }

// srcRepo is a source repository in neutral terms.
type srcRepo struct {
	name, srcFormat, format, repoType string
	description                       string
	upstreamURL, upstreamUser         string
	members                           []string
	deployTarget                      string
	cacheTTL, negTTL                  int // seconds, 0 = not set
	immutable                         bool
	notes                             []string // approximations found while reading
	extraPolicies                     []map[string]any
}

// srcUser, srcGroup and srcTarget are the neutral security model.
type srcUser struct {
	name, email, fullName string
	disabled              bool
	groups                []string
	notes                 []string
}

type srcGroup struct {
	name, description string
	notes             []string
}

// srcTarget is a permission target before its principals are resolved.
type srcTarget struct {
	name    string
	filter  string
	pattern string
	actions []string
	users   []string
	groups  []string
	notes   []string
}

// buildRepos adds the repositories to the result and returns the names that
// were exported with their repository type.
func buildRepos(res *foreignResult, repos []srcRepo) map[string]string {
	eligible := map[string]*srcRepo{}

	for i := range repos {
		r := &repos[i]

		if why := repoUnsupported(r); why != "" {
			res.skip(declarative.KindRepository, r.name, why)
			continue
		}

		eligible[r.name] = r
	}

	exported := make(map[string]string, len(eligible))
	for n, r := range eligible {
		exported[n] = r.repoType
	}

	for i := range repos {
		r := &repos[i]
		if eligible[r.name] == nil {
			continue
		}

		spec := map[string]any{"format": r.format, "repo_type": r.repoType, "public": false}
		if r.description != "" {
			spec["description"] = r.description
		}

		var notes []string

		notes = append(notes, r.notes...)

		switch r.repoType {
		case repoProxy:
			spec["upstream_url"] = r.upstreamURL
			if r.upstreamUser != "" {
				spec["upstream_username"] = r.upstreamUser
				spec["upstream_password"] = declarative.SecretRef{Env: secretEnv("Repository", r.name, "upstream_password")}
			}

			notes = setTTL(spec, "cache_ttl_seconds", r.cacheTTL, maxCacheTTLSeconds, notes)
			notes = setTTL(spec, "negative_cache_ttl_seconds", r.negTTL, maxNegTTLSeconds, notes)
		case repoGroup:
			members, dropped := groupMembers(r, eligible)
			spec["member_repos"] = members

			if len(dropped) > 0 {
				notes = append(notes, "members not carried over (skipped, missing or of another format): "+strings.Join(dropped, ", "))
			}

			if r.deployTarget != "" {
				if slices.Contains(members, r.deployTarget) {
					spec["deploy_target"] = r.deployTarget
				} else {
					notes = append(notes, fmt.Sprintf("the default deployment repository %q is not a carried member", r.deployTarget))
				}
			}
		default:
			if r.immutable {
				spec["immutable_releases"] = true
			}

			if len(r.extraPolicies) > 0 {
				spec["cleanup_policies"] = r.extraPolicies
			}
		}

		o := res.add(declarative.KindRepository, r.name, spec)
		for _, n := range notes {
			o.note(n)
		}
	}

	return exported
}

func repoUnsupported(r *srcRepo) string {
	switch {
	case r.format == "":
		return fmt.Sprintf("the %s format has no OpenArtifact equivalent", r.srcFormat)
	case !repotype.Valid(r.format):
		return fmt.Sprintf("the %s format is not one of OpenArtifact's formats", r.srcFormat)
	case repotype.ReservedName(r.name):
		return "the name is reserved in OpenArtifact; rename the repository in the manifest after exporting by hand"
	case r.repoType == repoHosted && !repotype.HostedSupported(r.format):
		return fmt.Sprintf("OpenArtifact has no hosted %s repositories", r.format)
	case r.repoType == repoProxy && !repotype.ProxySupported(r.format):
		return fmt.Sprintf("OpenArtifact has no %s proxy repositories", r.format)
	case r.repoType == repoProxy && r.upstreamURL == "":
		return "the source does not report an upstream URL"
	case r.repoType == repoGroup && !repotype.GroupSupported(r.format):
		return fmt.Sprintf("OpenArtifact has no %s group repositories", r.format)
	}

	return ""
}

// groupMembers returns the members of a group that can be carried, in the
// source's resolution order, and the ones that cannot.
func groupMembers(r *srcRepo, eligible map[string]*srcRepo) ([]string, []string) {
	kept, dropped := []string{}, []string(nil)

	for _, m := range r.members {
		if o := eligible[m]; o != nil && o.format == r.format && m != r.name && !slices.Contains(kept, m) {
			kept = append(kept, m)
		} else {
			dropped = append(dropped, m)
		}
	}

	return kept, dropped
}

// setTTL writes a cache TTL, clamped to what OpenArtifact accepts.
func setTTL(spec map[string]any, field string, secs, upper int, notes []string) []string {
	switch {
	case secs <= 0:
		return notes
	case secs > upper:
		spec[field] = upper

		return append(notes, fmt.Sprintf("%s is %ds in the source; OpenArtifact allows at most %ds", field, secs, upper))
	}

	spec[field] = secs

	return notes
}

var nonEnvName = regexp.MustCompile(`[^A-Z0-9]+`)

// secretEnv is the environment variable of a secret placeholder; it is the name
// `oa export` gives the same secret.
func secretEnv(kind, name, path string) string {
	return strings.Trim(nonEnvName.ReplaceAllString(strings.ToUpper("OA_"+kind+"_"+name+"_"+path), "_"), "_")
}

// buildSecurity adds users, groups and permission targets. Principals that were
// not exported are dropped from the assignments.
func buildSecurity(res *foreignResult, users []srcUser, groups []srcGroup, targets []srcTarget) {
	members := map[string][]string{}
	userNames := map[string]bool{}

	for _, u := range users {
		userNames[u.name] = true
		for _, g := range u.groups {
			members[g] = append(members[g], u.name)
		}
	}

	groupNames := map[string]bool{}

	for _, g := range groups {
		groupNames[g.name] = true
		m := members[g.name]
		sort.Strings(m)

		spec := map[string]any{"members": m}
		if g.description != "" {
			spec["description"] = g.description
		}

		o := res.add(declarative.KindGroup, g.name, spec)
		for _, n := range g.notes {
			o.note(n)
		}
	}

	for _, u := range users {
		spec := map[string]any{"disabled": u.disabled, "must_change_password": true}
		if u.email != "" {
			spec["email"] = u.email
		}

		if u.fullName != "" {
			spec["full_name"] = u.fullName
		}

		o := res.add(declarative.KindUser, u.name, spec)
		for _, n := range u.notes {
			o.note(n)
		}

		if missing := missingGroups(u.groups, groupNames); len(missing) > 0 {
			o.note("member of groups that were not carried over: " + strings.Join(missing, ", "))
		}
	}

	for _, t := range targets {
		spec := map[string]any{"repository_filter": t.filter, "path_pattern": t.pattern, "actions": t.actions}

		var gs, us, dropped []string

		for _, g := range t.groups {
			if groupNames[g] {
				gs = append(gs, g)
			} else {
				dropped = append(dropped, "group "+g)
			}
		}

		for _, u := range t.users {
			if userNames[u] {
				us = append(us, u)
			} else {
				dropped = append(dropped, "user "+u)
			}
		}

		if len(gs)+len(us) > 0 {
			a := map[string]any{}
			if len(gs) > 0 {
				a["groups"] = uniqSorted(gs)
			}

			if len(us) > 0 {
				a["users"] = uniqSorted(us)
			}

			spec["assignments"] = a
		}

		o := res.add(declarative.KindPermissionTarget, t.name, spec)
		for _, n := range t.notes {
			o.note(n)
		}

		if len(dropped) > 0 {
			o.note("not assigned, because they were not carried over (external or built-in): " + strings.Join(dropped, ", "))
		}
	}
}

func missingGroups(have []string, exported map[string]bool) []string {
	var out []string

	for _, g := range have {
		if !exported[g] {
			out = append(out, g)
		}
	}

	return out
}

func uniqSorted(in []string) []string {
	out := slices.Clone(in)
	sort.Strings(out)

	return slices.Compact(out)
}

// repoFilterFor builds the repository_filter for a list of repository names.
func repoFilterFor(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = regexp.QuoteMeta(n)
	}

	return strings.Join(uniqSorted(q), "|")
}

// exportedNames returns the sorted names of the exported repositories that pass keep.
func exportedNames(exported map[string]string, keep func(name, repoType string) bool) []string {
	var out []string

	for n, t := range exported {
		if keep(n, t) {
			out = append(out, n)
		}
	}

	sort.Strings(out)

	return out
}

// runForeignConfig reads a Nexus or Artifactory source, writes the manifests
// and the mapping report below opts.Dir.
func runForeignConfig(ctx context.Context, opts importConfigOptions) (*mappingReport, error) {
	src, err := newForeignConfigSource(opts)
	if err != nil {
		return nil, err
	}

	res, err := src.read(ctx)
	if err != nil {
		return nil, err
	}

	docs := make([]declarative.ExportDoc, 0, len(res.objs))
	byIdent := make(map[string]*foreignObj, len(res.objs))

	for _, o := range res.objs {
		if len(opts.Kinds) > 0 && !slices.Contains(opts.Kinds, o.kind) {
			continue
		}

		d, err := declarative.NewExportDoc(o.kind, o.name, o.spec)
		if err != nil {
			return nil, err
		}

		docs = append(docs, d)
		byIdent[declarative.Ident(o.kind, o.name)] = o
	}

	paths, err := declarative.WriteDir(opts.Dir, docs)
	if err != nil {
		return nil, err
	}

	rep := &mappingReport{
		Source:     opts.SourceURL,
		Entries:    make([]mappingEntry, 0, len(docs)),
		OutOfScope: slices.Concat(configOutOfScope, foreignOutOfScope),
	}

	invalid := rejectInvalid(opts.Dir, paths, docs)

	for i, d := range docs {
		ident := declarative.Ident(d.Kind, d.Key)
		if why, bad := invalid[ident]; bad {
			rep.add(mappingEntry{Kind: d.Kind, Name: d.Key, Status: mapSkipped, Reasons: []string{why}})
			continue
		}

		e, err := classifyConfigDoc(d)
		if err != nil {
			return nil, err
		}

		if rel, err := filepath.Rel(opts.Dir, paths[i]); err == nil {
			e.File = filepath.ToSlash(rel)
		}

		if o := byIdent[ident]; len(o.approx) > 0 {
			e.Status = mapApproximated
			e.Reasons = append(e.Reasons, o.approx...)
		}

		rep.add(e)
	}

	for _, s := range res.skipped {
		if len(opts.Kinds) == 0 || slices.Contains(opts.Kinds, s.Kind) {
			rep.add(s)
		}
	}

	sort.SliceStable(rep.Entries, func(i, j int) bool {
		a, b := rep.Entries[i], rep.Entries[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}

		return a.Name < b.Name
	})

	if err := writeMappingReport(opts.Dir, rep); err != nil {
		return nil, err
	}

	return rep, nil
}

// rejectInvalid loads what was written as `oa apply` would, removes the
// manifests that do not validate and returns why, by object.
func rejectInvalid(dir string, paths []string, docs []declarative.ExportDoc) map[string]string {
	_, err := declarative.Load(declarative.DefaultRegistry(), declarative.LoadOptions{Paths: []string{dir}, Recursive: true})
	if err == nil {
		return nil
	}

	var verrs declarative.ValidationErrors
	if !errors.As(err, &verrs) {
		return nil
	}

	bad := map[string]string{}

	for _, e := range verrs {
		var ve *declarative.ValidationError
		if errors.As(e, &ve) && ve.Ident != "" {
			msg := ve.Msg
			if ve.Path != "" {
				msg = ve.Path + ": " + msg
			}

			if prev, ok := bad[ve.Ident]; ok {
				msg = prev + "; " + msg
			}

			bad[ve.Ident] = "not valid for OpenArtifact: " + msg
		}
	}

	for i, d := range docs {
		if _, ok := bad[declarative.Ident(d.Kind, d.Key)]; ok {
			_ = os.Remove(paths[i])
		}
	}

	return bad
}

// markPublic makes the named exported repositories public, because anonymous
// access to them was enabled in the source.
func markPublic(res *foreignResult, names []string) {
	for _, o := range res.objs {
		if o.kind == declarative.KindRepository && slices.Contains(names, o.name) {
			o.spec["public"] = true
			o.note("anonymous access is enabled in the source and could read it: public makes it readable by everyone, without signing in")
		}
	}
}

// compileFullMatch compiles a pattern the way the server matches it: against
// the whole value.
func compileFullMatch(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + pattern + `)$`)
}

// writeMappingReport writes the report below dir.
func writeMappingReport(dir string, rep *mappingReport) error {
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the mapping report: %w", err)
	}

	if err := os.WriteFile(filepath.Join(dir, mappingReportFile), append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("writing the mapping report: %w", err)
	}

	return nil
}
