package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/timdebruijn/smokeng/internal/tree"
)

func mustMint(t *testing.T, s *SQLite, name string, target *int64, exp *time.Time, now time.Time) APIToken {
	t.Helper()
	tok, err := s.MintAPIToken(context.Background(), name, target, []string{CapStatus}, exp, "tim@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestAPITokenRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Unix(1_800_000_000, 0)

	tok := mustMint(t, s, "  checkmk-a  ", nil, nil, now)
	if !strings.HasPrefix(tok.Plaintext, APITokenPrefix) || strings.HasPrefix(tok.Plaintext, TokenPrefix) {
		t.Errorf("token %q has the wrong prefix", tok.Plaintext)
	}
	if tok.Name != "checkmk-a" || tok.Last4 != tok.Plaintext[len(tok.Plaintext)-4:] {
		t.Errorf("name %q last4 %q", tok.Name, tok.Last4)
	}
	got, err := s.LookupAPIToken(ctx, tok.Plaintext, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != tok.ID || got.TargetID != nil || !got.HasCap(CapStatus) || got.CreatedBy != "tim@example.test" || got.Plaintext != "" {
		t.Errorf("lookup = %+v", got)
	}
}

func TestAPITokenIsStoredHashed(t *testing.T) {
	s := openStore(t)
	tok := mustMint(t, s, "x", nil, nil, time.Unix(1_800_000_000, 0))
	var hash []byte
	if err := s.db.QueryRow("SELECT token_hash FROM api_tokens").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(hash, []byte(tok.Plaintext)) || !bytes.Equal(hash, hashToken(tok.Plaintext)) {
		t.Error("the stored value is not the SHA-256 of the token")
	}
	var dump string
	rows, err := s.db.Query("SELECT name || caps || last4 || created_by FROM api_tokens")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		rows.Scan(&dump)
		if strings.Contains(dump, tok.Plaintext) {
			t.Error("the plaintext is in the table")
		}
	}
}

func TestAPITokenRefusals(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	missing := int64(9999)
	mustMint(t, s, "taken", nil, nil, now)

	for name, c := range map[string]struct {
		name   string
		target *int64
		caps   []string
		exp    *time.Time
		want   string
	}{
		"empty name":         {"  ", nil, []string{CapStatus}, nil, "needs a name"},
		"long name":          {strings.Repeat("a", 65), nil, []string{CapStatus}, nil, "at most"},
		"control character":  {"a\nb", nil, []string{CapStatus}, nil, "control characters"},
		"no caps":            {"n", nil, nil, nil, "at least one capability"},
		"unknown capability": {"n", nil, []string{"write"}, nil, "unknown capability"},
		"expiry in past":     {"n", nil, []string{CapStatus}, &past, "in the past"},
		"unknown target":     {"n", &missing, []string{CapStatus}, &future, "no target"},
	} {
		if _, err := s.MintAPIToken(ctx, c.name, c.target, c.caps, c.exp, "", now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, err := s.MintAPIToken(ctx, "taken", nil, []string{CapStatus}, nil, "", now); !errors.Is(err, ErrAPITokenNameTaken) {
		t.Errorf("duplicate name: err = %v", err)
	}
}

func TestAPITokenLookupRefusals(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour)
	tok := mustMint(t, s, "x", nil, &exp, now)

	if _, err := s.LookupAPIToken(ctx, tok.Plaintext, exp.Add(-time.Second)); err != nil {
		t.Errorf("before expiry: %v", err)
	}
	for name, c := range map[string]struct {
		plain string
		at    time.Time
		want  string
	}{
		"unknown": {APITokenPrefix + "nope", now, "no such token"},
		"expired": {tok.Plaintext, exp, "expired"},
	} {
		_, err := s.LookupAPIToken(ctx, c.plain, c.at)
		if !errors.Is(err, ErrAPITokenInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := s.RevokeAPIToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupAPIToken(ctx, tok.Plaintext, now); !errors.Is(err, ErrAPITokenInvalid) {
		t.Errorf("revoked: err = %v", err)
	}
	if err := s.RevokeAPIToken(ctx, tok.ID); err == nil {
		t.Error("revoking twice succeeded")
	}
}

// A monitoring poller presents its token every minute; SQLite has one writer.
func TestAPITokenTouchIsThrottled(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	tok := mustMint(t, s, "x", nil, nil, now)

	lastUsed := func() int64 {
		list, err := s.ListAPITokens(ctx)
		if err != nil || len(list) != 1 || list[0].LastUsedAt == nil {
			t.Fatalf("list = %+v, %v", list, err)
		}
		return *list[0].LastUsedAt
	}
	if list, _ := s.ListAPITokens(ctx); list[0].LastUsedAt != nil {
		t.Fatal("a token never used has a last_used_at")
	}
	for _, c := range []struct {
		at   time.Duration
		want time.Duration
	}{
		{0, 0},                               // first use writes
		{30 * time.Second, 0},                // inside the window: no write
		{59 * time.Second, 0},                // still inside
		{61 * time.Second, 61 * time.Second}, // past it: written
	} {
		if err := s.TouchAPIToken(ctx, tok.ID, now.Add(c.at)); err != nil {
			t.Fatal(err)
		}
		if got := lastUsed(); got != now.Add(c.want).Unix() {
			t.Errorf("after a touch at +%v last_used_at = +%ds, want +%v", c.at, got-now.Unix(), c.want)
		}
	}
}

// Deleting the node a token is scoped to must kill the token, not widen it.
func TestAPITokenDiesWithItsTarget(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Unix(1_800_000_000, 0)
	root := int64(1)
	n := tree.Target{ParentID: &root, Name: "cust", Enabled: true}
	if err := s.UpsertTarget(ctx, &n); err != nil {
		t.Fatal(err)
	}
	scoped := mustMint(t, s, "scoped", &n.ID, nil, now)
	whole := mustMint(t, s, "whole", nil, nil, now)
	if got, err := s.LookupAPIToken(ctx, scoped.Plaintext, now); err != nil || got.TargetID == nil || *got.TargetID != n.ID {
		t.Fatalf("scoped lookup = %+v, %v", got, err)
	}

	if err := s.DeleteTarget(ctx, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupAPIToken(ctx, scoped.Plaintext, now); !errors.Is(err, ErrAPITokenInvalid) {
		t.Errorf("token of a deleted node: err = %v", err)
	}
	if _, err := s.LookupAPIToken(ctx, whole.Plaintext, now); err != nil {
		t.Errorf("the whole-tree token went too: %v", err)
	}
}

func TestAPITokenCapsAreSortedAndUnique(t *testing.T) {
	s := openStore(t)
	tok, err := s.MintAPIToken(context.Background(), "x", nil, []string{CapStatus, CapStatus}, nil, "", time.Unix(1_800_000_000, 0))
	if err != nil || !slices.Equal(tok.Caps, []string{CapStatus}) {
		t.Errorf("caps = %v, %v", tok.Caps, err)
	}
}

// An installation at v34 gets the table on upgrade and keeps its targets.
func TestV35AddsAPITokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v34.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range 34 {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("v%d: %v", i+1, err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 34`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("opening a v34 database: %v", err)
	}
	defer s.Close()
	if len(migrations) < 35 {
		t.Fatalf("migrations = %d", len(migrations))
	}
	mustMint(t, s, "after-upgrade", nil, nil, time.Unix(1_800_000_000, 0))
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("user_version = %d (%v), want %d", version, err, len(migrations))
	}
}
