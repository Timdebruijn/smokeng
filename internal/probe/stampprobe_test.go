package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/ipv4"

	"github.com/timdebruijn/smokeng/internal/series"
	"github.com/timdebruijn/smokeng/internal/store"
)

// fakeStamp is a UDP socket on loopback that hands each datagram to handler,
// which returns the replies to send for it (none for no reply), after any
// waiting of its own. n counts datagrams in arrival order from 0. Each one is
// handled on its own goroutine, so a handler may hold a packet without delaying
// the next.
func fakeStamp(t *testing.T, handler func(n int, req []byte, rx time.Time) [][]byte) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		for n := 0; ; n++ {
			buf := make([]byte, 1500)
			l, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			rx := time.Now()
			go func() {
				for _, reply := range handler(n, buf[:l], rx) {
					_, _ = pc.WriteTo(reply, from)
				}
			}()
		}
	}()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// ptpStamp renders a time as a PTPv2 truncated timestamp: 32 bits of seconds,
// 32 bits of nanoseconds.
func ptpStamp(t time.Time) uint64 { return uint64(uint32(t.Unix()))<<32 | uint64(t.Nanosecond()) }

// stampReplyTo is a well-formed 44-octet reply to req, stateless: the
// reflector's own sequence number is ours. t2 and t3 are its receive and
// transmit stamps, in the PTP format when ptp is set (with the Z flag).
func stampReplyTo(req []byte, t2, t3 time.Time, ptp bool) []byte {
	r := make([]byte, stampPacketLen)
	copy(r[0:4], req[0:4])
	stamp := ntpStamp
	r[13] = 0x01
	if ptp {
		stamp = ptpStamp
		r[12] = stampPTPFlag
	}
	binary.BigEndian.PutUint64(r[4:], stamp(t3))
	binary.BigEndian.PutUint64(r[16:], stamp(t2))
	copy(r[24:28], req[0:4])   // Session-Sender Sequence Number
	copy(r[28:36], req[4:12])  // Session-Sender Timestamp
	copy(r[36:38], req[12:14]) // Session-Sender Error Estimate
	r[40] = 255                // Session-Sender TTL
	return r
}

// goodReply answers req at once. Its two stamps are 2 µs apart, as a
// reflector's own two readings are: identical stamps on every reply are a
// reflector that does not measure its hold time, which has a test of its own.
// No more than that, because a kernel-stamped round trip on Linux loopback is
// some tens of µs and a hold longer than its round trip corrects nothing.
func goodReply(req []byte) []byte {
	n := time.Now()
	return stampReplyTo(req, n, n.Add(2*time.Microsecond), false)
}

// A reflector that writes one reading as both stamps does not measure how long
// it held a packet. Its replies are samples, uncorrected because there is
// nothing to subtract, and server_processing is absent: a series of zeros would
// be fabricated. One reply with a real hold among them makes it a series again.
func TestStampIdenticalStampsOnEveryReplyAreNotAMeasuredHoldTime(t *testing.T) {
	flat := func(_ int, req []byte, rx time.Time) [][]byte {
		return [][]byte{stampReplyTo(req, rx, rx, false)}
	}
	m := stampInterval(t, stampSpec(t, fakeStamp(t, flat), 4))
	if m.Received != 4 {
		t.Fatalf("received %d of 4", m.Received)
	}
	if _, ok := m.Series[series.ServerProcessing]; ok {
		t.Errorf("server_processing = %v, want absent: every reply carried the same reading twice", m.Series[series.ServerProcessing])
	}

	mixed := func(n int, req []byte, rx time.Time) [][]byte {
		if n == 2 {
			return [][]byte{stampReplyTo(req, rx, rx.Add(3*time.Microsecond), false)}
		}
		return [][]byte{stampReplyTo(req, rx, rx, false)}
	}
	m = stampInterval(t, stampSpec(t, fakeStamp(t, mixed), 4))
	got, ok := m.Series[series.ServerProcessing]
	if !ok || len(got) != 4 {
		t.Fatalf("server_processing = %v (present %v), want four values: one zero hold among others is a short hold", got, ok)
	}
	if got[0] != 0 || got[2] != 0 || got[3] < 2 || got[3] > 3 {
		t.Errorf("server_processing = %v, want three zeros and one value of about 3 µs", got)
	}
}

