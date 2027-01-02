#!/usr/bin/env node
// Trusted interactive QA wrapper for Mainworks. It starts the operator's isolated preview, runs the existing
// qa-interactive.cjs driver against it, writes MW_QA_RESULT and always stops the preview.
// See v3/docs/qa.md#use-the-reusable-wrapper for installation and the preview launcher contract.
'use strict'
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const USAGE = 'Usage: qa-interactive-wrapper.cjs --launcher <absolute path> --model <absolute path> [--path /start [--copy <sha-256 digest>] [--no-requests] [--clipboard unavailable] | --scenarios <absolute file> --fixtures <absolute directory>] [--start-seconds N] [--preflight-seconds N] [--driver <absolute path>]'
const SAFE_PATH = '/usr/local/bin:/usr/bin:/bin'
const STOP_MS = 5000, MAX_LINE = 512, MAX_OUTPUT = 65536, MAX_LOG = 262144, MAX_REASON = 4000, MAX_SHOTS = 60
// The only settings the driver sees. MW_QA_MAX_STEPS and MW_QA_RUN_MS carry the project's limits from Mainworks.
const FORWARD = ['PLAYWRIGHT_BROWSERS_PATH', 'MW_QA_STEP_MS', 'MW_QA_MAX_STEPS', 'MW_QA_RUN_MS', 'MW_DESIGN_PRINCIPLE']
// The driver caps its run at 30 minutes. Allow one more minute for startup and the final revision check.
const driverMs = env => Math.max(10000, Math.min(1800000, Number(env.MW_QA_RUN_MS) || 600000)) + 60000
const REQUIRED = ['MW_REVISION', 'MW_SCENARIO_TREE', 'MW_QA_DIR', 'MW_OBSERVED_REVISION', 'MW_QA_RESULT']
const PNG = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
const WEBM = Buffer.from([0x1a, 0x45, 0xdf, 0xa3])
const GUARD = '--guard' // Internal mode for the cleanup guard. Operators never pass it.
const SETUP = 'Setup missing: ' // Configuration a person must add. It is reported before any browser session.
const SETUP_EXIT = 78 // A launcher exits with this code when it does not provide the requested fixture.
// An unloadable preview is an environment fault, not a QA block: the wrapper probes the
// scenario's declared unavailable state before any model session and reports a fixed reason.
// The Validator retries such an attempt without charging the item and without a human hold.
const ENVFAULT = 'Environment fault: '
// The fixed reasons the driver reports for a missed rendered state. Any other wording is summarized, never quoted.
const SETUP_REASONS = /^(did not show the expected (element|text)|showed fewer than [1-9]\d? expected elements|redirected the scenario start path|could not evaluate the expected selector)$/
const DRIVER_TIMEOUT = 'The interactive QA driver timed out'
const NAME = /^[a-z0-9][a-z0-9-]{0,63}$/ // Scenario, fixture and feature names.
const MAX_SCENARIOS = 65536
// Journey, suite and assertion names as the Test Runner flow check records them, and a work ID.
const FLOW = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$/, SUITE = /^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,127}$/
const ASSERTION = /^[a-zA-Z0-9][a-zA-Z0-9_.:@\/+-]{0,127}$/, WORK_ID = /^[1-9]\d{0,14}$/
const MAX_EVIDENCE = 65536, MAX_ITEMS = 64
// A scenario, --copy or --no-requests may bind the QA to the driver's isolated synthetic clipboard and
// request gate. Only the digest crosses this boundary, never the text itself.
const COPY = /^[0-9a-f]{64}$/

class Stop extends Error {} // An expected reason to block the run.
const children = new Set() // Process groups to stop on every exit path.
let work, sentinel, logged = 0, interrupted = false

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
const send = (pid, name) => { try { process.kill(pid, name); return true } catch { return false } }
const signal = (pid, name) => send(-pid, name)

// List live processes from /proc. Elsewhere the list is empty and only whole groups are stopped.
function processes() {
  let names = []
  try { names = fs.readdirSync('/proc') } catch {}
  const table = []
  for (const name of names) {
    if (!/^\d+$/.test(name)) continue
    try {
      const stat = fs.readFileSync(`/proc/${name}/stat`, 'utf8')
      const [state, ppid, pgid] = stat.slice(stat.lastIndexOf(')') + 2).split(' ')
      if (state !== 'Z') table.push({ pid: Number(name), ppid: Number(ppid), pgid: Number(pgid) })
    } catch {}
  }
  return table
}

// Find the given process groups and every descendant, including ones that started their own group,
// such as Chromium or a model call.
function family(roots) {
  const found = new Set()
  for (let grew = true; grew;) {
    grew = false
    for (const p of processes()) {
      if (p.pid <= 1 || p.pid === process.pid || found.has(p.pid)) continue
      if (roots.includes(p.pid) || roots.includes(p.pgid) || found.has(p.ppid)) {
        found.add(p.pid)
        grew = true
      }
    }
  }
  return found
}

// Freeze the whole family so nothing can escape by forking, then kill it.
function teardown(roots) {
  const doomed = new Set()
  for (let round = 0; round < 10; round++) {
    const fresh = [...family([...roots, ...doomed])].filter(pid => !doomed.has(pid))
    if (!fresh.length) break
    for (const pid of fresh) {
      doomed.add(pid)
      send(pid, 'SIGSTOP')
    }
  }
  for (const pid of roots) signal(pid, 'SIGKILL')
  for (const pid of doomed) send(pid, 'SIGKILL')
}

