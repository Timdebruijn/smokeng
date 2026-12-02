package probe

import (
	"bytes"
	"encoding/binary"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/timdebruijn/smokeng/internal/store"
)

// fakeQUIC is a UDP socket on loopback that answers each datagram with every
// packet handler returns, in order (none for silence).
func fakeQUIC(t *testing.T, handler func(req []byte) [][]byte) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		for {
			buf := make([]byte, 2000)
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			for _, r := range handler(buf[:n]) {
				_, _ = pc.WriteTo(r, from)
			}
		}
	}()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// vn is a well-formed Version Negotiation reply to req, as a server builds it:
// the IDs swapped, then the versions it speaks.
func vn(req []byte, versions ...uint32) []byte {
	dcid, scid := req[6:14], req[15:23]
	r := []byte{0x80 | 0x2a, 0, 0, 0, 0, 8}
	r = append(r, scid...)
	r = append(r, 8)
	r = append(r, dcid...)
	for _, v := range versions {
		r = binary.BigEndian.AppendUint32(r, v)
	}
	return r
}

func quicSpec(t *testing.T, port int) TargetSpec {
	t.Helper()
	return userspaceSpec(t, "quic", port)
}

func TestQUICPacket(t *testing.T) {
	a, va, _, _, err := quicPacket()
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, _, _ := quicPacket()
	if len(a) != 1200 || a[0] != 0xc0 || a[5] != 8 || a[14] != 8 {
		t.Fatalf("packet len %d, first %#x, ID lengths %d and %d", len(a), a[0], a[5], a[14])
	}
	if !bytes.Equal(a[1:5], va[:]) {
		t.Errorf("version field %x, want %x", a[1:5], va)
	}
	for i, o := range va {
		if o&0x0f != 0x0a {
			t.Errorf("version octet %d = %#x, want low nibble a", i, o)
		}
	}
	if binary.BigEndian.Uint32(va[:]) == 0 {
		t.Error("version is 0")
	}
	// The IDs are 128 random bits. The version has 16, so two versions alike
	// is one run in 65536 and not a fault: it is not compared.
	if bytes.Equal(a[6:23], b[6:23]) {
		t.Error("two packets carry the same connection IDs: they must be fresh for each")
	}
	if !bytes.Equal(a[23:], make([]byte, 1200-23)) {
		t.Error("padding is not zeros")
	}
}

func TestQUICAcceptsVersionNegotiation(t *testing.T) {
	for _, vs := range [][]uint32{{1}, {1, 0x6b3343cf, 0xff00001d}} {
		port := fakeQUIC(t, func(req []byte) [][]byte { return [][]byte{vn(req, vs...)} })
		m := ntpInterval(t, quicSpec(t, port))
		if m.Sent != 1 || m.Received != 1 || len(m.Samples) != 1 || m.ProbeErr != nil {
			t.Errorf("%d versions: sent %d received %d samples %d probeErr %v, want one clean sample",
				len(vs), m.Sent, m.Received, len(m.Samples), m.ProbeErr)
		}
	}
}

// Each bad reply is ignored and the probe waits out its timeout.
func TestQUICIgnoresRepliesThatAreNotOurs(t *testing.T) {
	for name, mangle := range map[string]func(req, r []byte) []byte{
		"version not 0": func(_, r []byte) []byte { r[4] = 1; return r },
		"IDs not swapped": func(req, _ []byte) []byte {
			return slices.Concat([]byte{0x80, 0, 0, 0, 0, 8}, req[6:14], []byte{8}, req[15:23], []byte{0, 0, 0, 1})
		},
		"wrong ID":             func(_, r []byte) []byte { r[6] ^= 0xff; return r },
		"short header":         func(_, r []byte) []byte { r[0] = 0x2a; return r },
		"too short":            func(_, r []byte) []byte { return r[:6] },
		"empty version list":   func(req, _ []byte) []byte { return vn(req) },
		"list not multiple 4":  func(req, _ []byte) []byte { return append(vn(req, 1), 0) },
		"list has our version": func(req, _ []byte) []byte { return vn(req, 1, binary.BigEndian.Uint32(req[1:5])) },
	} {
		t.Run(name, func(t *testing.T) {
			port := fakeQUIC(t, func(req []byte) [][]byte { return [][]byte{mangle(req, vn(req, 1))} })
			spec := quicSpec(t, port)
			spec.TimeoutMS = 300
			m := ntpInterval(t, spec)
			if m.Sent != 1 || m.Received != 0 {
				t.Fatalf("got %d sent %d received, want one lost", m.Sent, m.Received)
			}
			wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnTimeout))
		})
	}
}

