import { fmtUs } from './format.ts'

/**
 * Plot geometry in CSS pixels, shared by the worker renderer (which scales it
 * by devicePixelRatio) and the main-thread overlay (which draws in CSS px).
 * Keeping one source of truth is what makes the crosshair line up with the
 * density it points at.
 */
export const AXIS_W = 56
export const AXIS_H = 18
export const RAIL_H = 10
export const RAIL_GAP = 4
export const PLOT_HEIGHT = 240

/** Height of the density area itself, above the loss rail and time axis. */
export function densityHeight(cssHeight: number): number {
  return cssHeight - RAIL_H - RAIL_GAP - AXIS_H
}

/**
 * The same, for a signed measure. Zero is written bare: a jitter axis reads
 * better with one unambiguous origin than with "+0µs".
 */
export function fmtSigned(us: number): string {
  const a = Math.abs(us)
  // Sub-microsecond precision below 10µs. These are axis positions, not
  // measurements, and rounding every one of them to whole microseconds gave a
  // low-jitter target five gridlines labelled "\u22121µs, \u22121µs, 0, +1µs,
  // +1µs" — a scale that says less the closer you look at it.
  if (a < 10) {
    const v = Math.round(us * 10) / 10
    if (v === 0) return '0'
    return (v > 0 ? '+' : '\u2212') + Math.abs(v).toFixed(1) + 'µs'
  }
  return (us > 0 ? '+' : '\u2212') + fmtUs(a)
}

/** The q-quantile of an ascending list; 0 for an empty one. */
export function quantile(sorted: ArrayLike<number>, q: number): number {
  if (sorted.length === 0) return 0
  return sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))]
}

/**
 * The y range of a signed series, from its values in ascending order.
 *
 * 'zero': symmetric about zero, sized from both tails, so the two directions
 * of a jitter plot are drawn to the same scale and a plot whose zero drifted
 * off centre cannot make a link that only ever bursts late look like one that
 * jitters evenly.
 *
 * 'data': from the 0.5% to the 99.5% quantile, padded by 15% of that span at
 * both ends, with zero not forced into view. For a clock offset the figure is
 * where the server sits, and a symmetric axis would pin a server steady at
 * +2 ms to a thin line at the top and hide a drift of 0.1 ms. A flat window
 * still gets a span of 100 µs, as a flat jitter window does.
 */
export function signedRange(sorted: ArrayLike<number>, around: 'zero' | 'data'): { ymin: number; ymax: number } {
  const lo = quantile(sorted, 0.005)
  const hi = quantile(sorted, 0.995)
  if (around === 'zero') {
    let ymax = Math.max(Math.abs(lo), Math.abs(hi)) * 1.15
    if (!(ymax > 0)) ymax = 100 // a perfectly flat window still needs an axis
    return { ymin: -ymax, ymax }
  }
  // A flat window is centred on its value, not left at the bottom edge.
  const span = Math.max(hi - lo, 100)
  const mid = (lo + hi) / 2
  return { ymin: mid - span * 0.65, ymax: mid + span * 0.65 }
}

/**
 * A y-axis label for a signed series whose gridlines are `step` µs apart.
 * fmtSigned rounds to a tenth of a millisecond, which on an axis that spans
 * 100 µs would label five gridlines "+2.0ms"; this keeps as many digits as
 * the step needs to tell neighbours apart.
 */
export function fmtSignedStep(us: number, step: number): string {
  const a = Math.abs(us)
  const sign = us < 0 ? '\u2212' : '+'
  if (a < 1000) return Math.round(a) === 0 ? '0' : `${sign}${Math.round(a)}µs`
  const [unit, name] = a < 1_000_000 ? [1000, 'ms'] : [1_000_000, 's']
  const decimals = Math.min(6, Math.max(1, Math.ceil(-Math.log10(step / unit)) + 1))
  return `${sign}${(a / unit).toFixed(decimals)}${name}`
}

/**
 * A time-axis label for a window `span` seconds wide: the time of day while the
 * window is a day or less, the date and hour up to four days, and the date
 * alone beyond that, where an hour would repeat under every tick.
 */
