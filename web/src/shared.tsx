import { useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore, type AnchorHTMLAttributes, type ReactNode, type RefObject } from 'react'
import { csvCell, isPlainClick, rangeWords, refreshMs, routeSearch, zoomOut, type Route, parseWindow, windowSearch, type Zoom, openTargetName, guideURL, fromLocalInput, toLocalInput } from './util'
import { fmtWhen } from './layout'
import { errorField, formMessage, type ErrorForm, fmtDateTime, fmtTime } from './format'
import { serverAway } from './api'

/**
 * The reload / run-a-mutation / busy / error shape the admin screens share.
 * `load` fetches and sets state and may throw; `reload` is the same with a
 * failure shown in `error` and a success clearing it; it runs once on mount.
 * `run` clears the error, does the mutation, reloads, and answers whether the
 * mutation worked.
 */
/**
 * A link to a screen. It has the screen's address, so the browser can open it
 * in a new tab or copy it; a plain click is kept in the page and goes through
 * `onGo`, which is what a button here used to do. The overview's address is the
 * bare path: an empty href would mean the current address, query included.
 */
export function NavLink({
  route,
  onGo,
  ...rest
}: { route: Route; onGo: () => void } & Omit<AnchorHTMLAttributes<HTMLAnchorElement>, 'href' | 'onClick'>) {
  return (
    <a
      {...rest}
      href={location.pathname + routeSearch(route)}
      onClick={(e) => {
        if (!isPlainClick(e)) return
        e.preventDefault()
        onGo()
      }}
    />
  )
}

/**
 * A ref for a header popover, which hangs from the right edge of its button.
 * That is right while the button sits at the right of the bar. Once the bar
 * wraps, the button can start a second row at the left, and the popover would
 * open past the left edge of the window, where nothing can scroll to it. This
 * moves it back in by exactly what stuck out.
 */
export function keepInView(el: HTMLElement | null) {
  if (!el) return
  const over = 8 - el.getBoundingClientRect().left
  if (over > 0) el.style.right = `${-over}px`
}

/**
 * Text that explains a label or badge, reachable by keyboard and touch where a
 * title attribute is not. The children become a button that opens a native
 * popover; the browser centres it in the window, so it is never cut off, and
 * handles Esc and a press outside. `className` styles the button. `text` may
 * hold a list or a link: the popover follows its button in the tab order, so a
 * link in it is reached by Tab, and Esc gives the focus back to the button.
 */
export function Hint({ text, className, children }: { text: ReactNode; className?: string; children: ReactNode }) {
  const id = useId()
  return (
    <>
      <button type="button" className={className ? `hint-button ${className}` : 'hint-button'} popoverTarget={id}>
        {children}
      </button>
      <div id={id} popover="auto" className="hint-pop">
        {text}
      </div>
    </>
  )
}

/**
 * The "help" button of a screen with plots: how to read one, then what that
 * screen's own controls do (`children`). What is said here is what the plot
 * draws (render.worker.ts, Plot.tsx); docs/reading-graphs.md has the rest.
 */
export function PlotHelp({ version, children }: { version?: string; children: ReactNode }) {
  return (
    <Hint
      className="pill"
      text={
        <>
          <ul className="hint-list">
            <li>The blue smoke is every ping, not an average. It is darker where many pings landed. A wide haze means the times jump around.</li>
            <li>The line is the median ping.</li>
            <li>The strip at the bottom, loss, is empty when nothing was lost. The further its colour is from the background, the more was lost.</li>
            <li>A break in the line is a gap: no data there. A break with the strip at its strongest under it means every ping was lost.</li>
            <li>A dashed amber line marks where the route to the target changed.</li>
            <li>A badge beside a target's name says its measurement was weakened. Press it to read why.</li>
          </ul>
          <p>{children}</p>
          <p>
            <a href={guideURL(version)} target="_blank" rel="noopener noreferrer">
              Full guide on GitHub (opens in a new tab)
            </a>
          </p>
        </>
      }
    >
      help
    </Hint>
  )
}

