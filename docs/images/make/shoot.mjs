// shoot.mjs <outdir> [name...] : the documentation stills, from the demo lab on 127.0.0.1:8300.
// 1280 logical pixels wide at 2x, light theme, 15-minute range; system Chrome driven by playwright-core.
import { mkdirSync } from 'node:fs'

// playwright-core is not a dependency of this repository: point PLAYWRIGHT_CORE at its index.mjs
// (for example in the npx cache after `npx playwright-core --version`), or install it beside this file.
const { chromium } = await import(process.env.PLAYWRIGHT_CORE ?? 'playwright-core')
const BASE = process.env.SMOKENG_URL ?? 'http://127.0.0.1:8300'
const out = process.argv[2]
const only = process.argv.slice(3)
mkdirSync(out, { recursive: true })

const api = async (path, init) => {
  const r = await fetch(BASE + path, { signal: AbortSignal.timeout(8000), ...init })
  const text = await r.text()
  if (!r.ok) throw new Error(`${path}: ${r.status} ${text}`)
  return text ? JSON.parse(text) : null
}
const targets = (await api('/api/v1/targets')).targets ?? (await api('/api/v1/targets'))
const id = (path) => {
  const t = targets.find((x) => x.path === path)
  if (!t) throw new Error('no target ' + path)
  return t.id
}
const leaves = targets.filter((t) => t.host)
const hideAllBut = (...paths) => leaves.filter((t) => !paths.includes(t.path)).map((t) => t.id).join(',')

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const context = await browser.newContext({
  viewport: { width: 1280, height: 900 },
  deviceScaleFactor: 2,
  colorScheme: 'light',
  locale: 'en-US',
  timezoneId: 'Europe/Amsterdam',
})
const page = await context.newPage()
const errors = []
page.on('console', (m) => m.type() === 'error' && errors.push(m.text()))
page.on('pageerror', (e) => errors.push(String(e)))

// A page is ready when its fonts are in and its plots have drawn; the live refresh is paused
// so nothing changes between the wait and the capture.
const settle = async (ms = 2500) => {
  await page.evaluate(() => document.fonts.ready)
  await page.waitForLoadState('networkidle')
  await page.waitForTimeout(ms)
}
const bottomOf = (selector, nth = 0) =>
  page.evaluate(([s, n]) => Math.ceil(document.querySelectorAll(s)[n].getBoundingClientRect().bottom + window.scrollY), [selector, nth])
const topOf = (selector, text) =>
  page.evaluate(
    ([s, t]) => Math.floor([...document.querySelectorAll(s)].find((e) => e.textContent.includes(t)).getBoundingClientRect().top + window.scrollY),
    [selector, text],
  )
const shot = async (name, height) => {
  await page.screenshot({ path: `${out}/${name}.png`, clip: { x: 0, y: 0, width: 1280, height }, fullPage: true })
  console.log(`${name}.png 2560x${height * 2}`)
}
const want = (name) => only.length === 0 || only.includes(name)

if (want('graphs')) {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto(`${BASE}/?view=graphs&range=900&hide=${hideAllBut('/Office/uplink', '/Office/wifi-ap', '/Office/voip-gateway')}`)
  await settle(4000)
  // Down to the end of the third plot, so the three targets of the caption are all in the picture.
  await shot('graphs', (await bottomOf('main .card.plot', 2)) + 24)
}

if (want('compare')) {
  await page.goto(`${BASE}/?view=graphs&range=900&compare=1&hide=${hideAllBut('/Datacenter/core-switch', '/Datacenter/edge-router')}`)
  await settle(4000)
  await shot('compare', 900)
}

if (want('detail')) {
  await page.goto(`${BASE}/?target=${id('/Office/wifi-ap')}&range=900`)
  await settle(4000)
  // Stops above the availability panel: a young demo has low coverage over 7 days, which is
  // true and would read as broken in a picture.
  await shot('detail', (await page.evaluate(() => Math.ceil(document.querySelector('.detail-plot-head').closest('.card').getBoundingClientRect().bottom + window.scrollY))) + 24)
}

if (want('targets')) {
  await page.goto(`${BASE}/?view=targets`)
  await settle(1500)
  await page.locator('.tree-row', { hasText: 'wifi-ap' }).click()
  await settle(1200)
  await shot('targets', 1500)
}

if (want('alerts') || want('overview')) {
  // Both alerts of the caption have to be firing: the wifi one always is, the uplink's only
  // while the lab's weather is bad. Wait for that rather than fake it.
  for (let i = 0; i < 80; i++) {
    const firing = (await api('/api/v1/alerts')).alerts ?? []
    const has = (rule, path) => firing.some((a) => a.rule === rule && a.target === path)
    if (has('two-paths', '/Office/wifi-ap') && has('latency', '/Office/uplink')) break
    if (i === 79) throw new Error('the two alerts never fired together: ' + JSON.stringify(firing.map((a) => [a.rule, a.target])))
    await new Promise((r) => setTimeout(r, 10000))
  }
  if (want('alerts')) {
    await page.goto(`${BASE}/?view=alerts`)
    await settle(2500)
    await shot('alerts', 1500)
  }
  if (want('overview')) {
    await page.goto(`${BASE}/`)
    await settle(5000)
    await shot('overview', 900)
  }
}

await browser.close()
if (errors.length) console.log('console errors:\n' + [...new Set(errors)].join('\n'))