// The guard runs in its own process group and reads a pipe from the wrapper. If the wrapper dies without
// finishing, even by SIGKILL, the pipe closes and the guard stops every registered group and its descendants.
function guard() {
  const roots = [], dirs = []
  let buffer = '', finished = false, closed = false
  const close = () => {
    if (closed) return
    closed = true
    if (!finished) teardown(roots)
    for (const dir of dirs) {
      try { fs.rmSync(dir, { recursive: true, force: true }) } catch {}
    }
    process.exit(0)
  }
  process.stdin.setEncoding('utf8')
  process.stdin.on('data', chunk => {
    buffer += chunk
    for (let end = buffer.indexOf('\n'); end >= 0; end = buffer.indexOf('\n')) {
      const line = buffer.slice(0, end)
      buffer = buffer.slice(end + 1)
      if (/^pid [1-9]\d*$/.test(line)) roots.push(Number(line.slice(4)))
      else if (/^dir \/.*\/mw-qa-wrapper-[^/]+$/.test(line)) dirs.push(line.slice(4))
      else if (line === 'done') finished = true
    }
  })
  process.stdin.on('end', close)
  process.stdin.on('close', close)
  process.stdin.on('error', close)
}

// Start the guard before any preview or driver process exists.
function startGuard() {
  sentinel = spawn(process.execPath, ['--disable-sigusr1', __filename, GUARD], { cwd: '/', env: { PATH: SAFE_PATH }, stdio: ['pipe', 'ignore', 'ignore'], detached: true })
  sentinel.on('error', () => {})
  sentinel.stdin.on('error', () => {})
  if (!sentinel.pid) throw new Stop('The cleanup guard could not start')
  sentinel.unref()
}
const tell = line => { if (sentinel?.stdin.writable) sentinel.stdin.write(line + '\n') }

// Parse the operator's fixed configuration. The start path cannot leave the preview origin.
function options(argv) {
  const o = { path: '/', startSeconds: 120, preflightSeconds: 120, driver: path.join(__dirname, 'qa-interactive.cjs') }
  const keys = { '--launcher': 'launcher', '--model': 'model', '--path': 'path', '--driver': 'driver', '--start-seconds': 'startSeconds',
    '--scenarios': 'scenarios', '--fixtures': 'fixtures', '--copy': 'copy', '--clipboard': 'clipboard', '--preflight-seconds': 'preflightSeconds' }
  const flags = new Set(['--no-requests'])
  for (let i = 0; i < argv.length; i++) {
    if (flags.has(argv[i])) { o.noRequests = true; continue }
    if (!Object.hasOwn(keys, argv[i]) || argv[i + 1] === undefined) throw new Stop(USAGE)
    o[keys[argv[i]]] = argv[i + 1]
    i++
  }
  o.startSeconds = Number(o.startSeconds)
  o.preflightSeconds = Number(o.preflightSeconds)
  if (!o.launcher || !o.model || !(o.startSeconds > 0 && o.startSeconds <= 600) || !(o.preflightSeconds > 0 && o.preflightSeconds <= 600)) throw new Stop(USAGE)
  if (Boolean(o.scenarios) !== Boolean(o.fixtures)) throw new Stop('--scenarios and --fixtures must be given together')
  if (o.scenarios && argv.includes('--path')) throw new Stop('--path cannot be combined with --scenarios, which choose the start page')
  // Presence checks: a supplied but empty --copy, or one beside --scenarios, is refused, never ignored.
  if (argv.includes('--copy') && o.scenarios) throw new Stop('--copy cannot be combined with --scenarios, whose scenarios carry their own copy digest')
  if (argv.includes('--copy') && !COPY.test(o.copy)) throw new Stop('--copy needs a SHA-256 digest of 64 lowercase hex characters')
  if (o.clipboard !== undefined && o.clipboard !== 'unavailable') throw new Stop('--clipboard needs the mode unavailable')
  const start = startPath(o.path)
  if (start === null) throw new Stop('The start path must stay on the preview')
  o.path = start
  return o
}

// A start path on the preview, or null. Shared by --path and the scenario file.
function startPath(value) {
  if (typeof value !== 'string' || !value.startsWith('/')) return null
  let start
  try { start = new URL(value, 'http://127.0.0.1') } catch { return null }
  return start.origin === 'http://127.0.0.1' ? start.pathname + start.search + start.hash : null
}

const inside = (root, file) => {
  const rel = path.relative(root, file)
  return !path.isAbsolute(rel) && rel !== '..' && !rel.startsWith('..' + path.sep)
}

// Accept only operator files outside the candidate checkout. The wrapper never runs candidate files itself.
function trusted(file, label, trees, mode) {
  if (!path.isAbsolute(file)) throw new Stop(`The ${label} must be an absolute path`)
  const outside = `The ${label} must be outside the candidate checkout`
  if (trees.some(tree => inside(tree, path.resolve(file)))) throw new Stop(outside)
  let real
  try {
    real = fs.realpathSync(file)
    fs.accessSync(real, mode)
  } catch {
    throw new Stop(`The ${label} is unavailable`)
  }
  if (trees.some(tree => inside(tree, real))) throw new Stop(outside)
  if (!fs.statSync(real).isFile()) throw new Stop(`The ${label} is unavailable`)
  return real
}

// Accept only an operator directory outside the candidate checkout. Every problem is missing setup.
function trustedDirectory(dir, label, trees) {
  if (!path.isAbsolute(dir)) throw new Stop(`${SETUP}the ${label} must be an absolute path`)
  let real
  try { real = fs.realpathSync(dir) } catch { throw new Stop(`${SETUP}the ${label} does not exist`) }
  if (trees.some(tree => inside(tree, path.resolve(dir)) || inside(tree, real))) throw new Stop(`${SETUP}the ${label} must be outside the candidate checkout`)
  if (!fs.statSync(real).isDirectory()) throw new Stop(`${SETUP}the ${label} is not a directory`)
  return real
}

