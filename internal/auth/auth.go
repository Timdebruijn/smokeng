package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "smokeng_session"
	stateCookie   = "smokeng_oidc"
	sessionTTL    = 12 * time.Hour
	// maxReturn bounds the page to come back to after sign-in. It travels in
	// the state cookie as JSON, which can write one byte as six, and a browser
	// drops a cookie over 4096 bytes: the sign-in would then fail on return.
	maxReturn = 256
)

// Config describes the identity provider and how its claims map onto roles.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	// AdminClaim is the ID-token claim listing a user's groups; AdminValue
	// the membership that grants the admin role. With AdminValue empty every
	// authenticated user is an admin, which Authenticator warns about rather
	// than leaving to be discovered.
	AdminClaim string
	AdminValue string
	// EveryoneIsAdmin must be set to run without an AdminValue: it makes every
	// user the provider authenticates an admin. It is a choice, never what
	// leaving AdminValue empty arrives at on its own, and not with AdminValue.
	EveryoneIsAdmin bool
	// Insecure allows the session cookie over plain HTTP, for local
	// development only.
	Insecure bool
	// HTTPS reports whether a request reached the browser over TLS although it
	// arrived here as plain HTTP, as it does behind a proxy that terminates it.
	// When it says so the cookie is Secure whatever Insecure says, so a proxy on
	// loopback in front of a server that was never told its public URL does not
	// leave the session cookie free to travel over http. Nil means never.
	HTTPS func(*http.Request) bool
}

// Authenticator handles the OIDC login flow and turns its result into a
// signed session cookie.
type Authenticator struct {
	cfg      Config
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	signer   *signer
}

// New builds an Authenticator, discovering the provider's endpoints. The
// signing key is supplied by the caller so it can be persisted; a fresh key
// would log everyone out on every restart.
func New(ctx context.Context, cfg Config, signingKey []byte) (*Authenticator, error) {
	switch {
	case cfg.AdminValue == "" && !cfg.EveryoneIsAdmin:
		return nil, errors.New("auth: no admin group (AdminValue) and EveryoneIsAdmin not set; " +
			"every authenticated user would be an admin")
	case cfg.AdminValue != "" && cfg.EveryoneIsAdmin:
		return nil, errors.New("auth: both an admin group and EveryoneIsAdmin given; choose one")
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("auth: discover %s: %w", cfg.Issuer, err)
	}
	if cfg.AdminClaim == "" {
		cfg.AdminClaim = "groups"
	}
	if cfg.AdminValue == "" {
		log.Printf("auth: no admin group configured, as asked, so every authenticated user is an admin")
	}
	return &Authenticator{
		cfg:      cfg,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email", cfg.AdminClaim},
		},
		signer: &signer{key: signingKey},
	}, nil
}

// Routes registers the login endpoints on mux.
func (a *Authenticator) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", a.handleLogin)
	mux.HandleFunc("GET /auth/callback", a.handleCallback)
	mux.HandleFunc("POST /auth/logout", a.handleLogout)
}