export function useAction(load: () => Promise<void>) {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const reload = useCallback(async () => {
    try {
      await load()
      setError(null)
    } catch (e) {
      setError((e as Error).message)
    }
  }, [load])

  useEffect(() => {
    void reload()
  }, [reload])

  // Runs a change and reloads; hands the failure to the caller, so a form can
  // show it next to its own button. `done` is announced only after the change
  // went through; a failure is never announced here.
  const attempt = useCallback(
    async (fn: () => Promise<unknown>, done?: string) => {
      setBusy(true)
      try {
        await fn()
        await reload()
        if (done) notify(done)
        return null
      } catch (e) {
        return (e as Error).message
      } finally {
        setBusy(false)
      }
    },
    [reload],
  )

  // The same, for everything that is not a form: the failure goes to the
  // screen-level error.
  const run = useCallback(
    async (fn: () => Promise<unknown>, done?: string) => {
      setError(null)
      const failure = await attempt(fn, done)
      setError(failure === null ? null : formMessage(failure))
      return failure === null
    },
    [attempt],
  )

  return { error, busy, reload, run, attempt }
}

let announcement = ''
// The text of the on-screen confirmation, and how many dialogs are open.
let confirmation = ''
let dialogs = 0
let confirmationTimer: ReturnType<typeof setTimeout> | undefined
const announcers = new Set<() => void>()
const changed = () => announcers.forEach((f) => f())
const setAnnouncement = (text: string) => {
  announcement = text
  changed()
}

/**
 * Say something to screen readers without moving focus. The text is cleared
 * and set a tick later, so the same message twice is read twice.
 */
export function announce(text: string) {
  setAnnouncement('')
  setTimeout(() => setAnnouncement(text), 50)
}

/**
 * Announce the outcome of something the user did that changed something (on
 * the server, or the clipboard), and show it on screen for a few seconds: the
 * form that did it has often closed and the result may be scrolled out of
 * sight. What a sighted user already sees (a selection, a window, a toggle)
 * stays with `announce`.
 */
export function notify(text: string) {
  announce(text)
  confirmation = text
  clearTimeout(confirmationTimer)
  confirmationTimer = setTimeout(() => {
    confirmation = ''
    changed()
  }, 5000)
  changed()
}

const subscribeAnnouncers = (f: () => void) => {
  announcers.add(f)
  return () => announcers.delete(f)
}

/**
 * The live region `announce` writes to, and the bar `notify` shows. The page
 * renders one, always, and so does every modal: an open modal makes the rest of
 * the page inert, and a status region in inert content is not read out. A
 * dialog also sits in the top layer, above anything the page draws, so while
 * one is open only its own bar is shown (`inDialog`) and the page's is not;
 * otherwise the message would show twice. The bar is aria-hidden because the
 * status region already speaks the text.
 */
export function Announcer({ inDialog = false }: { inDialog?: boolean }) {
  const text = useSyncExternalStore(subscribeAnnouncers, () => announcement)
  const shown = useSyncExternalStore(subscribeAnnouncers, () => confirmation)
  const modalOpen = useSyncExternalStore(subscribeAnnouncers, () => dialogs > 0)
  return (
    <>
      <div role="status" className="visually-hidden">
        {text}
      </div>
      {shown && inDialog === modalOpen && (
        <div className="toast" aria-hidden="true">
          {shown}
        </div>
      )}
    </>
  )
}

/**
 * An error line that screen readers announce when it appears. `alert` is false
 * for a line that is read another way: as the description of the field that
 * takes focus (see useFormError).
 */
export function ErrorText({ children, id, alert = true }: { children: ReactNode; id?: string; alert?: boolean }) {
  return (
    <p className="error" role={alert ? 'alert' : undefined} id={id}>
      {children}
    </p>
  )
}

/**
 * The server error of one form, tied to the field it is about (see errorField).
 * After a refused submit that field gets aria-invalid and aria-describedby and
 * the focus, and the error line is read as its description, once, not also as
 * an alert. When no field is recognised, or the field is not on the page,
 * nothing is marked and the line is an alert as before. Any edit in the form
 * removes the mark; a new submit (setError(null)) removes the error. Spread
 * `errorProps` on ErrorText and `field(name)` on the control, and put
 * `onChange` on the form.
 */
