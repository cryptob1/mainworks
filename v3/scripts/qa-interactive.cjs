#!/usr/bin/node
// Run from an operator-owned wrapper: qa-interactive.cjs [--expect FILE | --expect-session FILE] <candidate preview URL> <absolute model executable>
// --expect only checks the scenario's rendered state and never calls the model. See v3/docs/qa.md#preflight-the-rendered-state.
// Isolated synthetic previews only. See v3/docs/qa.md for the model protocol and network isolation.
// Each step adds bounded wrap diagnostics (v3/scripts/qa-table-wraps.cjs): counts of ordinary
// words broken across lines in visible table headings and cells. Counts only, no page content;
// they inform the model's judgement and never fail the run on their own.
const { chromium } = require('playwright')
// Install all three helpers beside the driver from the same release.
const { chromiumSandbox } = require('./chromium-sandbox.cjs')
const { observeLayout } = require('./qa-layout.cjs')
const { spawn } = require('node:child_process')
const crypto = require('node:crypto')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { MW_QA_DIR, MW_REVISION, MW_OBSERVED_REVISION, MW_TITLE = '', MW_CRITERIA = '', MW_QA_VIDEO, MW_QA_STEP_MS, MW_QA_MAX_STEPS, MW_QA_RUN_MS, MW_QA_HOLDS,
  MW_ID = '', MW_TEST_EVIDENCE = '', MW_REQUIRED_ASSERTS = '[]', MW_QA_COPY = '', MW_QA_NO_REQUESTS = '', MW_QA_CLIPBOARD = '', MW_QA_SCENARIO_NOTE = '' } = process.env
const { probe } = require('./qa-table-wraps.cjs')

const MAX_SHOT_BYTES = 8 << 20, MAX_REPLY = 16384, MAX_REASON = 1000, MAX_ACTIONS = 40, MAX_TEXT = 200, MAX_MESSAGES = 5
// The project's InteractiveSteps and InteractiveMinutes arrive as MW_QA_MAX_STEPS and MW_QA_RUN_MS.
// Fixed ceilings bound spend whatever they say. MW_QA_STEP_MS can only shorten a step.
const MAX_STEPS = Math.max(1, Math.min(60, Math.floor(Number(MW_QA_MAX_STEPS)) || 8))
const RUN_MS = Math.max(10000, Math.min(1800000, Number(MW_QA_RUN_MS) || 600000))
const STEP_MS = Math.min(120000, RUN_MS, Number(MW_QA_STEP_MS) || 120000)
// Bounded grace after a click's own dispatch for a slow prepare-then-offer download to start.
const DOWNLOAD_MS = 2000
const VIEWPORTS = { desktop: { width: 1280, height: 800 }, mobile: { width: 390, height: 844 }, short: { width: 390, height: 460 } }
const VERDICTS = ['pass', 'fail', 'blocked']
const ACTIONS = ['click', 'tap', 'press', 'fill', 'clear', 'select', 'check', 'reload', 'scroll', 'viewport', 'restart']
// Typed text must be short, single-line, human-readable synthetic data. Combining marks are
// fine (accents), but invisible joins and directional marks are not.
const SYNTHETIC = /^[\p{L}\p{N}\p{P}\p{S}\p{Zs}\p{M}]*$/u
const INVISIBLE = /[\u200B-\u200F\u202A-\u202E\u2060-\u2064\uFEFF]/
const CONTROLS = 'a[href], button, summary, [role="button"], [role="link"], [role="tab"], [role="checkbox"], [role="option"], [role="switch"], input:not([type="hidden"]):not([type="password"]):not([type="file"]), textarea, select'
// Fields the driver must never type into. The same test runs inside the page, where closures do not exist.
const EXCLUDED = token => /^(cc-|one-time-code$|current-password$|new-password$)/.test(token)
// Keys a model may send to the focused element. Deliberately minimal: keyboard actions stay bounded until a
// separate keyboard contract lands. Tab and Shift+Tab let a model walk focus; the rest cover common dialogs.
const KEYS = ['Tab', 'Shift+Tab', 'Enter', 'Escape', 'Space', 'ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight', 'Home', 'End', 'PageUp', 'PageDown']
const SCROLL_EDGES = ['top', 'center', 'bottom']
const MAX_PX = 4096 // Any model-supplied pixel offset must be a bounded integer.
// Explains the expanded field to the model. It describes the controls only and never suggests a verdict.
const NOTES = 'In actions, expanded is the current disclosure state read from the page before this step: true means the control is open now, false means it is closed and null means unknown. It is read again after every click, tap, key press, scroll, viewport change, reload and restart. Clicking, tapping or pressing Enter or Space on a control whose expanded is true closes it. To see more of content that is already open, scroll instead.'
const SHA256 = /^[0-9a-f]{64}$/ // An operator-supplied expected clipboard digest, never the text itself.
const MAX_REQUESTS = 999 // Request and clipboard counts saturate, so a busy page can never unbound the brief.
const bump = count => Math.min(count + 1, MAX_REQUESTS)

class Stop extends Error {} // An expected reason to block the run.
class Fail extends Error {} // A defect observed on screen: the verdict is fail, never pass.

// A trusted rendered-state expectation from the operator's scenario file, written by the wrapper. See
// v3/docs/qa.md#preflight-the-rendered-state. Only a selector, optional literal text and a minimum count pass.
const EXPECT_MS = 15000, MAX_EXPECT = 4096
function readExpect(file) {
  const invalid = () => { throw new Stop('The scenario expectation is invalid') }
  let value
  try {
    const stat = fs.statSync(file)
    if (!stat.isFile() || stat.size > MAX_EXPECT) invalid()
    value = JSON.parse(fs.readFileSync(file, 'utf8'))
  } catch (error) {
    if (error instanceof Stop) throw error
    invalid()
  }
  if (!plain(value) || !Object.keys(value).every(key => ['selector', 'text', 'min'].includes(key))) invalid()
  const { selector, text, min = 1 } = value
  if (typeof selector !== 'string' || !selector.trim() || selector.length > 256 || /[<{}\\;\u0000-\u001f]/.test(selector)) invalid()
  if (text !== undefined && (typeof text !== 'string' || !text.trim() || text.length > 256 || /[<>\u0000-\u001f]/.test(text))) invalid()
  if (!Number.isInteger(min) || min < 1 || min > 64) invalid()
  return { selector, text: text ?? null, min }
}

// Count the visible elements that match the expectation. Runs in the page and returns counts only.
function matchExpected([selector, text]) {
  let nodes
  try { nodes = [...document.querySelectorAll(selector)] } catch { return { invalid: true } }
  const shown = nodes.filter(node => {
    const box = node.getBoundingClientRect()
    return box.width > 0 && box.height > 0 && node.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })
  })
  return { shown: shown.length, matched: text === null ? shown.length : shown.filter(node => node.innerText.includes(text)).length }
}

// Wait under one deadline until the expected state is shown and holds through a short settle. The route, with its
// query and fragment, is checked on every poll and at acceptance, so a late render passes and a redirect never does.
async function expectedState(page, expect, start, deadline) {
  const route = () => {
    const shown = new URL(page.url())
    if (shown.origin !== start.origin || shown.pathname !== start.pathname || shown.search !== start.search || shown.hash !== start.hash) {
      throw new Stop('redirected the scenario start path')
    }
  }
  const check = async () => {
    route()
    const state = await page.evaluate(matchExpected, [expect.selector, expect.text]).catch(() => ({ shown: 0, matched: 0 }))
    route()
    if (state.invalid) throw new Stop('could not evaluate the expected selector')
    return state
  }
  const until = Math.min(deadline, Date.now() + Math.min(EXPECT_MS, STEP_MS))
  let shown = 0, matched = 0
  for (;;) {
    const state = await check()
    shown = Math.max(shown, state.shown)
    matched = Math.max(matched, state.matched)
    if (state.matched >= expect.min) {
      let held = true
      for (const settle = Date.now() + 750; held && Date.now() < settle;) {
        await page.waitForTimeout(100)
        held = (await check()).matched >= expect.min
      }
      if (held) return
    }
    if (Date.now() >= until) {
      throw new Stop(!shown ? 'did not show the expected element' : expect.text !== null && !matched ? 'did not show the expected text'
        : `showed fewer than ${expect.min} expected elements`)
    }
    await page.waitForTimeout(100)
  }
}

