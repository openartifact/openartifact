// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/repotype"
)

const (
	repoPageSize = 100
	// repoFanout bounds the concurrent per-repository sub-resource fetches.
	repoFanout = 8

	repoFieldQuota    = "quota"
	repoFieldCleanup  = "cleanup_policies"
	repoFieldCuration = "curation_rules"
	repoTypeHosted    = "hosted"
	repoTypeProxy     = "proxy"
	repoTypeGroup     = "group"
	repoMaxMembers    = 200
	repoMaxCacheTTL   = 30 * 24 * 3600
	repoMaxNegTTL     = 24 * 3600
	repoMaxStale      = 365 * 24 * 3600
	repoMaxMinAge     = 10 * 365 * 24
	repoMaxTrashDays  = 36500
	repoMaxCacheDays  = 36500
	repoMaxWarnPct    = 100
	repoPathPrefix    = "/api/v1/repositories/"
	// Dots are allowed so a repository can be named after the registry it
	// proxies ("ghcr.io"). The first character is alphanumeric to keep "." and
	// ".." out of the names that reach the API path this prefix builds.
	repoNamePatternRe = `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`
)

var (
	errRepositoryInvalid = errors.New("invalid Repository")

	repoNameRe = regexp.MustCompile(repoNamePatternRe)
)

// repoProxyOnly are the spec fields that only exist on proxy repositories.
//
//nolint:gochecknoglobals // immutable lookup table
var repoProxyOnly = []string{
	"upstream_url", "upstream_urls", "upstream_username", "upstream_password",
	"upstream_proxy_mode", "upstream_proxy_url", "upstream_proxy_username", "upstream_proxy_password",
	"cache_ttl_seconds", "negative_cache_ttl_seconds", "max_stale_seconds", "min_age_hours",
	"curation_mode", repoFieldCuration, "retain_cached_files", "skip_metadata_only_findings",
	"cache_max_age_days", "cache_max_idle_days",
	"npm_audit_upstream", "upstream_key_urls",
}

// repositoryKind implements the Repository manifest kind.
type repositoryKind struct{}

// NewRepositoryKind returns the Repository kind. Its natural key is the
// repository name (metadata.name); the owning project is metadata.project.
func NewRepositoryKind() Kind { return repositoryKind{} }

func (repositoryKind) Name() string { return KindRepository }

func (repositoryKind) Rank() int { return 40 }

func (repositoryKind) MetaKeys() []string { return nil }

func (repositoryKind) Key(o *Object) string { return o.Name }

// Order puts group repositories after the hosted and proxy repositories they
// list as members.
func (repositoryKind) Order(o *Object) int {
	if Str(o.Spec, "repo_type") == repoTypeGroup {
		return 1
	}

	return 0
}

func (repositoryKind) Refs(o *Object) []Ref {
	var refs []Ref

	if p := Str(o.Spec, "project"); p != "" {
		refs = append(refs, Ref{Kind: KindProject, Key: p, Field: "project"})
	}

	for i, m := range StrList(o.Spec, "member_repos") {
		refs = append(refs, Ref{Kind: KindRepository, Key: m, Field: fmt.Sprintf("member_repos[%d]", i)})
	}

	return refs
}

func repoStrField() *Field { return &Field{Type: TString} }

func repoBoolField() *Field { return &Field{Type: TBool} }

func repoIntField(minimum float64) *Field {
	return &Field{Type: TInt, Min: minimum, HasMin: true}
}

func (repositoryKind) Schema() *Field {
	return &Field{Type: TObject, Fields: map[string]*Field{
		"project":                     {Type: TString, FromMeta: true},
		"format":                      {Type: TString, Required: true, Immutable: true, Enum: repotype.SortedNames()},
		"repo_type":                   {Type: TString, Immutable: true, Enum: []string{repoTypeHosted, repoTypeProxy, repoTypeGroup}},
		"description":                 repoStrField(),
		"public":                      repoBoolField(),
		"upstream_url":                repoStrField(),
		"upstream_urls":               {Type: TSet, Elem: repoStrField()},
		"upstream_username":           repoStrField(),
		"upstream_password":           {Type: TString, Secret: true},
		"upstream_proxy_mode":         {Type: TString, Enum: []string{"inherit", "direct", "proxy", "custom"}},
		"upstream_proxy_url":          repoStrField(),
		"upstream_proxy_username":     repoStrField(),
		"upstream_proxy_password":     {Type: TString, Secret: true},
		"cache_ttl_seconds":           repoIntField(1),
		"negative_cache_ttl_seconds":  repoIntField(1),
		"max_stale_seconds":           repoIntField(0),
		"min_age_hours":               repoIntField(0),
		"curation_mode":               {Type: TString, Enum: []string{curation.ModeOff, curation.ModeDenylist, curation.ModeAllowlist}},
		"member_repos":                {Type: TList, Elem: repoStrField()},
		"deploy_target":               repoStrField(),
		"presign_downloads":           {Type: TBool, Nullable: true},
		"trash_retention_days":        {Type: TInt, Nullable: true, Min: 0, HasMin: true},
		"immutable_releases":          repoBoolField(),
		"merge_proxy_versions":        repoBoolField(),
		"login_challenge":             repoBoolField(),
		"sign_packages":               repoBoolField(),
		"honour_quay_expiry":          repoBoolField(),
		"allow_full_unpublish":        repoBoolField(),
		"retain_cached_files":         repoBoolField(),
		"cache_max_age_days":          {Type: TInt, Nullable: true, Min: 1, HasMin: true},
		"cache_max_idle_days":         {Type: TInt, Nullable: true, Min: 1, HasMin: true},
		"skip_metadata_only_findings": repoBoolField(),
		"npm_audit_upstream":          repoBoolField(),
		"upstream_key_urls":           {Type: TSet, Elem: repoStrField()},
		repoFieldQuota: {Type: TObject, Fields: map[string]*Field{
			"max_size_bytes":         repoIntField(0),
			"max_artifact_count":     repoIntField(0),
			"warn_threshold_percent": repoIntField(0),
		}},
		repoFieldCuration: {
			Type:  TSet,
			KeyBy: "action,package_pattern,version_pattern",
			Elem: &Field{Type: TObject, Fields: map[string]*Field{
				"action":          {Type: TString, Required: true, Enum: []string{curation.ActionBlock, curation.ActionAllow}},
				"package_pattern": {Type: TString, Required: true},
				"version_pattern": repoStrField(),
				"reason":          repoStrField(),
			}},
		},
		repoFieldCleanup: {Type: TSet, KeyBy: "name", Elem: &Field{Type: TObject, Fields: map[string]*Field{
			"name":                       {Type: TString, Required: true},
			"enabled":                    repoBoolField(),
			"keep_last_n":                repoIntField(1),
			"keep_since_days":            repoIntField(1),
			"keep_downloaded_since_days": repoIntField(1),
			"name_pattern":               repoStrField(),
			"schedule_cron":              repoStrField(),
		}}},
	}}
}