export function useFormError(form: ErrorForm) {
  const id = useId()
  const [error, set] = useState<string | null>(null)
  // The field this error is about, for as long as the error stands, and
  // whether it is still marked: an edit unmarks it but must not turn the line
  // into an alert, which would read it a second time.
  const [about, setAbout] = useState<string | null>(null)
  const [marked, setMarked] = useState(false)
  const fields = useRef<Record<string, HTMLElement | null>>({})

  useEffect(() => {
    if (error && about) fields.current[about]?.focus()
  }, [error])

  return {
    error,
    setError: (message: string | null) => {
      const name = message ? errorField(form, message) : null
      const shown = name !== null && fields.current[name] ? name : null
      set(message === null ? null : formMessage(message))
      setAbout(shown)
      setMarked(shown !== null)
    },
    errorProps: { id, alert: about === null },
    describedBy: error ? id : undefined,
    onChange: () => setMarked(false),
    field: (name: string) => ({
      ref: (el: HTMLElement | null) => {
        fields.current[name] = el
      },
      'aria-invalid': marked && about === name ? (true as const) : undefined,
      'aria-describedby': marked && about === name ? id : undefined,
    }),
  }
}

/** Copy `text`, and say so for two seconds. */
export function useCopy(text: string): [boolean, () => Promise<void>] {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
      notify('Copied to clipboard')
      setTimeout(() => setCopied(false), 2000)
    } catch {
      // Clipboard access can be refused; the text is selectable either way.
    }
  }
  return [copied, copy]
}

/**
 * An element's width, observed rather than read once. Reading clientWidth when
 * an effect first runs can catch the element before layout and bake a zero
 * into a render, which draws nothing and never recovers; observing it also
 * makes a resize redraw.
 */
export function useWidth(ref: RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const ro = new ResizeObserver(([entry]) => setWidth(Math.round(entry.contentRect.width)))
    ro.observe(el)
    setWidth(el.clientWidth)
    return () => ro.disconnect()
  }, [ref])
  return width
}

/**
 * One render worker owning `canvasRef` for the component's life. A canvas can
 * only be transferred once, so the worker is made once and never re-created
 * for a range change. A worker that dies takes the plot with it and says
 * nothing, which is indistinguishable from "no data", so it says so here.
 */
export function useRenderWorker(canvasRef: RefObject<HTMLCanvasElement | null>, label: string) {
  const workerRef = useRef<Worker | null>(null)
  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const worker = new Worker(new URL('./render.worker.ts', import.meta.url), { type: 'module' })
    worker.onerror = (e) => console.error(`${label}: render worker failed:`, e.message || e)
    worker.onmessageerror = () => console.error(`${label}: render worker could not read a message`)
    const off = canvas.transferControlToOffscreen()
    worker.postMessage({ type: 'init', canvas: off }, [off])
    workerRef.current = worker
    return () => {
      worker.terminate()
      workerRef.current = null
    }
  }, [])
  return workerRef
}

/**
 * For a control whose own action removes it from the page (a confirmed delete,
 * a silence that takes the row's silence button away): focus has then fallen
 * to body, and this parks it on <main>, which every screen keeps. Set the
 * returned ref to true once the action is under way. It does not scroll: a
 * mouse user must not see the page jump. The cleanup of an unmounting
 * component runs after the DOM update, so the removed control no longer has
 * focus there.
 * ponytail: <main> is coarse, the next Tab goes to the first control of the
 * screen; a caller that keeps a heading or an add button could pass a nearer
 * target.
 */
export function useParkedFocus() {
  const acted = useRef(false)
  useEffect(
    () => () => {
      if (acted.current && document.activeElement === document.body) {
        document.getElementById('main')?.focus({ preventScroll: true })
      }
    },
    [],
  )
  return acted
}

/**
 * "reset zoom" is only there while the window is zoomed, so pressing it
 * removes it.
 */
export function ResetZoom({ onReset }: { onReset: () => void }) {
  const acted = useParkedFocus()
  return (
    <button
      className="pill accent"
      onClick={() => {
        acted.current = true
        onReset()
      }}
    >
      reset zoom
    </button>
  )
}