const plain = value => value !== null && typeof value === 'object' && !Array.isArray(value)
const named = (pattern, value) => typeof value === 'string' && pattern.test(value)
// Operator-selected loading holds for a scenario. Same-origin only, never a project or work branch.
const WIDTHS = { 390: true, 1440: true }
const holdPath = value => typeof value === 'string' && value.startsWith('/') && value.length <= 300 &&
  !value.includes('//') && !value.includes('?') && !value.includes('#') && !value.includes('\\') &&
  !value.split('/').some(part => part === '..' || part === '.')
function checkHolds(value) {
  const fail = message => { throw new Error(`holds ${message}`) }
  if (!plain(value)) fail('must be an object')
  // Script and API are selected separately; each group is optional, but at least one must be set.
  // Only the groups that are set travel to the driver, so a single-group hold stays single-group.
  const groups = {}
  for (const key of ['script', 'api']) {
    const list = value[key]
    if (list === undefined) continue
    if (!Array.isArray(list) || !list.length || list.length > 16 || !list.every(holdPath)) {
      fail(`${key} must list same-origin path prefixes starting with /`)
    }
    groups[key] = [...list]
  }
  if (!groups.script && !groups.api) fail('must select script or api requests to hold')
  if (!Array.isArray(value.widths) || !value.widths.length || value.widths.length > 4 ||
    !value.widths.every(width => typeof width === 'number' && Object.hasOwn(WIDTHS, width)) || new Set(value.widths).size !== value.widths.length) {
    fail('widths must list 390 and 1440 without repeats')
  }
  for (const key of ['visible', 'hidden']) {
    if (typeof value[key] !== 'string' || !value[key].trim() || value[key].length > 300) {
      fail(`${key} must be a short CSS selector for a loading panel`)
    }
  }
  return { ...groups, widths: [...value.widths], visible: value.visible, hidden: value.hidden }
}
const relative = value => typeof value === 'string' && value !== '' && !value.startsWith('/') &&
  !value.split('/').some(part => part === '..' || part === '.')

