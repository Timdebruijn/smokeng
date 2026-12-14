package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/store"
)

type ctxKey int

// apiTokenKey is set by requireSessionOrToken and nowhere else; scopeFor trusts
// whatever it finds under it, so nothing else may put a token there.
const apiTokenKey ctxKey = 1

// apiTokenFrom returns the token that authenticated this request, if any.
func apiTokenFrom(ctx context.Context) (store.APIToken, bool) {
	t, ok := ctx.Value(apiTokenKey).(store.APIToken)
	return t, ok
}

// requireSessionOrToken serves the integration classes: a bearer token with the
// capability, or else a session exactly as for a scoped route. A request that
// presents a bearer token is judged on the token alone; falling back to the
// session when it fails would let a stale token in a script look like a
// mysterious success or failure depending on a browser cookie.
func (s *server) requireSessionOrToken(capability string, next http.HandlerFunc) http.HandlerFunc {
	session := s.requireRole(auth.RoleViewer, next)
	return func(w http.ResponseWriter, r *http.Request) {
		// Without authentication there is nothing to present a token to, and
		// the class behaves like scoped-read.
		h := r.Header.Get("Authorization")
		if s.auth == nil || h == "" {
			session(w, r)
			return
		}
		// Only a bearer value that looks like ours is a token. An authenticating
		// proxy in front may pass its own bearer (a JWT) along with the session
		// cookie; treating that as a failed token would lock every signed-in
		// user out of these routes.
		scheme, plain, _ := strings.Cut(h, " ")
		plain = strings.TrimSpace(plain)
		if !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(plain, store.APITokenPrefix) {
			session(w, r)
			return
		}
		now := time.Now()
		tok, err := s.st.LookupAPIToken(r.Context(), plain, now)
		if err == nil && !tok.HasCap(capability) {
			err = fmt.Errorf("%w: %q lacks capability %q", store.ErrAPITokenInvalid, tok.Name, capability)
		}
		if err != nil {
			if !errors.Is(err, store.ErrAPITokenInvalid) {
				internalError(w, err)
				return
			}
			// One answer for every reason, as for enrolment: which guesses came
			// close is not the caller's to learn.
			log.Printf("api-token: refused a token from %s: %v", s.clientIP(r), err)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "rejected"})
			return
		}
		if err := s.st.TouchAPIToken(r.Context(), tok.ID, now); err != nil {
			log.Printf("api-token: could not record use of %q: %v", tok.Name, err)
		}
		next(w, r.WithContext(context.WithValue(r.Context(), apiTokenKey, tok)))
	}
}

// Authenticator is the part of OIDC the API needs. Nil means smokeng is
// running unauthenticated, which is only permitted on loopback.
type Authenticator interface {
	SessionFrom(r *http.Request) (auth.Session, bool)
	Routes(mux *http.ServeMux)
}

// requireRole wraps a handler so that only sessions holding at least the
// given role reach it. Reads need a viewer, writes need an admin: the two
// roles the design allows, and no more.
//
// The check is on the method rather than on each route because the rule is
// uniform — anything that changes state is an admin action — and a per-route
// list would eventually miss a route.
func (s *server) requireRole(want auth.Role, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil {
			next(w, r)
			return
		}
		sess, ok := s.auth.SessionFrom(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "not signed in",
				"login": "/auth/login",
			})
			return
		}
		if want == auth.RoleAdmin && sess.Role != auth.RoleAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "this action needs the admin role",
			})
			return
		}
		next(w, r)
	}
}

// handleMe reports who the caller is, so the UI can show the signed-in user
// and hide controls it knows will be refused.
func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"auth_enabled":  false,
			"role":          string(auth.RoleAdmin),
			"version":       s.version,
			"external_url":  s.externalURL,
		})
		return
	}
	sess, ok := s.auth.SessionFrom(r)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
			"auth_enabled":  true,
		})
		return
	}
	body := map[string]any{
		"authenticated": true,
		"auth_enabled":  true,
		"version":       s.version,
		"subject":       sess.Subject,
		"email":         sess.Email,
		"name":          sess.Name,
		"role":          string(sess.Role),
	}
	// Only for an admin, and only because the grants page would otherwise be
	// lying by omission: adding a grant changes nothing at all while every
	// authenticated user can already read everything. It is a configuration
	// detail, so it is not told to anyone who cannot act on it.
	if sess.Role == auth.RoleAdmin {
		body["default_role"] = string(s.defaultRole)
		if s.externalURL != "" {
			body["external_url"] = s.externalURL
		}
	}
	writeJSON(w, http.StatusOK, body)
}
