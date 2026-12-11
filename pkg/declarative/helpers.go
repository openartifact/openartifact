// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ErrPrincipalNotFound is wrapped when a manifest names a user, service account or group that does not exist.
var ErrPrincipalNotFound = errors.New("not found on the server")

// invalidf wraps sentinel with a formatted validation message.
func invalidf(sentinel error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, args...))
}

// Canon converts v into the canonical JSON-typed form the engine compares:
// all numbers become float64, maps become map[string]any, slices become []any.
// SecretRef values pass through unchanged.
func Canon(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}

		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = Canon(e)
		}

		return out
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = e
		}

		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = Canon(e)
		}

		return out
	}

	if f, ok := canonNumber(v); ok {
		return f
	}

	return v
}

// canonNumber converts every Go numeric type (and json.Number) to float64.
func canonNumber(v any) (any, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case int8:
		return float64(t), true
	case int16:
		return float64(t), true
	case int32:
		return float64(t), true
	case int64:
		return float64(t), true
	case uint:
		return float64(t), true
	case uint8:
		return float64(t), true
	case uint16:
		return float64(t), true
	case uint32:
		return float64(t), true
	case uint64:
		return float64(t), true
	case float32:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return t.String(), true
		}

		return f, true
	}

	return nil, false
}

// PatchBody builds the request body of a PATCH/PUT from changes: dotted paths
// become nested objects, so {oidc_config.issuer, public} yields
// {"oidc_config": {"issuer": ...}, "public": ...}. Top-level fields not in
// changes are absent, which the REST PATCH endpoints treat as unchanged.
func PatchBody(changes []Change) map[string]any {
	body := map[string]any{}

	for _, c := range changes {
		parts := strings.Split(c.Path, ".")
		cur := body

		for _, p := range parts[:len(parts)-1] {
			next, ok := cur[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[p] = next
			}

			cur = next
		}

		cur[parts[len(parts)-1]] = c.New
	}

	return body
}

// ChangedTop returns the set of top-level field names touched by changes.
func ChangedTop(changes []Change) map[string]bool {
	out := make(map[string]bool, len(changes))

	for _, c := range changes {
		out[TopField(c.Path)] = true
	}

	return out
}

// TopField returns the top-level field of a change path ("members[bob].role"
// -> "members", "oidc_config.issuer" -> "oidc_config").
func TopField(path string) string {
	if i := strings.IndexAny(path, ".["); i >= 0 {
		return path[:i]
	}

	return path
}

// Pick returns a copy of spec restricted to keys.
func Pick(spec map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))

	for _, k := range keys {
		if v, ok := spec[k]; ok {
			out[k] = v
		}
	}

	return out
}

// Omit returns a copy of spec without keys.
func Omit(spec map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(spec))
	maps.Copy(out, spec)

	for _, k := range keys {
		delete(out, k)
	}

	return out
}

// Str returns spec[key] as a string ("" when absent or not a string).
func Str(spec map[string]any, key string) string {
	s, _ := spec[key].(string)

	return s
}

// Bool returns spec[key] as a bool (false when absent or not a bool).
func Bool(spec map[string]any, key string) bool {
	b, _ := spec[key].(bool)

	return b
}

// StrList returns spec[key] as a string slice (nil when absent).
func StrList(spec map[string]any, key string) []string {
	l, _ := spec[key].([]any)
	out := make([]string, 0, len(l))

	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}

	return out
}

// SortedStrings returns a sorted copy of s.
func SortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)

	return out
}

// Idents is the account and group lookup shared by kinds that reference them.
type Idents struct {
	// Users maps the name of every account a user reference may name (human
	// users and service accounts) to its id; Groups maps group name to group id.
	Users  map[string]string
	Groups map[string]string
	// ServiceAccounts maps service account name to id: the subset of Users that
	// can be the target of a trust policy.
	ServiceAccounts map[string]string
}

const identsCacheKey = "declarative.idents"

