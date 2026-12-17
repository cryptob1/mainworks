// Tests qa-interactive-wrapper.cjs with fixture launchers, drivers and a fake model: node v3/tests/qa-interactive-wrapper.cjs
// The offline browser harness runs it after qa-interactive.cjs. With Playwright's Chromium installed and CHROMIUM unset,
// it also runs the real qa-interactive.cjs end to end with video.
const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const wrapper = path.join(__dirname, '../scripts/qa-interactive-wrapper.cjs')
const work = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-wrapper-test-')))
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

function script(name, body) {
  const file = path.join(work, name)
  fs.writeFileSync(file, `#!${process.execPath}\n${body}\n`, { mode: 0o755 })
  return file
}
const logOf = name => path.join(work, name + '.log.json')
const readLog = name => JSON.parse(fs.readFileSync(logOf(name), 'utf8'))
const alive = pid => {
  try { return !/^\d+ \(.*\) Z /s.test(fs.readFileSync(`/proc/${pid}/stat`, 'utf8')) } catch {}
  if (fs.existsSync('/proc/self/stat')) return false
  try { process.kill(pid, 0); return true } catch { return false }
}
async function gone(pids) {
  assert(pids.every(pid => Number.isInteger(pid) && pid > 1), 'recorded process IDs')
  for (let i = 0; i < 50 && pids.some(alive); i++) await sleep(100)
  assert(!pids.some(alive), 'every preview and driver process is stopped')
}
// The wrapper's scratch directory lives under the run's TMPDIR and must be removed on every exit path.
async function cleaned(dir) {
  const tmp = path.join(dir, 'tmp')
  for (let i = 0; i < 50 && fs.readdirSync(tmp).length; i++) await sleep(100)
  assert.deepEqual(fs.readdirSync(tmp), [], 'the scratch directory is removed')
}

// Each launcher records its environment and process IDs, serves a fixture and keeps a descendant running.
const PAGE = `<!doctype html><title>Fixture</title><main><h1>Settings</h1>
<button onclick="this.hidden=true;details.hidden=false">Open details</button>
<section id=details hidden><p>Details visible</p><button>Close details</button></section></main>`
function launcher(name, announce) {
  return script(name, `const fs = require('node:fs'), http = require('node:http')
const grandchild = require('node:child_process').spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore' })
fs.writeFileSync(${JSON.stringify(logOf(name))}, JSON.stringify({ pids: [process.pid, grandchild.pid], env: process.env }))
const page = ${JSON.stringify(PAGE)}
const server = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: process.env.MW_REVISION }))
  res.setHeader('content-type', 'text/html')
  res.end(page)
})
server.listen(0, '127.0.0.1', () => { ${announce} })`)
}
const preview = launcher('preview', "process.stdout.write('http://127.0.0.1:' + server.address().port + '\\n')")
const remote = launcher('remote', "process.stdout.write('http://203.0.113.5:8080\\n')")
const silent = launcher('silent', '')

// Each driver stands in for qa-interactive.cjs. It records what it received and writes chosen evidence.
function driver(name, body) {
  return script(name, `const fs = require('node:fs'), path = require('node:path')
fs.writeFileSync(${JSON.stringify(logOf(name))}, JSON.stringify({ pid: process.pid, argv: process.argv.slice(2), env: process.env }))
const at = name => path.join(process.env.MW_QA_DIR, name)
const shot = n => fs.writeFileSync(at(n + '.png'), Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0]))
const video = () => fs.writeFileSync(at('run.webm'), Buffer.from([0x1a, 0x45, 0xdf, 0xa3, 0]))
const observe = revision => fs.writeFileSync(process.env.MW_OBSERVED_REVISION, revision)
const say = (verdict, reason, code = 0) => { console.log(JSON.stringify({ verdict, reason })); process.exitCode = code }
fetch(new URL(process.argv[2]).origin + '/api/version').then(response => response.json()).then(({ revision }) => { ${body} })`)
}
const passing = driver('passing', "shot(1); shot(2); video(); observe(revision); say('pass', 'Details opened after the click')")
const noVideo = driver('no-video', "shot(1); observe(revision); say('pass', 'Looks fine')")
const modelError = driver('model-error', "shot(1); say('blocked', 'Model unavailable', 75)")
const failing = driver('failing', "shot(1); video(); observe(revision); say('fail', 'The close button is clipped')")
const stale = driver('stale', "shot(1); video(); observe('stale'); say('pass', 'Looks fine')")
const crash = driver('crash', 'process.exit(3)')
// Holds the run open and starts a helper in its own process group, as Chromium and model calls do.
const slow = driver('slow', `shot(1)
const helper = require('node:child_process').spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore', detached: true })
fs.writeFileSync(${JSON.stringify(logOf('slow-helper'))}, String(helper.pid))
setInterval(() => {}, 1000)`)
const model = script('model', "process.stdout.write('{}')")

