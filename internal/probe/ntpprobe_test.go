package probe

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timdebruijn/smokeng/internal/series"
	"github.com/timdebruijn/smokeng/internal/store"
)

// fakeNTP is a UDP socket on loopback that answers each request with whatever
// handler returns (nothing for no reply). Each request is handled on its own
// goroutine, so a handler may hold a request without delaying the next.
func fakeNTP(t *testing.T, handler func(req []byte) []byte) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		for {
			buf := make([]byte, 1500)
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			go func() {
				if reply := handler(buf[:n]); reply != nil {
					_, _ = pc.WriteTo(reply, from)
				}
			}()
		}
	}()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// ntpStamp renders a time as an NTP timestamp.
func ntpStamp(t time.Time) uint64 {
	sec := uint64(t.Unix()+ntpEpochOffset) & 0xffffffff
	frac := uint64(t.Nanosecond()) << 32 / 1e9
	return sec<<32 | frac
}

// ntpReply is a well-formed server reply to req: mode 4, stratum 2, origin
// timestamp echoed, with t2 and t3 as the server's receive and transmit stamps.
func ntpReply(req []byte, t2, t3 time.Time) []byte {
	r := make([]byte, 48)
	r[0] = 0x24 // leap 0, version 4, mode 4
	r[1] = 2
	copy(r[24:32], req[40:48])
	binary.BigEndian.PutUint64(r[32:], ntpStamp(t2))
	binary.BigEndian.PutUint64(r[40:], ntpStamp(t3))
	return r
}

func ntpSpec(t *testing.T, port, pings int) TargetSpec {
	t.Helper()
	s := userspaceSpec(t, "ntp", port)
	s.Pings = pings
	return s
}

// ntpInterval runs n probes of one interval at once and finalizes it.
func ntpInterval(t *testing.T, spec TargetSpec) store.Measurement {
	t.Helper()
	var late atomic.Int64
	col := newCollector(spec.Pings, &late)
	var wg sync.WaitGroup
	for i := range spec.Pings {
		wg.Go(func() {
			runUserspaceProbe(context.Background(), col, i, netip.MustParseAddr("127.0.0.1"), spec)
		})
	}
	wg.Wait()
	return col.finalize(spec, 0, conditions{})
}

// ntpOne runs one probe on its own, returning the measurement and the wall
// time the test saw around it.
func ntpOne(t *testing.T, spec TargetSpec) (store.Measurement, time.Duration) {
	t.Helper()
	spec.Pings = 1
	start := time.Now()
	m := ntpInterval(t, spec)
	return m, time.Since(start)
}

func TestNTPNormalReplyGivesSamplesAndBothSeries(t *testing.T) {
	port := fakeNTP(t, func(req []byte) []byte { n := time.Now(); return ntpReply(req, n, n.Add(2*time.Microsecond)) })
	const n = 5
	m := ntpInterval(t, ntpSpec(t, port, n))
	if m.Sent != n || m.Received != n || len(m.Samples) != n || m.ProbeErr != nil {
		t.Fatalf("got sent %d received %d samples %d probeErr %v, want %d clean", m.Sent, m.Received, len(m.Samples), m.ProbeErr, n)
	}
	wantLen(t, m, series.ServerProcessing, n)
	wantLen(t, m, series.ClockOffset, n)
}

// The server holds each request 20 ms and says so in its stamps. A sample that
// still held that time would be at least 20 ms and, as the round trip is inside
// the wall time the test saw, could not be 15 ms short of it.
func TestNTPSampleIsTheDelayWithoutTheHoldTime(t *testing.T) {
	port := fakeNTP(t, func(req []byte) []byte {
		t2 := time.Now()
		time.Sleep(20 * time.Millisecond)
		return ntpReply(req, t2, time.Now())
	})
	for range 3 {
		m, wall := ntpOne(t, ntpSpec(t, port, 1))
		if len(m.Samples) != 1 {
			t.Fatalf("got %d samples, want 1", len(m.Samples))
		}
		if got := time.Duration(m.Samples[0]) * time.Microsecond; got+15*time.Millisecond > wall {
			t.Errorf("sample %v within 15 ms of the wall time %v: the hold time was not taken out", got, wall)
		}
		if hold := wantLen(t, m, series.ServerProcessing, 1)[0]; hold < 20_000 {
			t.Errorf("server_processing = %d µs, want at least 20000", hold)
		}
	}
}

func TestNTPClockOffsetIsTheServersClockMinusOurs(t *testing.T) {
	const skew = 10 * time.Second
	port := fakeNTP(t, func(req []byte) []byte {
		n := time.Now().Add(skew)
		return ntpReply(req, n, n)
	})
	for range 3 {
		m, wall := ntpOne(t, ntpSpec(t, port, 1))
		off := wantLen(t, m, series.ClockOffset, 1)[0]
		if off < 9_000_000 || off > 11_000_000 {
			t.Errorf("clock_offset = %d µs, want about +10000000", off)
		}
		// This server writes one reading as both stamps. That is not a hold time
		// of zero, so the series is absent; the offset does not depend on it.
		if v, ok := m.Series[series.ServerProcessing]; ok {
			t.Errorf("server_processing = %v for a server that stamped arrival and departure alike, want absent", v)
		}
		// The skew is in the stamps only, so it must not reach the sample, which
		// is inside the wall time of the exchange.
		if got := time.Duration(m.Samples[0]) * time.Microsecond; got > wall {
			t.Errorf("sample %v longer than the exchange (%v): the clock skew leaked into it", got, wall)
		}
	}
}

