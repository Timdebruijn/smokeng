import { useEffect, useRef, useState } from 'react'
import Admin from './Admin'
import Agents from './Agents'
import Alerts from './Alerts'
import Detail from './Detail'
import ErrorBoundary from './ErrorBoundary'
import Overview from './Overview'
import Palette from './Palette'
import A11yMenu, { useA11y, type A11yState } from './A11y'
import Bell from './Bell'
import Compare, { type CompareSeries } from './Compare'
import FamilyFilter, { useFamilyChoice } from './Family'
import Grants from './Grants'
import Plot from './Plot'
import { fetchAgents, fetchMe, fetchTargets, logout, type AgentInfo, type Me, type Target } from './api'
import {
  RANGES,
  TABS,
  filterByFamily,
  fromLocalInput,
  parseRoute,
  resolveSeries,
  screenTitle,
  seriesKey,
  seriesLabel,
  graphGroups,
  graphsChoicesSearch,
  nextSearch,
  parseGraphsChoices,
  toLocalInput,
  type FamilyChoice,
  type PlotSeries,
  type Route,
} from './util'
import { announce, Announcer, ErrorText, keepInView, LivePill, NavLink, ResetZoom, useTimeWindow, PlotHelp } from './shared'

type View = Route['view']

// The search string Graphs last wrote to the address, so the Graphs tab comes
// back as it was left. Not stored: a reload has the address itself.
let graphsMemory: string | null = null
type HeaderMenu = 'user' | 'a11y' | 'bell' | null

