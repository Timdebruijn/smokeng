// Package api serves the HTTP API and the embedded web UI (DESIGN.md §7).
package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/ingest"
	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// AlertView is what the API needs of the alert manager.
type AlertView interface {
	// Observe evaluates finalized measurements: what an agent submitted, as the
	// prober hands over its own.
	Observe(ctx context.Context, ms []alert.Input)
	Firing() []alert.Alert
	// Delivering reports whether transitions go anywhere beyond the log.
	// Evaluation no longer depends on it, so the two are separate facts.
	Delivering() bool
	// Acknowledge marks a firing alert seen (or clears it), returning whether a
	// firing alert existed to change.
	Acknowledge(ctx context.Context, ruleID, targetID, agentID int64, family tree.Family, ack bool, by string) (bool, error)
	// AckSeries acknowledges, in one step, every alert firing on a series that
	// is not acknowledged yet.
	AckSeries(ctx context.Context, targetID, agentID int64, family tree.Family, by string) (firing, acked int, err error)
	// Silences: suppress delivery and attention for matching alerts over a time
	// window, applied at once rather than at the next reload.
	ListSilences() []alert.Silence
	AddSilence(ctx context.Context, s alert.Silence) (alert.Silence, error)
	RemoveSilence(ctx context.Context, id int64) (bool, error)
	// Golden baselines: a captured reference distribution per shape rule, and
	// the reference a shape rule is currently comparing against.
	Baselines() []alert.Baselined
	CaptureBaseline(ctx context.Context, b alert.Baselined) error
	ClearBaseline(ctx context.Context, ruleID int64) (bool, error)
	// ShapeReferenceDetail returns the reference with the series a golden one was
	// captured from, read together.
	ShapeReferenceDetail(ruleID, targetID, agentID int64, family tree.Family) alert.ShapeRef
}

// Store is everything the API persists through: the measurement store plus
// the alert and agent tables.
type Store interface {
	store.Store
	ListAlertRules(ctx context.Context) ([]alert.Rule, error)
	UpsertAlertRule(ctx context.Context, r *alert.Rule) error
	DeleteAlertRule(ctx context.Context, id int64) error
	ListAlertEvents(ctx context.Context, limit int) ([]alert.Event, error)
	ListAlertEventsFor(ctx context.Context, targetID int64, limit int) ([]alert.Event, error)
	ListAgents(ctx context.Context) ([]store.AgentRecord, error)
	LatestIntervals(ctx context.Context, keys []store.SeriesKey) (map[store.SeriesKey]store.Measurement, error)
	TouchAgent(ctx context.Context, id, at int64, version string) error
	SetAgentFeatures(ctx context.Context, id int64, features string) error
	PathChanges(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]store.PathChange, error)
	IngestPaths(ctx context.Context, agentID int64, cs []store.PathChange) (int, error)
	MintEnrolmentToken(ctx context.Context, name string, ttl time.Duration, now time.Time) (store.EnrolmentToken, error)
	RedeemEnrolmentToken(ctx context.Context, tok string, pub ed25519.PublicKey, now time.Time) (store.AgentRecord, error)
	ListEnrolmentTokens(ctx context.Context) ([]store.EnrolmentToken, error)
	RevokeEnrolmentToken(ctx context.Context, id int64) error
	RenameAgent(ctx context.Context, id int64, name string) (int, error)
	SetAgentEnabled(ctx context.Context, id int64, enabled bool) error
	RemoveAgent(ctx context.Context, id int64) error
	ListGrants(ctx context.Context) ([]store.Grant, error)
	UpsertGrant(ctx context.Context, g *store.Grant) error
	DeleteGrant(ctx context.Context, id int64) error
	MintAPIToken(ctx context.Context, name string, targetID *int64, caps []string, expiresAt *time.Time, createdBy string, now time.Time) (store.APIToken, error)
	ListAPITokens(ctx context.Context) ([]store.APIToken, error)
	RevokeAPIToken(ctx context.Context, id int64) error
	LookupAPIToken(ctx context.Context, plaintext string, now time.Time) (store.APIToken, error)
	TouchAPIToken(ctx context.Context, id int64, now time.Time) error
	GetIRTTKey(ctx context.Context, endpoint string) (store.IRTTKey, bool, error)
	PutIRTTKey(ctx context.Context, endpoint, key, by string, now time.Time) error
	DeleteIRTTKey(ctx context.Context, endpoint string) error
}

