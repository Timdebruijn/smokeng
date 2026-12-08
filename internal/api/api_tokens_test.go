package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

const integrationTestRoute = "/test/integration"

// tokenServer is a server with a throwaway route in the integration-read class,
// since no real route uses it yet. The route reports what the caller's scope
// lets it see, which is all a later endpoint will build on.
func tokenServer(t *testing.T, f fixture, sess *auth.Session) http.Handler {
	t.Helper()
	opts := Options{Alerts: alert.NewManager(f.st, nil), DefaultRole: auth.RoleNone}
	if sess != nil {
		opts.Auth = &fakeAuth{session: sess}
	} else {
		opts.Auth = &fakeAuth{}
	}
	h := New(f.st, opts, fstest.MapFS{})
	srv := h.(*handler).srv
	srv.routes.handle(classIntegrationRead, "GET "+integrationTestRoute, func(w http.ResponseWriter, r *http.Request) {
		targets, err := f.st.ListTargets(r.Context())
		if err != nil {
			internalError(w, err)
			return
		}
		tr, err := tree.New(targets)
		if err != nil {
			internalError(w, err)
			return
		}
		sc, err := srv.scopeFor(r, tr)
		if err != nil {
			internalError(w, err)
			return
		}
		var visible []int64
		var writable bool
		for _, tg := range targets {
			if sc.Visible(tg.ID) {
				visible = append(visible, tg.ID)
			}
			writable = writable || sc.CanWrite(tg.ID)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"visible": visible, "writable": writable, "who": sc.Who(&f.hstA, "someone@example.test"),
			"admin": sc.IsGlobalAdmin(),
		})
	})
	return h
}

