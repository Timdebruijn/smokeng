package probe

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/timdebruijn/smokeng/internal/store"
)

// A stop that lands after an interval's probes were sent finishes that interval
// instead of flagging it cut short, as long as the rest fits in drainMax; when it
// does not, the interval is cut short as before. Without the first half every
// restart flags every burst series, though all its probes had answered.
func TestStopFinishesAnIntervalThatFits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		drain   time.Duration
		wantCut bool
	}{
		{"fits", 30 * time.Second, false},
		{"does not fit", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := drainMax
			drainMax = tc.drain
			t.Cleanup(func() { drainMax = old })

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Skipf("no loopback listener: %v", err)
			}
			t.Cleanup(func() { ln.Close() })
			accepted := make(chan struct{}, 1)
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					c.Close()
					select {
					case accepted <- struct{}{}:
					default:
					}
				}
			}()
			spec := burstSpec()
			spec.IntervalS, spec.Pings, spec.TimeoutMS = 3, 1, 500
			spec.ProbeType, spec.Host, spec.Family = "tcp", "127.0.0.1", "v4"
			spec.ProbePort = ln.Addr().(*net.TCPAddr).Port

			e := engineFor(t, loopback, false)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { e.runTarget(ctx, spec); e.targetWG.Wait(); close(done) }()

			select {
			case <-accepted:
			case <-time.After(10 * time.Second):
				cancel()
				t.Fatal("the probe never reached the listener")
			}
			cancel() // the stop: well before finalizeAt, the bucket end plus the timeout
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("runTarget did not return after the stop")
			}
			var m store.Measurement
			select {
			case m = <-e.results:
			default:
				t.Fatal("no row was emitted for the stopped interval")
			}
			if cut := m.Flags&store.FlagTruncated != 0; cut != tc.wantCut {
				t.Errorf("cut short = %v, want %v (flags 0x%x)", cut, tc.wantCut, m.Flags)
			}
			if !tc.wantCut && (m.Sent != 1 || m.Received != 1) {
				t.Errorf("got %d/%d, want the one probe counted and answered", m.Received, m.Sent)
			}
		})
	}
}
