package ingest

import (
	"bytes"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"github.com/timdebruijn/smokeng/internal/series"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// BatchSchema is the wire format for a submission: the measurement schema the
// browser already receives (DESIGN.md §7.2), plus the target id, since one
// batch spans many targets. Agent and master share this encoder and decoder,
// so there is no second format to keep in step.
var BatchSchema = arrow.NewSchema(slices.Concat([]arrow.Field{
	{Name: "target_id", Type: arrow.PrimitiveTypes.Int64},
	{Name: "ts", Type: &arrow.TimestampType{Unit: arrow.Second, TimeZone: "UTC"}},
	{Name: "sent", Type: arrow.PrimitiveTypes.Uint16},
	{Name: "received", Type: arrow.PrimitiveTypes.Uint16},
	{Name: "flags", Type: arrow.PrimitiveTypes.Uint8},
	{Name: "samples", Type: arrow.ListOf(arrow.PrimitiveTypes.Uint32)},
	{Name: "icmp_error", Type: arrow.PrimitiveTypes.Uint16, Nullable: true},
	// Why the local side could not send, when it could not. Optional on the
	// wire like the series columns: an agent built before it simply omits it.
	{Name: "send_error", Type: arrow.PrimitiveTypes.Uint8, Nullable: true},
	// Which probes of the interval were lost, in send order (store.LossMask).
	// Optional on the wire for the same reason; null when none was recorded.
	{Name: "loss_mask", Type: arrow.BinaryTypes.Binary, Nullable: true},
	// The address family the row was measured over: 4 or 6, null when the agent's
	// store cannot say (history its v28 migration could not place). Optional on
	// the wire like the two above; absent, null or any other value leaves the
	// choice to the master, which then files the row under the target's current
	// family.
	{Name: "family", Type: arrow.PrimitiveTypes.Uint8, Nullable: true},
	// The extra per-packet series, one nullable column each. Null means the
	// probe did not measure it — an irtt peer that returns no timestamps, or
	// any other probe type, for which these are simply not a thing. An empty
	// list would say something different and wrong: measured, and flat.
}, SeriesFields(), []arrow.Field{
	// Why the far end gave probes no successful answer (store.ProbeError).
	// Optional on the wire like send_error. Last, so that adding it moved no
	// field the encoder addresses by position.
	{Name: "probe_error", Type: arrow.PrimitiveTypes.Uint16, Nullable: true},
}), nil)

// SeriesFields is one nullable list column per series, in series.All order. The
// three schemas that carry the series build theirs from it, so a series added
// to package series appears in all of them.
func SeriesFields() []arrow.Field {
	fields := make([]arrow.Field, len(series.All))
	for i, name := range series.All {
		fields[i] = arrow.Field{Name: name, Type: arrow.ListOf(arrow.PrimitiveTypes.Int32), Nullable: true}
	}
	return fields
}

// seriesColumns are the schema's optional series columns, in field order. They
// are optional on the wire as well as nullable: an agent built before they
// existed sends a batch without them, and the master reads what is there.
var seriesColumns = series.All

// EncodeBatch serialises measurements for submission.
func EncodeBatch(ms []store.Measurement) ([]byte, error) {
	var buf bytes.Buffer
	w := ipc.NewWriter(&buf, ipc.WithSchema(BatchSchema))
	rb := array.NewRecordBuilder(memory.DefaultAllocator, BatchSchema)
	defer rb.Release()

	targetB := rb.Field(0).(*array.Int64Builder)
	tsB := rb.Field(1).(*array.TimestampBuilder)
	sentB := rb.Field(2).(*array.Uint16Builder)
	recvB := rb.Field(3).(*array.Uint16Builder)
	flagsB := rb.Field(4).(*array.Uint8Builder)
	listB := rb.Field(5).(*array.ListBuilder)
	valB := listB.ValueBuilder().(*array.Uint32Builder)
	icmpB := rb.Field(6).(*array.Uint16Builder)
	sendErrB := rb.Field(7).(*array.Uint8Builder)
	maskB := rb.Field(8).(*array.BinaryBuilder)
	familyB := rb.Field(9).(*array.Uint8Builder)
	seriesB := make([]*array.ListBuilder, len(seriesColumns))
	seriesV := make([]*array.Int32Builder, len(seriesColumns))
	for i := range seriesColumns {
		seriesB[i] = rb.Field(10 + i).(*array.ListBuilder)
		seriesV[i] = seriesB[i].ValueBuilder().(*array.Int32Builder)
	}
	probeErrB := rb.Field(10 + len(seriesColumns)).(*array.Uint16Builder)

	for _, m := range ms {
		targetB.Append(m.TargetID)
		tsB.Append(arrow.Timestamp(m.TS))
		sentB.Append(uint16(m.Sent))
		recvB.Append(uint16(m.Received))
		flagsB.Append(m.Flags)
		listB.Append(true)
		valB.AppendValues(m.Samples, nil)
		if m.ICMPErr != nil {
			icmpB.Append(*m.ICMPErr)
		} else {
			icmpB.AppendNull()
		}
		if m.SendErr != nil {
			sendErrB.Append(*m.SendErr)
		} else {
			sendErrB.AppendNull()
		}
		if m.LossMask != nil {
			maskB.Append(m.LossMask)
		} else {
			maskB.AppendNull()
		}
		if m.Family == tree.FamilyV4 || m.Family == tree.FamilyV6 {
			familyB.Append(uint8(m.Family))
		} else {
			familyB.AppendNull()
		}
		for i, name := range seriesColumns {
			vals, ok := m.Series[name]
			if !ok {
				seriesB[i].AppendNull()
				continue
			}
			seriesB[i].Append(true)
			seriesV[i].AppendValues(vals, nil)
		}
		if m.ProbeErr != nil {
			probeErrB.Append(*m.ProbeErr)
		} else {
			probeErrB.AppendNull()
		}
	}
	rec := rb.NewRecord()
	defer rec.Release()
	if err := w.Write(rec); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DecodeBatch reads a submission, stamping every measurement with the
// authenticated agent's id. The id is never taken from the payload: an agent
// must not be able to write to another agent's series by saying so.
func DecodeBatch(body []byte, agentID int64) ([]store.Measurement, error) {
	// Before arrow sees a byte: every length the stream declares has to fit in
	// the payload that is actually here, and nothing may be compressed. See
	// screenFrames for why the allocator below cannot do this on its own.
	if err := screenFrames(body); err != nil {
		return nil, err
	}
	return decodeFrames(body, agentID, maxDecodeBytes)
}

// MaxBatchRows bounds one submission. An agent sends at most pushBatch (2000)
// rows at a time, and a test in the agent package holds that below this, so a
// larger batch size cannot be introduced there without being refused here: the
// master answers 400 and an agent drops a batch it was told it cannot decode.
// The headroom is for a different batch size, and the cap is there because a
// body of a few megabytes can otherwise carry well over a hundred thousand
// rows, each materialised outside the Arrow budget and written in one
// transaction.
const MaxBatchRows = 10_000

// PushEvery is how often an agent sends what it has buffered. The master uses
// it too, to tell an agent that is late from one that has simply had nothing
// to send yet: an agent reports when it has measurements, so its cadence is its
// shortest target interval plus this.
const PushEvery = 15 * time.Second

// decodeFrames is DecodeBatch past the framing screen, with the allocation
// budget as a parameter so a test can run the real reader against a small one.
// It is also what a test calls to check that its own limits hold without the
// screen in front of it.
func decodeFrames(body []byte, agentID int64, limit int) (ms []store.Measurement, err error) {
	// The allocator bounds what the reader allocates through it and reports
	// crossing the bound by panicking (see limit.go). What actually stops the
	// OOM is the refusal itself: the allocation is never made, and a Go
	// out-of-memory is fatal and unrecoverable.
	//
	// Anything else that panics is the reader meeting a header that cannot be
	// true — a validity bitmap shorter than its column, say. That is hostile or
	// corrupt input, so it is an error about the batch, not a stack trace and
	// not a request that takes net/http's recovery to survive.
	mem := newLimitAllocator(limit)
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if lim, ok := r.(*errAllocationLimit); ok {
			ms, err = nil, lim
			return
		}
		ms, err = nil, fmt.Errorf("ingest: malformed batch: %v", r)
	}()
	// The size limits are belt and braces behind screenFrames: NewReader builds
	// its message reader without them, which is how a declared header length
	// became an allocation of that size. The body is the most any message in it
	// can honestly be.
	mr := ipc.NewMessageReader(bytes.NewReader(body),
		ipc.WithAllocator(mem),
		ipc.WithMetadataSizeLimit(int64(len(body))),
		ipc.WithBodySizeLimit(int64(len(body))))
	reader, err := ipc.NewReaderFromMessageReader(mr, ipc.WithAllocator(mem))
	if err != nil {
		return nil, err
	}
	defer reader.Release()

	var out []store.Measurement
	var resorted, impossible, badMasks, maskBytes int
	// Every row the stream carries counts, not only the ones that are kept: a
	// row dropped below is still a row that was materialised, and counting what
	// was kept let a stream of record batches full of dropped rows through at
	// 31 times the cap.
	var decoded int
	for reader.Next() {
		rec := reader.Record()
		if decoded += int(rec.NumRows()); decoded > MaxBatchRows {
			return nil, fmt.Errorf("ingest: batch holds more than %d rows", MaxBatchRows)
		}
		// Columns are resolved by name, not by position. The series columns
		// were added after the first agents shipped, and an agent that predates
		// them sends a batch without them; matching on a column count would
		// reject that agent's whole submission — every measurement lost, to
		// gain three optional distributions. Missing required columns are still
		// an error, and are named.
		col := func(name string) arrow.Array {
			for i, f := range rec.Schema().Fields() {
				if f.Name == name {
					return rec.Column(i)
				}
			}
			return nil
		}
		var missing []string
		must := func(name string) arrow.Array {
			c := col(name)
			if c == nil {
				missing = append(missing, name)
			}
			return c
		}
		cTargets, cTS, cSent := must("target_id"), must("ts"), must("sent")
		cRecv, cFlags, cSamples, cICMP := must("received"), must("flags"), must("samples"), must("icmp_error")
		if len(missing) > 0 {
			return nil, fmt.Errorf("ingest: batch is missing column(s) %v", missing)
		}
		targets, ok1 := cTargets.(*array.Int64)
		ts, ok2 := cTS.(*array.Timestamp)
		sent, ok3 := cSent.(*array.Uint16)
		recv, ok4 := cRecv.(*array.Uint16)
		flags, ok5 := cFlags.(*array.Uint8)
		samples, ok6 := cSamples.(*array.List)
		icmp, ok7 := cICMP.(*array.Uint16)
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
			return nil, fmt.Errorf("ingest: batch column types do not match the schema")
		}
		// Optional, like the series columns: absent from an older agent's batch.
		var sendErrs *array.Uint8
		if c := col("send_error"); c != nil {
			var ok bool
			if sendErrs, ok = c.(*array.Uint8); !ok {
				return nil, fmt.Errorf("ingest: column \"send_error\" is not uint8")
			}
		}
		// Optional too, and never a reason to refuse the batch: a column of the
		// wrong type or with a short bitmap is ignored and the rows are kept
		// without it. A refused batch costs the measurements; this costs a label.
		var probeErrs *array.Uint16
		if c, ok := col("probe_error").(*array.Uint16); ok && checkValidity("probe_error", c) == nil {
			probeErrs = c
		}
		var masks *array.Binary
		if c := col("loss_mask"); c != nil {
			var ok bool
			if masks, ok = c.(*array.Binary); !ok {
				return nil, fmt.Errorf("ingest: column \"loss_mask\" is not binary")
			}
		}
		var families *array.Uint8
		if c := col("family"); c != nil {
			var ok bool
			if families, ok = c.(*array.Uint8); !ok {
				return nil, fmt.Errorf("ingest: column \"family\" is not uint8")
			}
		}
		// IsNull indexes the validity bitmap without checking its length, and
		// the reader does not check it either, so a bitmap shorter than its
		// column is an out-of-range panic on the first row.
		if err := checkValidity("icmp_error", icmp); err != nil {
			return nil, err
		}
		if sendErrs != nil {
			if err := checkValidity("send_error", sendErrs); err != nil {
				return nil, err
			}
		}
		if masks != nil {
			if err := checkValidity("loss_mask", masks); err != nil {
				return nil, err
			}
		}
		if families != nil {
			if err := checkValidity("family", families); err != nil {
				return nil, err
			}
		}
		series := make(map[string]*array.List, len(seriesColumns))
		for _, name := range seriesColumns {
			c := col(name)
			if c == nil {
				continue // an agent older than this series
			}
			l, ok := c.(*array.List)
			if !ok {
				return nil, fmt.Errorf("ingest: column %q is not a list", name)
			}
			if _, ok := l.ListValues().(*array.Int32); !ok {
				return nil, fmt.Errorf("ingest: column %q is not a list of int32", name)
			}
			if err := checkValidity(name, l); err != nil {
				return nil, err
			}
			series[name] = l
		}
		values, ok := samples.ListValues().(*array.Uint32)
		if !ok {
			return nil, fmt.Errorf("ingest: samples are not a list of uint32")
		}
		offsets := samples.Offsets()

		for i := range int(rec.NumRows()) {
			m := store.Measurement{
				TargetID: targets.Value(i),
				AgentID:  agentID,
				TS:       int64(ts.Value(i)),
				Sent:     int(sent.Value(i)),
				Received: int(recv.Value(i)),
				Flags:    flags.Value(i),
			}
			lo, hi, err := listBounds(offsets, i, values.Len(), "samples")
			if err != nil {
				return nil, err
			}
			m.Samples = slices.Clone(values.Uint32Values()[lo:hi])
			// The store's blob codec requires ascending order, and an agent
			// that sends otherwise would fail the whole write — taking every
			// other measurement in the batch with it, and, because a rejected
			// batch stays buffered and is retried unchanged, every measurement
			// that agent ever takes afterwards. These are distributions, so
			// order carries no meaning and sorting is lossless: normalise here
			// rather than turn a remote bug into a permanent outage.
			if !slices.IsSorted(m.Samples) {
				slices.Sort(m.Samples)
				resorted++
			}
			// The store's invariant, checked here so a malformed batch is
			// refused at the door rather than at the write.
			if m.Received != len(m.Samples) {
				return nil, fmt.Errorf("ingest: target %d at %d claims %d replies but carries %d samples",
					m.TargetID, m.TS, m.Received, len(m.Samples))
			}
			// A reply needs a probe: more received than sent is not a measurement
			// of anything, and reads as negative loss. The row is dropped and the
			// rest kept. Refusing the batch is a 400, a 400 makes the agent
			// discard the whole batch, and one impossible row would then cost up
			// to a batch of honest ones; a gap is the truthful record here.
			if m.Received > m.Sent {
				impossible++
				continue
			}
			if !icmp.IsNull(i) {
				m.ICMPErr = new(icmp.Value(i))
			}
			if sendErrs != nil && !sendErrs.IsNull(i) {
				m.SendErr = new(sendErrs.Value(i))
			}
			// A value without a kind in its top four bits is no code at all (0
			// included) and is read as none, not stored to show as "probe error
			// 0". A kind this master does not know is kept: it is a newer
			// prober's, and the UI names it by its parts.
			if probeErrs != nil && !probeErrs.IsNull(i) && probeErrs.Value(i)>>12 != 0 {
				m.ProbeErr = new(probeErrs.Value(i))
			}
			// Only 4 and 6 are families. Any other value is read as none stated,
			// and the row kept, for the reason a mask that does not fit is dropped
			// below: refusing the batch is a 400, the agent discards a batch it was
			// refused, and that would lose the measurements for the sake of a
			// label. The master then files the row as it files an older agent's.
			if families != nil && !families.IsNull(i) {
				if f := tree.Family(families.Value(i)); f == tree.FamilyV4 || f == tree.FamilyV6 {
					m.Family = f
				}
			}
			// A mask comes from another machine and is checked against this row's
			// own counts. One that does not fit is dropped and the row kept:
			// refusing the batch is a 400, the agent discards a batch it was
			// refused, and that would lose the measurements for the sake of an
			// annotation. (A column that is not well-formed Arrow is another
			// matter and refuses the batch, as it does for every column.)
			//
			// Fitting the counts is not enough. An honest agent sends a mask only
			// for an interval that may carry one, and holding every agent to that
			// is what lets a reader take a stored mask to mean partial loss at
			// trusted positions, whoever measured it.
			//
			// The copies are bounded by the body. An honest batch's masks are
			// separate bytes of it; a column whose offsets all point at one
			// value would otherwise have every row keep its own copy of the same
			// eight kilobytes.
			if masks != nil && !masks.IsNull(i) {
				mask := masks.Value(i)
				if !store.LossMaskRecordable(m.Flags, m.Sent, m.Received) ||
					maskBytes+len(mask) > len(body) ||
					store.CheckLossMask(mask, m.Sent, m.Received) != nil {
					badMasks++
				} else {
					m.LossMask = slices.Clone(mask)
					maskBytes += len(mask)
				}
			}
			for _, name := range seriesColumns {
				l := series[name]
				if l == nil || l.IsNull(i) {
					continue // not measured; absence is the record of that
				}
				vals := l.ListValues().(*array.Int32)
				// Offsets come straight off the wire and the IPC reader never
				// validates them. They were used as a make() capacity, so a
				// 408-byte body with the offset set to MaxInt32 reserved 8 GiB
				// before the read that would have failed ever ran.
				lo, hi, err := listBounds(l.Offsets(), i, vals.Len(), name)
				if err != nil {
					return nil, err
				}
				// A series holds at most one value per probe sent: inter-packet
				// delay variation needs a pair, and server processing time one
				// reply. Anything longer did not come from a measurement, and
				// leaving it unbounded let one row carry millions of values
				// into a blob the store keeps forever.
				if n := int(hi - lo); n > m.Sent {
					return nil, fmt.Errorf("ingest: target %d at %d: series %q has %d values "+
						"but only %d probes were sent", m.TargetID, m.TS, name, n, m.Sent)
				}
				// Not slices.Clone: an empty series is stored empty, which is a
				// different fact from absent, so it must stay non-nil.
				got := append([]int32{}, vals.Int32Values()[lo:hi]...)
				if !slices.IsSorted(got) {
					slices.Sort(got)
					resorted++
				}
				if m.Series == nil {
					m.Series = make(map[string][]int32, len(seriesColumns))
				}
				m.Series[name] = got
			}
			out = append(out, m)
		}
	}
	if resorted > 0 {
		// Once per batch, not once per row: a broken agent produces this for
		// every measurement it sends, and the useful signal is that it happens
		// at all.
		log.Printf("ingest: agent %d sent %d unsorted distribution(s); they were sorted on the way in, "+
			"which changes nothing about the measurement, but the agent is not producing what it should",
			agentID, resorted)
	}
	if impossible > 0 {
		log.Printf("ingest: agent %d sent %d measurement(s) with more replies than probes; "+
			"those were dropped and the rest of the batch accepted", agentID, impossible)
	}
	if badMasks > 0 {
		log.Printf("ingest: agent %d sent %d loss mask(s) that do not fit their row; "+
			"the masks were dropped and the measurements kept", agentID, badMasks)
	}
	return out, reader.Err()
}