// Validate mirrors the server rules a schema cannot express: fields that only
// exist for one repository type, value ranges the server would clamp (which
// would show up as a permanent diff) and group member sanity.
func (repositoryKind) Validate(o *Object) []error {
	var errs []error

	bad := func(format string, args ...any) {
		errs = append(errs, invalidf(errRepositoryInvalid, format, args...))
	}

	if !repoNameRe.MatchString(o.Name) {
		bad("metadata.name %q must match %s", o.Name, repoNamePatternRe)
	}

	if repotype.ReservedName(o.Name) {
		bad("metadata.name %q is reserved", o.Name)
	}

	repoType := Str(o.Spec, "repo_type")
	if repoType == "" {
		repoType = repoTypeHosted
	}

	format := Str(o.Spec, "format")

	errs = append(errs, repoValidateType(o, repoType, format)...)
	errs = append(errs, repoValidateHostedFlags(o, repoType, format)...)
	errs = append(errs, repoValidateRanges(o)...)
	errs = append(errs, repoValidateMembers(o)...)
	errs = append(errs, repoValidateCleanup(o)...)
	errs = append(errs, repoValidateCuration(o)...)
	errs = append(errs, repoValidateUpstreamProxy(o)...)
	errs = append(errs, repoValidateUpstreams(o)...)

	return errs
}

// unsupportedRepoType explains why a repository of format cannot have repoType,
// or returns "" when it can (or the format is not known yet).
func unsupportedRepoType(repoType, format string) string {
	switch {
	case format == "":
		return ""
	case repoType == repoTypeHosted && repotype.Valid(format) && !repotype.HostedSupported(format):
		return fmt.Sprintf("hosted repositories are not supported for format %q (supported: %s)", format, repotype.HostedFormats())
	case repoType == repoTypeProxy && !repotype.ProxySupported(format):
		return fmt.Sprintf("proxy repositories are not supported for format %q (supported: %s)", format, repotype.ProxyFormats())
	case repoType == repoTypeGroup && !repotype.GroupSupported(format):
		return fmt.Sprintf("group repositories are not supported for format %q (supported: %s)", format, repotype.GroupFormats())
	}

	return ""
}

// repoValidateHostedFlags checks the settings only hosted repositories of one
// format can turn on.
func repoValidateHostedFlags(o *Object, repoType, format string) []error {
	var errs []error

	add := func(msg string) {
		errs = append(errs, invalidf(errRepositoryInvalid, "%s", msg))
	}

	if Bool(o.Spec, "honour_quay_expiry") {
		switch {
		case repoType != repoTypeHosted || format != "docker":
			add("honour_quay_expiry is only valid for hosted docker repositories")
		case Bool(o.Spec, "immutable_releases"):
			add("honour_quay_expiry cannot be combined with immutable_releases")
		}
	}

	if Bool(o.Spec, "allow_full_unpublish") && (repoType != repoTypeHosted || format != "npm") {
		add("allow_full_unpublish is only valid for hosted npm repositories")
	}

	if Bool(o.Spec, "npm_audit_upstream") && (repoType != repoTypeProxy || format != "npm") {
		add("npm_audit_upstream is only valid for npm proxy repositories")
	}

	switch n := len(StrList(o.Spec, "upstream_key_urls")); {
	case n > 0 && (repoType != repoTypeProxy || format != "deb"):
		add("upstream_key_urls is only valid for deb proxy repositories")
	case n > repotype.MaxUpstreamKeyURLs:
		add(fmt.Sprintf("upstream_key_urls holds at most %d entries", repotype.MaxUpstreamKeyURLs))
	}

	return errs
}

