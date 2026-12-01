package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeIDP is the smallest OIDC provider the login flow accepts: discovery, one
// RSA key, and a token endpoint that signs an ID token carrying the nonce the
// test read from the authorization request.
type fakeIDP struct {
	srv   *httptest.Server
	key   *rsa.PrivateKey
	nonce string
}

const fakeClientID = "smokeng"

func newFakeIDP(t *testing.T) (*Authenticator, *fakeIDP) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &fakeIDP{key: key}
	b64 := base64.RawURLEncoding.EncodeToString
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{
			"issuer":                                idp.srv.URL,
			"authorization_endpoint":                idp.srv.URL + "/authorize",
			"token_endpoint":                        idp.srv.URL + "/token",
			"jwks_uri":                              idp.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now().Unix()
		claims, _ := json.Marshal(map[string]any{
			"iss": idp.srv.URL, "aud": fakeClientID, "sub": "user-1",
			"nonce": idp.nonce, "iat": now, "exp": now + 300,
		})
		signed := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(claims)
		sum := sha256.Sum256([]byte(signed))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		reply(w, map[string]string{
			"access_token": "a", "token_type": "Bearer", "id_token": signed + "." + b64(sig),
		})
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)

	a, err := New(t.Context(), Config{
		Issuer: idp.srv.URL, ClientID: fakeClientID, AdminValue: "admins", Insecure: true,
		RedirectURL: "http://smokeng.test/auth/callback",
	}, []byte("a-32-byte-test-key-for-hmac-abcd"))
	if err != nil {
		t.Fatal(err)
	}
	return a, idp
}

// signIn walks the round trip the way a browser does: /auth/login, off to the
// provider, back to /auth/callback with the state cookie. rewrite, when given,
// edits what the cookie holds in between, as any client can. It returns the
// URL the browser was sent to at the provider and where the callback sent it
// afterwards, and fails unless the callback also signed the browser in.
func signIn(t *testing.T, a *Authenticator, idp *fakeIDP, loginURL string, rewrite func(map[string]string)) (toIDP *url.URL, landed string) {
	t.Helper()
	mux := http.NewServeMux()
	a.Routes(mux)

	login := httptest.NewRecorder()
	mux.ServeHTTP(login, httptest.NewRequest("GET", loginURL, nil))
	toIDP, err := url.Parse(login.Header().Get("Location"))
	if err != nil || login.Code != http.StatusFound || len(login.Result().Cookies()) != 1 {
		t.Fatalf("login: status %d, Location %q, %d cookies", login.Code,
			login.Header().Get("Location"), len(login.Result().Cookies()))
	}
	idp.nonce = toIDP.Query().Get("nonce")

	state := login.Result().Cookies()[0]
	if rewrite != nil {
		raw, err := base64.RawURLEncoding.DecodeString(state.Value)
		if err != nil {
			t.Fatal(err)
		}
		var pending map[string]string
		if err := json.Unmarshal(raw, &pending); err != nil {
			t.Fatal(err)
		}
		rewrite(pending)
		raw, _ = json.Marshal(pending)
		state.Value = base64.RawURLEncoding.EncodeToString(raw)
	}

	req := httptest.NewRequest("GET", "/auth/callback?code=c&state="+url.QueryEscape(toIDP.Query().Get("state")), nil)
	req.AddCookie(state)
	back := httptest.NewRecorder()
	mux.ServeHTTP(back, req)
	if back.Code != http.StatusFound {
		t.Fatalf("callback: status %d: %s", back.Code, back.Body)
	}
	check := httptest.NewRequest("GET", "/", nil)
	for _, c := range back.Result().Cookies() {
		check.AddCookie(c)
	}
	if _, ok := a.SessionFrom(check); !ok {
		t.Fatal("callback redirected without a session cookie")
	}
	return toIDP, back.Header().Get("Location")
}