export default function App() {
  // The screen lives in the URL, so the browser's back and forward buttons walk
  // through the screens, and a reload or a shared link opens the same one. So
  // do the time window and the Graphs choices (log, compare, hidden targets):
  // the screens write them with replaceState, so copying the address shares
  // that view.
  // Not across sign-in: that returns to the bare path, so to the overview.
  const [route, setRoute] = useState(() => parseRoute(location.search))
  // Which target the detail screen is showing. Detail is reached from a plot,
  // never from the tab bar, so it is not one of the tabs.
  const { detailId } = route
  // One popover at a time. Two open at once overlap in the corner they share,
  // and the one underneath cannot be reached without closing the other.
  const [menu, setMenu] = useState<HeaderMenu>(null)
  const [a11y, toggleA11y] = useA11y()
  const [family, setFamily] = useFamilyChoice()
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [me, setMe] = useState<Me | null>(null)
  // The loaded target's name, reported by DetailRoute: App only has its id.
  const [detailName, setDetailName] = useState<string | null>(null)
  // The target "Edit in Targets" was pressed for. Targets opens on it once; the
  // tab bar and the palette open Targets on the root as before.
  const [editId, setEditId] = useState<number | null>(null)
  const show = (next: Route, push: boolean) => {
    if (next.view === route.view && next.detailId === route.detailId) return
    if (push) history.pushState(null, '', location.pathname + nextSearch(location.search, route, next, graphsMemory))
    if (next.detailId !== route.detailId) setDetailName(null)
    setRoute(next)
  }
  const setView = (v: View) => show({ view: v, detailId: null }, true)
  const openDetail = (id: number) => show({ view: 'detail', detailId: id }, true)

  // Back and forward. Subscribed again on every render so that show compares
  // against the route on screen now, not the one from the first render.
  useEffect(() => {
    const onPop = () => {
      // Nothing in the page was pressed, so an open popover or palette would
      // otherwise stay open over the screen that back or forward brings.
      setMenu(null)
      setPaletteOpen(false)
      show(parseRoute(location.search), false)
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  })

  useEffect(() => {
    fetchMe()
      .then(setMe)
      .catch(() => setMe(null))
  }, [])

  // Until we know otherwise, assume the least: showing controls that turn out
  // to be refused is worse than showing them a moment late.
  const isAdmin = me?.role === 'admin'
  const needsLogin = me?.auth_enabled === true && !me.authenticated
  // Grant management is global-admin only, both here and on the server — a
  // viewer must not even see the tab exists, and a link to it shows the overview.
  const view: View = route.view === 'access' && !isAdmin ? 'overview' : route.view
  const views: View[] = TABS.filter((t) => isAdmin || t !== 'access')
  useEffect(() => {
    if (view !== 'targets') setEditId(null)
  }, [view])

  // ⌘K / Ctrl-K, the shortcut every tool of this shape has.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen((v) => !v)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  useEffect(() => {
    document.title = screenTitle(needsLogin ? 'signin' : view, detailName)
  }, [needsLogin, view, detailName])

  // After a change of screen, not on the first render, put focus at the top of
  // the new screen: the control that was clicked is gone or no longer says
  // where we are. Detail's heading only exists once its target has loaded, so
  // that moves focus a second time, from main to the heading. Keyed on the
  // screen asked for, not the one shown: a link to the access screen shows it
  // once the role is known, and that is still the first arrival.
  const arrivedAt = useRef<string | null>(null)
  const screenKey = `${route.view}-${detailId}-${detailName !== null}`
  useEffect(() => {
    if (arrivedAt.current === null || arrivedAt.current === screenKey) {
      arrivedAt.current = screenKey
      return
    }
    arrivedAt.current = screenKey
    const h1 = document.querySelector<HTMLElement>('main h1')
    if (h1) h1.tabIndex = -1
    ;(h1 ?? document.getElementById('main'))?.focus()
  }, [screenKey])

  if (needsLogin) return <SignIn />

  return (
    <>
      {/* Focus is moved here, not by following the link: #main would become a
          history entry that the back button then crosses with nothing changing. */}
      <a
        className="skip-link"
        href="#main"
        onClick={(e) => {
          e.preventDefault()
          document.getElementById('main')?.focus()
        }}
      >
        Skip to content
      </a>
      <AppHeader
        me={me}
        view={view}
        views={views}
        onView={setView}
        onOpenDetail={openDetail}
        menu={menu}
        onMenu={setMenu}
        a11y={a11y}
        onToggleA11y={toggleA11y}
        family={family}
        onFamily={setFamily}
        onOpenPalette={() => setPaletteOpen(true)}
      />
      {paletteOpen && (
        <Palette
          actions={views.map((v) => ({
            id: `view-${v}`,
            label: v[0].toUpperCase() + v.slice(1),
            hint: 'screen',
            run: () => setView(v),
          }))}
          onClose={() => setPaletteOpen(false)}
          onOpenDetail={openDetail}
        />
      )}
      <main id="main" tabIndex={-1}>
      {/* Keyed by what is shown, so after a failure the next screen starts clean. */}
      <ErrorBoundary key={view === 'detail' ? `detail-${detailId}` : view} what={view === 'detail' ? 'this target' : `the ${view} screen`}>
      {view === 'overview' ? (
        <Overview
          family={family}
          onOpenDetail={openDetail}
          canEdit={isAdmin}
          onOpenTargets={() => setView('targets')}
        />
      ) : view === 'detail' && detailId !== null ? (
        <DetailRoute
          targetId={detailId}
          family={family}
          version={me?.version}
          onBack={() => setView('graphs')}
          onEdit={() => {
            setEditId(detailId)
            setView('targets')
          }}
          onName={setDetailName}
        />
      ) : view === 'graphs' ? (
        <Graphs family={family} version={me?.version} onOpenDetail={openDetail} />
      ) : view === 'targets' ? (
        <Admin isAdmin={isAdmin} initialId={editId} onOpenDetail={openDetail} />
      ) : view === 'alerts' ? (
        <Alerts isAdmin={isAdmin} onOpenDetail={openDetail} />
      ) : view === 'agents' ? (
        <Agents readOnly={!isAdmin} externalURL={me?.external_url} />
      ) : (
        <Grants
            readOnly={!isAdmin}
            defaultRole={me?.default_role}
            authEnabled={me?.auth_enabled !== false}
          />
      )}
      </ErrorBoundary>
      </main>
      <Announcer />
    </>
  )
}

