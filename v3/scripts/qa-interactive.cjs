#!/usr/bin/node
// Run from an operator-owned wrapper: qa-interactive.cjs <candidate preview URL> <absolute model executable>
// Isolated synthetic previews only. See v3/docs/qa.md for the model protocol and network isolation.
const { chromium } = require('playwright')
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { MW_QA_DIR, MW_REVISION, MW_OBSERVED_REVISION, MW_TITLE = '', MW_CRITERIA = '', MW_QA_VIDEO, MW_QA_STEP_MS } = process.env

const MAX_SHOTS = 8, MAX_SHOT_BYTES = 8 << 20, MAX_REPLY = 16384, MAX_REASON = 1000, MAX_ACTIONS = 40
const STEP_MS = Math.min(120000, Number(MW_QA_STEP_MS) || 120000), RUN_MS = 600000 // The variable can only shorten a step.
const VIEWPORTS = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } }
const VERDICTS = ['pass', 'fail', 'blocked']
const CONTROLS = 'a[href], button, summary, [role="button"], [role="link"], [role="tab"], [role="checkbox"], input[type="checkbox"], input[type="radio"]'

class Stop extends Error {} // An expected reason to block the run.

// Run the trusted model once in its own process group, with no inherited environment and a bounded reply.
function ask(model, brief, deadline) {
  return new Promise((resolve, reject) => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-model-'))
    const child = spawn(model, [], { cwd, env: { PATH: '/usr/bin:/bin' }, stdio: ['pipe', 'pipe', 'ignore'], detached: true })
    let out = '', done = false, timer
    // Kill the whole group so that a wrapper's descendants cannot hold the reply pipe open or outlive the step.
    const finish = (error, reply) => {
      if (done) return
      done = true
      clearTimeout(timer)
      try { if (child.pid) process.kill(-child.pid, 'SIGKILL') } catch {}
      child.stdout?.destroy()
      child.stdin?.destroy()
      fs.rmSync(cwd, { recursive: true, force: true })
      error ? reject(new Stop(error)) : resolve(reply)
    }
    timer = setTimeout(() => finish('Model timed out'), Math.max(0, Math.min(STEP_MS, deadline - Date.now())))
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', chunk => { out += chunk; if (out.length > MAX_REPLY) finish('Model reply too long') })
    child.on('error', () => finish('Model unavailable'))
    child.on('close', code => finish(code === 0 ? null : 'Model unavailable', out))
    child.stdin.on('error', () => {})
    child.stdin.end(JSON.stringify(brief))
  })
}

// Accept only the offered choices. Every verdict needs a reason.
function parse(text, choices, actions) {
  let reply
  try { reply = JSON.parse(text) } catch { throw new Stop('Malformed model reply') }
  const action = reply?.action
  if (!choices.includes(action)) throw new Stop('Unsupported model action')
  if (VERDICTS.includes(action)) {
    if (typeof reply.reason !== 'string' || !reply.reason.trim()) throw new Stop('Verdict without a reason')
    return { verdict: action, reason: reply.reason.trim().slice(0, MAX_REASON) }
  }
  if (action === 'click' && Number.isInteger(reply.target) && actions[reply.target]) return { action, control: actions[reply.target] }
  if (action === 'scroll' && ['up', 'down'].includes(reply.direction)) return { action, direction: reply.direction }
  if (action === 'viewport' && Object.hasOwn(VIEWPORTS, reply.name)) return { action, name: reply.name }
  throw new Stop('Invalid model action')
}