func stampSpec(t *testing.T, port, pings int) TargetSpec {
	t.Helper()
	s := userspaceSpec(t, "stamp", port)
	s.Pings = pings
	return s
}

// stampSession runs one session of spec as the engine does, its packets
// scheduled from 30 ms from now at the spec's step and the session ending
// window after the last of them, and returns the collector before it is
// finalized. The first return value is when the first packet was due and the
// second is the session's deadline.
func stampSession(t *testing.T, ctx context.Context, spec TargetSpec, window time.Duration) (col *collector, first, deadline time.Time) {
	t.Helper()
	first = time.Now().Add(30 * time.Millisecond)
	times := make([]time.Time, spec.Pings)
	for i := range times {
		times[i] = first.Add(time.Duration(i) * probeStep(spec))
	}
	deadline = times[len(times)-1].Add(window)
	var late atomic.Int64
	col = newCollector(spec.Pings, &late)
	probeStamp(ctx, col, netip.MustParseAddr("127.0.0.1"), spec, times, deadline)
	return col, first, deadline
}

// stampInterval runs a session and finalizes it. The window is long enough for
// a loopback reply by a wide margin, which is a lower bound on what a test has
// to wait and no assertion about speed.
func stampInterval(t *testing.T, spec TargetSpec) store.Measurement {
	t.Helper()
	col, _, _ := stampSession(t, context.Background(), spec, 700*time.Millisecond)
	return col.finalize(spec, 0, conditions{})
}

// 1. The packet on the wire, and the replies read, against literal octets.
func TestStampPacketEncoding(t *testing.T) {
	// 2027-01-09 08:00:00.5 UTC is 1799481600.5 s after 1970: 0xEEEC6780 s
	// after 1900, and half a second is a fraction of 0x80000000.
	ts := ntpFromTime(time.Unix(1_799_481_600, 500_000_000))
	if want := uint64(0xEEEC6780_80000000); ts != want {
		t.Fatalf("ntpFromTime = %#x, want %#x", ts, want)
	}
	got := stampPacket(7, ts)
	want := []byte{
		0x00, 0x00, 0x00, 0x07, // sequence number
		0xEE, 0xEC, 0x67, 0x80, 0x80, 0x00, 0x00, 0x00, // timestamp
		0x00, 0x01, // error estimate: S=0, Z=0, scale 0, multiplier 1
	}
	want = append(want, make([]byte, 30)...) // MBZ
	if len(want) != 44 || !bytes.Equal(got[:], want) {
		t.Errorf("packet = % x\nwant     % x", got, want)
	}
}

func TestStampReplyDecoding(t *testing.T) {
	full := []byte{
		0x00, 0x00, 0x03, 0xE8, // reflector's own sequence number: 1000
		0xEE, 0xEC, 0x67, 0x81, 0x00, 0x00, 0x00, 0x00, // T3
		0x40, 0x01, // error estimate: Z set, multiplier 1
		0x00, 0x00, // MBZ
		0xEE, 0xEC, 0x67, 0x80, 0xC0, 0x00, 0x00, 0x00, // T2
		0x00, 0x00, 0x00, 0x07, // Session-Sender Sequence Number
		0xEE, 0xEC, 0x67, 0x80, 0x80, 0x00, 0x00, 0x00, // Session-Sender Timestamp
		0x00, 0x01, // Session-Sender Error Estimate
		0x00, 0x00, // MBZ
		0xFF,             // Session-Sender TTL
		0x00, 0x00, 0x00, // MBZ: the last three octets of a STAMP reply, absent from a TWAMP Light one
	}
	want := stampReply{
		senderSeq: 7, senderTS: 0xEEEC6780_80000000,
		t2: 0xEEEC6780_C0000000, t3: 0xEEEC6781_00000000, ptp: true,
	}
	if len(full) != 44 {
		t.Fatalf("the literal reply is %d octets", len(full))
	}
	if got, ok := parseStampReply(full); !ok || got != want {
		t.Errorf("44 octets: got %+v ok=%v, want %+v", got, ok, want)
	}
	if got, ok := parseStampReply(full[:41]); !ok || got != want {
		t.Errorf("41 octets: got %+v ok=%v, want %+v", got, ok, want)
	}
	// 38 octets is what twampy sends: everything up to the Session-Sender
	// Error Estimate, without the MBZ and the Session-Sender TTL after it.
	for _, n := range []int{38, 36} {
		if got, ok := parseStampReply(full[:n]); !ok || got != want {
			t.Errorf("%d octets: got %+v ok=%v, want %+v", n, got, ok, want)
		}
	}
	if _, ok := parseStampReply(full[:35]); ok {
		t.Error("35 octets were taken for a reply: the Session-Sender Timestamp is not whole")
	}
	full[12] = 0x00
	if got, _ := parseStampReply(full); got.ptp {
		t.Error("Z clear read as PTP")
	}
}

