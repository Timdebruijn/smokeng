//go:build linux

package probe

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/timdebruijn/smokeng/internal/probe/timestamp"
	"github.com/timdebruijn/smokeng/internal/store"
)

// A stamp interval is kernel-stamped on both sides, as a dns one is: transmit
// stamps read from the error queue and attributed to their packets by counter,
// receive stamps from the replies. A userspace flag here means one of the two
// silently stopped working, or a transmit stamp landed on the wrong packet and
// finalize had to throw it out.
//
// Where the kernel declines to stamp a UDP socket this skips, with the reason,
// as the dns test does. Linux gates receive stamping behind a static key that
// is cold until something has asked for stamps, so the first packets after a
// quiet spell can arrive unstamped; the interval is retried a few times, spaced
// out, and only an interval that never comes clean fails.
func TestStampUsesKernelTimestamps(t *testing.T) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, unix.IPPROTO_UDP)
	if err != nil {
		t.Skipf("no UDP socket: %v", err)
	}
	caps := timestamp.EnableKernel(fd)
	unix.Close(fd)
	if !caps.KernelRX || !caps.KernelTX {
		t.Skipf("this kernel does not stamp UDP sockets (%+v); the flagged userspace fallback is in use", caps)
	}

	port := fakeStamp(t, func(_ int, req []byte, _ time.Time) [][]byte { return [][]byte{goodReply(req)} })
	const n = 6
	spec := stampSpec(t, port, n)
	var last string
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		col, _, _ := stampSession(t, context.Background(), spec, 500*time.Millisecond)
		// The stamps as the collector holds them, before finalize judges them:
		// one per packet, in the order the packets were sent, each inside its
		// own packet's send and reply.
		stampedRight := true
		for i, p := range col.pings {
			if p.txKern.IsZero() || p.txKern.Before(p.txUser) || p.txKern.After(p.rx) ||
				(i > 0 && p.txKern.Before(col.pings[i-1].txKern)) {
				stampedRight = false
			}
		}
		m := col.finalize(spec, 0, conditions{})
		switch {
		case len(m.Samples) != n:
			t.Fatalf("got %d samples of %d packets", len(m.Samples), n)
		case m.Flags != 0:
			last = fmt.Sprintf("flags %#b (see store.Flag*)", m.Flags)
		case !stampedRight:
			last = "a transmit stamp is missing or on the wrong packet"
		default:
			return
		}
	}
	t.Fatalf("no interval of five was kernel-stamped on both sides; last: %s", last)
}

// Nothing listening on Linux loopback: every packet draws an ICMP port
// unreachable (loopback is exempt from the kernel's rate limit on those), and
// the report is attributed to every packet sent so far that has no reply, so
// every one of them carries the refusal and none is a send failure. This runs
// against the kernel's own error reporting, so it is the check on how a read
// and a write each surface it.
func TestStampEveryPacketIsRefusedOnLinuxLoopback(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	const n = 5
	spec := stampSpec(t, port, n)
	col, _, _ := stampSession(t, context.Background(), spec, 500*time.Millisecond)
	want := store.ProbeError(store.ProbeErrConn, store.ProbeConnRefused)
	for i, p := range col.pings {
		if !p.sent || p.sendFailed {
			t.Errorf("packet %d: sent %v sendFailed %v, want sent and not failed", i, p.sent, p.sendFailed)
		}
		if p.probeErr != want {
			t.Errorf("packet %d: probeErr = %#x, want refused (%#x)", i, p.probeErr, want)
		}
	}
	if m := col.finalize(spec, 0, conditions{}); m.Sent != n || m.Received != 0 || m.Flags&store.FlagSendFailed != 0 {
		t.Errorf("sent %d received %d flags %d, want %d lost and no send failure", m.Sent, m.Received, m.Flags, n)
	}
}
