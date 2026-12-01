package probe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"log"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/timdebruijn/smokeng/internal/store"
)

const (
	// defaultNTPPort is where an NTP server listens unless the target says
	// otherwise.
	defaultNTPPort = 123
	// ntpMinStep is the closest two probes of a target may be. ntpd with
	// `restrict ... limited` discards a packet within two seconds of the
	// previous one.
	ntpMinStep = 2 * time.Second
	// ntpPacketLen is the length of a request and the shortest reply.
	ntpPacketLen = 48
	// ntpEpochOffset is the seconds from 1900-01-01, where NTP time starts, to
	// 1970-01-01.
	ntpEpochOffset = 2208988800
)

// probeNTP times one NTP client request (RFC 5905, mode 3) against the target,
// which is a time server, and records how long the server held it and how far
// its clock is from ours beside the round trip.
//
// The request carries a random nonce in the Transmit Timestamp, not our clock:
// a server echoes it as the Origin Timestamp, which is how the reply is known
// to be ours, and our send time stays local where it cannot be spoofed or leak
// how wrong our clock is. The exchange runs on a socket of its own so the
// kernel can stamp it, as for dns.
//
// What the reply means, in this order: stratum 0 is a Kiss-o'-Death, checked
// before the leap indicator because a kiss packet also has leap 3; leap 3 or
// stratum 16 is a server that says it has no time. Both are loss with a reason,
// as a DNS answer other than NOERROR is. Otherwise it is a sample, and the
// server's two stamps ride on the ping for finalize (see ping.hold).
//
// A RATE is recorded every time and the probe does not back off: backing off
// would hide a limiter that is still limiting.
func probeNTP(ctx context.Context, col *collector, idx int, addr netip.Addr, spec TargetSpec) {
	port := spec.ProbePort
	if port == 0 {
		port = defaultNTPPort
	}
	server := net.JoinHostPort(addr.String(), strconv.Itoa(port))

	req := make([]byte, ntpPacketLen)
	req[0] = 0x23 // leap 0, version 4, mode 3 (client)
	nonce := req[40:48]
	if _, err := rand.Read(nonce); err != nil {
		// Nothing was asked of the server, so it is not what failed.
		col.markSendFailed(idx, store.SendReasonSocket)
		log.Printf("probe: %s: ntp nonce: %v", spec.label(), err)
		return
	}

	res, err := udpRoundTrip(ctx, req, func(b []byte) bool {
		// Ours: a server reply (mode 4) whose Origin Timestamp is our nonce.
		return len(b) >= ntpPacketLen && b[0]&7 == 4 && bytes.Equal(b[24:32], nonce)
	}, addr, port, spec)
	if !res.Sent {
		col.markSendFailed(idx, sendReasonFor(err))
		if idx == 0 {
			log.Printf("probe: %s (%s): ntp request to %s never sent: %v",
				spec.label(), spec.Host, server, err)
		}
		return
	}
	col.markSent(idx, 0, res.TXUser)
	if err != nil {
		col.onProbeError(idx, connError(ctx, err))
		return
	}

	r := res.Reply
	switch leap, stratum := r[0]>>6, r[1]; {
	case stratum == 0:
		code := string(bytes.TrimRight(r[12:16], "\x00"))
		detail := store.ProbeNTPKiss
		switch code {
		case "RATE":
			detail = store.ProbeNTPRate
		case "DENY":
			detail = store.ProbeNTPDeny
		case "RSTR":
			detail = store.ProbeNTPRestricted
		}
		col.onProbeError(idx, store.ProbeError(store.ProbeErrNTP, detail))
		if idx == 0 {
			log.Printf("probe: %s (%s): ntp server %s sent kiss code %q; counted as loss",
				spec.label(), spec.Host, server, code)
		}
		return
	case leap == 3 || stratum >= 16:
		col.onProbeError(idx, store.ProbeError(store.ProbeErrNTP, store.ProbeNTPUnsynchronised))
		if idx == 0 {
			log.Printf("probe: %s (%s): ntp server %s is unsynchronised; counted as loss",
				spec.label(), spec.Host, server)
		}
		return
	}

	if !res.TXKernel.IsZero() {
		col.onTXKernel(idx, res.TXKernel)
	}
	// The server's stamps before the reply itself, as the http phases go in
	// before theirs: a bucket finalized between the two calls must not hold a
	// sample whose hold time it never got, or that one sample would stay
	// uncorrected among corrected ones.
	col.onNTP(idx, binary.BigEndian.Uint64(r[32:40]), binary.BigEndian.Uint64(r[40:48]))
	col.onRX(idx, res.RX, res.RXKernel)
}

// ntpDuration is the signed difference between two 32.32 fixed-point values.
// Subtracting before converting keeps it right across the rollover of the
// seconds field in 2036.
func ntpDuration(d int64) time.Duration {
	return time.Duration(d>>32)*time.Second + time.Duration((uint64(d)&0xffffffff)*1e9>>32)
}

// ntpTime is an NTP timestamp as a wall-clock time. The seconds field counts
// from 1900 and wraps in 2036: a clear top bit is read as after the wrap, which
// is right until 2104.
func ntpTime(ts uint64) time.Time {
	sec := int64(ts >> 32)
	if sec&0x80000000 == 0 {
		sec += 1 << 32
	}
	return time.Unix(sec-ntpEpochOffset, 0).Add(time.Duration((ts & 0xffffffff) * 1e9 >> 32))
}