func TestStampHoldIsReadInTheRepliesFormat(t *testing.T) {
	// 0.25 s apart, across a second boundary.
	ntp := stampReply{t2: 0xEEF2A800_C0000000, t3: 0xEEF2A801_40000000}
	if got := ntp.hold(); got != 500*time.Millisecond {
		t.Errorf("NTP hold = %v, want 500ms", got)
	}
	ptp := stampReply{ptp: true, t2: 0xEEF2A800_3B9ACA00 - 1_000_000, t3: 0xEEF2A801_00000000 + 500_000_000}
	// T2 is 1e9-1e6 ns into its second, T3 is 5e8 ns into the next: 501 ms.
	if got := ptp.hold(); got != 501*time.Millisecond {
		t.Errorf("PTP hold = %v, want 501ms", got)
	}
	// The 32-bit seconds roll over between the two stamps: 0.9 s into the last
	// second before, 0.1 s into the first after.
	roll := stampReply{ptp: true, t2: 0xFFFFFFFF_00000000 | 900_000_000, t3: 100_000_000}
	if got := roll.hold(); got != 200*time.Millisecond {
		t.Errorf("PTP hold across the rollover = %v, want 200ms", got)
	}
	for name, r := range map[string]stampReply{
		"T3 before T2":     {t2: 5 << 32, t3: 4 << 32},
		"zero T2":          {t3: 4 << 32},
		"zero T3":          {t2: 4 << 32},
		"PTP ns too large": {ptp: true, t2: 1<<32 | 1_000_000_000, t3: 2 << 32},
	} {
		if got := r.hold(); got >= 0 {
			t.Errorf("%s: hold = %v, want negative", name, got)
		}
	}
}

// 2. A reflector that echoes our sequence number and one that keeps its own
// counter in the first field both give a sample per packet: that field is not
// what a reply is matched on.
func TestStampStatelessAndStatefulReflectors(t *testing.T) {
	t.Parallel()
	var counter atomic.Uint32
	for name, handler := range map[string]func(int, []byte, time.Time) [][]byte{
		"stateless": func(_ int, req []byte, _ time.Time) [][]byte { return [][]byte{goodReply(req)} },
		"stateful": func(_ int, req []byte, _ time.Time) [][]byte {
			r := goodReply(req)
			binary.BigEndian.PutUint32(r[0:4], 1000+counter.Add(1))
			return [][]byte{r}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const n = 5
			m := stampInterval(t, stampSpec(t, fakeStamp(t, handler), n))
			if m.Sent != n || m.Received != n || len(m.Samples) != n || m.ProbeErr != nil || m.Flags&store.FlagSendFailed != 0 {
				t.Fatalf("sent %d received %d samples %d probeErr %v flags %d, want %d clean", m.Sent, m.Received, len(m.Samples), m.ProbeErr, m.Flags, n)
			}
			wantLen(t, m, series.ServerProcessing, n)
			if _, ok := m.Series[series.ClockOffset]; ok {
				t.Error("stamp recorded a clock offset")
			}
		})
	}
}

