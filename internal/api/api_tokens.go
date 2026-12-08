package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

func (s *server) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.st.ListAPITokens(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	targets, err := s.st.ListTargets(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	tr, err := tree.New(targets)
	if err != nil {
		internalError(w, err)
		return
	}
	now := time.Now().Unix()
	out := make([]map[string]any, 0, len(tokens))
	for _, t := range tokens {
		item := map[string]any{
			"id": t.ID, "name": t.Name, "target_id": t.TargetID, "caps": t.Caps,
			"last4": t.Last4, "created_at": t.CreatedAt, "created_by": t.CreatedBy,
			"expires_at": t.ExpiresAt, "last_used_at": t.LastUsedAt,
			"expired": t.ExpiresAt != nil && now >= *t.ExpiresAt,
		}
		if t.TargetID != nil {
			if p, err := tr.Path(*t.TargetID); err == nil {
				item["target_path"] = p
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *server) handleMintAPIToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string   `json:"name"`
		TargetID  *int64   `json:"target_id"`
		Caps      []string `json:"caps"`
		ExpiresAt *int64   `json:"expires_at"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		badRequestMsg(w, "malformed request body")
		return
	}
	var exp *time.Time
	if body.ExpiresAt != nil {
		e := time.Unix(*body.ExpiresAt, 0)
		exp = &e
	}
	// Empty when authentication is off: nobody signed in to name.
	var by string
	if s.auth != nil {
		if sess, ok := s.auth.SessionFrom(r); ok {
			by = sess.Email
		}
	}
	tok, err := s.st.MintAPIToken(r.Context(), body.Name, body.TargetID, body.Caps, exp, by, time.Now())
	if errors.Is(err, store.ErrAPITokenNameTaken) {
		badRequestMsg(w, "an API token named "+strconv.Quote(body.Name)+" already exists")
		return
	}
	if err != nil {
		badRequest(w, err)
		return
	}
	// The only time the plaintext is ever returned. It is not stored, so this
	// response cannot be reproduced.
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": tok.ID, "name": tok.Name, "token": tok.Plaintext, "target_id": tok.TargetID,
		"caps": tok.Caps, "last4": tok.Last4, "created_at": tok.CreatedAt,
		"created_by": tok.CreatedBy, "expires_at": tok.ExpiresAt,
	})
}

func (s *server) handleRevokeAPIToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		badRequestMsg(w, "id must be a number")
		return
	}
	if err := s.st.RevokeAPIToken(r.Context(), id); err != nil {
		badRequest(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
