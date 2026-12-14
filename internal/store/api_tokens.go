package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// APITokenPrefix is distinct from the enrolment prefix so a log line or a
// secret scanner can tell a long-lived read credential from a one-shot one.
const APITokenPrefix = "smka_"

// A capability is a word in APITokenCaps; adding one is adding it there.
const (
	// CapStatus lets a token read the status endpoint.
	CapStatus = "status"
	// CapAck lets a token acknowledge the firing alerts of a series in its
	// scope, and nothing else: the one change a token can make.
	CapAck = "ack"
)

// APITokenCaps is every capability a token may carry.
var APITokenCaps = []string{CapStatus, CapAck}

const maxAPITokenNameLen = 64

// touchInterval bounds how often a token's last_used_at is written. SQLite has
// one writer and a monitoring poller presents its token every minute or less.
const touchInterval = 60 * time.Second

// ErrAPITokenInvalid covers every reason a bearer token is refused, for the
// same reason ErrTokenInvalid does: the caller learns one thing, the log the
// real one.
var ErrAPITokenInvalid = errors.New("store: API token is not valid")

// ErrAPITokenNameTaken is the operator's own mistake, not an attack.
var ErrAPITokenNameTaken = errors.New("store: an API token with that name already exists")

// APIToken is a stored token. Plaintext is set only by MintAPIToken.
type APIToken struct {
	ID         int64
	Name       string
	TargetID   *int64 // nil: the whole tree
	Caps       []string
	Last4      string
	CreatedAt  int64
	CreatedBy  string
	ExpiresAt  *int64
	LastUsedAt *int64
	Plaintext  string
}

// HasCap reports whether the token carries a capability.
func (t APIToken) HasCap(c string) bool { return slices.Contains(t.Caps, c) }

// MintAPIToken issues a token and returns its plaintext once; only the hash is
// stored.
func (s *SQLite) MintAPIToken(ctx context.Context, name string, targetID *int64, caps []string, expiresAt *time.Time, createdBy string, now time.Time) (APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return APIToken{}, fmt.Errorf("store: an API token needs a name")
	}
	if len(name) > maxAPITokenNameLen {
		return APIToken{}, fmt.Errorf("store: an API token name may be at most %d characters", maxAPITokenNameLen)
	}
	// The name ends up in log lines; a newline in it could forge one.
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return APIToken{}, fmt.Errorf("store: an API token name may not contain control characters")
	}
	if len(caps) == 0 {
		return APIToken{}, fmt.Errorf("store: an API token needs at least one capability")
	}
	for _, c := range caps {
		if !slices.Contains(APITokenCaps, c) {
			return APIToken{}, fmt.Errorf("store: unknown capability %q (known: %s)", c, strings.Join(APITokenCaps, ", "))
		}
	}
	caps = slices.Compact(slices.Sorted(slices.Values(caps)))
	var exp *int64
	if expiresAt != nil {
		e := expiresAt.Unix()
		if e <= now.Unix() {
			return APIToken{}, fmt.Errorf("store: expiry is in the past")
		}
		exp = &e
	}
	if targetID != nil {
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM targets WHERE id = ?", *targetID).Scan(&n); err != nil {
			return APIToken{}, err
		}
		if n == 0 {
			return APIToken{}, fmt.Errorf("store: no target with id %d", *targetID)
		}
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return APIToken{}, err
	}
	plain := APITokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	last4 := plain[len(plain)-4:]

	res, err := s.db.ExecContext(ctx,
		`INSERT INTO api_tokens (name, token_hash, target_id, caps, last4, created_at, created_by, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		name, hashToken(plain), targetID, strings.Join(caps, " "), last4, now.Unix(), createdBy, exp)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: api_tokens.name") {
			return APIToken{}, ErrAPITokenNameTaken
		}
		return APIToken{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return APIToken{}, err
	}
	return APIToken{
		ID: id, Name: name, TargetID: targetID, Caps: caps, Last4: last4,
		CreatedAt: now.Unix(), CreatedBy: createdBy, ExpiresAt: exp, Plaintext: plain,
	}, nil
}

const apiTokenCols = "id, name, target_id, caps, last4, created_at, created_by, expires_at, last_used_at"

type rowScanner interface{ Scan(dest ...any) error }

func scanAPIToken(r rowScanner) (APIToken, error) {
	var t APIToken
	var target, exp, used sql.NullInt64
	var caps string
	if err := r.Scan(&t.ID, &t.Name, &target, &caps, &t.Last4, &t.CreatedAt, &t.CreatedBy, &exp, &used); err != nil {
		return APIToken{}, err
	}
	t.Caps = strings.Fields(caps)
	if target.Valid {
		t.TargetID = &target.Int64
	}
	if exp.Valid {
		t.ExpiresAt = &exp.Int64
	}
	if used.Valid {
		t.LastUsedAt = &used.Int64
	}
	return t, nil
}

// ListAPITokens returns every token, never with a hash or plaintext.
func (s *SQLite) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+apiTokenCols+" FROM api_tokens ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeAPIToken deletes the token outright: it is a credential, and a record
// of one that no longer works is only something to leak.
func (s *SQLite) RevokeAPIToken(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM api_tokens WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("store: no API token with id %d", id)
	}
	return nil
}

// LookupAPIToken resolves a presented token. Every refusal is ErrAPITokenInvalid
// wrapped with the real reason.
func (s *SQLite) LookupAPIToken(ctx context.Context, plaintext string, now time.Time) (APIToken, error) {
	t, err := scanAPIToken(s.db.QueryRowContext(ctx,
		"SELECT "+apiTokenCols+" FROM api_tokens WHERE token_hash = ?", hashToken(plaintext)))
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, fmt.Errorf("%w: no such token", ErrAPITokenInvalid)
	}
	if err != nil {
		return APIToken{}, err
	}
	if t.ExpiresAt != nil && now.Unix() >= *t.ExpiresAt {
		return APIToken{}, fmt.Errorf("%w: %q expired at %d", ErrAPITokenInvalid, t.Name, *t.ExpiresAt)
	}
	return t, nil
}

// TouchAPIToken records a use, at most once per touchInterval.
func (s *SQLite) TouchAPIToken(ctx context.Context, id int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE api_tokens SET last_used_at = ?
		 WHERE id = ? AND (last_used_at IS NULL OR last_used_at <= ?)`,
		now.Unix(), id, now.Add(-touchInterval).Unix())
	return err
}