func repoValidateType(o *Object, repoType, format string) []error {
	var errs []error

	add := func(format string, args ...any) {
		errs = append(errs, invalidf(errRepositoryInvalid, format, args...))
	}

	if repoType != repoTypeProxy {
		for _, k := range repoProxyOnly {
			if _, ok := o.Spec[k]; ok {
				add("%s is only valid for proxy repositories", k)
			}
		}
	}

	if repoType != repoTypeGroup {
		for _, k := range []string{"member_repos", "merge_proxy_versions", "login_challenge", "deploy_target"} {
			if _, ok := o.Spec[k]; ok {
				add("%s is only valid for group repositories", k)
			}
		}
	}

	if _, ok := o.Spec["sign_packages"]; ok && (repoType != repoTypeHosted || !repotype.PackageSigning(format)) {
		add("sign_packages is only valid for hosted rpm repositories")
	}

	if repoType == repoTypeProxy && format != "raw" && Bool(o.Spec, "retain_cached_files") {
		add("retain_cached_files is only valid for raw proxy repositories")
	}

	if Bool(o.Spec, "retain_cached_files") && (o.Spec["cache_max_age_days"] != nil || o.Spec["cache_max_idle_days"] != nil) {
		add("cache_max_age_days and cache_max_idle_days cannot be combined with retain_cached_files")
	}

	if msg := unsupportedRepoType(repoType, format); msg != "" {
		add("%s", msg)
	}

	if raw := Str(o.Spec, "upstream_url"); raw != "" && !plainBaseURL(raw) {
		add("upstream_url must be a plain http(s) base URL without credentials, query or fragment")
	}

	return errs
}

// repoValidateUpstreams rejects an upstream_urls list the server would refuse.
func repoValidateUpstreams(o *Object) []error {
	urls := StrList(o.Spec, "upstream_urls")
	if len(urls) == 0 {
		return nil
	}

	var errs []error

	add := func(format string, args ...any) {
		errs = append(errs, invalidf(errRepositoryInvalid, format, args...))
	}

	if Str(o.Spec, "format") != "raw" {
		add("upstream_urls is only valid for raw proxy repositories")
	}

	if len(urls) > repotype.MaxUpstreamURLs {
		add("upstream_urls holds at most %d entries", repotype.MaxUpstreamURLs)
	}

	// An empty upstream_url counts too: it would differ from the live state forever.
	if _, ok := o.Spec["upstream_url"]; ok {
		add("upstream_url and upstream_urls cannot be combined")
	}

	// The password is a secret reference until it is resolved, never a string.
	if _, ok := o.Spec["upstream_password"]; ok || Str(o.Spec, "upstream_username") != "" {
		add("upstream_urls cannot be combined with upstream credentials")
	}

	seen := make(map[string]bool, len(urls))

	for i, raw := range urls {
		origin, ok := repotype.UpstreamOriginHost(raw)
		if !ok {
			add("upstream_urls[%d] must be scheme and host only, like https://example.org", i)
			continue
		}

		host := strings.ToLower(origin)
		if seen[host] {
			add("upstream_urls lists the host %q twice", origin)
		}

		seen[host] = true
	}

	return errs
}

// Upstream proxy modes the declarative engine tells apart.
const (
	repoProxyModeInherit = "inherit"
	repoProxyModeCustom  = "custom"
)

// repoValidateUpstreamProxy rejects the upstream_proxy_* combinations that
// contradict each other on their own: a URL, username or password next to an
// explicit mode other than custom. An omitted mode keeps the live one (partial
// specs), so the fields are checked against it by the server; that a new
// custom-mode repository names its URL is checked by Create.
func repoValidateUpstreamProxy(o *Object) []error {
	mode := Str(o.Spec, "upstream_proxy_mode")
	if mode == "" || mode == repoProxyModeCustom {
		return nil
	}

	var errs []error

	for _, f := range []string{"upstream_proxy_url", "upstream_proxy_username"} {
		if Str(o.Spec, f) != "" {
			errs = append(errs, invalidf(errRepositoryInvalid, "%s is only valid with upstream_proxy_mode custom", f))
		}
	}

	// The password is a secret reference until it is resolved, never a string.
	if _, ok := o.Spec["upstream_proxy_password"]; ok {
		errs = append(errs, invalidf(errRepositoryInvalid, "upstream_proxy_password is only valid with upstream_proxy_mode custom"))
	}

	return errs
}