/** Remove, then confirm or cancel: a delete is never one click. */
export function ConfirmButton({
  busy,
  onConfirm,
  label = 'Remove',
  confirmLabel = `Confirm ${label.toLowerCase()}`,
  className = 'pill',
  subject,
  confirmSubject = subject,
}: {
  busy: boolean
  onConfirm: () => Promise<boolean>
  label?: string
  confirmLabel?: string
  /** Base class of both buttons; `danger` is added to the destructive one. */
  className?: string
  /** The row this acts on; goes into the accessible name of all three buttons. */
  subject?: string
  /** For a `confirmLabel` that already says part of the subject. */
  confirmSubject?: string
}) {
  const [confirming, setConfirming] = useState(false)
  const confirmRef = useRef<HTMLButtonElement>(null)
  const removeRef = useRef<HTMLButtonElement>(null)
  const moved = useRef(false)
  // The button that had focus is gone after each swap; put focus on its
  // replacement, but not on first render.
  useEffect(() => {
    if (moved.current) (confirming ? confirmRef : removeRef).current?.focus()
    moved.current = true
  }, [confirming])
  // A confirmed delete removes the row, and this button with it.
  const acted = useParkedFocus()
  acted.current = confirming
  return confirming ? (
    <>
      <button
        ref={confirmRef}
        aria-label={confirmSubject ? `${confirmLabel} ${confirmSubject}` : undefined}
        className={`${className} danger`.trim()}
        disabled={busy}
        onClick={() => void onConfirm().then((ok) => ok && setConfirming(false))}
      >
        {confirmLabel}
      </button>
      <button
        aria-label={subject ? `Cancel, keep ${subject}` : undefined}
        className={className || undefined}
        disabled={busy}
        onClick={() => setConfirming(false)}
      >
        Cancel
      </button>
    </>
  ) : (
    <button
      ref={removeRef}
      aria-label={subject ? `${label} ${subject}` : undefined}
      className={`${className} danger`.trim()}
      disabled={busy}
      onClick={() => setConfirming(true)}
    >
      {label}
    </button>
  )
}

/** The figure tile on the overview and detail screens. */
export function Stat({
  label,
  value,
  sub,
  hint,
  tone,
}: {
  label: string
  value: string
  sub?: string
  hint?: string
  tone?: 'bad' | 'warn'
}) {
  return (
    <div className="card stat">
      <div className="stat-label">{hint ? <Hint text={hint}>{label}</Hint> : label}</div>
      <p className="stat-value">
        <span className={tone}>{value}</span>
        {/* Two inline spans with nothing between them read as one word: a
            screen reader said "74 reporting" for 7 series, 4 reporting. */}
        {sub && <span className="visually-hidden">, </span>}
        {sub && <span className="stat-sub">{sub}</span>}
      </p>
    </div>
  )
}

/**
 * A native modal <dialog>: the browser traps focus, makes the page inert and
 * handles Esc. The dialog itself is the full-viewport transparent host, so a
 * click that lands on it rather than on the panel inside is a backdrop click.
 * Focus goes back to whatever had it before the dialog opened.
 */
export function Modal({
  label,
  labelledBy,
  onClose,
  children,
}: {
  label?: string
  labelledBy?: string
  onClose: () => void
  children: ReactNode
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const d = ref.current!
    const prev = document.activeElement as HTMLElement | null
    d.showModal()
    dialogs++
    changed()
    return () => {
      dialogs--
      changed()
      d.close()
      prev?.focus()
    }
  }, [])
  return (
    <dialog
      ref={ref}
      className="modal-host"
      aria-label={label}
      aria-labelledby={labelledBy}
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onClick={(e) => e.target === e.currentTarget && onClose()}
    >
      {children}
      <Announcer inDialog />
    </dialog>
  )
}

/**
 * The time window a graphs screen shows: a trailing window of `rangeS` that
 * moves forward while live, or an explicit window from brush-zoom or a typed
 * range, which pauses it. Picking a range, or zooming out back into the
 * present, drops the explicit window, so it moves again unless live was
 * switched off by hand.
 *
 * The window is frozen per refresh tick, so every plot on the screen shares one
 * time axis — the precondition for the shared crosshair meaning anything.
 */
