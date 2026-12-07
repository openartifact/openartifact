// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

const (
	TokenPrefixAccess = "oa_pat_"
	TokenPrefixDeploy = "oa_dep_"
	TokenKindAccess   = "access"
	TokenKindDeploy   = "deploy"
)

// lookupDigest returns the hex SHA-256 used as the database lookup key for an
// API token body. The body is 32 bytes (256 bits) from crypto/rand, not a
// human-chosen password, so brute force is infeasible and a slow salted KDF
// (bcrypt/argon2) would only add per-request latency without adding security.
// The digest must stay deterministic and unsalted: it is the index
// GetTokenByHash queries by, and changing it would invalidate stored tokens.
func lookupDigest(body string) string {
	sum := sha256.Sum256([]byte(body))

	return hex.EncodeToString(sum[:])
}

// NewTokenSecret generates a token of the given kind. It returns the secret to
// hand to the user once and the lookup digest to store.
func NewTokenSecret(kind string) (string, string, error) {
	if kind != TokenKindAccess && kind != TokenKindDeploy {
		return "", "", fmt.Errorf("invalid token kind: %s", kind) //nolint:err113 // dynamic error with runtime context
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("generate token bytes: %w", err)
	}

	body := hex.EncodeToString(raw)

	prefix := TokenPrefixDeploy
	if kind == TokenKindAccess {
		prefix = TokenPrefixAccess
	}

	return prefix + body, lookupDigest(body), nil
}

// CreateTokenStore is the part of the database CreateToken needs.
type CreateTokenStore interface {
	CreateToken(ctx context.Context, token *models.Token) (*models.Token, error)
}

func CreateToken(
	ctx context.Context,
	db CreateTokenStore,
	kind, name, userID string,
	scopes []string,
	expiresAt *time.Time,
) (string, *models.Token, error) {
	tokenString, tokenHash, err := NewTokenSecret(kind)
	if err != nil {
		return "", nil, err
	}

	if scopes == nil {
		scopes = []string{}
	}

	token := &models.Token{
		UserID:    userID,
		Name:      name,
		Kind:      kind,
		TokenHash: tokenHash,
		Scopes:    scopes,
		ExpiresAt: expiresAt,
		CreatedAt: time.Now(),
	}

	saved, err := db.CreateToken(ctx, token)
	if err != nil {
		return "", nil, fmt.Errorf("create token: %w", err)
	}

	return tokenString, saved, nil
}

// CreateProjectTokenStore is the part of the database CreateProjectToken needs.
type CreateProjectTokenStore interface {
	CreateProjectToken(ctx context.Context, spec database.ProjectTokenSpec) (*models.Token, error)
}

// CreateProjectToken mints a deploy token for a new service account of the
// project (see database.ProjectTokenSpec); spec.TokenHash is filled here.
func CreateProjectToken(ctx context.Context, db CreateProjectTokenStore, spec database.ProjectTokenSpec) (string, *models.Token, error) {
	tokenString, tokenHash, err := NewTokenSecret(TokenKindDeploy)
	if err != nil {
		return "", nil, err
	}

	spec.TokenHash = tokenHash

	saved, err := db.CreateProjectToken(ctx, spec)
	if err != nil {
		return "", nil, err //nolint:wrapcheck // sentinel errors are matched by callers
	}

	return tokenString, saved, nil
}

// ValidateTokenStore is the part of the database ValidateToken needs.
type ValidateTokenStore interface {
	GetTokenByHash(ctx context.Context, hash string) (*models.Token, error)
	GetUserByID(ctx context.Context, id string) (*models.User, error)
}

func ValidateToken(ctx context.Context, db ValidateTokenStore, tokenString string) (*models.Token, *models.User, error) {
	digest, ok := tokenDigest(tokenString)
	if !ok {
		return nil, nil, nil
	}

	return ValidateTokenDigest(ctx, db, digest)
}

// tokenDigest returns the lookup digest of an access or deploy token secret,
// false for any other string. It is what ValidateTokenDigest takes.
func tokenDigest(tokenString string) (string, bool) {
	for _, prefix := range []string{TokenPrefixAccess, TokenPrefixDeploy} {
		if body, ok := strings.CutPrefix(tokenString, prefix); ok {
			return lookupDigest(body), true
		}
	}

	return "", false
}

// ValidateTokenDigest is ValidateToken for a token known by its lookup digest:
// the token and its user, or nil, nil when the token is unknown, revoked or
// expired or its user is gone or disabled.
func ValidateTokenDigest(ctx context.Context, db ValidateTokenStore, tokenHash string) (*models.Token, *models.User, error) {
	token, err := db.GetTokenByHash(ctx, tokenHash)
	if err != nil {
		return nil, nil, err
	}

	if token == nil {
		return nil, nil, nil
	}

	if token.RevokedAt != nil {
		return nil, nil, nil
	}

	if token.ExpiresAt != nil && time.Now().After(*token.ExpiresAt) {
		return nil, nil, nil
	}

	user, err := db.GetUserByID(ctx, token.UserID)
	if err != nil {
		return nil, nil, err
	}

	if user == nil || user.Disabled {
		return nil, nil, nil
	}

	return token, user, nil
}