type server struct {
	st     Store
	alerts AlertView
	auth   Authenticator
	routes *router
	// defaultRole is what an authenticated caller with no grant gets. It is a
	// setting rather than a consequence, so that adding the first grant does
	// not silently lock out everyone who could already read (DESIGN.md §7.4).
	defaultRole auth.Role
	externalURL string
	trusted     TrustedProxies
	// restrictHosts answers only to loopback names and externalURL, which is
	// what a server without authentication needs against DNS rebinding.
	restrictHosts bool
	// decodeSlots admits a few ingest decodes at a time; see handleIngest.
	decodeSlots chan struct{}
	verifier    *ingest.Verifier
	delivery    *alert.Queue
	probe       *probe.Engine
	version     string
	// agentCAs are the PEM blocks this master was given on the command line,
	// handed down to agents so a CA rotates in one place. Never anything an
	// agent supplied: a master relays its own operator's decision.
	agentCAs [][]byte
}

// Options are the parts of the server that are optional or supplied later.
type Options struct {
	Alerts AlertView
	Auth   Authenticator
	// Probe is the local engine, absent on an instance that only serves.
	Probe   *probe.Engine
	Version string
	// MetricsPublic serves /metrics without a session even when
	// authentication is enabled, so Prometheus can scrape it. Off by default:
	// an endpoint that bypasses login should be asked for, not assumed.
	MetricsPublic bool
	// ExternalURL is the address others reach this instance at, when that is
	// not the address it listens on — a reverse proxy in front, most often.
	// It is what the enrolment command in the UI must name: an agent has to
	// be told where to connect, and that is not necessarily where the admin
	// looking at the page happens to be connected.
	ExternalURL string
	// TrustedProxies are the peers whose X-Forwarded-For may be believed, so
	// log lines can name the real client rather than the proxy. Nothing is
	// authorised on a client address, so this affects logging only.
	TrustedProxies TrustedProxies
	// RestrictHosts refuses a request whose Host header is not a loopback name or
	// the host of ExternalURL. It is for a server with no authentication, which
	// answers whoever reaches it: a page on any site can point its own name at
	// 127.0.0.1 and read the API, and the one thing it cannot do is choose the
	// Host header the browser sends.
	RestrictHosts bool
	// DefaultRole is what an authenticated caller holding no grant gets.
	// Empty means viewer, which is what smokeng did before grants existed.
	// Set it to "none" once grants describe who may see what.
	DefaultRole auth.Role
	// AgentCAs are the CA certificates agents should trust when probing
	// https targets, as PEM. Handing them down means a rotation happens on
	// the master rather than on every agent host.
	AgentCAs [][]byte
	// Delivery is the webhook queue, nil when no webhook is set; /metrics
	// reports its outcomes.
	Delivery *alert.Queue
}

