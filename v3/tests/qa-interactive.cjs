// To run on its own with Playwright and its Chromium installed: node v3/tests/qa-interactive.cjs (records video).
// When CHROMIUM is set, as in the offline browser harness, the test uses that browser and skips video.
// The test drives qa-interactive.cjs against a local fixture with fake model executables.
const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')
const driver = path.join(__dirname, '../scripts/qa-interactive.cjs')
const work = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-interactive-'))
const system = process.env.CHROMIUM

// The harness disables nested user namespaces, so Chromium's own sandbox cannot start there.
// This preload checks that the driver still requests the sandbox, then launches the system Chromium without it.
const shim = path.join(work, 'system-chromium.cjs')
fs.writeFileSync(shim, `const { chromium } = require(${JSON.stringify(require.resolve('playwright'))})
const launch = chromium.launch.bind(chromium)
chromium.launch = options => {
  if (options?.chromiumSandbox !== true) throw Error('Driver must request the Chromium sandbox')
  return launch({ ...options, executablePath: process.env.CHROMIUM, chromiumSandbox: false })
}
`)

let origin, outside, versions = ['abc123'], leaks = 0
// Each request takes the next version answer from the queue. The last answer repeats.
const preview = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: versions.length > 1 ? versions.shift() : versions[0] }))
  res.setHeader('content-type', 'text/html')
  res.end(`<!doctype html><title>Fixture</title><main><h1>Settings</h1>
<button onclick="this.hidden=true;details.hidden=false">Open details</button>
<section id=details hidden><p>Details visible</p><button>Close details</button></section>
<img alt="" src="${outside}/leak.png"></main>`)
})
const tracker = http.createServer((req, res) => { leaks++; res.end() })

function fake(name, body) {
  const file = path.join(work, name)
  fs.writeFileSync(file, `#!${process.execPath}\nconst brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))\n${body}\n`, { mode: 0o755 })
  return file
}
// Clicks "Open details" first. Passes only when the changed screen offers "Close details".
const explorer = fake('explorer', `const find = label => brief.actions.findIndex(action => action.label === label)
const reply = !brief.screenshot ? { action: 'blocked', reason: 'No screenshot' }
  : find('Close details') >= 0 ? { action: 'pass', reason: 'Details opened after the click' }
  : { action: 'click', target: find('Open details') }
process.stdout.write(JSON.stringify(reply))`)
const hasty = fake('hasty', `process.stdout.write(JSON.stringify({ action: 'pass', reason: 'Looks fine' }))`)
const garbled = fake('garbled', `process.stdout.write('Sure, looks good')`)
// Starts a descendant that holds the reply pipe open, and never answers.
const pidFile = path.join(work, 'grandchild.pid')
const stubborn = fake('stubborn', `const grandchild = require('node:child_process').spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: ['ignore', 'inherit', 'ignore'] })
require('node:fs').writeFileSync(${JSON.stringify(pidFile)}, String(grandchild.pid))
setInterval(() => {}, 1000)`)
const alive = pid => { try { return !/^\d+ \(.*\) Z /s.test(fs.readFileSync(`/proc/${pid}/stat`, 'utf8')) } catch { return false } }

function drive(model, { video = false, stepMs } = {}) {
  const dir = fs.mkdtempSync(path.join(work, 'run-'))
  const env = { ...process.env, MW_QA_DIR: dir, MW_REVISION: 'abc123', MW_OBSERVED_REVISION: path.join(dir, 'observed'),
    MW_TITLE: 'Details', MW_CRITERIA: 'Opening details shows them', MW_QA_VIDEO: video ? '1' : '', MW_QA_STEP_MS: stepMs ? String(stepMs) : '' }
  const args = [...(system ? ['--require', shim] : []), driver, origin + '/settings', model]
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, args, { cwd: dir, env, stdio: ['ignore', 'pipe', 'inherit'] })
    const guard = setTimeout(() => { child.kill('SIGKILL'); reject(Error('Driver did not exit')) }, 90000)
    let out = ''
    child.stdout.on('data', chunk => { out += chunk })
    child.on('close', code => {
      clearTimeout(guard)
      try { resolve({ code, dir, result: JSON.parse(out), files: fs.readdirSync(dir) }) } catch (error) { reject(error) }
    })
  })
}
const listen = server => new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`)))

module.exports = (async () => {
  origin = await listen(preview)
  outside = await listen(tracker)
  try {
    const run = await drive(explorer, { video: !system })
    assert.equal(run.code, 0)
    assert.equal(run.result.verdict, 'pass')
    assert.deepEqual(run.files.filter(f => f.endsWith('.png')).sort(), ['1.png', '2.png'])
    assert.notDeepEqual(fs.readFileSync(path.join(run.dir, '1.png')), fs.readFileSync(path.join(run.dir, '2.png')))
    assert.equal(run.files.includes('run.webm'), !system)
    assert.equal(fs.readFileSync(path.join(run.dir, 'observed'), 'utf8'), 'abc123')
    assert.equal(leaks, 0)
    for (const [model, reason] of [[hasty, /interaction/], [garbled, /Malformed/]]) {
      const blocked = await drive(model)
      assert.equal(blocked.code, 75)
      assert.equal(blocked.result.verdict, 'blocked')
      assert.match(blocked.result.reason, reason)
      assert(!blocked.files.includes('observed'))
    }
    const started = Date.now()
    const hung = await drive(stubborn, { stepMs: 2000 })
    assert.deepEqual(hung.result, { verdict: 'blocked', reason: 'Model timed out' })
    assert.equal(hung.code, 75)
    assert(Date.now() - started < 60000, 'a model timeout ends the run')
    const pid = Number(fs.readFileSync(pidFile, 'utf8'))
    for (let i = 0; i < 20 && alive(pid); i++) await new Promise(resolve => setTimeout(resolve, 100))
    assert(!alive(pid), 'model descendants are killed')
    for (const served of [['stale'], ['abc123', 'stale']]) {
      versions = served
      const stale = await drive(explorer)
      assert.equal(stale.code, 75)
      assert.deepEqual(stale.result, { verdict: 'blocked', reason: 'Wrong version' })
      assert(!stale.files.includes('observed'))
    }
    console.log('Interactive QA passed changed screen, premature pass, bad reply, model timeout and wrong revision')
  } finally {
    for (const server of [preview, tracker]) { server.closeAllConnections(); server.close() }
    fs.rmSync(work, { recursive: true, force: true })
  }
})().catch(error => {
  console.error(error)
  process.exitCode = 1
})