function start(args, env = {}) {
  const dir = fs.mkdtempSync(path.join(work, 'run-'))
  const tree = path.join(dir, 'tree'), qa = path.join(dir, 'qa'), tmp = path.join(dir, 'tmp')
  for (const folder of [tree, qa, tmp]) fs.mkdirSync(folder)
  const environment = { PATH: '/usr/bin:/bin', SECRET_TOKEN: 'never-forward', MW_ID: '7', MW_BASE: 'base123', MW_ENVIRONMENT: 'candidate', TMPDIR: tmp,
    MW_REVISION: 'abc123', MW_TITLE: 'Details', MW_CRITERIA: 'Opening details shows them', MW_SCENARIO_TREE: tree, MW_QA_DIR: qa,
    MW_OBSERVED_REVISION: path.join(dir, 'observed'), MW_QA_RESULT: path.join(dir, 'result.json'), ...env }
  for (const key of Object.keys(environment)) if (environment[key] === undefined) delete environment[key]
  const argv = typeof args === 'function' ? args(tree) : args
  const child = spawn(process.execPath, [wrapper, ...argv], { cwd: dir, env: environment, stdio: ['ignore', 'pipe', 'inherit'] })
  let out = ''
  child.stdout.on('data', chunk => { out += chunk })
  const done = new Promise((resolve, reject) => {
    const guard = setTimeout(() => { child.kill('SIGKILL'); reject(Error('Wrapper did not exit')) }, 300000)
    child.on('close', code => {
      clearTimeout(guard)
      const file = path.join(dir, 'result.json')
      resolve({ code, dir, out, files: fs.readdirSync(qa).sort(), result: fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : null })
    })
  })
  return { child, done }
}
const wrap = (args, env) => start(args, env).done
const base = ['--launcher', preview, '--model', model, '--path', '/help']

// Runs the real driver with Playwright's Chromium, a fixture preview and a scripted model.
async function endToEnd() {
  if (process.env.CHROMIUM) return false
  try {
    if (!fs.existsSync(require('playwright').chromium.executablePath())) return false
  } catch {
    return false
  }
  const explorer = script('explorer', `const brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
const find = label => brief.actions.findIndex(action => action.label === label)
process.stdout.write(JSON.stringify(find('Close details') >= 0 ? { action: 'pass', reason: 'Details opened after the click' }
  : { action: 'click', target: find('Open details') }))`)
  const browsers = process.env.PLAYWRIGHT_BROWSERS_PATH || path.join(os.homedir(), '.cache', 'ms-playwright')
  const run = await wrap(['--launcher', preview, '--model', explorer, '--path', '/settings'], { PLAYWRIGHT_BROWSERS_PATH: browsers })
  assert.equal(run.code, 0)
  assert.equal(run.result.verdict, 'pass', run.result.reason)
  assert.deepEqual(run.files, ['1.png', '2.png', 'run.webm'])
  assert.equal(fs.readFileSync(path.join(run.dir, 'observed'), 'utf8'), 'abc123')
  await gone(readLog('preview').pids)
  return true
}

// Interrupts a running wrapper. The preview, the driver and its detached helper must all stop.
async function interrupt(name) {
  for (const file of ['slow', 'slow-helper']) fs.rmSync(logOf(file), { force: true })
  const pending = start([...base, '--driver', slow])
  const helperLog = logOf('slow-helper')
  for (let i = 0; i < 100 && !(fs.existsSync(helperLog) && fs.readFileSync(helperLog, 'utf8')); i++) await sleep(100)
  const helper = Number(fs.readFileSync(helperLog, 'utf8'))
  pending.child.kill(name)
  const run = await pending.done
  await gone([...readLog('preview').pids, readLog('slow').pid, helper])
  await cleaned(run.dir)
  return run
}

