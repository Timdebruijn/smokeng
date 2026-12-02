//go:build linux

package probe

import (
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/timdebruijn/smokeng/internal/probe/timestamp"
)

// A quic interval is kernel-stamped on both sides, as a dns one is. A userspace
// flag here means a stamp silently stopped working. Where the kernel declines
// to stamp a UDP socket this skips; the first packets after a quiet spell can
// arrive unstamped (a cold static key), so the interval is retried a few times
// and only one that never comes clean fails.
func TestQUICUsesKernelTimestamps(t *testing.T) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, unix.IPPROTO_UDP)
	if err != nil {
		t.Skipf("no UDP socket: %v", err)
	}
	caps := timestamp.EnableKernel(fd)
	unix.Close(fd)
	if !caps.KernelRX || !caps.KernelTX {
		t.Skipf("this kernel does not stamp UDP sockets (%+v); the flagged userspace fallback is in use", caps)
	}
	port := fakeQUIC(t, func(req []byte) [][]byte { return [][]byte{vn(req, 1)} })
	var last string
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		m := ntpInterval(t, quicSpec(t, port))
		switch {
		case len(m.Samples) != 1:
			t.Fatalf("got %d samples, want 1", len(m.Samples))
		case m.Flags != 0:
			last = fmt.Sprintf("flags %#b (see store.Flag*)", m.Flags)
		default:
			return
		}
	}
	t.Fatalf("no interval was kernel-stamped on both sides; last: %s", last)
}