// ForgetIdents drops the cached account/group lookups; kinds that create or
// delete users, service accounts or groups call it so later lookups see them.
func (e *Env) ForgetIdents() { delete(e.Cache, identsCacheKey) }

func usersOf(ids *Idents) map[string]string { return ids.Users }

func groupsOf(ids *Idents) map[string]string { return ids.Groups }

func serviceAccountsOf(ids *Idents) map[string]string { return ids.ServiceAccounts }

// principalID resolves name in the principals that pick selects (kind names
// them in the error) to its id.
func (e *Env) principalID(ctx context.Context, pick func(*Idents) map[string]string, kind, name string) (string, error) {
	ids, err := e.idents(ctx)
	if err != nil {
		return "", err
	}

	id, ok := pick(ids)[name]
	if !ok {
		return "", fmt.Errorf("%w: %s %q", ErrPrincipalNotFound, kind, name)
	}

	return id, nil
}

// principalNames returns id to name for the principals that pick selects.
func (e *Env) principalNames(ctx context.Context, pick func(*Idents) map[string]string) (map[string]string, error) {
	ids, err := e.idents(ctx)
	if err != nil {
		return nil, err
	}

	byName := pick(ids)
	out := make(map[string]string, len(byName))

	for n, id := range byName {
		out[id] = n
	}

	return out, nil
}

// UserID resolves the name of a user or service account to its id.
func (e *Env) UserID(ctx context.Context, username string) (string, error) {
	return e.principalID(ctx, usersOf, "user", username)
}

// ServiceAccountID resolves a service account name to its id.
func (e *Env) ServiceAccountID(ctx context.Context, name string) (string, error) {
	return e.principalID(ctx, serviceAccountsOf, "service account", name)
}

// GroupID resolves a group name to its id.
func (e *Env) GroupID(ctx context.Context, name string) (string, error) {
	return e.principalID(ctx, groupsOf, "group", name)
}

// UserNames returns id to name for every user and service account.
func (e *Env) UserNames(ctx context.Context) (map[string]string, error) {
	return e.principalNames(ctx, usersOf)
}

// GroupNames returns id to name for every group.
func (e *Env) GroupNames(ctx context.Context) (map[string]string, error) {
	return e.principalNames(ctx, groupsOf)
}

func (e *Env) idents(ctx context.Context) (*Idents, error) {
	if v, ok := e.Cache[identsCacheKey].(*Idents); ok {
		return v, nil
	}

	ids := &Idents{Users: map[string]string{}, Groups: map[string]string{}, ServiceAccounts: map[string]string{}}

	users, err := listPaged[userResponse](ctx, e.Client, usersPath)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}

	for _, u := range users {
		ids.Users[u.Username] = u.ID
	}

	accounts, err := listServiceAccounts(ctx, e.Client)
	if err != nil {
		return nil, err
	}

	for _, a := range accounts {
		ids.Users[a.Name] = a.ID
		ids.ServiceAccounts[a.Name] = a.ID
	}

	var groups struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}

	if err := GetJSON(ctx, e.Client, groupsPath, &groups); err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}

	for _, g := range groups.Data {
		ids.Groups[g.Name] = g.ID
	}

	e.Cache[identsCacheKey] = ids

	return ids, nil
}

// listPageSize is the largest page the paginated list endpoints serve.
const listPageSize = 200

// listPaged reads every page of a paginated list endpoint answering
// {"data": [...], "total": n}. The error is the client's: callers name what
// they were listing.
func listPaged[T any](ctx context.Context, c API, path string) ([]T, error) {
	var out []T

	for page := 1; ; page++ {
		var resp struct {
			Data  []T `json:"data"`
			Total int `json:"total"`
		}

		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(listPageSize)}}
		if err := GetJSON(ctx, c, path+"?"+q.Encode(), &resp); err != nil {
			return nil, err //nolint:wrapcheck // callers name what they were listing
		}

		out = append(out, resp.Data...)

		if len(resp.Data) < listPageSize || page*listPageSize >= resp.Total {
			return out, nil
		}
	}
}
