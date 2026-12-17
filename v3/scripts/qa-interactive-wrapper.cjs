#!/usr/bin/env node
// Trusted interactive QA wrapper for Mainworks. It starts the operator's isolated preview, runs the existing
// qa-interactive.cjs driver against it, writes MW_QA_RESULT and always stops the preview.
// See v3/docs/qa.md#use-the-reusable-wrapper for installation and the preview launcher contract.
'use strict'
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const USAGE = 'Usage: qa-interactive-wrapper.cjs --launcher <absolute path> --model <absolute path> [--path /start] [--start-seconds N] [--driver <absolute path>]'
const SAFE_PATH = '/usr/local/bin:/usr/bin:/bin'
const DRIVER_MS = 660000, STOP_MS = 5000, MAX_LINE = 512, MAX_OUTPUT = 65536, MAX_LOG = 262144, MAX_REASON = 4000
const FORWARD = ['PLAYWRIGHT_BROWSERS_PATH', 'MW_QA_STEP_MS'] // The only operator settings the driver sees.
const REQUIRED = ['MW_REVISION', 'MW_SCENARIO_TREE', 'MW_QA_DIR', 'MW_OBSERVED_REVISION', 'MW_QA_RESULT']
const PNG = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
const WEBM = Buffer.from([0x1a, 0x45, 0xdf, 0xa3])
const GUARD = '--guard' // Internal mode for the cleanup guard. Operators never pass it.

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
  sentinel = spawn(process.execPath, [__filename, GUARD], { cwd: '/', env: { PATH: SAFE_PATH }, stdio: ['pipe', 'ignore', 'ignore'], detached: true })
  sentinel.on('error', () => {})
  sentinel.stdin.on('error', () => {})
  if (!sentinel.pid) throw new Stop('The cleanup guard could not start')
  sentinel.unref()
}
const tell = line => { if (sentinel?.stdin.writable) sentinel.stdin.write(line + '\n') }

// Parse the operator's fixed configuration. The start path cannot leave the preview origin.
function options(argv) {
  const o = { path: '/', startSeconds: 120, driver: path.join(__dirname, 'qa-interactive.cjs') }
  const keys = { '--launcher': 'launcher', '--model': 'model', '--path': 'path', '--driver': 'driver', '--start-seconds': 'startSeconds' }
  for (let i = 0; i < argv.length; i += 2) {
    if (!Object.hasOwn(keys, argv[i]) || argv[i + 1] === undefined) throw new Stop(USAGE)
    o[keys[argv[i]]] = argv[i + 1]
  }
  o.startSeconds = Number(o.startSeconds)
  if (!o.launcher || !o.model || !(o.startSeconds > 0 && o.startSeconds <= 600)) throw new Stop(USAGE)
  let start
  try { start = new URL(o.path, 'http://127.0.0.1') } catch { start = null }
  if (!o.path.startsWith('/') || start?.origin !== 'http://127.0.0.1') throw new Stop('The start path must stay on the preview')
  o.path = start.pathname + start.search + start.hash
  return o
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
function origin(child, ms) {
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
    child.on('exit', () => settle('The preview launcher exited before reporting an origin'))
  })
}

// Run the existing driver with a fixed environment. Video and numbered screenshots are always on.
function drive(driver, target, model, env, dir) {
  const childEnv = { PATH: SAFE_PATH, HOME: dir, MW_QA_DIR: env.MW_QA_DIR, MW_REVISION: env.MW_REVISION,
    MW_OBSERVED_REVISION: env.MW_OBSERVED_REVISION, MW_TITLE: env.MW_TITLE || '', MW_CRITERIA: env.MW_CRITERIA || '', MW_QA_VIDEO: '1' }
  for (const name of FORWARD) if (env[name]) childEnv[name] = env[name]
  const child = launch(process.execPath, [driver, target, model], dir, childEnv)
  return new Promise((resolve, reject) => {
    let out = ''
    const timer = setTimeout(() => reject(new Stop('The interactive QA driver timed out')), DRIVER_MS)
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', chunk => { if (out.length < MAX_OUTPUT) out += chunk })
    child.on('error', () => { clearTimeout(timer); reject(new Stop('The interactive QA driver is unavailable')) })
    child.on('close', code => { clearTimeout(timer); resolve({ code, out }) })
  })
}

// The driver prints one verdict line. It exits 75 with a blocked verdict for model errors and other stops.
function verdict({ code, out }) {
  let reply
  try { reply = JSON.parse(out.trim().split('\n').pop()) } catch { throw new Stop('The interactive QA driver failed without a verdict') }
  const reason = typeof reply?.reason === 'string' ? reply.reason.trim() : ''
  if (!['pass', 'fail', 'blocked'].includes(reply?.verdict) || !reason) throw new Stop('The interactive QA driver printed an invalid verdict')
  if (code !== 0 && reply.verdict !== 'blocked') throw new Stop('The interactive QA driver failed')
  return { verdict: reply.verdict, reason }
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
  for (let i = 2; i <= 8 && fs.existsSync(at(`${i}.png`)); i++) {
    if (!starts(at(`${i}.png`), PNG)) return `Screenshot ${i}.png is invalid`
  }
  if (!starts(at('run.webm'), WEBM)) return 'A pass requires a video recording'
  let observed = ''
  try { observed = fs.readFileSync(env.MW_OBSERVED_REVISION, 'utf8').trim() } catch {}
  return observed === env.MW_REVISION ? '' : 'The preview did not confirm the assigned revision'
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
  startGuard()
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-wrapper-'))
  tell(`dir ${work}`)
  const home = path.join(work, 'preview'), scratch = path.join(work, 'driver')
  fs.mkdirSync(home, { mode: 0o700 })
  fs.mkdirSync(scratch, { mode: 0o700 })
  // The launcher sees only the checkout and revision. It must sandbox the candidate and hold no credentials.
  const preview = launch(launcher, [], home, { PATH: SAFE_PATH, HOME: home, MW_SCENARIO_TREE: env.MW_SCENARIO_TREE, MW_REVISION: env.MW_REVISION })
  const base = await origin(preview, o.startSeconds * 1000)
  const result = verdict(await drive(driver, base + o.path, model, env, scratch))
  if (result.verdict !== 'pass') return result
  const missing = missingEvidence(env)
  if (missing) return { verdict: 'blocked', reason: missing }
  if (preview.exitCode !== null || preview.signalCode !== null) return { verdict: 'blocked', reason: 'The preview stopped during the run' }
  return result
}

// Bind the verdict to the assigned revision as the Validator expects. The reason stays within 4 KiB.
function report(result) {
  const { MW_QA_RESULT: file, MW_REVISION: revision } = process.env
  let reason = result.reason
  while (Buffer.byteLength(reason) > MAX_REASON) reason = reason.slice(0, -1)
  const line = JSON.stringify({ revision, verdict: result.verdict, reason })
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
    result = { verdict: 'blocked', reason: error instanceof Stop ? error.message : 'The interactive QA wrapper failed' }
  } finally {
    await Promise.all([...children].map(stop))
    if (work) fs.rmSync(work, { recursive: true, force: true })
    tell('done')
    sentinel?.stdin.end()
  }
  if (!interrupted) report(result)
}

if (process.argv[2] === GUARD && process.argv.length === 3) guard()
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
