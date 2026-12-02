package probe

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/timdebruijn/smokeng/internal/store"
)

const (
	defaultHTTPPort  = 80
	defaultHTTPSPort = 443
)

// userAgent identifies the prober in the access logs of whatever it measures.
// Someone reading those logs should be able to tell at a glance that the
// traffic is monitoring rather than a client, and where it came from.
const userAgent = "smokeng (+https://github.com/timdebruijn/smokeng)"

// phaseTrace stamps the moments inside one request that split its time into
// connect, TLS and wait. The hooks run on goroutines of the transport, so the
// stamps are guarded. They are read with the monotonic clock, like the sample.
// The DNS hooks are not used: smokeng resolves the name itself.
type phaseTrace struct {
	mu                                     sync.Mutex
	connStart, connDone, tlsStart, tlsDone time.Time
	wrote, firstByte                       time.Time
}

// stamp sets *t to now; a failed step is not stamped, so its phase is left out.
func (p *phaseTrace) stamp(t *time.Time, err error) {
	if err != nil {
		return
	}
	now := time.Now()
	p.mu.Lock()
	*t = now
	p.mu.Unlock()
}

func (p *phaseTrace) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		ConnectStart:         func(_, _ string) { p.stamp(&p.connStart, nil) },
		ConnectDone:          func(_, _ string, err error) { p.stamp(&p.connDone, err) },
		TLSHandshakeStart:    func() { p.stamp(&p.tlsStart, nil) },
		TLSHandshakeDone:     func(_ tls.ConnectionState, err error) { p.stamp(&p.tlsDone, err) },
		WroteRequest:         func(i httptrace.WroteRequestInfo) { p.stamp(&p.wrote, i.Err) },
		GotFirstResponseByte: func() { p.stamp(&p.firstByte, nil) },
	}
}

// phases subtracts the stamps. A phase whose start or end never fired, or that
// comes out negative, is not ok: it is left out of the series, never zero.
func (p *phaseTrace) phases() (d [numPhases]time.Duration, ok [numPhases]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	span := func(k int, from, to time.Time) {
		if from.IsZero() || to.IsZero() {
			return
		}
		if v := to.Sub(from); v >= 0 {
			d[k], ok[k] = v, true
		}
	}
	span(phaseConnect, p.connStart, p.connDone)
	span(phaseTLS, p.tlsStart, p.tlsDone)
	span(phaseWait, p.wrote, p.firstByte)
	return d, ok
}

// probeHTTP times one request against the target and records the time to
// response headers. It also notes where that time went (connect, TLS, wait),
// which finalize turns into series for the probes that gave a sample.
//
// This is the type that measures a service rather than a path. It builds a
// fresh connection every probe — TCP handshake, TLS handshake where the scheme
// asks for it, then the request — because reusing a connection would make the
// first sample of a session include a handshake the other nineteen skipped,
// and a distribution split between two unrelated populations is worse than a
// slower one. What you see is what a client arriving cold would experience.
//
// The address comes from smokeng's own TTL-aware resolver, not from the HTTP
// client: the URL names the host so virtual hosting and certificate
// verification behave, while the dial goes to the address this target
// resolved. Letting net/http resolve again would mean the graph and the
// recorded resolution could disagree about what was measured.
func probeHTTP(ctx context.Context, col *collector, idx int, addr netip.Addr, spec TargetSpec) {
	scheme := spec.ProbeType // "http" or "https"
	port := spec.ProbePort
	if port == 0 {
		port = defaultHTTPPort
		if scheme == "https" {
			port = defaultHTTPSPort
		}
	}
	path := strings.TrimSpace(spec.HTTPPath)
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	url := scheme + "://" + net.JoinHostPort(spec.Host, strconv.Itoa(port)) + path
	dest := net.JoinHostPort(addr.String(), strconv.Itoa(port))

	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return probeDialer(spec).DialContext(ctx, tcpNetwork(spec.Family), dest)
		},
		// The certificate is checked against the target's host, which is what
		// the URL names — not against the address we dialled. Verifying the
		// address would fail every correctly-configured virtual host.
		TLSClientConfig: tlsConfigFor(spec),
	}
	defer tr.CloseIdleConnections()
	// No redirect following: a 302 would add a second round trip, to a second
	// host, and quietly report the pair as one measurement of the first.
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	rctx, cancel := context.WithTimeout(ctx, time.Duration(spec.TimeoutMS)*time.Millisecond)
	defer cancel()

	// The trace only watches: the sample below is still the span around Do.
	var trace phaseTrace
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(rctx, trace.clientTrace()), http.MethodGet, url, nil)
	if err != nil {
		// A malformed URL never reached the network, so this is a send
		// failure: nothing was asked of the target, so it is flagged not sent.
		col.markSendFailed(idx, store.SendReasonSocket)
		if idx == 0 {
			log.Printf("probe: %s: build request %q: %v", spec.label(), url, err)
		}
		return
	}
	req.Header.Set("User-Agent", userAgent)

	col.markSent(idx, 0, time.Now())
	resp, err := client.Do(req)
	if err != nil {
		// fd or ephemeral-port exhaustion on the prober is ours, not the
		// service failing — the same distinction the tcp probe draws. Every
		// other error (refused, timed out, TLS rejected) is a real measurement
		// of the endpoint and stays loss.
		if isLocalResourceError(err) {
			col.markSendFailed(idx, sendReasonFor(err))
			if idx == 0 {
				log.Printf("probe: %s (%s): request to %s failed locally: %v; "+
					"counted as sent and lost, flagged not sent", spec.label(), spec.Host, url, err)
			}
			return
		}
		// No response inside the timeout, or a refused, reset or TLS-rejected
		// connection: loss, with which of those it was.
		col.onProbeError(idx, connError(ctx, err))
		return
	}
	// Do returns once the headers are in hand; the body is still streaming.
	// Stamp here, which is time-to-first-byte, and do not read the body: how
	// fast a page transfers is a bandwidth question, and mixing it into a
	// latency distribution would make a large page look like a slow network.
	rx := time.Now()
	resp.Body.Close()

	if resp.StatusCode >= 400 {
		// The transport worked and the server answered, but it did not serve
		// what was asked for. Counting that as a good measurement would draw a
		// healthy green band over an outage, so it counts as loss — and is
		// named once per interval, because "100% loss" alone would send you
		// looking at the network for a fault that is in the application.
		col.onProbeError(idx, store.ProbeError(store.ProbeErrHTTP, uint16(min(resp.StatusCode, 0xfff))))
		if idx == 0 {
			log.Printf("probe: %s (%s): %s returned HTTP %d; counted as loss",
				spec.label(), spec.Host, url, resp.StatusCode)
		}
		return
	}
	d, ok := trace.phases()
	col.onPhases(idx, d, ok)
	col.onRX(idx, rx, false)
}
