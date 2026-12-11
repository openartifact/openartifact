// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	licensePolicyPath    = "/api/v1/admin/license/policies"
	licensePolicyRank    = 75
	licensePolicyMaxName = 255
)

var errLicensePolicyInvalid = errors.New("invalid LicensePolicy")

// licensePolicyKind manages the global license policies (/admin/license/policies),
// keyed by name. Repository-scoped policies stay on the repository endpoints.
type licensePolicyKind struct{}

// NewLicensePolicyKind returns the LicensePolicy kind.
func NewLicensePolicyKind() Kind { return licensePolicyKind{} }

func (licensePolicyKind) Name() string { return KindLicensePolicy }

func (licensePolicyKind) Rank() int { return licensePolicyRank }

func (licensePolicyKind) MetaKeys() []string { return nil }

func (licensePolicyKind) Key(o *Object) string { return o.Name }

func (licensePolicyKind) Order(*Object) int { return 0 }

func (licensePolicyKind) Refs(*Object) []Ref { return nil }

func (licensePolicyKind) Schema() *Field {
	return &Field{Type: TObject, Fields: map[string]*Field{
		"description":      {Type: TString},
		"action":           {Type: TString, Enum: []string{"warn", "block", "allow"}},
		"allowed_licenses": {Type: TSet, Elem: &Field{Type: TString}},
		"denied_licenses":  {Type: TSet, Elem: &Field{Type: TString}},
		"enabled":          {Type: TBool},
	}}
}

func (licensePolicyKind) Validate(o *Object) []error {
	switch {
	case strings.TrimSpace(o.Name) == "" || strings.TrimSpace(o.Name) != o.Name:
		return []error{invalidf(errLicensePolicyInvalid, "metadata.name must not be blank or have leading/trailing whitespace")}
	case len(o.Name) > licensePolicyMaxName:
		return []error{invalidf(errLicensePolicyInvalid, "metadata.name is longer than %d characters", licensePolicyMaxName)}
	}

	return nil
}

// licensePolicyAPI is a global license policy as the API returns it.
type licensePolicyAPI struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     *string  `json:"description"`
	Action          *string  `json:"action"`
	AllowedLicenses []string `json:"allowed_licenses"`
	DeniedLicenses  []string `json:"denied_licenses"`
	Enabled         bool     `json:"enabled"`
}

func (p *licensePolicyAPI) live() *Live {
	return &Live{
		Kind: KindLicensePolicy,
		Key:  p.Name,
		ID:   p.ID,
		Spec: map[string]any{
			"description":      nullStrOrEmpty(p.Description),
			"action":           nullStrOrEmpty(p.Action),
			"allowed_licenses": Canon(SortedStrings(p.AllowedLicenses)),
			"denied_licenses":  Canon(SortedStrings(p.DeniedLicenses)),
			"enabled":          p.Enabled,
		},
	}
}

func nullStrOrEmpty(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func (licensePolicyKind) List(ctx context.Context, env *Env) ([]*Live, error) {
	var resp struct {
		Policies []licensePolicyAPI `json:"policies"`
	}

	if err := GetJSON(ctx, env.Client, licensePolicyPath, &resp); err != nil {
		return nil, fmt.Errorf("list license policies: %w", err)
	}

	out := make([]*Live, len(resp.Policies))
	for i := range resp.Policies {
		out[i] = resp.Policies[i].live()
	}

	return out, nil
}

func (licensePolicyKind) Create(ctx context.Context, env *Env, o *Object) (string, error) {
	body := Omit(o.Spec)
	body["name"] = o.Name

	return create(ctx, env.Client, licensePolicyPath, body, "license policy", o.Name)
}

func (licensePolicyKind) Update(ctx context.Context, env *Env, live *Live, _ *Object, changes []Change) (string, error) {
	return updateChanges(ctx, env.Client, http.MethodPut, licensePolicyPath+"/"+PathEscape(live.ID), live, changes, "license policy")
}

func (licensePolicyKind) Delete(ctx context.Context, env *Env, live *Live) error {
	return remove(ctx, env.Client, licensePolicyPath+"/"+PathEscape(live.ID), "license policy", live.Key)
}