// handleLogin starts the flow, remembering state, nonce and PKCE verifier in
// a short-lived cookie so the callback can check what it gets back. The page
// the browser was on (?return=) goes in the same cookie, so it lives exactly
// as long as the state it belongs to and is never shown to the provider.
func (a *Authenticator) handleLogin(w http.ResponseWriter, r *http.Request) {
	state, nonce, verifier := randomToken(), randomToken(), oauth2.GenerateVerifier()
	pending, err := json.Marshal(map[string]string{
		"state": state, "nonce": nonce, "verifier": verifier,
		"return": safeReturn(r.URL.Query().Get("return")),
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, a.cookie(r, stateCookie, base64.RawURLEncoding.EncodeToString(pending), 10*time.Minute))
	http.Redirect(w, r, a.oauth.AuthCodeURL(state,
		oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (a *Authenticator) handleCallback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(stateCookie)
	if err != nil {
		http.Error(w, "login expired, try again", http.StatusBadRequest)
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		http.Error(w, "bad login state", http.StatusBadRequest)
		return
	}
	var pending map[string]string
	if err := json.Unmarshal(raw, &pending); err != nil {
		http.Error(w, "bad login state", http.StatusBadRequest)
		return
	}
	// Clear it either way: the state is single-use.
	http.SetCookie(w, a.cookie(r, stateCookie, "", -time.Hour))

	if r.URL.Query().Get("state") != pending["state"] {
		http.Error(w, "state mismatch", http.StatusBadRequest)
		return
	}
	token, err := a.oauth.Exchange(r.Context(), r.URL.Query().Get("code"),
		oauth2.VerifierOption(pending["verifier"]))
	if err != nil {
		log.Printf("auth: token exchange: %v", err)
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok {
		http.Error(w, "provider returned no id_token", http.StatusUnauthorized)
		return
	}
	idToken, err := a.verifier.Verify(r.Context(), rawID)
	if err != nil {
		log.Printf("auth: verify id_token: %v", err)
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	if idToken.Nonce != pending["nonce"] {
		http.Error(w, "nonce mismatch", http.StatusBadRequest)
		return
	}

	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	_ = idToken.Claims(&claims)

	sess := Session{
		Subject: idToken.Subject,
		Email:   claims.Email,
		Name:    claims.Name,
		Role:    a.roleFor(idToken),
		Groups:  a.groupsFor(idToken),
		Expires: time.Now().Add(sessionTTL).Unix(),
	}
	value, err := a.signer.encode(sess)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, a.cookie(r, sessionCookie, value, sessionTTL))
	// Checked again here, not only at login: the state cookie is not signed,
	// so what comes back in it is whatever the browser chose to send.
	http.Redirect(w, r, safeReturn(pending["return"]), http.StatusFound)
}

// safeReturn turns the page a client asked to come back to into a path on this
// origin, or "/" when it is anything else. The value is the client's, so it
// must never reach a Location header without passing through here.
//
// Only a path that starts with exactly one "/" stays on this origin: "//host"
// names another host, and so does "/\host" to a browser, which reads "\" as
// "/". Browsers also drop tabs and newlines from a URL before reading it, which
// would turn "/\t/host" into "//host", so no control character is let through.
func safeReturn(s string) string {
	if len(s) > maxReturn || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") ||
		strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return "/"
	}
	// http.Redirect parses the value the same way and sends what it cannot
	// parse untouched; refuse that rather than rely on what a browser makes of it.
	if u, err := url.Parse(s); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return s
}

func (a *Authenticator) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.cookie(r, sessionCookie, "", -time.Hour))
	w.WriteHeader(http.StatusNoContent)
}

// roleFor maps the provider's claims onto a role.
func (a *Authenticator) roleFor(idToken *oidc.IDToken) Role {
	var all map[string]any
	if err := idToken.Claims(&all); err != nil {
		return RoleViewer
	}
	return roleFromClaims(all, a.cfg.AdminClaim, a.cfg.AdminValue)
}

// groupsFor reads the same claim the admin check uses. The claim that says
// which groups someone is in is the claim that grants are keyed on; asking an
// operator to configure a second one for the same fact would be a way to get
// them out of step.
func (a *Authenticator) groupsFor(idToken *oidc.IDToken) []string {
	var all map[string]any
	if err := idToken.Claims(&all); err != nil {
		return nil
	}
	return groupsFromClaims(all, a.cfg.AdminClaim)
}

func groupsFromClaims(claims map[string]any, claimName string) []string {
	switch v := claims[claimName].(type) {
	case string:
		// A list in one string is comma-separated. Spaces are part of a name
		// ("Domain Admins"); splitting on them would let a group called
		// "x smokeng-admins" match an admin value of "smokeng-admins".
		var out []string
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// roleFromClaims decides the role. Anything not recognised as an admin is a
// viewer: read access is the safe default, so a provider that renames a claim
// or stops sending it demotes people rather than promoting them.
func roleFromClaims(claims map[string]any, claimName, adminValue string) Role {
	if adminValue == "" {
		return RoleAdmin
	}
	if slices.Contains(groupsFromClaims(claims, claimName), adminValue) {
		return RoleAdmin
	}
	return RoleViewer
}

func (a *Authenticator) cookie(r *http.Request, name, value string, ttl time.Duration) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   !a.cfg.Insecure || (a.cfg.HTTPS != nil && a.cfg.HTTPS(r)),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	}
}

// SessionFrom returns the caller's session, if the request carries a valid one.
func (a *Authenticator) SessionFrom(r *http.Request) (Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return Session{}, false
	}
	sess, err := a.signer.decode(c.Value)
	if err != nil {
		return Session{}, false
	}
	return sess, true
}

func randomToken() string {
	var b [24]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
