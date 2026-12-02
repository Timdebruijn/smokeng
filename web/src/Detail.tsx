import { Fragment, useEffect, useRef, useState } from 'react'
import Plot from './Plot'
import SeriesPlot from './SeriesPlot'
import {
  fetchAlertEvents,
  fetchAlertRules,
  fetchAvailability,
  fetchFiringAlerts,
  fetchTargets,
  fetchSeries,
  icmpErrorName,
  probeErrorName,
  sendReasonLabel,
  sendReasonName,
  seriesFor,
  type Series,
  isUnset,
  type AgentInfo,
  type SeriesName,
  type AlertEvent,
  type AlertRule,
  type FiringAlert,
  type AvailabilityResponse,
  type SettingValue,
  type Target,
} from './api'
import { fmtLoss, fmtUs, fmtDuration } from './format'
import { Stat, StatusDot, ErrorText, NavLink, LivePill, ResetZoom, downloadCSV, useTimeWindow, PlotHelp, LogPill, SpanLabel, useCustomRange } from './shared'
import {
  RANGES,
  agentCannotMeasureNote,
  agentQuietNote,
  countedFlags,
  flagsIn,
  isV6,
  namedFlags,
  POSITIONAL_TITLE,
  positionalCount,
  STATUS_LABEL,
  rangeWords,
  rowStatus,
  STATUS_COLOR,
  worstStatus,
  afterName,
  alertKey,
  logSearch,
  parseLog,
  rulesCovering,
  seriesLabel,
  shownFamilies,
  summarise,
  type Family,
  type FamilyChoice,
} from './util'

// `types` limits a row to the probe types it means something for, the same way
// the admin form does. A packet size on an http target is not a setting with
// an unusual value; it is a setting that does nothing, and listing it under
// "effective settings" would claim otherwise.
// The key of one family's figures: empty for the one series of a single-family target.
const familyKey = (f?: Family) => f ?? ''

const SETTING_LABELS: {
  key: keyof Target['settings']
  label: string
  unit?: string
  types?: string[]
  // When present, renders the effective value itself (unit included); used where
  // a bare number would mislead, e.g. retention 0 meaning "forever", not "0s".
  //
  // Typed to the union a setting's effective value can actually hold. It was
  // (v: number) => string with an `as number` at the call site, which made the
  // compiler agree with a claim that was false the moment a string-valued
  // setting got a renderer — the assertion silenced exactly the check that
  // would have caught it.
  render?: (v: number | string | boolean) => string
}[] = [
  { key: 'probe_type', label: 'Probe type' },
  { key: 'interval_s', label: 'Interval', render: (v) => fmtDuration(Number(v)) },
  { key: 'pings_per_interval', label: 'Pings per interval' },
  { key: 'probe_mode', label: 'Probe mode' },
  { key: 'burst_gap_ms', label: 'Burst gap', unit: 'ms' },
  { key: 'timeout_ms', label: 'Timeout', unit: 'ms' },
  { key: 'packet_size', label: 'Packet size', unit: 'bytes', types: ['icmp', 'irtt'] },
  { key: 'probe_port', label: 'Port', types: ['dns', 'tcp', 'http', 'https', 'irtt', 'ntp', 'doh'] },
  { key: 'dns_query', label: 'DNS query', types: ['dns', 'doh'] },
  { key: 'dns_rr_type', label: 'DNS record type', types: ['dns', 'doh'] },
  { key: 'http_path', label: 'HTTP path', types: ['http', 'https', 'doh'] },
  { key: 'tls_skip_verify', label: 'Skip TLS verification', types: ['https', 'doh'] },
  { key: 'dscp', label: 'DSCP' },
  { key: 'agents', label: 'Agents' },
  { key: 'trace_interval_s', label: 'Path discovery', render: (v) => (v === 0 ? 'off' : fmtDuration(Number(v))) },
  {
    key: 'retention_s',
    label: 'Retention',
    render: (v) => (v === 0 ? 'forever' : fmtDuration(Number(v))),
  },
  {
    key: 'graph_series',
    label: 'Extra graphs',
    render: (v) => {
      const raw = String(v).trim()
      if (raw === 'all') return 'every series that has data'
      if (raw === '') return 'none'
      return raw.split(/\s+/).join(', ')
    },
  },
  {
    key: 'positional_loss',
    label: 'Positional loss',
    render: (v) => (v === 'flag_only' ? 'flag only' : 'excluded from loss rules'),
  },
]