// listBounds returns the half-open value range of row i of a list column,
// refusing anything the child array cannot back. Arrow's IPC reader performs no
// validation of its own, so these are the only checks between a hostile header
// and a slice index.
func listBounds(offsets []int32, i, childLen int, name string) (lo, hi int32, err error) {
	if i+1 >= len(offsets) {
		return 0, 0, fmt.Errorf("ingest: column %q has no offset for row %d", name, i)
	}
	lo, hi = offsets[i], offsets[i+1]
	if lo < 0 || hi < lo || int(hi) > childLen {
		return 0, 0, fmt.Errorf("ingest: column %q row %d has offsets [%d,%d) outside its %d values",
			name, i, lo, hi, childLen)
	}
	return lo, hi, nil
}

// checkValidity refuses an array whose validity bitmap is too short for its
// length. No bitmap at all is fine: that is how Arrow says nothing is null.
func checkValidity(name string, a arrow.Array) error {
	bm := a.NullBitmapBytes()
	if len(bm) == 0 {
		return nil
	}
	if need := (a.Data().Offset() + a.Len() + 7) / 8; len(bm) < need {
		return fmt.Errorf("ingest: column %q has a validity bitmap of %d bytes for %d rows",
			name, len(bm), a.Len())
	}
	return nil
}