// 3. The reflector holds each packet 20 ms and stamps it in the PTP format
// with Z set: nanoseconds, not an NTP fraction. Read as a fraction of 2^32 the
// 20 ms would come out as under 5 ms.
func TestStampHoldIsReadInNanosecondsForPTPAndAsAFractionForNTP(t *testing.T) {
	t.Parallel()
	for name, ptp := range map[string]bool{"NTP": false, "PTP": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			port := fakeStamp(t, func(_ int, req []byte, _ time.Time) [][]byte {
				t2 := time.Now()
				time.Sleep(20 * time.Millisecond)
				return [][]byte{stampReplyTo(req, t2, time.Now(), ptp)}
			})
			m := stampInterval(t, stampSpec(t, port, 3))
			if len(m.Samples) != 3 {
				t.Fatalf("got %d samples, want 3", len(m.Samples))
			}
			for _, hold := range wantLen(t, m, series.ServerProcessing, 3) {
				if hold < 20_000 || hold > 1_000_000 {
					t.Errorf("server_processing = %d µs, want at least 20000 and under a second", hold)
				}
			}
		})
	}
}

// 4. The reflector holds every packet 20 ms and says so. An uncorrected sample
// is the whole round trip the collector saw, which is at least 20 ms; a
// corrected one is that minus the 20 ms, so it is at least 15 ms under it
// whatever the loopback did.
func TestStampSampleIsTheDelayWithoutTheHoldTime(t *testing.T) {
	t.Parallel()
	port := fakeStamp(t, func(_ int, req []byte, _ time.Time) [][]byte {
		t2 := time.Now()
		time.Sleep(20 * time.Millisecond)
		return [][]byte{stampReplyTo(req, t2, time.Now(), false)}
	})
	spec := stampSpec(t, port, 3)
	col, _, _ := stampSession(t, context.Background(), spec, 700*time.Millisecond)
	var trips []time.Duration
	for _, p := range col.pings {
		trips = append(trips, p.rx.Sub(p.txUser))
	}
	slices.Sort(trips)
	m := col.finalize(spec, 0, conditions{})
	if len(m.Samples) != 3 {
		t.Fatalf("got %d samples, want 3", len(m.Samples))
	}
	// Each sample is its own round trip less its 20 ms, so the k-th smallest
	// sample is under the k-th smallest round trip by that much, whatever the
	// loopback did to any one of them.
	for k, s := range m.Samples {
		if got := time.Duration(s) * time.Microsecond; got+15*time.Millisecond > trips[k] {
			t.Errorf("sample %d is %v, within 15 ms of the round trip %v: the hold time was not taken out", k, got, trips[k])
		}
	}
	for _, hold := range wantLen(t, m, series.ServerProcessing, 3) {
		if hold < 20_000 {
			t.Errorf("server_processing = %d µs, want at least 20000", hold)
		}
	}
}

// 5. One reply whose T3 is before its T2 leaves every sample of the interval
// uncorrected and the series absent, so that absent always means the round
// trips include the reflector's hold time.
func TestStampOneImplausibleHoldCorrectsNothing(t *testing.T) {
	t.Parallel()
	for name, bad := range map[string]func(t2 time.Time) time.Time{
		"T3 before T2":              func(t2 time.Time) time.Time { return t2.Add(-time.Millisecond) },
		"hold longer than the trip": func(t2 time.Time) time.Time { return t2.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			port := fakeStamp(t, func(n int, req []byte, _ time.Time) [][]byte {
				t2 := time.Now()
				time.Sleep(20 * time.Millisecond)
				t3 := time.Now()
				if n == 1 {
					t3 = bad(t2)
				}
				return [][]byte{stampReplyTo(req, t2, t3, false)}
			})
			m := stampInterval(t, stampSpec(t, port, 3))
			if len(m.Samples) != 3 {
				t.Fatalf("got %d samples, want 3: the others are still samples", len(m.Samples))
			}
			// Every packet was held 20 ms, so a corrected sample would be well
			// under that on loopback; an uncorrected one cannot be.
			for _, s := range m.Samples {
				if s < 20_000 {
					t.Errorf("sample %d µs is under the 20 ms the reflector held it: one was corrected", s)
				}
			}
			if m.Series != nil {
				t.Errorf("series = %v, want absent", m.Series)
			}
		})
	}
}

