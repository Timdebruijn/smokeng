package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/timdebruijn/smokeng/internal/probe/timestamp"
)

const (
	// defaultStampPort is where a STAMP reflector listens unless the target
	// says otherwise (RFC 8762 section 4.1).
	defaultStampPort = 862
	// stampPacketLen is the length of a test packet in unauthenticated mode,
	// and of a reply from a STAMP reflector.
	stampPacketLen = 44
	// stampMinReply is the shortest reply taken: the 36 octets that end with
	// the Session-Sender Timestamp, the last field read here. A TWAMP Light
	// reflector (RFC 5357 appendix I, RFC 8762 section 4.6) sends 41, which end
	// with the Session-Sender TTL, and a STAMP one 44. Nokia's twampy, written
	// to validate router reflectors, sends 38 unless told to pad: it leaves out
	// the Session-Sender TTL, which is not read here, and its own sender takes
	// 36. Asking for 41 made every one of its replies loss without a reason.
	stampMinReply = 36
	// stampTTL is the IP TTL, or hop limit, of the packets sent. RFC 5357
	// sections 4.2 and 4.2.1 speak of the 255 a Session-Sender sets; the
	// reflector copies what arrives into its reply, which is how a sender can
	// count the hops on the way out.
	stampTTL = 255
	// stampPTPFlag is the Z bit of a reply's Error Estimate, in its first
	// octet: set when the reflector stamped in the PTPv2 truncated format.
	stampPTPFlag = 0x40
)

// stampPacket is a test packet of RFC 8762 figure 2: the sequence number, the
// timestamp (as it is also matched against in the reply), an Error Estimate
// and zeros. The Error Estimate is 0x0001: S=0, Z=0 (NTP format), scale 0,
// multiplier 1. The multiplier must not be 0, because a receiver following
// RFC 4656 section 4.1.2 discards such a packet.
func stampPacket(seq uint32, ts uint64) [stampPacketLen]byte {
	var b [stampPacketLen]byte
	binary.BigEndian.PutUint32(b[0:4], seq)
	binary.BigEndian.PutUint64(b[4:12], ts)
	binary.BigEndian.PutUint16(b[12:14], 0x0001)
	return b
}

// ntpFromTime is a wall-clock time as a 32.32 NTP timestamp.
func ntpFromTime(t time.Time) uint64 {
	sec := uint64(t.Unix()+ntpEpochOffset) & 0xffffffff
	return sec<<32 | uint64(t.Nanosecond())<<32/1e9
}

// stampReply is the part of a reflector's reply (RFC 8762 figure 5) that is
// used. Its own Sequence Number, Error Estimate scale and the Session-Sender
// TTL are not.
type stampReply struct {
	// senderSeq and senderTS are the Session-Sender Sequence Number and
	// Timestamp: which of our packets this answers, and what it carried.
	senderSeq uint32
	senderTS  uint64
	// t2 and t3 are when the reflector received our packet and when it sent
	// this reply, raw, in the format ptp says.
	t2, t3 uint64
	// ptp is the reply's Z bit: t2 and t3 are PTPv2 truncated stamps (32 bits
	// of seconds, 32 bits of nanoseconds) and not NTP 32.32.
	ptp bool
}

// parseStampReply reads a reply, or says it is too short to be one.
func parseStampReply(b []byte) (stampReply, bool) {
	if len(b) < stampMinReply {
		return stampReply{}, false
	}
	return stampReply{
		senderSeq: binary.BigEndian.Uint32(b[24:28]),
		senderTS:  binary.BigEndian.Uint64(b[28:36]),
		t2:        binary.BigEndian.Uint64(b[16:24]),
		t3:        binary.BigEndian.Uint64(b[4:12]),
		ptp:       b[12]&stampPTPFlag != 0,
	}, true
}

// hold is how long the reflector held the packet, T3 - T2, taken in the
// reply's own format: the two stamps are the reflector's own clock, so the
// difference is a duration whatever that clock says. A negative value says the
// figure is not usable, as ping.hold does: T3 before T2, a stamp of zero (a
// reflector that stamped nothing), or a PTP nanoseconds field that is not a
// fraction of a second. Two equal stamps give a hold of zero here; what an
// interval of nothing but zeros means is finalize's to decide.
func (r stampReply) hold() time.Duration {
	if r.t2 == 0 || r.t3 == 0 {
		return -1
	}
	if !r.ptp {
		return ntpDuration(int64(r.t3 - r.t2))
	}
	ns2, ns3 := uint32(r.t2), uint32(r.t3)
	if ns2 >= 1e9 || ns3 >= 1e9 {
		return -1
	}
	// The seconds are subtracted as 32-bit values so that a rollover between
	// the two stamps still gives the small difference it is.
	secs := int32(uint32(r.t3>>32) - uint32(r.t2>>32))
	return time.Duration(secs)*time.Second + time.Duration(int64(ns3)-int64(ns2))
}

