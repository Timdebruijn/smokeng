package probe

import (
	"bytes"
	"context"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"codeberg.org/miekg/dns"

	"github.com/timdebruijn/smokeng/internal/store"
)

// defaultDoHPath is where RFC 8484 section 3 says a resolver serves DoH when
// nobody configured another.
const defaultDoHPath = "/dns-query"

const dohMediaType = "application/dns-message"

// maxDNSMessage is the largest DNS message there is (a 16 bit length).
const maxDNSMessage = 65535

// probeDoH times one DNS query sent to the target, a DoH resolver (RFC 8484),
// over a fresh HTTPS connection: TCP handshake, TLS handshake, then the query
// and the answer. It is built like probeHTTP: own connection per probe, the
// dial goes to the address smokeng resolved while the certificate is checked
// against the target's host, no redirect is followed.
//
// What it measures is a cold client, which is not what a dns target measures
// (one UDP packet), so the two must not be compared without knowing that.
//
// Unlike https the body is read, and the timer stops when it has been: here
// the answer is the body, and it is one DNS message, not a page.
func probeDoH(ctx context.Context, col *collector, idx int, addr netip.Addr, spec TargetSpec) {
	port := spec.ProbePort
	if port == 0 {
		port = defaultHTTPSPort
	}
	path := strings.TrimSpace(spec.HTTPPath)
	if path == "" {
		path = defaultDoHPath
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	url := "https://" + net.JoinHostPort(spec.Host, strconv.Itoa(port)) + path
	dest := net.JoinHostPort(addr.String(), strconv.Itoa(port))

	// The same question the dns probe asks. ID 0, as RFC 8484 section 4.1
	// asks of a client: the id is no use over HTTP, where the exchange is
	// matched by the connection.
	name, rr := dnsQuestion(spec)
	m := dns.NewMsg(name, rr)
	m.ID = 0
	if err := m.Pack(); err != nil {
		// Nothing was asked of the resolver: ours, not the resolver's.
		col.markSendFailed(idx, store.SendReasonSocket)
		log.Printf("probe: %s: pack DNS query: %v", spec.label(), err)
		return
	}

	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return probeDialer(spec).DialContext(ctx, tcpNetwork(spec.Family), dest)
		},
		TLSClientConfig: tlsConfigFor(spec),
		// A transport with its own TLS config and dialer speaks HTTP/1.1 unless
		// told otherwise, and resolvers such as Quad9 refuse DoH over it with a
		// 505. ALPN still falls back for a server that offers nothing else.
		ForceAttemptHTTP2: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	rctx, cancel := context.WithTimeout(ctx, time.Duration(spec.TimeoutMS)*time.Millisecond)
	defer cancel()

	// Built by hand: dnshttp.NewRequest appends /dns-query to the URL itself,
	// so it cannot carry a path the target configured.
	// m.Data starts with the 2-octet TCP length, which RFC 8484 does not send.
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, url, bytes.NewReader(m.Data[dns.MsgPrefixSize:]))
	if err != nil {
		col.markSendFailed(idx, store.SendReasonSocket)
		if idx == 0 {
			log.Printf("probe: %s: build request %q: %v", spec.label(), url, err)
		}
		return
	}
	req.Header.Set("Content-Type", dohMediaType)
	req.Header.Set("Accept", dohMediaType)
	req.Header.Set("User-Agent", userAgent)

	col.markSent(idx, 0, time.Now())
	resp, err := client.Do(req)
	if err != nil {
		dohFailed(ctx, col, idx, spec, url, err)
		return
	}
	defer resp.Body.Close()
	// Anything but 200 is not an answer, a redirect included.
	if resp.StatusCode != http.StatusOK {
		col.onProbeError(idx, store.ProbeError(store.ProbeErrHTTP, uint16(min(resp.StatusCode, 0xfff))))
		if idx == 0 {
			log.Printf("probe: %s (%s): %s returned HTTP %d; counted as loss",
				spec.label(), spec.Host, url, resp.StatusCode)
		}
		return
	}
	// One byte over the largest message tells an oversized body from one that
	// just fits.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDNSMessage+1))
	rx := time.Now()
	if err != nil {
		dohFailed(ctx, col, idx, spec, url, err)
		return
	}

	// A 200 that is not an answer to this query: a captive portal or a
	// misrouted path serves one, and timing it would draw a healthy resolver.
	// Loss, with a reason of its own: the far end did answer.
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != dohMediaType || len(body) < 12 || len(body) > maxDNSMessage ||
		body[2]&0x80 == 0 || body[0] != 0 || body[1] != 0 {
		col.onProbeError(idx, store.ProbeError(store.ProbeErrConn, store.ProbeConnNotAnAnswer))
		if idx == 0 {
			log.Printf("probe: %s (%s): %s answered 200 but not with a DNS response; counted as loss",
				spec.label(), spec.Host, url)
		}
		return
	}
	// The low four bits of the flags are the response code, as in the dns probe.
	if rcode := body[3] & 0x0f; rcode != 0 {
		col.onProbeError(idx, store.ProbeError(store.ProbeErrDNS, uint16(rcode)))
		if idx == 0 {
			log.Printf("probe: %s (%s): %s answered %s; counted as loss",
				spec.label(), spec.Host, url, dns.RcodeToString[uint16(rcode)])
		}
		return
	}
	col.onRX(idx, rx, false)
}

// dohFailed records a request or body read that failed. Running out of
// descriptors or ports on the prober is ours and flagged not sent, as for
// http; every other error (refused, timed out, TLS rejected) is a fact about
// the endpoint and stays loss.
func dohFailed(ctx context.Context, col *collector, idx int, spec TargetSpec, url string, err error) {
	if isLocalResourceError(err) {
		col.markSendFailed(idx, sendReasonFor(err))
		if idx == 0 {
			log.Printf("probe: %s (%s): request to %s failed locally: %v; "+
				"counted as sent and lost, flagged not sent", spec.label(), spec.Host, url, err)
		}
		return
	}
	col.onProbeError(idx, connError(ctx, err))
}
