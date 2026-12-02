package probe

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timdebruijn/smokeng/internal/series"
	"github.com/timdebruijn/smokeng/internal/store"
)

// probeMany runs n http(s) probes one after the other against spec and
// finalizes. It returns the collector too, so a test can look at the per-ping
// values that finalize pools into sorted series.
func probeMany(t *testing.T, spec TargetSpec, n int) (store.Measurement, *collector) {
	t.Helper()
	spec.Pings = n
	var late atomic.Int64
	col := newCollector(n, &late)
	for i := range n {
		runUserspaceProbe(context.Background(), col, i, netip.MustParseAddr("127.0.0.1"), spec)
	}
	return col.finalize(spec, 0, conditions{}), col
}

func wantLen(t *testing.T, m store.Measurement, name string, n int) []int32 {
	t.Helper()
	v, ok := m.Series[name]
	if !ok {
		t.Fatalf("%s is absent, want present with %d values", name, n)
	}
	if len(v) != n {
		t.Fatalf("%s has %d values, want %d", name, len(v), n)
	}
	return v
}

func TestHTTPPhasesSplitTheTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(30 * time.Millisecond)
	}))
	t.Cleanup(srv.Close)
	const n = 4
	m, col := probeMany(t, userspaceSpec(t, "http", portOf(t, srv)), n)
	if m.Received != n {
		t.Fatalf("received %d, want %d", m.Received, n)
	}
	// The server's 30 ms is in the wait, not in the connect. The bound on the
	// wait is a little under 30 ms because the stamp for "request written" is
	// taken just after the write returns, which a busy runner can delay; there
	// is no upper bound on either, for the same reason. What separates the two
	// is that every wait is longer than every connect.
	waits := wantLen(t, m, series.PhaseWait, n)
	connects := wantLen(t, m, series.PhaseConnect, n)
	for _, us := range waits {
		if us < 25_000 {
			t.Errorf("phase_wait %d µs, want the server's 30 ms in it", us)
		}
	}
	if slices.Max(connects) >= slices.Min(waits) {
		t.Errorf("phase_connect up to %d µs and phase_wait from %d µs: the server's wait is not kept apart from the handshake",
			slices.Max(connects), slices.Min(waits))
	}
	if v, ok := m.Series[series.PhaseTLS]; ok {
		t.Errorf("phase_tls = %v on http, want absent", v)
	}
	checkPartsFitTheSample(t, col)
}

func TestHTTPSPhasesIncludeTLS(t *testing.T) {
	_, spec := httpsServer(t)
	spec.TLSSkipVerify = true
	const n = 3
	m, col := probeMany(t, spec, n)
	if m.Received != n {
		t.Fatalf("received %d, want %d", m.Received, n)
	}
	wantLen(t, m, series.PhaseConnect, n)
	wantLen(t, m, series.PhaseWait, n)
	for _, us := range wantLen(t, m, series.PhaseTLS, n) {
		if us <= 0 {
			t.Errorf("phase_tls %d µs, want above zero", us)
		}
	}
	checkPartsFitTheSample(t, col)
}

// The phases are parts of the sample, so for every probe their sum cannot
// exceed it. Checked on the per-ping values: once finalize has sorted each
// series on its own, the values of one probe can no longer be paired.
func checkPartsFitTheSample(t *testing.T, col *collector) {
	t.Helper()
	for i, p := range col.pings {
		var sum time.Duration
		for k := range p.phase {
			if p.phaseOK[k] {
				sum += p.phase[k]
			}
		}
		if sample := p.rx.Sub(p.txUser); sum > sample {
			t.Errorf("ping %d: connect+tls+wait %v is larger than its sample %v", i, sum, sample)
		}
	}
}

func TestHTTPPhasesOfAFailingServerArePresentAndEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	m, _ := probeMany(t, userspaceSpec(t, "http", portOf(t, srv)), 3)
	if m.Received != 0 {
		t.Fatalf("received %d, want 0", m.Received)
	}
	wantLen(t, m, series.PhaseConnect, 0)
	wantLen(t, m, series.PhaseWait, 0)
}

func TestHTTPPhasesCountOnlyTheProbesThatGaveASample(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1)%2 == 0 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	m, _ := probeMany(t, userspaceSpec(t, "http", portOf(t, srv)), 6)
	if m.Received != 3 {
		t.Fatalf("received %d, want 3", m.Received)
	}
	wantLen(t, m, series.PhaseConnect, m.Received)
	wantLen(t, m, series.PhaseWait, m.Received)
}

func TestFinalizeDropsThePhasesOfADroppedSample(t *testing.T) {
	spec := userspaceSpec(t, "https", 443)
	spec.Pings = 3
	spec.TimeoutMS = 100
	var late atomic.Int64
	c := newCollector(3, &late)
	all := [numPhases]bool{true, true, true}
	ms := time.Millisecond
	now := time.Now()
	for i := range 3 {
		c.markSent(i, 0, now)
		c.onRX(i, now.Add(10*ms), false)
		c.onPhases(i, [numPhases]time.Duration{time.Duration(i+1) * ms, 2 * ms, 3 * ms}, all)
	}
	// Ping 0: a round trip longer than the timeout, so no sample and no phases.
	c.pings[0].rx = now.Add(time.Second)
	// Ping 1: a sample, but its TLS stamps never both fired.
	c.pings[1].phaseOK[phaseTLS] = false
	// Ping 2: connect does not fit an int32 in microseconds.
	c.pings[2].phase[phaseConnect] = (math.MaxInt32 + 1) * time.Microsecond
	m := c.finalize(spec, 0, conditions{})
	if m.Received != 2 {
		t.Fatalf("received %d, want 2", m.Received)
	}
	if got := m.Series[series.PhaseConnect]; !slices.Equal(got, []int32{2000}) {
		t.Errorf("phase_connect = %v, want [2000]: ping 0 gave no sample, ping 2 does not fit", got)
	}
	if got := m.Series[series.PhaseTLS]; !slices.Equal(got, []int32{2000}) {
		t.Errorf("phase_tls = %v, want [2000]: ping 0 gave no sample, ping 1 has no TLS phase", got)
	}
	if got := m.Series[series.PhaseWait]; !slices.Equal(got, []int32{3000, 3000}) {
		t.Errorf("phase_wait = %v, want [3000 3000]", got)
	}
}

func TestOnPhasesAfterFinalizeIsIgnored(t *testing.T) {
	spec := userspaceSpec(t, "http", 80)
	var late atomic.Int64
	c := newCollector(1, &late)
	c.finalize(spec, 0, conditions{})
	c.onPhases(0, [numPhases]time.Duration{time.Millisecond}, [numPhases]bool{true})
	if c.pings[0].phaseOK[phaseConnect] {
		t.Error("a phase recorded after finalize was kept")
	}
}

func TestOtherProbeTypesHaveNoPhaseSeries(t *testing.T) {
	for _, typ := range []string{"icmp", "tcp", "dns", "irtt"} {
		var late atomic.Int64
		c := newCollector(1, &late)
		c.recordRoundTrip(0, time.Millisecond)
		m := c.finalize(userspaceSpec(t, typ, 1), 0, conditions{})
		for _, name := range []string{series.PhaseConnect, series.PhaseTLS, series.PhaseWait} {
			if _, ok := m.Series[name]; ok {
				t.Errorf("%s measurement has %s", typ, name)
			}
		}
	}
}
