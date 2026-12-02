// Package store persists targets and measurements (DESIGN.md §3, §6).
package store

import (
	"context"

	"github.com/timdebruijn/smokeng/internal/series"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/report"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// Measurement is one finalized interval for one (target, agent, family) series.
type Measurement struct {
	TargetID int64
	AgentID  int64
	// Family is the address family the interval was measured over; with the
	// target and agent it names the series.
	Family tree.Family
	TS     int64 // interval start, unix seconds, UTC-aligned
	// Sent counts probes attempted, including any the local stack refused to
	// transmit, so loss is measured against what was asked for.
	Sent     int
	Received int      // invariant: equals len(Samples); the blob is authoritative
	Flags    uint8    // measurement-quality flags, see below
	Samples  []uint32 // RTTs in µs, sorted ascending
	// ICMPErr is the ICMP type and code most often reported in this interval
	// (see ICMPError), or nil when no ping drew an error.
	ICMPErr *uint16
	// SendErr is why the local side could not put probes on the wire this
	// interval — the most frequent reason, as ICMPErr is — or nil when nothing
	// failed to send.
	//
	// FlagSendFailed says that it happened; without this, nothing said why, and
	// the difference between the far end refusing the packets and this host
	// never getting them out is the difference between a network fault and a
	// bug here. That question came up on a real deployment and the stored data
	// could not answer it.
	SendErr *uint8
	// ProbeErr is why the far end did not give probes a successful answer this
	// interval — the most frequent reason, as ICMPErr is — or nil when none
	// failed that way. It is what an application-level probe learned beyond
	// "lost": a refused connection, an HTTP 503, a DNS SERVFAIL. Every probe it
	// describes counts as lost; see ProbeError for the encoding.
	ProbeErr *uint16
	// LossMask says which probes of the interval were lost, in send order; see
	// lossmask.go. nil means not recorded: the interval predates it, was not
	// lossy in part, or its positions cannot be trusted.
	LossMask []byte
	// Positional is set when the master found this interval's series to lose
	// probes at fixed send positions as of this interval (internal/losspattern);
	// nil means not flagged. It is derived on the master at write time and is
	// never read from an agent.
	Positional *PositionalLoss
	// Series holds the extra per-packet distributions a probe measured beside
	// the round trip, keyed by series name (see SeriesIPDVSend and friends), in
	// µs and sorted ascending. Signed, because inter-packet delay variation is.
	//
	// Absence and emptiness are different facts and both are recorded. A series
	// this probe could not measure — the far end returns no usable timestamps,
	// or the probe type has no such figure — is absent from the map. A series
	// it measured that produced no values, because the interval got one reply
	// and there was no consecutive pair to difference, is present and empty.
	// Collapsing the two made a lossy target report an instrumentation problem
	// it did not have.
	Series map[string][]int32
}

// PositionalLoss is the detector's finding for the window that ends at an
// interval: its p-value, how many intervals and lost probes the window held,
// and per send position how many of those intervals lost that probe. For a
// strong pattern, which the detector settles without counting, P is an upper
// bound on the p-value rather than an estimate of it.
type PositionalLoss struct {
	P         float64
	Intervals int
	Lost      int
	Counts    []int
}

// The extra per-packet series are named in package series, which sits below
// both this package and the target tree so the two agree on the vocabulary.
// These aliases keep call sites reading as store.SeriesIPDVSend rather than
// forcing every caller to import a package for three constants.
const (
	SeriesIPDVSend         = series.IPDVSend
	SeriesIPDVReceive      = series.IPDVReceive
	SeriesServerProcessing = series.ServerProcessing
	SeriesClockOffset      = series.ClockOffset
)

// KnownSeries lists every series name the store recognises, in the order a UI
// should offer them.
var KnownSeries = series.All

// Kinds of ProbeError, in its top four bits. The low twelve are the detail:
// one of the ProbeConn* codes, an HTTP status, a DNS rcode, or a ProbeNTP* code.
const (
	// ProbeErrConn is the connection to the service failing: refused, reset,
	// timed out, rejected in TLS, or another error from the dial or request.
	ProbeErrConn uint16 = 1 << 12
	// ProbeErrHTTP is an HTTP response with a status of 400 or more.
	ProbeErrHTTP uint16 = 2 << 12
	// ProbeErrDNS is a DNS response whose rcode is not NOERROR.
	ProbeErrDNS uint16 = 3 << 12
	// ProbeErrNTP is an NTP reply that is not a time: a Kiss-o'-Death, or a
	// server that says it has none. Its detail is one of the ProbeNTP* codes.
	ProbeErrNTP uint16 = 4 << 12
)

// Details of ProbeErrNTP.
const (
	ProbeNTPRate           uint16 = 1 // kiss code RATE: the server rate-limits this prober
	ProbeNTPDeny           uint16 = 2 // kiss code DENY: the server refuses this prober
	ProbeNTPRestricted     uint16 = 3 // kiss code RSTR: access restricted for this prober
	ProbeNTPKiss           uint16 = 4 // any other kiss code (it is in the log)
	ProbeNTPUnsynchronised uint16 = 5 // leap indicator 3 or stratum 16: the server has no time
)

// Details of ProbeErrConn. Coarse on purpose, like SendReason*: each one
// sends an operator somewhere different, and the full error is in the log.
const (
	ProbeConnRefused     uint16 = 1 // a RST: the host is up, the port is not served
	ProbeConnReset       uint16 = 2 // an established connection was reset
	ProbeConnTimeout     uint16 = 3 // no answer inside the probe's timeout
	ProbeConnTLS         uint16 = 4 // the TLS handshake or the certificate was rejected
	ProbeConnOther       uint16 = 5 // any other dial or request error
	ProbeConnClosed      uint16 = 6 // the far end closed the connection without a response
	ProbeConnUnreachable uint16 = 7 // no route to the host, reported to the dial
	// ProbeConnNotAnAnswer is the far end answering, but not with what the probe
	// asked for: a doh target that returns 200 with a web page. It is not a
	// connection that failed, and calling it one sends an operator to the
	// network for a fault in what is being served.
	ProbeConnNotAnAnswer uint16 = 8
)

// ProbeError packs a kind and its detail into the stored code.
func ProbeError(kind, detail uint16) uint16 { return kind | detail&0x0fff }

// Why the local side could not put a probe on the wire. Kept deliberately
// coarse: the value has to mean the same thing across every probe type, and a
// reason nobody can act on differently is not worth a code of its own. The
// detail belongs in the log line that accompanies it.
const (
	// SendReasonSocket is the write itself failing for a reason the prober did
	// not recognise.
	SendReasonSocket uint8 = 1
	// SendReasonRefused is ECONNREFUSED. On a connected UDP socket this is the
	// far end, or a router speaking for it, answering an earlier packet with an
	// ICMP unreachable — a remote condition that surfaces as a local send
	// error, which is exactly the confusion this field exists to end.
	SendReasonRefused uint8 = 2
	// SendReasonUnreachable is EHOSTUNREACH or ENETUNREACH: no route.
	SendReasonUnreachable uint8 = 3
	// SendReasonNoAddress is having nothing to send to — resolution produced no
	// address of the family this target asks for.
	SendReasonNoAddress uint8 = 4
	// SendReasonSessionRefused is a session-based probe whose session never
	// opened, so not one test packet reached the wire.
	SendReasonSessionRefused uint8 = 5
	// SendReasonSessionEnded is a session that opened and broke part-way.
	SendReasonSessionEnded uint8 = 6
	// SendReasonSessionShort is retired and no longer recorded. It marked a
	// session that ended without sending everything it was asked to, which was
	// filed as a send failure — and that was the mistake: nothing failed, irtt
	// had simply paced fewer packets into the window, so the interval reported
	// loss that never happened. Those probes are now left uncounted instead of
	// counted as failed.
	//
	// The code stays defined and named because measurements carrying it are
	// already stored, and a reason that renders as "reason 7" for the rest of
	// that data's life would be worse than a retired one that still reads.
	SendReasonSessionShort uint8 = 7
	// SendReasonSessionNoReply is a session handshake that drew no answer at
	// all. Silence is not refusal: a black-holed address, a filtered port and a
	// server that is simply down all land here, and none of them is the far end
	// rejecting the traffic.
	SendReasonSessionNoReply uint8 = 8
	// SendReasonDeadline is the prober's own bucket deadline expiring before
	// the probe could go out. Nothing was asked of the target, so the target is
	// not what failed — this is smokeng's timing, and saying otherwise sends an
	// operator hunting a firewall that is not there.
	SendReasonDeadline uint8 = 9
)

// Measurement-quality flags (DESIGN.md §3.4). Zero means a clean measurement:
// full kernel timestamping over a datagram ICMP socket, no dropped packets,
// no clock disturbance. Anything that could make the numbers mean less than
// they appear to is recorded here rather than left to be inferred.
const (
	FlagUserspaceTX uint8 = 1 << 0 // TX timestamp taken in userspace
	FlagUserspaceRX uint8 = 1 << 1 // RX timestamp taken in userspace
	FlagRawSocket   uint8 = 1 << 2 // raw-socket fallback in use
	// FlagSocketOverflow means the socket's receive queue overflowed during
	// this interval: replies were dropped by the kernel before we could read
	// them, so some of the loss recorded here is measurement error, not the
	// network. Without this, a busy host looks like a lossy network.
	FlagSocketOverflow uint8 = 1 << 3
	// FlagClockStep means the wall clock jumped during this interval. Kernel
	// timestamps are CLOCK_REALTIME, so a step lands directly in the RTTs and
	// would otherwise be drawn as a latency spike that never happened.
	FlagClockStep uint8 = 1 << 5
	// FlagICMPError means at least one ping in this interval was answered
	// with an ICMP error rather than going unanswered. The loss is refusal,
	// not silence — a firewall or a dead route, not a black hole — and
	// ICMPError names which.
	FlagICMPError uint8 = 1 << 4
	// FlagSendFailed means the local stack refused to transmit some pings at
	// all (no route, or a local firewall rule). They count as attempted and
	// lost: a target we cannot reach is a failing target, not an unmeasured
	// one, and must not render as an empty graph.
	FlagSendFailed uint8 = 1 << 6

	// FlagTruncated means the interval was finalized before its window
	// closed — a shutdown or a settings change. Probes still inside their
	// timeout were abandoned rather than lost, so they are not counted as
	// attempted and the loss figure covers only what was actually answered
	// for. The flag says the interval is not comparable with a whole one.
	FlagTruncated uint8 = 1 << 7
)

// AlertInput narrows a measurement to what alerting reads, translating the
// quality flags into whether each kind of question can be answered honestly.
// The mapping lives here, next to the flags themselves, so there is one place
// that decides what a flag means.
func (m *Measurement) AlertInput() alert.Input {
	return alert.Input{
		TargetID:    m.TargetID,
		AgentID:     m.AgentID,
		Family:      m.Family,
		TS:          m.TS,
		Sent:        m.Sent,
		Received:    m.Received,
		Samples:     m.Samples,
		LossTrusted: m.Flags&FlagSocketOverflow == 0,
		RTTTrusted:  m.Flags&FlagClockStep == 0,
		// Whether that matters is the target's setting, which this does not know.
		PositionalLoss: m.Positional != nil,
	}
}

// ICMPError packs an ICMP type and code into one value for storage.
func ICMPError(icmpType, code uint8) uint16 { return uint16(icmpType)<<8 | uint16(code) }

// LocalAgentID is the master's built-in prober (DESIGN.md §2).
const LocalAgentID int64 = 0

// LocalAgentName is what an `agents` list calls the master's own prober. It is
// reserved: no enrolled agent may take it, so a name in such a list always
// means exactly one thing.
const LocalAgentName = "local"

// Store is the narrow persistence interface (DESIGN.md §6). It is the
// migration seam to a different backend; keep it exactly as small as its
// callers require.
type Store interface {
	// ListIRTTKeys returns every irtt HMAC key, for the prober.
	ListIRTTKeys(ctx context.Context) ([]IRTTKey, error)
	// WriteMeasurements writes a batch in one transaction, replacing any row at
	// an existing (target, agent, family, ts). It is for a writer of its own rows: the
	// prober recording what it measured.
	WriteMeasurements(ctx context.Context, ms []Measurement) error
	// IngestMeasurements writes what a remote agent submitted and never
	// overwrites: a row at an existing key is kept, and left out of the rows it
	// returns, which are the ones it stored. A replayed or retried batch is a
	// no-op, and an agent cannot rewrite an interval it has already reported
	// (DESIGN.md §9).
	IngestMeasurements(ctx context.Context, ms []Measurement) (stored []Measurement, err error)
	// QueryRange returns one series over [from, to), ordered by ts.
	QueryRange(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]Measurement, error)
	// QueryColumns returns one series over [from, to) for a plot n columns
	// wide: raw when the window holds at most n intervals, pooled per column
	// otherwise (see Column).
	QueryColumns(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64, n int) (raw []Measurement, cols []Column, err error)
	// AvailabilitySeries returns just sent/received per interval over [from, to),
	// for an availability report — no samples decoded.
	AvailabilitySeries(ctx context.Context, targetID, agentID int64, family tree.Family, from, to int64) ([]report.Point, error)
	ListTargets(ctx context.Context) ([]tree.Target, error)
	// UpsertTarget inserts (ID == 0, assigning t.ID) or updates a target.
	UpsertTarget(ctx context.Context, t *tree.Target) error
	// ChangeTargets reads the tree, lets fn decide what to write against exactly
	// what it read, and applies that in one transaction. Use it where a write
	// depends on the tree as it is: validating against one read and writing
	// after another is a race.
	ChangeTargets(ctx context.Context, fn func(current []tree.Target) (TargetChange, error)) error
	// DeleteTarget removes a target row. Measurements are left untouched —
	// history is only ever destroyed by an explicit operator action. Callers
	// must delete children before their parent (foreign key).
	DeleteTarget(ctx context.Context, id int64) error
	// RecordResolution appends a row to the DNS change log (DESIGN.md §5.4).
	RecordResolution(ctx context.Context, targetID int64, family tree.Family, ts int64, address string) error
	// LastResolution returns the most recently logged address of one family of
	// the target, or "" when none has been recorded.
	LastResolution(ctx context.Context, targetID int64, family tree.Family) (string, error)
	// LastPath and RecordPath keep the route change log (DESIGN.md §9a).
	// Only changes are written: a route is stable for days and then is not.
	LastPath(ctx context.Context, targetID, agentID int64, family tree.Family) (string, error)
	RecordPath(ctx context.Context, targetID, agentID int64, family tree.Family, ts int64, hops string) error
	Close() error
}