func TestNTPClockOffsetIsSignedAndBehindIsNegative(t *testing.T) {
	port := fakeNTP(t, func(req []byte) []byte {
		n := time.Now().Add(-3 * time.Second)
		return ntpReply(req, n, n)
	})
	m, _ := ntpOne(t, ntpSpec(t, port, 1))
	if off := wantLen(t, m, series.ClockOffset, 1)[0]; off > -2_000_000 || off < -4_000_000 {
		t.Errorf("clock_offset = %d µs, want about -3000000", off)
	}
}

// An offset beyond an int32 of µs (about 35 minutes) is left out, not clamped;
// the hold time is still recorded and the interval still corrected.
func TestNTPOffsetThatDoesNotFitIsLeftOut(t *testing.T) {
	port := fakeNTP(t, func(req []byte) []byte {
		n := time.Now().Add(2 * time.Hour)
		return ntpReply(req, n, n.Add(2*time.Microsecond))
	})
	m, _ := ntpOne(t, ntpSpec(t, port, 1))
	wantLen(t, m, series.ServerProcessing, 1)
	wantLen(t, m, series.ClockOffset, 0)
}

// One implausible hold in the interval leaves every sample uncorrected and both
// series absent, so absent always means the round trips include the hold time.
func TestNTPOneImplausibleHoldCorrectsNothing(t *testing.T) {
	for name, bad := range map[string]func(t2 time.Time) time.Time{
		"T3 before T2":              func(t2 time.Time) time.Time { return t2.Add(-time.Millisecond) },
		"hold longer than the trip": func(t2 time.Time) time.Time { return t2.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			var seen atomic.Int32
			port := fakeNTP(t, func(req []byte) []byte {
				t2 := time.Now()
				time.Sleep(20 * time.Millisecond)
				t3 := time.Now()
				if seen.Add(1) == 2 {
					t3 = bad(t2)
				}
				return ntpReply(req, t2, t3)
			})
			m := ntpInterval(t, ntpSpec(t, port, 3))
			if len(m.Samples) != 3 {
				t.Fatalf("got %d samples, want 3: the others are still samples", len(m.Samples))
			}
			// Every request was held 20 ms, so a corrected sample would be well
			// under that on loopback; uncorrected ones cannot be.
			for _, s := range m.Samples {
				if s < 20_000 {
					t.Errorf("sample %d µs is under the 20 ms the server held it: one was corrected", s)
				}
			}
			if m.Series != nil {
				t.Errorf("series = %v, want absent", m.Series)
			}
		})
	}
}

// All probes of an interval lost: the series are present and empty, not absent.
func TestNTPAllLostIsPresentAndEmpty(t *testing.T) {
	port := fakeNTP(t, func([]byte) []byte { return nil })
	spec := ntpSpec(t, port, 2)
	spec.TimeoutMS = 100
	m := ntpInterval(t, spec)
	if m.Sent != 2 || m.Received != 0 {
		t.Fatalf("got %d sent %d received, want 2 and 0", m.Sent, m.Received)
	}
	wantLen(t, m, series.ServerProcessing, 0)
	wantLen(t, m, series.ClockOffset, 0)
}

// A datagram that is not ours is ignored, and the probe waits out its timeout.
func TestNTPIgnoresRepliesThatAreNotOurs(t *testing.T) {
	for name, mangle := range map[string]func(r []byte) []byte{
		"wrong origin": func(r []byte) []byte { r[24] ^= 0xff; return r },
		"mode 3":       func(r []byte) []byte { r[0] = 0x23; return r },
		"47 octets":    func(r []byte) []byte { return r[:47] },
	} {
		t.Run(name, func(t *testing.T) {
			port := fakeNTP(t, func(req []byte) []byte {
				n := time.Now()
				return mangle(ntpReply(req, n, n))
			})
			spec := ntpSpec(t, port, 1)
			spec.TimeoutMS = 150
			m := ntpInterval(t, spec)
			if m.Sent != 1 || m.Received != 0 {
				t.Fatalf("got %d sent %d received, want one sent and none received", m.Sent, m.Received)
			}
			wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnTimeout))
		})
	}
}

