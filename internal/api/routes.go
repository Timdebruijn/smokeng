package api

import (
	"net/http"
	"strings"

	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/store"
)

// routeClass says what a route does about authorisation. Every route declares
// one (DESIGN.md §7.4).
//
// Enforcement lives at the API boundary rather than in the store, which buys
// one enforcement point and costs the obvious risk: an endpoint added later
// that forgets to filter is a disclosure, not a bug. That risk is paid for
// here — the router records what every route declared, and a test fails when a
// route exists that nobody classified. Forgetting becomes a red build.
type routeClass string

const (
	// classPublic needs no session: the health check and the UI shell, which
	// holds no data of its own. The OIDC login routes (/auth/login,
	// /auth/callback, /auth/logout) are not registered through this router at
	// all — the Authenticator wires them onto the mux directly in New(), since
	// they exist to establish the session this router's other classes assume.
	classPublic routeClass = "public"
	// classGlobalAdmin is for what a grant never confers — agents, enrolment
	// tokens, grants themselves, /metrics, and TOML import and export, which
	// are declarative over the whole tree.
	classGlobalAdmin routeClass = "global-admin"
	// classScopedRead returns only what the caller's scope contains.
	classScopedRead routeClass = "scoped-read"
	// classScopedWrite additionally requires editor on the node it touches.
	classScopedWrite routeClass = "scoped-write"
	// classAgentSigned carries its own Ed25519 credential and is deliberately
	// outside the session middleware entirely.
	classAgentSigned routeClass = "agent-signed"
	// classIntegrationRead is classScopedRead that a monitoring tool may also
	// reach with an API token carrying the right capability. The integration
	// classes are the only ones that look at the Authorization header; every
	// other class ignores it, so a token cannot reach what it was not minted for.
	classIntegrationRead routeClass = "integration-read"
	// classIntegrationAck is the one change a token can make: acknowledging
	// alerts, with a token that carries the ack capability. Reached with a
	// session instead, the handler asks for editor on the node like any
	// scoped write.
	classIntegrationAck routeClass = "integration-ack"
	// classMetricsPublic is /metrics when the operator has explicitly opened
	// it for a scraper, which cannot present a session cookie.
	classMetricsPublic routeClass = "metrics-public"
)

// router records the class of every route as it is registered, so the set can
// be asserted on.
type router struct {
	mux     *http.ServeMux
	s       *server
	classes map[string]routeClass
}

func newRouter(s *server) *router {
	return &router{mux: http.NewServeMux(), s: s, classes: map[string]routeClass{}}
}

// handle registers a route under a class, and applies the session middleware
// that class implies. Declaring the class and choosing the middleware are the
// same act, so the two cannot disagree.
func (rt *router) handle(class routeClass, pattern string, h http.HandlerFunc) {
	if _, dup := rt.classes[pattern]; dup {
		panic("api: route registered twice: " + pattern)
	}
	rt.classes[pattern] = class
	switch class {
	case classGlobalAdmin:
		h = rt.s.requireRole(auth.RoleAdmin, h)
	case classScopedRead, classScopedWrite:
		// The handler resolves and applies the scope itself; requiring a
		// session here keeps an anonymous caller from reaching it at all.
		h = rt.s.requireRole(auth.RoleViewer, h)
	case classIntegrationRead:
		// A token skips the origin check like any non-browser caller, so the
		// class must never carry a change: refuse to register one.
		if m, _, _ := strings.Cut(pattern, " "); m != http.MethodGet && m != http.MethodHead {
			panic("api: integration-read route must be GET or HEAD: " + pattern)
		}
		h = rt.s.requireSessionOrToken(store.CapStatus, h)
	case classIntegrationAck:
		// Only POST. The origin check still guards the session path: a browser
		// says where a request came from, and a token is no browser's.
		if m, _, _ := strings.Cut(pattern, " "); m != http.MethodPost {
			panic("api: integration-ack route must be POST: " + pattern)
		}
		h = rt.s.requireSessionOrToken(store.CapAck, h)
	case classPublic, classAgentSigned, classMetricsPublic:
		// Deliberately unwrapped.
	default:
		panic("api: unknown route class " + string(class))
	}
	rt.mux.HandleFunc(pattern, h)
}

// handler is what New returns. It is an http.Handler like any other; the
// reference to the server exists so the route-coverage test can assert on the
// table the router actually built, rather than on a copy of it in the test.
type handler struct {
	http.Handler
	srv *server
}