// New builds the HTTP handler: API routes plus the embedded frontend.
// authenticator may be nil, in which case every request is treated as an
// admin — permitted only on loopback, which serve enforces.
// /metrics (Prometheus self-observability, §7.1) is registered below.
func New(st Store, opts Options, webFS fs.FS) http.Handler {
	authenticator := opts.Auth
	s := &server{
		st: st, alerts: opts.Alerts, auth: authenticator,
		probe: opts.Probe, version: opts.Version, agentCAs: opts.AgentCAs,
		delivery: opts.Delivery,
	}
	s.externalURL = opts.ExternalURL
	s.trusted = opts.TrustedProxies
	s.restrictHosts = opts.RestrictHosts
	s.decodeSlots = make(chan struct{}, maxConcurrentDecodes)
	s.defaultRole = opts.DefaultRole
	if s.defaultRole == "" {
		s.defaultRole = auth.RoleViewer
	}
	if s.version == "" {
		s.version = "unknown"
	}
	// Agents authenticate with their own Ed25519 signatures, never with a
	// browser session, so the verifier reads the same enrolment table the
	// admin CLI writes.
	s.verifier = &ingest.Verifier{Lookup: func(id int64) (ingest.Agent, bool) {
		records, err := st.ListAgents(context.Background())
		if err != nil {
			log.Printf("ingest: agent lookup: %v", err)
			return ingest.Agent{}, false
		}
		for _, a := range records {
			if a.ID == id && len(a.PubKey) > 0 {
				return ingest.Agent{ID: a.ID, Name: a.Name, PubKey: a.PubKey, Enabled: a.Enabled}, true
			}
		}
		return ingest.Agent{}, false
	}}
	rt := newRouter(s)
	mux := rt.mux

	// Unauthenticated: a health check that needs a login is not a health
	// check, and the UI shell holds no data of its own.
	rt.handle(classPublic, "GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
	})
	rt.handle(classPublic, "GET /api/v1/me", s.handleMe)
	if authenticator != nil {
		authenticator.Routes(mux)
	}
	// /metrics counts and names things across the whole installation, so a
	// grant never reaches it: global admin, or explicitly opened for a scraper
	// that cannot present a session cookie.
	if opts.MetricsPublic {
		rt.handle(classMetricsPublic, "GET /metrics", s.handleMetrics)
	} else {
		rt.handle(classGlobalAdmin, "GET /metrics", s.handleMetrics)
	}

	rt.handle(classScopedRead, "GET /api/v1/targets", s.handleTargets)
	rt.handle(classScopedWrite, "POST /api/v1/targets", s.handleCreateTarget)
	rt.handle(classScopedWrite, "PATCH /api/v1/targets/{id}", s.handleUpdateTarget)
	rt.handle(classScopedWrite, "DELETE /api/v1/targets/{id}", s.handleDeleteTarget)
	rt.handle(classScopedRead, "GET /api/v1/measurements", s.handleMeasurements)
	rt.handle(classScopedRead, "GET /api/v1/availability", s.handleAvailability)
	rt.handle(classScopedRead, "GET /api/v1/alert-rules", s.handleAlertRules)
	rt.handle(classScopedWrite, "POST /api/v1/alert-rules", s.handleCreateAlertRule)
	rt.handle(classScopedWrite, "PATCH /api/v1/alert-rules/{id}", s.handleUpdateAlertRule)
	rt.handle(classScopedWrite, "DELETE /api/v1/alert-rules/{id}", s.handleDeleteAlertRule)
	rt.handle(classScopedRead, "GET /api/v1/alerts", s.handleFiringAlerts)
	rt.handle(classScopedWrite, "POST /api/v1/alerts/ack", s.handleAckAlert)
	rt.handle(classScopedRead, "GET /api/v1/alert-baselines", s.handleListBaselines)
	rt.handle(classScopedWrite, "POST /api/v1/alert-rules/{id}/baseline", s.handleCaptureBaseline)
	rt.handle(classScopedWrite, "DELETE /api/v1/alert-rules/{id}/baseline", s.handleClearBaseline)
	rt.handle(classScopedRead, "GET /api/v1/shape-reference", s.handleShapeReference)
	rt.handle(classScopedRead, "GET /api/v1/silences", s.handleListSilences)
	rt.handle(classScopedWrite, "POST /api/v1/silences", s.handleCreateSilence)
	rt.handle(classScopedWrite, "DELETE /api/v1/silences/{id}", s.handleDeleteSilence)
	rt.handle(classScopedRead, "GET /api/v1/alert-events", s.handleAlertEvents)
	// The one route monitoring tools poll; a stable contract (docs/api.md).
	rt.handle(classIntegrationRead, "GET /api/v1/status", s.handleStatus)
	rt.handle(classIntegrationAck, "POST /api/v1/status/ack", s.handleStatusAck)
	rt.handle(classScopedRead, "GET /api/v1/agents", s.handleAgents)
	rt.handle(classScopedRead, "GET /api/v1/paths", s.handlePaths)
	rt.handle(classGlobalAdmin, "PATCH /api/v1/agents/{id}", s.handleUpdateAgent)
	rt.handle(classGlobalAdmin, "DELETE /api/v1/agents/{id}", s.handleDeleteAgent)
	rt.handle(classGlobalAdmin, "GET /api/v1/agent-tokens", s.handleListEnrolTokens)
	rt.handle(classGlobalAdmin, "POST /api/v1/agent-tokens", s.handleMintEnrolToken)
	rt.handle(classGlobalAdmin, "DELETE /api/v1/agent-tokens/{id}", s.handleRevokeEnrolToken)
	// irtt HMAC keys are secrets on the master's probes, set by an admin; the
	// endpoint is URL-escaped host:port.
	rt.handle(classGlobalAdmin, "GET /api/v1/irtt-keys/{endpoint}", s.handleGetIRTTKey)
	rt.handle(classGlobalAdmin, "PUT /api/v1/irtt-keys/{endpoint}", s.handlePutIRTTKey)
	rt.handle(classGlobalAdmin, "DELETE /api/v1/irtt-keys/{endpoint}", s.handleDeleteIRTTKey)
	// Enrolment carries its own credential, so like the signed agent
	// endpoints it sits outside the session middleware.
	rt.handle(classAgentSigned, "POST /api/v1/agent/enrol", s.handleEnrol)
	// Declarative over the whole tree, so there is no scoped form of
	// either: global admin, the same as the command line.
	rt.handle(classGlobalAdmin, "GET /api/v1/config", s.handleConfigExport)
	rt.handle(classGlobalAdmin, "PUT /api/v1/config", s.handleConfigImport)
	rt.handle(classGlobalAdmin, "GET /api/v1/grants", s.handleGrants)
	rt.handle(classGlobalAdmin, "POST /api/v1/grants", s.handleUpsertGrant)
	rt.handle(classGlobalAdmin, "DELETE /api/v1/grants/{id}", s.handleDeleteGrant)
	// Credentials for monitoring integrations. Admin only, and like enrolment
	// tokens never reachable with one.
	rt.handle(classGlobalAdmin, "GET /api/v1/api-tokens", s.handleListAPITokens)
	rt.handle(classGlobalAdmin, "POST /api/v1/api-tokens", s.handleMintAPIToken)
	rt.handle(classGlobalAdmin, "DELETE /api/v1/api-tokens/{id}", s.handleRevokeAPIToken)
	// Signed agent endpoints (§9). These carry their own authentication, so
	// they are deliberately outside the session middleware.
	rt.handle(classAgentSigned, "POST /api/v1/ingest", s.handleIngest)
	rt.handle(classAgentSigned, "GET /api/v1/agent/targets", s.handleAgentTargets)
	rt.handle(classAgentSigned, "POST /api/v1/agent/paths", s.handleAgentPaths)
	s.routes = rt
	// Browsers ask for /favicon.ico regardless of the <link rel="icon">;
	// point them at the SVG the frontend ships instead of a 404.
	mux.Handle("GET /favicon.ico", http.RedirectHandler("/favicon.svg", http.StatusMovedPermanently))
	mux.Handle("/", http.FileServerFS(webFS))
	return &handler{Handler: s.protect(mux), srv: s}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	// The target tree changes under the caller's feet — an admin edit, a TOML
	// import, the prober's own writes. Without this, a browser is free to
	// serve a heuristically cached copy and show state that no longer exists.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// pkgPrefix is a Go package name in front of an error: internal/tree, alert,