export function axisLabel(unixSeconds: number, span: number): string {
  const d = new Date(unixSeconds * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`
  if (span <= 86400) return hm
  const date = `${d.getDate()} ${MONTHS[d.getMonth()]}`
  return span <= 4 * 86400 ? `${date} ${hm}` : date
}
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']

/** A moment, with the date when it is not today: for readouts over long windows. */
export function fmtWhen(unixSeconds: number): string {
  const d = new Date(unixSeconds * 1000)
  const today = new Date()
  const sameDay = d.toDateString() === today.toDateString()
  return sameDay ? fmtClock(unixSeconds) : `${d.getDate()} ${MONTHS[d.getMonth()]} ${fmtClock(unixSeconds).slice(0, 5)}`
}

export function fmtClock(unixSeconds: number): string {
  const d = new Date(unixSeconds * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/**
 * The row the keyboard moves the cursor to: `cur` is the row under it now (-1
 * for none), `n` the number of rows. Arrows step one row and stop at the ends;
 * from no cursor, right starts at the first row and left at the last. Null for
 * a key that moves nothing.
 */
export function stepRow(key: string, cur: number, n: number): number | null {
  if (n <= 0) return null
  switch (key) {
    case 'ArrowRight':
      return Math.min(n - 1, cur + 1)
    case 'ArrowLeft':
      return cur < 0 ? n - 1 : Math.max(0, cur - 1)
    case 'Home':
      return 0
    case 'End':
      return n - 1
    default:
      return null
  }
}

/**
 * The last row starting at or before t, or -1: a row's ts is the start of the
 * interval it covers, [ts, ts+span). Picking the *nearest* row instead reports
 * the following interval's median for everything past the midpoint of each
 * bucket, which is the number an operator reads off the graph.
 */
export function rowAt(ts: ArrayLike<number>, t: number): number {
  let lo = 0
  let hi = ts.length - 1
  let idx = -1
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    if (ts[mid] <= t) {
      idx = mid
      lo = mid + 1
    } else {
      hi = mid - 1
    }
  }
  return idx
}

/**
 * Every column any of the series has a row at, ascending: what the keyboard
 * steps through on Compare, so a gap in one series never makes it skip a
 * column another series has.
 */
export function compareColumns(tss: ArrayLike<number>[]): number[] {
  return [...new Set(tss.flatMap((a) => Array.from(a)))].sort((a, b) => a - b)
}

/**
 * The Compare readout at column t: the time, then each series' median there.
 * A series with no row covering t, or whose row sent nothing, has no data; a
 * row that sent probes and got no sample back has no replies. None of them is
 * written as a number.
 */
export function compareReadout(
  t: number,
  lines: { label: string; ts: ArrayLike<number>; med: (number | null)[]; sent: ArrayLike<number> }[],
): string {
  const per = lines.map((l) => {
    const i = rowAt(l.ts, t)
    if (i < 0 || t >= l.ts[i] + inferSpan(l.ts, l.ts.length)) return `${l.label}: no data`
    const v = l.med[i]
    return `${l.label}: ${v !== null ? `median ${fmtUs(v)}` : l.sent[i] > 0 ? 'no replies' : 'no data'}`
  })
  return [fmtWhen(t), ...per].join(' · ')
}

/** Median gap between consecutive rows: the interval, inferred from the data. */
export function inferSpan(ts: Float64Array | ArrayLike<number>, n: number): number {
  if (n < 2) return 60
  const diffs: number[] = []
  for (let i = 1; i < n; i++) diffs.push(ts[i] - ts[i - 1])
  diffs.sort((a, b) => a - b)
  return diffs[Math.floor(diffs.length / 2)] || 60
}

/**
 * Where a line must break before row j: more than one and a half inferred
 * spans after row j-1. A missed interval or a run of them breaks it; timing
 * jitter does not. On a pooled read the span is a column's width, so omitted
 * columns break it; a read pooled for its sample count has fewer intervals
 * than columns, the span is then the interval, and the empty columns between
 * neighbours do not.
 */
export function gapsBefore(ts: ArrayLike<number>): boolean[] {
  const limit = 1.5 * inferSpan(ts, ts.length)
  return Array.from({ length: ts.length }, (_, j) => j > 0 && ts[j] - ts[j - 1] > limit)
}

/**
 * Colour and dash pattern of the i-th Compare line. The dash is a second cue
 * that survives a lack of hue: the first line is solid and the pattern is the
 * same on the canvas and in the legend, so the two can be matched without
 * colour. Lengths are in CSS pixels at the line's 1.75 px width, and the
 * longest pattern fits the legend swatch (24 px).
 *
 * `prop` names the custom property that holds the colour. The colours are
 * Okabe-Ito, moved only where one falls under 3:1 against the card in a theme
 * (see --line-1 to --line-8 in styles.css). In deuteranopia several of them
 * come out close in lightness (green and pink most of all), which is what the
 * dash is for. A darker pink on the dark card would part those two, but falls
 * below 3:1. They do not follow the colour-blind-safe setting: a colour here
 * says which target, never how healthy. Past eight lines the pairs repeat.
 */
const DASHES: number[][] = [[], [6, 3], [2, 3.5], [9, 3, 2, 3], [14, 4], [4, 3], [8, 3, 2, 3, 2, 3], [14, 3, 4, 3]]

export function lineStyle(i: number): { prop: string; dash: number[] } {
  const n = i % DASHES.length
  return { prop: `--line-${n + 1}`, dash: DASHES[n] }
}

// Sequential viridis stops (perceptually uniform), dark purple to yellow.
const VIRIDIS: [number, number, number][] = [
  [68, 1, 84], [72, 40, 120], [62, 74, 137], [49, 104, 142], [38, 130, 142],
  [31, 158, 137], [53, 183, 121], [109, 205, 89], [180, 222, 44], [253, 231, 37],
]

/**
 * Colour of the loss rail for a loss fraction above zero (zero is not drawn).
 * The further from the card, the more loss: on the light card from teal down
 * to dark purple, on the dark card from teal up to yellow. Each theme uses the
 * part of viridis that is at least 3:1 against its card. The whole scale on
 * both cards put total loss in yellow on white and a few percent of loss in
 * dark purple on the dark card, about 1.2:1 each.
 */
export function lossColour(loss: number, dark: boolean): [number, number, number] {
  const t = Math.min(Math.max(loss, 0), 1)
  const x = dark ? 4 + 5 * t : 5 - 5 * t
  const i = Math.min(Math.floor(x), VIRIDIS.length - 2)
  const f = x - i
  const [r1, g1, b1] = VIRIDIS[i]
  const [r2, g2, b2] = VIRIDIS[i + 1]
  return [r1 + f * (r2 - r1), g1 + f * (g2 - g1), b1 + f * (b2 - b1)]
}

/**
 * The text colour when the reader asked for more contrast: --fg of that
 * setting in styles.css, which a canvas cannot read from a worker. A test
 * holds the two together.
 */
export const INK = { light: '#0a1118', dark: '#ffffff' }

/** The smoke's colour per theme. */
export const SMOKE: Record<'light' | 'dark', [number, number, number]> = {
  light: [23, 80, 190],
  dark: [125, 185, 255],
}

/**
 * Alpha of the smoke when the reader asked for more contrast, from the alpha
 * the plain curve gives. The plain curve fades into the card, so thin smoke is
 * there and cannot be seen. Here any density worth drawing gets one of four
 * flat steps, and the faintest of them is 3:1 against the card: the outliers a
 * density plot exists to show stand as plain marks, at the cost of the fine
 * gradations between them.
 */
export function contrastAlpha(a: number, dark: boolean): number {
  if (!(a >= 0.01)) return 0
  const floor = dark ? 0.5 : 0.62
  return floor + ((1 - floor) * Math.min(3, Math.floor(a * 4))) / 3
}

/**
 * How many equal parts the time axis is cut into, so that the labels at their
 * ends keep `gap` between them: four where they fit, else two, else one. The
 * first and the last label stand `inset` inside the plot rather than on its
 * edge, so it is the part beside them that has to hold a label.
 */
export function timeParts(plotW: number, widest: number, gap: number, inset: number): number {
  for (const parts of [4, 2]) if (plotW / parts - inset >= widest + gap) return parts
  return 1
}