// A trusted expectation for the scenario's rendered state: a CSS selector for a visible element, optional literal
// text it must contain and an optional minimum number of such elements. It comes only from the operator's file.
// See v3/docs/qa.md#preflight-the-rendered-state.
function validSelector(selector) {
  if (typeof selector !== 'string' || !selector || selector.length > 256 || selector.trim() !== selector || /\s{2,}/.test(selector)) return false
  if (/[<{}\\;\u0000-\u001f\u007f]/.test(selector)) return false
  // Attribute groups hold plain values, where '.', '#' and quotes are no syntax.
  const bare = selector.replace(/\[[^\]]*\]/g, '[]')
  if (/["']/.test(bare) || /[[\]]/.test(bare.replace(/\[\]/g, ''))) return false
  if (/[.#](?![\w-])/.test(bare)) return false
  const joined = bare.replace(/\s+/g, '')
  if (/^[>+~,]|[>+~,]{2}|[>+~,]$/.test(joined)) return false
  let depth = 0
  for (const c of bare) {
    if (c === '(') depth++
    else if (c === ')' && --depth < 0) return false
  }
  return depth === 0
}
function checkExpect(value, name) {
  const fail = message => { throw new Error(`scenario ${String(name).slice(0, 64)} expect ${message}`) }
  if (!plain(value) || !Object.keys(value).every(key => ['selector', 'text', 'min'].includes(key))) fail('must hold a selector and optional text and min')
  if (!validSelector(value.selector)) fail('selector must be a short CSS selector')
  if (value.text !== undefined && (typeof value.text !== 'string' || !value.text.trim() || value.text.length > 256 || /[<>\u0000-\u001f]/.test(value.text))) {
    fail('text must be short literal text')
  }
  if (value.min !== undefined && (!Number.isInteger(value.min) || value.min < 1 || value.min > 64)) fail('min must be a whole number from 1 to 64')
  return { selector: value.selector, ...(value.text === undefined ? {} : { text: value.text }), ...(value.min === undefined ? {} : { min: value.min }) }
}

// Check the operator's scenario map. Every choice is an explicit name. The work title is never read.
function checkScenarios(map) {
  const fail = message => { throw new Error(message) }
  if (!plain(map) || map.version !== 1) fail('version must be 1')
  if (!Array.isArray(map.fixtures) || !map.fixtures.length || !map.fixtures.every(name => typeof name === 'string' && NAME.test(name))) {
    fail('fixtures must list fixture names')
  }
  if (!plain(map.scenarios) || !Object.keys(map.scenarios).length) fail('scenarios must define at least one scenario')
  const scenarios = {}
  for (const [name, s] of Object.entries(map.scenarios)) {
    const start = plain(s) ? startPath(s.path) : null
    if (!NAME.test(name) || typeof s?.fixture !== 'string' || start === null) fail(`scenario ${name.slice(0, 64)} needs a fixture and a path on the preview`)
    // asserts map fixture-only requirements, such as a simulated outage, to exact assertions: the journey (Test
    // Runner flow), the suite in it and the assertion ID the suite reported. A suite name alone never counts.
    const asserts = s.asserts ?? []
    if (!Array.isArray(asserts) || asserts.length > MAX_ITEMS ||
      !asserts.every(a => plain(a) && named(FLOW, a.flow) && named(SUITE, a.suite) && named(ASSERTION, a.assertion)) ||
      new Set(asserts.map(a => `${a.flow} ${a.suite} ${a.assertion}`)).size !== asserts.length) {
      fail(`scenario ${name.slice(0, 64)} needs asserts with distinct flow, suite and assertion names`)
    }
    // An optional copy digest binds the scenario's copy action to exact clipboard equality in the driver,
    // and noRequests gates a pass on zero attempted requests. See v3/docs/qa.md, clipboard evidence.
    if (s.copy !== undefined && !COPY.test(s.copy)) fail(`scenario ${name.slice(0, 64)} needs a copy digest of 64 lowercase hex characters`)
    if (s.noRequests !== undefined && s.noRequests !== true) fail(`scenario ${name.slice(0, 64)} needs noRequests to be true`)
    if (s.clipboard !== undefined && s.clipboard !== 'unavailable') fail(`scenario ${name.slice(0, 64)} needs clipboard to be unavailable`)
    // Operator-selected loading holds travel with their scenario only. See v3/docs/qa.md#hold-loading-states.
    const holds = s.holds === undefined ? {} : { holds: checkHolds(s.holds) }
    // A rendered-state expectation also travels with its scenario only.
    const expect = s.expect === undefined ? {} : { expect: checkExpect(s.expect, name) }
    // The rendered state of an environment fault: when the preview shows this state instead of
    // the page under test, the run stops as an environment fault and is retried, never held.
    const unavailable = s.unavailable === undefined ? {} : { unavailable: checkExpect(s.unavailable, name) }
    scenarios[name] = { name, fixture: s.fixture, path: start, asserts: asserts.map(({ flow, suite, assertion }) => ({ flow, suite, assertion })),
      ...(s.copy ? { copy: s.copy } : {}), ...(s.noRequests ? { noRequests: true } : {}), ...(s.clipboard ? { clipboard: s.clipboard } : {}), ...holds, ...expect, ...unavailable }
  }
  const known = name => typeof name === 'string' && Object.hasOwn(scenarios, name)
  if (map.work !== undefined && !plain(map.work)) fail('work must map work IDs to scenarios')
  const work = {}
  for (const [id, name] of Object.entries(map.work ?? {})) {
    if (!/^[1-9]\d{0,18}$/.test(id) || !known(name)) fail(`work ${id.slice(0, 20)} must name a defined scenario`)
    work[id] = name
  }
  if (map.features !== undefined && !Array.isArray(map.features)) fail('features must be a list')
  const features = []
  for (const f of map.features ?? []) {
    if (!plain(f) || typeof f.id !== 'string' || !NAME.test(f.id) || !known(f.scenario) || !Array.isArray(f.paths) || !f.paths.length || !f.paths.every(relative)) {
      fail(`feature ${String(f?.id).slice(0, 64)} needs an id, a defined scenario and relative paths`)
    }
    features.push({ id: f.id, scenario: f.scenario, paths: f.paths.map(p => p.replace(/\/+$/, '')) })
  }
  // Title keywords are the last explicit fallback before the default: the operator declares
  // words that route work by its title when no changed path matches, without a per-item list.
  if (map.titles !== undefined && !Array.isArray(map.titles)) fail('titles must be a list')
  const titles = []
  for (const t of map.titles ?? []) {
    if (!plain(t) || !known(t.scenario) || !Array.isArray(t.keywords) || !t.keywords.length || t.keywords.length > 16 ||
      !t.keywords.every(k => typeof k === 'string' && k.trim() === k && k.length >= 2 && k.length <= 64) ||
      new Set(t.keywords.map(k => k.toLowerCase())).size !== t.keywords.length) {
      fail(`title match ${String(t?.scenario).slice(0, 64)} needs a defined scenario and 1 to 16 distinct keywords of 2 to 64 characters`)
    }
    titles.push({ scenario: t.scenario, keywords: t.keywords.map(k => k.toLowerCase()) })
  }
  if (map.default !== undefined && !known(map.default)) fail('default must name a defined scenario')
  return { fixtures: new Set(map.fixtures), scenarios, work, features, titles, default: map.default }
}

// Read the scenario file and the fixtures directory. Both are operator files outside the candidate checkout.
function loadScenarios(file, fixtures, trees) {
  let real
  try { real = trusted(file, 'scenario file', trees, fs.constants.R_OK) } catch (error) { throw new Stop(SETUP + error.message.replace(/^The /, 'the ')) }
  const root = trustedDirectory(fixtures, 'fixtures directory', trees)
  if (fs.statSync(real).size > MAX_SCENARIOS) throw new Stop(`${SETUP}the scenario file is too large`)
  try {
    return { map: checkScenarios(JSON.parse(fs.readFileSync(real, 'utf8'))), root }
  } catch (error) {
    throw new Stop(`${SETUP}the scenario file is invalid: ${error instanceof SyntaxError ? 'it is not JSON' : error.message}`)
  }
}

// Choose from explicit metadata only: a work link, then the first listed feature whose paths
// changed, then the first title-keyword match, then the default. Never a list of work items.
function selectScenario(map, env) {
  const id = String(env.MW_ID || '')
  if (Object.hasOwn(map.work, id)) return { ...map.scenarios[map.work[id]], source: `work ${id}` }
  const changed = String(env.MW_UX_PATHS || '').split('\n').map(line => line.trim()).filter(Boolean)
  for (const feature of map.features) {
    if (changed.some(file => feature.paths.some(prefix => file === prefix || file.startsWith(prefix + '/')))) {
      return { ...map.scenarios[feature.scenario], source: `feature ${feature.id}` }
    }
  }
  const title = String(env.MW_TITLE || '').toLowerCase()
  for (const t of map.titles ?? []) {
    if (t.keywords.some(keyword => title.includes(keyword))) return { ...map.scenarios[t.scenario], source: 'title keywords' }
  }
  if (map.default) return { ...map.scenarios[map.default], source: 'default' }
  throw new Stop(`${SETUP}no QA scenario for work ${id.slice(0, 20) || 'without an ID'}, its changed paths or its title. Add a feature, title keywords or a work link to the scenario file`)
}

// Only listed fixtures run, and only from a real directory under the fixtures directory.
function fixtureFor(map, scenario, root) {
  if (!map.fixtures.has(scenario.fixture)) {
    throw new Stop(`Unknown fixture ${scenario.fixture.slice(0, 64)} for scenario ${scenario.name}. Only fixtures listed in the scenario file run`)
  }
  const dir = path.join(root, scenario.fixture)
  let installed = false
  try { installed = fs.lstatSync(dir).isDirectory() } catch {}
  if (!installed) throw new Stop(`${SETUP}fixture ${scenario.fixture} is not installed in the fixtures directory`)
  return dir
}

// Start a process in its own group with exactly the given environment. The guard learns its ID at once.
function launch(file, args, cwd, env) {
  const child = spawn(file, args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'], detached: true })
  children.add(child)
  if (child.pid) tell(`pid ${child.pid}`)
  child.on('error', () => {})
  child.stderr.on('data', chunk => {
    if (logged < MAX_LOG) process.stderr.write(chunk)
    logged += chunk.length
  })
  return child
}

// Stop the whole group politely first, then any descendant that left it, so nothing outlives the run.
async function stop(child) {
  if (child.pid) {
    const started = family([child.pid])
    if (signal(child.pid, 'SIGTERM')) {
      for (let waited = 0; waited < STOP_MS && signal(child.pid, 0); waited += 50) await sleep(50)
      signal(child.pid, 'SIGKILL')
    }
    for (const pid of started) send(pid, 'SIGKILL')
  }
  child.stdout?.destroy()
  child.stderr?.destroy()
  children.delete(child)
}

// Accept only a loopback http(s) origin such as http://127.0.0.1:18080.
function loopback(line) {
  let url
  try { url = new URL(line) } catch { throw new Stop('The preview printed an invalid origin') }
  const host = url.hostname
  const local = host === 'localhost' || host === '[::1]' || /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host)
  if (!['http:', 'https:'].includes(url.protocol) || !local || url.origin !== line.replace(/\/$/, '')) {
    throw new Stop('The preview origin must be a loopback http(s) origin')
  }
  return url.origin
}

// Wait for the origin on the launcher's first line. Later output is drained and ignored.
// A launcher that exits with SETUP_EXIT reports that it does not provide the requested fixture.
function origin(child, ms, fixture) {
  return new Promise((resolve, reject) => {
    let line = '', done = false, timer
    const settle = (reason, value) => {
      if (done) return
      done = true
      clearTimeout(timer)
      if (reason) reject(new Stop(reason))
      else resolve(value)
    }
    timer = setTimeout(() => settle('The preview did not report an origin in time'), ms)
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', chunk => {
      if (done) return
      line += chunk
      const end = line.indexOf('\n')
      if (end >= 0) {
        try { settle(null, loopback(line.slice(0, end).trim())) } catch (error) { settle(error.message) }
      } else if (line.length > MAX_LINE) settle('The preview printed an overlong origin')
    })
    child.on('error', () => settle('The preview launcher is unavailable'))
    // A launcher that exits with SETUP_EXIT reports missing setup, a configuration a person must
    // add: with a selected fixture it lacks that fixture; without one its serve step is not
    // installed. Both hold for human attention — they can never start serving, so retrying them
    // would loop with no signal. Only a preview that serves an origin but cannot load the page
    // under test is the retryable environment fault.
    child.on('exit', code => settle(code !== SETUP_EXIT ? 'The preview launcher exited before reporting an origin'
      : SETUP + (fixture ? `the preview launcher does not provide fixture ${fixture}` : 'the preview launcher reported missing setup: its serve step is not installed')))
  })
}

// Run the existing driver with a fixed environment. Video and numbered screenshots are always on.
// The checked Test Runner evidence goes to a private file in the driver's directory, with the scenario's mapped
// assertions and the validated work ID. See v3/docs/qa.md#test-runner-evidence.
// flags carry --expect or --expect-session with the private expectation file. ms bounds a preflight.
function drive(driver, target, model, env, dir, evidence, asserts, holds, flags = [], ms = driverMs(env), copy, noRequests, clipboard, note) {
  const evidenceFile = path.join(dir, 'test-evidence.json')
  fs.writeFileSync(evidenceFile, JSON.stringify(evidence), { mode: 0o600 })
  const childEnv = { PATH: SAFE_PATH, HOME: dir, MW_QA_DIR: env.MW_QA_DIR, MW_REVISION: env.MW_REVISION,
    MW_OBSERVED_REVISION: env.MW_OBSERVED_REVISION, MW_TITLE: env.MW_TITLE || '', MW_CRITERIA: env.MW_CRITERIA || '', MW_QA_VIDEO: '1',
    MW_TEST_EVIDENCE: evidenceFile, MW_REQUIRED_ASSERTS: JSON.stringify(asserts) }
  if (holds) childEnv.MW_QA_HOLDS = JSON.stringify(holds)
  if (WORK_ID.test(env.MW_ID || '')) childEnv.MW_ID = env.MW_ID
  // The brief names the chosen scenario, why it was chosen and the start page under test.
  if (note) childEnv.MW_QA_SCENARIO_NOTE = note
  // Only the digest crosses, never the text. noRequests asks the driver to refuse a pass that attempted
  // any request, delivered on the preview or blocked beyond it.
  if (copy) childEnv.MW_QA_COPY = copy
  if (noRequests) childEnv.MW_QA_NO_REQUESTS = '1'
  if (clipboard) childEnv.MW_QA_CLIPBOARD = clipboard
  for (const name of FORWARD) if (env[name]) childEnv[name] = env[name]
  const child = launch(process.execPath, ['--disable-sigusr1', driver, ...flags, target, model], dir, childEnv)
  return new Promise((resolve, reject) => {
    let out = ''
    const timer = setTimeout(() => reject(new Stop(DRIVER_TIMEOUT)), ms)
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', chunk => { if (out.length < MAX_OUTPUT) out += chunk })
    child.on('error', () => { clearTimeout(timer); reject(new Stop('The interactive QA driver is unavailable')) })
    child.on('close', code => { clearTimeout(timer); resolve({ code, out }) })
  })
}

// Check the Coordinator's Test Runner evidence for this work item and candidate. Its work ID and revision must equal
// MW_ID and MW_REVISION. Only status, IDs and counts pass, bounded in size. Anything unexpected becomes missing proof.
function readEvidence(env) {
  const missing = { status: 'missing' }
  if (!env.MW_TEST_EVIDENCE || !WORK_ID.test(env.MW_ID || '') || !env.MW_REVISION) return missing
  let parsed
  try {
    const stat = fs.statSync(env.MW_TEST_EVIDENCE)
    if (!stat.isFile() || stat.size > MAX_EVIDENCE) return missing
    parsed = JSON.parse(fs.readFileSync(env.MW_TEST_EVIDENCE, 'utf8'))
  } catch {
    return missing
  }
  const work = Number(env.MW_ID), revision = env.MW_REVISION
  if (!plain(parsed) || !['matched', 'stale', 'missing'].includes(parsed.status) || parsed.work !== work || parsed.revision !== revision) return missing
  if (parsed.status !== 'matched') return { status: parsed.status, work, revision }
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
  return { status: 'matched', work, revision, flows }
}

// The driver prints one verdict line. It exits 75 with a blocked verdict for model errors and other stops.
function verdict({ code, out }) {
  let reply
  try { reply = JSON.parse(out.trim().split('\n').pop()) } catch { throw new Stop('The interactive QA driver failed without a verdict') }
  const reason = typeof reply?.reason === 'string' ? reply.reason.trim() : ''
  if (!['pass', 'fail', 'blocked'].includes(reply?.verdict) || !reason) throw new Stop('The interactive QA driver printed an invalid verdict')
  if (code !== 0 && reply.verdict !== 'blocked') throw new Stop('The interactive QA driver failed')
  // The driver's bounded clipboard and request evidence travels with the verdict, so MW_QA_RESULT
  // and anything that reads it carry status and counts tied to action, viewport and revision. Only
  // the known bounded fields pass; the copied text, URLs, headers and bodies never do.
  let evidence
  if (reply.evidence && typeof reply.evidence === 'object') {
    const ev = reply.evidence
    // The evidence is only valid bound to this run's assigned revision. An empty or mismatched one
    // is refused, never copied through: the operator result must never carry another candidate's counts.
    if (String(ev.revision ?? '').trim() !== String(process.env.MW_REVISION ?? '').trim())
      throw new Stop('The interactive QA evidence names another revision')
    // The match status is bounded: equality is a status the driver computed, never a digest of the
    // copied text, which for short synthetic text could be brute-forced.
    const match = typeof ev.copy?.match === 'string' ? ev.copy.match : ''
    if (match && !['matched', 'wrong', 'written', 'none'].includes(match))
      throw new Stop('The interactive QA evidence carries an invalid match status')
    // Counts and bytes saturate at the driver's own bound instead of being dropped, so a large copy
    // still shows as 999 bytes rather than as zero.
    const bounded = value => Number.isInteger(value) && value >= 0 ? Math.min(value, 999) : 0
    const views = {}
    if (ev.views && typeof ev.views === 'object') for (const [name, t] of Object.entries(ev.views).slice(0, 16)) {
      if (!/^[a-z]{1,16}$/.test(name) || !t || typeof t !== 'object') continue
      views[name] = { actions: bounded(t.actions), writes: bounded(t.writes), api: bounded(t.api),
        fallback: bounded(t.fallback), denied: bounded(t.denied), matched: bounded(t.matched), wrong: bounded(t.wrong),
        served: bounded(t.served), write: bounded(t.write), external: bounded(t.external), externalWrite: bounded(t.externalWrite) }
    }
    evidence = { revision: String(ev.revision ?? '').slice(0, 128), viewport: String(ev.viewport ?? '').slice(0, 16),
      actions: bounded(ev.actions),
      copy: { writes: bounded(ev.copy?.writes), api: bounded(ev.copy?.api), fallback: bounded(ev.copy?.fallback),
        denied: bounded(ev.copy?.denied), bytes: bounded(ev.copy?.bytes), match },
      requests: { served: bounded(ev.requests?.served), write: bounded(ev.requests?.write),
        external: bounded(ev.requests?.external), externalWrite: bounded(ev.requests?.externalWrite),
        blocked: bounded(ev.requests?.blocked) },
      ...(Object.keys(views).length ? { views } : {}) }
  }
  return { verdict: reply.verdict, reason, ...(reply.verdict === 'blocked' && reply.setup === true ? { setup: true } : {}), ...(evidence ? { evidence } : {}) }
}

// Check a regular file's leading bytes without following links.
function starts(file, magic) {
  try {
    if (!fs.lstatSync(file).isFile()) return false
    const fd = fs.openSync(file, 'r')
    try {
      const head = Buffer.alloc(magic.length)
      return fs.readSync(fd, head, 0, head.length, 0) === head.length && head.equals(magic)
    } finally {
      fs.closeSync(fd)
    }
  } catch {
    return false
  }
}

// A pass needs numbered screenshots, the video and the confirmed revision. Mainworks validates the media again.
function missingEvidence(env) {
  const at = name => path.join(env.MW_QA_DIR, name)
  if (!starts(at('1.png'), PNG)) return 'A pass requires numbered screenshots'
  for (let i = 2; i <= MAX_SHOTS && fs.existsSync(at(`${i}.png`)); i++) {
    if (!starts(at(`${i}.png`), PNG)) return `Screenshot ${i}.png is invalid`
  }
  if (!starts(at('run.webm'), WEBM)) return 'A pass requires a video recording'
  let observed = ''
  try { observed = fs.readFileSync(env.MW_OBSERVED_REVISION, 'utf8').trim() } catch {}
  return observed === env.MW_REVISION ? '' : 'The preview did not confirm the assigned revision'
}

// A fixture setup failure names only the operator's scenario and a fixed reason, never page content.
function setupFailure(scenario, reason) {
  const why = SETUP_REASONS.test(reason) ? reason : 'did not render its expected state'
  return { verdict: 'blocked', setup: true, reason: `${SETUP}fixture for scenario ${scenario.name} ${why}` }
}

// A scenario's unavailable state names the environment fault: the preview serves an error page
// instead of the page under test. The probe runs the driver with --expect only, so it starts no
// model and records no evidence, and a fixed reason names only the scenario, never page content.
const envFault = name => ({ verdict: 'blocked', environment: true,
  reason: `${ENVFAULT}${name ? `scenario ${name} ` : ''}start page did not load on the preview` })

// environmentProbe checks a rendered state with --expect only, so it starts no model and records no
// evidence. For a scenario's declared unavailable state a pass means the fault is shown; for the
// bare body selector of a --path wrapper a pass means the page loaded, and anything else is the fault.
// A blocked verdict with the driver's own reason — a wrong served revision, for example — is a driver
// block, never the environment fault: it is returned unchanged so it keeps its own reason and hold.
async function environmentProbe(driver, target, model, env, dir, evidence, asserts, name, expectation, note, ms, healthy = false) {
  const file = path.join(dir, 'unavailable.json')
  fs.writeFileSync(file, JSON.stringify(expectation), { mode: 0o600 })
  try {
    const checked = verdict(await drive(driver, target, model, env, dir, evidence, asserts, undefined, ['--expect', file], ms, undefined, undefined, undefined, note))
    if (healthy ? checked.verdict !== 'pass' : checked.verdict === 'pass') {
      // A blocked verdict with the driver's own reason keeps that reason. A probe that timed out
      // never saw the fault state, so it is the retryable environment fault too — a hung or slow
      // preview is broken environment, never a defect of the candidate. For a healthy probe a
      // redirected start path (a route or fragment change) is the driver's own verdict, not a
      // genuine load failure, so a --path wrapper keeps its documented behaviour instead of
      // looping as environment faults.
      if (checked.verdict === 'blocked' && (!checked.setup || /^redirected the scenario start path$/.test(checked.reason)))
        return { verdict: 'blocked', reason: checked.reason }
      return envFault(name)
    }
  } catch (error) {
    if (!(error instanceof Stop) || error.message !== DRIVER_TIMEOUT) throw error
    return { ...envFault(name), probeTimeout: true }
  }
  return null
}

// Every detected environment fault is the preview's, never the candidate's: the wrapper
// cannot know which candidate broke a page, so a fault state — or a probe that ran out of
// time, a hung or slow preview that never showed the fault state at all — is the retryable
// environment fault for every candidate, charged to no item.

// Before any model session, the driver checks the scenario's expected state on the preview origin with --expect,
// which starts no model and records no evidence. Missing data, a redirect or a timeout stop as fixture setup
// failures. A wrong revision or an unavailable preview is no fixture fault and keeps its own reason.
async function preflight(driver, target, model, env, dir, scenario, expectFile, evidence, asserts, ms, note) {
  let checked
  try {
    checked = verdict(await drive(driver, target, model, env, dir, evidence, asserts, undefined, ['--expect', expectFile], ms, undefined, undefined, undefined, note))
  } catch (error) {
    if (!(error instanceof Stop) || error.message !== DRIVER_TIMEOUT) throw error
    return { verdict: 'blocked', setup: true, reason: `${SETUP}scenario ${scenario.name} did not render its expected state in time on the preview` }
  }
  if (checked.setup) return setupFailure(scenario, checked.reason)
  return checked.verdict === 'pass' ? null : { verdict: 'blocked', reason: checked.reason }
}

// Start the preview, drive it and check the evidence of a pass. The caller always stops both process groups.
async function run(argv, env) {
  const o = options(argv)
  if (REQUIRED.some(name => !env[name])) throw new Stop('Missing QA environment')
  let tree
  try { tree = fs.realpathSync(env.MW_SCENARIO_TREE) } catch { throw new Stop('The candidate checkout is missing') }
  const trees = [path.resolve(env.MW_SCENARIO_TREE), tree]
  const launcher = trusted(o.launcher, 'preview launcher', trees, fs.constants.X_OK)
  const model = trusted(o.model, 'model executable', trees, fs.constants.X_OK)
  const driver = trusted(o.driver, 'driver', trees, fs.constants.R_OK)
  // Choose the scenario before anything starts, so missing setup never costs a preview or a browser session.
  let start = o.path, scenario, fixtureDir
  if (o.scenarios) {
    const { map, root } = loadScenarios(o.scenarios, o.fixtures, trees)
    scenario = selectScenario(map, env)
    fixtureDir = fixtureFor(map, scenario, root)
    start = scenario.path
    console.error(`Interactive QA scenario ${scenario.name} from ${scenario.source}, fixture ${scenario.fixture}, start ${start}`)
  }
  startGuard()
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-wrapper-'))
  tell(`dir ${work}`)
  const home = path.join(work, 'preview'), scratch = path.join(work, 'driver')
  fs.mkdirSync(home, { mode: 0o700 })
  fs.mkdirSync(scratch, { mode: 0o700 })
  // The launcher sees only the checkout, revision and chosen fixture. It must sandbox the candidate and hold no credentials.
  const previewEnv = { PATH: SAFE_PATH, HOME: home, MW_SCENARIO_TREE: env.MW_SCENARIO_TREE, MW_REVISION: env.MW_REVISION }
  if (scenario) Object.assign(previewEnv, { MW_QA_SCENARIO: scenario.name, MW_QA_FIXTURE: scenario.fixture, MW_QA_FIXTURE_DIR: fixtureDir })
  const preview = launch(launcher, [], home, previewEnv)
  // Launch failures — no origin in time, an invalid or non-loopback origin, an exit before one —
  // are configuration a person must fix: they hold as ordinary blocked verdicts with their own
  // reason. The environment fault below is only for a preview that serves an origin but cannot
  // load the page under test, which the probes here detect.
  const base = await origin(preview, o.startSeconds * 1000, scenario?.fixture)
  const evidence = readEvidence(env), asserts = scenario?.asserts ?? []
  // The QA brief names the chosen scenario, why it was chosen and the start page under test.
  const note = scenario ? `scenario ${scenario.name} chosen by ${scenario.source}; start page ${start}` : ''
  let flags = []
  if (scenario?.expect) {
    // The expectation file is private to the driver's directory. The session checks the same state again.
    const expectFile = path.join(scratch, 'expect.json')
    fs.writeFileSync(expectFile, JSON.stringify(scenario.expect), { mode: 0o600 })
    const setup = await preflight(driver, base + start, model, env, scratch, scenario, expectFile, evidence, asserts, o.preflightSeconds * 1000, note)
    if (setup) {
      // A failed healthy state is a fixture setup failure, unless the preview shows the scenario's
      // declared environment-fault state instead: an unloadable page fails fast and is retried —
      // or, when the candidate changed the files that render this page, fails the item.
      if (scenario.unavailable) {
        const fault = await environmentProbe(driver, base + start, model, env, scratch, evidence, asserts, scenario.name, scenario.unavailable, note, o.preflightSeconds * 1000)
        if (fault) return fault
      }
      return setup
    }
    flags = ['--expect-session', expectFile]
  } else if (scenario?.unavailable) {
    const fault = await environmentProbe(driver, base + start, model, env, scratch, evidence, asserts, scenario.name, scenario.unavailable, note, o.preflightSeconds * 1000)
    if (fault) return fault
  } else if (!scenario) {
    // A --path wrapper names no scenario, so no unavailable state is declared. Probe that the start
    // page loads at all: the page body is the least the app renders, so its absence means the
    // preview is unloadable — an environment fault, retried without charging the item.
    const fault = await environmentProbe(driver, base + start, model, env, scratch, evidence, asserts, '', { selector: 'body' }, note, o.preflightSeconds * 1000, true)
    if (fault) return fault
  }
  const result = verdict(await drive(driver, base + start, model, env, scratch, evidence, asserts, scenario?.holds, flags,
    driverMs(env), scenario?.copy ?? o.copy, scenario?.noRequests || o.noRequests, scenario?.clipboard ?? o.clipboard, note))
  if (result.setup) return scenario?.expect ? setupFailure(scenario, result.reason) : { verdict: 'blocked', reason: result.reason }
  if (result.verdict !== 'pass') return result
  const missing = missingEvidence(env)
  // A pass blocked for missing media or revision keeps the bounded counts: the operator sees what was
  // attempted over the run, not only a reason string.
  if (missing) return { verdict: 'blocked', reason: missing, ...(result.evidence ? { evidence: result.evidence } : {}) }
  if (preview.exitCode !== null || preview.signalCode !== null)
    return { verdict: 'blocked', reason: 'The preview stopped during the run', ...(result.evidence ? { evidence: result.evidence } : {}) }
  return result
}

// Bind the verdict to the assigned revision as the Validator expects. The reason stays within 4 KiB.
function report(result) {
  const { MW_QA_RESULT: file, MW_REVISION: revision } = process.env
  let reason = result.reason
  while (Buffer.byteLength(reason) > MAX_REASON) reason = reason.slice(0, -1)
  const line = JSON.stringify({ revision, verdict: result.verdict, reason, ...(result.setup ? { setup: true } : {}),
    ...(result.environment ? { environment: true } : {}), ...(result.evidence ? { evidence: result.evidence } : {}) })
  console.log(line)
  try {
    if (!file || !revision) throw new Error('MW_QA_RESULT or MW_REVISION is not set')
    fs.writeFileSync(file, line, { mode: 0o600 })
  } catch (error) {
    console.error(`Could not write the QA result: ${error.message}`)
    process.exitCode = 75
  }
}

const groups = () => [...children].map(child => child.pid).filter(Boolean)

async function main() {
  let result
  try {
    result = await run(process.argv.slice(2), process.env)
  } catch (error) {
    if (!(error instanceof Stop)) console.error(error)
    const message = error instanceof Stop ? error.message : 'The interactive QA wrapper failed'
    // The environment-fault wording carries the flag: the Validator retries such an attempt
    // without charging the item, and a candidate cannot borrow it with other wording.
    result = message.startsWith(ENVFAULT)
      ? { verdict: 'blocked', environment: true, reason: message }
      : { verdict: 'blocked', reason: message }
  } finally {
    await Promise.all([...children].map(stop))
    if (work) fs.rmSync(work, { recursive: true, force: true })
    tell('done')
    sentinel?.stdin.end()
  }
  if (!interrupted) report(result)
}

if (require.main !== module) module.exports = { checkScenarios, checkHolds, checkExpect, selectScenario, loadScenarios, fixtureFor, readEvidence }
else if (process.argv[2] === GUARD && process.argv.length === 3) guard()
else {
  // An interrupted run kills the preview, the driver and everything they started, and still records a blocked verdict.
  for (const name of ['SIGTERM', 'SIGINT', 'SIGHUP']) {
    process.on(name, () => {
      if (interrupted) return
      interrupted = true
      teardown(groups())
      if (work) fs.rmSync(work, { recursive: true, force: true })
      report({ verdict: 'blocked', reason: `Interactive QA was interrupted by ${name}` })
      process.exit(75)
    })
  }
  process.on('exit', () => teardown(groups()))
  main()
}
