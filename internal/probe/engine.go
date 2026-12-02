package probe

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/probe/dnscache"
	"github.com/timdebruijn/smokeng/internal/probe/trace"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

var errShuttingDown = errors.New("probe: engine is shutting down")

const (
	specRefresh    = 30 * time.Second
	writerFlush    = time.Second
	writerMaxBatch = 512 // measurements per transaction at most
)

// drainMax is how long a stop or a reload may wait for a bucket to finish
// rather than cut it short. A burst fits, even 20 pings 1 s apart; a spread
// interval or an irtt session mostly does not, unless the stop lands in its
// last stretch, and is cut as before. Well
// inside systemd's default 90 s stop timeout. A variable so a test can shorten it.
var drainMax = 30 * time.Second

// drainSlack is how long after a draining bucket's last timeout it is read.
const drainSlack = time.Second

// Engine runs the local agent: it schedules every enabled leaf target whose
// effective agent list includes "local", probes it per bucket, and batches
// finalized measurements into the store (single writer, DESIGN.md §6).
type Engine struct {
	st  store.Store
	dns *dnscache.Cache
	// lookup resolves a target's host. It is dns.Lookup, and a field so a test
	// can make resolution fail without a network.
	lookup func(ctx context.Context, host, family string) (netip.Addr, error)
	// noRoute reports whether this host has no route to addr. It is noRouteTo,
	// and a field so a test can make a host routeless without one.
	noRoute func(addr netip.Addr, family string) bool
	alerter *alert.Manager

	results   chan store.Measurement
	late      atomic.Int64 // replies that arrived after their bucket finalized
	overflows atomic.Int64 // measurements taken while the receive queue dropped replies
	written   atomic.Int64
	writeErrs atomic.Int64
	dnsErrs   atomic.Int64
	dropped   atomic.Int64 // measurements lost because the results channel was full
	panics    atomic.Int64 // panics contained rather than allowed to end the process

	traceUnsupported sync.Once

	mu    sync.Mutex
	conns map[connKey]*conn
	// running is keyed by series, not target: a target measured over both
	// families has two loops, and a change to one family's spec must not
	// cancel or replace the other's.
	running  map[SpecKey]*runningTarget
	targetWG sync.WaitGroup
	// warned remembers the last configuration problem reported per target, so
	// a misconfiguration is named once instead of twice a minute forever.
	warned map[int64]string
	// shuttingDown stops connFor opening a socket the teardown snapshot has
	// already moved past, which would leak it.
	shuttingDown bool
}

type connKey struct {
	family string
	dscp   int
}

type runningTarget struct {
	spec   TargetSpec
	cancel context.CancelFunc
}

// NewEngine builds the local prober. alerter may be nil, in which case
// measurements are still taken and stored, just never evaluated.
func NewEngine(st store.Store, alerter *alert.Manager) (*Engine, error) {
	dns, err := dnscache.New()
	if err != nil {
		return nil, err
	}
	return &Engine{
		st:      st,
		dns:     dns,
		lookup:  dns.Lookup,
		noRoute: noRouteTo,
		alerter: alerter,
		results: make(chan store.Measurement, 1024),
		conns:   map[connKey]*conn{},
		running: map[SpecKey]*runningTarget{},
		warned:  map[int64]string{},
	}, nil
}

// Run blocks until ctx is cancelled. Target specs are re-read from the store
// periodically, so TOML imports (and later the admin UI) take effect without
// a restart.
func (e *Engine) Run(ctx context.Context) error {
	stopWriter := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		e.writer(stopWriter)
	}()

	e.reload(ctx)
	tick := time.NewTicker(specRefresh)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// Orderly teardown: stop target loops first (so nothing sends on
			// a closing socket), then the sockets, then the writer — which
			// drains and flushes every measurement the loops produced.
			log.Printf("probe: finishing intervals in progress, at most %s", drainMax)
			e.mu.Lock()
			e.shuttingDown = true
			for _, rt := range e.running {
				rt.cancel()
			}
			conns := e.conns
			e.conns = map[connKey]*conn{}
			e.mu.Unlock()
			e.targetWG.Wait()
			for _, c := range conns {
				c.close()
			}
			close(stopWriter)
			<-writerDone
			return ctx.Err()
		case <-tick.C:
			e.reload(ctx)
		}
	}
}

