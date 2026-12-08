// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

const (
	selfOwnerID     = "11111111-1111-4111-8111-111111111111"
	selfOtherID     = "22222222-2222-4222-8222-222222222222"
	selfTokenID     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	selfSiblingID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	selfForeignID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	selfTokenKind   = "deploy"
	selfTokenPrefix = "oidc:publish"
)

// selfTokensDB holds the tokens of two users and remembers which were revoked.
type selfTokensDB struct {
	SelfTokensStore

	tokens  map[string]*models.Token
	revoked []string
}

func newSelfTokensDB() *selfTokensDB {
	return &selfTokensDB{tokens: map[string]*models.Token{
		selfTokenID:   {ID: selfTokenID, UserID: selfOwnerID, Name: selfTokenPrefix, Kind: selfTokenKind},
		selfSiblingID: {ID: selfSiblingID, UserID: selfOwnerID, Name: "laptop", Kind: "access"},
		selfForeignID: {ID: selfForeignID, UserID: selfOtherID, Name: "theirs", Kind: "access"},
	}}
}

func (d *selfTokensDB) GetTokenByID(_ context.Context, id string) (*models.Token, error) {
	return d.tokens[id], nil
}

func (d *selfTokensDB) RevokeToken(_ context.Context, id string) error {
	d.revoked = append(d.revoked, id)

	return nil
}

// serveSelfTokens sends one request to the handler as principal.
func serveSelfTokens(t *testing.T, db *selfTokensDB, p *auth.Principal, method, path string) *httptest.ResponseRecorder {
	t.Helper()

	router := chi.NewRouter()
	NewSelfTokensHandler(db, newFixTestLogger(t), nil).Register(router)

	req := httptest.NewRequestWithContext(middleware.WithPrincipal(context.Background(), p), method, path, http.NoBody)
	rw := httptest.NewRecorder()
	router.ServeHTTP(rw, req)

	return rw
}

func selfTokenPrincipal() *auth.Principal {
	uid := selfOwnerID

	return &auth.Principal{
		UserID: &uid, Username: "ci-publisher", Credential: auth.CredentialBearerToken,
		TokenKind: auth.TokenKindDeploy, TokenID: selfTokenID,
	}
}

// A token can revoke itself, and only itself, however many tokens its owner has.
func TestSelfTokensRevokeSelf(t *testing.T) {
	rows := recordAudit(t)
	db := newSelfTokensDB()

	if rw := serveSelfTokens(t, db, selfTokenPrincipal(), http.MethodDelete, "/api/v1/auth/tokens/self"); rw.Code != http.StatusNoContent {
		t.Fatalf("revoke self = %d %s, want 204", rw.Code, rw.Body.String())
	}

	if !slices.Equal(db.revoked, []string{selfTokenID}) {
		t.Fatalf("revoked = %v, want only %s", db.revoked, selfTokenID)
	}

	got := wantAudit(t, rows(), audit.ActionAuthTokenRevoked)
	wantMessage(t, got[0], selfTokenPrefix, "ci-publisher", "revoked itself")

	if got[0].ResourceID == nil || *got[0].ResourceID != selfTokenID || got[0].ActorType == nil || *got[0].ActorType != "token" {
		t.Errorf("audit row = resource %v actor type %v, want token %s", got[0].ResourceID, got[0].ActorType, selfTokenID)
	}
}

// A token must not revoke any other token, its owner's or someone else's, by id:
// ending other credentials takes a login session.
func TestSelfTokensRevokeOthersIsRefused(t *testing.T) {
	for _, id := range []string{selfSiblingID, selfForeignID} {
		t.Run(id, func(t *testing.T) {
			db := newSelfTokensDB()

			rw := serveSelfTokens(t, db, selfTokenPrincipal(), http.MethodDelete, "/api/v1/auth/tokens/"+id)
			if rw.Code != http.StatusForbidden {
				t.Fatalf("revoke %s with a token = %d %s, want 403", id, rw.Code, rw.Body.String())
			}

			if len(db.revoked) != 0 {
				t.Errorf("revoked %v, want nothing", db.revoked)
			}
		})
	}
}

// A session still revokes its own tokens by id but not another user's, and it
// has no token of its own to revoke through /self.
func TestSelfTokensSessionRevocation(t *testing.T) {
	uid := selfOwnerID
	session := &auth.Principal{UserID: &uid, Username: "owner", Credential: auth.CredentialSession}

	tests := []struct {
		name, path string
		want       int
		revoked    []string
	}{
		{"own token by id", "/api/v1/auth/tokens/" + selfSiblingID, http.StatusNoContent, []string{selfSiblingID}},
		{"someone else's token", "/api/v1/auth/tokens/" + selfForeignID, http.StatusForbidden, nil},
		{"self without a token", "/api/v1/auth/tokens/self", http.StatusBadRequest, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newSelfTokensDB()

			rw := serveSelfTokens(t, db, session, http.MethodDelete, tt.path)
			if rw.Code != tt.want {
				t.Fatalf("status = %d %s, want %d", rw.Code, rw.Body.String(), tt.want)
			}

			if !slices.Equal(db.revoked, tt.revoked) {
				t.Errorf("revoked = %v, want %v", db.revoked, tt.revoked)
			}
		})
	}
}

// The token that authenticated the request must be its owner's; a principal
// whose token row names another owner revokes nothing.
func TestSelfTokensRevokeSelfChecksOwnership(t *testing.T) {
	db := newSelfTokensDB()
	p := selfTokenPrincipal()
	p.TokenID = selfForeignID

	if rw := serveSelfTokens(t, db, p, http.MethodDelete, "/api/v1/auth/tokens/self"); rw.Code != http.StatusNotFound {
		t.Fatalf("status = %d %s, want 404", rw.Code, rw.Body.String())
	}

	if len(db.revoked) != 0 {
		t.Errorf("revoked %v, want nothing", db.revoked)
	}
}