/**
 * One target, at length: what it measured, under what settings, watched by
 * which rules, from where.
 *
 * The four figures at the top are computed from the same samples the plot
 * draws — the pooled distribution over the window on screen, not a summary the
 * server pre-chewed. p95 and the spread are there because they are the two
 * numbers a median cannot tell you, and the reason this project keeps whole
 * distributions in the first place.
 */
export default function Detail({
  target,
  agents,
  family,
  version,
  onBack,
  onEdit,
}: {
  target: Target
  agents: AgentInfo[]
  family: FamilyChoice
  version?: string
  onBack: () => void
  onEdit: () => void
}) {
  const { rangeS, from, to, refreshKey, live, zoom, setZoom, pickRange, onZoomOut, toggleLive } = useTimeWindow()
  const [logScale, setLogScale] = useState(() => parseLog(location.search))
  // After the window's own write (the hook's effect is declared first), as on Graphs.
  useEffect(() => {
    const next = logSearch(location.search, logScale)
    if (next !== location.search) history.replaceState(history.state, '', location.pathname + next + location.hash)
  }, [logScale, rangeS, zoom])
  const { toggle: customToggle, form: customForm } = useCustomRange(from, to, setZoom)
  // Per family, under the key familyKey gives: a both target has two sets of figures.
  // With what the one pooled column says beyond the figures: the window's
  // commonest probe error, ICMP error and send reason, and how many intervals
  // were flagged as positional loss.
  const [stats, setStats] = useState<Record<string, (ReturnType<typeof summarise> & WindowCodes) | null>>({})

  const probeType = String(target.settings.probe_type.effective || 'icmp')
  const agentNames = (target.settings.agents.effective || 'local').split(/\s+/).filter(Boolean)
  const byName = new Map(agents.map((a) => [a.name, a.id]))
  // Null rather than 0: falling back to the local prober would show one
  // vantage point's measurements under another's name.
  const agentId = byName.get(agentNames[0]) ?? null
  // Every agent the target is assigned, not only the one drawn first: a silent
  // second vantage point is as much a reason for missing data.
  const quiet = agentNames
    .map((n) => agents.find((a) => a.name === n))
    .map((a) => (a ? agentQuietNote(a) : null))
    .filter((q) => q !== null)
  // An agent that predates this target's probe type is not sent the target, so
  // there is nothing to wait for from it.
  const cannot = agentNames.flatMap((n) => {
    const a = agents.find((x) => x.name === n)
    return a?.cannot_measure?.includes(probeType) ? [agentCannotMeasureNote(a, probeType)] : []
  })
  // One entry (family unset) for a single-family target; v4 then v6 for a both
  // target, less what the filter hides.
  const families = shownFamilies(target, family)
  const familiesKey = families.map(familyKey).join()

  useEffect(() => {
    if (agentId === null) return
    let cancelled = false
    for (const f of families) {
      // One column: the server pools the whole window, so these are taken over
      // every sample in it (its 256 quantiles past that many), at any length.
      fetchSeries(target.id, agentId, from, to, 1, f)
        .then((s) => !cancelled && setStats((o) => ({ ...o, [familyKey(f)]: { ...summarise(s), ...windowCodes(s) } })))
        .catch(() => !cancelled && setStats((o) => ({ ...o, [familyKey(f)]: null })))
    }
    return () => {
      cancelled = true
    }
    // familiesKey stands for families, which is a new array on every render.
  }, [target.id, agentId, familiesKey, from, to])
  const shownStats = agentId === null ? [] : families.map((f) => stats[familyKey(f)]).filter((s) => s != null)
  // The same status, and the same colour, as this target's row on the overview:
  // a row that is yellow there for its flags must not turn green here.
  const status = worstStatus(shownStats.map((s) => rowStatus(s, countedFlags(s.flags, probeType))))

  return (
    <section className="detail">
      <NavLink className="pill" route={{ view: 'graphs', detailId: null }} onGo={onBack}>
        <span aria-hidden="true">←</span> Back to graphs
      </NavLink>

      <div className="detail-head">
        <StatusDot
          background={STATUS_COLOR[status]}
          label={STATUS_LABEL[status]}
        />
        <h1>{target.title ?? target.path}</h1>
        {/* The probe type belongs on the identity line, not buried in the
            settings table: two targets with the same host and family are
            different measurements if one is icmp and the other https, and the
            graphs beneath them are not comparable. */}
        <code className="host">
          {target.host} · {target.address_family} · {probeType}
        </code>
        <span className="spacer" />
        <NavLink className="pill" route={{ view: 'targets', detailId: null }} onGo={onEdit}>
          Edit in Targets
        </NavLink>
      </div>

      {/* On the page where the graph is actually read, because the number
          beside it means less than it looks: something answered, not
          necessarily the service this target names. */}
      {(probeType === 'https' || probeType === 'doh') && target.settings.tls_skip_verify.effective === true && (
        <p className="hint warn-line">
          Certificates are not verified for this target.
        </p>
      )}

      {/* Why the graphs below are empty: the prober refuses this target as
          configured, and the log is the only other place that says so. */}
      {target.not_measured && (
        <p className="hint warn-line">This target is not being measured: {target.not_measured}.</p>
      )}

      {/* Before the figures, because it is why they stop: an agent that is not
          reporting leaves "no data" behind it, which says nothing on its own. */}
      {[...quiet, ...cannot].map((q) => (
        <p key={q} className="hint warn-line">
          {q}.
        </p>
      ))}

      {families.length === 0 ? (
        <p className="hint">This target's series are hidden by the family filter.</p>
      ) : (
        families.map((f) => {
          const st = agentId === null ? null : stats[familyKey(f)]
          return (
            <Fragment key={familyKey(f)}>
              {f && <p className="family-label">{f}</p>}
              <FlagNotes
                flags={st ? flagsIn(st.flags, probeType) : []}
                v6={isV6(f, target)}
                codes={st ?? NO_CODES}
                rangeS={rangeS}
                zoomed={zoom !== null}
              />
              <div className="stat-grid">
                <Stat label="Median" value={st?.median != null ? fmtUs(st.median) : '—'} />
                <Stat label="p95" value={st?.p95 != null ? fmtUs(st.p95) : '—'} />
                <Stat
                  label="Spread (p95−p5)"
                  value={st?.spread != null ? fmtUs(st.spread) : '—'}
                  hint="The width of the distribution. A link whose median is unchanged but whose spread has tripled is degrading."
                />
                <Stat
                  label="Loss"
                  // Nothing sent in the window (no address, no route) is no data, not a
                  // loss of 0%.
                  value={st && st.sent > 0 ? fmtLoss(st.loss) : '—'}
                  tone={st && st.loss > 0 ? 'bad' : undefined}
                />
              </div>
            </Fragment>
          )
        })
      )}

      {families.length > 0 && (
      <div className="card detail-plot">
        <div className="detail-plot-head">
          <span className="hint small">
            {/* Not "measured" when nobody is measuring it: the notice below
                says the assigned agent is not enrolled, and a header claiming
                a measurement over it would contradict it. */}
            {agentId === null
              ? 'not measured'
              : `${agentNames.length > 1 ? `from ${agentNames[0]}` : 'measured'} · pooled over this window`}
          </span>
          <span className="spacer" />
          <div className="range-group" role="group" aria-label="Time range">
            {RANGES.map((r) => (
              <button
                key={r.label}
                className={!zoom && r.seconds === rangeS ? 'pill active' : 'pill'}
                aria-pressed={!zoom && r.seconds === rangeS}
                onClick={() => pickRange(r.seconds)}
              >
                {r.label}
              </button>
            ))}
          </div>
          <LogPill logScale={logScale} onToggle={setLogScale} />
          <LivePill live={live} onToggle={toggleLive} />
          {customToggle}
          <button className="pill" onClick={onZoomOut} title="Show twice as much time">
            zoom out
          </button>
          <PlotHelp version={version}>
            15m to 30d choose the window. live follows the present. custom: choose the start and the end of the window yourself. zoom out: show twice as much time. To zoom in, drag on the plot, or press Enter on it when it has the keyboard focus.
          </PlotHelp>
          <SpanLabel from={from} to={to} />
          {zoom ? (
            <ResetZoom onReset={() => setZoom(null)} />
          ) : (
            // Only where there is a plot to drag on.
            agentId !== null && <span className="hint small">drag on a plot to zoom</span>
          )}
          {customForm}
        </div>
        {agentId === null ? (
          <p className="hint">
            Assigned to <code>{agentNames.join(' ')}</code>, which is not enrolled — so nothing is
            measuring this target.
          </p>
        ) : (
          // The families one under the other, v4 first, each with its own
          // extra series and route marks; they share the window and, through
          // the crosshair bus, the cursor.
          families.map((f) => (
            <Fragment key={familyKey(f)}>
              {/* Named on the plot itself: the stat rows above carry the
                  family too, but two plots told apart only by which comes
                  first are not told apart. */}
              {f && <p className="family-label">{f}</p>}
              <Plot
                target={target}
                agentId={agentId}
                family={f}
                from={from}
                to={to}
                refreshKey={refreshKey}
                logScale={logScale}
                onZoom={(zf, zt) => setZoom({ from: zf, to: zt })}
              />
              {selectedSeries(target).map((name) => (
                <SeriesPlot
                  key={name}
                  targetId={target.id}
                  targetName={target.title ?? target.path}
                  agentId={agentId}
                  family={f}
                  name={name}
                  from={from}
                  to={to}
                />
              ))}
            </Fragment>
          ))
        )}
      </div>
      )}

      {families.length > 0 && <AvailabilityPanel target={target} families={families} />}

      <div className="detail-columns">
        <div className="card panel">
          <h2>Effective settings</h2>
          <dl className="plain-list">
            {SETTING_LABELS.filter(
              (s) => !s.types || s.types.includes(probeType),
            ).map((s) => {
              const v = target.settings[s.key] as SettingValue<number | string | boolean>
              return (
                <div key={s.key} className="setting-line">
                  <dt className="setting-label">{s.label}</dt>
                  <dd>
                    <span className="mono">
                      {/* An unset optional setting has no value to print; an empty
                          cell would read as a blank the page failed to fill. */}
                      {isUnset(v)
                        ? '—'
                        : s.render
                          ? s.render(v.effective)
                          : String(v.effective)}
                      {!isUnset(v) && s.unit && !s.render && <span className="unit">{s.unit}</span>}
                    </span>
                    <span className="spacer" />
                    <span className={v.source === 'local' ? 'chip local' : 'chip'}>
                      {isUnset(v)
                        ? 'not set anywhere'
                        : v.source === 'local'
                          ? 'set here'
                          : v.source === 'outside'
                            ? 'from outside your scope'
                            : `inherited from ${v.source.path}`}
                    </span>
                  </dd>
                </div>
              )
            })}
          </dl>
        </div>

        <div className="detail-side">
          <AlertsPanel key={target.id} target={target} refreshKey={refreshKey} />

          <div className="card panel">
            <h2>Measured by</h2>
            <div className="pill-row">
              {agentNames.map((n) => (
                <span key={n} className="agent">
                  {n}
                </span>
              ))}
            </div>
            <p className="hint small">
              Each vantage point is its own series. Two that disagree is the finding, not something
              to average away.
            </p>
          </div>
        </div>
      </div>
    </section>
  )
}

