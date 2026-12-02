// tour.mjs <framesdir> : the frames of docs/images/tour.gif, 960x600 at 1x, from the demo lab.
import { mkdirSync } from 'node:fs'

// playwright-core is not a dependency of this repository: point PLAYWRIGHT_CORE at its index.mjs
// (for example in the npx cache after `npx playwright-core --version`), or install it beside this file.
const { chromium } = await import(process.env.PLAYWRIGHT_CORE ?? 'playwright-core')
const BASE = process.env.SMOKENG_URL ?? 'http://127.0.0.1:8300'
const out = process.argv[2]
mkdirSync(out, { recursive: true })
const targets = await fetch(BASE + '/api/v1/targets').then((r) => r.json()).then((j) => j.targets ?? j)
const id = (path) => targets.find((x) => x.path === path).id
const leaves = targets.filter((t) => t.host)
const hideAllBut = (...paths) => leaves.filter((t) => !paths.includes(t.path)).map((t) => t.id).join(',')

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const context = await browser.newContext({ viewport: { width: 960, height: 600 }, deviceScaleFactor: 1, colorScheme: 'light', locale: 'en-US', timezoneId: 'Europe/Amsterdam' })
const page = await context.newPage()
let n = 0
const frame = async (ms) => {
  n++
  await page.screenshot({ path: `${out}/${String(n).padStart(2, '0')}-${ms}.png` })
}
const settle = async (ms = 2500) => {
  await page.evaluate(() => document.fonts.ready)
  await page.waitForLoadState('networkidle')
  await page.waitForTimeout(ms)
}

await page.goto(BASE + '/')
await settle(5000)
await frame(1800)
await page.mouse.wheel(0, 260)
await page.waitForTimeout(600)
await frame(1400)

// The target list is closed so the plots have the width.
await page.goto(`${BASE}/?view=graphs&range=900&hide=${hideAllBut('/Office/uplink', '/Office/wifi-ap', '/Office/voip-gateway')}`)
await settle(4000)
await page.getByRole('button', { name: 'Toggle target list' }).click()
await settle(2500)
await frame(1600)

// A crosshair sweep over the first plot, then a brush-zoom into its congested stretch.
const box = await page.locator('main .card.plot canvas').first().boundingBox()
const y = box.y + box.height * 0.45
const at = (f) => box.x + 70 + (box.width - 80) * f
for (const f of [0.3, 0.42, 0.54, 0.66, 0.78]) {
  await page.mouse.move(at(f), y)
  await page.waitForTimeout(350)
  await frame(420)
}
// Where the congestion sits in the window is computed, not guessed: the lab's weather runs on
// a twelve-minute cycle of the clock, with the bad stretch from second 360 to 600. This host's
// clock and the lab's therefore have to agree.
const now = Math.floor(Date.now() / 1000)
const from = now - 900
let start = now - ((now % 720) - 330)
if (start > now - 120) start -= 720
const end = Math.min(start + 300, now - 5)
const fx = (t) => Math.max(0.02, Math.min(0.98, (t - from) / 900))
await page.mouse.move(at(fx(start)), y)
await page.mouse.down()
await page.mouse.move(at((fx(start) + fx(end)) / 2), y, { steps: 4 })
await page.waitForTimeout(250)
await frame(500)
await page.mouse.move(at(fx(end)), y, { steps: 4 })
await page.waitForTimeout(250)
await frame(700)
await page.mouse.up()
await settle(3000)
await page.mouse.move(at(0.5), y)
await page.waitForTimeout(400)
await frame(1800)
await page.mouse.move(at(0.62), y)
await page.waitForTimeout(400)
await frame(1400)

await page.goto(`${BASE}/?target=${id('/Office/wifi-ap')}&range=900`)
await settle(4000)
await frame(1800)
await page.mouse.wheel(0, 150)
await page.waitForTimeout(600)
await frame(1400)

await page.goto(`${BASE}/?view=alerts`)
await settle(2500)
await frame(1800)
await page.mouse.wheel(0, 330)
await page.waitForTimeout(600)
await frame(1600)
await page.mouse.wheel(0, 500)
await page.waitForTimeout(600)
await frame(2200)

await browser.close()
console.log(n, 'frames')