// A link opened while signed out lands on the screen it points at once the
// sign-in is done, and the provider is not told which screen that was.
func TestSignInReturnsToThePageThatWasAskedFor(t *testing.T) {
	a, idp := newFakeIDP(t)
	for _, want := range []string{"/?target=12", "/?view=graphs", "/"} {
		toIDP, got := signIn(t, a, idp, "/auth/login?return="+url.QueryEscape(want), nil)
		if got != want {
			t.Errorf("return %q: landed on %q", want, got)
		}
		// The whole "target=12", not the bare word: state, nonce and the PKCE
		// challenge are random base64url, which can spell "view" but holds no "=".
		if _, asked, ok := strings.Cut(want, "?"); ok {
			for name, values := range toIDP.Query() {
				if strings.Contains(strings.Join(values, " "), asked) {
					t.Errorf("return %q travelled to the provider in %q", want, name)
				}
			}
		}
	}
	if _, got := signIn(t, a, idp, "/auth/login", nil); got != "/" {
		t.Errorf("no return: landed on %q, want /", got)
	}
}

// The page to return to is the client's word twice over: once as a query
// parameter, once as the contents of a cookie that is not signed. Neither may
// send the browser anywhere but a path on this origin.
func TestSignInRefusesAReturnThatLeavesThisOrigin(t *testing.T) {
	a, idp := newFakeIDP(t)
	for _, c := range []struct{ name, value string }{
		{"another host", "//evil.example/"},
		{"another host, three slashes", "///evil.example/"},
		{"a backslash a browser reads as a slash", `/\evil.example/`},
		{"a backslash further on", `/x\y`},
		{"absolute URL", "https://evil.example/"},
		{"a scheme without slashes", "javascript:alert(1)"},
		{"not rooted", "evil.example/x"},
		{"a tab a browser drops", "/\t/evil.example/"},
		{"a newline a browser drops", "/\n/evil.example/"},
		{"a header split", "/\r\nSet-Cookie: x=y"},
		{"NUL", "/\x00"},
		{"DEL", "/\x7f"},
		{"an escape that does not parse", "/%zz"},
		{"too long", "/?" + strings.Repeat("a", maxReturn)},
	} {
		if _, got := signIn(t, a, idp, "/auth/login?return="+url.QueryEscape(c.value), nil); got != "/" {
			t.Errorf("%s, as a parameter: landed on %q, want /", c.name, got)
		}
		_, got := signIn(t, a, idp, "/auth/login?return=%2F%3Ftarget%3D12", func(p map[string]string) {
			p["return"] = c.value
		})
		if got != "/" {
			t.Errorf("%s, written into the cookie: landed on %q, want /", c.name, got)
		}
	}
	// Allowed, because it is a path here; what matters is that it stays one.
	if _, got := signIn(t, a, idp, "/auth/login?return="+url.QueryEscape("/..//evil.example/"), nil); strings.HasPrefix(got, "//") || !strings.HasPrefix(got, "/") {
		t.Errorf("a path with dot segments landed on %q, which is not a path on this origin", got)
	}
}

// A browser drops a cookie over 4096 bytes, and the callback then has no state
// to check: a link could make sign-in fail for whoever follows it. The longest
// return that is accepted, made of what JSON writes longest, has to fit.
func TestTheLongestReturnStillFitsInTheStateCookie(t *testing.T) {
	a, _ := newFakeIDP(t)
	mux := http.NewServeMux()
	a.Routes(mux)
	longest := "/" + strings.Repeat("&", maxReturn-1)
	login := httptest.NewRecorder()
	mux.ServeHTTP(login, httptest.NewRequest("GET", "/auth/login?return="+url.QueryEscape(longest), nil))
	c := login.Result().Cookies()[0]
	raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
	var pending map[string]string
	if err := json.Unmarshal(raw, &pending); err != nil || pending["return"] != longest {
		t.Fatalf("the longest return was not kept: %v, %d bytes", err, len(pending["return"]))
	}
	if n := len(c.Name) + len(c.Value); n > 4096 {
		t.Errorf("state cookie is %d bytes, more than a browser stores", n)
	}
}