export function useTimeWindow() {
  // The address holds the window, so a link, a reload and back all show it
  // again. Read once; after that the state is the source and the address a copy.
  const [initial] = useState(() => parseWindow(location.search))
  const [rangeS, setRangeS] = useState(initial.rangeS)
  const [refreshKey, setRefreshKey] = useState(0)
  const [live, setLive] = useState(true)
  // Null means a trailing live window. Free ranges are the mechanism, the
  // presets are only sugar over it.
  const [zoom, setZoom] = useState<Zoom | null>(initial.zoom)

  // replaceState, not pushState: choosing a window is not a place to go back to.
  useEffect(() => {
    const next = windowSearch(location.search, { rangeS, zoom })
    if (next !== location.search) history.replaceState(history.state, '', location.pathname + next + location.hash)
  }, [rangeS, zoom])

  useEffect(() => {
    if (!live || zoom) return
    const id = setInterval(() => !serverAway() && setRefreshKey((k) => k + 1), refreshMs(rangeS))
    return () => clearInterval(id)
  }, [live, zoom, rangeS])

  const [from, to] = useMemo(() => {
    if (zoom) return [zoom.from, zoom.to]
    const now = Math.floor(Date.now() / 1000)
    return [now - rangeS, now]
  }, [rangeS, refreshKey, zoom])

  // Every way of choosing a window says which window it is now: a range
  // button, a custom range, a drag on a plot, zooming out and resetting. It
  // says what was chosen, not that the plots have loaded.
  const pickRange = (seconds: number) => {
    setZoom(null)
    setRangeS(seconds)
    announce(`Window: last ${rangeWords(seconds)}`)
  }

  const zoomTo = (z: { from: number; to: number } | null) => {
    setZoom(z)
    announce(z ? `Window: ${fmtWhen(z.from)} to ${fmtWhen(z.to)}` : `Window: last ${rangeWords(rangeS)}`)
  }

  const onZoomOut = () => {
    const next = zoomOut(from, to, Math.floor(Date.now() / 1000))
    if ('rangeS' in next) pickRange(next.rangeS)
    else zoomTo(next)
  }

  const toggleLive = () => {
    setZoom(null)
    announce(live ? 'Paused' : 'Live')
    setLive(!live)
  }

  return { rangeS, from, to, refreshKey, live: live && !zoom, zoom, setZoom: zoomTo, pickRange, onZoomOut, toggleLive }
}

/** The log/linear toggle of the plots on a screen. */
export function LogPill({ logScale, onToggle }: { logScale: boolean; onToggle: (on: boolean) => void }) {
  return (
    <button
      className={logScale ? 'pill active' : 'pill'}
      aria-pressed={logScale}
      onClick={() => {
        onToggle(!logScale)
        announce(`Log scale ${logScale ? 'off' : 'on'}`)
      }}
    >
      log
    </button>
  )
}

/**
 * A window typed in: the free range the presets are sugar over. Returns the
 * toggle and the form apart because the toolbar puts other controls between
 * them; both belong to one toolbar.
 */
export function useCustomRange(from: number, to: number, setZoom: (z: { from: number; to: number }) => void) {
  const [custom, setCustom] = useState<{ from: string; to: string } | null>(null)
  // "show" removes the form it sits in; the focus goes back to the toggle.
  const button = useRef<HTMLButtonElement>(null)
  const customFrom = custom ? fromLocalInput(custom.from) : null
  const customTo = custom ? fromLocalInput(custom.to) : null
  const customOk = customFrom !== null && customTo !== null && customFrom < customTo

  const toggle = (
    <button
      ref={button}
      className={custom ? 'pill active' : 'pill'}
      aria-pressed={custom !== null}
      onClick={() => setCustom(custom ? null : { from: toLocalInput(from), to: toLocalInput(to) })}
      title="Choose the window's start and end"
    >
      custom
    </button>
  )
  const form = custom && (
    <form
      className="range-custom"
      onSubmit={(e) => {
        e.preventDefault()
        if (!customOk) return
        setZoom({ from: customFrom!, to: customTo! })
        setCustom(null)
        button.current?.focus()
      }}
    >
      <label>
        from <input autoFocus type="datetime-local" value={custom.from} onChange={(e) => setCustom({ ...custom, from: e.target.value })} />
      </label>
      <label>
        to <input type="datetime-local" value={custom.to} onChange={(e) => setCustom({ ...custom, to: e.target.value })} />
      </label>
      <button className="pill accent" type="submit" disabled={!customOk}>
        show
      </button>
      {!customOk && <span className="hint small">the start has to be before the end</span>}
    </form>
  )
  return { toggle, form }
}

function fmtSpan(seconds: number): string {
  if (seconds < 90) return `${Math.round(seconds)}s`
  if (seconds < 5400) return `${Math.round(seconds / 60)}m`
  if (seconds < 172800) return `${(seconds / 3600).toFixed(1)}h`
  return `${(seconds / 86400).toFixed(1)}d`
}