// store and config put theirs on what they return, and it helps in a log line
// and means nothing to the person reading the form. It is dropped where the
// text leaves for a response; the errors keep it.
var pkgPrefix = regexp.MustCompile(`^(?:tree|alert|store|config): `)

// wrapper is what the callers put between prefixes to say where a refusal is:
// the tree's node ("target 8 (core): "), and the TOML import's quoted path
// ("\"/A/b\": "), "alert rule \"x\": ", "upsert \"/A\": ", "resulting tree
// invalid: " and "parse: ". It is information and stays. A wrapper is taken as
// one unit, so what a person typed inside its quotes or parentheses is never
// read as a prefix. A node name that itself contains ")" ends the match early;
// the walk then stops and a prefix stays visible, which is the harmless way to
// be wrong.
var wrapper = regexp.MustCompile(`^(?:target \d+ \([^)]*\): |(?:alert rule |upsert |delete )?"(?:[^"\\]|\\.)*": |(?:resulting|existing) tree invalid: |parse: )`)

// withoutPackagePrefixes walks the message from its start: a package prefix is
// dropped, a wrapper is kept and walked past, anything else ends the walk. It
// never looks inside the text behind the last prefix or wrapper.
func withoutPackagePrefixes(msg string) string {
	var kept strings.Builder
	for {
		if loc := pkgPrefix.FindStringIndex(msg); loc != nil {
			msg = msg[loc[1]:]
		} else if loc := wrapper.FindStringIndex(msg); loc != nil {
			kept.WriteString(msg[:loc[1]])
			msg = msg[loc[1]:]
		} else {
			return kept.String() + msg
		}
	}
}

// badRequest reports a caller mistake: validation messages name the offending
// field and are meant to be shown in the admin UI, without the package prefix.
func badRequest(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": withoutPackagePrefixes(err.Error())})
}

// badRequestMsg reports a caller mistake without wrapping a Go error.
func badRequestMsg(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

// internalError logs the detail and returns a generic message.
//
// One failure is not internal: a read whose range holds more than one read
// returns (see store.ErrRangeTooLarge). That is the caller's request, so it is
// a 400 that says what to change. Handling it here and not at each call means a
// read route added later answers it correctly without remembering to.
func internalError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrRangeTooLarge) {
		detail := strings.TrimPrefix(err.Error(), "store: that range holds more than one read returns: ")
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "that range holds more than one request returns (" + detail + "); ask for a shorter window",
		})
		return
	}
	log.Printf("api: %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}