// plainBaseURL reports whether raw is an http(s) URL with a host and no
// credentials, query or fragment.
func plainBaseURL(raw string) bool {
	u, err := url.Parse(raw)

	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
		u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// repoRange is an inclusive bound the server enforces by clamping or rejecting.
type repoRange struct {
	field    string
	min, max float64
}

func repoValidateRanges(o *Object) []error {
	var errs []error

	ranges := []repoRange{
		{"cache_ttl_seconds", 1, repoMaxCacheTTL},
		{"negative_cache_ttl_seconds", 1, repoMaxNegTTL},
		{"max_stale_seconds", 0, repoMaxStale},
		{"min_age_hours", 0, repoMaxMinAge},
		{"trash_retention_days", 0, repoMaxTrashDays},
		{"cache_max_age_days", 1, repoMaxCacheDays},
		{"cache_max_idle_days", 1, repoMaxCacheDays},
	}

	for _, r := range ranges {
		if v, ok := o.Spec[r.field].(float64); ok && (v < r.min || v > r.max) {
			errs = append(errs, fmt.Errorf("%w: %s must be between %d and %d", errRepositoryInvalid, r.field, int64(r.min), int64(r.max)))
		}
	}

	if q, ok := o.Spec[repoFieldQuota].(map[string]any); ok {
		if v, ok := q["warn_threshold_percent"].(float64); ok && v > repoMaxWarnPct {
			errs = append(
				errs,
				fmt.Errorf("%w: quota.warn_threshold_percent must be between 0 and %d", errRepositoryInvalid, repoMaxWarnPct),
			)
		}
	}

	return errs
}

func repoValidateMembers(o *Object) []error {
	members := StrList(o.Spec, "member_repos")

	var errs []error

	if len(members) > repoMaxMembers {
		errs = append(errs, fmt.Errorf("%w: a group may have at most %d members", errRepositoryInvalid, repoMaxMembers))
	}

	seen := make(map[string]bool, len(members))

	for _, m := range members {
		switch {
		case m == o.Name:
			errs = append(errs, fmt.Errorf("%w: a group cannot contain itself", errRepositoryInvalid))
		case seen[m]:
			errs = append(errs, fmt.Errorf("%w: duplicate member repository %q", errRepositoryInvalid, m))
		}

		seen[m] = true
	}

	if target := Str(o.Spec, "deploy_target"); target != "" {
		if !seen[target] {
			errs = append(errs, fmt.Errorf("%w: deploy_target %q must be one of member_repos", errRepositoryInvalid, target))
		}

		if format := Str(o.Spec, "format"); !repotype.GroupDeploySupported(format) {
			errs = append(errs, fmt.Errorf("%w: deploy_target is not supported for %s groups; it is for: %s",
				errRepositoryInvalid, format, repotype.GroupDeployFormats()))
		}
	}

	return errs
}

func repoValidateCleanup(o *Object) []error {
	var errs []error

	list, _ := o.Spec[repoFieldCleanup].([]any)

	for i, e := range list {
		p, _ := e.(map[string]any)
		name := Str(p, "name")

		if strings.TrimSpace(name) == "" {
			errs = append(errs, fmt.Errorf("%w: %s[%d].name must not be blank", errRepositoryInvalid, repoFieldCleanup, i))
		}

		format := Str(o.Spec, "format")
		if _, set := p["keep_downloaded_since_days"]; set && repotype.Valid(format) &&
			repotype.Downloads(format) == repotype.DownloadsNotRecorded {
			errs = append(errs, fmt.Errorf("%w: %s[%d].keep_downloaded_since_days is not supported for %s repositories: "+
				"their downloads are not recorded", errRepositoryInvalid, repoFieldCleanup, i, format))
		}

		if pat := Str(p, "name_pattern"); pat != "" {
			if _, err := regexp.Compile(pat); err != nil {
				errs = append(
					errs,
					fmt.Errorf(
						"%w: %s[%d].name_pattern is not a valid regular expression: %w",
						errRepositoryInvalid,
						repoFieldCleanup,
						i,
						err,
					),
				)
			}
		}
	}

	return errs
}

// repoValidateCuration applies the server's rule validation to every entry of
// curation_rules, so a rule it would refuse fails before anything is applied.
func repoValidateCuration(o *Object) []error {
	var errs []error

	list, _ := o.Spec[repoFieldCuration].([]any)

	for i, e := range list {
		r, _ := e.(map[string]any)
		rule := &curation.Rule{
			Action: Str(r, "action"), Package: Str(r, "package_pattern"), Version: Str(r, "version_pattern"), Reason: Str(r, "reason"),
		}

		if err := curation.ValidateRule(rule); err != nil {
			errs = append(errs, fmt.Errorf("%w: %s[%d]: %w", errRepositoryInvalid, repoFieldCuration, i, err))
		}
	}

	return errs
}

// repoAPI is the repository object of GET /api/v1/repositories.
type repoAPI struct {
	ID                       string   `json:"id"`
	Name                     string   `json:"name"`
	Format                   string   `json:"format"`
	Description              *string  `json:"description"`
	Public                   bool     `json:"public"`
	RepoType                 string   `json:"repo_type"`
	Project                  string   `json:"project"`
	PresignDownloads         *bool    `json:"presign_downloads"`
	TrashRetentionDays       *int     `json:"trash_retention_days"`
	ImmutableReleases        bool     `json:"immutable_releases"`
	MergeProxyVersions       bool     `json:"merge_proxy_versions"`
	LoginChallenge           bool     `json:"login_challenge"`
	DeployTarget             string   `json:"deploy_target"`
	SignPackages             bool     `json:"sign_packages"`
	HonourQuayExpiry         bool     `json:"honour_quay_expiry"`
	AllowFullUnpublish       bool     `json:"allow_full_unpublish"`
	RetainCachedFiles        bool     `json:"retain_cached_files"`
	CacheMaxAgeDays          *int     `json:"cache_max_age_days"`
	CacheMaxIdleDays         *int     `json:"cache_max_idle_days"`
	SkipMetadataOnlyFindings bool     `json:"skip_metadata_only_findings"`
	NPMAuditUpstream         bool     `json:"npm_audit_upstream"`
	UpstreamKeyURLs          []string `json:"upstream_key_urls"`
	UpstreamURL              string   `json:"upstream_url"`
	UpstreamURLs             []string `json:"upstream_urls"`
	UpstreamUsername         string   `json:"upstream_username"`
	UpstreamProxyMode        string   `json:"upstream_proxy_mode"`
	UpstreamProxyURL         string   `json:"upstream_proxy_url"`
	UpstreamPasswordSet      bool     `json:"upstream_password_set"`
	UpstreamProxyUsername    string   `json:"upstream_proxy_username"`
	UpstreamProxyPasswordSet bool     `json:"upstream_proxy_password_set"`
	CacheTTLSeconds          *int     `json:"cache_ttl_seconds"`
	NegativeCacheTTLSeconds  *int     `json:"negative_cache_ttl_seconds"`
	MaxStaleSeconds          *int     `json:"max_stale_seconds"`
	MinAgeHours              *int     `json:"min_age_hours"`
	CurationMode             *string  `json:"curation_mode"`
}

// repoNum converts an optional API integer into its canonical form (nil stays
// nil).
func repoNum(v *int) any {
	if v == nil {
		return nil
	}

	return float64(*v)
}

// spec renders the configuration fields that exist for the repository's type.
// Fields of other types are left out so exports validate and apply cleanly.
func (r *repoAPI) spec() map[string]any {
	repoType := r.RepoType
	if repoType == "" {
		repoType = repoTypeHosted
	}

	s := map[string]any{
		"format":               r.Format,
		"repo_type":            repoType,
		"description":          "",
		"public":               r.Public,
		"presign_downloads":    nil,
		"trash_retention_days": repoNum(r.TrashRetentionDays),
		"immutable_releases":   r.ImmutableReleases,
	}

	if r.Description != nil {
		s["description"] = *r.Description
	}

	if r.PresignDownloads != nil {
		s["presign_downloads"] = *r.PresignDownloads
	}

	if r.Project != "" {
		s["project"] = r.Project
	}

	switch repoType {
	case repoTypeProxy:
		// Only the one in use is live, so that naming the other is a change.
		if len(r.UpstreamURLs) > 0 {
			s["upstream_urls"] = repoAnyList(r.UpstreamURLs)
		} else {
			s["upstream_url"] = r.UpstreamURL
		}

		s["upstream_username"] = r.UpstreamUsername

		// The effective mode is always live (like curation_mode), so a manifest
		// that names the default compares equal.
		s["upstream_proxy_mode"] = cmp.Or(r.UpstreamProxyMode, repoProxyModeInherit)
		if r.UpstreamProxyMode == repoProxyModeCustom {
			s["upstream_proxy_url"] = r.UpstreamProxyURL
			s["upstream_proxy_username"] = r.UpstreamProxyUsername
		}

		s["cache_ttl_seconds"] = repoNum(r.CacheTTLSeconds)
		s["negative_cache_ttl_seconds"] = repoNum(r.NegativeCacheTTLSeconds)
		s["max_stale_seconds"] = repoNum(r.MaxStaleSeconds)
		s["min_age_hours"] = repoNum(r.MinAgeHours)
		s["curation_mode"] = curation.ModeOff

		if r.CurationMode != nil {
			s["curation_mode"] = *r.CurationMode
		}

		if r.Format == "raw" {
			s["retain_cached_files"] = r.RetainCachedFiles
		}

		s["skip_metadata_only_findings"] = r.SkipMetadataOnlyFindings
		s["cache_max_age_days"] = repoNum(r.CacheMaxAgeDays)
		s["cache_max_idle_days"] = repoNum(r.CacheMaxIdleDays)

		if r.Format == "npm" {
			s["npm_audit_upstream"] = r.NPMAuditUpstream
		}

		if r.Format == "deb" {
			s["upstream_key_urls"] = repoAnyList(r.UpstreamKeyURLs)
		}
	case repoTypeGroup:
		s["merge_proxy_versions"] = r.MergeProxyVersions
		s["login_challenge"] = r.LoginChallenge
		s["deploy_target"] = r.DeployTarget
	case repoTypeHosted:
		if repotype.PackageSigning(r.Format) {
			s["sign_packages"] = r.SignPackages
		}

		if r.Format == "docker" {
			s["honour_quay_expiry"] = r.HonourQuayExpiry
		}

		if r.Format == "npm" {
			s["allow_full_unpublish"] = r.AllowFullUnpublish
		}
	}

	return s
}

// secrets says which write-only passwords the server holds for a proxy. A value
// that is set cannot be compared with the manifest's.
func (r *repoAPI) secrets() map[string]bool {
	if r.RepoType != repoTypeProxy {
		return map[string]bool{}
	}

	return map[string]bool{
		"upstream_password":       r.UpstreamPasswordSet,
		"upstream_proxy_password": r.UpstreamProxyPasswordSet,
	}
}

// repoList pages through GET /api/v1/repositories.
func repoList(ctx context.Context, c API) ([]repoAPI, error) {
	var out []repoAPI

	for page := 1; ; page++ {
		var resp struct {
			Total        int       `json:"total"`
			Repositories []repoAPI `json:"repositories"`
		}

		q := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(repoPageSize)}}
		if err := GetJSON(ctx, c, "/api/v1/repositories?"+q.Encode(), &resp); err != nil {
			return nil, fmt.Errorf("list repositories: %w", err)
		}

		out = append(out, resp.Repositories...)

		if len(resp.Repositories) < repoPageSize || len(out) >= resp.Total {
			return out, nil
		}
	}
}