/** Which window is on screen. */
export function SpanLabel({ from, to }: { from: number; to: number }) {
  // The date belongs in the label once the window is not all of today.
  const when = (t: number) =>
    to - from > 43200 ? fmtDateTime(t, { short: true, seconds: false }) : fmtTime(t)
  return <span className="span-label">{`${fmtSpan(to - from)} · ${when(from)} → ${when(to)}`}</span>
}

/** The live/paused toggle every self-refreshing screen shows (WCAG 2.2.2). */
export function LivePill({ live, onToggle }: { live: boolean; onToggle: () => void }) {
  return (
    <button className={live ? 'pill active' : 'pill'} aria-pressed={live} onClick={onToggle}>
      {/* The dot is decoration: read aloud it is "black circle live". */}
      <span aria-hidden="true">{live ? '●' : '○'}</span> {live ? 'live' : 'paused'}
    </button>
  )
}

/**
 * Calls `fn` every `ms` while live; resuming calls it once at once. `fn` must
 * be stable (useCallback), or the timer restarts on every render. Not called
 * on mount: the screens load themselves.
 */
export function useLiveRefresh(fn: () => void, ms: number) {
  const [live, setLive] = useState(true)
  useEffect(() => {
    if (!live) return
    const id = setInterval(() => !serverAway() && fn(), ms)
    return () => clearInterval(id)
  }, [live, fn, ms])
  const toggleLive = () => {
    announce(live ? 'Paused' : 'Live')
    setLive(!live)
    if (!live) fn()
  }
  return { live, toggleLive }
}

/**
 * A status dot whose colour carries a state: the same span as before, plus the
 * state in words for assistive technology. A dot beside text that already says
 * it stays a bare span with aria-hidden.
 */
export function StatusDot({ className = 'dot', background, label }: { className?: string; background?: string; label: string }) {
  return (
    <>
      <span className={className} style={background ? { background } : undefined} />
      <span className="visually-hidden">{label}</span>
    </>
  )
}

/**
 * The figures of a plot as a line of ordinary text under it. A canvas keeps
 * its colours and its 10 px labels whatever the reader has set; this line
 * takes the reader's zoom, font and colours. It is hidden from assistive
 * technology because the canvas above it already has the same figures in its
 * name. The line is there while the plot loads, so the plots below do not jump
 * when the figures arrive.
 */
export function PlotFigures({ text }: { text: string }) {
  return (
    <p className="plot-figures" aria-hidden="true">
      {text}
    </p>
  )
}

/** Whether the reader asked for more contrast: the Aa setting, or the system's own. */
export function wantsContrast(): boolean {
  return document.documentElement.dataset.contrast === 'high' || matchMedia('(prefers-contrast: more)').matches
}

/**
 * A number that changes when the look a canvas was drawn for no longer holds:
 * the Aa settings (attributes on the root) or the system's theme or contrast
 * changed. A canvas keeps the colours it was drawn with, so a plot depends on
 * this to draw again; without it a plot drawn in the light theme stays light
 * on a dark card until its next refresh, which a paused screen never has.
 */
export function useLookTick(): number {
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const bump = () => setTick((t) => t + 1)
    const mo = new MutationObserver(bump)
    mo.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-contrast', 'data-cb', 'data-theme'],
    })
    const queries = ['(prefers-color-scheme: dark)', '(prefers-contrast: more)'].map((q) => matchMedia(q))
    for (const q of queries) q.addEventListener('change', bump)
    return () => {
      mo.disconnect()
      for (const q of queries) q.removeEventListener('change', bump)
    }
  }, [])
  return tick
}

/** Offers rows as a CSV file download. */
export function downloadCSV(filename: string, rows: (string | number)[][]) {
  const text = rows.map((r) => r.map(csvCell).join(',')).join('\n')
  const url = URL.createObjectURL(new Blob([text], { type: 'text/csv' }))
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.click()
  URL.revokeObjectURL(url)
}

/**
 * A target's path, as the control that opens its detail screen. Without an id
 * (an event whose target has been deleted) there is nowhere to go, so it stays
 * plain text rather than a button that does nothing.
 */
export function TargetLink({ path, id, onOpen }: { path: string; id?: number; onOpen: (id: number) => void }) {
  if (id === undefined || path === '') return <code>{path}</code>
  return (
    <NavLink className="target-link" route={{ view: 'detail', detailId: id }} onGo={() => onOpen(id)} aria-label={openTargetName(path)}>
      <code>{path}</code>
    </NavLink>
  )
}