const EVENTS_SHOWN = 10

// The Alerts screen's unit rule: a shape figure has none, and the firing list
// does not carry the mode, so a z-score is not given "ms" either.
const metricUnit = (metric: string) => (metric === 'bimodality' || metric === 'shape' ? '' : 'ms')

/** One firing series of a rule, as a line of its own: the state in words, then the figures. */
function FiringLine({ a }: { a: FiringAlert }) {
  const muted = a.acked || a.silenced
  return (
    <div className="alert-state">
      <span className="dot" style={{ background: muted ? 'var(--dim)' : 'var(--bad)' }} aria-hidden="true" />
      <span>
        {a.silenced ? 'silenced' : a.acked ? 'acknowledged' : 'firing'}
        {afterName(seriesLabel(a.agent, a.family))}: {a.metric} is{' '}
        {a.metric === 'loss' ? fmtLoss(a.value) : `${a.value.toFixed(2)}${metricUnit(a.metric)}`}
        {a.since ? `, since ${new Date(a.since * 1000).toLocaleString()}` : ''}
        {a.silenced && a.silenced_until ? `, silenced until ${new Date(a.silenced_until * 1000).toLocaleString()}` : ''}
      </span>
    </div>
  )
}

/**
 * Which alert rules cover this target, where they come from, whether each is
 * firing for it now, and what it did lately. Read-only: acting on an alert is
 * the Alerts screen's job. It follows the screen's refresh, which pauses with
 * the live toggle. Keyed by the target, so nothing of another one carries over.
 */