// Operator-selected loading holds: same-origin script and API request path prefixes held separately during the
// first navigation, the widths of the loading tour and the panels that mark its state. See v3/docs/qa.md#hold-loading-states.
const LOADING_VIEWPORTS = { 390: { width: 390, height: 844 }, 1440: { width: 1440, height: 900 } }
const holdPath = value => typeof value === 'string' && value.startsWith('/') && value.length <= 300 &&
  !value.includes('//') && !value.includes('?') && !value.includes('#') && !value.includes('\\') &&
  !value.split('/').some(part => part === '..' || part === '.')
function parseHolds(raw) {
  if (!raw) return null
  const fail = message => { throw new Stop(`Invalid hold configuration: ${message}`) }
  let value
  try { value = JSON.parse(raw) } catch { fail('it is not JSON') }
  if (!value || typeof value !== 'object' || Array.isArray(value)) fail('it must be an object')
  // Each group is optional. An absent or empty group holds nothing, so a script-only or api-only hold works
  // whether or not the wrapper sent the other key.
  const groups = { script: [], api: [] }
  for (const key of ['script', 'api']) {
    const list = value[key]
    if (list === undefined || (Array.isArray(list) && !list.length)) continue
    if (!Array.isArray(list) || list.length > 16 || !list.every(holdPath)) fail(`${key} must list same-origin path prefixes starting with /`)
    groups[key] = [...list]
  }
  if (!groups.script.length && !groups.api.length) fail('it must select script or api requests to hold')
  if (!Array.isArray(value.widths) || !value.widths.length || value.widths.length > 4 ||
    !value.widths.every(width => typeof width === 'number' && Object.hasOwn(LOADING_VIEWPORTS, width)) ||
    new Set(value.widths).size !== value.widths.length) {
    fail('widths must list 390 and 1440 without repeats')
  }
  for (const key of ['visible', 'hidden']) {
    if (typeof value[key] !== 'string' || !value[key].trim() || value[key].length > 300) {
      fail(`${key} must be a short CSS selector for a loading panel`)
    }
  }
  return { ...groups, widths: [...value.widths], visible: value.visible, hidden: value.hidden }
}
// A hold prefix matches the path itself and everything under it, never a longer neighbour name.
const heldMatch = (prefixes, pathname) => prefixes.some(prefix => pathname === prefix || pathname.startsWith(prefix.endsWith('/') ? prefix : prefix + '/'))

// Automated Test Runner evidence for this work item and exact candidate, kept apart from the visible journey in
// MW_CRITERIA. See v3/docs/qa.md#test-runner-evidence. The wrapper checked it already. The driver checks it again
// against its own MW_ID and MW_REVISION and treats anything unexpected as missing proof.
const FLOW = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$/, SUITE = /^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,127}$/
const ASSERTION = /^[a-zA-Z0-9][a-zA-Z0-9_.:@\/+-]{0,127}$/, WORK_ID = /^[1-9]\d{0,14}$/
const MAX_EVIDENCE = 65536, MAX_ITEMS = 64
const plain = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const named = (pattern, value) => typeof value === 'string' && pattern.test(value)

function testEvidence() {
  const missing = { status: 'missing', flows: {} }
  if (!MW_TEST_EVIDENCE || !WORK_ID.test(MW_ID) || !MW_REVISION) return missing
  let parsed
  try {
    const stat = fs.statSync(MW_TEST_EVIDENCE)
    if (!stat.isFile() || stat.size > MAX_EVIDENCE) return missing
    parsed = JSON.parse(fs.readFileSync(MW_TEST_EVIDENCE, 'utf8'))
  } catch {
    return missing
  }
  if (!plain(parsed) || !['matched', 'stale', 'missing'].includes(parsed.status) || parsed.work !== Number(MW_ID) || parsed.revision !== MW_REVISION) return missing
  if (parsed.status !== 'matched') return { status: parsed.status, flows: {} }
  const raw = parsed.flows ?? {}, flows = {}
  if (!plain(raw) || Object.keys(raw).length > MAX_ITEMS) return missing
  for (const [name, suites] of Object.entries(raw)) {
    if (!named(FLOW, name) || !plain(suites) || Object.keys(suites).length > MAX_ITEMS) return missing
    const proof = {}
    for (const [id, receipt] of Object.entries(suites)) {
      const assertions = plain(receipt) ? receipt.assertions ?? [] : null
      if (!named(SUITE, id) || !Array.isArray(assertions) || receipt.status !== 'passed' || !Number.isInteger(receipt.cases) ||
        receipt.cases < 1 || assertions.length > MAX_ITEMS || !assertions.every(a => named(ASSERTION, a))) return missing
      proof[id] = { status: 'passed', cases: receipt.cases, assertions: [...new Set(assertions)] }
    }
    flows[name] = proof
  }
  return { status: 'matched', flows }
}

// The scenario's explicit mapping of fixture-only requirements to assertions, or null when it is invalid.
function requiredAsserts() {
  let list
  try { list = JSON.parse(MW_REQUIRED_ASSERTS || '[]') } catch { return null }
  if (!Array.isArray(list) || list.length > MAX_ITEMS) return null
  if (!list.every(a => plain(a) && named(FLOW, a.flow) && named(SUITE, a.suite) && named(ASSERTION, a.assertion))) return null
  return list.map(({ flow, suite, assertion }) => ({ flow, suite, assertion }))
}

// Mapped assertions that the receipt of their own journey and suite does not list. A passing suite name, its case
// count or another journey never proves an assertion.
function unproven(tests, asserts) {
  return asserts.filter(({ flow, suite, assertion }) => {
    const suites = tests.status === 'matched' && Object.hasOwn(tests.flows, flow) ? tests.flows[flow] : {}
    const receipt = Object.hasOwn(suites, suite) ? suites[suite] : null
    return !(receipt?.status === 'passed' && receipt.cases >= 1 && receipt.assertions.includes(assertion))
  })
}