// List the visible, unobstructed controls in the viewport. A click later lands on the centre of the chosen control.
function visibleControls([selector, limit]) {
  const found = []
  for (const node of document.querySelectorAll(selector)) {
    const box = node.getBoundingClientRect()
    const x = box.left + box.width / 2, y = box.top + box.height / 2
    if (!node.checkVisibility() || x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue
    if (document.elementFromPoint(x, y)?.closest(selector) !== node) continue
    const label = (node.getAttribute('aria-label') || node.innerText || node.title || node.tagName).replace(/\s+/g, ' ').trim()
    found.push({ label: label.slice(0, 80), x, y })
    if (found.length === limit) break
  }
  return found
}

async function run(target, model) {
  if (!MW_QA_DIR || !MW_REVISION || !MW_OBSERVED_REVISION) throw new Stop('Missing QA environment')
  if (!target || !model || !path.isAbsolute(model)) throw new Stop('Usage: qa-interactive.cjs <preview URL> <absolute model path>')
  const start = new URL(target), base = start.origin
  const deadline = Date.now() + RUN_MS
  const browser = await chromium.launch({ chromiumSandbox: true })
  try {
    const video = MW_QA_VIDEO === '1' ? { recordVideo: { dir: process.cwd(), size: VIEWPORTS.desktop } } : {}
    const context = await browser.newContext({ viewport: VIEWPORTS.desktop, serviceWorkers: 'block', acceptDownloads: false, ...video })
    // Requests stay on the preview. The operator must still isolate the host network.
    await context.route('**/*', route => new URL(route.request().url()).origin === base ? route.continue() : route.abort('blockedbyclient'))
    const page = await context.newPage()
    context.on('page', popup => popup.close().catch(() => {}))
    page.on('dialog', dialog => dialog.dismiss().catch(() => {}))
    page.setDefaultTimeout(15000)
    const recording = page.video()
    async function observe() {
      const response = await page.request.get(base + '/api/version', { maxRedirects: 0, timeout: 15000 })
      const revision = response.ok() && (await response.json().catch(() => ({}))).revision
      if (!revision || revision !== MW_REVISION) throw new Stop('Wrong version')
      return revision
    }

    await observe()
    const response = await page.goto(start.href)
    if (!response?.ok() || new URL(page.url()).origin !== base) throw new Stop('Preview unavailable')
    let shots = 0, interactions = 0, viewport = 'desktop', result
    while (!result) {
      if (Date.now() > deadline) throw new Stop('QA run timed out')
      await page.waitForLoadState().catch(() => {})
      await page.waitForTimeout(500) // Let the last action settle on screen.
      if (new URL(page.url()).origin !== base) throw new Stop('Left the preview')
      const screenshot = await page.screenshot({ path: path.join(MW_QA_DIR, ++shots + '.png') })
      if (screenshot.length > MAX_SHOT_BYTES) throw new Stop('Screenshot too large')
      const last = shots === MAX_SHOTS
      const actions = last ? [] : await page.evaluate(visibleControls, [CONTROLS, MAX_ACTIONS])
      const choices = last ? VERDICTS : ['click', 'scroll', 'viewport', ...VERDICTS]
      const brief = { title: MW_TITLE, criteria: MW_CRITERIA, step: shots, maxSteps: MAX_SHOTS, viewport,
        path: new URL(page.url()).pathname, choices, actions: actions.map(({ label }, id) => ({ id, label })),
        screenshot: screenshot.toString('base64') }
      const reply = parse(await ask(model, brief, deadline), choices, actions)
      if (reply.verdict) result = reply
      else if (reply.action === 'viewport') await page.setViewportSize(VIEWPORTS[viewport = reply.name])
      else {
        if (reply.action === 'click') await page.mouse.click(reply.control.x, reply.control.y)
        else await page.mouse.wheel(0, (reply.direction === 'down' ? 0.8 : -0.8) * VIEWPORTS[viewport].height)
        interactions++
      }
    }
    if (result.verdict === 'pass' && !interactions) throw new Stop('A pass requires interaction')
    const revision = await observe()
    await context.close() // Flush the final video frames before copying.
    if (recording) await recording.saveAs(path.join(MW_QA_DIR, 'run.webm'))
    fs.writeFileSync(MW_OBSERVED_REVISION, revision)
    return result
  } finally {
    await browser.close()
  }
}

run(process.argv[2], process.argv[3]).then(result => {
  console.log(JSON.stringify(result))
}, error => {
  if (!(error instanceof Stop)) console.error(error.message)
  console.log(JSON.stringify({ verdict: 'blocked', reason: error instanceof Stop ? error.message : 'Interactive QA failed' }))
  process.exitCode = 75
})