function AlertsPanel({ target, refreshKey }: { target: Target; refreshKey: number }) {
  // The tree and the rules change rarely: they are loaded until that has
  // succeeded once, then left alone. What is firing is read on every refresh;
  // the events only when this target's firing state changes, which is when a
  // new one can exist (the store has no index on target, so each read can walk
  // the whole table).
  const [defs, setDefs] = useState<{ nodes: Target[]; rules: AlertRule[] } | null>(null)
  const [firing, setFiring] = useState<FiringAlert[] | null>(null)
  const [events, setEvents] = useState<AlertEvent[] | null>(null)
  const [defsFailed, setDefsFailed] = useState(false)
  const [firingFailed, setFiringFailed] = useState(false)
  const [eventsFailed, setEventsFailed] = useState(false)

  const haveDefs = defs !== null
  useEffect(() => {
    if (haveDefs) return
    let cancelled = false
    Promise.all([fetchTargets(), fetchAlertRules()])
      .then(([nodes, rules]) => {
        if (cancelled) return
        setDefs({ nodes, rules })
        setDefsFailed(false)
      })
      .catch(() => !cancelled && setDefsFailed(true))
    return () => {
      cancelled = true
    }
  }, [haveDefs, refreshKey])

  useEffect(() => {
    let cancelled = false
    fetchFiringAlerts()
      .then((f) => {
        if (cancelled) return
        setFiring(f.alerts ?? [])
        setFiringFailed(false)
      })
      .catch(() => !cancelled && setFiringFailed(true))
    return () => {
      cancelled = true
    }
  }, [target.id, refreshKey])

  const mine = (firing ?? []).filter((a) => a.target_id === target.id)
  const eventsKey = mine.map((a) => `${alertKey(a)}/${a.acked}/${a.silenced}`).join()
  useEffect(() => {
    let cancelled = false
    fetchAlertEvents(EVENTS_SHOWN, target.id)
      .then((e) => {
        if (cancelled) return
        setEvents(e)
        setEventsFailed(false)
      })
      .catch(() => !cancelled && setEventsFailed(true))
    return () => {
      cancelled = true
    }
  }, [target.id, eventsKey])

  if (!defs || !firing) {
    const failed = defsFailed || firingFailed
    return (
      <div className="card panel" aria-busy={!failed}>
        <h2>Alerts on this target</h2>
        {failed ? <ErrorText>Could not load the alerts.</ErrorText> : <p className="hint small">Loading…</p>}
      </div>
    )
  }

  const covering = rulesCovering(target.id, defs.nodes, defs.rules)
  const fromPath = defs.nodes.find((n) => n.id === covering.from)?.path ?? ''
  const origin = covering.from === target.id ? 'set here' : `from ${fromPath}`
  // Firing for this target under a rule the list above does not have: a rule on
  // a node this caller cannot see. It is theirs to know about, without an origin.
  const listed = new Set(covering.rules.map((r) => r.id))
  const unlisted = mine.filter((a) => !listed.has(a.rule_id))

  return (
    <div className="card panel">
      <h2>Alerts on this target</h2>
      {firingFailed && <ErrorText>Could not refresh; this is the last state loaded.</ErrorText>}
      {covering.rules.length === 0 && unlisted.length === 0 && (
        <p className="hint small">No alert rule applies to this target.</p>
      )}
      {covering.rules.length > 0 && (
        <p className="hint small">
          {covering.from === target.id
            ? 'Set on this target, so rules further up do not apply to it.'
            : `This target has no rules of its own, so it uses the ones ${origin}.`}
        </p>
      )}
      {(covering.rules.length > 0 || unlisted.length > 0) && (
        <ul className="plain-list" role="list">
          {covering.rules.map((r) => {
            const lines = mine.filter((a) => a.rule_id === r.id)
            return (
              <li key={r.id} className="rule-line">
                <div>
                  <span className="rule-name">{r.name}</span>
                  <span className="hint small">
                    {' · '}
                    {r.describes} · {origin}
                    {!r.enabled && ' · disabled, so it never fires'}
                  </span>
                  {lines.length > 0 ? (
                    lines.map((a) => <FiringLine key={alertKey(a)} a={a} />)
                  ) : !target.enabled || !r.enabled ? (
                    <div className="alert-state">
                      <span className="dot" style={{ background: 'var(--dim)' }} aria-hidden="true" />
                      {!target.enabled ? 'not evaluated: this target is disabled' : 'not evaluated'}
                    </div>
                  ) : (
                    <div className="alert-state">
                      <span className="dot" style={{ background: 'var(--good)' }} aria-hidden="true" />
                      not firing
                    </div>
                  )}
                </div>
              </li>
            )
          })}
          {unlisted.map((a) => (
            <li key={alertKey(a)} className="rule-line">
              <div>
                <span className="rule-name">{a.rule}</span>
                <span className="hint small">
                  {' · '}
                  {a.describes}
                </span>
                <FiringLine a={a} />
              </div>
            </li>
          ))}
        </ul>
      )}
      <h3>Recent history</h3>
      {events === null ? (
        <p className="hint small">{eventsFailed ? 'Could not load the history.' : 'Loading…'}</p>
      ) : events.length === 0 ? (
        <p className="hint small">Nothing has fired or cleared for this target.</p>
      ) : (
        <ul className="plain-list" role="list">
          {events.map((e) => (
            <li key={e.id} className="rule-line">
              <span className="dot-label">
                <span className="dot" style={{ background: e.firing ? 'var(--bad)' : 'var(--good)' }} aria-hidden="true" />
                {e.firing ? 'fired' : 'cleared'}
              </span>
              <span>
                <strong>{e.rule}</strong>
                <span className="hint small">{afterName(e.family)}</span>
              </span>
              <span className="mono">{new Date(e.ts * 1000).toLocaleString()}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

const AVAIL_PERIODS: { label: string; seconds: number }[] = [
  { label: '24h', seconds: 86400 },
  { label: '7d', seconds: 7 * 86400 },
  { label: '30d', seconds: 30 * 86400 },
]

// A duration in seconds as the coarse "2d 3h 12m" an operator reads at a glance.
function fmtDur(s: number): string {
  if (s <= 0) return '0'
  const d = Math.floor(s / 86400)
  const h = Math.floor((s % 86400) / 3600)
  const m = Math.floor((s % 3600) / 60)
  const parts: string[] = []
  if (d) parts.push(`${d}d`)
  if (h) parts.push(`${h}h`)
  if (m && !d) parts.push(`${m}m`)
  if (parts.length === 0) parts.push(`${s}s`)
  return parts.join(' ')
}

function pct(x: number): string {
  return `${(x * 100).toFixed(x >= 0.9995 ? 3 : 2)}%`
}

/**
 * Availability over a period, per vantage point. It reports availability and
 * coverage as two numbers on purpose: uptime is computed only over intervals
 * there is data for, and coverage says how much of the period that was, so a
 * figure taken over a half-measured window cannot pass for one taken over a full
 * one. A gap is unknown time — never counted as up, and never as down.
 */
/**
 * Which extra distributions this target draws, from its resolved graph_series.
 *
 * "all" is the default and means every series that has data — which is decided
 * by the data, not here: a series nothing measured is dropped by the fetch, and
 * SeriesPlot says so rather than drawing an empty graph.
 *
 * An unrecognised name is dropped rather than treated as "all". The setting is
 * validated at every write path, so one reaching this component means the value
 * came from somewhere that skipped validation, and inventing panels the
 * operator did not ask for is not a safer answer than showing fewer.
 */
function selectedSeries(target: Target): SeriesName[] {
  // Only the probe types that measure a series are offered it. Offering them on
  // an ICMP target would stack panels saying "not measured" under every graph
  // in the tree, which reads as a fault rather than as a probe type that has no
  // such measure — and buries the one case where "not measured" is worth
  // reading: an irtt peer that returns no timestamps, or an agent that predates
  // the http phases.
  const offered = seriesFor(String(target.settings.probe_type?.effective ?? 'icmp'))
  const raw = (target.settings.graph_series?.effective ?? 'all').trim()
  if (raw === 'all') return offered
  if (raw === '') return []
  const want = new Set(raw.split(/\s+/))
  return offered.filter((n) => want.has(n))
}

function AvailabilityPanel({ target, families }: { target: Target; families: (Family | undefined)[] }) {
  const [periodS, setPeriodS] = useState(7 * 86400)
  const [strict, setStrict] = useState(true) // strict = down only at 100% loss
  // One response per family: a single unset one for a single-family target.
  const [data, setData] = useState<{ family?: Family; res: AvailabilityResponse }[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const familiesKey = families.map(familyKey).join()
  const reportOf = useRef(familiesKey)

  useEffect(() => {
    let cancelled = false
    setLoading(true)
    // When the families shown change, the report on screen is of the ones
    // shown a moment ago: drop it. For another period or threshold the old
    // report stays up until the new one is in, as it always did.
    if (reportOf.current !== familiesKey) {
      reportOf.current = familiesKey
      setData(null)
    }
    const to = Math.floor(Date.now() / 1000)
    const from = to - periodS
    Promise.all(
      families.map((family) =>
        fetchAvailability(target.id, from, to, strict ? 100 : 50, family).then((res) => ({ family, res })),
      ),
    )
      .then((d) => {
        if (cancelled) return
        setData(d)
        setError(null)
      })
      .catch((e: Error) => !cancelled && setError(e.message))
      .finally(() => !cancelled && setLoading(false))
    return () => {
      cancelled = true
    }
    // familiesKey stands for families, which is a new array on every render.
  }, [target.id, periodS, strict, familiesKey])

  const exportCSV = () => {
    if (!data) return
    // A family column only where there is more than one family to tell apart,
    // so the file of a single-family target is what it always was.
    const withFamily = data.some((d) => d.family)
    const rows: (string | number)[][] = [
      ['target', ...(withFamily ? ['family'] : []), 'agent', 'availability', 'coverage', 'up_s', 'down_s', 'unknown_s', 'outages'],
    ]
    for (const { family, res } of data) {
      for (const a of res.agents) {
        const r = a.report
        rows.push([
          res.target,
          ...(withFamily ? [family ?? ''] : []),
          a.agent,
          r.availability,
          r.coverage,
          r.up_s,
          r.down_s,
          r.unknown_s,
          r.downtime.length,
        ])
      }
    }
    const name = `availability-${data[0].res.target.replace(/[^\w-]+/g, '_')}.csv`
    downloadCSV(name, rows)
  }

  return (
    <section className="card section-card" aria-busy={loading}>
      <div className="section-card-head">
        <h2 className="section-card-title">Availability</h2>
        <span className="spacer" />
        <span className="pill-row" role="group" aria-label="Availability period">
          {AVAIL_PERIODS.map((p) => (
            <button
              key={p.label}
              className={p.seconds === periodS ? 'pill active' : 'pill'}
              aria-pressed={p.seconds === periodS}
              onClick={() => setPeriodS(p.seconds)}
            >
              {p.label}
            </button>
          ))}
          <button
            className="pill"
            title="What counts as down: a total blackout, or heavy loss too"
            onClick={() => setStrict((v) => !v)}
          >
            down: {strict ? '100% loss' : '>50% loss'}
          </button>
          <button className="pill" onClick={exportCSV} disabled={!data || data.length === 0}>
            Download CSV
          </button>
        </span>
      </div>

      {error && <ErrorText>{error}</ErrorText>}
      {loading && !data ? (
        <p className="hint">Loading…</p>
      ) : !data || data.every((d) => d.res.agents.length === 0) ? (
        <p className="hint">No vantage point is measuring this target.</p>
      ) : (
        data.flatMap(({ family, res }) =>
          res.agents.map((a) => ({ family, a })),
        ).map(({ family, a }) => {
          const r = a.report
          return (
            <div key={`${a.agent_id}${family ? `-${family}` : ''}`} className="avail-agent">
              <div className="avail-head">
                <span className="agent">{seriesLabel(a.agent, family)}</span>
                {!r.has_data && <span className="hint small">no data in this period</span>}
              </div>
              {r.has_data && (
                <>
                  <div className="stat-grid">
                    <Stat
                      label="Availability"
                      value={pct(r.availability)}
                      hint="Uptime over the intervals there is data for"
                      tone={r.availability < 0.999 ? 'bad' : undefined}
                    />
                    <Stat
                      label="Coverage"
                      value={pct(r.coverage)}
                      hint="How much of the period was actually measured — the rest is unknown, not up"
                      tone={r.coverage < 0.9 ? 'bad' : undefined}
                    />
                    <Stat label="Downtime" value={fmtDur(r.down_s)} />
                    <Stat label="Unknown" value={fmtDur(r.unknown_s)} />
                  </div>
                  {r.downtime.length === 0 ? (
                    <p className="hint small">No outages in this period.</p>
                  ) : (
                    <details className="hint">
                      <summary>
                        {r.downtime.length} outage(s), {fmtDur(r.down_s)} total
                      </summary>
                      <table className="alerts">
                        <caption className="visually-hidden">Outages</caption>
                        <thead className="visually-hidden">
                          <tr>
                            <th scope="col">Start</th>
                            <th scope="col">End</th>
                            <th scope="col">Duration</th>
                          </tr>
                        </thead>
                        <tbody>
                          {r.downtime.map((e, i) => (
                            <tr key={i}>
                              <td className="mono">{new Date(e.start_ts * 1000).toLocaleString()}</td>
                              <td className="dim mono">→ {new Date(e.end_ts * 1000).toLocaleString()}</td>
                              <td>{fmtDur(e.duration_s)}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </details>
                  )}
                </>
              )}
            </div>
          )
        })
      )}
    </section>
  )
}

/**
 * Which quality flags the intervals in the window carried, and what each means.
 * The figures are read from one column pooled over the whole window, which says
 * which flags occurred but not how often: the badges beside the graph count
 * them once the window is short enough to show intervals one by one.
 */
/** What a one-column read of the window says beyond its figures. */
interface WindowCodes {
  probeError: number | null
  icmpError: number | null
  sendError: number | null
  positional: number
}

const NO_CODES: WindowCodes = { probeError: null, icmpError: null, sendError: null, positional: 0 }

/**
 * A window too short to pool comes back raw, at most one interval: the codes
 * are then that interval's, and positional loss is whether it was flagged.
 */
function windowCodes(s: Series): WindowCodes {
  return {
    probeError: s.probeErrors[0] ?? null,
    icmpError: s.icmpErrors[0] ?? null,
    sendError: s.sendErrors[0] ?? null,
    positional: s.pooled ? (s.pooled.positional[0] ?? 0) : positionalCount(s).count,
  }
}

function FlagNotes({
  flags: allFlags,
  codes,
  v6,
  rangeS,
  zoomed,
}: {
  flags: { label: string; title: string }[]
  codes: WindowCodes
  v6: boolean
  rangeS: number
  zoomed: boolean
}) {
  const { probeError, icmpError, sendError, positional } = codes
  // Named, where the read says which, instead of "ICMP errors" and "not sent".
  const flags = namedFlags(allFlags, icmpError !== null, sendError !== null)
  if (flags.length === 0 && probeError === null && icmpError === null && sendError === null && positional === 0) {
    return null
  }
  return (
    <div className="warn-line flag-notes">
      <p>
        <strong>Recorded {zoomed ? 'in the zoomed window' : `in the last ${rangeWords(rangeS)}`}</strong>. The
        badges above the graph count the intervals; zoom in to see which intervals they are.
      </p>
      <ul>
        {flags.map((f) => (
          <li key={f.label}>
            <strong>{f.label}</strong>: {f.title}
          </li>
        ))}
        {icmpError !== null && (
          <li>
            <strong>{icmpErrorName(icmpError, v6)}</strong>: the commonest ICMP error probes were refused with, rather
            than going unanswered.
          </li>
        )}
        {sendError !== null && (
          <li>
            {/* Not "they count as lost": with no address or no route nothing was
                sent at all, and those intervals are gaps (docs/probes.md). */}
            <strong>not sent: {sendReasonLabel(sendError)}</strong>, the commonest reason probes never went out:{' '}
            {sendReasonName(sendError)}.
          </li>
        )}
        {probeError !== null && (
          <li>
            <strong>{probeErrorName(probeError)}</strong>: the commonest reason probes failed at the service. Those
            probes count as lost, and the loss figure below includes them.
          </li>
        )}
        {positional > 0 && (
          <li>
            <strong>positional loss</strong> in {positional} {positional === 1 ? 'interval' : 'intervals'}:{' '}
            {POSITIONAL_TITLE}
          </li>
        )}
      </ul>
    </div>
  )
}
