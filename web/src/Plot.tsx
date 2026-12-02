import { useCallback, useEffect, useId, useRef, useState } from 'react'
import {
  fetchPathChanges,
  fetchSeries,
  icmpErrorName,
  probeErrorName,
  sendReasonName,
  type PathChange,
  type Target,
} from './api'
import {
  countedFlags,
  FLAG_ICMP_ERROR,
  FLAG_SEND_FAILED,
  isV6,
  POSITIONAL_TITLE,
  PROBE_ERROR_TITLE,
  probeErrorCounts,
  QUALITY_FLAGS as FLAGS,
  seriesStatus,
  STATUS_COLOR,
  STATUS_LABEL,
  type RowStatus,
  type Family,
} from './util'
import { setCursor, subscribeCursor } from './crosshair'
import { chartFigures, chartSummary, positionalTitle, replyLines } from './format'
import { AXIS_W, PLOT_HEIGHT, densityHeight, fmtClock, fmtWhen, inferSpan, rowAt, stepRow, INK } from './layout'
import { useRenderWorker, useWidth, useLookTick, wantsContrast, StatusDot, ErrorText, Hint, NavLink, PlotFigures, downloadCSV } from './shared'
import { zoomIn } from './util'
import { csvFileName, roundTripRows } from './seriesCSV'

interface Props {
  target: Target
  /** Which agent measured this series; 0 is the master's own prober. */
  agentId: number
  /** Shown only when more than one agent measures the target. */
  agentName?: string
  /** Which of a both target's two series this is; unset for any other. */
  family?: Family
  from: number
  to: number
  refreshKey?: number
  logScale: boolean
  onZoom: (from: number, to: number) => void
  /** Absent on the detail screen, which is already the detail. */
  onOpenDetail?: () => void
  /** Under a group heading (an h2) the plot title is one level down. */
  underGroup?: boolean
}

/**
 * A per-row summary kept on the main thread for crosshair readouts. The bulk
 * buffers are transferred to the worker (and neutered here), so this small
 * index — built before the transfer — is what the cursor reads: O(log n) per
 * mousemove, no density recompute.
 */
interface RowIndex {
  ts: Float64Array
  median: Float64Array
  loss: Float64Array
  sent: Float64Array
  received: Float64Array
  icmpErrors: (number | null)[]
  sendErrors: (number | null)[]
  probeErrors: (number | null)[]
  flags: Uint8Array
  lossPositions: (number[] | null)[]
  span: number
  /** The window these rows were fetched for, which the props may have left since. */
  range: { from: number; to: number }
  /** A pooled read: each row is a pixel column [ts, ends), of `rounds` intervals. */
  pooled?: { ends: Float64Array; rounds: Float64Array; positional: Float64Array }
}

/**
 * One badge beside a plot. Most say how a measurement was weakened. One with
 * aboutTarget says something the measurement found out about the target
 * instead, and so does not count against how cleanly it was measured. Nor does
 * one that is expected: a flag this target's probe type cannot be without.
 */
type Badge = { label: string; title: string; count: number; aboutTarget?: boolean; expected?: boolean }

/** The badge of one flag bit, expected or not for this probe type (countedFlags). */
function flagBadge(f: (typeof FLAGS)[number], count: number, probeType: unknown): Badge {
  if (countedFlags(f.bit, probeType) !== 0) return { label: f.label, title: f.title, count }
  return {
    label: f.label,
    title: `${f.title} Expected here: ${probeType} probes are always timed in userspace.`,
    count,
    expected: true,
  }
}


/** How often each code appears on rows carrying `bit`, most frequent first. */
function tally(flags: Uint8Array, codes: (number | null)[], bit: number): [number, number][] {
  const counts = new Map<number, number>()
  for (let i = 0; i < flags.length; i++) {
    if (!(flags[i] & bit)) continue
    const c = codes[i]
    if (c !== null && c !== undefined) counts.set(c, (counts.get(c) ?? 0) + 1)
  }
  return [...counts].sort((a, b) => b[1] - a[1])
}

/**
 * The flags of a pooled read. A column says which flags any of its intervals
 * carried, not how many carried each, nor which ICMP error or send failure it
 * was: so the labels are shown without counts, and the per-interval detail is
 * what zooming in is for.
 */