module.exports = (async () => {
  try {
    let run = await wrap([...base, '--driver', passing])
    assert.equal(run.code, 0)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'pass', reason: 'Details opened after the click' })
    const launched = readLog('preview'), driven = readLog('passing')
    assert.deepEqual(Object.keys(launched.env).sort(), ['HOME', 'MW_REVISION', 'MW_SCENARIO_TREE', 'PATH'])
    assert.equal(launched.env.MW_SCENARIO_TREE, path.join(run.dir, 'tree'))
    assert.equal(launched.env.MW_REVISION, 'abc123')
    assert.equal(driven.env.MW_QA_VIDEO, '1')
    for (const key of ['SECRET_TOKEN', 'MW_SCENARIO_TREE', 'MW_QA_RESULT', 'MW_BASE', 'TMPDIR']) assert(!(key in driven.env), key)
    assert.match(driven.argv[0], /^http:\/\/127\.0\.0\.1:\d+\/help$/)
    assert.equal(driven.argv[1], model)
    await gone([...launched.pids, driven.pid])
    await cleaned(run.dir)

    for (const [name, file, verdict, reason] of [
      ['missing video', noVideo, 'blocked', /video/],
      ['model error', modelError, 'blocked', /^Model unavailable$/],
      ['defect', failing, 'fail', /clipped/],
      ['stale revision', stale, 'blocked', /revision/],
      ['driver crash', crash, 'blocked', /driver failed/],
    ]) {
      run = await wrap([...base, '--driver', file])
      assert.equal(run.code, 0, name)
      assert.equal(run.result?.revision, 'abc123', name)
      assert.equal(run.result.verdict, verdict, name)
      assert.match(run.result.reason, reason, name)
      await gone(readLog('preview').pids)
      await cleaned(run.dir)
    }

    const marker = path.join(work, 'candidate-ran')
    const inTree = tree => {
      const file = path.join(tree, 'start-preview')
      fs.writeFileSync(file, `#!/bin/sh\ntouch '${marker}'\n`, { mode: 0o755 })
      return ['--launcher', file, '--model', model, '--driver', passing]
    }
    for (const [name, args, reason] of [
      ['non-loopback origin', ['--launcher', remote, '--model', model, '--driver', passing], /loopback/],
      ['silent launcher', ['--launcher', silent, '--model', model, '--start-seconds', '1', '--driver', passing], /in time/],
      ['launcher in the checkout', inTree, /outside the candidate checkout/],
      ['relative launcher', ['--launcher', 'start-preview', '--model', model, '--driver', passing], /absolute/],
    ]) {
      fs.rmSync(logOf('passing'), { force: true })
      run = await wrap(args)
      assert.equal(run.code, 0, name)
      assert.equal(run.result.verdict, 'blocked', name)
      assert.match(run.result.reason, reason, name)
      assert(!fs.existsSync(logOf('passing')), `${name}: the driver never ran`)
    }
    assert(!fs.existsSync(marker), 'candidate files are never executed')
    await gone([...readLog('remote').pids, ...readLog('silent').pids])

    run = await wrap([...base, '--driver', passing], { MW_QA_RESULT: undefined })
    assert.equal(run.code, 75)
    assert.equal(run.result, null)

    run = await interrupt('SIGTERM')
    assert.equal(run.code, 75)
    assert.equal(run.result.verdict, 'blocked')
    assert.match(run.result.reason, /interrupted/)

    // SIGKILL cannot be handled, as when the Validator kills the wrapper's process group. The guard still cleans up.
    run = await interrupt('SIGKILL')
    assert.equal(run.code, null)
    assert.equal(run.result, null)

    const real = await endToEnd()
    console.log(`Interactive QA wrapper passed success, missing video, model error, defect, stale revision, crash, launcher, SIGTERM, SIGKILL and cleanup checks${real ? ' and a real browser run' : ''}`)
  } finally {
    fs.rmSync(work, { recursive: true, force: true })
  }
})().catch(error => {
  console.error(error)
  process.exitCode = 1
})