// 6. Replies that are not answers. Each is sent in place of the real reply to
// the packet after the first, so that packet is lost by timeout and the other
// two are answered. A duplicate is sent beside the real reply, with a hold that
// would make the interval implausible if it were taken.
func TestStampIgnoresRepliesThatAreNotOurs(t *testing.T) {
	t.Parallel()
	cases := map[string]func(req []byte) [][]byte{
		"a sequence number we did not send": func(req []byte) [][]byte {
			r := goodReply(req)
			binary.BigEndian.PutUint32(r[24:28], 99)
			return [][]byte{r}
		},
		"another Session-Sender Timestamp": func(req []byte) [][]byte {
			r := goodReply(req)
			r[35] ^= 0x01
			return [][]byte{r}
		},
		"35 octets": func(req []byte) [][]byte { return [][]byte{goodReply(req)[:35]} },
		"someone else's packet echoed": func(req []byte) [][]byte {
			return [][]byte{req}
		},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			port := fakeStamp(t, func(n int, req []byte, _ time.Time) [][]byte {
				if n == 1 {
					return bad(req)
				}
				return [][]byte{goodReply(req)}
			})
			m := stampInterval(t, stampSpec(t, port, 3))
			if m.Sent != 3 || m.Received != 2 || len(m.Samples) != 2 {
				t.Fatalf("sent %d received %d, want 3 and 2: only the packet whose reply was not one is lost", m.Sent, m.Received)
			}
			if m.Flags&store.FlagSendFailed != 0 || m.ProbeErr != nil {
				t.Errorf("flags %d probeErr %v: a timeout carries neither", m.Flags, m.ProbeErr)
			}
			if _, at := lostPositions(t, m); !slices.Equal(at, []int{1}) {
				t.Errorf("lost = %v, want [1]", at)
			}
		})
	}
	t.Run("a duplicate", func(t *testing.T) {
		t.Parallel()
		port := fakeStamp(t, func(n int, req []byte, _ time.Time) [][]byte {
			first := goodReply(req)
			if n != 1 {
				return [][]byte{first}
			}
			// Right behind the real reply. One that was taken would carry an
			// hour of hold and cost the interval its series.
			t2 := time.Now()
			return [][]byte{first, stampReplyTo(req, t2, t2.Add(time.Hour), false)}
		})
		m := stampInterval(t, stampSpec(t, port, 3))
		if m.Sent != 3 || m.Received != 3 {
			t.Fatalf("sent %d received %d, want 3 and 3", m.Sent, m.Received)
		}
		wantLen(t, m, series.ServerProcessing, 3)
	})
}

// 7. Replies come back in the opposite order to the packets. Each packet's hold
// is what its own reply said, which is known because the reply for packet i
// states a hold of (i+1) * 10 ms in its stamps, whatever time it took to arrive.
func TestStampRepliesOutOfOrderGoToTheirPackets(t *testing.T) {
	t.Parallel()
	const n = 4
	port := fakeStamp(t, func(k int, req []byte, _ time.Time) [][]byte {
		// The later a packet, the sooner its reply.
		time.Sleep(time.Duration(n-k) * 60 * time.Millisecond)
		t2 := time.Now()
		return [][]byte{stampReplyTo(req, t2, t2.Add(time.Duration(k+1)*10*time.Millisecond), false)}
	})
	col, _, _ := stampSession(t, context.Background(), stampSpec(t, port, n), 700*time.Millisecond)
	for i, p := range col.pings {
		want := time.Duration(i+1) * 10 * time.Millisecond
		if !p.hasHold || (p.hold-want).Abs() > time.Microsecond {
			t.Errorf("packet %d: hold = %v (set %v), want %v", i, p.hold, p.hasHold, want)
		}
		if i > 0 && !p.rx.Before(col.pings[i-1].rx) {
			t.Errorf("packet %d was answered at %v, not before packet %d at %v: the replies did not cross", i, p.rx, i-1, col.pings[i-1].rx)
		}
	}
}