function pooledFlags(
  flags: Uint8Array,
  positional: Float64Array,
  probeErrors: (number | null)[],
  icmpErrors: (number | null)[],
  sendErrors: (number | null)[],
  probeType: unknown,
  v6: boolean,
): Badge[] {
  let any = 0
  for (let i = 0; i < flags.length; i++) any |= flags[i]
  const icmpCodes = new Set(icmpErrors.filter((c) => c !== null))
  // ICMP errors are named by each column's commonest when the read carries
  // them, as in a raw read; "ICMP errors" alone only from a master that does not.
  const out: Badge[] = FLAGS.filter((f) => any & f.bit && !(f.bit === FLAG_ICMP_ERROR && icmpCodes.size > 0)).map((f) =>
    f.bit === FLAG_ICMP_ERROR ? { label: f.label, title: `${f.title} Zoom in to see which.`, count: 0 } : flagBadge(f, 0, probeType),
  )
  for (const code of icmpCodes) {
    out.push({ label: icmpErrorName(code, v6), title: 'Probes were refused with this ICMP error rather than going unanswered.', count: 0 })
  }
  for (const reason of new Set(sendErrors.filter((c) => c !== null))) {
    out.push({ label: sendReasonName(reason), title: 'Why probes could not be put on the wire, as opposed to going unanswered.', count: 0 })
  }
  // Not one of the flag bits: the master derives it from the order probes were
  // sent in, so it has its own column and is added here by hand.
  if (positional.some((n) => n > 0)) {
    out.push({
      label: 'positional loss',
      title: `${POSITIONAL_TITLE} Zoom in to see which positions.`,
      count: 0,
      aboutTarget: true,
    })
  }
  // Each column keeps its commonest probe error, so these are named without
  // counts, as the flags are.
  for (const code of new Set(probeErrors.filter((c) => c !== null))) {
    out.push({ label: probeErrorName(code), title: `${PROBE_ERROR_TITLE} Zoom in to see which intervals.`, count: 0, aboutTarget: true })
  }
  return out
}

function flagCounts(
  flags: Uint8Array,
  icmpErrors: (number | null)[],
  sendErrors: (number | null)[],
  lossPositions: (number[] | null)[],
  lossWindows: (number | null)[],
  probeErrors: (number | null)[],
  ts: Float64Array,
  probeType: unknown,
  v6: boolean,
): Badge[] {
  // ICMP errors are left to the named entries below, one per error.
  const out: Badge[] = FLAGS.filter((f) => f.bit !== FLAG_ICMP_ERROR).map((f) => {
    let count = 0
    for (let i = 0; i < flags.length; i++) if (flags[i] & f.bit) count++
    return flagBadge(f, count, probeType)
  }).filter((f) => f.count > 0)

  // ICMP errors get named rather than lumped together: "host prohibited" and
  // "TTL exceeded" call for different responses, and both differ from
  // silence.
  for (const [packed, count] of tally(flags, icmpErrors, FLAG_ICMP_ERROR)) {
    out.push({
      label: icmpErrorName(packed, v6),
      title: 'Probes were refused with this ICMP error rather than going unanswered.',
      count,
    })
  }

  // And likewise for a failure to send. "Send failed" on its own could not
  // separate a far end refusing the traffic from this prober never getting it
  // out — a network fault and a bug here, reported identically.
  for (const [reason, count] of tally(flags, sendErrors, FLAG_SEND_FAILED)) {
    out.push({
      label: sendReasonName(reason),
      title: 'Why probes could not be put on the wire, as opposed to going unanswered.',
      count,
    })
  }

  // Why an application-level probe got no successful answer. About the target,
  // not about how well it was measured, so it does not turn the dot yellow: the
  // loss it explains is already on the plot.
  for (const { code, count } of probeErrorCounts({ ts, probeErrors })) {
    out.push({ label: probeErrorName(code), title: PROBE_ERROR_TITLE, count, aboutTarget: true })
  }

  // Loss at fixed send positions, which is not a bit of the flags either. The
  // tooltip describes the most recent finding: the window it rests on slides, so
  // the newest is the one that still describes the series.
  let count = 0
  let last = -1
  for (let i = 0; i < lossPositions.length; i++) {
    if (lossPositions[i] !== null) {
      count++
      last = i
    }
  }
  if (count > 0) {
    out.push({
      label: 'positional loss',
      title: positionalTitle(lossPositions[last]!, lossWindows[last] ?? 0),
      count,
      aboutTarget: true,
    })
  }
  return out
}