// Run the trusted model once in its own process group, with no inherited environment and a bounded reply.
function ask(model, brief, deadline) {
  // The run limit may expire while a screenshot or settle is still in flight.
  if (Date.now() >= deadline) return Promise.reject(new Stop(`Run time limit of ${Math.round(RUN_MS / 1000)} seconds reached`))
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
  if (!choices.includes(action)) {
    throw new Stop(ACTIONS.includes(action) ? `Step limit of ${MAX_STEPS} reached without a verdict` : 'Unsupported model action')
  }
  if (VERDICTS.includes(action)) {
    if (typeof reply.reason !== 'string' || !reply.reason.trim()) throw new Stop('Verdict without a reason')
    return { verdict: action, reason: reply.reason.trim().slice(0, MAX_REASON) }
  }
  const control = Number.isInteger(reply.target) ? actions[reply.target] : undefined
  const kind = control?.kind
  if (action === 'click' && control) return { action, control }
  // Touch a point inside an observed control, at whole-pixel offsets from its top-left corner. The driver
  // re-measures the frame and refuses a stale, off-control, off-screen or covered point at action time.
  if (action === 'tap' && control &&
    Number.isInteger(reply.x) && reply.x >= 0 && reply.x <= MAX_PX &&
    Number.isInteger(reply.y) && reply.y >= 0 && reply.y <= MAX_PX) return { action, control, x: reply.x, y: reply.y }
  // Send one whitelisted key, and nothing else, to the focused element.
  if (action === 'press' && KEYS.includes(reply.key) && Object.keys(reply).every(key => key === 'action' || key === 'key')) return { action, key: reply.key }
  // Synthetic form input. Text must be short, single-line and free of invisible characters; a select
  // option must be one the driver offered; a check needs an explicit boolean for a checkbox or radio.
  if (action === 'fill' && kind === 'text' && typeof reply.text === 'string' && reply.text.length <= MAX_TEXT && SYNTHETIC.test(reply.text) && !INVISIBLE.test(reply.text)) {
    return { action, control, text: reply.text }
  }
  if (action === 'clear' && kind === 'text') return { action, control }
  if (action === 'select' && kind === 'select' && control.options.includes(reply.option)) return { action, control, option: reply.option }
  if (action === 'check' && (kind === 'checkbox' && typeof reply.checked === 'boolean' || kind === 'radio' && reply.checked === true)) {
    return { action, control, checked: reply.checked }
  }
  if (action === 'reload' && Object.keys(reply).every(key => key === 'action')) return { action }
  // Precise bounded scrolling: place an observed control's top, centre or bottom edge at a whole-pixel offset
  // from the viewport top (clamped into the viewport), or jump to the page's top or bottom.
  if (action === 'scroll' && plain(reply.to)) {
    const to = reply.to
    const offset = Number.isInteger(to.offset) && Math.abs(to.offset) <= MAX_PX ? Math.max(0, Math.min(to.offset, MAX_PX)) : null
    if (Number.isInteger(to.target) && actions[to.target] && SCROLL_EDGES.includes(to.edge) && offset !== null &&
      Object.keys(to).every(key => key === 'target' || key === 'edge' || key === 'offset'))
      return { action, to: { control: actions[to.target], edge: to.edge, offset } }
    if ((to.viewport === 'top' || to.viewport === 'bottom') && Object.keys(to).every(key => key === 'viewport'))
      return { action, to: { viewport: to.viewport } }
  }
  if (action === 'scroll' && ['up', 'down'].includes(reply.direction)) return { action, direction: reply.direction }
  if (action === 'viewport' && Object.hasOwn(VIEWPORTS, reply.name)) return { action, name: reply.name }
  // Restart accepts no destination: the driver decides, using only the validated preview URL.
  if (action === 'restart' && Object.keys(reply).every(key => key === 'action')) return { action }
  throw new Stop('Invalid model action')
}

// Short visible evidence for the history. Only aria-label or title text qualifies: never a filled
// value, raw markup, a token or anything the model or the page can steer beyond these attributes.
const clean = text => String(text).replace(/[^\p{L}\p{N} ()_.,:/-]/gu, ' ').replace(/\s+/g, ' ').trim().slice(0, 60)
const evidenceOf = control => control && (control.labelled || control.title) ? clean(control.labelled || control.title) : ''

// Prior observations from the same run: path without query or fragment, viewport, action, short
// visible evidence, for a click that started a download inside that click's own bounded window
// the fixed word "started", and the bounded clipboard and request counts observed for that action.
// Never a filename, a URL, bytes, a screenshot, a filled value, raw markup, a token or the copied
// text itself. Shown bounded.
function record(history, step, page, viewport, reply, control, download, observed) {
  history.push({ step, path: new URL(page.url()).pathname, viewport, action: reply.action,
    ...((reply.action === 'click' || reply.action === 'tap') && evidenceOf(control) ? { evidence: evidenceOf(control) } : {}),
    ...(reply.action === 'click' && download ? { download: 'started' } : {}),
    copy: (({ writes, api, fallback, denied }) => ({ writes, api, fallback, denied }))(observed.copy),
    requests: { ...observed.requests } })
  if (history.length > 24) history.splice(0, history.length - 24)
}