func TestQUICBadReplyThenGoodGivesASample(t *testing.T) {
	port := fakeQUIC(t, func(req []byte) [][]byte {
		bad := vn(req, 1)
		bad[4] = 1
		return [][]byte{bad, vn(req, 1)}
	})
	m := ntpInterval(t, quicSpec(t, port))
	if m.Received != 1 || len(m.Samples) != 1 || m.ProbeErr != nil {
		t.Fatalf("received %d samples %d probeErr %v, want one clean sample", m.Received, len(m.Samples), m.ProbeErr)
	}
}

func TestQUICNoReplyIsLossByTimeout(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	port := fakeQUIC(t, func(req []byte) [][]byte {
		mu.Lock()
		sizes = append(sizes, len(req))
		mu.Unlock()
		return nil
	})
	spec := quicSpec(t, port)
	spec.TimeoutMS = 300
	m := ntpInterval(t, spec)
	if m.Sent != 1 || m.Received != 0 || m.Flags&store.FlagSendFailed != 0 {
		t.Fatalf("got %d sent %d received flags %d, want one lost", m.Sent, m.Received, m.Flags)
	}
	wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnTimeout))
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sizes, []int{1200}) {
		t.Errorf("datagram sizes seen = %v, want [1200]", sizes)
	}
}

// Nothing listening: the ICMP port unreachable comes back to the connected
// socket. The packet went out, so it is loss, not a send failure.
func TestQUICNothingListeningIsLossNotASendFailure(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	m := ntpInterval(t, quicSpec(t, port))
	if m.Sent != 1 || m.Received != 0 {
		t.Fatalf("got %d sent %d received, want one lost", m.Sent, m.Received)
	}
	if m.Flags&store.FlagSendFailed != 0 {
		t.Fatal("a packet that went out was recorded as a send failure")
	}
	wantProbeErr(t, m.ProbeErr, store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused))
}

func TestQUICLossMaskRecordsPositions(t *testing.T) {
	spec := maskSpec(8)
	spec.ProbeType = "quic"
	m := maskCollector(8, 1, 5).finalize(spec, 100, conditions{})
	if _, at := lostPositions(t, m); !slices.Equal(at, []int{1, 5}) {
		t.Errorf("lost = %v, want [1 5]", at)
	}
}

// The accept function's own bounds, without a socket: each case is a reply to
// one packet, and only the first two are Version Negotiation for it.
func TestQUICVersionNegotiationBounds(t *testing.T) {
	req, version, dcid, scid, err := quicPacket()
	if err != nil {
		t.Fatal(err)
	}
	ours := binary.BigEndian.Uint32(version[:])
	good := vn(req, 1)
	with := func(f func(r []byte) []byte) []byte { return f(slices.Clone(good)) }
	for name, c := range map[string]struct {
		reply []byte
		want  bool
	}{
		"well formed":                  {good, true},
		"unused first-octet bits set":  {with(func(r []byte) []byte { r[0] = 0xff; return r }), true},
		"only the form bit":            {with(func(r []byte) []byte { r[0] = 0x80; return r }), true},
		"second ID wrong":              {with(func(r []byte) []byte { r[15] ^= 0xff; return r }), false},
		"first ID length 0":            {slices.Concat([]byte{0x80, 0, 0, 0, 0, 0, 8}, dcid, []byte{0, 0, 0, 1}), false},
		"first ID length 7":            {with(func(r []byte) []byte { r[5] = 7; return r }), false},
		"first ID length 9":            {with(func(r []byte) []byte { r[5] = 9; return r }), false},
		"second ID length 9":           {with(func(r []byte) []byte { r[14] = 9; return r }), false},
		"cut inside the first ID":      {good[:10], false},
		"cut inside the second ID":     {good[:20], false},
		"cut before the version list":  {good[:23], false},
		"our version alone":            {vn(req, ours), false},
		"our version first of several": {vn(req, ours, 1, 2), false},
		"our version in the middle":    {vn(req, 1, ours, 2), false},
		"empty":                        {nil, false},
	} {
		if got := quicIsVersionNegotiation(c.reply, version, dcid, scid); got != c.want {
			t.Errorf("%s: accepted = %v, want %v", name, got, c.want)
		}
	}
}