// 8. Nothing listening: the ICMP port unreachable the kernel gets back is a
// refusal, recorded as the probe error, and no packet is a send failure,
// because each one was written. On a connected UDP socket it is reported as
// ECONNREFUSED by a read or by the next write.
//
// Observed on macOS: the loopback rate-limits ICMP unreachables (about one in
// three of five packets 10 ms apart is answered with one), so there not every
// packet is told it was refused, and a packet whose report never came stays a
// plain timeout. The per-packet assertion is in stampprobe_linux_test.go,
// where loopback is exempt from that limit. What holds everywhere, and is
// asserted here: every packet is sent, none failed to send, all are lost, and
// at least one is refused.
func TestStampNothingListeningIsRefusedLossNotASendFailure(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	const n = 5
	spec := stampSpec(t, port, n)
	col, _, _ := stampSession(t, context.Background(), spec, 700*time.Millisecond)
	m := col.finalize(spec, 0, conditions{})
	if m.Sent != n || m.Received != 0 {
		t.Fatalf("got %d sent %d received, want %d lost", m.Sent, m.Received, n)
	}
	if m.Flags&store.FlagSendFailed != 0 {
		t.Fatalf("a packet that went out was recorded as a send failure (reason %v)", m.SendErr)
	}
	wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused))
}

// A refusal does not stop the later packets: the reflector goes away after the
// first packet and all five are still sent.
func TestStampARefusalDoesNotStopTheLaterPackets(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	defer pc.Close()
	go func() {
		if _, _, err := pc.ReadFrom(make([]byte, 1500)); err == nil {
			pc.Close()
		}
	}()
	col, _, _ := stampSession(t, context.Background(), stampSpec(t, port, 5), 700*time.Millisecond)
	refused := 0
	for i, p := range col.pings {
		if !p.sent || p.sendFailed {
			t.Errorf("packet %d: sent %v sendFailed %v, want sent and not failed", i, p.sent, p.sendFailed)
		}
		if p.probeErr == store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused) {
			refused++
		}
	}
	if refused == 0 {
		t.Error("no packet carries the refusal")
	}
}