// tokenTouchInterval throttles last_used_at writes to once per interval per token.
const tokenTouchInterval = time.Minute

// UpdateLastUsedStore is the part of the database UpdateLastUsed needs.
type UpdateLastUsedStore interface {
	UpdateTokenLastUsed(ctx context.Context, tokenID string) error
}

// UpdateLastUsed records token usage synchronously with a short bounded
// timeout (no per-request goroutines). Failures are ignored: usage bookkeeping
// must never fail a request.
func UpdateLastUsed(ctx context.Context, db UpdateLastUsedStore, tokenID string) {
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()

	_ = db.UpdateTokenLastUsed(bgCtx, tokenID)
}

// tokenTouchMaxEntries bounds the throttle table of one process. It holds an
// entry per token that authenticated within the last interval at any moment, so
// the bound is far above the working set; it only caps the growth over the
// lifetime of a process that sees many tokens (CI tokens come and go).
const tokenTouchMaxEntries = 10_000

// touchThrottle remembers when this process last wrote last_used_at of each
// token. Reads are lock-free (they run on every token-authenticated request);
// the table is pruned when it outgrows max. An entry older than
// tokenTouchInterval throttles nothing, and a token evicted early only costs
// one extra write.
type touchThrottle struct {
	max     int
	entries sync.Map // token ID → time.Time of the last write
	count   atomic.Int64
	pruning atomic.Bool
}

// tokenLastTouch is the throttle state of the process.
//
//nolint:gochecknoglobals // process-wide throttle state
var tokenLastTouch = touchThrottle{max: tokenTouchMaxEntries}

// last returns the time of the last write for the token.
func (t *touchThrottle) last(id string) (time.Time, bool) {
	v, ok := t.entries.Load(id)
	if !ok {
		return time.Time{}, false
	}

	at, _ := v.(time.Time)

	return at, true
}

// record notes a write at the given time and prunes the table if a new token
// pushed it over its bound.
func (t *touchThrottle) record(id string, at time.Time) {
	if _, loaded := t.entries.Swap(id, at); !loaded && t.count.Add(1) > int64(t.max) {
		t.prune(at)
	}
}

// prune drops the entries that no longer throttle anything and, if the table is
// still over its bound, arbitrary ones down to half of it. One caller prunes at
// a time; the others carry on.
func (t *touchThrottle) prune(now time.Time) {
	if !t.pruning.CompareAndSwap(false, true) {
		return
	}
	defer t.pruning.Store(false)

	t.entries.Range(func(id, v any) bool {
		if at, _ := v.(time.Time); now.Sub(at) >= tokenTouchInterval {
			t.drop(id)
		}

		return true
	})

	if t.count.Load() <= int64(t.max) {
		return
	}

	keep := int64(t.max / 2)

	t.entries.Range(func(id, _ any) bool {
		if t.count.Load() <= keep {
			return false
		}

		t.drop(id)

		return true
	})
}

// drop removes an entry and keeps the counter in step.
func (t *touchThrottle) drop(id any) {
	if _, loaded := t.entries.LoadAndDelete(id); loaded {
		t.count.Add(-1)
	}
}

// touch reports whether the token's usage must be written now: no write was
// made in the last interval. The token comes from the auth cache, whose
// LastUsedAt is stale for the whole cache TTL, so it only counts for a token
// this process has not written yet.
func (t *touchThrottle) touch(token *models.Token, now time.Time) bool {
	if last, ok := t.last(token.ID); ok {
		if now.Sub(last) < tokenTouchInterval {
			return false
		}
	} else if token.LastUsedAt != nil && now.Sub(*token.LastUsedAt) < tokenTouchInterval {
		return false
	}

	t.record(token.ID, now)

	return true
}

// TouchTokenStore is the part of the database TouchToken needs.
type TouchTokenStore interface {
	UpdateLastUsedStore
}

// TouchToken records usage of an authenticated token, at most once per
// tokenTouchInterval so a busy CI client does not hammer one hot row.
//
// The token comes from the auth cache, whose LastUsedAt is stale for the whole
// cache TTL, so the throttle is tracked per token ID in process memory instead.
func TouchToken(ctx context.Context, db TouchTokenStore, token *models.Token) {
	if tokenLastTouch.touch(token, time.Now()) {
		UpdateLastUsed(ctx, db, token.ID)
	}
}