// stampWrite sends one packet. It is conn.Write, and a variable only so that a
// test can make a write fail the way a pending ICMP error does, which on a
// real socket depends on the read loop not having been there first.
var stampWrite = func(c *net.UDPConn, b []byte) (int, error) { return c.Write(b) }

// stampSlot is what the session knows of one packet of the interval.
type stampSlot struct {
	// ts is the timestamp this packet carries, which its reply has to repeat.
	ts uint64
	// armed is set before the write, so that a reply, or a refusal, that
	// overtakes the return of the write call is still taken for this packet,
	// and cleared again if the write fails: a reply for a packet that never
	// left is not one.
	armed bool
	// answered is set by the first accepted reply; a second is ignored.
	answered bool
}

// probeStamp runs one STAMP session (RFC 8762, unauthenticated mode, Session-
// Sender only) for the whole interval: packet i goes out at times[i], and what
// comes back is read until deadline, when the bucket is about to finalize.
//
// Like irtt this is a session, started once per interval, and not N
// independent probes; unlike irtt the engine's own schedule paces it, so
// probe_mode and burst_gap_ms mean what they do for icmp. One socket carries
// all of it, connected to the reflector: one 5-tuple per interval, with a new
// source port the next. A socket per packet would be N sessions to a reflector
// that keeps state per session, and a router keeps that state in a table with
// limits.
//
// What it times is the round trip minus the time the reflector held the packet
// (T3 - T2), which is the reason to use a reflector over ICMP: a router answers
// echo requests on its control plane, and this takes that out. The hold goes to
// the collector per packet, before the reply itself, and finalize decides
// whether it is believed (all or nothing for the interval, see ping.hold). No
// clock offset and no jitter per direction come out of the reflector's stamps:
// its wall clock is not ours and often not synchronised to anything.
//
// Kernel stamps are used as for dns: receive stamps arrive with each reply,
// transmit stamps are read from the error queue and belong to a packet by their
// counter, which counts the writes that succeeded on this socket, so it is the
// position of the packet among those.
//
// A reply is ours when it is at least 36 octets, answers a sequence number sent
// in this interval that has no reply yet, and repeats the timestamp that packet
// carried. Anything else is ignored. A connected socket bounds who may write
// to us, not what they write.
//
// What the socket reports: on a connected UDP socket an ICMP port unreachable
// comes back as ECONNREFUSED, once, from the next read or the next write. It
// does not say which packet drew it. On a read it is recorded as the probe
// error of every packet sent so far that has no reply yet (one still being
// written included: on loopback the report can be read before the write call
// returns), and the session goes on; any other error a read returns is taken
// the same way, with its own reason, because stopping there would turn the
// replies still to come into loss. On a write Linux returns that pending error
// and does NOT send the datagram, so the error belongs to earlier packets and not to the one being
// written: those are recorded as for a read, and this packet is written again,
// which is the only way it is ever sent. Each such error is one pending report
// about a packet already sent, so there are at most i of them before packet i
// goes out. Any other write error is a send failure of that packet, with its
// reason, and a refusal that is still there on the last attempt is one too
// (refused). A reply that arrives for a packet recorded as refused counts: the
// error is read only for a packet without a reply.
//
// Whether a write that fails has used up a transmit stamp counter value is not
// knowable (compare conn.send). After the first failed write on this socket
// the later packets are therefore not matched to kernel transmit stamps, and
// finalize uses their userspace stamp, flagged.
//
// It returns at deadline, or at once when ctx is done, and by then the reader
// is finished and the socket closed, because finalize waits for it.
func probeStamp(ctx context.Context, col *collector, addr netip.Addr, spec TargetSpec, times []time.Time, deadline time.Time) {
	port := spec.ProbePort
	if port == 0 {
		port = defaultStampPort
	}
	server := net.JoinHostPort(addr.String(), strconv.Itoa(port))
	n := len(times)

	conn, rc, caps, err := openUDP(addr, port, spec, stampTTL)
	if err == nil {
		// A write that cannot finish by the deadline is not worth waiting for,
		// and the read deadline is what ends the session.
		err = errors.Join(conn.SetReadDeadline(deadline), conn.SetWriteDeadline(deadline))
		if err != nil {
			conn.Close()
		}
	}
	if err != nil {
		// Not one packet reached the wire: a send failure of each, ours and
		// not the reflector's.
		for i := range n {
			col.markSendFailed(i, sendReasonFor(err))
		}
		log.Printf("probe: %s (%s): stamp session to %s never opened: %v; recorded as a send failure",
			spec.label(), spec.Host, server, err)
		return
	}
	defer conn.Close()

	var mu sync.Mutex // guards slots, and is taken before the collector's lock
	slots := make([]stampSlot, n)

	// refuse records the socket's report against the packets it may be about.
	refuse := func(err error) {
		code := connError(ctx, err)
		mu.Lock()
		defer mu.Unlock()
		for i := range slots {
			if slots[i].armed && !slots[i].answered {
				col.onProbeError(i, code)
			}
		}
	}

	readDone := make(chan struct{})
	// A panic in the reader is carried to this goroutine, which the engine
	// recovers; on its own goroutine it would end the process.
	var readPanic any
	go func() {
		defer close(readDone)
		defer func() { readPanic = recover() }()
		buf := make([]byte, 1500)
		oob := make([]byte, 256)
		reports := 0
		for {
			nn, oobn, err := readMsg(rc, buf, oob)
			if err != nil {
				if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, net.ErrClosed) {
					return
				}
				// Anything else is a report from the socket about a packet
				// already sent, whichever ICMP error it came from, and not a
				// reason to stop reading: the replies still to come would be
				// loss made here. Each packet can draw one, so more than that
				// is a socket that will not read, and the loop ends.
				refuse(err)
				if reports++; reports > n {
					log.Printf("probe: %s (%s): stamp read from %s: %v; no later reply of this interval is seen",
						spec.label(), spec.Host, server, err)
					return
				}
				continue
			}
			rx := time.Now()
			r, ok := parseStampReply(buf[:nn])
			if !ok {
				continue
			}
			mu.Lock()
			if r.senderSeq >= uint32(n) {
				mu.Unlock()
				continue
			}
			idx := int(r.senderSeq)
			if s := &slots[idx]; !s.armed || s.answered || s.ts != r.senderTS {
				mu.Unlock()
				continue
			}
			slots[idx].answered = true
			mu.Unlock()

			rxKernel := false
			if caps.KernelRX {
				if t, ok := timestamp.FromOOB(oob[:oobn]); ok {
					rx, rxKernel = t, true
				}
			}
			// The hold before the reply itself, as in probeNTP.
			col.onHold(idx, r.hold())
			col.onRX(idx, rx, rxKernel)
		}
	}()

	// Transmit stamps by counter, and which packet each counter value was.
	stamps := map[uint32]time.Time{}
	var counterIdx []int
	desync := false
	drain := func() {
		if !caps.KernelTX {
			return
		}
		_ = rc.Control(func(fd uintptr) {
			entries, err := timestamp.ReadErrQueue(int(fd))
			if err != nil {
				return
			}
			for _, e := range entries {
				if e.TXStamp != nil {
					stamps[e.TXStamp.Counter] = e.TXStamp.At
				}
			}
		})
	}

	sendLogged := false
	for i, at := range times {
		if !sleepUntil(ctx, at) {
			break
		}
		var txUser time.Time
		var werr error
		for try := 0; ; try++ {
			txUser = time.Now()
			ts := ntpFromTime(txUser)
			pkt := stampPacket(uint32(i), ts)
			mu.Lock()
			slots[i].ts, slots[i].armed = ts, true
			mu.Unlock()
			if _, werr = stampWrite(conn, pkt[:]); werr == nil {
				break
			}
			mu.Lock()
			slots[i].armed = false
			mu.Unlock()
			desync = true
			if !errors.Is(werr, syscall.ECONNREFUSED) || try >= i {
				break
			}
			refuse(werr)
		}
		if werr != nil {
			col.markSendFailed(i, sendReasonFor(werr))
			if !sendLogged {
				log.Printf("probe: %s (%s): stamp send to %s: %v", spec.label(), spec.Host, server, werr)
				sendLogged = true
			}
			continue
		}
		col.markSent(i, uint16(i), txUser)
		if !desync {
			counterIdx = append(counterIdx, i)
		}
		drain()
	}

	// Wait out the interval, then stop the reader: the read deadline is wound
	// back to now, which unblocks it whether the deadline or a cancellation
	// ended the wait.
	sleepUntil(ctx, deadline)
	_ = conn.SetReadDeadline(time.Now())
	<-readDone
	if readPanic != nil {
		panic(readPanic)
	}
	drain()
	for counter, at := range stamps {
		if int(counter) < len(counterIdx) {
			col.onTXKernel(counterIdx[counter], at)
		}
	}
}
