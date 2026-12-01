// Package agent runs smokeng as a remote measurement node (DESIGN.md §9).
//
// An agent pulls its assignments from the master, probes with the same engine
// the master uses locally, buffers results in its own SQLite database, and
// pushes them in signed batches. Buffering is not a special offline mode: the
// agent always writes to its store first and drains from there, so a master
// that is unreachable costs latency, never measurements.
package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/timdebruijn/smokeng/internal/ingest"
	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// Config is how an agent is told who it is and where to report.
type Config struct {
	// Master is the base URL, e.g. https://smokeng.example.org.
	Master string
	// Name must match the enrolment on the master; the id comes back from it.
	AgentID  int64
	Insecure bool // permit plain HTTP, for local development only
	// NoRemoteCAs refuses the CA certificates the master hands down. They only
	// ever reach https probes, never this agent's own connection to the
	// master — but an operator who would rather place every trust decision on
	// the agent host itself can say so.
	NoRemoteCAs bool
	// Version is reported to the master so an operator can see which agents
	// still predate a fix. It is sent unsigned, on a signed request: it says
	// what this agent claims to be, not what it has proven.
	Version string
}

// Agent is the remote node.
type Agent struct {
	cfg    Config
	key    ed25519.PrivateKey
	st     *store.SQLite
	client *http.Client
	// pathsUnsupported is set once the master has answered that it has no
	// route for path changes, so that is logged once and not every push.
	pathsUnsupported bool
	// warned is the last problem logged per target that mirror skipped, so a
	// pull every minute does not repeat it. Only the pull loop touches it.
	warned map[int64]string
}

const (
	pullEvery = 60 * time.Second
	pushEvery = ingest.PushEvery
	// pushBatch caps one submission. Well below the master's body limit, and
	// small enough that a long backlog drains in visible steps rather than
	// one enormous request that might time out repeatedly.
	pushBatch = 2000
	// pushPaths caps one path submission. Path changes are rare; this only
	// matters for an agent that was cut off from its master for a long time.
	pushPaths = 200
)

// LoadOrCreateKey reads the agent's private key, generating one on first
// start. The public half is printed so it can be enrolled on the master.
func LoadOrCreateKey(path string) (ed25519.PrivateKey, bool, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if err != nil || len(raw) != ed25519.PrivateKeySize {
			return nil, false, fmt.Errorf("agent: %s does not contain a valid key", path)
		}
		return ed25519.PrivateKey(raw), false, nil
	}
	if !os.IsNotExist(err) {
		return nil, false, err
	}
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	// 0600: the private key is the agent's whole identity.
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return nil, false, err
	}
	return priv, true, nil
}

// PublicKey renders a private key's public half for enrolment.
func PublicKey(priv ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
}

func New(cfg Config, key ed25519.PrivateKey, st *store.SQLite) (*Agent, error) {
	// Plain HTTP to a loopback master needs no flag. The traffic never reaches
	// a network interface, so there is nothing for TLS to protect it from, and
	// demanding the flag anyway made the ordinary "prober as its own process
	// on this host" arrangement look like a compromise it is not — while
	// teaching operators to reach for --insecure-allow-http by reflex, which
	// is the opposite of what the flag is for.
	if !strings.HasPrefix(cfg.Master, "https://") && !cfg.Insecure && !masterIsLoopback(cfg.Master) {
		return nil, fmt.Errorf("agent: master URL %q is neither HTTPS nor on loopback; "+
			"pass --insecure-allow-http only for local development", cfg.Master)
	}
	return &Agent{
		cfg:    cfg,
		key:    key,
		st:     st,
		client: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

// Run pulls assignments and pushes results until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.pull(ctx); err != nil {
		// A failed first pull is not fatal: the master may simply be down,
		// and the agent should keep trying rather than exit.
		log.Printf("agent: initial pull failed: %v", err)
	}
	pull := time.NewTicker(pullEvery)
	defer pull.Stop()
	push := time.NewTicker(pushEvery)
	defer push.Stop()
	for {
		select {
		case <-ctx.Done():
			// The final drain is the caller's to make, once the probing
			// engine has flushed its last batch into the buffer. Draining
			// here would run first and strand those measurements until the
			// next start.
			return ctx.Err()
		case <-pull.C:
			if err := a.pull(ctx); err != nil {
				log.Printf("agent: pull assignments: %v", err)
			}
		case <-push.C:
			a.push(ctx)
		}
	}
}