func repoURL(name string, parts ...string) string {
	return repoPathPrefix + PathEscape(name) + strings.Join(append([]string{""}, parts...), "/")
}

// repoMembers returns the member repository names of a group in priority order.
func repoMembers(ctx context.Context, c API, name string) ([]any, error) {
	var resp struct {
		Members []struct {
			Name     string `json:"name"`
			Priority int    `json:"priority"`
		} `json:"members"`
	}

	if err := GetJSON(ctx, c, repoURL(name, "members"), &resp); err != nil {
		return nil, fmt.Errorf("list members of repository %q: %w", name, err)
	}

	sort.SliceStable(resp.Members, func(i, j int) bool { return resp.Members[i].Priority < resp.Members[j].Priority })

	out := make([]any, 0, len(resp.Members))
	for _, m := range resp.Members {
		out = append(out, m.Name)
	}

	return out, nil
}

// repoQuota returns the quota limits of a repository. A repository without a
// quota reads as all zeros.
func repoQuota(ctx context.Context, c API, name string) (map[string]any, error) {
	var q struct {
		MaxSizeBytes         int64 `json:"max_size_bytes"`
		MaxArtifactCount     int   `json:"max_artifact_count"`
		WarnThresholdPercent int   `json:"warn_threshold_percent"`
	}

	if err := GetJSON(ctx, c, repoURL(name, "quota"), &q); err != nil {
		return nil, fmt.Errorf("get quota of repository %q: %w", name, err)
	}

	return map[string]any{
		"max_size_bytes":         float64(q.MaxSizeBytes),
		"max_artifact_count":     float64(q.MaxArtifactCount),
		"warn_threshold_percent": float64(q.WarnThresholdPercent),
	}, nil
}