// The sign-in screen is a screen, not a sentence in the middle of the app: it
// is the whole page for someone who cannot see anything yet.
function SignIn() {
  return (
    <main>
      <section className="signin">
        <div className="card signin-card">
          <h1>Sign in to smokeng</h1>
          <p className="hint">
            Latency monitoring with the full RTT distribution, at full resolution, forever. Sign
            in with your organisation account to see measurements.
          </p>
          {/* The server sends the browser back to this screen after sign-in, so a
              shared link opens what it points at and not the overview. */}
          <a
            className="button primary block"
            href={`/auth/login?return=${encodeURIComponent(location.pathname + location.search)}`}
          >
            Continue with OIDC
          </a>
          <p className="hint small">
            What you may see comes from your identity provider and the grants an admin has
            written.
          </p>
        </div>
      </section>
    </main>
  )
}

function AppHeader({
  me,
  view,
  views,
  onView,
  onOpenDetail,
  onOpenPalette,
  a11y,
  onToggleA11y,
  family,
  onFamily,
  menu,
  onMenu,
}: {
  me: Me | null
  view: View
  views: View[]
  onView: (v: View) => void
  onOpenDetail: (id: number) => void
  onOpenPalette: () => void
  a11y: A11yState
  onToggleA11y: (k: keyof A11yState) => void
  family: FamilyChoice
  onFamily: (c: FamilyChoice) => void
  menu: HeaderMenu
  onMenu: (m: HeaderMenu) => void
}) {
  const who = me?.name ?? me?.email ?? me?.subject ?? ''
  const headerRef = useRef<HTMLElement>(null)
  const tabsRef = useRef<HTMLElement>(null)
  // The bar's height, as a CSS variable for what has to stop below it (scroll
  // padding, the sticky sidebar). Measured, because it depends on the width,
  // the text size and who is signed in, and a guessed figure was wrong for some.
  // offsetHeight is in the same units as the stylesheet's lengths, root zoom
  // for larger text included.
  useEffect(() => {
    const header = headerRef.current
    if (!header) return
    const set = () => document.documentElement.style.setProperty('--appbar-h', `${header.offsetHeight}px`)
    set()
    const ro = new ResizeObserver(set)
    ro.observe(header)
    return () => ro.disconnect()
  }, [])
  // On a phone the tabs are one row that scrolls sideways, with no scrollbar:
  // say which edge has more beyond it (data-more, which fades that edge), and
  // keep the current tab in sight, so the page you are on is never off-screen.
  useEffect(() => {
    const nav = tabsRef.current
    if (!nav) return
    const mark = () => {
      const left = nav.scrollLeft > 1
      const right = nav.scrollLeft + nav.clientWidth < nav.scrollWidth - 1
      nav.dataset.more = left && right ? 'both' : left ? 'left' : right ? 'right' : ''
    }
    mark()
    nav.addEventListener('scroll', mark, { passive: true })
    const ro = new ResizeObserver(mark)
    ro.observe(nav)
    return () => {
      nav.removeEventListener('scroll', mark)
      ro.disconnect()
    }
    // Again when a tab is added (Access, once the signed-in role is known): the
    // row's box keeps its size, so the observer does not see it.
  }, [views.length])
  useEffect(() => {
    const nav = tabsRef.current
    const tab = nav?.querySelector<HTMLElement>('[aria-current="page"]')
    if (!nav || !tab || nav.scrollWidth <= nav.clientWidth) return
    // From the rects, not offsetLeft: that is relative to the bar, not the row.
    const at = tab.getBoundingClientRect().left - nav.getBoundingClientRect().left + nav.scrollLeft
    nav.scrollLeft = Math.max(0, at - (nav.clientWidth - tab.offsetWidth) / 2)
  }, [view, views.length])

  // An open popover closes on Esc (focus back on its trigger), on a press
  // outside its own menu, and when focus moves out of it: left open after a
  // Tab it lies over the control that focus went to.
  useEffect(() => {
    if (!menu) return
    const own = { a11y: '.a11y', bell: '.bell', user: '.usermenu' }[menu]
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      onMenu(null)
      document.querySelector<HTMLElement>('[aria-controls$="-popover"][aria-expanded="true"]')?.focus()
    }
    const onOutside = (e: Event) => {
      if (!(e.target as Element).closest(own)) onMenu(null)
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('pointerdown', onOutside)
    window.addEventListener('focusin', onOutside)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('pointerdown', onOutside)
      window.removeEventListener('focusin', onOutside)
    }
  }, [menu, onMenu])
  return (
    <header className="appbar" ref={headerRef}>
      <div className="appbar-inner">
        <NavLink className="brand" route={{ view: 'overview', detailId: null }} onGo={() => onView('overview')}>
          {/* The same ribbon as the tab icon: the smoke and its median. */}
          <img className="brand-mark" src="/favicon.svg" alt="" width={28} height={28} />
          <span className="brand-name">
            smoke<span className="brand-ng">ng</span>
          </span>
          {me?.version && <span className="version-tag">{me.version}</span>}
        </NavLink>
        <nav className="tabs" ref={tabsRef}>
          {views.map((v) => (
            <NavLink
              key={v}
              className={view === v ? 'tab active' : 'tab'}
              aria-current={view === v ? 'page' : undefined}
              route={{ view: v, detailId: null }}
              onGo={() => onView(v)}
              // In the phone's scrolling row a browser brings a focused tab
              // into view only when it is wholly outside it: one that is half
              // cut off stays half cut off, with its focus ring.
              onFocus={(e) => e.currentTarget.scrollIntoView({ inline: 'nearest', block: 'nearest' })}
            >
              {v[0].toUpperCase() + v.slice(1)}
            </NavLink>
          ))}
        </nav>
        <span className="spacer" />
        <button className="search-button" onClick={onOpenPalette}>
          {/* Only shown on a phone, where the word does not fit; the word
              stays the button's name there too. */}
          <svg className="search-icon" width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
            <circle cx="11" cy="11" r="7" fill="none" stroke="currentColor" strokeWidth="2" />
            <path d="m20 20-4-4" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
          </svg>
          <span className="search-label">Search</span>
          <kbd>⌘K</kbd>
        </button>
        <FamilyFilter choice={family} onChange={onFamily} />
        <A11yMenu
          state={a11y}
          onToggle={onToggleA11y}
          open={menu === 'a11y'}
          onOpenChange={(o) => onMenu(o ? 'a11y' : null)}
        />
        <Bell
          open={menu === 'bell'}
          onOpenChange={(o) => onMenu(o ? 'bell' : null)}
          onOpenAlerts={() => {
            onMenu(null)
            onView('alerts')
          }}
          onOpenDetail={(id) => {
            onMenu(null)
            onOpenDetail(id)
          }}
        />
        {me?.auth_enabled && me.authenticated && (
          <div className="usermenu">
            <button
              className="chip-button"
              // Name and role as one phrase; the spans ran together as
              // "Tim de Bruijnviewer". It starts with the visible name.
              aria-label={`${who || 'Signed in'}, ${me.role}`}
              aria-expanded={menu === 'user'}
              aria-controls="user-popover"
              onClick={() => onMenu(menu === 'user' ? null : 'user')}
            >
              {/* Decoration: the name beside it says who, and read together
                  the two made "TTim de Bruijn". */}
              <span className="avatar" aria-hidden="true">
                {(who || '?').slice(0, 1).toUpperCase()}
              </span>
              <span className="who">{who}</span>
              <span className="role-tag">{me.role}</span>
            </button>
            {menu === 'user' && (
              <div id="user-popover" className="popover" ref={keepInView}>
                <p className="popover-title">{me.email ?? me.subject}</p>
                <p className="hint small">Signed in via OIDC · {me.role}</p>
                {me.version && <p className="hint small">smokeng {me.version}</p>}
                <button
                  className="popover-item"
                  onClick={() => void logout().then(() => location.reload())}
                >
                  Sign out
                </button>
              </div>
            )}
          </div>
        )}
      </div>
    </header>
  )
}