/**
 * One smoke plot: a worker-owned canvas for the density, plus a main-thread
 * overlay canvas for the shared crosshair and the brush selection, so
 * interaction never waits on a render (DESIGN.md §8.2, §8.4).
 */
export default function Plot({
  target,
  agentId,
  agentName,
  family,
  from,
  to,
  refreshKey,
  logScale,
  onZoom,
  onOpenDetail,
  underGroup,
}: Props) {
  const Heading = underGroup ? 'h3' : 'h2'
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const overlayRef = useRef<HTMLCanvasElement>(null)
  const stackRef = useRef<HTMLDivElement>(null)
  const rowsRef = useRef<RowIndex | null>(null)
  const cursorRef = useRef<number | null>(null)
  // The readout lines the last draw produced, for the keyboard's live region.
  // The mouse never writes that region, or every mousemove would be announced.
  const linesRef = useRef<string[] | null>(null)
  const liveRef = useRef<HTMLDivElement>(null)
  const keyedRef = useRef(false)
  const brushRef = useRef<{ t0: number; t1: number } | null>(null)
  const pathsRef = useRef<PathChange[]>([])
  const draggingRef = useRef(false)
  const rangeRef = useRef({ from, to })
  rangeRef.current = { from, to }
  const [quality, setQuality] = useState<Badge[]>([])
  const [rowCount, setRowCount] = useState(0)
  const [hasRows, setHasRows] = useState(false)
  // Fetched fine and nothing in the window; `hasRows` alone is also false while
  // loading and after an error. The summary already says so for a screen reader.
  const [empty, setEmpty] = useState(false)
  const [summary, setSummary] = useState('')
  // The state of the window shown, as on the overview row. Null until the
  // first read has come back, and again after a failed one: there is nothing
  // measured to claim then, so the mark stays blank, never "clean". A refresh
  // keeps the last state until the new rows are in, as the plot keeps its
  // drawing: blanking it on every live tick would make the mark blink.
  const [status, setStatus] = useState<RowStatus | null>(null)
  const [figures, setFigures] = useState('')
  const look = useLookTick()
  // Set only when the measurements fetch itself failed — not when it
  // succeeded with zero rows, which is a legitimate (and different) thing to
  // show. Cleared on the next successful fetch.
  const [fetchError, setFetchError] = useState<string | null>(null)
  const width = useWidth(stackRef)
  const workerRef = useRenderWorker(canvasRef, `plot ${target.path}`)
  const probeType = String(target.settings.probe_type.effective || 'icmp')
  // What names this plot to assistive technology: the family and agent are what
  // tell the plots of one target apart.
  const hintId = useId()
  const summaryId = useId()
  const plotName = [target.title ?? target.path, family, agentName && `from ${agentName}`].filter(Boolean).join(' ')
  // The prober stores a v6 series' ICMP errors as ICMPv6 types and codes.
  const v6 = isV6(family, target)

  // Pixel ↔ time mapping, in CSS pixels over the density area only.
  const xToTime = useCallback((xCss: number, widthCss: number): number | null => {
    const plotW = widthCss - AXIS_W
    if (plotW <= 0 || xCss < AXIS_W) return null
    const { from: f, to: t } = rangeRef.current
    return f + ((xCss - AXIS_W) / plotW) * (t - f)
  }, [])

  const timeToX = useCallback((t: number, widthCss: number): number => {
    const plotW = widthCss - AXIS_W
    const { from: f, to: tt } = rangeRef.current
    return AXIS_W + ((t - f) / (tt - f)) * plotW
  }, [])

  const drawOverlay = useCallback(() => {
    const cv = overlayRef.current
    if (!cv) return
    const dpr = window.devicePixelRatio || 1
    const cssW = cv.clientWidth
    const cssH = PLOT_HEIGHT
    if (cv.width !== Math.round(cssW * dpr) || cv.height !== Math.round(cssH * dpr)) {
      cv.width = Math.round(cssW * dpr)
      cv.height = Math.round(cssH * dpr)
    }
    const ctx = cv.getContext('2d')!
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    ctx.clearRect(0, 0, cssW, cssH)
    linesRef.current = null
    const plotH = densityHeight(cssH)
    const dark = matchMedia('(prefers-color-scheme: dark)').matches
    const vline = (x: number) => {
      ctx.beginPath()
      ctx.moveTo(x, 0)
      ctx.lineTo(x, plotH)
      ctx.stroke()
    }

    // Brush selection
    const brush = brushRef.current
    if (brush) {
      const x0 = timeToX(Math.min(brush.t0, brush.t1), cssW)
      const x1 = timeToX(Math.max(brush.t0, brush.t1), cssW)
      ctx.fillStyle = dark ? 'rgba(125,211,252,0.16)' : 'rgba(3,105,161,0.14)'
      ctx.fillRect(x0, 0, x1 - x0, plotH)
      ctx.strokeStyle = dark ? 'rgba(125,211,252,0.7)' : 'rgba(3,105,161,0.7)'
      ctx.lineWidth = 1
      vline(x0 + 0.5)
      vline(x1 + 0.5)
    }

    // Path changes: a mark on the time axis, so "the path changed at 14:02"
    // sits beside "the smoke widened at 14:03" without a second view.
    for (const change of pathsRef.current) {
      const x = timeToX(change.ts, cssW)
      if (x < AXIS_W || x > cssW) continue
      ctx.strokeStyle = dark ? 'rgba(217,119,6,0.85)' : 'rgba(180,83,9,0.8)'
      ctx.lineWidth = 1
      ctx.setLineDash([3, 3])
      vline(Math.round(x) + 0.5)
      ctx.setLineDash([])
    }

    // Shared crosshair
    const t = cursorRef.current
    if (t === null) return
    const x = timeToX(t, cssW)
    if (x < AXIS_W || x > cssW) return
    const contrast = wantsContrast()
    const ink = dark ? INK.dark : INK.light
    ctx.strokeStyle = contrast ? ink : dark ? 'rgba(255,255,255,0.45)' : 'rgba(0,0,0,0.4)'
    ctx.lineWidth = 1
    vline(Math.round(x) + 0.5)

    // Readout for the interval (or, pooled, the column) under the cursor
    const rows = rowsRef.current
    if (!rows || rows.ts.length === 0) return
    const idx = rowAt(rows.ts, t)
    if (idx < 0 || t >= (rows.pooled ? rows.pooled.ends[idx] : rows.ts[idx] + rows.span)) return

    const lines = [
      rows.pooled ? `${fmtWhen(rows.ts[idx])} – ${fmtWhen(rows.pooled.ends[idx])}` : fmtClock(rows.ts[idx]),
      ...replyLines(rows.sent[idx], rows.received[idx], rows.median[idx], rows.loss[idx]),
    ]
    if (rows.pooled) {
      // Coverage against the interval the target has now: one that changed
      // inside the window makes this an estimate, which the cap admits.
      const rounds = rows.pooled.rounds[idx]
      const interval = Number(target.settings.interval_s.effective) || 0
      const cover = interval > 0 ? Math.min(1, (rounds * interval) / (rows.pooled.ends[idx] - rows.ts[idx])) : NaN
      lines.push(`${rounds} interval${rounds === 1 ? '' : 's'}${Number.isNaN(cover) ? '' : ` · ${Math.round(cover * 100)}% covered`}`)
    }
    // Of a pooled column, the commonest of its intervals' codes, and said so.
    const most = (name: string) => (rows.pooled ? `mostly ${name}` : name)
    const err = rows.icmpErrors[idx]
    if (err !== null && err !== undefined) lines.push(most(icmpErrorName(err, v6)))
    const se = rows.sendErrors[idx]
    if (se !== null && se !== undefined) lines.push(most(sendReasonName(se)))
    const pe = rows.probeErrors[idx]
    if (pe !== null && pe !== undefined) lines.push(most(probeErrorName(pe)))
    // The route in force at this instant, so a step in the smoke can be read
    // against the path that carried it.
    const inForce = pathsRef.current.findLast((c) => c.ts <= t)
    if (inForce) {
      const named = inForce.hops.filter((h) => h !== '*')
      lines.push(`path: ${named.length ? named.join(' → ') : 'no hops answered'}`)
    }
    linesRef.current = lines
    // Larger, on an opaque box with a plain border, when more contrast is asked for.
    const pitch = contrast ? 16 : 14
    ctx.font = `${contrast ? 13 : 11}px system-ui, sans-serif`
    const boxW = Math.max(...lines.map((l) => ctx.measureText(l).width)) + 14
    const boxH = lines.length * pitch + 10
    const bx = x + 8 + boxW > cssW ? x - 8 - boxW : x + 8
    ctx.fillStyle = contrast ? (dark ? '#141416' : '#ffffff') : dark ? 'rgba(20,20,22,0.92)' : 'rgba(255,255,255,0.94)'
    ctx.strokeStyle = contrast ? ink : dark ? 'rgba(255,255,255,0.16)' : 'rgba(0,0,0,0.14)'
    ctx.beginPath()
    ctx.roundRect(bx, 6, boxW, boxH, 5)
    ctx.fill()
    ctx.stroke()
    ctx.fillStyle = contrast ? ink : dark ? '#e6e6e6' : '#1a1a1a'
    ctx.textAlign = 'left'
    ctx.textBaseline = 'top'
    lines.forEach((l, i) => ctx.fillText(l, bx + 7, 12 + i * pitch))
  }, [timeToX, target.settings.interval_s.effective])

  // Redraw the overlay whenever the shared cursor moves — no React re-render.
  useEffect(() => {
    return subscribeCursor((t) => {
      cursorRef.current = t
      drawOverlay()
    })
  }, [drawOverlay])

  useEffect(() => {
    let cancelled = false
    const dpr = window.devicePixelRatio || 1
    const dark = matchMedia('(prefers-color-scheme: dark)').matches
    // Measured before the fetch, since the read is sized to it: the server pools
    // a long window into exactly the pixel columns the worker draws, computed
    // the way the worker computes them. A zero width means the element has not
    // been laid out yet; `width` changes when it is, and this runs again.
    const cssW = stackRef.current?.clientWidth || width
    const columns = Math.round(cssW * dpr) - Math.round(AXIS_W * dpr)
    if (cssW === 0 || columns <= 0) return
    fetchSeries(target.id, agentId, from, to, columns, family)
      .then((series) => {
        if (cancelled || !workerRef.current) return
        setFetchError(null)
        // Before the buffers go to the worker below.
        setStatus(seriesStatus(series, probeType))
        const n = series.ts.length
        const rows: RowIndex = {
          ts: series.ts.slice(),
          median: new Float64Array(n),
          loss: new Float64Array(n),
          sent: series.sent.slice(),
          received: series.received.slice(),
          icmpErrors: series.icmpErrors,
          sendErrors: series.sendErrors,
          probeErrors: series.probeErrors,
          flags: series.flags.slice(),
          lossPositions: series.lossPositions,
          span: inferSpan(series.ts, n),
          range: { from, to },
          pooled: series.pooled && {
            ends: series.pooled.ends.slice(),
            rounds: series.pooled.rounds.slice(),
            positional: series.pooled.positional.slice(),
          },
        }
        for (let i = 0; i < n; i++) {
          const a = series.offsets[i]
          const b = series.offsets[i + 1]
          // Samples are stored sorted ascending, so the median is a lookup; a
          // pooled column's quantiles are too, at even ranks, so the same lookup
          // is the median of everything the column pooled.
          rows.median[i] = b > a ? series.values[a + ((b - a) >> 1)] : NaN
          rows.loss[i] = series.sent[i] > 0 ? 1 - series.received[i] / series.sent[i] : NaN
        }
        rowsRef.current = rows
        setHasRows(n > 0)
        setEmpty(n === 0)
        let intervals = n
        if (rows.pooled) intervals = rows.pooled.rounds.reduce((a, b) => a + b, 0)
        const fig = chartFigures({ medians: rows.median, intervals, sent: rows.sent, received: rows.received })
        setFigures(fig)
        setSummary(chartSummary(plotName, `${fmtWhen(from)} – ${fmtWhen(to)}`, fig))
        setQuality(
          series.pooled
            ? pooledFlags(series.flags, series.pooled.positional, series.probeErrors, series.icmpErrors, series.sendErrors, probeType, v6)
            : flagCounts(
                series.flags,
                series.icmpErrors,
                series.sendErrors,
                series.lossPositions,
                series.lossWindows,
                series.probeErrors,
                series.ts,
                probeType,
                v6,
              ),
        )
        // Counts are per interval; a pooled read has columns, so none are shown.
        setRowCount(series.pooled ? 0 : n)
        workerRef.current.postMessage(
          {
            type: 'render',
            series: { ...series, pooled: series.pooled !== undefined },
            view: { cssW, cssH: PLOT_HEIGHT, dpr, t0: from, t1: to, dark, contrast: wantsContrast(), log: logScale },
          },
          [
            series.ts.buffer,
            series.sent.buffer,
            series.received.buffer,
            series.flags.buffer,
            series.offsets.buffer,
            series.values.buffer,
          ],
        )
        drawOverlay()
      })
      .catch((e: Error) => {
        if (cancelled) return
        console.error(`plot ${target.path}:`, e)
        // The overlay and axis labels are drawn from `from`/`to`, which have
        // already moved to the new range by the time this rejects — leaving
        // the worker's last successful frame on screen would show the old
        // range's smoke under the new range's axis, which looks current but
        // isn't. Blank the density canvas and say the fetch failed instead of
        // a wrong-but-plausible-looking plot.
        rowsRef.current = null
        setHasRows(false)
        setEmpty(false)
        setRowCount(0)
        setQuality([])
        setStatus(null)
        setFetchError(e.message)
        setSummary(`${plotName}: measurements failed to load.`)
        setFigures('')
        workerRef.current?.postMessage({ type: 'clear' })
        drawOverlay()
      })

    // Route changes are a separate, much smaller fetch; a failure here must
    // not stop the smoke rendering.
    fetchPathChanges(target.id, agentId, from, to, family)
      .then((changes) => {
        if (cancelled) return
        pathsRef.current = changes
        drawOverlay()
      })
      .catch(() => {
        pathsRef.current = []
      })
    return () => {
      cancelled = true
    }
  }, [target.id, target.path, probeType, agentId, family, from, to, refreshKey, logScale, width, look, drawOverlay])

  const onMove = (e: React.MouseEvent<HTMLDivElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    const t = xToTime(e.clientX - rect.left, rect.width)
    if (draggingRef.current && brushRef.current && t !== null) {
      brushRef.current.t1 = t
      drawOverlay()
    }
    setCursor(t)
  }

  const onDown = (e: React.MouseEvent<HTMLDivElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    const t = xToTime(e.clientX - rect.left, rect.width)
    if (t === null) return
    draggingRef.current = true
    brushRef.current = { t0: t, t1: t }
  }

  const onUp = () => {
    const brush = brushRef.current
    draggingRef.current = false
    brushRef.current = null
    drawOverlay()
    if (!brush) return
    const lo = Math.min(brush.t0, brush.t1)
    const hi = Math.max(brush.t0, brush.t1)
    // Ignore an accidental click; require a real drag (≥ 5 seconds).
    if (hi - lo >= 5) onZoom(Math.floor(lo), Math.ceil(hi))
  }

  const onLeave = () => {
    draggingRef.current = false
    brushRef.current = null
    setCursor(null)
  }

  // The keyboard moves the same shared cursor the mouse does, one row at a time;
  // the draw it triggers leaves the readout lines in linesRef, which go into the
  // live region as text.
  const onKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const live = liveRef.current
    if (e.key === 'Escape') {
      keyedRef.current = false
      setCursor(null)
      if (live) live.textContent = ''
      return
    }
    const rows = rowsRef.current
    if (!rows) return
    const cur = cursorRef.current
    if (e.key === 'Enter') {
      // The keyboard's brush: half the window around the interval under the
      // cursor (the middle without one), through the same onZoom, which announces.
      e.preventDefault()
      const idx = cur === null ? -1 : rowAt(rows.ts, cur)
      const centre = idx < 0 ? (from + to) / 2 : rows.ts[idx] + ((rows.pooled ? rows.pooled.ends[idx] - rows.ts[idx] : rows.span) / 2)
      const z = zoomIn(from, to, centre)
      if (z) onZoom(z.from, z.to)
      return
    }
    const next = stepRow(e.key, cur === null ? -1 : rowAt(rows.ts, cur), rows.ts.length)
    if (next === null) return
    e.preventDefault()
    keyedRef.current = true
    setCursor(rows.ts[next])
    if (live) live.textContent = linesRef.current?.join(', ') ?? ''
  }

  const exportCSV = () => {
    const rows = rowsRef.current
    if (!rows) return
    downloadCSV(
      csvFileName([target.title ?? target.path, family, agentName], rows.range.from, rows.range.to),
      roundTripRows(
        rows,
        FLAGS,
        Number(target.settings.interval_s.effective) || 0,
        v6,
      ),
    )
  }

  const onBlur = () => {
    if (!keyedRef.current) return
    keyedRef.current = false
    setCursor(null)
    if (liveRef.current) liveRef.current.textContent = ''
  }

  return (
    <section className="card plot">
      <div className="plot-head">
        {status ? (
          <StatusDot background={STATUS_COLOR[status]} label={STATUS_LABEL[status]} />
        ) : (
          <span className="dot" aria-hidden="true" />
        )}
        {onOpenDetail ? (
          <Heading>
            <NavLink className="plot-title link-title" route={{ view: 'detail', detailId: target.id }} onGo={onOpenDetail}>
              {target.title ?? target.path}
            </NavLink>
            {/* Two plots of one target differ in family or agent only; a list
                of headings must tell them apart as well. */}
            {(family || agentName) && (
              <span className="visually-hidden">
                {' '}
                {[family, agentName && `from ${agentName}`].filter(Boolean).join(' ')}
              </span>
            )}
          </Heading>
        ) : (
          <span className="plot-title">{target.title ?? target.path}</span>
        )}
        <span className="host">
          {target.host} · {target.address_family}
        </span>
        {/* As text, next to the host: the two plots of a both target look alike. */}
        {family && <span className="agent">{family}</span>}
        {agentName && <span className="agent">from {agentName}</span>}
        {quality.map((q) => (
          <Hint key={q.label} className={q.expected ? 'quality expected' : 'quality'} text={q.title}>
            {q.label}
            {rowCount > 0 && q.count < rowCount && <> ({q.count}/{rowCount})</>}
          </Hint>
        ))}
        <span className="spacer" />
        <button className="pill" onClick={exportCSV} disabled={!hasRows} aria-label={`Download ${plotName} as CSV`}>
          CSV
        </button>
        {onOpenDetail && (
          <>
            <NavLink
              className="pill"
              route={{ view: 'detail', detailId: target.id }}
              onGo={onOpenDetail}
              aria-label={`Detail: ${target.title ?? target.path}`}
            >
              Detail <span aria-hidden="true">→</span>
            </NavLink>
          </>
        )}
      </div>
      {fetchError && <ErrorText>Measurements failed to load: {fetchError}</ErrorText>}
      <div
        ref={stackRef}
        className="plot-stack"
        style={{ height: PLOT_HEIGHT }}
        onMouseMove={onMove}
        onMouseDown={onDown}
        onMouseUp={onUp}
        onMouseLeave={onLeave}
        tabIndex={0}
        role="group"
        aria-label={`${plotName} values`}
        aria-describedby={`${summaryId} ${hintId}`}
        onKeyDown={onKey}
        onBlur={onBlur}
      >
        <canvas
          ref={canvasRef}
          id={summaryId}
          role="img"
          aria-label={summary || `${plotName}: loading.`}
          style={{ width: '100%', height: PLOT_HEIGHT }}
        />
        <canvas ref={overlayRef} className="overlay" aria-hidden="true" style={{ width: '100%', height: PLOT_HEIGHT }} />
        <div ref={liveRef} className="visually-hidden" aria-live="polite" />
        {empty && <p className="series-note">No measurements in this window.</p>}
        <span id={hintId} hidden>
          Use the arrow keys to move the cursor through the values, Enter to zoom in around it; Escape clears it.
        </span>
      </div>
      {/* Not on a target's detail, where the tiles above the plot already give
          the window in figures. */}
      {onOpenDetail && <PlotFigures text={figures} />}
    </section>
  )
}