// repoRule is a curation rule of GET .../curation-rules.
type repoRule struct {
	ID             string `json:"id"`
	Action         string `json:"action"`
	PackagePattern string `json:"package_pattern"`
	VersionPattern string `json:"version_pattern"`
	Reason         string `json:"reason"`
}

// elem renders the rule in manifest shape.
func (r *repoRule) elem() map[string]any {
	return map[string]any{
		"action":          r.Action,
		"package_pattern": r.PackagePattern,
		"version_pattern": r.VersionPattern,
		"reason":          r.Reason,
	}
}

// identity is the key the schema identifies a rule by (Field.KeyBy).
func (r *repoRule) identity() string {
	return r.Action + "|" + r.PackagePattern + "|" + r.VersionPattern
}

func repoRules(ctx context.Context, c API, name string) ([]repoRule, error) {
	var resp struct {
		Rules []repoRule `json:"rules"`
	}

	if err := GetJSON(ctx, c, repoURL(name, "curation-rules"), &resp); err != nil {
		return nil, fmt.Errorf("list curation rules of repository %q: %w", name, err)
	}

	return resp.Rules, nil
}

// repoPolicy is a cleanup policy of GET .../cleanup-policies.
type repoPolicy struct {
	ID                      string  `json:"id"`
	Name                    string  `json:"name"`
	Enabled                 bool    `json:"enabled"`
	KeepLastN               *int    `json:"keep_last_n"`
	KeepSinceDays           *int    `json:"keep_since_days"`
	KeepDownloadedSinceDays *int    `json:"keep_downloaded_since_days"`
	NamePattern             *string `json:"name_pattern"`
	ScheduleCron            *string `json:"schedule_cron"`
}

// elem renders the policy in manifest shape.
func (p *repoPolicy) elem() map[string]any {
	e := map[string]any{
		"name":          p.Name,
		"enabled":       p.Enabled,
		"name_pattern":  "",
		"schedule_cron": "",
	}

	if p.KeepLastN != nil {
		e["keep_last_n"] = float64(*p.KeepLastN)
	}

	if p.KeepSinceDays != nil {
		e["keep_since_days"] = float64(*p.KeepSinceDays)
	}

	if p.KeepDownloadedSinceDays != nil {
		e["keep_downloaded_since_days"] = float64(*p.KeepDownloadedSinceDays)
	}

	if p.NamePattern != nil {
		e["name_pattern"] = *p.NamePattern
	}

	if p.ScheduleCron != nil {
		e["schedule_cron"] = *p.ScheduleCron
	}

	return e
}

func repoPolicies(ctx context.Context, c API, name string) ([]repoPolicy, error) {
	var resp struct {
		Policies []repoPolicy `json:"policies"`
	}

	if err := GetJSON(ctx, c, repoURL(name, "cleanup-policies"), &resp); err != nil {
		return nil, fmt.Errorf("list cleanup policies of repository %q: %w", name, err)
	}

	return resp.Policies, nil
}

