interface SeriesEntry {
  title: string
  help: string
  signed: boolean
  /**
   * For a signed series, what its axis is centred on: 'zero' (the default) for
   * jitter, where the sign is the point, or 'data' for a figure that sits
   * somewhere, like a clock offset, where a symmetric axis would flatten it.
   */
  axis?: 'zero' | 'data'
  probeTypes: string[]
  /** What the plot says when no interval in the window measured it. */
  unmeasured: string
  /** The same fact in a few words, for the plot's text summary. */
  unmeasuredShort: string
  /** What an interval that measured it, and has no value, is called. */
  empty: string
}

const IRTT_UNMEASURED =
  "Not measured. This session's timestamps do not support it — the far end stamps at the " +
  'midpoint or on one side only, or negotiated the monotonic clock away, and the figure ' +
  'would mean something other than its heading. Check what the irtt server was started with.'

const HOLD_UNMEASURED =
  "Not measured. For irtt: this session's timestamps do not support it — the far end stamps at the " +
  'midpoint or on one side only, or negotiated the monotonic clock away, and the figure would mean ' +
  'something other than its heading; check what the irtt server was started with. For ntp and ' +
  "stamp: the far end's stamps were missing, or did not fit inside the round trip, in at least one " +
  'reply, or it wrote one reading as both stamps in every reply.'

const PHASE_UNMEASURED =
  'Not measured. The prober that measured these intervals does not record it: they are from ' +
  'before this was added, or from an agent older than the master.'

/**
 * The extra per-packet series: one entry per series Go's series.All names, in
 * the same order. It is a module of its own because arrow.ts builds its column
 * specs from it and api.ts already imports arrow.ts; api.ts re-exports it.
 *
 * A new series is one line in series.All and one entry here.
 */
const SERIES = {
  ipdv_send: {
    title: 'Jitter towards the target',
    help:
      'How much later or earlier each packet reached the far end than the one before it. ' +
      'Measured as a difference between consecutive packets, so the two clocks need not be ' +
      'synchronised for it to mean something. Negative means a packet caught up with its predecessor.',
    signed: true,
    probeTypes: ['irtt'],
    unmeasured: IRTT_UNMEASURED,
    unmeasuredShort: 'not measured in this session',
    empty: 'nothing to compare',
  },
  ipdv_receive: {
    title: 'Jitter on the way back',
    help:
      'The same measure in the other direction. The two are separate because the paths are: ' +
      'a round trip cannot say which half of it got worse.',
    signed: true,
    probeTypes: ['irtt'],
    unmeasured: IRTT_UNMEASURED,
    unmeasuredShort: 'not measured in this session',
    empty: 'nothing to compare',
  },
  server_processing: {
    title: 'Time held by the far end',
    help:
      'How long the target held each packet between receiving it and replying. ' +
      'Separates a slow peer from a slow path.',
    signed: false,
    probeTypes: ['irtt', 'ntp', 'stamp'],
    unmeasured: HOLD_UNMEASURED,
    unmeasuredShort: 'not measured',
    empty: 'no reply to take it from',
  },
  phase_connect: {
    title: 'Time to connect',
    help:
      'How long the TCP handshake took, from connect to the kernel completing it. ' +
      'One round trip to the target, and nothing of the service.',
    signed: false,
    probeTypes: ['http', 'https'],
    unmeasured: PHASE_UNMEASURED,
    unmeasuredShort: 'not measured by this prober',
    empty: 'no successful probe',
  },
  phase_tls: {
    title: 'Time in the TLS handshake',
    help:
      'From the start of the TLS handshake to its end: its round trips plus the cryptography ' +
      "on both sides, the prober's own included.",
    signed: false,
    probeTypes: ['https'],
    unmeasured: PHASE_UNMEASURED,
    unmeasuredShort: 'not measured by this prober',
    empty: 'no successful probe',
  },
  phase_wait: {
    title: 'Time waiting for the answer',
    help:
      'From the request being written to the first byte of the response: one round trip plus ' +
      'the time the server took to answer. A slow application shows here, not in the handshakes.',
    signed: false,
    probeTypes: ['http', 'https'],
    unmeasured: PHASE_UNMEASURED,
    unmeasuredShort: 'not measured by this prober',
    empty: 'no successful probe',
  },
  clock_offset: {
    title: 'Clock offset of the server',
    help:
      "The server's clock minus this prober's clock, from the four timestamps of each exchange. " +
      'It assumes both directions take equally long, so a path that is slower one way shifts it by ' +
      "half the difference: it is good to within half the round trip. A prober whose own clock is " +
      'off shifts every server it measures by the same amount.',
    signed: true,
    axis: 'data',
    probeTypes: ['ntp'],
    unmeasured:
      "Not measured. The server's timestamps did not fit inside the round trip.",
    unmeasuredShort: 'not measured',
    empty: 'no value',
  },
} satisfies Record<string, SeriesEntry>

export type SeriesName = keyof typeof SERIES

/** What each series is, whether its values are signed, and which probe types measure it. */
export const SERIES_TABLE: Record<SeriesName, SeriesEntry> = SERIES

/** Series names the API can return, in the order the UI offers them. */
export const SERIES_NAMES = Object.keys(SERIES) as SeriesName[]

/** What each extra series is, in the words the graph uses. */
export const SERIES_LABELS: Record<string, { title: string; help: string }> = SERIES

/** The series a probe type can measure, in table order. */
export function seriesFor(probeType: string): SeriesName[] {
  return SERIES_NAMES.filter((n) => SERIES[n].probeTypes.includes(probeType))
}

/** The probe types that measure at least one series, in first-seen order. */
export const SERIES_PROBE_TYPES = [...new Set(SERIES_NAMES.flatMap((n) => SERIES[n].probeTypes))]