func tokReq(h http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func mint(t *testing.T, st *store.SQLite, name string, target *int64, caps []string, exp *time.Time) store.APIToken {
	t.Helper()
	tok, err := st.MintAPIToken(context.Background(), name, target, caps, exp, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func visibleIDs(t *testing.T, rec *httptest.ResponseRecorder) (ids []int64, body map[string]any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, v := range body["visible"].([]any) {
		ids = append(ids, int64(v.(float64)))
	}
	return ids, body
}

func TestTokenScopeOnIntegrationRoute(t *testing.T) {
	f := twoCustomers(t)
	h := tokenServer(t, f, nil)
	whole := mint(t, f.st, "whole", nil, []string{store.CapStatus}, nil)
	scoped := mint(t, f.st, "scoped", &f.groupA, []string{store.CapStatus}, nil)

	ids, body := visibleIDs(t, tokReq(h, "GET", integrationTestRoute, scoped.Plaintext, nil))
	has := func(id int64) bool {
		for _, v := range ids {
			if v == id {
				return true
			}
		}
		return false
	}
	if !has(f.groupA) || !has(f.hstA) {
		t.Errorf("the token's own subtree is not visible: %v", ids)
	}
	if has(f.groupB) || has(f.hstB) || has(1) {
		t.Errorf("a sibling or the root is visible to a scoped token: %v", ids)
	}
	if body["writable"] != false || body["who"] != "" || body["admin"] != false {
		t.Errorf("a token is more than a viewer: %v", body)
	}

	ids, body = visibleIDs(t, tokReq(h, "GET", integrationTestRoute, whole.Plaintext, nil))
	if !has(f.hstB) || !has(f.hstA) {
		t.Errorf("a whole-tree token misses nodes: %v", ids)
	}
	if body["writable"] != false || body["who"] != "" || body["admin"] != false {
		t.Errorf("a whole-tree token is more than a viewer: %v", body)
	}
}

func TestTokenRefusals(t *testing.T) {
	f := twoCustomers(t)
	h := tokenServer(t, f, nil)
	// Minted in the past straight through the store, which the API would
	// refuse, so the test needs no clock and no sleep.
	minted, gone := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	expiring, err := f.st.MintAPIToken(context.Background(), "expiring", nil, []string{store.CapStatus}, &gone, "", minted)
	if err != nil {
		t.Fatal(err)
	}
	revoked := mint(t, f.st, "revoked", nil, []string{store.CapStatus}, nil)
	if err := f.st.RevokeAPIToken(context.Background(), revoked.ID); err != nil {
		t.Fatal(err)
	}
	// Only one capability exists, so a token lacking one is a valid token
	// presented to a route that asks for another word.
	good := mint(t, f.st, "good", nil, []string{store.CapStatus}, nil)
	h.(*handler).srv.routes.mux.HandleFunc("GET /test/other-cap",
		h.(*handler).srv.requireSessionOrToken("ack", func(http.ResponseWriter, *http.Request) {}))

	for name, c := range map[string]struct{ path, bearer string }{
		"unknown":          {integrationTestRoute, "smka_doesnotexist"},
		"expired":          {integrationTestRoute, expiring.Plaintext},
		"revoked":          {integrationTestRoute, revoked.Plaintext},
		"wrong capability": {"/test/other-cap", good.Plaintext},
	} {
		rec := tokReq(h, "GET", c.path, c.bearer, nil)
		if rec.Code != http.StatusUnauthorized || strings.TrimSpace(rec.Body.String()) != `{"error":"rejected"}` {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// A token must not reach anything it was not minted for, whatever it is
// scoped to: the header is read by one route class and ignored by the rest.
func TestTokenIsRefusedOnOtherClasses(t *testing.T) {
	f := twoCustomers(t)
	tok := mint(t, f.st, "t", nil, []string{store.CapStatus}, nil)
	h := New(f.st, Options{Alerts: alert.NewManager(f.st, nil), Auth: &fakeAuth{}}, fstest.MapFS{})
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/targets"},      // scoped-read
		{"POST", "/api/v1/silences"},    // scoped-write
		{"GET", "/api/v1/api-tokens"},   // global-admin
		{"POST", "/api/v1/api-tokens"},  // global-admin
		{"GET", "/api/v1/agent-tokens"}, // global-admin
		{"GET", "/api/v1/config"},       // global-admin
		{"GET", "/metrics"},             // global-admin unless MetricsPublic
	} {
		if rec := tokReq(h, c.method, c.path, tok.Plaintext, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with a token = %d, want 401", c.method, c.path, rec.Code)
		}
	}
}

func TestSessionStillWorksOnIntegrationRoute(t *testing.T) {
	f := twoCustomers(t)
	if rec := tokReq(tokenServer(t, f, nil), "GET", integrationTestRoute, "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", rec.Code)
	}
	admin := tokenServer(t, f, &auth.Session{Subject: "a", Role: auth.RoleAdmin, Expires: 1 << 40})
	if _, body := visibleIDs(t, tokReq(admin, "GET", integrationTestRoute, "", nil)); body["admin"] != true {
		t.Errorf("an admin session is not admin on the integration route: %v", body)
	}
	// A token that fails is not rescued by a session cookie sent with it.
	if rec := tokReq(admin, "GET", integrationTestRoute, "smka_bad", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token with a session = %d, want 401", rec.Code)
	}
	// A bearer that is not ours (a proxy's JWT, an enrolment token) is not a
	// token at all: the session decides.
	for _, other := range []string{"eyJhbGciOiJSUzI1NiJ9.e30.sig", "smk_whatever"} {
		if _, body := visibleIDs(t, tokReq(admin, "GET", integrationTestRoute, other, nil)); body["admin"] != true {
			t.Errorf("foreign bearer %q with an admin session: %v", other, body)
		}
	}
	// A good token narrows an admin's session to the token's scope: the
	// script gets what the token was minted for, whoever runs it.
	tok := mint(t, f.st, "narrow", &f.groupA, []string{store.CapStatus}, nil)
	ids, body := visibleIDs(t, tokReq(admin, "GET", integrationTestRoute, tok.Plaintext, nil))
	if body["admin"] != false || slices.Contains(ids, f.groupB) {
		t.Errorf("a token with an admin session is not narrowed to the token: %v %v", ids, body)
	}
}

func TestIntegrationClassRefusesChanges(t *testing.T) {
	f := twoCustomers(t)
	srv := tokenServer(t, f, nil).(*handler).srv
	defer func() {
		if recover() == nil {
			t.Error("a POST route registered as integration-read")
		}
	}()
	srv.routes.handle(classIntegrationRead, "POST /test/change", func(http.ResponseWriter, *http.Request) {})
}

// Without authentication the class is as open as scoped-read, and a token is
// not consulted.
func TestIntegrationRouteWithoutAuth(t *testing.T) {
	f := twoCustomers(t)
	h := New(f.st, Options{Alerts: alert.NewManager(f.st, nil)}, fstest.MapFS{})
	h.(*handler).srv.routes.handle(classIntegrationRead, "GET "+integrationTestRoute, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	if rec := tokReq(h, "GET", integrationTestRoute, "", nil); rec.Code != http.StatusNoContent {
		t.Errorf("no auth, no header = %d", rec.Code)
	}
}

func TestTokenAdminAPI(t *testing.T) {
	f := twoCustomers(t)
	admin := authedServerFor(t, f, &auth.Session{Subject: "a", Email: "admin@example.test", Role: auth.RoleAdmin, Expires: 1 << 40})

	rec := tokReq(admin, "POST", "/api/v1/api-tokens", "", map[string]any{
		"name": "poller", "target_id": f.groupA, "caps": []string{"status"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint = %d %s", rec.Code, rec.Body)
	}
	var minted map[string]any
	json.Unmarshal(rec.Body.Bytes(), &minted)
	plain, _ := minted["token"].(string)
	if !strings.HasPrefix(plain, store.APITokenPrefix) || minted["created_by"] != "admin@example.test" {
		t.Errorf("mint response = %v", minted)
	}

	rec = tokReq(admin, "GET", "/api/v1/api-tokens", "", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), plain) || strings.Contains(rec.Body.String(), "token_hash") {
		t.Fatalf("list = %d, leaks a secret: %s", rec.Code, rec.Body)
	}
	var list struct {
		Tokens []map[string]any `json:"tokens"`
	}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Tokens) != 1 || list.Tokens[0]["target_path"] != "/GemeenteA" || list.Tokens[0]["last4"] != plain[len(plain)-4:] ||
		list.Tokens[0]["expired"] != false {
		t.Errorf("list = %v", list.Tokens)
	}

	for name, c := range map[string]struct {
		body map[string]any
		want string
	}{
		"unknown cap":    {map[string]any{"name": "a", "caps": []string{"root"}}, "unknown capability"},
		"unknown target": {map[string]any{"name": "a", "caps": []string{"status"}, "target_id": 9999}, "no target"},
		"past expiry":    {map[string]any{"name": "a", "caps": []string{"status"}, "expires_at": 1000}, "in the past"},
		"duplicate":      {map[string]any{"name": "poller", "caps": []string{"status"}}, "already exists"},
		"no name":        {map[string]any{"caps": []string{"status"}}, "needs a name"},
	} {
		rec := tokReq(admin, "POST", "/api/v1/api-tokens", "", c.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	if rec := tokReq(admin, "DELETE", "/api/v1/api-tokens/"+itoa(int64(list.Tokens[0]["id"].(float64))), "", nil); rec.Code != http.StatusNoContent {
		t.Errorf("revoke = %d", rec.Code)
	}
	if _, err := f.st.LookupAPIToken(context.Background(), plain, time.Now()); err == nil {
		t.Error("a revoked token still works")
	}
	if rec := tokReq(admin, "DELETE", "/api/v1/api-tokens/999", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("revoke unknown = %d", rec.Code)
	}
}

func TestTokenAdminAPIRefusesNonAdmin(t *testing.T) {
	f := twoCustomers(t)
	viewer := authedServerFor(t, f, &auth.Session{Subject: "v", Role: auth.RoleViewer, Expires: 1 << 40})
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/api-tokens"}, {"POST", "/api/v1/api-tokens"}, {"DELETE", "/api/v1/api-tokens/1"},
	} {
		if rec := tokReq(viewer, c.method, c.path, "", map[string]any{"name": "x", "caps": []string{"status"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as viewer = %d, want 403", c.method, c.path, rec.Code)
		}
	}
}

func authedServerFor(t *testing.T, f fixture, sess *auth.Session) http.Handler {
	t.Helper()
	return New(f.st, Options{Alerts: alert.NewManager(f.st, nil), Auth: &fakeAuth{session: sess}}, fstest.MapFS{})
}