// A refusal that a write returns: Linux reports a pending ICMP error from the
// next send and then does NOT send that datagram. The error is about the
// earlier packets, which are recorded as refused; this packet is written
// again, and is sent once and not recorded as refused. The write is made to
// fail here because on a real socket the read loop is nearly always first.
func TestStampARefusalOnAWriteBelongsToTheEarlierPackets(t *testing.T) {
	var mu sync.Mutex
	var arrived []uint32
	port := fakeStamp(t, func(_ int, req []byte, _ time.Time) [][]byte {
		mu.Lock()
		arrived = append(arrived, binary.BigEndian.Uint32(req[0:4]))
		mu.Unlock()
		return nil // nothing is answered, so 0 and 1 are "sent so far, no reply"
	})
	refusedOnce := false
	stampWrite = func(c *net.UDPConn, b []byte) (int, error) {
		if binary.BigEndian.Uint32(b[0:4]) == 2 && !refusedOnce {
			refusedOnce = true
			return 0, &net.OpError{Op: "write", Err: syscall.ECONNREFUSED}
		}
		return c.Write(b)
	}
	t.Cleanup(func() { stampWrite = func(c *net.UDPConn, b []byte) (int, error) { return c.Write(b) } })
	col, _, _ := stampSession(t, context.Background(), stampSpec(t, port, 4), 300*time.Millisecond)
	refused := store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused)
	for i, p := range col.pings {
		if !p.sent || p.sendFailed {
			t.Errorf("packet %d: sent %v sendFailed %v, want sent and not failed", i, p.sent, p.sendFailed)
		}
		if want := i < 2; (p.probeErr == refused) != want {
			t.Errorf("packet %d: probeErr = %#x, refused = %v, want %v", i, p.probeErr, p.probeErr == refused, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(arrived, []uint32{0, 1, 2, 3}) {
		t.Errorf("the reflector saw %v, want 0 1 2 3: the refused write was not repeated once", arrived)
	}
}

// A refusal on the write that is still there when the retries are used up is a
// send failure of that packet, with its reason, and the later packets go out.
func TestStampARefusalOnEveryWriteOfAPacketIsASendFailure(t *testing.T) {
	port := fakeStamp(t, func(int, []byte, time.Time) [][]byte { return nil })
	stampWrite = func(c *net.UDPConn, b []byte) (int, error) {
		if binary.BigEndian.Uint32(b[0:4]) == 1 {
			return 0, &net.OpError{Op: "write", Err: syscall.ECONNREFUSED}
		}
		return c.Write(b)
	}
	t.Cleanup(func() { stampWrite = func(c *net.UDPConn, b []byte) (int, error) { return c.Write(b) } })
	spec := stampSpec(t, port, 3)
	col, _, _ := stampSession(t, context.Background(), spec, 300*time.Millisecond)
	if p := col.pings[1]; !p.sendFailed || p.sendReason != store.SendReasonRefused {
		t.Errorf("packet 1: sendFailed %v reason %d, want a refused send failure", p.sendFailed, p.sendReason)
	}
	for _, i := range []int{0, 2} {
		if p := col.pings[i]; !p.sent || p.sendFailed {
			t.Errorf("packet %d: sent %v sendFailed %v, want sent and not failed", i, p.sent, p.sendFailed)
		}
	}
}

// Any other write error is a send failure of that packet with its reason, and
// the later packets go out.
func TestStampAnotherWriteErrorIsASendFailure(t *testing.T) {
	port := fakeStamp(t, func(int, []byte, time.Time) [][]byte { return nil })
	stampWrite = func(c *net.UDPConn, b []byte) (int, error) {
		if binary.BigEndian.Uint32(b[0:4]) == 1 {
			return 0, &net.OpError{Op: "write", Err: syscall.ENOBUFS}
		}
		return c.Write(b)
	}
	t.Cleanup(func() { stampWrite = func(c *net.UDPConn, b []byte) (int, error) { return c.Write(b) } })
	col, _, _ := stampSession(t, context.Background(), stampSpec(t, port, 3), 300*time.Millisecond)
	if p := col.pings[1]; !p.sendFailed || p.sendReason != store.SendReasonSocket || p.probeErr != 0 {
		t.Errorf("packet 1: sendFailed %v reason %d probeErr %#x, want a socket send failure", p.sendFailed, p.sendReason, p.probeErr)
	}
	if p := col.pings[2]; !p.sent || p.sendFailed {
		t.Errorf("packet 2: sent %v sendFailed %v, want sent", p.sent, p.sendFailed)
	}
}

// 9. The session ends at its deadline against a reflector that never answers,
// and at once when its context is cancelled, with the socket closed and the
// reader gone.
func TestStampSessionEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	port := fakeStamp(t, func(int, []byte, time.Time) [][]byte { return nil })
	start := time.Now()
	_, _, deadline := stampSession(t, context.Background(), stampSpec(t, port, 2), 400*time.Millisecond)
	took := time.Since(start)
	if time.Now().Before(deadline) {
		t.Errorf("returned %v before its deadline", time.Until(deadline))
	}
	if took > 5*time.Second {
		t.Errorf("took %v for a deadline %v out", took, time.Until(deadline)+took)
	}
}

func TestStampSessionEndsWhenItsContextIsCancelled(t *testing.T) {
	t.Parallel()
	var got atomic.Int32
	port := fakeStamp(t, func(int, []byte, time.Time) [][]byte { got.Add(1); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spec := stampSpec(t, port, 3)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The deadline is an hour out: only the cancellation can end this.
		stampSession(t, ctx, spec, time.Hour)
	}()
	for got.Load() < 1 {
		select {
		case <-done:
			t.Fatal("returned before it was cancelled")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running 5 s after its context was cancelled")
	}
}

// 10. The packets go out in order, one each, and not before they are due, in
// both modes: spread paces them across the interval and burst by a gap.
func TestStampSendsEveryPacketInOrderAtTheScheduledTimes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"burst", "spread"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seqs []uint32
			var at []time.Time
			port := fakeStamp(t, func(_ int, req []byte, rx time.Time) [][]byte {
				mu.Lock()
				seqs = append(seqs, binary.BigEndian.Uint32(req[0:4]))
				at = append(at, rx)
				mu.Unlock()
				return nil
			})
			spec := stampSpec(t, port, 4)
			spec.Mode, spec.BurstGapMS, spec.IntervalS = mode, 40, 1 // spread: 250 ms apart
			_, first, _ := stampSession(t, context.Background(), spec, 150*time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seqs, []uint32{0, 1, 2, 3}) {
				t.Fatalf("sequence numbers on the wire = %v, want 0 to 3 in order", seqs)
			}
			step := probeStep(spec)
			for i, a := range at {
				if due := first.Add(time.Duration(i) * step); a.Before(due) {
					t.Errorf("packet %d arrived %v before it was due", i, due.Sub(a))
				}
			}
		})
	}
}

