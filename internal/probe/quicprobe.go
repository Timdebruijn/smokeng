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

	"github.com/timdebruijn/smokeng/internal/store"
)

const (
	// defaultQUICPort is where a QUIC server listens unless the target says
	// otherwise.
	defaultQUICPort = 443
	// quicPacketLen is the size of the probe. RFC 9000 section 5.2.2: a server
	// must drop a smaller packet of a version it does not support, so a smaller
	// probe is never answered.
	quicPacketLen = 1200
	// quicCIDLen is the length of both connection IDs we send.
	quicCIDLen = 8
)

// quicPacket builds one probe: a long-header packet (RFC 8999 section 5.1)
// of a version nobody speaks, padded to 1200 octets. The version has the
// reserved pattern 0x?a?a?a?a (RFC 9000 section 15), so no real version can
// match it. A server should then answer with Version Negotiation (section
// 5.2.2: SHOULD, and it MAY limit how many it sends), so one that does not, or
// that limits them, reads as loss here. The IDs and the version are fresh for
// every probe.
func quicPacket() (pkt []byte, version [4]byte, dcid, scid []byte, err error) {
	var rnd [4 + 2*quicCIDLen]byte
	if _, err = rand.Read(rnd[:]); err != nil {
		return
	}
	for i := range version {
		version[i] = rnd[i]&0xf0 | 0x0a
	}
	pkt = make([]byte, quicPacketLen)
	pkt[0] = 0xc0
	copy(pkt[1:5], version[:])
	pkt[5] = quicCIDLen
	dcid = pkt[6 : 6+quicCIDLen]
	copy(dcid, rnd[4:4+quicCIDLen])
	pkt[6+quicCIDLen] = quicCIDLen
	scid = pkt[7+quicCIDLen : 7+2*quicCIDLen]
	copy(scid, rnd[4+quicCIDLen:])
	return
}

// quicIsVersionNegotiation reports whether reply answers a probe with these
// IDs and version: a Version Negotiation packet (RFC 9000 section 17.2.1)
// whose connection IDs are ours swapped (RFC 8999 section 6), carrying a
// non-empty list of 4-octet versions that does not contain the one we sent
// (RFC 9000 section 6.2: a client must discard one that does). A connected
// socket bounds who may write to us, not what they write, so anything else is
// ignored.
func quicIsVersionNegotiation(reply []byte, version [4]byte, dcid, scid []byte) bool {
	// Flags, version, then two length-prefixed IDs.
	if len(reply) < 7 || reply[0]&0x80 == 0 || binary.BigEndian.Uint32(reply[1:5]) != 0 {
		return false
	}
	rest := reply[5:]
	// What the server calls the Destination is our Source, and the reverse.
	for _, want := range [][]byte{scid, dcid} {
		if len(rest) == 0 || int(rest[0]) != len(want) || len(rest) < 1+len(want) ||
			!bytes.Equal(rest[1:1+len(want)], want) {
			return false
		}
		rest = rest[1+len(want):]
	}
	if len(rest) == 0 || len(rest)%4 != 0 {
		return false
	}
	for ; len(rest) > 0; rest = rest[4:] {
		if bytes.Equal(rest[:4], version[:]) {
			return false
		}
	}
	return true
}

// probeQUIC times one QUIC Version Negotiation round trip (RFC 9000 section 6)
// against the target: a 1200-octet long-header packet of a version no one
// speaks, which a QUIC server should answer without a handshake or any cryptography.
// The sample is that round trip, kernel-stamped on a socket of its own as for
// dns and ntp.
//
// It shows that a QUIC stack answers on the port and how long the path takes.
// It does not show that a handshake, the certificate or HTTP/3 works.
//
// No reply within the timeout is loss; an ICMP port unreachable is loss with
// the reason connection refused, as for dns and ntp.
func probeQUIC(ctx context.Context, col *collector, idx int, addr netip.Addr, spec TargetSpec) {
	port := spec.ProbePort
	if port == 0 {
		port = defaultQUICPort
	}
	server := net.JoinHostPort(addr.String(), strconv.Itoa(port))

	pkt, version, dcid, scid, err := quicPacket()
	if err != nil {
		// Nothing was asked of the server, so it is not what failed.
		col.markSendFailed(idx, store.SendReasonSocket)
		log.Printf("probe: %s: quic random: %v", spec.label(), err)
		return
	}

	res, err := udpRoundTrip(ctx, pkt, func(b []byte) bool {
		return quicIsVersionNegotiation(b, version, dcid, scid)
	}, addr, port, spec)
	if !res.Sent {
		col.markSendFailed(idx, sendReasonFor(err))
		if idx == 0 {
			log.Printf("probe: %s (%s): quic packet to %s never sent: %v",
				spec.label(), spec.Host, server, err)
		}
		return
	}
	col.markSent(idx, 0, res.TXUser)
	if err != nil {
		col.onProbeError(idx, connError(ctx, err))
		return
	}
	if !res.TXKernel.IsZero() {
		col.onTXKernel(idx, res.TXKernel)
	}
	col.onRX(idx, res.RX, res.RXKernel)
}
