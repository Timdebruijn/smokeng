import { Fragment, useCallback, useEffect, useState } from 'react'
import {
  fetchAgents,
  fetchAlertEvents,
  fetchFiringAlerts,
  fetchSeries,
  fetchTargets,
  type AgentInfo,
  type AlertEvent,
  type FiringAlert,
  type Target,
} from './api'
import { fmtLoss, fmtUs } from './format'
import { Stat, StatusDot, ErrorText, LivePill, NavLink, useLiveRefresh, TargetLink } from './shared'
import {
  afterName,
  alertKey,
  countedFlags,
  agentQuietNote,
  seriesNotes,
  noDataNote,
  overviewState,
  isV6,
  groupRows,
  STATUS_COLOR,
  orderedTargets,
  rowStatus,
  worstStatus,
  showsFamily,
  measurementLabel,
  minMax,
  seriesKey,
  seriesLabel,
  REFRESH_MS,
  resolveSeries,
  summarise,
  type Family,
  type FamilyChoice,
} from './util'

const WINDOW_S = 3600

const COLLAPSED_KEY = 'smokeng.overview.collapsed'

function loadCollapsed(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(COLLAPSED_KEY) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

const STATUS_WORD = { nodata: 'no data', loss: 'loss', flagged: 'flagged', ok: 'ok' }

interface Row {
  target: Target
  // null means the target's configured agent name(s) never resolved to an
  // enrolled agent — there is nothing to query, not just nothing queried yet.
  agentId: number | null
  agentName?: string
  family?: Family
  median: number | null
  p95: number | null
  loss: number
  // Totals behind `loss`, kept alongside it because loss alone can't tell a
  // reader apart from "we have nothing" — see the row rendering below.
  sent: number
  received: number
  flags: number
  // What the flags were, in words, for the row to say beside its square.
  notes: string[]
  spark: number[]
  // The read itself failed: nothing was learned, which is not "nothing measured".
  failed: boolean
}

/**
 * The state of everything, at a glance, over the last hour.
 *
 * Every figure here is computed from the samples themselves rather than from
 * anything the server summarised: the whole point of keeping distributions is
 * that a p95 remains available afterwards, so an overview that fell back to
 * averages would be arguing against the tool it belongs to.
 */
export default function Overview({
  family,
  onOpenDetail,
  canEdit,
  onOpenTargets,
}: {
  family: FamilyChoice
  onOpenDetail: (id: number) => void
  // Whether this user may add targets, and the way to the screen that does it.
  canEdit: boolean
  onOpenTargets: () => void
}) {
  // Every series, whatever the family filter says: the filter is applied to
  // what is drawn, so changing it shows the other rows at once instead of the
  // old ones until a refetch returns.
  const [all, setAll] = useState<Row[] | null>(null)
  // Targets that would have a row but for the family filter, to tell an empty
  // overview from one the filter emptied.
  const [targetCount, setTargetCount] = useState(0)
  const [firing, setFiring] = useState<FiringAlert[]>([])
  const [delivering, setDelivering] = useState(true)
  const [recent, setRecent] = useState<AlertEvent[]>([])
  const [error, setError] = useState<string | null>(null)
  const [collapsed, setCollapsed] = useState<string[]>(loadCollapsed)

  // Bumped on a timer to re-run the effect below. Relying on the effect's own
  // cleanup (which React runs before the next tick's effect body) to flip
  // `cancelled` on the previous tick is what stops a slow, stale request from
  // landing after a faster, newer one already painted the screen — the same
  // pattern Graphs (App.tsx) uses for the same reason.
  const [refreshTick, setRefreshTick] = useState(0)

  const toggle = (path: string) => {
    const next = collapsed.includes(path) ? collapsed.filter((p) => p !== path) : [...collapsed, path]
    setCollapsed(next)
    try {
      localStorage.setItem(COLLAPSED_KEY, JSON.stringify(next))
    } catch {
      // Private window or blocked storage: the choice just lasts until reload.
    }
  }

  const bump = useCallback(() => setRefreshTick((t) => t + 1), [])
  const { live, toggleLive } = useLiveRefresh(bump, REFRESH_MS)

  useEffect(() => {
    let cancelled = false

    const load = async () => {
      try {
        const [targets, agents] = await Promise.all([fetchTargets(), fetchAgents()])
        const byName = new Map(agents.map((a: AgentInfo) => [a.name, a.id]))
        const pos = new Map(orderedTargets(targets).map((o, i) => [o.target.id, i]))
        const leaves = targets
          .filter((t) => t.host !== null && t.enabled && !t.hidden)
          .sort((a, b) => (pos.get(a.id) ?? 0) - (pos.get(b.id) ?? 0))
        const now = Math.floor(Date.now() / 1000)

        // One row per (target, agent, family), not per target. A target measured
        // from two places, or over two families, is two measurements, and collapsing them here would hide
        // exactly the disagreement a second vantage point exists to reveal —
        // including its quality flags.
        const series = leaves.flatMap((t) => resolveSeries(t, byName, ', '))

        const agentById = new Map(agents.map((a: AgentInfo) => [a.id, a]))
        const built = await Promise.all(
          series.map(async (x) => {
            const none = { median: null, p95: null, loss: 0, sent: 0, received: 0, flags: 0, notes: [], spark: [], failed: false }
            if (x.agentId === null) return { ...x, ...none }
            // A silent agent explains a row with no data, and an old one with
            // little; said first, since it is the cause of what follows.
            const agent = agentById.get(x.agentId)
            const quiet = agent ? agentQuietNote(agent) : null
            try {
              const s = await fetchSeries(x.target.id, x.agentId, now - WINDOW_S, now, undefined, x.family)
              // Read without columns, so interval by interval: one row is one interval.
              const at = (ts: number) =>
                new Date(ts * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
              const notes = [
                // An empty window is not a problem to flag, but a blank row says
                // nothing; a target added a minute ago looks exactly like this.
                ...(s.ts.length === 0 ? [noDataNote(Number(x.target.settings.interval_s.effective))] : []),
                ...seriesNotes(s, x.target.settings.probe_type.effective, at, isV6(x.family, x.target)),
              ]
              return { ...x, ...summarise(s), failed: false, notes: quiet ? [quiet, ...notes] : notes, spark: sparkOf(s) }
            } catch {
              // Not "no data": nothing was learned about the series at all. A
              // silent agent stays first, being the likelier cause.
              const unread = 'could not be read'
              return { ...x, ...none, failed: true, notes: quiet ? [quiet, unread] : [unread] }
            }
          }),
        )
        if (!cancelled) {
          setAll(built)
          setTargetCount(leaves.length)
        }
      } catch (e) {
        if (!cancelled) setError((e as Error).message)
      }
    }

    void load()
    void fetchAlertEvents(6)
      .then((e) => !cancelled && setRecent(e))
      .catch(() => undefined)
    void fetchFiringAlerts()
      .then((r) => {
        if (cancelled) return
        setFiring(r.alerts)
        setDelivering(r.delivering)
      })
      .catch(() => undefined)

    return () => {
      cancelled = true
    }
  }, [refreshTick])

  const rows = all && all.filter((r) => showsFamily(family, r.target, r.family))
  // A series nothing was sent on has loss 0 only because there was nothing to
  // lose; it must not read as a clean worst case.
  const state = rows && overviewState(targetCount, rows)
  const worst = rows?.reduce((a, r) => Math.max(a, r.loss), 0) ?? 0
  // The userspace pair on tcp, http(s) and irtt is not counted: see countedFlags.
  const counted = (r: { flags: number; target: Target }) =>
    countedFlags(r.flags, r.target.settings.probe_type.effective)
  const flagged = rows?.filter((r) => counted(r) !== 0).length ?? 0
  const groups = groupRows(rows ?? [])
  // No headers when nothing is grouped: the list reads as it always did.
  const grouped = groups.some((g) => g.path !== '')
  const measured = rows?.filter((r) => r.spark.length > 0).length ?? 0

  return (
    <section>
      <div className="page-head">
        <h1>Network overview</h1>
        <span className="live-note">
          <LivePill live={live} onToggle={toggleLive} />
          last hour
        </span>
      </div>

      {error && <ErrorText>{error}</ErrorText>}

      <div className="stat-grid">
        <Stat label="Series" value={rows ? String(rows.length) : '—'} sub={`${measured} reporting`} />
        <Stat
          label="Firing"
          value={String(firing.length)}
          // An acknowledged alert is still firing, so it counts here — but it
          // no longer "needs attention", and the tone drops to neutral once
          // every firing alert has been seen, so the overview stops shouting
          // about something an operator is already handling.
          sub={
            firing.length === 0
              ? state === 'unmeasured'
                ? 'nothing measured'
                : 'all quiet'
              : firing.every((a) => a.acked)
                ? 'all acknowledged'
                : `${firing.filter((a) => !a.acked).length} need attention`
          }
          tone={firing.some((a) => !a.acked) ? 'bad' : undefined}
        />
        <Stat
          label="Worst loss"
          value={state === 'measured' ? fmtLoss(worst) : '—'}
          sub={
            state === 'unmeasured' ? 'nothing measured' : state === 'unread' ? 'could not be read' : 'in the last hour'
          }
          tone={worst > 0 ? 'bad' : undefined}
        />
        <Stat
          label="Flagged"
          value={rows ? String(flagged) : '—'}
          sub="series with quality flags"
          tone={flagged > 0 ? 'warn' : undefined}
        />
      </div>

      <div className="overview-columns">
        <div className="card">
          <div className="panel-head">
            <h2>Targets</h2>
            {/* Said once, here, rather than implied differently per column. */}
            <span className="hint small">every figure over the last hour</span>
          </div>
          {rows === null ? (
            <p className="hint panel-pad">Measuring…</p>
          ) : rows.length === 0 ? (
            <div className="panel-pad">
              {targetCount > 0 ? (
                <p className="hint">Every series is hidden by the family filter.</p>
              ) : (
                <>
                  {/* The same ways in as the empty Graphs screen names. */}
                  <p className="hint">
                    {canEdit
                      ? 'No targets yet — add one under Targets, or import a TOML file there.'
                      : 'No targets yet — someone who may edit targets can add them under Targets.'}{' '}
                    A SmokePing config imports with <code>smokeng config import-smokeping</code>.
                  </p>
                  {canEdit && (
                    <button className="pill accent" onClick={onOpenTargets}>
                      Open Targets
                    </button>
                  )}
                </>
              )}
            </div>
          ) : (
            <>
              {groups.map((g) => {
                const open = !collapsed.includes(g.path)
                const label = g.path === '' ? 'Top level' : g.path
                const status = worstStatus(g.rows.map((r) => rowStatus(r, counted(r))))
                const loss = g.rows.reduce((a, r) => Math.max(a, r.loss), 0)
                const nFlagged = g.rows.filter((r) => counted(r) !== 0).length
                const nTargets = new Set(g.rows.map((r) => r.target.id)).size
                return (
                  <Fragment key={g.path}>
                    {grouped && (
                      <h3 className="group-head">
                        {/* The name is the visible text, in the visible order; the
                            visually hidden words only say what the terse figures
                            are. aria-expanded tells whether the group is open. */}
                        <button
                          type="button"
                          className="group-toggle"
                          aria-expanded={open}
                          onClick={() => toggle(g.path)}
                        >
                          <StatusDot background={STATUS_COLOR[status]} label={STATUS_WORD[status]} />
                          <span className="group-label">{label}</span>
                          <span className="group-meta">
                            {nTargets} {nTargets === 1 ? 'target' : 'targets'} ·{' '}
                            {status === 'nodata' ? (
                              <>
                                <span className="visually-hidden">no data </span>—
                              </>
                            ) : (
                              <>
                                <span className="visually-hidden">worst loss </span>
                                {fmtLoss(loss)}
                              </>
                            )}
                            {nFlagged > 0 && ` · ${nFlagged} flagged`}
                          </span>
                        </button>
                      </h3>
                    )}
                    {open && (
                      <ul className="plain-list" role="list">
                        {g.rows.map((r) => {
                        // `spark.length` is not "do we have anything to show": a target
                        // with total loss has sent probes and gotten zero replies back,
                        // so its spark and latencies are empty even though the loss
                        // figure is exactly known and is the single most important
                        // thing this row can say. `sent` tells "never measured" apart
                        // from "measured, and everything was lost".
                        const noData = r.sent === 0
                        return (
                          <li key={seriesKey(r.target.id, r.agentId, r.family)}>
                            <NavLink
                              className="health-row"
                              route={{ view: 'detail', detailId: r.target.id }}
                              onGo={() => onOpenDetail(r.target.id)}
                            >
                              <StatusDot
                                background={STATUS_COLOR[rowStatus(r, counted(r))]}
                                label={measurementLabel({ sent: r.sent, loss: r.loss, flagged: counted(r) })}
                              />
                              <span className="health-name">
                                <span className="health-title">
                                  {r.target.title ?? r.target.name}
                                  {r.agentId === null ? (
                                    <span className="from-agent">{r.agentName} not enrolled</span>
                                  ) : (
                                    r.agentName && <span className="from-agent">from {r.agentName}</span>
                                  )}
                                </span>
                                <span className="health-host">
                                  {/* The family comes first on the host line, so the two
                                      rows of a target measured over both families differ
                                      at the start of the line, not after a long host. */}
                                  {r.family ? `${r.family} · ` : ''}
                                  {r.target.host}
                                  {/* Only when it is not the default. On a dense list a
                                      badge reading "icmp" on every row carries no
                                      information; one reading "https" tells you why this
                                      row's numbers are an order of magnitude larger than
                                      its neighbour's. The detail page always says. */}
                                  {r.target.settings.probe_type.effective !== 'icmp' && (
                                    <span className="badge probe-type">
                                      {r.target.settings.probe_type.effective}
                                    </span>
                                  )}
                                </span>
                                {/* The square says flagged; this says by what, in text a
                                    keyboard, a touch screen and a screen reader all get. */}
                                {r.notes.length > 0 && <span className="health-flags">{r.notes.join('; ')}</span>}
                              </span>
                              <Spark values={r.spark} />
                              <span className="mono">
                                <span className="visually-hidden">median </span>
                                {r.median === null ? '—' : fmtUs(r.median)}
                              </span>
                              <span className="mono dimmed">
                                <span className="visually-hidden">p95 </span>
                                {r.p95 === null ? '—' : fmtUs(r.p95)}
                              </span>
                              <span className={!noData && r.loss > 0 ? 'mono bad' : 'mono dimmed'}>
                                <span className="visually-hidden">loss </span>
                                {noData ? '—' : fmtLoss(r.loss)}
                              </span>
                            </NavLink>
                          </li>
                        )
                        })}
                      </ul>
                    )}
                  </Fragment>
                )
              })}
              {/* Every column on this row covers the same hour, so only the
                  shape column needs saying what it plots — labelling one of
                  them "1h" implied the others were something else. */}
              <p className="health-legend">
                <span />
                <span>target</span>
                <span>median over time</span>
                <span>median</span>
                <span>p95</span>
                <span>loss</span>
              </p>
            </>
          )}
        </div>

        <div className="overview-side">
          <div className="card panel">
            <h2>Firing now</h2>
            {!delivering && (
              <p className="hint small">
                Evaluated and recorded, but not posted anywhere: no <code>--alert-webhook</code>.
              </p>
            )}
            {firing.length === 0 ? (
              <p className="quiet-line">
                <span className="dot" style={{ background: 'var(--good)' }} aria-hidden="true" />
                All quiet — no alerts firing.
              </p>
            ) : (
              <ul className="plain-list" role="list">
                {firing.map((a) => (
                  <li key={alertKey(a)} className="firing-card">
                    <span className="firing-title">
                      <span className="dot pulse" style={{ background: 'var(--bad)' }} aria-hidden="true" />
                      {a.rule}
                    </span>
                    <span className="hint small">
                      {a.describes} on{' '}
                      <TargetLink path={a.target} id={a.target_id} onOpen={onOpenDetail} />
                      {afterName(seriesLabel(a.agent, a.family))}
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="card panel">
            <h2>Recent alert activity</h2>
            {recent.length === 0 ? (
              <p className="hint small">
                Nothing has fired or cleared yet. Transitions are recorded as they happen.
              </p>
            ) : (
              <ul className="plain-list" role="list">
                {recent.map((e) => (
                  <li key={e.id} className="activity-line">
                    <span
                      className="dot"
                      style={{ background: e.firing ? 'var(--bad)' : 'var(--good)' }}
                      aria-hidden="true"
                    />
                    <span className="activity-what">
                      <strong>{e.firing ? 'fired' : 'cleared'}</strong> · {e.rule} on{' '}
                      <TargetLink path={e.target} id={e.target_id} onOpen={onOpenDetail} />
                      {afterName(e.family)}
                    </span>
                    <span className="activity-when">{rel(e.ts)}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="card panel">
            <h2>Measurement quality</h2>
            <p className="hint small">
              A figure is only as good as the conditions it was measured under, and smokeng flags
              a measurement it cannot fully vouch for. Series that carried a flag in the last
              hour, not counting the userspace-timing flag that every tcp, http(s) and irtt probe
              has:
            </p>
            {rows === null ? (
              <p className="hint small">Measuring…</p>
            ) : state === 'hidden' ? (
              <p className="hint small">No series is shown, so nothing can be flagged.</p>
            ) : state === 'unread' ? (
              <p className="hint small">The series could not be read, so their quality is not known.</p>
            ) : state === 'unmeasured' ? (
              <p className="hint small">Nothing was measured in the last hour, so nothing can be flagged.</p>
            ) : flagged === 0 ? (
              <p className="quiet-line">
                <span className="dot" style={{ background: 'var(--good)' }} aria-hidden="true" />
                Nothing flagged — every series was measured cleanly.
              </p>
            ) : (
              <p className="hint small">
                <strong>{flagged}</strong> of {rows?.length} — open a graph to see which flags and
                why.
              </p>
            )}
          </div>
        </div>
      </div>
    </section>
  )
}

/** A shape, not a chart: enough to see whether the last hour was level. */
function Spark({ values }: { values: number[] }) {
  if (values.length < 2) return <span className="spark" />
  const range = minMax(values)
  if (!range) return <span className="spark" />
  const { lo, hi } = range
  const span = hi - lo || 1
  const pts = values
    .map((v, i) => `${(i / (values.length - 1)) * 70 + 1},${24 - ((v - lo) / span) * 20}`)
    .join(' ')
  return (
    <svg className="spark" viewBox="0 0 72 26" preserveAspectRatio="none" aria-hidden="true">
      <polyline points={pts} fill="none" stroke="var(--accent)" strokeWidth="1.2" />
    </svg>
  )
}

/** One median per row, thinned to at most 40 points. */
function sparkOf(s: { values: Uint32Array; offsets: Uint32Array }): number[] {
  const rows = s.offsets.length - 1
  const step = Math.max(1, Math.ceil(rows / 40))
  const spark: number[] = []
  for (let i = 0; i < rows; i += step) {
    const a = s.offsets[i]
    const b = s.offsets[i + 1]
    if (b > a) spark.push(s.values[a + ((b - a) >> 1)])
  }
  return spark
}

/** Coarse and readable: this is a sense of when, not a timestamp. */
function rel(ts: number): string {
  const d = Math.floor(Date.now() / 1000) - ts
  if (d < 60) return `${Math.max(d, 0)}s ago`
  const m = Math.round(d / 60)
  if (m < 60) return `${m}m ago`
  const h = Math.round(m / 60)
  if (h < 24) return `${h}h ago`
  return `${Math.round(h / 24)}d ago`
}