func (repositoryKind) List(ctx context.Context, env *Env) ([]*Live, error) {
	repos, err := repoList(ctx, env.Client)
	if err != nil {
		return nil, err
	}

	out := make([]*Live, len(repos))

	var g errgroup.Group

	g.SetLimit(repoFanout)

	for i := range repos {
		g.Go(func() error {
			live, err := repoLive(ctx, env.Client, &repos[i])
			out[i] = live

			return err
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return out, nil
}

// Get implements Getter: one list request plus the sub-resources of the one
// repository, instead of those of every repository.
func (repositoryKind) Get(ctx context.Context, env *Env, key string) (*Live, bool, error) {
	repos, err := repoList(ctx, env.Client)
	if err != nil {
		return nil, false, err
	}

	for i := range repos {
		if repos[i].Name == key {
			live, err := repoLive(ctx, env.Client, &repos[i])

			return live, err == nil, err
		}
	}

	return nil, false, nil
}

// repoLive builds the live object of r, fetching the sub-resources the list
// answer does not carry: group members, quota, cleanup policies and the
// curation rules of a proxy.
func repoLive(ctx context.Context, c API, r *repoAPI) (*Live, error) {
	spec := r.spec()

	if spec["repo_type"] == repoTypeGroup {
		members, err := repoMembers(ctx, c, r.Name)
		if err != nil {
			return nil, err
		}

		spec["member_repos"] = members
	}

	quota, err := repoQuota(ctx, c, r.Name)
	if err != nil {
		return nil, err
	}

	spec[repoFieldQuota] = quota

	policies, err := repoPolicies(ctx, c, r.Name)
	if err != nil {
		return nil, err
	}

	elems := make([]any, 0, len(policies))
	for i := range policies {
		elems = append(elems, policies[i].elem())
	}

	spec[repoFieldCleanup] = elems

	if spec["repo_type"] == repoTypeProxy {
		rules, err := repoRules(ctx, c, r.Name)
		if err != nil {
			return nil, err
		}

		ruleElems := make([]any, 0, len(rules))
		for i := range rules {
			ruleElems = append(ruleElems, rules[i].elem())
		}

		spec[repoFieldCuration] = ruleElems
	}

	return &Live{Kind: KindRepository, Key: r.Name, ID: r.ID, Spec: spec, Secrets: r.secrets()}, nil
}

// Create posts the repository and then reconciles its quota, cleanup
// policies and curation rules. When a follow-up step fails the repository id is still returned
// with the error: the repository exists and a later apply completes it.
func (repositoryKind) Create(ctx context.Context, env *Env, o *Object) (string, error) {
	if Str(o.Spec, "upstream_proxy_mode") == repoProxyModeCustom && Str(o.Spec, "upstream_proxy_url") == "" {
		return "", invalidf(errRepositoryInvalid, "upstream_proxy_mode custom needs upstream_proxy_url")
	}

	body := Omit(o.Spec, repoFieldQuota, repoFieldCleanup, repoFieldCuration)
	body["name"] = o.Name

	id, err := create(ctx, env.Client, "/api/v1/repositories", body, "repository", o.Name)
	if err != nil {
		return "", err
	}

	if q, ok := o.Spec[repoFieldQuota].(map[string]any); ok && len(q) > 0 {
		if err := repoPutQuota(ctx, env.Client, o.Name, q); err != nil {
			return id, err
		}
	}

	if want, ok := o.Spec[repoFieldCleanup].([]any); ok {
		if err := repoReconcilePolicies(ctx, env.Client, o.Name, want); err != nil {
			return id, err
		}
	}

	if want, ok := o.Spec[repoFieldCuration].([]any); ok {
		if err := repoReconcileRules(ctx, env.Client, o.Name, want); err != nil {
			return id, err
		}
	}

	return id, nil
}

// Update PATCHes the changed scalar fields (member_repos and project included)
// and reconciles the quota, cleanup policies and curation rules when they
// changed.
func (repositoryKind) Update(ctx context.Context, env *Env, live *Live, o *Object, changes []Change) (string, error) {
	var (
		scalar []Change
		quota  []Change
	)

	top := ChangedTop(changes)

	for _, c := range changes {
		switch TopField(c.Path) {
		case repoFieldQuota:
			quota = append(quota, Change{Path: strings.TrimPrefix(c.Path, repoFieldQuota+"."), New: c.New})
		case repoFieldCleanup, repoFieldCuration:
		default:
			scalar = append(scalar, c)
		}
	}

	if err := repoCheckCredentials(live, o, scalar); err != nil {
		return live.ID, err
	}

	if len(scalar) > 0 {
		if err := env.Client.Do(ctx, http.MethodPatch, "/api/v1/repository/"+PathEscape(live.Key), PatchBody(scalar), nil); err != nil {
			return live.ID, fmt.Errorf("update repository %q: %w", live.Key, err)
		}
	}

	if top[repoFieldQuota] {
		if err := repoPutQuota(ctx, env.Client, live.Key, PatchBody(quota)); err != nil {
			return live.ID, err
		}
	}

	if want, ok := o.Spec[repoFieldCleanup].([]any); ok && top[repoFieldCleanup] {
		if err := repoReconcilePolicies(ctx, env.Client, live.Key, want); err != nil {
			return live.ID, err
		}
	}

	if want, ok := o.Spec[repoFieldCuration].([]any); ok && top[repoFieldCuration] {
		if err := repoReconcileRules(ctx, env.Client, live.Key, want); err != nil {
			return live.ID, err
		}
	}

	return live.ID, nil
}

// repoCheckCredentials refuses an update the server would answer by silently
// dropping a stored password: moving a proxy to another origin or username
// invalidates its upstream password, and changing the custom upstream proxy's
// URL or username invalidates that proxy's password; the manifest cannot say
// the password is unchanged.
func repoCheckCredentials(live *Live, o *Object, scalar []Change) error {
	if err := repoCheckPassword(live, o, scalar, "upstream_password", "upstream_username", "upstream_url", repoSameOrigin); err != nil {
		return err
	}

	return repoCheckPassword(live, o, scalar, "upstream_proxy_password", "upstream_proxy_username", "upstream_proxy_url",
		func(a, b string) bool { return a == b })
}

// repoCheckPassword is repoCheckCredentials for one password: sameTarget says
// whether two values of urlKey keep it valid.
func repoCheckPassword(
	live *Live,
	o *Object,
	scalar []Change,
	passwordKey, usernameKey, urlKey string,
	sameTarget func(a, b string) bool,
) error {
	if _, managed := o.Spec[passwordKey]; !managed {
		return nil
	}

	retarget := false

	for _, c := range scalar {
		switch c.Path {
		case passwordKey:
			return nil
		case usernameKey:
			retarget = true
		case urlKey:
			if !sameTarget(Str(live.Spec, urlKey), fmt.Sprint(c.New)) {
				retarget = true
			}
		}
	}

	if retarget {
		return fmt.Errorf(
			"update repository %q: changing %s or %s makes the server drop the stored "+
				"%s; re-run with --force-secrets to send it again: %w",
			live.Key, urlKey, usernameKey, passwordKey,
			errRepositoryInvalid,
		)
	}

	return nil
}

// repoSameOrigin mirrors the server's origin rule for upstream credentials.
func repoSameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)

	if errA != nil || errB != nil {
		return false
	}

	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		repoPort(ua) == repoPort(ub)
}

func repoPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}

	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}

	return "80"
}