// 11.
func TestStampLossMaskRecordsPositions(t *testing.T) {
	spec := maskSpec(8)
	spec.ProbeType = "stamp"
	m := maskCollector(8, 1, 5).finalize(spec, 100, conditions{})
	if _, at := lostPositions(t, m); !slices.Equal(at, []int{1, 5}) {
		t.Errorf("lost = %v, want [1 5]", at)
	}
}

// 12. What leaves is a 44-octet datagram with TTL 255, read at a receiver that
// asks the kernel for the TTL of what arrives.
func TestStampPacketsLeaveWithTTL255(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	p := ipv4.NewPacketConn(pc)
	if err := p.SetControlMessage(ipv4.FlagTTL, true); err != nil {
		t.Skipf("cannot read the TTL of received packets on this platform: %v", err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	type seen struct {
		ttl, n int
		err    error
	}
	got := make(chan seen, 1)
	go func() {
		buf := make([]byte, 1500)
		_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, cm, _, err := p.ReadFrom(buf)
		s := seen{n: n, err: err}
		if cm != nil {
			s.ttl = cm.TTL
		}
		got <- s
	}()
	stampSession(t, context.Background(), stampSpec(t, port, 1), 100*time.Millisecond)
	s := <-got
	if s.err != nil {
		t.Fatal(s.err)
	}
	if s.ttl != 255 || s.n != 44 {
		t.Errorf("received %d octets with TTL %d, want 44 and 255", s.n, s.ttl)
	}
}

// A socket that cannot be opened is a send failure of every packet, with
// nothing sent.
func TestStampASocketThatCannotBeOpenedFailsEveryPacket(t *testing.T) {
	t.Parallel()
	var late atomic.Int64
	spec := stampSpec(t, 862, 3)
	col := newCollector(3, &late)
	now := time.Now()
	// An address that is neither v4 nor v6, which sockaddrFor refuses.
	probeStamp(context.Background(), col, netip.Addr{}, spec, []time.Time{now, now, now}, now.Add(time.Second))
	m := col.finalize(spec, 0, conditions{})
	if m.Sent != 3 || m.Received != 0 || m.Flags&store.FlagSendFailed == 0 || m.SendErr == nil {
		t.Errorf("sent %d received %d flags %d sendErr %v, want three send failures", m.Sent, m.Received, m.Flags, m.SendErr)
	}
}

// One session per interval through the engine's own loop, which the session
// tests above do not run. A loop that starts the session and does not wait for
// the interval's first send time comes round again for the same bucket, and
// again, until that time has passed: a reflector then sees hundreds of sessions
// an interval and the store a row for each.
func TestRunTargetStampIsOneSessionPerInterval(t *testing.T) {
	var packets atomic.Int32
	port := fakeStamp(t, func(_ int, req []byte, _ time.Time) [][]byte {
		packets.Add(1)
		return [][]byte{goodReply(req)}
	})
	spec := burstSpec()
	spec.IntervalS, spec.Pings, spec.TimeoutMS = 1, 2, 300
	spec.ProbeType, spec.Host, spec.Family, spec.ProbePort = "stamp", "127.0.0.1", "v4", port
	e := engineFor(t, loopback, false)
	e.results = make(chan store.Measurement, 64)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.runTarget(ctx, spec)

	seen := map[int64]bool{}
	timeout := time.After(6 * time.Second)
	for len(seen) < 2 {
		select {
		case m := <-e.results:
			if seen[m.TS] {
				t.Fatalf("a second row for the interval at %d: the loop started it twice", m.TS)
			}
			seen[m.TS] = true
			if m.Sent != 2 || m.Received != 2 {
				t.Errorf("row = sent %d received %d, want 2 of 2", m.Sent, m.Received)
			}
		case <-timeout:
			t.Fatalf("%d rows in 6 s, want 2", len(seen))
		}
	}
	// Two finalized intervals, and at most two more that had started by then.
	if n := packets.Load(); n > 8 {
		t.Errorf("the reflector saw %d packets, want 2 an interval", n)
	}
}
