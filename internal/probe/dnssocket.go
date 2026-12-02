package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/timdebruijn/smokeng/internal/probe/timestamp"
)

// udpResult is one UDP exchange's outcome, in the terms the collector records.
type udpResult struct {
	// Sent is true once the request is actually on the wire. A write that fails
	// (EPERM from a firewall, ENOBUFS, EMSGSIZE) leaves it false with TXUser
	// already stamped, so the caller can tell a local send failure — which is
	// ours — from a request that went out and drew no answer, which is the
	// server's. TXUser alone cannot: it is set just before the write.
	Sent bool
	// TXUser is stamped just before the request is handed to the kernel, and is
	// what finalize falls back to when there is no kernel stamp.
	TXUser time.Time
	// TXKernel is zero when the kernel supplied none. finalize validates it
	// against this request's own bounds before believing it.
	TXKernel time.Time
	RX       time.Time
	RXKernel bool
	// Reply is the datagram the accept function took as the answer. Only
	// meaningful with RX set.
	Reply []byte
}

// dnsResult is a DNS query's outcome: the exchange, and its response code.
type dnsResult struct {
	udpResult
	// RCode is the reply's response code (the low four bits of its flags, so
	// without any EDNS extension): 0 is NOERROR. Only meaningful with RX set.
	RCode uint8
}

// dnsRoundTrip sends one DNS query and times the reply. A reply is ours when
// it is long enough to hold the flags and carries the query's id: a connected
// UDP socket bounds who may send to us, not what they may send.
func dnsRoundTrip(ctx context.Context, query []byte, wantID uint16, addr netip.Addr, port int, spec TargetSpec) (dnsResult, error) {
	res, err := udpRoundTrip(ctx, query, func(b []byte) bool {
		return len(b) >= 4 && binary.BigEndian.Uint16(b[:2]) == wantID
	}, addr, port, spec)
	out := dnsResult{udpResult: res}
	if res.Reply != nil {
		out.RCode = res.Reply[3] & 0x0f
	}
	return out, err
}

// udpRoundTrip sends one request on a socket of its own and times the first
// datagram accept takes as the answer, taking kernel timestamps where the
// platform offers them. The dns and ntp probes are its two callers.
//
// This exists instead of the library's Exchange because Exchange owns its
// socket, and a socket we do not own cannot be asked for SO_TIMESTAMPING. What
// that buys is the difference between measuring the network and measuring the
// network plus whatever delayed this goroutine: on Linux a loaded prober
// inflated the userspace-timed p99 by more than an order of magnitude, while
// kernel-stamped probes were unmoved. A resolver's latency is worth knowing to
// the same standard as a ping's.
//
// One socket per request, connected to the server. That means no
// demultiplexing: the socket carries exactly one exchange, so the error queue's
// TX counter is unambiguous and a reply cannot belong to another request. What
// accept checks (the DNS id, the NTP origin timestamp) is still needed, because
// a connected UDP socket bounds who may send to us, not what they may send.
// Anything accept refuses is ignored and the wait goes on until the timeout.
func udpRoundTrip(ctx context.Context, query []byte, accept func(reply []byte) bool, addr netip.Addr, port int, spec TargetSpec) (udpResult, error) {
	var res udpResult

	conn, rc, caps, err := openUDP(addr, port, spec, 0)
	if err != nil {
		return res, err
	}
	defer conn.Close()

	deadline := time.Now().Add(time.Duration(spec.TimeoutMS) * time.Millisecond)
	if err := conn.SetDeadline(deadline); err != nil {
		return res, err
	}
	// Shutdown has to interrupt a query in flight, or stopping the service
	// waits out every outstanding timeout. Winding the deadline back is what
	// unblocks the poller; closing the connection here would race the reader.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-stop:
		}
	}()

	res.TXUser = time.Now()
	if _, err := conn.Write(query); err != nil {
		// Sent stays false: the query never reached the wire, so this is a
		// send failure, not resolver loss.
		return res, fmt.Errorf("udp: send: %w", err)
	}
	res.Sent = true

	buf := make([]byte, 1500)
	oob := make([]byte, 256)
	for {
		n, oobn, rxErr := readMsg(rc, buf, oob)
		if rxErr != nil {
			return res, rxErr
		}
		// A reply for a different request is not ours to time. On a connected
		// socket this is vanishingly unlikely, and checking is cheap.
		if !accept(buf[:n]) {
			continue
		}
		res.RX = time.Now()
		res.Reply = buf[:n]
		if caps.KernelRX {
			if t, ok := timestamp.FromOOB(oob[:oobn]); ok {
				res.RX, res.RXKernel = t, true
			}
		}
		break
	}

	// The transmit stamp lands on the error queue once the packet is actually
	// on the wire, which is certainly true by the time its answer is back.
	if caps.KernelTX {
		_ = rc.Control(func(cfd uintptr) {
			entries, err := timestamp.ReadErrQueue(int(cfd))
			if err != nil {
				return
			}
			for _, e := range entries {
				// One query per socket, so any transmit stamp here is this
				// query's — the counter has nothing to disambiguate against.
				if e.TXStamp != nil {
					res.TXKernel = e.TXStamp.At
				}
			}
		})
	}
	return res, nil
}

