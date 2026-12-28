// Loading holds: the driver holds selected same-origin script and API requests separately during a real
// navigation, records the loading state at real 390 and 1440 px and on back/forward, releases the script
// group first (the held script itself starts the API request), waits for every released API response to
// complete, then runs independent interactive QA. Holds reach the driver through the wrapper's own checkHolds.
// Run with a system browser: CHROMIUM=/usr/bin/chromium NODE_PATH=/work/node_modules node v3/tests/qa-holds.cjs
const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')
const { checkHolds } = require('../scripts/qa-interactive-wrapper.cjs')
const driver = path.join(__dirname, '../scripts/qa-interactive.cjs')
const work = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-holds-'))
const system = process.env.CHROMIUM

const expectedSandbox = require('../scripts/chromium-sandbox.cjs').chromiumSandbox()
const shim = path.join(work, 'system-chromium.cjs')
fs.writeFileSync(shim, `const { chromium } = require(${JSON.stringify(require.resolve('playwright'))})
const launch = chromium.launch.bind(chromium)
chromium.launch = options => {
  if (options?.chromiumSandbox !== ${expectedSandbox}) throw Error('Unexpected Chromium sandbox mode')
  return launch({ ...options, executablePath: process.env.CHROMIUM })
}
`)

let origin, outside, leaks = 0, versions = ['abc123']
const holdsConfig = { script: ['/app.js', '/deps.js'], api: ['/api/items'], widths: [390, 1440], visible: '#loading', hidden: '#data' }
// Single-group holds: only script requests, or only API requests, are held.
const { api: _api, ...scriptOnly } = holdsConfig, { script: _script, ...apiOnly } = holdsConfig

// Response gates: the test resolves each promise to release its body, so every held response is under
// test control. An unresolved gate keeps the request pending for the hung cases.
const gate = () => { let open; const promise = new Promise(resolve => { open = resolve }); return { promise, open } }
let gates = { script: gate(), api: gate(), deps: gate() }
const scriptBody = `fetch('/api/items').then(r => r.json()).then(() => {
  document.getElementById('loading').hidden = true
  const data = document.getElementById('data')
  data.hidden = false
})`

// The loading page: the loading panel is visible, the data panel hidden, and the held script (not an
// inline script) starts the API fetch, so the API request can only appear after the script is released.
function page(mode) {
  const data = mode === 'wrong' ? '<section id=data><p>Wrong panel</p></section>'
    : '<section id=data hidden><p>Data</p></section>'
  return `<main><h1>Items</h1><section id=loading><p>Loading items</p></section>${data}
<button id=refresh aria-label="Refresh">Refresh</button>
<img alt="" src="${outside}/leak.png"><script src="${outside}/app.js"></script>
<script>document.getElementById('refresh').addEventListener('click', () => fetch('/api/items').catch(() => {}))</script>
<script src="/app.js"></script><script src="/deps.js"></script></main>`
}
const preview = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: versions.length > 1 ? versions.shift() : versions[0] }))
  if (req.url === '/api/items') {
    return gates.api.promise.then(body => { res.setHeader('content-type', 'application/json'); res.end(body) })
  }
  if (req.url === '/app.js') {
    return gates.script.promise.then(body => { res.setHeader('content-type', 'text/javascript'); res.end(body) })
  }
  if (req.url === '/deps.js') {
    return gates.deps.promise.then(body => { res.setHeader('content-type', 'text/javascript'); res.end(body) })
  }
  res.setHeader('content-type', 'text/html')
  res.end(page(preview.wrong ? 'wrong' : 'ok'))
})
const tracker = http.createServer((req, res) => { leaks++; res.end() })

function fake(name, body) {
  const file = path.join(work, name)
  fs.writeFileSync(file, `#!${process.execPath}\nconst brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))\n${body}\n`, { mode: 0o755 })
  return file
}
// Clicks Refresh once, then passes. Records every brief for the assertions.
const worker = briefs => fake('worker', `
require('node:fs').appendFileSync(${JSON.stringify(briefs)}, JSON.stringify(
  { revision: brief.revision, phase: brief.phase, step: brief.step, viewport: brief.viewport, path: brief.path,
    history: brief.history }) + '\\n')
const find = label => brief.actions.findIndex(action => action.label === label)
const reply = brief.step === 5 ? { action: 'click', target: find('Refresh') }
  : { action: 'pass', reason: 'Data panel filled after the held requests settled' }
process.stdout.write(JSON.stringify(reply))`)
const unused = () => worker(path.join(work, 'unused.jsonl'))