func TestNTPKissAndUnsynchronisedAreLossWithAReason(t *testing.T) {
	kiss := func(code string, leap byte) func(r []byte) {
		return func(r []byte) { r[0] |= leap << 6; r[1] = 0; copy(r[12:16], code) }
	}
	for name, tc := range map[string]struct {
		edit   func(r []byte)
		detail uint16
	}{
		"RATE":             {kiss("RATE", 0), store.ProbeNTPRate},
		"DENY":             {kiss("DENY", 0), store.ProbeNTPDeny},
		"RSTR":             {kiss("RSTR", 0), store.ProbeNTPRestricted},
		"other kiss":       {kiss("XYZ", 0), store.ProbeNTPKiss},
		"RATE with leap 3": {kiss("RATE", 3), store.ProbeNTPRate},
		"leap 3":           {func(r []byte) { r[0] |= 3 << 6 }, store.ProbeNTPUnsynchronised},
		"stratum 16":       {func(r []byte) { r[1] = 16 }, store.ProbeNTPUnsynchronised},
	} {
		t.Run(name, func(t *testing.T) {
			port := fakeNTP(t, func(req []byte) []byte {
				n := time.Now()
				r := ntpReply(req, n, n)
				tc.edit(r)
				return r
			})
			m := ntpInterval(t, ntpSpec(t, port, 1))
			if m.Sent != 1 || m.Received != 0 || m.Flags&store.FlagSendFailed != 0 {
				t.Fatalf("got sent %d received %d flags %#x, want one probe lost", m.Sent, m.Received, m.Flags)
			}
			wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrNTP, tc.detail))
		})
	}
}

// Nothing listening: the ICMP port unreachable comes back to the connected
// socket. The request went out, so it is loss, not a send failure, as for dns.
func TestNTPNothingListeningIsLossNotASendFailure(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	m := ntpInterval(t, ntpSpec(t, port, 1))
	if m.Sent != 1 || m.Received != 0 {
		t.Fatalf("got %d sent %d received, want one lost", m.Sent, m.Received)
	}
	if m.Flags&store.FlagSendFailed != 0 {
		t.Fatal("a request that went out was recorded as a send failure")
	}
	wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused))
}

func TestNTPRequestOnTheWire(t *testing.T) {
	var mu sync.Mutex
	var reqs [][]byte
	port := fakeNTP(t, func(req []byte) []byte {
		mu.Lock()
		reqs = append(reqs, slices.Clone(req))
		mu.Unlock()
		return nil
	})
	spec := ntpSpec(t, port, 2)
	spec.TimeoutMS = 100
	ntpInterval(t, spec)
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	for _, r := range reqs {
		if len(r) != 48 || r[0] != 0x23 {
			t.Fatalf("request is %d octets starting %#x, want 48 starting 0x23", len(r), r[0])
		}
		if !slices.Equal(r[1:40], make([]byte, 39)) {
			t.Errorf("octets 1..39 are not zero: %x", r[1:40])
		}
		if slices.Equal(r[40:], make([]byte, 8)) {
			t.Error("transmit timestamp is zero, want a nonce")
		}
	}
	if slices.Equal(reqs[0][40:], reqs[1][40:]) {
		t.Error("two probes sent the same nonce")
	}
}

func TestNTPSpacingRule(t *testing.T) {
	spec := func(mode string, interval, pings, gapMS int) TargetSpec {
		return TargetSpec{ProbeType: "ntp", Mode: mode, IntervalS: interval, Pings: pings, BurstGapMS: gapMS}
	}
	for name, tc := range map[string]struct {
		spec TargetSpec
		ok   bool
	}{
		"burst 10 ms":       {spec("burst", 60, 20, 10), false},
		"burst 2000 ms":     {spec("burst", 60, 20, 2000), true},
		"burst 1999 ms":     {spec("burst", 60, 20, 1999), false},
		"spread 20 in 60 s": {spec("spread", 60, 20, 0), true},
		"spread 60 in 60 s": {spec("spread", 60, 60, 0), false},
	} {
		err := validateSpec(tc.spec)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", name, err, tc.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "2 s") {
			t.Errorf("%s: %q does not name the 2 s", name, err)
		}
	}
}

func TestNTPLossMaskRecordsPositions(t *testing.T) {
	spec := maskSpec(8)
	spec.ProbeType = "ntp"
	m := maskCollector(8, 1, 5).finalize(spec, 100, conditions{})
	if _, at := lostPositions(t, m); !slices.Equal(at, []int{1, 5}) {
		t.Errorf("lost = %v, want [1 5]", at)
	}
}

func TestNTPTimestampConversion(t *testing.T) {
	now := time.Now()
	if got := ntpTime(ntpStamp(now)); got.Sub(now).Abs() > time.Microsecond {
		t.Errorf("ntpTime(ntpStamp(%v)) = %v", now, got)
	}
	// Across the rollover of the seconds field in 2036 a difference is still
	// the difference.
	a := time.Date(2036, 2, 7, 6, 28, 15, 0, time.UTC)
	b := a.Add(3 * time.Second)
	if got := ntpDuration(int64(ntpStamp(b) - ntpStamp(a))); got != 3*time.Second {
		t.Errorf("across the 2036 rollover: %v, want 3s", got)
	}
	if got := ntpTime(ntpStamp(b)); !got.Equal(b) {
		t.Errorf("after the rollover: %v, want %v", got, b)
	}
}