func repoPutQuota(ctx context.Context, c API, name string, body map[string]any) error {
	if len(body) == 0 {
		return nil
	}

	if err := c.Do(ctx, http.MethodPut, repoURL(name, "quota"), body, nil); err != nil {
		return fmt.Errorf("set quota of repository %q: %w", name, err)
	}

	return nil
}

// repoReconcilePolicies makes the repository's cleanup policies match want by
// name: missing ones are created, differing ones updated (only the differing
// fields), unlisted ones deleted.
func repoReconcilePolicies(ctx context.Context, c API, name string, want []any) error {
	current, err := repoPolicies(ctx, c, name)
	if err != nil {
		return err
	}

	byName := make(map[string]*repoPolicy, len(current))
	for i := range current {
		byName[current[i].Name] = &current[i]
	}

	wanted := make(map[string]bool, len(want))

	for _, e := range want {
		w, _ := e.(map[string]any)
		pname := Str(w, "name")
		wanted[pname] = true

		p, exists := byName[pname]
		if !exists {
			if err := c.Do(ctx, http.MethodPost, repoURL(name, "cleanup-policies"), w, nil); err != nil {
				return fmt.Errorf("create cleanup policy %q of repository %q: %w", pname, name, err)
			}

			continue
		}

		patch := repoPolicyPatch(w, p.elem())
		if len(patch) == 0 {
			continue
		}

		if err := c.Do(ctx, http.MethodPut, repoURL(name, "cleanup-policies", PathEscape(p.ID)), patch, nil); err != nil {
			return fmt.Errorf("update cleanup policy %q of repository %q: %w", pname, name, err)
		}
	}

	for i := range current {
		p := &current[i]
		if wanted[p.Name] {
			continue
		}

		if err := c.Do(ctx, http.MethodDelete, repoURL(name, "cleanup-policies", PathEscape(p.ID)), nil, nil); err != nil {
			return fmt.Errorf("delete cleanup policy %q of repository %q: %w", p.Name, name, err)
		}
	}

	return nil
}

// repoPolicyPatch returns the desired fields (besides the name) that differ
// from the current policy.
func repoPolicyPatch(want, current map[string]any) map[string]any {
	patch := map[string]any{}

	for k, v := range want {
		if k == "name" {
			continue
		}

		if cur, ok := current[k]; !ok || !reflect.DeepEqual(cur, v) {
			patch[k] = v
		}
	}

	return patch
}

// repoReconcileRules makes the repository's curation rules match want. A rule
// is identified by its action and patterns: missing ones are created, a rule
// whose reason differs is updated, unlisted ones are deleted. Rules are deleted
// after the new ones exist, so a swap never leaves the repository without the
// rules of either side.
func repoReconcileRules(ctx context.Context, c API, name string, want []any) error {
	current, err := repoRules(ctx, c, name)
	if err != nil {
		return err
	}

	byKey := make(map[string]*repoRule, len(current))
	for i := range current {
		byKey[current[i].identity()] = &current[i]
	}

	wanted := make(map[string]bool, len(want))

	for _, e := range want {
		w, _ := e.(map[string]any)
		key := Str(w, "action") + "|" + Str(w, "package_pattern") + "|" + Str(w, "version_pattern")
		wanted[key] = true

		rule, exists := byKey[key]
		if !exists {
			if err := c.Do(ctx, http.MethodPost, repoURL(name, "curation-rules"), w, nil); err != nil {
				return fmt.Errorf("create curation rule %q of repository %q: %w", key, name, err)
			}

			continue
		}

		if r, ok := w["reason"]; !ok || r == rule.Reason {
			continue
		}

		patch := map[string]any{"reason": w["reason"]}
		if err := c.Do(ctx, http.MethodPatch, repoURL(name, "curation-rules", PathEscape(rule.ID)), patch, nil); err != nil {
			return fmt.Errorf("update curation rule %q of repository %q: %w", key, name, err)
		}
	}

	for i := range current {
		rule := &current[i]
		if wanted[rule.identity()] {
			continue
		}

		if err := c.Do(ctx, http.MethodDelete, repoURL(name, "curation-rules", PathEscape(rule.ID)), nil, nil); err != nil {
			return fmt.Errorf("delete curation rule %q of repository %q: %w", rule.identity(), name, err)
		}
	}

	return nil
}

// Delete soft-deletes the repository (it lands in the trash unless its
// retention is 0); the server requires the name as confirmation.
func (repositoryKind) Delete(ctx context.Context, env *Env, live *Live) error {
	path := "/api/v1/repository/" + PathEscape(live.Key) + "?confirm=" + url.QueryEscape(live.Key)

	return remove(ctx, env.Client, path, "repository", live.Key)
}

// repoAnyList is list as a decoded manifest holds it.
func repoAnyList(list []string) []any {
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = v
	}

	return out
}