// Holds reach the driver exactly as the wrapper's drive() serializes them, after its checkHolds. A raw
// configuration skips the wrapper, to prove the driver refuses an invalid one by itself.
function drive(model, config = holdsConfig, { raw = false, maxSteps = 6 } = {}) {
  const dir = fs.mkdtempSync(path.join(work, 'run-'))
  const env = { ...process.env, MW_QA_DIR: dir, MW_REVISION: 'abc123', MW_OBSERVED_REVISION: path.join(dir, 'observed'),
    MW_TITLE: 'Items', MW_CRITERIA: 'Loading shows a panel, data fills after release', MW_QA_VIDEO: system ? '' : '1',
    MW_QA_MAX_STEPS: String(maxSteps), MW_QA_RUN_MS: '120000', MW_QA_HOLDS: JSON.stringify(raw ? config : checkHolds(config)) }
  const args = [...(system ? ['--require', shim] : []), driver, origin + '/settings', model]
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, ['--disable-sigusr1', ...args], { cwd: dir, env, stdio: ['ignore', 'pipe', 'inherit'] })
    const guard = setTimeout(() => { child.kill('SIGKILL'); reject(Error('Driver did not exit')) }, 110000)
    let out = ''
    child.stdout.on('data', chunk => { out += chunk })
    child.on('close', code => {
      clearTimeout(guard)
      try { resolve({ code, dir, result: JSON.parse(out), files: fs.readdirSync(dir) }) } catch (error) { reject(error) }
    })
  })
}
const listen = server => new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`)))
// Real pixel width of a PNG screenshot, from its IHDR header.
const pngWidth = file => fs.readFileSync(file).readUInt32BE(16)
const shots = run => run.files.filter(f => f.endsWith('.png')).length
const openAll = () => { gates = { script: gate(), api: gate(), deps: gate() }; gates.script.open(scriptBody); gates.api.open('{"items":[1]}'); gates.deps.open('') }

module.exports = (async () => {
  origin = await listen(preview)
  outside = await listen(tracker)
  try {
    // Fixed page: the loading tour at both widths and on back/forward, then independent interactive QA.
    openAll()
    const briefs = path.join(work, 'briefs.jsonl')
    const good = await drive(worker(briefs))
    assert.equal(good.code, 0)
    assert.equal(good.result.verdict, 'pass', JSON.stringify(good.result))
    assert.deepEqual(good.files.filter(f => f.endsWith('.png')).sort(), ['1.png', '2.png', '3.png', '4.png', '5.png', '6.png'])
    // The tour really used a 390 px and a 1440 px viewport, not a renamed desktop size.
    assert.equal(pngWidth(path.join(good.dir, '1.png')), 390)
    assert.equal(pngWidth(path.join(good.dir, '2.png')), 1440)
    assert.equal(good.files.includes('run.webm'), !system)
    assert.equal(fs.readFileSync(path.join(good.dir, 'observed'), 'utf8'), 'abc123')
    // The brief carries the revision, the live phase and the loading history with revision, phase and viewport.
    const seen = fs.readFileSync(briefs, 'utf8').trim().split('\n').map(line => JSON.parse(line))
    assert.deepEqual(seen.map(b => b.step), [5, 6])
    for (const brief of seen) {
      assert.equal(brief.revision, 'abc123')
      assert.equal(brief.phase, 'live')
    }
    const fields = ['step', 'path', 'viewport', 'action', 'phase', 'revision']
    const loading = seen[0].history.filter(h => h.phase === 'loading')
    assert.deepEqual(loading.map(h => h.action), ['load', 'load', 'back', 'forward'])
    assert.deepEqual(loading.map(h => h.viewport), [390, 1440, 1440, 1440])
    assert.deepEqual(loading.map(h => h.step), [1, 2, 3, 4])
    assert.ok(loading.every(h => Object.keys(h).sort().join() === [...fields].sort().join() && h.revision === 'abc123'))
    assert.equal(leaks, 0) // The cross-origin script and image were aborted, never held or served.

    // Script-only and API-only holds pass through the wrapper's serialization and pass on the fixed page.
    for (const [name, config] of [['script-only', scriptOnly], ['api-only', apiOnly]]) {
      assert.deepEqual(Object.keys(checkHolds(config)).sort(), Object.keys(config).sort(), name)
      const single = await drive(worker(path.join(work, name + '.jsonl')), config)
      assert.equal(single.code, 0, name + ': ' + JSON.stringify(single.result))
      assert.equal(single.result.verdict, 'pass', name + ': ' + JSON.stringify(single.result))
      assert.equal(shots(single), 6, name)
      assert.equal(fs.readFileSync(path.join(single.dir, 'observed'), 'utf8'), 'abc123', name)
    }

    // A transient wrong panel during loading fails the run even though the settled page is correct.
    preview.wrong = true
    const failed = await drive(unused())
    assert.equal(failed.code, 0)
    assert.deepEqual(failed.result, { verdict: 'fail', reason: 'The configured hidden panel #data was visible during loading at 390 px' })
    assert(!failed.files.includes('observed'))
    assert.equal(failed.files.includes('run.webm'), !system) // Video evidence survives a loading-state failure.
    preview.wrong = false

    // A selected request that never appears cannot pass.
    const missing = await drive(unused(), { ...holdsConfig, api: ['/api/missing'] })
    assert.equal(missing.code, 75)
    assert.equal(missing.result.verdict, 'blocked')
    assert.match(missing.result.reason, /No api request matched/)
    assert(!missing.files.includes('observed'))

    // A released API request that never answers cannot pass. fetch never blocks the load event, so the driver
    // must wait for the response itself: the page loads, but the held API response never completes.
    gates = { script: gate(), api: gate(), deps: gate() }
    gates.script.open(scriptBody)
    gates.deps.open('')
    const hungApi = await drive(unused())
    assert.equal(hungApi.code, 75)
    assert.deepEqual(hungApi.result, { verdict: 'blocked', reason: 'Held requests did not settle' })
    assert(!hungApi.files.includes('observed'))
    assert.equal(shots(hungApi), 4) // The loading tour evidence is kept.

    // A released script whose response never completes cannot pass either: the page never reaches its load event.
    gates = { script: gate(), api: gate(), deps: gate() }
    gates.script.open(scriptBody)
    gates.api.open('{"items":[1]}')
    const hung = await drive(unused())
    assert.equal(hung.code, 75)
    assert.deepEqual(hung.result, { verdict: 'blocked', reason: 'Held requests did not settle' })
    assert(!hung.files.includes('observed'))

    // A hold target outside the preview origin is invalid configuration and cannot start a session.
    const foreign = await drive(unused(), { ...holdsConfig, script: ['http://evil.example/app.js'] }, { raw: true })
    assert.equal(foreign.code, 75)
    assert.equal(foreign.result.verdict, 'blocked')
    assert.match(foreign.result.reason, /Invalid hold configuration/)
    assert.equal(shots(foreign), 0)
    assert.throws(() => checkHolds({ ...holdsConfig, script: ['http://evil.example/app.js'] }), /same-origin/)

    // The existing step budget still bounds the session: a limit too small for the loading tour and interactive
    // QA blocks before any screenshot or model call.
    for (const maxSteps of [1, 4, 5]) {
      const small = await drive(unused(), holdsConfig, { maxSteps })
      assert.equal(small.code, 75, String(maxSteps))
      assert.deepEqual(small.result, { verdict: 'blocked', reason: `Step limit of ${maxSteps} is too small for a loading tour of 4 screenshots and interactive QA` })
      assert.equal(shots(small), 0, String(maxSteps))
    }

    // Stale evidence cannot pass: the version check after the release still applies.
    openAll()
    versions = ['abc123', 'stale']
    const stale = await drive(unused())
    assert.equal(stale.code, 75)
    assert.deepEqual(stale.result, { verdict: 'blocked', reason: 'Wrong version' })
    assert(!stale.files.includes('observed'))
    versions = ['abc123']

    console.log('Loading holds passed: tour at real 390 and 1440 and on back/forward, script-only and api-only holds, separate release, wrong panel fails, missing, hung script, hung API, cross-origin, small budget and stale cannot pass')
  } finally {
    for (const server of [preview, tracker]) { server.closeAllConnections(); server.close() }
    fs.rmSync(work, { recursive: true, force: true })
  }
})().catch(error => {
  console.error(error)
  process.exitCode = 1
})
