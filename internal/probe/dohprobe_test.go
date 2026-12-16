package probe

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codeberg.org/miekg/dns"

	"github.com/timdebruijn/smokeng/internal/store"
)

// dohSeen is what the server saw of one request.
type dohSeen struct {
	proto, method, path, ctype, accept, agent string
	query                                     *dns.Msg // nil when the body is not a DNS message
}

// dohServer is a TLS server for doh probes, speaking HTTP/2 unless h1Only. It
// records each request before handing it to h, and counts connections.
type dohServer struct {
	*httptest.Server
	mu    sync.Mutex
	seen  []dohSeen
	conns atomic.Int64
}

func newDoHServer(t *testing.T, h1Only bool, h http.HandlerFunc) *dohServer {
	t.Helper()
	s := &dohServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		q := &dns.Msg{}
		q.Data = append(make([]byte, dns.MsgPrefixSize), body...)
		if q.Unpack() != nil {
			q = nil
		}
		s.mu.Lock()
		s.seen = append(s.seen, dohSeen{r.Proto, r.Method, r.URL.Path, r.Header.Get("Content-Type"),
			r.Header.Get("Accept"), r.Header.Get("User-Agent"), q})
		s.mu.Unlock()
		h(w, r)
	}))
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			s.conns.Add(1)
		}
	}
	s.EnableHTTP2 = !h1Only
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (s *dohServer) requests() []dohSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]dohSeen(nil), s.seen...)
}

// dohSpec points a doh probe at s. The test certificate is not trusted, so
// verification is off unless a test is about it.
func dohSpec(t *testing.T, s *dohServer) TargetSpec {
	t.Helper()
	spec := userspaceSpec(t, "doh", portOf(t, s.Server))
	spec.TLSSkipVerify = true
	return spec
}

// dohAnswer writes the response to the query in r: a response (QR set) with
// the query's own id, unless id says otherwise, and the given rcode.
func dohAnswer(w http.ResponseWriter, r *http.Request, rcode uint16, id *uint16) {
	body, _ := io.ReadAll(r.Body)
	m := &dns.Msg{}
	m.Data = append(make([]byte, dns.MsgPrefixSize), body...)
	if err := m.Unpack(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.Response = true
	m.Rcode = rcode
	if id != nil {
		m.ID = *id
	}
	if err := m.Pack(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/dns-message")
	w.Write(m.Data[dns.MsgPrefixSize:])
}

func noerror(w http.ResponseWriter, r *http.Request) { dohAnswer(w, r, dns.RcodeSuccess, nil) }

func TestProbeDoHSendsTheRFC8484RequestOverHTTP2(t *testing.T) {
	s := newDoHServer(t, false, noerror)
	const n = 3
	m, _ := probeMany(t, dohSpec(t, s), n)
	if m.Sent != n || m.Received != n {
		t.Fatalf("sent %d, received %d, want %d of each", m.Sent, m.Received, n)
	}
	if want := store.FlagUserspaceTX | store.FlagUserspaceRX; m.Flags&want != want {
		t.Errorf("flags %#x, want both userspace flags", m.Flags)
	}
	reqs := s.requests()
	if len(reqs) != n {
		t.Fatalf("server saw %d requests, want %d", len(reqs), n)
	}
	for i, r := range reqs {
		if r.proto != "HTTP/2.0" || r.method != http.MethodPost || r.path != "/dns-query" {
			t.Errorf("request %d: %s %s %s, want HTTP/2.0 POST /dns-query", i, r.proto, r.method, r.path)
		}
		if r.ctype != "application/dns-message" || r.accept != "application/dns-message" {
			t.Errorf("request %d: Content-Type %q, Accept %q", i, r.ctype, r.accept)
		}
		if r.agent != userAgent {
			t.Errorf("request %d: User-Agent %q, want %q", i, r.agent, userAgent)
		}
		if r.query == nil {
			t.Fatalf("request %d: body is not a DNS message", i)
		}
		// With nothing configured the question is the root's NS records, as for dns.
		if r.query.ID != 0 || r.query.Response || r.query.Question[0].Header().Name != "." ||
			dns.RRToType(r.query.Question[0]) != dns.TypeNS {
			t.Errorf("request %d: id %d, response %v, question %q type %d; want id 0, a query for . NS",
				i, r.query.ID, r.query.Response, r.query.Question[0].Header().Name, dns.RRToType(r.query.Question[0]))
		}
	}
}

func TestProbeDoHUsesTheConfiguredPath(t *testing.T) {
	s := newDoHServer(t, false, noerror)
	spec := dohSpec(t, s)
	spec.HTTPPath = "/custom/path"
	if got := runOne(t, spec); got.received != 1 {
		t.Fatalf("got %+v, want a sample", got)
	}
	reqs := s.requests()
	if len(reqs) != 1 || reqs[0].path != "/custom/path" {
		t.Errorf("server saw %+v, want one request for exactly /custom/path", reqs)
	}
}

func TestProbeDoHAsksTheConfiguredQuestion(t *testing.T) {
	s := newDoHServer(t, false, noerror)
	spec := dohSpec(t, s)
	spec.DNSQuery, spec.DNSRRType = "example.org", "AAAA"
	if got := runOne(t, spec); got.received != 1 {
		t.Fatalf("got %+v, want a sample", got)
	}
	q := s.requests()[0].query
	if q == nil || q.Question[0].Header().Name != "example.org." || dns.RRToType(q.Question[0]) != dns.TypeAAAA {
		t.Errorf("query %v, want example.org. AAAA", q)
	}
}

func TestProbeDoHCountsAnRcodeAsLoss(t *testing.T) {
	for name, rc := range map[string]uint16{"SERVFAIL": dns.RcodeServerFailure, "NXDOMAIN": dns.RcodeNameError} {
		s := newDoHServer(t, false, func(w http.ResponseWriter, r *http.Request) { dohAnswer(w, r, rc, nil) })
		got := runOne(t, dohSpec(t, s))
		if got.sent != 1 || got.received != 0 {
			t.Fatalf("%s: got %+v, want one sent and nothing received", name, got)
		}
		wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrDNS, rc))
	}
}