function Graphs({ family, version, onOpenDetail }: { family: FamilyChoice; version?: string; onOpenDetail: (id: number) => void }) {
  const [targets, setTargets] = useState<Target[]>([])
  const [agents, setAgents] = useState<AgentInfo[]>([])
  const [error, setError] = useState<string | null>(null)
  // Set only when listing agents failed outright, which is a different thing
  // from a list that came back without the name a target asked for.
  const [agentsError, setAgentsError] = useState<string | null>(null)
  const { rangeS, from, to, refreshKey, live, zoom, setZoom, pickRange, onZoomOut, toggleLive } = useTimeWindow()
  const [initial] = useState(() => parseGraphsChoices(location.search))
  const [logScale, setLogScale] = useState(initial.log)

  useEffect(() => {
    fetchTargets()
      .then(setTargets)
      .catch((e: Error) => setError(e.message))
    // An unenrolled deployment has only the local agent; failing to list them
    // must not stop the graphs rendering. It does have to be remembered,
    // though: with no list, nothing resolves, and every target would otherwise
    // be reported as assigned to an agent nobody enrolled — a claim this
    // screen has no evidence for.
    fetchAgents()
      .then((a) => {
        setAgents(a)
        setAgentsError(null)
      })
      .catch((e: Error) => {
        setAgents([])
        setAgentsError(e.message)
      })
  }, [])

  const onZoom = (f: number, t: number) => setZoom({ from: f, to: t })

  // A window typed in: the free range the presets are sugar over.
  const [custom, setCustom] = useState<{ from: string; to: string } | null>(null)
  // "show" removes the form it sits in; the focus goes back to the toggle.
  const customButton = useRef<HTMLButtonElement>(null)
  const customFrom = custom ? fromLocalInput(custom.from) : null
  const customTo = custom ? fromLocalInput(custom.to) : null
  const customOk = customFrom !== null && customTo !== null && customFrom < customTo

  const leaves = targets.filter((t) => t.host !== null && t.enabled && !t.hidden)

  // Which targets are on screen. Everything, until someone narrows it: a
  // monitoring page that starts empty is a page that hides a problem.
  const [hidden, setHidden] = useState<Set<number>>(new Set(initial.hidden))
  const [graphSearch, setGraphSearch] = useState('')
  // Closed on a phone, where the filter list would otherwise sit above every
  // graph; the toolbar button opens it.
  const [sidebarOpen, setSidebarOpen] = useState(() => !window.matchMedia('(max-width: 640px)').matches)
  const [compareOn, setCompareOn] = useState(initial.compare)
  const shown = leaves.filter((t) => !hidden.has(t.id))
  // Ids that no longer exist drop out of the address once the targets are
  // known; before that they are kept, not guessed to be gone.
  const hideList = [...hidden].filter((id) => !targets.length || leaves.some((t) => t.id === id)).sort((a, b) => a - b).join(',')
  // After the window's own write (the hook's effect is declared first), so the
  // memory holds the whole search string. It also reruns when the window changes.
  useEffect(() => {
    const next = graphsChoicesSearch(location.search, {
      log: logScale,
      compare: compareOn,
      hidden: hideList ? hideList.split(',').map(Number) : [],
    })
    if (next !== location.search) history.replaceState(history.state, '', location.pathname + next + location.hash)
    graphsMemory = next
  }, [logScale, compareOn, hideList, rangeS, zoom])
  const toggleShown = (id: number) =>
    setHidden((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  // The date belongs in the label once the window is not all of today.
  const when = (t: number) =>
    to - from > 43200 ? new Date(t * 1000).toLocaleString([], { dateStyle: 'short', timeStyle: 'short' }) : new Date(t * 1000).toLocaleTimeString()
  const spanLabel = `${fmtSpan(to - from)} · ${when(from)} → ${when(to)}`

  const byName = new Map(agents.map((a) => [a.name, a.id]))
  // The filter decides which families are drawn; it never changes what is measured.
  const series = filterByFamily(
    shown.flatMap((t) => resolveSeries(t, byName)),
    family,
  )

  // A series with no enrolled agent has nothing to draw, and a legend entry
  // for an empty line would be a target that looks compared and is not.
  const comparable: CompareSeries[] = series
    .filter((s): s is PlotSeries & { agentId: number } => s.agentId !== null)
    .map((s) => ({
      key: seriesKey(s.target.id, s.agentId, s.family),
      label:
        (s.target.title ?? s.target.name) +
        (seriesLabel(s.agentName, s.family) ? ` (${seriesLabel(s.agentName, s.family)})` : ''),
      targetId: s.target.id,
      agentId: s.agentId,
      family: s.family,
    }))

  const plotGroups = graphGroups(shown, targets)
  // Whether the tree has groups at all, not whether the shown targets happen to
  // span several: hiding one group should not take the other's heading away.
  const plotsGrouped = leaves.some((t) => t.path.lastIndexOf('/') > 0)
  const plotFor = (s: PlotSeries, underGroup: boolean) =>
    s.agentId === null ? (
      <Unmeasured
        key={`${s.target.id}-unresolved`}
        target={s.target}
        names={s.agentName ?? ''}
        listFailed={agentsError}
        underGroup={underGroup}
        onOpenDetail={() => onOpenDetail(s.target.id)}
      />
    ) : (
      <Plot
        key={seriesKey(s.target.id, s.agentId, s.family)}
        target={s.target}
        agentId={s.agentId}
        agentName={s.agentName}
        family={s.family}
        from={from}
        to={to}
        refreshKey={refreshKey}
        logScale={logScale}
        onZoom={onZoom}
        underGroup={underGroup}
        onOpenDetail={() => onOpenDetail(s.target.id)}
      />
    )


  return (
    <section className="graphs">
      <h1 className="visually-hidden">Graphs</h1>
      {sidebarOpen && (
        <TargetSidebar
          tree={targets}
          leaves={leaves}
          hidden={hidden}
          search={graphSearch}
          onSearch={setGraphSearch}
          onToggle={toggleShown}
          onAll={(on) => setHidden(on ? new Set() : new Set(leaves.map((t) => t.id)))}
          onGroup={(ids, on) =>
            setHidden((prev) => {
              const next = new Set(prev)
              for (const id of ids) {
                if (on) next.delete(id)
                else next.add(id)
              }
              return next
            })
          }
        />
      )}
      <div className="graphs-main">
        <div className="card toolbar">
          <button
            className="icon-button"
            aria-label="Toggle target list"
            aria-expanded={sidebarOpen}
            aria-controls={sidebarOpen ? 'target-list' : undefined}
            onClick={() => setSidebarOpen((v) => !v)}
          >
            ☰
          </button>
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
          <button
            className={logScale ? 'pill active' : 'pill'}
            aria-pressed={logScale}
            onClick={() => {
              setLogScale(!logScale)
              announce(`Log scale ${logScale ? 'off' : 'on'}`)
            }}
          >
            log
          </button>
          <LivePill live={live} onToggle={toggleLive} />
          <button
            ref={customButton}
            className={custom ? 'pill active' : 'pill'}
            aria-pressed={custom !== null}
            onClick={() => setCustom(custom ? null : { from: toLocalInput(from), to: toLocalInput(to) })}
            title="Choose the window's start and end"
          >
            custom
          </button>
          <button className="pill" onClick={onZoomOut} title="Show twice as much time">
            zoom out
          </button>
          <button
            className={compareOn ? 'pill active' : 'pill'}
            aria-pressed={compareOn}
            onClick={() => setCompareOn((v) => !v)}
            title="Overlay the pooled medians of the shown targets on one axis"
          >
            compare
          </button>
          <PlotHelp version={version}>
            custom: choose the start and the end of the window yourself. zoom out: show twice as much time. compare: draw the medians of the targets shown as lines on one axis. To zoom in, drag on a target's plot, or press Enter on one that has the keyboard focus.
          </PlotHelp>
          <span className="spacer" />
          <span className="span-label">{spanLabel}</span>
          {zoom ? (
            <ResetZoom onReset={() => setZoom(null)} />
          ) : (
            // Only where there is a plot to drag on.
            series.length > 0 && <span className="hint small">drag on a plot to zoom</span>
          )}
          {custom && (
            <form
              className="range-custom"
              onSubmit={(e) => {
                e.preventDefault()
                if (!customOk) return
                setZoom({ from: customFrom!, to: customTo! })
                setCustom(null)
                customButton.current?.focus()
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
          )}
        </div>
        {error && <ErrorText>{error}</ErrorText>}
        {!error && leaves.length === 0 && (
          <p className="hint">
            No targets yet — add them under <strong>Targets</strong>, or import a TOML file there.
            A SmokePing config imports with <code>smokeng config import-smokeping</code>.
          </p>
        )}
        {!error && leaves.length > 0 && shown.length === 0 && (
          <div className="card empty">No targets selected — check some in the target list (☰ opens it on a narrow screen).</div>
        )}
        {!error && shown.length > 0 && series.length === 0 && (
          <div className="card empty">The selected targets are hidden by the family filter.</div>
        )}
        {compareOn && comparable.length > 0 && (
          <Compare
            series={comparable}
            from={from}
            to={to}
            logScale={logScale}
            refreshKey={refreshKey}
          />
        )}
        {compareOn && comparable.length === 0 && (
          <div className="card empty">
            Nothing to compare — the shown targets have no enrolled agent measuring them.
          </div>
        )}
        {plotsGrouped
          ? plotGroups.groups.map((g) => {
              // In the group's tree order, a target's series kept together.
              const own = g.items.flatMap((t) => series.filter((s) => s.target.id === t.id))
              return (
                own.length > 0 && (
                  <section key={g.label} className="plot-group">
                    <h2 className="plot-group-title">{g.label}</h2>
                    {own.map((s) => plotFor(s, true))}
                  </section>
                )
              )
            })
          : series.map((s) => plotFor(s, false))}
      </div>
    </section>
  )
}

/**
 * A target's place in the stack when nothing is measuring it. Same card as a
 * plot, deliberately: the operator scanning the column should find the target
 * where they expect it and read why it is blank, rather than notice later that
 * it was never there.
 *
 * A failed agent listing is said as such. Calling the target unenrolled in
 * that case would be a stronger claim than the screen can support — the name
 * may well be fine, and only the check failed.
 */
function Unmeasured({
  target,
  names,
  listFailed,
  underGroup,
  onOpenDetail,
}: {
  target: Target
  names: string
  listFailed: string | null
  underGroup: boolean
  onOpenDetail: () => void
}) {
  const Heading = underGroup ? 'h3' : 'h2'
  return (
    <section className="card plot">
      <div className="plot-head">
        <span className="dot" style={{ background: 'var(--dim)' }} aria-hidden="true" />
        <Heading>
          <NavLink className="plot-title link-title" route={{ view: 'detail', detailId: target.id }} onGo={onOpenDetail}>
            {target.title ?? target.path}
          </NavLink>
        </Heading>
        <span className="host">
          {target.host} · {target.address_family}
        </span>
        <span className="agent">not enrolled</span>
        <span className="spacer" />
        <NavLink
          className="pill"
          route={{ view: 'detail', detailId: target.id }}
          onGo={onOpenDetail}
          aria-label={`Detail: ${target.title ?? target.path}`}
        >
          Detail <span aria-hidden="true">→</span>
        </NavLink>
      </div>
      {listFailed ? (
        <p className="hint">
          Assigned to <code>{names}</code>, which could not be checked: listing agents failed (
          {listFailed}).
        </p>
      ) : (
        <p className="hint">
          Assigned to <code>{names}</code>, which is not enrolled — so nothing is measuring this
          target.
        </p>
      )}
    </section>
  )
}

// The target list. Group headings come from the path, so the tree the operator
// built is the tree they filter with.
function TargetSidebar({
  tree,
  leaves,
  hidden,
  search,
  onSearch,
  onToggle,
  onAll,
  onGroup,
}: {
  tree: Target[]
  leaves: Target[]
  hidden: Set<number>
  search: string
  onSearch: (v: string) => void
  onToggle: (id: number) => void
  onAll: (on: boolean) => void
  onGroup: (ids: number[], on: boolean) => void
}) {
  const q = search.trim().toLowerCase()
  const matching = leaves.filter(
    (t) => q === '' || t.path.toLowerCase().includes(q) || (t.host ?? '').includes(q),
  )
  // Grouped by the tree the operator built; flat as before when nothing is nested.
  const { grouped, groups } = graphGroups(matching, tree)
  const allShown = leaves.every((t) => !hidden.has(t.id))
  const leaf = (t: Target) => (
    <li key={t.id}>
      <label className="side-leaf">
        <input type="checkbox" checked={!hidden.has(t.id)} onChange={() => onToggle(t.id)} />
        <span className="side-name">{t.title ?? t.name}</span>
      </label>
    </li>
  )

  return (
    <aside id="target-list" className="card sidebar" aria-label="Targets shown">
      <input
        className="filter"
        value={search}
        onChange={(e) => onSearch(e.target.value)}
        aria-label="Filter targets"
        placeholder="Filter targets"
      />
      {grouped ? (
        <ul className="plain-list" role="list">
          {groups.map((g) => (
            <li key={g.label}>
              <GroupToggle label={g.label} items={g.items} hidden={hidden} onGroup={onGroup} />
              <ul className="plain-list" role="list">
                {g.items.map(leaf)}
              </ul>
            </li>
          ))}
        </ul>
      ) : (
        matching.length > 0 && (
          <>
            <p className="side-group">/</p>
            <ul className="plain-list" role="list">
              {matching.map(leaf)}
            </ul>
          </>
        )
      )}
      {matching.length === 0 && <p className="hint small">Nothing matches that filter.</p>}
      <button className="pill wide" onClick={() => onAll(!allShown)}>
        {allShown ? 'Hide all' : 'Show all'}
      </button>
    </aside>
  )
}

// One checkbox for a whole group: checked when every target in it is shown,
// indeterminate (set through the ref; there is no attribute for it) when some are.
function GroupToggle({
  label,
  items,
  hidden,
  onGroup,
}: {
  label: string
  items: Target[]
  hidden: Set<number>
  onGroup: (ids: number[], on: boolean) => void
}) {
  const ref = useRef<HTMLInputElement>(null)
  const shownCount = items.filter((t) => !hidden.has(t.id)).length
  const all = shownCount === items.length
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = shownCount > 0 && !all
  }, [shownCount, all])
  return (
    <label className="side-group side-group-toggle">
      <input
        ref={ref}
        type="checkbox"
        checked={all}
        aria-label={`Show all of ${label}`}
        onChange={() => onGroup(items.map((t) => t.id), !all)}
      />
      <span className="side-name">{label}</span>
    </label>
  )
}

// The detail screen needs the tree and the agent list the same way Graphs
// does; loading them here keeps it reachable by id alone.
function DetailRoute({
  targetId,
  family,
  version,
  onBack,
  onEdit,
  onName,
}: {
  targetId: number
  family: FamilyChoice
  version?: string
  onBack: () => void
  onEdit: () => void
  onName: (name: string) => void
}) {
  // null until the list is in: an id that is not in it is then known to be missing.
  const [targets, setTargets] = useState<Target[] | null>(null)
  const [agents, setAgents] = useState<AgentInfo[]>([])
  useEffect(() => {
    void fetchTargets().then(setTargets).catch(() => setTargets([]))
    void fetchAgents().then(setAgents).catch(() => setAgents([]))
  }, [])
  const target = targets?.find((t) => t.id === targetId)
  const name = target ? (target.title ?? target.path) : null
  useEffect(() => {
    if (name !== null) onName(name)
  }, [name, onName])
  if (targets === null) return <p className="hint">Loading…</p>
  // A link can outlive its target, and the list can fail to load.
  if (!target) return <ErrorText>This target could not be loaded. It may have been removed.</ErrorText>
  return <Detail target={target} agents={agents} family={family} version={version} onBack={onBack} onEdit={onEdit} />
}

function fmtSpan(seconds: number): string {
  if (seconds < 90) return `${Math.round(seconds)}s`
  if (seconds < 5400) return `${Math.round(seconds / 60)}m`
  if (seconds < 172800) return `${(seconds / 3600).toFixed(1)}h`
  return `${(seconds / 86400).toFixed(1)}d`
}