// List the visible, unobstructed, enabled controls in the viewport, in document order. Payment,
// one-time-code and password fields are never offered, even for synthetic data: autocomplete holds
// space-separated tokens such as "billing cc-number", in any case, and the owner form counts too.
// This runs in the page, so it uses literals. Returns the exact elements; the driver holds them.
function visibleControlNodes([selector, limit]) {
  const found = []
  for (const node of document.querySelectorAll(selector)) {
    const box = node.getBoundingClientRect()
    const x = box.left + box.width / 2, y = box.top + box.height / 2
    if (!node.checkVisibility() || node.disabled || x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue
    if (document.elementFromPoint(x, y)?.closest(selector) !== node) continue
    const tokens = ((node.getAttribute('autocomplete') || node.form?.getAttribute('autocomplete')) || '').toLowerCase().split(/\s+/)
    if (tokens.some(token => /^(cc-|one-time-code$|current-password$|new-password$)/.test(token))) continue
    found.push(node)
    if (found.length === limit) break
  }
  return found
}

// Describe the collected nodes for the model brief. Runs right after visibleControlNodes, on the
// same exact elements, so every listed entry names one element handle the driver keeps privately.
function describeControls(nodes, selector) {
  const typing = ['text', 'email', 'search', 'tel', 'url', 'number', 'date', 'time', 'datetime-local', 'month', 'week']
  const all = [...document.querySelectorAll(selector)]
  return [...nodes].map(node => {
    const index = all.indexOf(node)
    const box = node.getBoundingClientRect()
    const tag = node.tagName, type = tag === 'INPUT' ? node.type : ''
    let kind = 'button'
    if (tag === 'SELECT') kind = 'select'
    else if (type === 'radio') kind = 'radio'
    else if (type === 'checkbox' || node.getAttribute('role') === 'checkbox') kind = 'checkbox'
    else if ((tag === 'TEXTAREA' || typing.includes(type)) && !node.readOnly) kind = 'text'
    const named = ['submit', 'button', 'reset'].includes(type) ? node.value : ''
    const text = ['INPUT', 'SELECT', 'TEXTAREA'].includes(tag) ? node.labels?.[0]?.innerText || node.placeholder || named || node.name : node.innerText
    const label = (node.getAttribute('aria-label') || text || node.title || tag).replace(/\s+/g, ' ').trim()
    const entry = { label: label.slice(0, 80), kind, index, focused: node === document.activeElement,
      x: box.left + box.width / 2, y: box.top + box.height / 2,
      labelled: node.getAttribute('aria-label') || '', title: node.title || '' }
    if (kind === 'text') entry.value = node.value.slice(0, 200)
    if (kind === 'select') {
      entry.value = node.selectedOptions[0]?.label.trim().slice(0, 100) || ''
      entry.options = [...node.options].slice(0, 30).map(option => option.label.trim().slice(0, 100))
    }
    if (kind === 'checkbox' || kind === 'radio') entry.checked = tag === 'INPUT' ? node.checked : node.getAttribute('aria-checked') === 'true'
    // Only the first summary of a native details element, or an aria-expanded of exactly true or false, states the
    // open state reliably. Every other control stays unknown (null). No markup or selector leaves the page.
    const details = tag === 'SUMMARY' && node.parentElement?.tagName === 'DETAILS' ? node.parentElement : null
    const aria = node.getAttribute('aria-expanded')
    entry.expanded = details && details.querySelector(':scope > summary') === node ? details.open === true : aria === 'true' ? true : aria === 'false' ? false : null
    return entry
  })
}

// Read the visible status and alert messages, such as a validation error or a saved notice.
function visibleMessages(limit) {
  const found = []
  for (const node of document.querySelectorAll('[role="alert"], [role="status"], [aria-live], output')) {
    const text = node.checkVisibility() ? node.innerText.replace(/\s+/g, ' ').trim() : ''
    if (text) found.push(text.slice(0, 200))
    if (found.length === limit) break
  }
  return found
}

// Re-check a listed control on its own held element handle immediately before acting, so a swap,
// move, disable or disqualification during the model's think time can never divert a click or a
// write. Returns '' when the exact listed node is still offered under its point.
function stillOffered(node, [x, y, selector, kind]) {
  const box = node.getBoundingClientRect()
  const cx = box.left + box.width / 2, cy = box.top + box.height / 2
  // A detached or moved node no longer owns its listed point; another control there means a swap.
  if (Math.abs(cx - x) > 2 || Math.abs(cy - y) > 2) return 'replaced'
  if (!node.isConnected || node.disabled || !node.checkVisibility()) return 'gone'
  if (document.elementFromPoint(cx, cy)?.closest(selector) !== node) return 'replaced'
  const tokens = ((node.getAttribute('autocomplete') || node.form?.getAttribute('autocomplete')) || '').toLowerCase().split(/\s+/)
  if (tokens.some(token => /^(cc-|one-time-code$|current-password$|new-password$)/.test(token))) return 'excluded'
  const typing = ['text', 'email', 'search', 'tel', 'url', 'number', 'date', 'time', 'datetime-local', 'month', 'week']
  const tag = node.tagName, type = tag === 'INPUT' ? node.type : ''
  let now = 'button'
  if (tag === 'SELECT') now = 'select'
  else if (type === 'radio') now = 'radio'
  else if (type === 'checkbox' || node.getAttribute('role') === 'checkbox') now = 'checkbox'
  else if ((tag === 'TEXTAREA' || typing.includes(type)) && !node.readOnly) now = 'text'
  if (now !== kind) return 'changed'
  return ''
}

async function confirm(page, control) {
  const why = await control.el.evaluate(stillOffered, [control.x, control.y, CONTROLS, control.kind])
  if (why) throw new Stop(why === 'replaced'
    ? `The control "${control.label}" was replaced on screen`
    : `The control "${control.label}" is no longer offered`)
}

// Page-side guard for a key press: true only when nothing holds focus, or when the focused element
// is enabled, listed (so never a password, file or autocomplete-excluded field) and, while it sits
// in the viewport, is not covered by another control. Activation keys (Enter, Space) additionally
// require the focused element to be on screen: an offscreen element cannot be activated safely, but
// navigation keys may still walk focus through controls that are merely scrolled out of view.
function keyTarget([selector, activating]) {
  const node = document.activeElement
  if (!node || node === document.body || node === document.documentElement) return true
  if (!node.matches(selector) || node.disabled || !node.checkVisibility()) return false
  const tokens = ((node.getAttribute('autocomplete') || node.form?.getAttribute('autocomplete')) || '').toLowerCase().split(/\s+/)
  if (tokens.some(token => /^(cc-|one-time-code$|current-password$|new-password$)/.test(token))) return false
  const box = node.getBoundingClientRect()
  const cx = box.left + box.width / 2, cy = box.top + box.height / 2
  if (cx < 0 || cy < 0 || cx >= innerWidth || cy >= innerHeight) return !activating
  // Another interactive control under the point would take the key; inert chrome such as a sticky
  // header or plain text is harmless, so focus behind it may still receive the press.
  const covering = document.elementFromPoint(cx, cy)?.closest(selector)
  if (covering) return covering === node || node.contains(covering)
  return true
}

// Write synthetic text into the exact held node inside one page script: focus it, native-set the
// value, dispatch input and change, and re-check eligibility on the same node before and after. No
// synthetic text is ever sent to whatever the page happens to have focused, so a field that moves
// focus on focus, focusin or a timer can never receive the write. Returns '' or a failure reason.
function writeValue(node, [text, x, y, selector, kind]) {
  const why = stillOffered(node, [x, y, selector, kind])
  if (why) return why
  node.focus()
  if (document.activeElement !== node) return 'focus'
  let proto = Object.getPrototypeOf(node)
  while (proto && !Object.getOwnPropertyDescriptor(proto, 'value')) proto = Object.getPrototypeOf(proto)
  if (!proto) return 'write'
  Object.getOwnPropertyDescriptor(proto, 'value').set.call(node, text)
  node.dispatchEvent(new InputEvent('input', { bubbles: true, data: text || undefined, inputType: text ? 'insertText' : 'deleteContent' }))
  node.dispatchEvent(new Event('change', { bubbles: true }))
  if (document.activeElement !== node) return 'focus'
  return stillOffered(node, [x, y, selector, kind])
}

// Re-measure the held control at action time and resolve a tap point given as whole-pixel offsets
// from its top-left corner. Returns the viewport point only when the control itself is still the
// listed one and the point lies inside it, inside the viewport and on the control, so a point
// hidden behind a sticky header or any other overlay is refused.
function tapPoint(node, [dx, dy, selector, kind, x, y]) {
  const stale = stillOffered(node, [x, y, selector, kind])
  if (stale === 'replaced') return { error: 'Tap target was replaced' }
  if (stale) return { error: 'Tap target is gone' }
  const box = node.getBoundingClientRect()
  if (dx < 0 || dy < 0 || dx > box.width || dy > box.height) return { error: 'Tap point left the control' }
  const px = box.left + dx, py = box.top + dy
  if (px < 0 || py < 0 || px >= innerWidth || py >= innerHeight) return { error: 'Tap point is outside the viewport' }
  const hit = document.elementFromPoint(px, py)
  if (!hit || !(hit === node || node.contains(hit))) return { error: 'Tap point is covered' }
  return { x: px, y: py }
}

// Isolated synthetic clipboard, installed in every frame before page scripts run. It replaces
// navigator.clipboard with a one-way accessor whose writes are reported to the trusted driver over a
// Playwright binding, so a copy action never reaches the operating system clipboard. The legacy copy
// event path is observed the same way and cancelled. The driver holds the only state: counts, the
// size and a SHA-256 digest of the current text. No page script can read the text back, re-define the
// accessor or reach the reporting closure, so a candidate cannot forge a write, only perform one.
// The operator can start the run with the synthetic clipboard already revoked through
// MW_QA_CLIPBOARD=unavailable, so the app's own behaviour with an unavailable or permission-denied
// clipboard — the async API rejecting and its legacy fallback still being observed — is exercised
// without any cooperation from the page. Calling window.__qaClipboardUnavailable revokes the
// synthetic clipboard for the rest of the run the same way. Revocation is one-way and only ever
// denies writes: a page can use it against itself, never to fake a successful copy.
function installClipboard({ CLIP, startUnavailable }) {
  const report = window[CLIP]
  delete window[CLIP] // The raw binding disappears; only the closure keeps it.
  let available = !startUnavailable // Closure state the page can only turn off.
  window.__qaClipboardUnavailable = () => { available = false }
  const deny = () => { report('denied'); return Promise.reject(new DOMException('Clipboard write was denied', 'NotAllowedError')) }
  // write accepts ClipboardItem list entries, as a real clipboard does; their text/plain payload is
  // reported like a writeText payload. An entry without a text/plain payload cannot write.
  const stub = () => ({
    writeText: data => typeof data !== 'string' || !available ? deny()
      : Promise.resolve(report('api', data)).then(() => {}),
    write: items => {
      if (!available) return deny()
      const item = Array.from(items || []).find(i => i && Array.isArray(i.types) &&
        i.types.includes('text/plain') && typeof i.getType === 'function')
      return item ? item.getType('text/plain').then(blob => blob.text()).then(text => { report('api', text) }) : deny()
    },
    readText: () => Promise.resolve('') // The text stays inside the driver; the page cannot read it back.
  })
  const access = { configurable: false, get: stub }
  // Shadow the prototype accessor too, so the native clipboard is unreachable even through
  // Object.getOwnPropertyDescriptor(Navigator.prototype, 'clipboard').get.call(navigator).
  try { Object.defineProperty(Navigator.prototype, 'clipboard', access) } catch {}
  Object.defineProperty(navigator, 'clipboard', access)
  // A capture-phase window listener runs before document and element handlers, so a page handler
  // cannot hide the event from it with stopPropagation, and its preventDefault keeps the OS clipboard
  // out of the legacy fallback path. Because the data is set by handlers that run after this listener,
  // the report is deferred one turn and reads what a DataTransfer setData wrapper captured during the
  // dispatch: reading the DataTransfer after the dispatch would return only Chromium's protected-mode
  // empty string, so a handler that stops propagation after setting the data would be lost. A fallback
  // that sets no data — the common `textarea.select(); execCommand('copy')` shape — is still an
  // observed, cancelled write, recorded with empty text. Exactly one report is made per copy event.
  const observe = event => {
    event.preventDefault()
    let text = ''
    const transfer = event.clipboardData
    if (transfer) {
      try {
        const setData = transfer.setData
        transfer.setData = (type, data) => {
          if (String(type).toLowerCase() === 'text/plain') text = String(data)
          return setData.call(transfer, type, data)
        }
      } catch {}
    }
    setTimeout(() => {
      if (!text && transfer) { try { text = transfer.getData('text/plain') || '' } catch {} }
      report('fallback', text)
    }, 0)
  }
  window.addEventListener('copy', observe, true)
}

// Page functions are serialized without their closure, so a page function that calls a helper
// carries the helper's source with it.
function bundled(fn, helpers) {
  return new Function(`return (...args) => {\n${helpers.map(helper => helper.toString()).join('\n')}\nreturn (${fn.toString()})(...args)\n}`)()
}

// Perform one browser action. Nothing here evaluates model text as code or leaves the preview.
// Clicks and writes both revalidate the exact listed element handle immediately before acting.
async function act(page, reply, viewport, mark) {
  const { action } = reply
  if (action === 'scroll') {
    if (reply.to) {
      const scrolled = await page.evaluate(scrollToFrame, [reply.to, CONTROLS])
      if (scrolled.error) throw new Stop(scrolled.error)
      return
    }
    return page.mouse.wheel(0, (reply.direction === 'down' ? 0.8 : -0.8) * VIEWPORTS[viewport].height)
  }
  // Keys land on whatever holds focus; never let them reach an excluded, obscured or unlisted
  // control. The guard runs on the real activeElement right before the press: an autofocus
  // password, card or one-time-code field, or an unlisted button reached by Tab, is blurred
  // and the run blocks instead.
  if (action === 'press') {
    const ok = await page.evaluate(keyTarget, [CONTROLS, ['Enter', 'Space'].includes(reply.key)]).catch(() => false)
    if (!ok) {
      await page.evaluate(() => { const node = document.activeElement; if (node && node !== document.body) node.blur() }).catch(() => {})
      throw new Stop('Keys land only on a listed control or on empty focus; blurred whatever held focus')
    }
    return page.keyboard.press(reply.key)
  }
  if (action === 'reload') return page.reload()
  const control = reply.control
  await confirm(page, control)
  if (action === 'tap') {
    // Re-measure the held control and hit target now, then touch the exact point with emulated touch.
    const point = await control.el.evaluate(bundled(tapPoint, [stillOffered]), [reply.x, reply.y, CONTROLS, control.kind, control.x, control.y])
    if (point.error) throw new Stop(point.error)
    return page.touchscreen.tap(point.x, point.y)
  }
  if (action === 'click') {
    // ElementHandle.click carries a hit-target interceptor: if the page swaps the control on
    // pointerenter, the events are swallowed. That can resolve silently, so a capture listener
    // confirms the click was really delivered to the page.
    try {
      // The page itself stamps the moment the click is delivered: the observation window starts at
      // the click's actual dispatch, never during the driver's preparation (confirm, hit-target set-up).
      await control.el.evaluate(node => { window.__qaClick = false; window.__qaClickAt = 0; node.ownerDocument.addEventListener('click', () => { window.__qaClick = true; window.__qaClickAt = Date.now() }, { capture: true, once: true }) })
      await control.el.click({ timeout: 5000, noWaitAfter: true })
      const delivered = await page.evaluate(() => ({ ok: window.__qaClick === true, at: window.__qaClickAt || 0 })).catch(() => ({ ok: true, at: 0 })) // A navigation counts as delivered.
      if (mark) mark.dispatchedAt = delivered.at || Date.now()
      if (!delivered.ok) {
        const why = await control.el.evaluate(bundled(stillOffered, []), [control.x, control.y, CONTROLS, control.kind]).catch(() => '')
        throw why === 'replaced'
          ? new Stop(`The control "${control.label}" was replaced on screen`)
          : new Stop(`The click on "${control.label}" did not land on it`)
      }
    } catch (error) {
      if (error instanceof Stop) throw error
      throw new Stop(`Could not click "${control.label}"`)
    } finally {
      await control.el.dispose().catch(() => {})
    }
    return
  }
  const target = control.el
  try {
    if (action === 'fill' || action === 'clear') {
      // The whole write is one script on the held node, never an insertText to the focused element.
      const why = await target.evaluate(bundled(writeValue, [stillOffered]), [action === 'clear' ? '' : reply.text, control.x, control.y, CONTROLS, control.kind])
      if (why) throw why === 'replaced'
        ? new Stop(`The control "${control.label}" was replaced on screen`)
        : why === 'focus'
          ? new Stop(`Focus moved away from "${control.label}" during the ${action}`)
          : new Stop(`The control "${control.label}" is no longer offered`)
    }
    else if (action === 'select') {
      // Pick by index among the offered labels: duplicate or long labels stay unambiguous.
      const index = control.options.indexOf(reply.option)
      if (index < 0) throw new Stop(`"${reply.option}" is no longer offered in "${control.label}"`)
      await target.selectOption({ index }, { timeout: 5000 })
    }
    else await target.setChecked(reply.checked, { timeout: 5000 })
  } catch (error) {
    if (error instanceof Stop) throw error
    throw new Stop(`Could not ${action} "${reply.control.label}"`)
  } finally {
    await target.dispose().catch(() => {})
  }
}

// Precise bounded scrolling: scroll by exactly the distance that places the chosen control edge at the requested
// whole-pixel offset from the viewport top, or jump to the page ends. The result is clamped into the page.
function scrollToFrame([to, selector]) {
  const max = Math.max(0, document.documentElement.scrollHeight - innerHeight)
  let top
  if (to.viewport) top = to.viewport === 'top' ? 0 : max
  else {
    const node = document.querySelectorAll(selector)[to.control.index]
    if (!node || !node.checkVisibility()) return { error: 'Scroll target is gone' }
    const box = node.getBoundingClientRect()
    const edge = to.edge === 'top' ? box.top : to.edge === 'bottom' ? box.bottom : box.top + box.height / 2
    top = scrollY + edge - Math.max(0, Math.min(to.offset, innerHeight))
  }
  window.scrollTo(0, Math.max(0, Math.min(Math.round(top), max)))
  return { y: scrollY }
}

async function run(argv) {
  // One optional flag: --expect runs only the rendered-state preflight and never calls the model, --expect-session
  // checks the same state in a normal session before its first model call.
  let flag = null, expectFile = null
  if (argv[0] === '--expect' || argv[0] === '--expect-session') { flag = argv[0]; expectFile = argv[1]; argv = argv.slice(2) }
  const [target, model] = argv
  if (!MW_QA_DIR || !MW_REVISION || !MW_OBSERVED_REVISION) throw new Stop('Missing QA environment')
  if (!target || !model || (flag && !expectFile) || !path.isAbsolute(model)) throw new Stop('Usage: qa-interactive.cjs [--expect FILE | --expect-session FILE] <preview URL> <absolute model path>')
  const asserts = requiredAsserts(), tests = testEvidence()
  if (!asserts) throw new Stop('The mapped fixture assertions are invalid')
  const expected = expectFile ? readExpect(expectFile) : null, preflight = flag === '--expect'
  // The operator supplies the expected digest of the text a copy action must place on the synthetic
  // clipboard, computed offline from the verified expected text. Never the text itself, and never
  // anything candidate-supplied.
  const expect = MW_QA_COPY.trim().toLowerCase()
  if (expect && !SHA256.test(expect)) throw new Stop('The expected clipboard digest is invalid')
  const noRequests = MW_QA_NO_REQUESTS === '1'
  // A trusted clipboard mode lets the operator exercise an app against an unavailable or denied
  // clipboard from the start. It can only deny writes, never forge them.
  const clipboard = MW_QA_CLIPBOARD.trim().toLowerCase()
  if (clipboard && clipboard !== 'unavailable') throw new Stop('The clipboard mode is invalid: use unavailable')
  const start = new URL(target), base = start.origin
  // A preflight checks the fixture's own rendered state and never holds requests.
  const holds = preflight ? null : parseHolds(MW_QA_HOLDS)
  // The loading tour spends the same step budget: each of its screenshots is a step, and a pass still needs an
  // interactive step and a verdict step afterwards. A budget too small for both blocks before any browser starts.
  const tour = holds ? holds.widths.length + 2 : 0
  if (holds && tour + 2 > MAX_STEPS) throw new Stop(`Step limit of ${MAX_STEPS} is too small for a loading tour of ${tour} screenshots and interactive QA`)
  const deadline = Date.now() + RUN_MS
  const browser = await chromium.launch({ chromiumSandbox: chromiumSandbox() })
  let context = null, recording = null
  // Held requests are kept per kind, so script and API can be released separately. Each group holds from the
  // start of the loading tour until its own release.
  const held = { script: [], api: [] }, seen = new Set(), holding = { script: false, api: false }
  // Always clean up: release any still-held routes, remove every route and flush the video on every exit path,
  // including a blocked run, a loading-state failure and a Stop during the tour.
  const finish = async () => {
    const done = context
    if (!done) return
    context = null
    holding.script = holding.api = false
    await Promise.all([...held.script.splice(0), ...held.api.splice(0)].map(route => route.continue().catch(() => {})))
    await done.unrouteAll({ behavior: 'ignoreErrors' }).catch(() => {})
    await done.close().catch(() => {}) // Flush the final video frames before copying.
    if (recording) await recording.saveAs(path.join(MW_QA_DIR, 'run.webm')).catch(() => {})
  }
  try {
    const video = MW_QA_VIDEO === '1' && !preflight ? { recordVideo: { dir: process.cwd(), size: holds ? LOADING_VIEWPORTS[1440] : VIEWPORTS.desktop } } : {}
    context = await browser.newContext({ viewport: VIEWPORTS.desktop, hasTouch: true, serviceWorkers: 'block', acceptDownloads: false, ...video })
    // Requests stay on the preview. The operator must still isolate the host network. With holds, matching
    // same-origin script and API requests wait separately until the loading tour releases their group.
    // Every attempt is counted by origin and method group: served preview reads, write attempts on the
    // preview, and attempted requests to other origins, which are always aborted, so blocked equals
    // attempted there. Counts only, saturating, never URLs, headers or bodies. A served or blocked count
    // proves browser traffic only, never a server side effect; server effects need Test Runner evidence.
    let served = 0, previewWrite = 0, external = 0, externalWrite = 0
    let win = { served: 0, write: 0, external: 0, externalWrite: 0 }
    await context.route('**/*', route => {
      const request = route.request(), url = new URL(request.url())
      const read = ['GET', 'HEAD'].includes(request.method())
      if (url.origin !== base) {
        external = bump(external); win.external = bump(win.external)
        if (!read) { externalWrite = bump(externalWrite); win.externalWrite = bump(win.externalWrite) }
        return route.abort('blockedbyclient')
      }
      if (!read) { previewWrite = bump(previewWrite); win.write = bump(win.write) }
      served = bump(served); win.served = bump(win.served)
      const type = request.resourceType()
      const kind = type === 'script' && holding.script && heldMatch(holds.script, url.pathname) ? 'script'
        : (type === 'xhr' || type === 'fetch') && holding.api && heldMatch(holds.api, url.pathname) ? 'api' : null
      if (!kind) return route.continue()
      seen.add(kind)
      held[kind].push(route) // Held: the navigation shows its real loading state until the tour releases it.
    })
    // Playwright's HTTP routing does not intercept WebSocket connections, so every socket is routed
    // with routeWebSocket, registered before any page exists. A socket to another origin is an
    // attempted external request with a write channel that is really closed here before it connects;
    // a socket to the preview is delivered with connect() as a write-capable connection. WebSocket
    // origins are normalized to their http form for the comparison only. Counts only, never URLs or
    // payloads, and an attempted external socket is counted as an attempt that this handler blocked.
    await context.routeWebSocket('**/*', route => {
      const url = new URL(route.url().replace(/^ws/, 'http'))
      if (url.origin !== base) {
        external = bump(external); win.external = bump(win.external)
        externalWrite = bump(externalWrite); win.externalWrite = bump(win.externalWrite)
        return route.close() // Blocked before any byte can be sent to the other origin.
      }
      previewWrite = bump(previewWrite); win.write = bump(win.write)
      served = bump(served); win.served = bump(win.served)
      route.connectToServer()
    })
    // The trusted clipboard store lives here in the driver, not in the page, so it survives navigations
    // and reloads and no page script can overwrite it or stub the digest.
    const clip = { text: null, writes: 0, api: 0, fallback: 0, denied: 0 }
    const digest = text => crypto.createHash('sha256').update(Buffer.from(text, 'utf8')).digest('hex')
    const clipBinding = async (_source, kind, data) => {
      if (kind === 'denied') { clip.denied = bump(clip.denied); return }
      if ((kind !== 'api' && kind !== 'fallback') || typeof data !== 'string') return
      clip.text = data, clip.writes = bump(clip.writes), clip[kind] = bump(clip[kind])
    }
    // The binding name is random per run and dropped from the page after the install script runs.
    const CLIP = '__mwClip' + crypto.randomBytes(12).toString('hex')
    await context.exposeBinding(CLIP, clipBinding)
    await context.addInitScript(installClipboard, { CLIP, startUnavailable: clipboard === 'unavailable' })
    const page = await context.newPage()
    context.on('page', popup => popup.close().catch(() => {}))
    page.on('dialog', dialog => dialog.dismiss().catch(() => {}))
    page.setDefaultTimeout(15000)
    recording = page.video()
    // Clipboard and request observations over the window since the previous observation: what the
    // actions since then wrote to the synthetic clipboard and attempted over the network. Counts, the
    // size and a digest only, never text, URLs, headers or bodies. Per-viewport totals accumulate the
    // same windows, so a pass can show clipboard equality and zero requests at every width.
    let prev = { writes: 0, api: 0, fallback: 0, denied: 0 }, proof = null, prevActions = 0
    const views = {}
    async function sample() {
      const wrote = clip.writes > prev.writes
      const copy = { writes: clip.writes - prev.writes, api: clip.api - prev.api,
        fallback: clip.fallback - prev.fallback, denied: clip.denied - prev.denied,
        bytes: clip.text === null ? 0 : Buffer.byteLength(clip.text, 'utf8'),
        match: expect ? (wrote ? (clip.text !== null && digest(clip.text) === expect ? 'matched' : 'wrong') : 'none')
          : (wrote ? 'written' : 'none') }
      if (wrote && clip.text !== null) proof = { writes: clip.writes, api: clip.api, fallback: clip.fallback,
        denied: clip.denied, bytes: Buffer.byteLength(clip.text, 'utf8'), sha256: digest(clip.text) }
      prev = { writes: clip.writes, api: clip.api, fallback: clip.fallback, denied: clip.denied }
      const requests = { ...win }
      win = { served: 0, write: 0, external: 0, externalWrite: 0 }
      const t = views[viewport] ??= { actions: 0, writes: 0, api: 0, fallback: 0, denied: 0, matched: 0, wrong: 0,
        served: 0, write: 0, external: 0, externalWrite: 0 }
      t.actions = Math.min(t.actions + Math.max(0, interactions - prevActions), MAX_REQUESTS)
      prevActions = interactions
      t.writes = Math.min(t.writes + copy.writes, MAX_REQUESTS)
      t.api = Math.min(t.api + copy.api, MAX_REQUESTS)
      t.fallback = Math.min(t.fallback + copy.fallback, MAX_REQUESTS)
      t.denied = Math.min(t.denied + copy.denied, MAX_REQUESTS)
      if (copy.match === 'matched') t.matched = Math.min(t.matched + 1, MAX_REQUESTS)
      if (copy.match === 'wrong') t.wrong = Math.min(t.wrong + 1, MAX_REQUESTS)
      for (const k of Object.keys(requests)) t[k] = Math.min(t[k] + requests[k], MAX_REQUESTS)
      return { copy, requests }
    }
    // The bounded evidence for the whole run, tied to the confirmed revision, the last viewport and the
    // observed actions. Counts, the size and a bounded match status only, computed from the run totals
    // so a denial after the last write is still counted and the status names matched, wrong, written or
    // none. Never text, URLs, headers, bodies, a digest or screenshots: a digest of short synthetic text
    // can be brute-forced, so it is derived from the copied data and never exported.
    const snapshot = () => {
      const wrote = clip.writes > 0
      const match = expect ? (wrote && clip.text !== null && digest(clip.text) === expect ? 'matched'
        : wrote ? 'wrong' : 'none') : wrote ? 'written' : 'none'
      return { revision: MW_REVISION, viewport, actions: interactions,
        copy: { writes: clip.writes, api: clip.api, fallback: clip.fallback, denied: clip.denied,
          bytes: clip.text === null ? 0 : Buffer.byteLength(clip.text, 'utf8'), match },
        requests: { served, write: previewWrite, external, externalWrite, blocked: external }, views }
    }
    const blockedStop = message => Object.assign(new Stop(message), { evidence: snapshot() })
    async function observe() {
      const response = await page.request.get(base + '/api/version', { maxRedirects: 0, timeout: 15000 })
      const revision = response.ok() && (await response.json().catch(() => ({}))).revision
      if (!revision || revision !== MW_REVISION) throw new Stop('Wrong version')
      return revision
    }

    await observe()
    let shots = 0, interactions = 0, viewport = 'desktop', result, history = [], pending, wrongPanel
    if (holds) {
      // Loading tour: a real navigation with the selected requests held, the loading panels observed at every
      // configured width and on back and forward, then the release of both groups. Every wait is bounded by the run limit.
      const timeLeft = ms => {
        if (Date.now() >= deadline) throw new Stop(`Run time limit of ${Math.round(RUN_MS / 1000)} seconds reached after ${shots} steps`)
        return Math.max(1, Math.min(ms, deadline - Date.now()))
      }
      const panels = async label => {
        // Poll both panels: a visible hidden panel fails at once instead of waiting out a selector.
        const until = Date.now() + timeLeft(15000)
        for (;;) {
          const state = await page.evaluate(([visible, hidden]) => {
            const show = document.querySelector(visible), hide = document.querySelector(hidden)
            return { show: !!show && show.checkVisibility() !== false, kept: !hide || hide.checkVisibility() === false }
          }, [holds.visible, holds.hidden]).catch(() => { throw new Stop('The held page did not render the configured panels') })
          if (!state.kept) { wrongPanel ||= `The configured hidden panel ${holds.hidden} was visible ${label}`; return }
          if (state.show) return
          if (Date.now() > until) throw new Stop(`The held page did not reach its loading state ${label}`)
          await page.waitForTimeout(100)
        }
      }
      // One numbered loading screenshot inside the step budget, with its revision, phase and viewport in the history.
      const shoot = async action => {
        if (shots >= MAX_STEPS) throw new Stop(`Step limit of ${MAX_STEPS} reached during the loading tour`)
        timeLeft(1)
        const screenshot = await page.screenshot({ path: path.join(MW_QA_DIR, ++shots + '.png') })
        if (screenshot.length > MAX_SHOT_BYTES) throw new Stop('Screenshot too large')
        history.push({ step: shots, path: new URL(page.url()).pathname, viewport, action, phase: 'loading', revision: MW_REVISION })
        if (history.length > 24) history.splice(0, history.length - 24)
      }
      // Released API requests settle only when their response body completes: fetch and XHR never block the load event.
      const settle = async requests => {
        let timer
        const limit = new Promise(resolve => { timer = setTimeout(() => resolve('timeout'), timeLeft(15000)) })
        const done = Promise.all(requests.map(request => request.response()
          .then(response => response ? response.finished() : new Error('failed'))
          .then(error => error ? 'failed' : 'finished', () => 'failed')))
        const outcome = await Promise.race([done, limit])
        clearTimeout(timer)
        if (outcome === 'timeout') throw new Stop('Held requests did not settle')
        if (outcome.includes('failed')) throw new Stop('A held request failed after its release')
      }
      const release = async () => {
        // Missing requests cannot pass: every selected group must have matched at least once. Script is released
        // first, because a held script often starts the API request itself, so the API request appears only then.
        if (holds.script.length) {
          if (!seen.has('script')) throw new Stop('No script request matched the hold configuration')
          holding.script = false
          await Promise.all(held.script.splice(0).map(route => route.continue().catch(() => {})))
        }
        if (holds.api.length) {
          const until = Date.now() + timeLeft(15000)
          while (!seen.has('api') && Date.now() <= until) await page.waitForTimeout(100)
          if (!seen.has('api')) throw new Stop('No api request matched the hold configuration')
          holding.api = false
          const requests = held.api.map(route => route.request())
          await Promise.all(held.api.splice(0).map(route => route.continue().catch(() => {})))
          await settle(requests)
        }
        // Scripts block the load event, so the page must also finish loading once everything is released.
        await page.waitForLoadState('load', { timeout: timeLeft(15000) }).catch(() => { throw new Stop('Held requests did not settle') })
      }
      holding.script = holds.script.length > 0
      holding.api = holds.api.length > 0
      const response = await page.goto(start.href, { waitUntil: 'commit', timeout: timeLeft(15000) }).catch(() => { throw new Stop('The held page did not start loading') })
      if (!response?.ok() || new URL(page.url()).origin !== base) throw new Stop('Preview unavailable')
      for (const width of holds.widths) {
        viewport = width
        await page.setViewportSize(LOADING_VIEWPORTS[width])
        await page.waitForTimeout(250)
        await panels(`during loading at ${width} px`)
        await shoot('load')
      }
      // Back and forward on the held page: a same-page history entry makes both traversals real while the
      // requests stay held, so the loading panels are observed on back and forward too.
      await page.evaluate(() => { location.hash = 'loading-tour' })
      await page.goBack({ waitUntil: 'commit', timeout: timeLeft(15000) }).catch(() => { throw new Stop('The held page did not go back') })
      await panels('after going back')
      await shoot('back')
      await page.goForward({ waitUntil: 'commit', timeout: timeLeft(15000) }).catch(() => { throw new Stop('The held page did not go forward') })
      await panels('after going forward')
      await shoot('forward')
      await release()
      // A transient wrong panel is a defect even when the settled page is right.
      if (wrongPanel) throw new Fail(wrongPanel.slice(0, MAX_REASON))
      // The preview must still serve the assigned revision once the held requests settled.
      await observe()
      viewport = 'desktop'
      await page.setViewportSize(VIEWPORTS.desktop)
    } else {
      const response = await page.goto(start.href)
      if (!response?.ok() || new URL(page.url()).origin !== base) throw new Stop('Preview unavailable')
    }
    // The rendered state must match the scenario's trusted expectation before any model call: the preflight stops
    // here and the session itself must open the same state. A loading tour checks its own panels instead.
    if (expected && !holds) {
      try {
        await expectedState(page, expected, start, deadline)
      } catch (error) {
        if (!(error instanceof Stop)) throw error
        await finish()
        return { verdict: 'blocked', reason: error.message, setup: true }
      }
      if (preflight) {
        await finish()
        return { verdict: 'pass', reason: 'The fixture rendered the expected state' }
      }
    }
    // A download start is observed only inside the bounded window of the click being observed:
    // from the moment the page itself records the click's dispatch until a short grace expires,
    // always closed before the driver settles, takes the screenshot or waits for the model. Each
    // event is timestamped on arrival and reserved to at most one click; the driver always waits
    // the whole grace before deciding, so a later event in the same window cannot be collapsed
    // into an earlier one unnoticed. A download at any other time — during the driver's
    // preparation of a click, while it settles, takes a screenshot or waits for the model, on a
    // scroll, viewport change or restart, before the first click or after the verdict — falls
    // outside every window and is discarded, never attributed. acceptDownloads stays false: the
    // transfer is cancelled and no filename, URL or byte is ever read. "started" never means
    // saved or correct; no event stays silent either way.
    let downloads = []
    page.on('download', () => { downloads.push({ at: Date.now(), used: false }); if (downloads.length > 64) downloads.splice(0, downloads.length - 64) })
    while (!result) {
      if (Date.now() > deadline) throw new Stop(`Run time limit of ${Math.round(RUN_MS / 1000)} seconds reached after ${shots} steps`)
      await page.waitForLoadState().catch(() => {})
      await page.waitForTimeout(500) // Let the last action settle on screen.
      if (new URL(page.url()).origin !== base) throw new Stop('Left the preview')
      let observed = null
      if (pending) { observed = await sample(); record(history, pending.step, page, viewport, pending.reply, pending.control, pending.download, observed); pending = null }
      // The loading tour and the interactive steps share one step budget; nothing is captured beyond it.
      if (shots >= MAX_STEPS) throw new Stop(`Step limit of ${MAX_STEPS} reached without a verdict`)
      const screenshot = await page.screenshot({ path: path.join(MW_QA_DIR, ++shots + '.png') })
      if (screenshot.length > MAX_SHOT_BYTES) throw new Stop('Screenshot too large')
      const last = shots >= MAX_STEPS
      // Collect the exact element handles in the trusted driver. The model's JSON brief never holds them.
      let actions = []
      if (!last) {
        const nodes = await page.evaluateHandle(visibleControlNodes, [CONTROLS, MAX_ACTIONS])
        actions = await nodes.evaluate(bundled(describeControls, []), CONTROLS)
        let at = 0
        for (const item of (await nodes.getProperties()).values()) {
          actions[at++].el = item.asElement()
        }
        await nodes.dispose()
        if (actions.length !== at) throw new Stop('The preview page could not be inspected')
      }
      const messages = await page.evaluate(visibleMessages, MAX_MESSAGES)
      const choices = last ? VERDICTS : [...ACTIONS, ...VERDICTS]
      // Layout observations come from this same page, so no extra request, page or screenshot is made.
      const layout = await page.evaluate(observeLayout, viewport)
      const brief = { title: MW_TITLE, criteria: MW_CRITERIA, revision: MW_REVISION, phase: 'live', step: shots, maxSteps: MAX_STEPS,
        // The standard design principle rides only on UI changes; the runner sets it.
        design_principle: process.env.MW_DESIGN_PRINCIPLE || undefined,
        scenario: MW_QA_SCENARIO_NOTE,
        secondsLeft: Math.max(0, Math.round((deadline - Date.now()) / 1000)), viewport,
        path: new URL(page.url()).pathname, choices,
        actions: actions.map(({ x, y, el, index, ...shown }, id) => ({ id, ...shown })),
        messages, history: history.slice(-5), layout, notes: NOTES, tables: await page.evaluate(probe), screenshot: screenshot.toString('base64'),
        // Bounded clipboard and request counts for the window since the last observation, kept apart
        // from the visible criteria. No text, no URLs, no headers, no bodies, no console output.
        observed: observed ?? await sample(),
        // Automated proof the model cannot see on screen, kept apart from the visible criteria.
        tests, asserts, fixtureOnly: asserts.length > 0 }
      const reply = parse(await ask(model, brief, deadline), choices, actions)
      // The run limit may expire while the model was thinking; a late reply must not act.
      if (Date.now() >= deadline) throw new Stop(`Run time limit of ${Math.round(RUN_MS / 1000)} seconds reached after ${shots} steps`)
      let clickDownload = false
      if (reply.verdict) result = reply
      else if (reply.action === 'viewport') await page.setViewportSize(VIEWPORTS[viewport = reply.name])
      else if (reply.action === 'restart') await page.goto(start.href) // Only the original validated preview URL.
      else if (reply.action === 'click') {
        // act() reads back the exact dispatch time the page stamped, so nothing before or after
        // the click's own bounded window — preparation, settle, screenshot, model wait — can be
        // credited to it. The grace is always awaited in full, then the first event that no
        // earlier click has already reserved is attributed to this click.
        const mark = {}
        await act(page, reply, viewport, mark)
        const from = mark.dispatchedAt, until = from + DOWNLOAD_MS
        while (Date.now() < until) await page.waitForTimeout(Math.min(50, until - Date.now()))
        const hit = downloads.find(d => !d.used && d.at >= from && d.at <= until)
        if (hit) hit.used = true
        clickDownload = !!hit
        // A reload or a lone key changes nothing on screen by itself: like restart, it is not interaction.
        interactions++
      }
      else {
        await act(page, reply, viewport)
        // A reload or a lone key changes nothing on screen by itself: like restart, it is not interaction.
        if (reply.action !== 'reload' && reply.action !== 'press') interactions++
      }
      if (!reply.verdict) pending = { step: shots, reply, control: reply.control, download: clickDownload }
    }
    if (result.verdict === 'pass' && !interactions) throw new Stop('A pass requires interaction')
    // A pass on the visible flow completes fixture-only requirements only with the mapped assertions proven.
    // Missing or stale proof is inconclusive. A fail is never changed.
    const gaps = result.verdict === 'pass' ? unproven(tests, asserts) : []
    if (gaps.length) {
      const state = tests.status === 'stale' ? 'stale' : 'missing'
      throw new Stop(`Automated proof is ${state} for mapped fixture assertions: ${gaps.map(a => `${a.flow} ${a.suite} ${a.assertion}`).join(', ')}`.slice(0, MAX_REASON))
    }
    // A pass that a copy action should back stands only with a write observed on the isolated synthetic
    // clipboard whose digest equals the expected one exactly. Wrong copy, a copy the app denies without
    // any write, or no write at all is missing evidence and blocks the run. A fail or blocked verdict is
    // never changed.
    if (result.verdict === 'pass' && expect) {
      if (!proof) throw blockedStop('Clipboard proof is missing')
      if (proof.sha256 !== expect) throw blockedStop('Clipboard proof does not match the expected copy')
    }
    // A no-request pass claims nothing was sent: any attempted request, delivered on the preview or
    // blocked beyond it, breaks that claim. The blocked verdict still carries the counts.
    if (result.verdict === 'pass' && noRequests && (previewWrite || external))
      throw blockedStop(`A no-request pass attempted ${previewWrite + external} request${previewWrite + external === 1 ? '' : 's'} on or beyond the preview`.slice(0, MAX_REASON))
    const revision = await observe()
    await finish() // Routes are removed, held requests released and the video flushed on every exit path.
    fs.writeFileSync(MW_OBSERVED_REVISION, revision)
    return { ...result, evidence: snapshot() }
  } catch (error) {
    // Every exit path cleans up routes, closes the context and flushes the video, including a Stop during the
    // loading tour with requests still held.
    await finish().catch(() => {})
    // The loading tour found a defect: the verdict is fail, never pass, with the screenshots and video as evidence.
    if (error instanceof Fail) return { verdict: 'fail', reason: error.message.slice(0, MAX_REASON) }
    throw error
  } finally {
    await browser.close()
  }
}

run(process.argv.slice(2)).then(result => {
  console.log(JSON.stringify(result))
  if (result.setup) process.exitCode = 78
}, error => {
  if (!(error instanceof Stop)) console.error(error.message)
  console.log(JSON.stringify({ verdict: 'blocked', reason: error instanceof Stop ? error.message : 'Interactive QA failed',
    ...(error instanceof Stop && error.evidence ? { evidence: error.evidence } : {}) }))
  process.exitCode = 75
})