// openUDP opens a UDP socket connected to addr:port with kernel timestamping
// enabled, handed to the runtime's poller. ttl is the IP TTL or hop limit of
// what it sends, or 0 to leave the system default. The caller closes the
// returned connection.
//
// Timestamping is enabled before anything is sent, or there is no transmit
// stamp to read back; its counter then starts at 0 for the first send. Off
// Linux caps is empty and the userspace clock is used, flagged as such.
func openUDP(addr netip.Addr, port int, spec TargetSpec, ttl int) (*net.UDPConn, syscall.RawConn, timestamp.Caps, error) {
	// Unmap once, here: a v4 address carried in v6 form must pick AF_INET and
	// IP_TOS, not their v6 counterparts, and deciding that twice from an
	// unmapped and a mapped copy is how the two disagree.
	addr = addr.Unmap()
	domain := unix.AF_INET
	if addr.Is6() {
		domain = unix.AF_INET6
	}
	fd, err := unix.Socket(domain, unix.SOCK_DGRAM, unix.IPPROTO_UDP)
	if err != nil {
		return nil, nil, timestamp.Caps{}, fmt.Errorf("udp: socket: %w", err)
	}
	// From here the fd is owned by this function until it is handed to
	// net.FileConn, which takes a copy of its own.
	closeFD := true
	defer func() {
		if closeFD {
			unix.Close(fd)
		}
	}()

	if spec.DSCP != 0 {
		if err := setDSCP(fd, addr.Is6(), spec.DSCP); err != nil {
			return nil, nil, timestamp.Caps{}, fmt.Errorf("udp: set DSCP: %w", err)
		}
	}
	if ttl != 0 {
		if err := setTTL(fd, addr.Is6(), ttl); err != nil {
			return nil, nil, timestamp.Caps{}, fmt.Errorf("udp: set TTL: %w", err)
		}
	}

	caps := timestamp.EnableKernel(fd)

	sa, err := sockaddrFor(addr, port)
	if err != nil {
		return nil, nil, caps, err
	}
	if err := unix.Connect(fd, sa); err != nil {
		return nil, nil, caps, fmt.Errorf("udp: connect: %w", err)
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, nil, caps, fmt.Errorf("udp: set nonblocking: %w", err)
	}

	// Hand the socket to the runtime's poller rather than blocking an OS
	// thread per query. Twenty queries an interval across a hundred resolvers
	// is two thousand concurrent waits, and pinning a thread to each is a cost
	// the measurement does not need to pay.
	f := os.NewFile(uintptr(fd), "udp-probe")
	conn, err := net.FileConn(f)
	f.Close() // FileConn duplicated it
	closeFD = false
	if err != nil {
		return nil, nil, caps, fmt.Errorf("udp: adopt socket: %w", err)
	}
	uc := conn.(*net.UDPConn)
	rc, err := uc.SyscallConn()
	if err != nil {
		uc.Close()
		return nil, nil, caps, err
	}
	return uc, rc, caps, nil
}

// readMsg performs one recvmsg through the poller, so a wait costs a goroutine
// rather than a thread.
func readMsg(rc syscall.RawConn, buf, oob []byte) (n, oobn int, err error) {
	var innerErr error
	rcErr := rc.Read(func(fd uintptr) bool {
		var rerr error
		n, oobn, _, _, rerr = unix.Recvmsg(int(fd), buf, oob, 0)
		if errors.Is(rerr, unix.EAGAIN) || errors.Is(rerr, unix.EWOULDBLOCK) {
			return false // not ready; the poller parks us until it is
		}
		innerErr = rerr
		return true
	})
	if rcErr != nil {
		return 0, 0, rcErr // deadline or a closed connection
	}
	if innerErr != nil {
		return 0, 0, innerErr
	}
	return n, oobn, nil
}

// sockaddrFor renders an already-unmapped address for the raw socket layer.
func sockaddrFor(addr netip.Addr, port int) (unix.Sockaddr, error) {
	if addr.Is6() {
		return &unix.SockaddrInet6{Port: port, Addr: addr.As16()}, nil
	}
	if !addr.Is4() {
		return nil, fmt.Errorf("udp: %s is neither IPv4 nor IPv6", addr)
	}
	return &unix.SockaddrInet4{Port: port, Addr: addr.As4()}, nil
}