// reload diffs the desired spec set against what is running and starts/stops
// per-series loops accordingly.
func (e *Engine) reload(ctx context.Context) {
	specs, err := e.loadSpecs(ctx)
	if err != nil {
		log.Printf("probe: reload targets: %v", err)
		return
	}
	// irtt keys set in the web UI are refreshed on the same tick, so an edit
	// made on another instance of the database also lands without a restart.
	if err := RefreshIRTTKeys(ctx, e.st); err != nil {
		log.Printf("probe: reload irtt keys: %v", err)
	}
	// Rules and their inheritance follow the same tree, so they are refreshed
	// on the same tick: an edit to either takes effect without a restart.
	if e.alerter != nil {
		if err := e.alerter.Reload(ctx); err != nil {
			log.Printf("alert: reload rules: %v", err)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, rt := range e.running {
		if spec, ok := specs[key]; !ok || spec != rt.spec {
			rt.cancel()
			delete(e.running, key)
		}
	}
	for key, spec := range specs {
		if _, ok := e.running[key]; ok {
			continue
		}
		tctx, cancel := context.WithCancel(ctx)
		e.running[key] = &runningTarget{spec: spec, cancel: cancel}
		e.targetWG.Go(func() { e.runTarget(tctx, spec) })
		if spec.TraceIntervalS > 0 {
			e.targetWG.Go(func() { e.runTracer(tctx, spec) })
		}
	}
}

// Specs is what the local prober would measure from st, and how: the targets
// assigned to "local", with every setting resolved. It is loadSpecs without an
// engine, so a test can hold an agent's view of a target against the master's
// (the parity rule, DESIGN.md §9). A target that cannot be measured as
// configured is left out, and logged, as the engine does.
func Specs(ctx context.Context, st store.Store) (map[SpecKey]TargetSpec, error) {
	return (&Engine{st: st, warned: map[int64]string{}}).loadSpecs(ctx)
}

func (e *Engine) loadSpecs(ctx context.Context) (map[SpecKey]TargetSpec, error) {
	targets, err := e.st.ListTargets(ctx)
	if err != nil {
		return nil, err
	}
	tr, err := tree.New(targets)
	if err != nil {
		return nil, err
	}
	specs := map[SpecKey]TargetSpec{}
	problems := map[int64]string{}
	for i := range targets {
		n := &targets[i]
		if n.Host == nil || !n.Enabled {
			continue
		}
		res, err := tr.Resolve(n.ID)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(strings.Fields(res.Agents.Effective), "local") {
			continue
		}
		spec := specFor(res)
		spec.TargetID, spec.Host = n.ID, *n.Host
		// A target that cannot be measured as configured is skipped and said
		// out loud. Probing it anyway would mean guessing at the missing
		// piece, and a graph drawn from a guess is worse than no graph.
		if err := validateSpec(spec); err != nil {
			problems[n.ID] = err.Error()
			continue
		}
		// One spec per family: a target measured over both is two series that
		// are probed, resolved and routed on their own.
		for _, f := range n.Families() {
			spec.Family = f.String()
			specs[spec.key()] = spec
		}
	}
	e.reportSpecProblems(targets, problems)
	return specs, nil
}

// specFor is what a target's resolved settings make of a spec, short of the
// target's identity and family.
func specFor(res tree.Resolved) TargetSpec {
	return TargetSpec{
		IntervalS:      res.IntervalS.Effective,
		Pings:          res.PingsPerInterval.Effective,
		Mode:           res.ProbeMode.Effective,
		BurstGapMS:     res.BurstGapMS.Effective,
		TimeoutMS:      res.TimeoutMS.Effective,
		PacketSize:     res.PacketSize.Effective,
		DSCP:           res.DSCP.Effective,
		TraceIntervalS: res.TraceIntervalS.Effective,
		ProbeType:      res.ProbeType.Effective,
		ProbePort:      res.ProbePort.Effective,
		DNSQuery:       res.DNSQuery.Effective,
		DNSRRType:      res.DNSRRType.Effective,
		HTTPPath:       res.HTTPPath.Effective,
		TLSSkipVerify:  res.TLSSkipVerify.Effective,
	}
}

// NotMeasured is why a target with these resolved settings is not probed, or
// "" when it is: the message validateSpec refuses it with, which both the
// master and an agent act on and the log names.
func NotMeasured(res tree.Resolved) string {
	if err := validateSpec(specFor(res)); err != nil {
		return err.Error()
	}
	return ""
}

// Measurable reports whether a target with these resolved settings is probed
// at all, on the master or an agent: both skip one that fails validateSpec.
func Measurable(res tree.Resolved) bool { return NotMeasured(res) == "" }

// validateSpec checks the settings a probe type needs but the tree cannot
// enforce. tree.Validate sees one node's own settings; whether a port is set
// is only answerable once inheritance has been resolved, which is here.
func validateSpec(spec TargetSpec) error {
	switch spec.ProbeType {
	case "", "icmp", "dns", "http", "https", "doh", "stamp", "quic":
		return nil
	case "tcp":
		if spec.ProbePort == 0 {
			return errors.New("probe_type tcp needs a probe_port, and there is no sensible port to guess")
		}
		return nil
	case "irtt":
		// A zero send interval makes irtt's own config validation reject the
		// session before a single packet leaves — so the target would be
		// scheduled to fail every interval, and finalize would record a
		// healthy server as total loss forever. burst mode with burst_gap_ms=0
		// is the way to reach it (tree.Validate allows a zero gap because it is
		// fine for icmp). Refuse it here, the way a portless tcp target is
		// refused, rather than measure a lie.
		if probeStep(spec) <= 0 {
			return errors.New("probe_type irtt needs a positive send interval; in burst mode " +
				"that means burst_gap_ms > 0")
		}
		return nil
	case "ntp":
		// An ntpd with `restrict ... limited` discards packets that come within
		// two seconds of the previous one, and smokeng's defaults (20 probes
		// 10 ms apart) would read as loss the limiter made. Refuse it rather
		// than record that as the server's.
		if probeStep(spec) < ntpMinStep {
			return errors.New("probe_type ntp needs probes at least 2 s apart, because NTP servers " +
				"rate-limit closer ones; in spread mode that means interval_s / pings_per_interval >= 2, " +
				"in burst mode burst_gap_ms >= 2000")
		}
		return nil
	}
	return fmt.Errorf("probe_type %q has no prober behind it", spec.ProbeType)
}

// reportSpecProblems names each unmeasurable target once, and again only if
// the problem changes. The reload runs twice a minute and a misconfiguration
// lasts until somebody fixes it, so logging every pass would bury the event
// that matters under a thousand copies of itself.
func (e *Engine) reportSpecProblems(targets []tree.Target, problems map[int64]string) {
	host := func(id int64) string {
		for i := range targets {
			if targets[i].ID == id && targets[i].Host != nil {
				return *targets[i].Host
			}
		}
		return "?"
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, msg := range problems {
		if e.warned[id] != msg {
			e.warned[id] = msg
			log.Printf("probe: target %d (%s) is not being measured: %s", id, host(id), msg)
		}
	}
	// Forget a target that is healthy again, so a problem that returns is
	// reported again rather than swallowed as already-known.
	for id := range e.warned {
		if _, still := problems[id]; !still {
			delete(e.warned, id)
		}
	}
}

// connFor returns the socket for a (family, DSCP) pair, opening one the first
// time it is asked for.
//
// Sockets are never closed. That is deliberate rather than overlooked: DSCP is
// six bits and there are two families, so the set is bounded at 128 sockets
// however often the tree is edited, and closing one safely would mean tracking
// its lifetime against every finalize goroutine still holding it — those call
// back into the conn after their bucket ends. A bounded 128 is cheaper than
// that machinery and cannot grow into a problem.
func (e *Engine) connFor(family string, dscp int) (*conn, error) {
	key := connKey{family, dscp}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.conns[key]; ok {
		return c, nil
	}
	// Once teardown has snapshotted the conn map, a socket opened here would go
	// into the fresh map the snapshot no longer covers and never be closed — a
	// leak that only bites at shutdown, but a leak. A target goroutine can
	// reach this between its last sleepUntil and returning, so decline rather
	// than open.
	if e.shuttingDown {
		return nil, errShuttingDown
	}
	c, err := openConn(family, dscp, &e.late, &e.panics)
	if err != nil {
		return nil, err
	}
	e.conns[key] = c
	return c, nil
}

// runTarget is the per-target loop: one iteration per interval bucket.
func (e *Engine) runTarget(ctx context.Context, spec TargetSpec) {
	defer e.recoverTarget(spec)
	lastAddr, err := e.st.LastResolution(ctx, spec.TargetID, tree.FamilyOf(spec.Family))
	if err != nil {
		log.Printf("probe: %s: read last resolution: %v", spec.label(), err)
	}
	interval := time.Duration(spec.IntervalS) * time.Second
	timeout := time.Duration(spec.TimeoutMS) * time.Millisecond
	// noData is why the last interval could not be asked, empty when it could.
	// The reason is logged when it starts and when it changes, not at every
	// interval: one family of a target measured over both is often without an
	// address or a route for good, and that is not news each time. The rows
	// carry the reason for every interval either way.
	noData := ""

	for {
		// Pick the next bucket whose first send is still in the future.
		bucket := bucketStart(time.Now().Unix(), spec.IntervalS)
		times := sendTimes(spec, bucket)
		if !time.Now().Before(times[0]) {
			bucket += int64(spec.IntervalS)
			times = sendTimes(spec, bucket)
		}

		if !sleepUntil(ctx, times[0].Add(-10*time.Millisecond)) {
			return
		}

		addr, err := e.lookup(ctx, spec.Host, spec.Family)
		if err != nil {
			// A lookup cancelled by shutdown or by a reload of this target says
			// nothing about the name, so it is not a row.
			if ctx.Err() != nil {
				return
			}
			// No address of the target's family: nothing could be asked of it,
			// which says nothing about the target. The interval is stored as no
			// data with that reason, through the same path as a finalized one so
			// alerting and an agent's outbox see it (DESIGN.md §8.2).
			if why := "resolve: " + err.Error(); why != noData {
				log.Printf("probe: %s (%q): %s; intervals are stored as no data until this changes", spec.label(), spec.Host, why)
				noData = why
			}
			e.dnsErrs.Add(1)
			e.emit(noDataRow(spec, bucket, store.SendReasonNoAddress))
			if !sleepUntil(ctx, time.Unix(bucket+int64(spec.IntervalS), 0)) {
				return
			}
			continue
		}
		if a := addr.String(); a != lastAddr {
			if lastAddr != "" {
				log.Printf("probe: %s (%q): address changed %s -> %s", spec.label(), spec.Host, lastAddr, a)
			}
			if err := e.st.RecordResolution(ctx, spec.TargetID, tree.FamilyOf(spec.Family), time.Now().Unix(), a); err != nil {
				log.Printf("probe: %s: record resolution: %v", spec.label(), err)
			}
			lastAddr = a
		}

		// Ask the routing table once per interval, before anything is sent. A
		// probe's own ENETUNREACH proves nothing about this host: a router on
		// the path with no route makes a TCP connect fail with the same errno,
		// and that is loss on the path. Only the host's own table says the host
		// could not send, and then nothing is, so the interval is no data.
		if e.noRoute(addr, spec.Family) {
			if why := fmt.Sprintf("no route to %s on this host for %s", addr, spec.Family); why != noData {
				log.Printf("probe: %s (%s): %s; intervals are stored as no data until this changes", spec.label(), spec.Host, why)
				noData = why
			}
			e.emit(noDataRow(spec, bucket, store.SendReasonUnreachable))
			if !sleepUntil(ctx, time.Unix(bucket+int64(spec.IntervalS), 0)) {
				return
			}
			continue
		}
		if noData != "" {
			log.Printf("probe: %s (%s): measuring again", spec.label(), spec.Host)
			noData = ""
		}

		// Only ICMP needs a shared socket; the other types open their own
		// connection per probe and are timed in userspace.
		var c *conn
		if spec.ProbeType == "" || spec.ProbeType == "icmp" {
			c, err = e.connFor(spec.Family, spec.DSCP)
			if err != nil {
				// Shutdown is the ordinary way to get here, not a fault: the
				// context is already cancelled, so return quietly rather than
				// log a socket error on every target as the process exits.
				if errors.Is(err, errShuttingDown) {
					return
				}
				log.Printf("probe: %s: %v", spec.label(), err)
				if !sleepUntil(ctx, time.Unix(bucket+int64(spec.IntervalS), 0)) {
					return
				}
				continue
			}
		}

		col := newCollector(spec.Pings, &e.late)
		var dropsBefore uint64
		if c != nil {
			dropsBefore = c.drops()
		}
		aborted := false
		var probeWG sync.WaitGroup
		// Finalize asynchronously: the finalization wait (bucket end + timeout)
		// overlaps the next bucket's send window, so awaiting it inline would
		// skip buckets whenever the phase offset is shorter than the timeout.
		finalizeAt := time.Unix(bucket, 0).Add(interval).Add(timeout)

		// A stop that lands before this bucket's first send ends the loop: only
		// an interval already in progress is finished, not a new one started.
		if ctx.Err() != nil {
			return
		}
		// When every probe of this bucket has answered or run out its timeout,
		// plus drainSlack: a probe leaves a little after its scheduled time and
		// its reply takes a little to be read, and a reply just inside the
		// timeout must still count, as it would at finalizeAt. A burst is
		// decided long before finalizeAt; an irtt or stamp session runs to
		// finalizeAt itself.
		decided := times[len(times)-1].Add(timeout + drainSlack)
		if spec.ProbeType == "irtt" || spec.ProbeType == "stamp" || decided.After(finalizeAt) {
			decided = finalizeAt
		}
		// A stop or a reload finishes the bucket rather than cutting it short
		// when what is left of it fits in drainMax: a restart then leaves whole
		// intervals behind instead of flagging every series "cut short" for as
		// long as the window shows it. The bucket's sends and probes run under
		// bctx, which outlives ctx by at most that much.
		limit := drainMax
		bctx, bcancel := context.WithCancel(context.WithoutCancel(ctx))
		stopDrain := context.AfterFunc(ctx, func() {
			if time.Until(decided) > limit {
				bcancel()
			}
		})

		if spec.ProbeType == "irtt" {
			// One session covers the whole interval: the far end paces the
			// train and reports every packet, so there is nothing to schedule
			// here beyond when it starts.
			if !sleepUntil(bctx, times[0]) {
				aborted = true
			} else {
				probeWG.Go(func() {
					defer e.recoverProbe(spec, "irtt session")
					probeIRTT(bctx, col, addr, spec, finalizeAt)
				})
			}
		} else if spec.ProbeType == "stamp" {
			// One session per interval, like irtt, but paced by this schedule:
			// it is handed the send times and sends at them itself, so
			// probe_mode and burst_gap_ms apply. It returns at finalizeAt or
			// when ctx is done, which finalize waits for below. It is started
			// now, ahead of the first send, so that opening the socket is not
			// part of when that packet leaves.
			probeWG.Go(func() {
				defer e.recoverProbe(spec, "stamp session")
				probeStamp(bctx, col, addr, spec, times, finalizeAt)
			})
			// The loop itself waits for the first send time, as the other two
			// branches do: until that has passed, the top of the loop picks this
			// same bucket again and would start it a second time.
			if !sleepUntil(bctx, times[0]) {
				aborted = true
			}
		} else {
			// Said once per interval, not once per probe: a host without a route
			// for the target's family fails every send of every interval, and
			// that is twenty lines saying one thing.
			sendLogged := false
			for i, at := range times {
				if !sleepUntil(bctx, at) {
					aborted = true
					break
				}
				if c != nil {
					if err := c.send(col, i, addr, spec.PacketSize); err != nil && !sendLogged {
						log.Printf("probe: %s (%s): send: %v", spec.label(), spec.Host, err)
						sendLogged = true
					}
					continue
				}
				// A userspace probe blocks until it answers or times out, so it
				// runs on its own goroutine: waiting here would push every later
				// probe of the interval out by however long this one took, and
				// the schedule is what the distribution means.
				probeWG.Go(func() {
					defer e.recoverProbe(spec, "probe")
					runUserspaceProbe(bctx, col, i, addr, spec)
				})
			}
		}

		e.targetWG.Go(func() {
			defer e.recoverProbe(spec, "finalize")
			defer bcancel()
			defer stopDrain()
			// On shutdown this returns early. A bucket that fits in drainMax is
			// finished first: once it is decided, finalizing it now counts what
			// finalizeAt would have, since a reply later than the timeout is
			// lost either way. Otherwise it finalizes with whatever was
			// measured, and the writer still flushes it. What it must not do is
			// call the probes that were still in flight lost, so the truncation
			// is passed through and finalize excludes them.
			full := sleepUntil(ctx, finalizeAt) || sleepUntil(bctx, decided)
			// Drops are counted per socket, not per target, so any target
			// sharing this socket during the overflow is suspect: its loss
			// may be ours rather than the network's.
			dropped := c != nil && c.drops() != dropsBefore
			if dropped {
				e.overflows.Add(1)
			}
			// Every in-flight userspace probe has to have finished or timed
			// out before the bucket is read, or its reply lands after the
			// snapshot and counts as loss that never happened.
			probeWG.Wait()
			raw := c != nil && c.raw
			m := col.finalize(spec, bucket, conditions{
				rawSocket: raw, overflowed: dropped, truncated: !full,
			})
			if c != nil {
				c.forget(col)
			}
			e.emit(m)
		})
		if aborted {
			return
		}
	}
}

// emit hands a finalized measurement to the writer, or drops it when the
// backlog is full.
func (e *Engine) emit(m store.Measurement) {
	select {
	case e.results <- m:
	default:
		log.Printf("probe: results backlog full, dropping measurement for target %d %s", m.TargetID, m.Family)
		e.dropped.Add(1)
	}
}

// writer is the single store writer: it batches finalized measurements into
// one transaction per flush tick. It runs until stop closes AND the results
// channel is drained, so a shutdown never loses finalized measurements.
func (e *Engine) writer(stop <-chan struct{}) {
	var batch []store.Measurement
	flush := func() {
		if len(batch) == 0 {
			return
		}
		wctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		stored := true
		if err := e.st.WriteMeasurements(wctx, batch); err != nil {
			log.Printf("probe: write %d measurements: %v; they are dropped and not alerted on",
				len(batch), err)
			e.writeErrs.Add(1)
			e.dropped.Add(int64(len(batch)))
			stored = false
		} else {
			e.written.Add(int64(len(batch)))
		}
		// Evaluate only what was stored, and only after storing it: an alert
		// that outlives its evidence would be unexplainable. The comment said
		// so before the code did — Observe ran on the failure branch too.
		if e.alerter != nil && stored {
			inputs := make([]alert.Input, len(batch))
			for i := range batch {
				inputs[i] = batch[i].AlertInput()
			}
			e.alerter.Observe(wctx, inputs)
		}
		cancel()
		batch = batch[:0]
	}
	tick := time.NewTicker(writerFlush)
	defer tick.Stop()
	for {
		select {
		case m := <-e.results:
			batch = append(batch, m)
			if len(batch) >= writerMaxBatch {
				flush()
			}
		case <-tick.C:
			flush()
		case <-stop:
			for {
				select {
				case m := <-e.results:
					batch = append(batch, m)
					continue
				default:
				}
				break
			}
			flush()
			return
		}
	}
}

func sleepUntil(ctx context.Context, t time.Time) bool {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Stats reports the prober's own health. Everything here is about smokeng,
// never about the network: the measurements themselves live in the store at
// full resolution and are read as Arrow.
type Stats struct {
	// LateReplies arrived after their bucket had been finalized.
	LateReplies int64
	// SocketOverflows counts measurements taken while the kernel was dropping
	// replies for want of receive-queue space — loss that is ours, not the
	// network's. A non-zero value means smokeng is behind, not the link.
	SocketOverflows     int64
	MeasurementsWritten int64
	WriteErrors         int64
	DNSFailures         int64
	// Dropped measurements were finalized but never stored, because the
	// writer could not keep up. This should always be zero.
	Dropped int64
	// ActiveTargets is how many series loops are currently running; a target
	// measured over both families has two.
	ActiveTargets int64
	// Panics were contained instead of ending the process. Any non-zero value
	// is a bug in smokeng, and the log line next to it has the stack.
	Panics int64
}

func (e *Engine) Stats() Stats {
	e.mu.Lock()
	active := int64(len(e.running))
	e.mu.Unlock()
	return Stats{
		LateReplies:         e.late.Load(),
		SocketOverflows:     e.overflows.Load(),
		MeasurementsWritten: e.written.Load(),
		WriteErrors:         e.writeErrs.Load(),
		DNSFailures:         e.dnsErrs.Load(),
		Dropped:             e.dropped.Load(),
		ActiveTargets:       active,
		Panics:              e.panics.Load(),
	}
}

// runTracer discovers the path to a target periodically and records it only
// when it differs from the last one. It runs on its own schedule, well apart
// from the measurement loop: a traceroute costs a round trip per hop, and a
// route changes on a scale of days rather than seconds.
func (e *Engine) runTracer(ctx context.Context, spec TargetSpec) {
	interval := time.Duration(spec.TraceIntervalS) * time.Second
	// Stagger the first run so a restart does not traceroute every target at
	// once, and so the first measurements are not competing with it.
	if !sleepUntil(ctx, time.Now().Add(phaseOffset(spec)+5*time.Second)) {
		return
	}
	for {
		e.traceOnce(ctx, spec)
		if !sleepUntil(ctx, time.Now().Add(interval)) {
			return
		}
	}
}

func (e *Engine) traceOnce(ctx context.Context, spec TargetSpec) {
	addr, err := e.dns.Lookup(ctx, spec.Host, spec.Family)
	if err != nil {
		return // the measurement loop already logs and counts this
	}
	path, err := trace.Trace(ctx, trace.Options{Dest: addr, Timeout: 2 * time.Second})
	if err != nil {
		// Unsupported is reported once per target rather than every run: it
		// is a property of the platform, not an event.
		if errors.Is(err, trace.ErrUnsupported) {
			e.traceUnsupported.Do(func() {
				log.Printf("probe: path discovery unavailable on this platform; " +
					"no routes will be recorded")
			})
			return
		}
		log.Printf("probe: %s: trace: %v", spec.label(), err)
		return
	}
	if len(path) == 0 {
		return
	}
	hops := path.String()

	last, err := e.st.LastPath(ctx, spec.TargetID, store.LocalAgentID, tree.FamilyOf(spec.Family))
	if err != nil {
		log.Printf("probe: %s: read last path: %v", spec.label(), err)
		return
	}
	if last == hops {
		return
	}
	if err := e.st.RecordPath(ctx, spec.TargetID, store.LocalAgentID, tree.FamilyOf(spec.Family), time.Now().Unix(), hops); err != nil {
		log.Printf("probe: %s: record path: %v", spec.label(), err)
		return
	}
	if last != "" {
		log.Printf("probe: %s (%s): path changed\n  was: %s\n  now: %s",
			spec.label(), spec.Host, last, hops)
	}
}

// runUserspaceProbe dispatches the probe types that do not share the icmp
// socket. Most of them are timed around a userspace call and finalize flags
// their measurements accordingly; dns, ntp and quic are the exceptions,
// running on a socket of their own so the kernel can stamp them
// (dnssocket.go). Either way the flags say which happened, because a band
// widened by a busy prober must not read as a slow service.
func runUserspaceProbe(ctx context.Context, col *collector, idx int, addr netip.Addr, spec TargetSpec) {
	switch spec.ProbeType {
	case "dns":
		probeDNS(ctx, col, idx, addr, spec)
	case "ntp":
		probeNTP(ctx, col, idx, addr, spec)
	case "quic":
		probeQUIC(ctx, col, idx, addr, spec)
	case "tcp":
		probeTCP(ctx, col, idx, addr, spec)
	case "doh":
		probeDoH(ctx, col, idx, addr, spec)
	case "http", "https":
		probeHTTP(ctx, col, idx, addr, spec)
	default:
		// validateSpec refuses an unknown type before it can be scheduled, so
		// reaching this means a type was added to the tree's allowed set
		// without a prober behind it. Recording it as a send failure rather
		// than as loss keeps the distinction that matters: nothing was asked
		// of the target, so the target is not what failed.
		col.markSendFailed(idx, store.SendReasonSocket)
	}
}

// recoverProbe contains a panic to the single probe that caused it.
//
// The alternative is what smokeng did until now: one malformed reply, in one
// probe, against one of two hundred targets, ends the process — and takes the
// UI, the API and every other target's measurement with it. A gap in one
// series is the proportionate outcome, and the counter makes the gap
// attributable rather than mysterious.
//
// This is deliberately not a blanket recover. It sits on goroutines that hold
// no shared lock when they run, so recovering cannot leave a mutex held: a
// process that survives a panic into a deadlock is worse off than one that
// crashed, because systemd restarts a crash and cannot see a wedge.
func (e *Engine) recoverProbe(spec TargetSpec, what string) {
	r := recover()
	if r == nil {
		return
	}
	e.panics.Add(1)
	log.Printf("probe: %s (%s): %s panicked: %v\n%s",
		spec.label(), spec.Host, what, r, debug.Stack())
}

// recoverTarget contains a panic to the target loop that caused it, and
// arranges for that target to start measuring again.
//
// Descheduling is the point. Without it the loop would end, e.running would
// still hold the target, and reload would never restart it — the target would
// simply stop being measured, quietly, until somebody noticed the flat line.
func (e *Engine) recoverTarget(spec TargetSpec) {
	r := recover()
	if r == nil {
		return
	}
	e.panics.Add(1)
	log.Printf("probe: %s (%s): probe loop panicked: %v\n%s",
		spec.label(), spec.Host, r, debug.Stack())
	e.mu.Lock()
	if rt, ok := e.running[spec.key()]; ok && rt.spec == spec {
		rt.cancel()
		delete(e.running, spec.key())
	}
	e.mu.Unlock()
	log.Printf("probe: %s will be restarted within %s", spec.label(), specRefresh)
}