// assignment is one target as the master resolved it.
type assignment struct {
	TargetID      int64  `json:"target_id"`
	Path          string `json:"path"`
	Host          string `json:"host"`
	AddressFamily string `json:"address_family"`
	IntervalS     int    `json:"interval_s"`
	Pings         int    `json:"pings"`
	ProbeMode     string `json:"probe_mode"`
	BurstGapMS    int    `json:"burst_gap_ms"`
	TimeoutMS     int    `json:"timeout_ms"`
	PacketSize    int    `json:"packet_size"`
	DSCP          int    `json:"dscp"`
	ProbeType     string `json:"probe_type"`
	ProbePort     int    `json:"probe_port"`
	DNSQuery      string `json:"dns_query"`
	DNSRRType     string `json:"dns_rr_type"`
	HTTPPath      string `json:"http_path"`
	TLSSkipVerify bool   `json:"tls_skip_verify"`
	// TraceIntervalS is absent from a master older than v0.26.0, and reads as
	// 0 then: no path discovery, since there would be nowhere to send a path.
	TraceIntervalS int `json:"trace_interval_s"`
}

// pull fetches the agent's assignments and mirrors them into the local store,
// which is what the probing engine reads. The master stays the single source
// of truth; this database is a cache of its decisions, plus a buffer for
// results.
func (a *Agent) pull(ctx context.Context) error {
	req, err := a.signedRequest(ctx, http.MethodGet, "/api/v1/agent/targets", nil)
	if err != nil {
		return err
	}
	// Says this agent can measure a target over both families. A master that
	// does not know the header ignores it and sends v4 or v6, which the agent
	// mirrors as it always did.
	// It also names every later probe type it can measure (tree.ProbeFeature):
	// the master sends a target of such a type only to an agent that says so.
	features := []string{"both"}
	for _, pt := range tree.LaterProbeTypes {
		features = append(features, tree.ProbeFeature(pt))
	}
	req.Header.Set("X-Agent-Features", strings.Join(features, ","))
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent: master answered %s", resp.Status)
	}
	var body struct {
		Targets []assignment `json:"targets"`
		CAs     []string     `json:"ca_certificates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return err
	}
	// Applied before mirroring, so an assignment and the trust needed to
	// verify it arrive together rather than a poll apart.
	if !a.cfg.NoRemoteCAs {
		pems := make([][]byte, 0, len(body.CAs))
		for _, c := range body.CAs {
			pems = append(pems, []byte(c))
		}
		if err := probe.TrustRemoteCAPEMs(pems); err != nil {
			// Not fatal: measuring with the trust an agent already had beats
			// not measuring, and the failure is named rather than swallowed.
			log.Printf("agent: apply CAs from master: %v", err)
		}
	}
	return a.mirror(ctx, body.Targets)
}

// mirror writes the assignments into the local tree, keeping target ids
// identical to the master's so measurements line up on arrival.
func (a *Agent) mirror(ctx context.Context, targets []assignment) error {
	existing, err := a.st.ListTargets(ctx)
	if err != nil {
		return err
	}
	wanted := map[int64]bool{}
	problems := map[int64]string{}
	for _, t := range targets {
		node := tree.Target{
			ID:            t.TargetID,
			ParentID:      new(int64(1)),
			Name:          strings.ReplaceAll(strings.TrimPrefix(t.Path, "/"), "/", "-"),
			Host:          &t.Host,
			AddressFamily: &t.AddressFamily,
			Enabled:       true,
			// The master already resolved inheritance, so every value is set
			// locally here: an agent must not re-derive settings, or the two
			// could disagree about what was measured.
			Settings: tree.Settings{
				IntervalS: &t.IntervalS, PingsPerInterval: &t.Pings,
				ProbeMode: &t.ProbeMode, BurstGapMS: &t.BurstGapMS,
				TimeoutMS: &t.TimeoutMS, PacketSize: &t.PacketSize, DSCP: &t.DSCP,
				Agents: new("local"),
				// The probe-type settings are mirrored only where the master
				// actually set one. An empty string is not "no opinion" to
				// tree.Validate — it is an invalid value, and writing it would
				// make every assignment fail validation on arrival and leave
				// the agent measuring nothing at all.
				ProbeType: nz(t.ProbeType),
				ProbePort: nz(t.ProbePort),
				DNSQuery:  nz(t.DNSQuery),
				DNSRRType: nz(t.DNSRRType),
				HTTPPath:  nz(t.HTTPPath),
				// Unlike the others this is set unconditionally: false is a
				// real value here, not "no opinion", and leaving it unset
				// would make the agent's own root default decide whether a
				// certificate is checked.
				TLSSkipVerify: &t.TLSSkipVerify,
				// Set unconditionally, as TLSSkipVerify is: 0 is a real value
				// (off), and leaving it unset let the agent's own root default
				// of 300 s decide, so every agent traced whatever the master said.
				TraceIntervalS: &t.TraceIntervalS,
			},
		}
		// A target this agent cannot validate (a probe type newer than it) is
		// left out rather than stored: one invalid node fails tree.New for the
		// whole tree, and the probe engine would then measure nothing at all.
		// It is not wanted either, so a copy mirrored earlier is disabled below.
		if err := node.Validate(); err != nil {
			problems[t.TargetID] = err.Error()
			continue
		}
		if err := a.st.UpsertTarget(ctx, &node); err != nil {
			return fmt.Errorf("agent: mirror %s: %w", t.Path, err)
		}
		wanted[t.TargetID] = true
	}
	a.reportMirrorProblems(targets, problems)
	// Anything no longer assigned stops being probed. Its buffered results
	// are kept: they were valid when taken and the master still wants them.
	for _, n := range existing {
		if n.ParentID == nil || n.Host == nil || wanted[n.ID] || !n.Enabled {
			continue
		}
		n.Enabled = false
		if err := a.st.UpsertTarget(ctx, &n); err != nil {
			return err
		}
	}
	return nil
}

// reportMirrorProblems names each skipped target once, and again only if the
// problem changes, as probe.Engine does for a target it cannot measure: the
// pull runs every minute and the problem lasts until the agent is upgraded.
func (a *Agent) reportMirrorProblems(targets []assignment, problems map[int64]string) {
	for _, t := range targets {
		if msg, ok := problems[t.TargetID]; ok && a.warned[t.TargetID] != msg {
			if a.warned == nil {
				a.warned = map[int64]string{}
			}
			a.warned[t.TargetID] = msg
			log.Printf("agent: target %d (%s) is not being measured: %s (is this agent older than the master?)",
				t.TargetID, t.Host, msg)
		}
	}
	// Forget a target that is fine again, so a problem that returns is
	// reported again.
	for id := range a.warned {
		if _, still := problems[id]; !still {
			delete(a.warned, id)
		}
	}
}

// Drain pushes whatever is still buffered. Call it after the probing engine
// has stopped, so a clean shutdown leaves nothing behind.
func (a *Agent) Drain(ctx context.Context) { a.push(ctx) }

// push sends what is buffered: measurements, then path changes.
func (a *Agent) push(ctx context.Context) {
	a.pushMeasurements(ctx)
	a.pushPaths(ctx)
}

// pushMeasurements drains buffered measurements to the master, oldest first,
// and deletes only what the master confirmed.
func (a *Agent) pushMeasurements(ctx context.Context) {
	for {
		batch, err := a.st.PendingMeasurements(ctx, pushBatch)
		if err != nil {
			log.Printf("agent: read buffer: %v", err)
			return
		}
		if len(batch) == 0 {
			return
		}
		body, err := ingest.EncodeBatch(batch)
		if err != nil {
			log.Printf("agent: encode batch: %v", err)
			return
		}
		req, err := a.signedRequest(ctx, http.MethodPost, "/api/v1/ingest", body)
		if err != nil {
			log.Printf("agent: sign batch: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/vnd.apache.arrow.stream")
		resp, err := a.client.Do(req)
		if err != nil {
			log.Printf("agent: push: %v (keeping %d measurements buffered)", err, len(batch))
			return
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusBadRequest {
			// The master could not decode it, and will not decode it any
			// better in fifteen seconds. Keeping it meant re-sending the same
			// rejected bytes forever and never delivering anything again — the
			// whole outbox wedged behind one batch. That is how a master newer
			// than its agents used to behave, before column lookup became
			// name-based, and it is what any future format skew would do.
			//
			// Dropping measurements is a real loss and is logged as one. It is
			// the smaller loss: the alternative is every measurement this agent
			// will ever take.
			log.Printf("agent: master could not decode a batch of %d measurement(s) (%s); "+
				"discarding it, because re-sending the same bytes would stop this agent "+
				"delivering anything else. If this repeats, the master is older than this "+
				"agent and should be upgraded first.", len(batch), resp.Status)
			if err := a.st.DropSubmitted(ctx, batch); err != nil {
				log.Printf("agent: clearing the buffer: %v", err)
			}
			return
		}
		if resp.StatusCode != http.StatusOK {
			// Everything else may be temporary — a restart, an expired clock
			// skew, a master under load — so the batch stays buffered.
			log.Printf("agent: master rejected the batch with %s (keeping %d buffered)",
				resp.Status, len(batch))
			return
		}
		// Only now is it safe to forget them.
		if err := a.st.DropSubmitted(ctx, batch); err != nil {
			log.Printf("agent: clearing the buffer: %v", err)
			return
		}
		log.Printf("agent: submitted %d measurements", len(batch))
		if len(batch) < pushBatch {
			return
		}
	}
}

// pushPaths sends the path changes the prober recorded (§9a), oldest first,
// and marks only what the master confirmed. A path is discovered only when the
// master's assignment asked for it (trace_interval_s), so a master that has no
// route for them is one that was downgraded after asking: the changes are kept
// until it is upgraded again rather than thrown away.
func (a *Agent) pushPaths(ctx context.Context) {
	for {
		batch, err := a.st.PendingPaths(ctx, pushPaths)
		if err != nil {
			log.Printf("agent: read path buffer: %v", err)
			return
		}
		if len(batch) == 0 {
			return
		}
		// Family is the one the change was recorded under: "v4" or "v6", left
		// out when the store holds it as unknown, so the master files it under
		// the target's current family as it does for an older agent.
		type wire struct {
			TargetID int64    `json:"target_id"`
			TS       int64    `json:"ts"`
			Hops     []string `json:"hops"`
			Family   string   `json:"family,omitempty"`
		}
		out := make([]wire, 0, len(batch))
		for _, c := range batch {
			w := wire{TargetID: c.TargetID, TS: c.TS, Hops: strings.Split(c.Hops, ",")}
			if c.Family == tree.FamilyV4 || c.Family == tree.FamilyV6 {
				w.Family = c.Family.String()
			}
			out = append(out, w)
		}
		body, err := json.Marshal(map[string]any{"paths": out})
		if err != nil {
			log.Printf("agent: encode paths: %v", err)
			return
		}
		req, err := a.signedRequest(ctx, http.MethodPost, "/api/v1/agent/paths", body)
		if err != nil {
			log.Printf("agent: sign paths: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := a.client.Do(req)
		if err != nil {
			log.Printf("agent: push paths: %v (keeping %d buffered)", err, len(batch))
			return
		}
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			if !a.pathsUnsupported {
				log.Printf("agent: the master has no route for path changes (it is older than v0.26.0); "+
					"keeping %d buffered until it is upgraded", len(batch))
				a.pathsUnsupported = true
			}
			return
		case resp.StatusCode == http.StatusBadRequest:
			// As with a measurement batch: the same bytes would be refused
			// again, and re-sending them would stop every later change.
			log.Printf("agent: master refused %d path change(s) (%s); discarding them", len(batch), resp.Status)
		case resp.StatusCode != http.StatusOK:
			log.Printf("agent: master rejected path changes with %s (keeping %d buffered)", resp.Status, len(batch))
			return
		}
		a.pathsUnsupported = false
		if err := a.st.PathsSubmitted(ctx, batch); err != nil {
			log.Printf("agent: clearing the path buffer: %v", err)
			return
		}
		if len(batch) < pushPaths {
			return
		}
	}
}

func (a *Agent) signedRequest(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(a.cfg.Master, "/")+path,
		bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if err := ingest.Sign(req, a.cfg.AgentID, a.key, body, time.Now()); err != nil {
		return nil, err
	}
	if a.cfg.Version != "" {
		req.Header.Set("X-Agent-Version", a.cfg.Version)
	}
	return req, nil
}

// nz points at v, or is nil when v is the zero value.
func nz[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// masterIsLoopback reports whether the master URL names this host.
//
// Only a literal loopback address counts, not a name that resolves to one:
// "localhost" is usually 127.0.0.1 and occasionally whatever a compromised
// resolver says, and the point of the exemption is that the packets provably
// cannot leave the machine.
func masterIsLoopback(master string) bool {
	u, err := url.Parse(master)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return false
	}
	return addr.IsLoopback()
}