func TestProbeDoHCountsAnHTTPStatusAsLoss(t *testing.T) {
	s := newDoHServer(t, false, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	got := runOne(t, dohSpec(t, s))
	if got.received != 0 {
		t.Fatalf("404: got %+v, want loss", got)
	}
	wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrHTTP, 404))
}

// A redirect is not an answer, and following it would time a second host.
func TestProbeDoHDoesNotFollowARedirect(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	s := newDoHServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/dns-query", http.StatusFound)
	})
	got := runOne(t, dohSpec(t, s))
	if got.received != 0 {
		t.Fatalf("302: got %+v, want loss", got)
	}
	wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrHTTP, 302))
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the server named in Location was contacted %d times", n)
	}
}

// A 200 that is not an answer to the query is loss, whatever else it is.
func TestProbeDoHRefusesAnythingThatIsNotAnAnswer(t *testing.T) {
	wrongID := uint16(7)
	for name, h := range map[string]http.HandlerFunc{
		"html": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>captive portal</html>"))
		},
		"short body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/dns-message")
			w.Write(make([]byte, 8))
		},
		"query echoed": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/dns-message")
			w.Write(body)
		},
		"wrong id": func(w http.ResponseWriter, r *http.Request) { dohAnswer(w, r, dns.RcodeSuccess, &wrongID) },
		"no type": func(w http.ResponseWriter, r *http.Request) {
			// A good answer, without the content type that says it is one.
			rec := httptest.NewRecorder()
			dohAnswer(rec, r, dns.RcodeSuccess, nil)
			w.Write(rec.Body.Bytes())
		},
	} {
		s := newDoHServer(t, false, h)
		got := runOne(t, dohSpec(t, s))
		if got.sent != 1 || got.received != 0 {
			t.Errorf("%s: got %+v, want one sent and nothing received", name, got)
		}
		wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnNotAnAnswer))
	}
}

func TestProbeDoHChecksTheCertificate(t *testing.T) {
	s := newDoHServer(t, false, noerror)
	spec := dohSpec(t, s)
	spec.TLSSkipVerify = false
	got := runOne(t, spec)
	if got.received != 0 {
		t.Fatalf("self-signed certificate: got %+v, want loss", got)
	}
	wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnTLS))
	spec.TLSSkipVerify = true
	if got := runOne(t, spec); got.received != 1 {
		t.Errorf("with tls_skip_verify: got %+v, want a sample", got)
	}
}

// A server that takes the request and never answers is loss by timeout, and
// the probe returns rather than waiting on it.
func TestProbeDoHTimesOut(t *testing.T) {
	release := make(chan struct{})
	s := newDoHServer(t, false, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	spec := dohSpec(t, s)
	spec.TimeoutMS = 200
	done := make(chan store0, 1)
	go func() { done <- runOne(t, spec) }()
	select {
	case got := <-done:
		if got.sent != 1 || got.received != 0 {
			t.Fatalf("got %+v, want one sent and nothing received", got)
		}
		wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnTimeout))
	case <-time.After(30 * time.Second):
		t.Fatal("the probe did not return")
	}
}

func TestProbeDoHRefusedIsLossNotASendFailure(t *testing.T) {
	// A port nobody listens on any more.
	s := newDoHServer(t, false, noerror)
	spec := dohSpec(t, s)
	s.Close()
	got := runOne(t, spec)
	if got.sent != 1 || got.received != 0 {
		t.Fatalf("got %+v, want one sent and nothing received", got)
	}
	wantProbeErr(t, got.probeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused))
}

func TestProbeDoHUsesAFreshConnectionEveryTime(t *testing.T) {
	s := newDoHServer(t, false, noerror)
	const n = 4
	if m, _ := probeMany(t, dohSpec(t, s), n); m.Received != n {
		t.Fatalf("received %d, want %d", m.Received, n)
	}
	if c := s.conns.Load(); c != n {
		t.Errorf("server accepted %d connections for %d probes, want one each", c, n)
	}
}

// A resolver that only offers HTTP/1.1 is still a resolver: RFC 8484 allows
// it, and ALPN settles on what the server speaks. The probe measures that
// instead of refusing, and the request it made is plain RFC 8484 over 1.1.
func TestProbeDoHFallsBackToHTTP11(t *testing.T) {
	s := newDoHServer(t, true, noerror)
	if got := runOne(t, dohSpec(t, s)); got.received != 1 {
		t.Fatalf("got %+v, want a sample", got)
	}
	if r := s.requests()[0]; r.proto != "HTTP/1.1" || r.method != http.MethodPost || r.query == nil {
		t.Errorf("server saw %+v, want a POST over HTTP/1.1 carrying a query", r)
	}
}

// Unlike ntp, doh is fine with the default burst of 20 probes 10 ms apart.
func TestValidateSpecAcceptsDoHWithDefaults(t *testing.T) {
	if err := validateSpec(TargetSpec{ProbeType: "doh", Mode: "burst", Pings: 20, BurstGapMS: 10}); err != nil {
		t.Fatalf("doh with default settings was refused: %v", err)
	}
}
