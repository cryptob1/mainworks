// Tests qa-interactive-wrapper.cjs with fixture launchers, drivers and a fake model: node v3/tests/qa-interactive-wrapper.cjs
// The offline browser harness runs it after qa-interactive.cjs. With Playwright's Chromium installed and CHROMIUM unset,
// it also runs the real qa-interactive.cjs end to end with video.
const assert = require('node:assert/strict')
const { Worker, workerData, parentPort } = require('node:worker_threads')
const jobCount = require('./qa-jobs.cjs')
const { spawn } = require('node:child_process')
const crypto = require('node:crypto')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const wrapper = path.join(__dirname, '../scripts/qa-interactive-wrapper.cjs')
const { checkScenarios, selectScenario, loadScenarios, fixtureFor, readEvidence, checkExpect } = require(wrapper)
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
// The Lead view of a fixture with a configured Lead role. Other pages have none.
const LEAD = `<!doctype html><title>Fixture</title><main><h1>Lead</h1>
<section data-lead-roster><p>Synthetic Lead on duty</p></section>
<button onclick="this.hidden=true;details.hidden=false">Open details</button>
<section id=details hidden><p>Details visible</p><button>Close details</button></section></main>`
// The environment-fault state: the preview serves an error notice instead of the page under test.
const FAULT = `<!doctype html><title>Fixture</title><main><p class="warn">Guide unavailable. Check the project repository, then reload.</p></main>`
const COPY_PAGE = `<!doctype html><main><h1>Copy</h1><button id=good>Copy token</button><button id=big>Copy big token</button></main>
<script>document.getElementById('good').onclick = () => navigator.clipboard.writeText(${JSON.stringify('Synthetic copy value 7')})
document.getElementById('big').onclick = () => navigator.clipboard.writeText('x'.repeat(2000))</script>`
function launcher(name, announce) {
  return script(name, `const fs = require('node:fs'), http = require('node:http')
const grandchild = require('node:child_process').spawn(process.execPath, ['--disable-sigusr1', '-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore' })
fs.writeFileSync(${JSON.stringify(logOf(name))}, JSON.stringify({ pids: [process.pid, grandchild.pid], env: process.env }))
const page = ${JSON.stringify(PAGE)}, lead = ${JSON.stringify(LEAD)}
const copyPage = ${JSON.stringify(COPY_PAGE)}, fault = ${JSON.stringify(FAULT)}
const server = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: process.env.MW_REVISION }))
  res.setHeader('content-type', 'text/html')
  const served = new URL(req.url, 'http://x').pathname
  res.end(served === '/lead' ? lead : served === '/copy' ? copyPage : served === '/fault' ? fault : page)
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
require('node:assert/strict').deepEqual(process.execArgv, ['--disable-sigusr1'])
// A --expect probe here is the --path start-page load probe; this simple preview serves the
// page, so the probe passes and the session follows as usual.
if (process.argv[2] === '--expect') { console.log(JSON.stringify({ verdict: 'pass', reason: 'The start page loaded' })); return }
const at = name => path.join(process.env.MW_QA_DIR, name)
const shot = n => fs.writeFileSync(at(n + '.png'), Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0]))
const video = () => fs.writeFileSync(at('run.webm'), Buffer.from([0x1a, 0x45, 0xdf, 0xa3, 0]))
const observe = revision => fs.writeFileSync(process.env.MW_OBSERVED_REVISION, revision)
const say = (verdict, reason, code = 0) => { console.log(JSON.stringify({ verdict, reason })); process.exitCode = code }
// flags precede the target, so the start page is the second-to-last argument.
const target = () => process.argv.at(-2)
fetch(new URL(target()).origin + '/api/version').then(response => response.json()).then(({ revision }) => { ${body} })`)
}
const passing = driver('passing', "shot(1); shot(2); video(); observe(revision); say('pass', 'Details opened after the click')")
const noVideo = driver('no-video', "shot(1); observe(revision); say('pass', 'Looks fine')")
const modelError = driver('model-error', "shot(1); say('blocked', 'Model unavailable', 75)")
const failing = driver('failing', "shot(1); video(); observe(revision); say('fail', 'The close button is clipped')")
const stale = driver('stale', "shot(1); video(); observe('stale'); say('pass', 'Looks fine')")
const crash = driver('crash', 'process.exit(3)')
// Writes more than eight screenshots, the tenth of them invalid.
const many = driver('many', "for (let n = 1; n <= 9; n++) shot(n); fs.writeFileSync(at('10.png'), 'not a png'); video(); observe(revision); say('pass', 'Long journey')")
// Holds the run open and starts a helper in its own process group, as Chromium and model calls do.
const slow = driver('slow', `shot(1)
const helper = require('node:child_process').spawn(process.execPath, ['--disable-sigusr1', '-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore', detached: true })
fs.writeFileSync(${JSON.stringify(logOf('slow-helper'))}, String(helper.pid))
setInterval(() => {}, 1000)`)
const model = script('model', "process.stdout.write('{}')")
const refuser = script('refuser', 'process.exit(78)') // A launcher that does not provide the requested fixture.
// Stands in for qa-interactive.cjs with the rendered-state flags. It appends every run, so a preflight and the
// session both leave a mark, and the expected selector picks what it reports.
const expecting = script('expecting', `const fs = require('node:fs'), path = require('node:path')
const log = ${JSON.stringify(logOf('expecting'))}
const runs = fs.existsSync(log) ? JSON.parse(fs.readFileSync(log, 'utf8')) : []
const args = process.argv.slice(2), flag = args[0].startsWith('--') ? args[0] : null
const expect = flag ? JSON.parse(fs.readFileSync(args[1], 'utf8')) : null
runs.push({ flag, expect, pid: process.pid })
fs.writeFileSync(log, JSON.stringify(runs))
const say = (verdict, reason, extra = {}, code = 0) => { console.log(JSON.stringify({ verdict, reason, ...extra })); process.exitCode = code }
require('node:assert/strict').deepEqual(process.execArgv, ['--disable-sigusr1'])
const at = name => path.join(process.env.MW_QA_DIR, name)
const selector = expect && expect.selector
if (flag === '--expect') {
  if (selector === '#missing') say('blocked', 'did not show the expected element', { setup: true }, 78)
  else if (selector === '#absent') say('blocked', 'did not show the expected element', { setup: true }, 78)
  else if (selector === 'p.warn') say('pass', 'The environment-fault state is shown')
  else if (selector === '#ready') say(new URL(args.at(-2)).pathname === '/lead' ? 'pass' : 'blocked', new URL(args.at(-2)).pathname === '/lead' ? 'The fixture rendered the expected state' : 'did not show the expected element', new URL(args.at(-2)).pathname === '/lead' ? {} : { setup: true }, new URL(args.at(-2)).pathname === '/lead' ? 0 : 78)
  else if (selector === '#unsafe') say('blocked', 'showed the private campaign Acme', { setup: true }, 78)
  else if (selector === '#stale') say('blocked', 'Wrong version', {}, 75)
  // A --path start-page probe whose driver answers with its own blocked reason: a wrong served
  // revision is a driver block, never the retryable environment fault. A start-path redirect is
  // the driver's own verdict too, so an existing --path wrapper keeps its behaviour instead of
  // looping as environment faults.
  else if (selector === 'body' && new URL(args.at(-2)).pathname === '/stale') say('blocked', 'Wrong version', {}, 75)
  else if (selector === 'body' && new URL(args.at(-2)).pathname === '/redirect') say('blocked', 'redirected the scenario start path', { setup: true }, 78)
  else if (selector === '#hang') setInterval(() => {}, 1000)
  else say('pass', 'The fixture rendered the expected state')
} else if (flag === '--expect-session' && selector === '#session') {
  say('blocked', 'redirected the scenario start path', { setup: true }, 78)
} else {
  fs.writeFileSync(at('1.png'), Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0]))
  fs.writeFileSync(at('run.webm'), Buffer.from([0x1a, 0x45, 0xdf, 0xa3, 0]))
  fs.writeFileSync(process.env.MW_OBSERVED_REVISION, process.env.MW_REVISION)
  say('pass', 'A fresh verdict from the session')
}`)
// A synthetic preview for the shipped examples. It renders only what the chosen fixture directory holds: the Lead role
// when the fixture configures one, every work item with its runnable, held or released state, a regression's link to
// the work it regressed and each reference report's link to its regression, plus the details the scripted models open.
const seeded = script('seeded', `const fs = require('node:fs'), http = require('node:http'), path = require('node:path')
fs.writeFileSync(${JSON.stringify(logOf('seeded'))}, JSON.stringify({ pids: [process.pid], env: process.env }))
const data = JSON.parse(fs.readFileSync(path.join(process.env.MW_QA_FIXTURE_DIR, 'fixture.json'), 'utf8'))
const esc = text => String(text).replace(/[&<>"]/g, c => '&#' + c.charCodeAt(0) + ';')
const work = Array.isArray(data.work) ? data.work : []
const title = id => (work.find(item => item.id === id) || {}).title || ''
const state = item => item.held ? 'held' : item.stage === 'released' ? 'released' : 'runnable'
const lead = data.lead ? '<p data-role=lead>' + esc(data.lead.name) + '</p>' : '<p>No Lead configured</p>'
const items = work.map(item => '<li class=work data-id=' + Number(item.id) + ' data-state=' + state(item) + '>' + esc(item.title) +
  (item.regressionOf ? ' <a class=regresses href="/work/' + Number(item.regressionOf) + '">' + esc(title(item.regressionOf)) + '</a>' : '') + '</li>').join('')
const reports = (data.reports || []).map(report => '<a class=report href="/work/' + Number(report.regression) + '">' + esc(report.title) + '</a>').join(' ')
const page = '<!doctype html><title>Fixture</title><main><h1>Preview</h1><section id=lead>' + lead + '</section>' +
  '<button onclick="this.hidden=true;details.hidden=false">Open details</button>' +
  '<section id=details hidden><p>Details visible</p><button>Close details</button></section>' +
  '<ul id=work>' + items + '</ul><section id=reports>' + reports + '</section></main>'
const server = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: process.env.MW_REVISION }))
  res.setHeader('content-type', 'text/html')
  res.end(page)
})
server.listen(0, '127.0.0.1', () => { process.stdout.write('http://127.0.0.1:' + server.address().port + '\\n') })`)

function start(args, env = {}) {
  const dir = fs.mkdtempSync(path.join(work, 'run-'))
  const tree = path.join(dir, 'tree'), qa = path.join(dir, 'qa'), tmp = path.join(dir, 'tmp')
  for (const folder of [tree, qa, tmp]) fs.mkdirSync(folder)
  const environment = { PATH: '/usr/bin:/bin', SECRET_TOKEN: 'never-forward', MW_ID: '7', MW_BASE: 'base123', MW_ENVIRONMENT: 'candidate', TMPDIR: tmp,
    MW_REVISION: 'abc123', MW_TITLE: 'Details', MW_CRITERIA: 'Opening details shows them', MW_SCENARIO_TREE: tree, MW_QA_DIR: qa,
    MW_OBSERVED_REVISION: path.join(dir, 'observed'), MW_QA_RESULT: path.join(dir, 'result.json'), ...env }
  for (const key of Object.keys(environment)) if (environment[key] === undefined) delete environment[key]
  const argv = typeof args === 'function' ? args(tree) : args
  const child = spawn(process.execPath, ['--disable-sigusr1', wrapper, ...argv], { cwd: dir, env: environment, stdio: ['ignore', 'pipe', 'inherit'] })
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

// Load the real driver outside the checkout. Check and preserve the job's
// sandbox mode when substituting the system browser and omitting video.
// Returns null when no browser is available.
function realDriver() {
  const real = path.join(__dirname, '../scripts/qa-interactive.cjs'), system = process.env.CHROMIUM || null
  if (!system) {
    try {
      if (!fs.existsSync(require('playwright').chromium.executablePath())) return null
    } catch {
      return null
    }
  }
  const file = path.join(work, 'real-driver.cjs')
  fs.writeFileSync(file, `const real = ${JSON.stringify(real)}, system = ${JSON.stringify(system)}
const { chromium } = require('node:module').createRequire(real)('playwright')
if (system) {
  const { chromiumSandbox } = require('node:module').createRequire(real)('./chromium-sandbox.cjs')
  const launch = chromium.launch.bind(chromium)
  chromium.launch = async options => {
    if (options?.chromiumSandbox !== chromiumSandbox()) throw Error('Unexpected Chromium sandbox mode')
    const browser = await launch({ ...options, executablePath: system })
    const newContext = browser.newContext.bind(browser)
    browser.newContext = ({ recordVideo, ...rest } = {}) => newContext(rest)
    return browser
  }
}
require(real)
`)
  return file
}

// Runs the real wrapper with the real driver, a fixture preview and scripted models: a plain run, then the Test
// Runner evidence cases against a scenario that maps two fixture-only assertions.
async function endToEnd(fixtures, part = 'all') {
  const real = realDriver()
  if (!real) return false
  const system = Boolean(process.env.CHROMIUM)
  // Every model call leaves a mark, so a failed preflight can prove that it invoked zero models.
  const calls = path.join(work, 'model-calls')
  const briefLog = path.join(work, 'last-brief.json')
  const model = (name, verdict) => script(name, `require('node:fs').appendFileSync(${JSON.stringify(calls)}, 'call\\n')
const brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
require('node:fs').writeFileSync(${JSON.stringify(briefLog)}, JSON.stringify({ scenario: brief.scenario, path: brief.path }))
const find = label => brief.actions.findIndex(action => action.label === label)
process.stdout.write(JSON.stringify(find('Close details') >= 0 ? ${verdict}
  : { action: 'click', target: find('Open details') }))`)
  const explorer = model('explorer', "{ action: 'pass', reason: 'Details opened after the click' }")
  const defect = model('defect', "{ action: 'fail', reason: 'The close button is clipped' }")
  const browsers = process.env.PLAYWRIGHT_BROWSERS_PATH || path.join(os.homedir(), '.cache', 'ms-playwright')
  // The driver passed when it wrote the observed revision. Without a video the wrapper then blocks for it.
  const passed = run => {
    assert.equal(run.code, 0)
    assert.equal(fs.readFileSync(path.join(run.dir, 'observed'), 'utf8'), 'abc123', run.result.reason)
    if (system && run.result.verdict === 'blocked') assert.equal(run.result.reason, 'A pass requires a video recording')
    else assert.equal(run.result.verdict, 'pass', run.result.reason)
  }
  const setupFailed = (run, reason) => {
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason, setup: true })
    assert(!run.called, 'a failed preflight invokes zero models')
    assert(!fs.existsSync(path.join(run.dir, 'observed')), 'a failed preflight confirms no revision')
    assert.deepEqual(run.files, [], 'a failed preflight records no evidence')
  }
  // The shipped scenario files on the seeded synthetic preview. Each override names a state that only the chosen
  // fixture directory can render, so a pass shows what that fixture really holds on the isolated origin.
  const examples = path.join(__dirname, '../scripts/qa-scenarios'), shipped = path.join(work, 'shipped-fixtures'), noLead = path.join(work, 'no-lead-fixtures')
  for (const root of [shipped, noLead]) fs.cpSync(path.join(examples, 'fixtures'), root, { recursive: true })
  const leadless = path.join(noLead, 'mainworks-mixed', 'fixture.json'), withoutLead = JSON.parse(fs.readFileSync(leadless, 'utf8'))
  delete withoutLead.lead
  fs.writeFileSync(leadless, JSON.stringify(withoutLead))
  // Runs one scenario of a shipped scenario file, linked to work 7, with its start path and data unchanged and only the
  // given fields overridden.
  const exampleRun = async (file, name, override, chosen, root = shipped) => {
    const example = JSON.parse(fs.readFileSync(path.join(examples, file), 'utf8')), map = path.join(work, 'example-' + file)
    fs.writeFileSync(map, JSON.stringify({ ...example, work: { 7: name }, scenarios: { ...example.scenarios, [name]: { ...example.scenarios[name], ...override } } }))
    fs.rmSync(calls, { force: true })
    const result = await wrap(['--launcher', seeded, '--model', chosen, '--driver', real, '--scenarios', map, '--fixtures', root],
      { PLAYWRIGHT_BROWSERS_PATH: browsers })
    await gone(readLog('seeded').pids)
    return { ...result, called: fs.existsSync(calls) }
  }
  const leadExpect = { selector: '#lead [data-role=lead]', text: 'Sample Lead' }

  if (part === 'all' || part === 'lead') {
    let run = await wrap(['--launcher', preview, '--model', explorer, '--path', '/settings', '--driver', real], { PLAYWRIGHT_BROWSERS_PATH: browsers })
    passed(run)
    if (!system) assert.deepEqual(run.files, ['1.png', '2.png', 'run.webm'])
    await gone(readLog('preview').pids)

    // A configured Lead role passes the rendered-state preflight, and the model still gives a fresh verdict, which may
    // be a defect. A fixture without the Lead role stops as a fixture setup failure that invokes zero models.
    const leadMap = path.join(work, 'lead-scenarios.json')
    const leadRun = async (begin, chosen) => {
      fs.writeFileSync(leadMap, JSON.stringify({ version: 1, fixtures: ['synthetic'], default: 'lead',
        scenarios: { lead: { fixture: 'synthetic', path: begin, expect: { selector: '[data-lead-roster]', text: 'Synthetic Lead' } } } }))
      fs.rmSync(calls, { force: true })
      const result = await wrap(['--launcher', preview, '--model', chosen, '--driver', real, '--scenarios', leadMap, '--fixtures', fixtures],
        { PLAYWRIGHT_BROWSERS_PATH: browsers })
      await gone(readLog('preview').pids)
      return { ...result, called: fs.existsSync(calls) }
    }
    run = await leadRun('/lead', explorer)
    passed(run)
    assert(run.called, 'a valid setup still asks the model for a fresh verdict')
    run = await leadRun('/lead', defect)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'fail', reason: 'The close button is clipped', evidence: run.result.evidence })
    // A fail carries the bounded evidence to MW_QA_RESULT in every mode.
    assert.deepEqual(Object.keys(run.result.evidence).sort(), ['actions', 'copy', 'requests', 'revision', 'viewport', 'views'])
    run = await leadRun('/settings', explorer)
    setupFailed(run, 'Setup missing: fixture for scenario lead did not show the expected element')

    // Configured versus missing Lead: the Mainworks lead scenario passes its preflight only when the fixture configures
    // its Lead, then still needs a fresh model verdict, which may be a defect. Without the Lead it invokes zero models.
    run = await exampleRun('mainworks.json', 'lead', { expect: leadExpect }, explorer)
    passed(run)
    assert(run.called, 'the lead scenario still asks the model for a fresh verdict')
    const observedBrief = JSON.parse(fs.readFileSync(briefLog, 'utf8'))
    assert.equal(observedBrief.scenario, 'scenario lead chosen by work 7; start page /factory#lead', 'the brief names the chosen scenario and page')
    assert.equal(observedBrief.path, '/factory', 'the brief names the page under test')
    run = await exampleRun('mainworks.json', 'lead', { expect: leadExpect }, defect)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'fail', reason: 'The close button is clipped', evidence: run.result.evidence })
    run = await exampleRun('mainworks.json', 'lead', { expect: leadExpect }, explorer, noLead)
    setupFailed(run, 'Setup missing: fixture for scenario lead did not show the expected element')
  }

  if (part === 'all' || part === 'copy') {
    // Copy evidence through the shipped wrapper and the real driver: a correct copy passes with exact
    // clipboard equality, a wrong expected digest blocks the same visible flow, and only the digest crosses.
    const SECRET = 'Synthetic copy value 7'
    const copier = script('copier', `const brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
const find = label => brief.actions.findIndex(action => action.label === label)
if (JSON.stringify(brief).includes('Synthetic copy value')) { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: leak' })) }
else process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: find('Copy token') }
  : { action: 'pass', reason: 'Copied and matched' }))`)
    const expect = crypto.createHash('sha256').update(SECRET).digest('hex')
    let run = await wrap(['--launcher', preview, '--model', copier, '--path', '/copy', '--driver', real, '--copy', expect], { PLAYWRIGHT_BROWSERS_PATH: browsers })
    passed(run)
    // The bounded evidence reaches the wrapper result, tied to revision, viewport and actions, and
    // never carries the copied text. Offline without video the pass blocks on the missing recording
    // instead, so the evidence is asserted through the fail run below in both modes.
    if (!system) {
      assert(run.result.evidence, 'the result carries no evidence')
      assert.deepEqual(Object.keys(run.result.evidence).sort(), ['actions', 'copy', 'requests', 'revision', 'viewport', 'views'])
      assert.deepEqual(Object.keys(run.result.evidence.copy).sort(), ['api', 'bytes', 'denied', 'fallback', 'match', 'writes'])
      assert.deepEqual(Object.keys(run.result.evidence.requests).sort(), ['blocked', 'external', 'externalWrite', 'served', 'write'])
      assert.equal(run.result.evidence.copy.match, 'matched')
      assert.equal(run.result.evidence.copy.writes, 1)
    }
    assert(!JSON.stringify(run.result).includes('Synthetic copy value'), 'the result carries the copied text')
    await gone(readLog('preview').pids)
    run = await wrap(['--launcher', preview, '--model', copier, '--path', '/copy', '--driver', real, '--copy', 'f'.repeat(64)], { PLAYWRIGHT_BROWSERS_PATH: browsers })
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'Clipboard proof does not match the expected copy')
    await gone(readLog('preview').pids)
    // The trusted unavailable mode reaches the real driver: the async write denies and the pass has
    // no clipboard proof, so it blocks instead.
    run = await wrap(['--launcher', preview, '--model', copier, '--path', '/copy', '--driver', real, '--copy', expect, '--clipboard', 'unavailable'], { PLAYWRIGHT_BROWSERS_PATH: browsers })
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'Clipboard proof is missing')
    await gone(readLog('preview').pids)
    // Counts and bytes above 999 saturate at 999 instead of dropping to zero, so a large correct copy is
    // never reported as zero bytes. A wrong digest blocks and still carries the saturated evidence.
    const bigCopier = script('bigCopier', `const brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
const find = label => brief.actions.findIndex(action => action.label === label)
process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: find('Copy big token') }
  : { action: 'pass', reason: 'The big copy claims success' }))`)
    run = await wrap(['--launcher', preview, '--model', bigCopier, '--path', '/copy', '--driver', real, '--copy', 'f'.repeat(64)], { PLAYWRIGHT_BROWSERS_PATH: browsers })
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'Clipboard proof does not match the expected copy')
    assert.equal(run.result.evidence.copy.bytes, 999, 'bytes above 999 saturate instead of dropping to zero: ' + run.result.evidence?.copy?.bytes)
    assert.equal(run.result.evidence.copy.writes, 1)
    assert.equal(run.result.evidence.copy.api, 1)
    await gone(readLog('preview').pids)
  }

  if (part === 'all' || part === 'product') {
    // Mixed runnable and held work: two runnable items and the held regression render, the released item does not count,
    // so a third runnable item never shows.
    const runnable = 'li.work[data-state=runnable]'
    let run = await exampleRun('mainworks.json', 'product-features', { expect: { selector: runnable, min: 2 } }, explorer)
    passed(run)
    run = await exampleRun('mainworks.json', 'product-features', { expect: { selector: 'li.work[data-state=held]', text: 'Invoice total regression' } }, explorer)
    passed(run)
    run = await exampleRun('mainworks.json', 'product-features', { expect: { selector: runnable, min: 3 } }, explorer)
    setupFailed(run, 'Setup missing: fixture for scenario product-features showed fewer than 3 expected elements')
    // A reference report linked to its regression: the report links the held regression, which links the work it regressed.
    run = await exampleRun('mainworks.json', 'product-features', { expect: { selector: '#reports a.report[href="/work/104"]', text: 'Reference delivery report' } }, explorer)
    passed(run)
    run = await exampleRun('mainworks.json', 'product-features', { expect: { selector: 'li.work[data-id="104"] a.regresses[href="/work/101"]', text: 'Invoice download button' } }, explorer)
    passed(run)
    // A second, unrelated app: the clinic's runnable work renders from its own fixture and gets a fresh verdict, and the
    // Lead expectation it cannot satisfy invokes zero models.
    run = await exampleRun('clinic.json', 'schedule', { expect: { selector: runnable, min: 2 } }, explorer)
    passed(run)
    assert(run.called, 'the second app still asks the model for a fresh verdict')
    run = await exampleRun('clinic.json', 'schedule', { expect: leadExpect }, explorer)
    setupFailed(run, 'Setup missing: fixture for scenario schedule did not show the expected element')
  }

  if (part === 'all' || part === 'evidence') {
    const scenarios = path.join(work, 'evidence-scenarios.json'), evidence = path.join(work, 'run-evidence.json')
    const flow = 'inbox-translate', suite = 'inbox-translate.spec.ts'
    fs.writeFileSync(scenarios, JSON.stringify({ version: 1, fixtures: ['synthetic'], default: 'inbox', scenarios: { inbox: {
      fixture: 'synthetic', path: '/settings', asserts: [{ flow, suite, assertion: 'simulated-outage' }, { flow, suite, assertion: 'budget-denial' }] } } }))
    const receipts = (assertions, name = flow) => ({ [name]: { [suite]: { status: 'passed', cases: 3, assertions } } })
    const matched = (flows, extra = {}) => ({ status: 'matched', work: 8, revision: 'abc123', flows, ...extra })
    const all = ['budget-denial', 'simulated-outage', 'toggle-visible']
    const check = async (model, body) => {
      if (body === undefined) fs.rmSync(evidence, { force: true })
      else fs.writeFileSync(evidence, typeof body === 'string' ? body : JSON.stringify(body))
      const result = await wrap(['--launcher', preview, '--model', model, '--driver', real, '--scenarios', scenarios, '--fixtures', fixtures],
        { PLAYWRIGHT_BROWSERS_PATH: browsers, MW_ID: '8', MW_TEST_EVIDENCE: evidence })
      await gone(readLog('preview').pids)
      return result
    }
    let run
    passed(await check(explorer, matched(receipts(all))))
    for (const [name, body] of [
      ['only an ordinary assertion', matched(receipts(['toggle-visible']))],
      ['one of two fixture assertions', matched(receipts(['simulated-outage', 'toggle-visible']))],
      ['another journey', matched(receipts(all, 'checkout'))],
      ['stale', { status: 'stale', work: 8, revision: 'abc123' }],
      ['missing', undefined],
      ['another work item', matched(receipts(all), { work: 9 })],
      ['another revision', matched(receipts(all), { revision: 'def456' })],
      ['malformed', 'not json'],
    ]) {
      run = await check(explorer, body)
      assert.equal(run.code, 0, name)
      assert.equal(run.result.verdict, 'blocked', name)
      assert.match(run.result.reason, /^Automated proof is (missing|stale) for mapped fixture assertions: /, name)
      assert(!fs.existsSync(path.join(run.dir, 'observed')), `${name}: the driver did not pass`)
      if (name === 'one of two fixture assertions') assert.doesNotMatch(run.result.reason, /simulated-outage/)
    }
    // A visible defect still fails, whatever the automated evidence says.
    run = await check(defect, matched(receipts(all)))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'fail', reason: 'The close button is clipped', evidence: run.result.evidence })
  }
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

// Each worker loads this file with its own fixture servers, call logs and scratch directory.
// Keep the launcher interruption tests in the parent, before starting any workers.
async function browserCases(fixtures) {
  const parts = ['lead', 'copy', 'product', 'evidence']
  if (jobCount(parts.length) < parts.length) return endToEnd(fixtures)
  if (!realDriver()) return false
  const results = await Promise.allSettled(parts.map(part => new Promise((resolve, reject) => {
    const worker = new Worker(__filename, { workerData: { wrapperPart: part } })
    let completed = false
    worker.once('message', name => { completed = name === part })
    worker.once('error', reject)
    worker.once('exit', code => code === 0 && completed ? resolve() : reject(Error(part + ' wrapper checks did not finish successfully (exit ' + code + ')')))
  })))
  for (const result of results) if (result.status === 'rejected') throw result.reason
  return true
}

module.exports = (async () => {
  try {
    if (workerData?.wrapperPart) {
      const fixtures = path.join(work, 'fixtures')
      fs.mkdirSync(path.join(fixtures, 'synthetic'), { recursive: true })
      assert(await endToEnd(fixtures, workerData.wrapperPart))
      parentPort.postMessage(workerData.wrapperPart)
      console.log('Wrapper browser checks passed', workerData.wrapperPart)
      return
    }
    let run = await wrap([...base, '--driver', passing], { MW_QA_MAX_STEPS: '12', MW_QA_RUN_MS: '120000' })
    assert.equal(run.code, 0)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'pass', reason: 'Details opened after the click' })
    const launched = readLog('preview'), driven = readLog('passing')
    assert.deepEqual(Object.keys(launched.env).sort(), ['HOME', 'MW_REVISION', 'MW_SCENARIO_TREE', 'PATH'])
    assert.equal(launched.env.MW_SCENARIO_TREE, path.join(run.dir, 'tree'))
    assert.equal(launched.env.MW_REVISION, 'abc123')
    assert.equal(driven.env.MW_QA_VIDEO, '1')
    assert.equal(driven.env.MW_ID, '7')
    assert.equal(driven.env.MW_REQUIRED_ASSERTS, '[]')
    // The project's step and time limits reach the driver. The preview never sees them.
    assert.equal(driven.env.MW_QA_MAX_STEPS, '12')
    assert.equal(driven.env.MW_QA_RUN_MS, '120000')
    for (const key of ['SECRET_TOKEN', 'MW_SCENARIO_TREE', 'MW_QA_RESULT', 'MW_BASE', 'TMPDIR']) assert(!(key in driven.env), key)
    assert.match(driven.argv[0], /^http:\/\/127\.0\.0\.1:\d+\/help$/)
    assert.equal(driven.argv[1], model)
    await gone([...launched.pids, driven.pid])
    await cleaned(run.dir)

    // The Test Runner's own revision never reaches the run. The preview, the driver's observation and the result
    // all bind to the assigned MW_REVISION, even when the test process carries another candidate's revision.
    const ambient = process.env.MW_REVISION
    process.env.MW_REVISION = '4b7de2648cd4036630978e06d151488ead591388'
    try {
      run = await wrap([...base, '--driver', passing])
    } finally {
      if (ambient === undefined) delete process.env.MW_REVISION
      else process.env.MW_REVISION = ambient
    }
    assert.equal(run.code, 0)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'pass', reason: 'Details opened after the click' })
    assert.equal(readLog('preview').env.MW_REVISION, 'abc123', 'the preview serves the assigned revision')
    assert.equal(fs.readFileSync(path.join(run.dir, 'observed'), 'utf8'), 'abc123', 'the driver observed the assigned revision')
    await gone(readLog('preview').pids)
    await cleaned(run.dir)

    for (const [name, file, verdict, reason] of [
      ['missing video', noVideo, 'blocked', /video/],
      ['model error', modelError, 'blocked', /^Model unavailable$/],
      ['defect', failing, 'fail', /clipped/],
      ['stale revision', stale, 'blocked', /revision/],
      ['driver crash', crash, 'blocked', /driver failed/],
      ['invalid tenth screenshot', many, 'blocked', /10\.png is invalid/],
    ]) {
      run = await wrap([...base, '--driver', file])
      assert.equal(run.code, 0, name)
      assert.equal(run.result?.revision, 'abc123', name)
      assert.equal(run.result.verdict, verdict, name)
      assert.match(run.result.reason, reason, name)
      await gone(readLog('preview').pids)
      await cleaned(run.dir)
    }

    // An engine that sets no limits leaves them unset, so the driver keeps its eight-step default.
    run = await wrap([...base, '--driver', passing])
    assert.equal(run.result.verdict, 'pass')
    assert(!('MW_QA_MAX_STEPS' in readLog('passing').env) && !('MW_QA_RUN_MS' in readLog('passing').env))
    // A UI change's design principle reaches the driver; a run without it sets nothing.
    const principle = 'Browser QA brief: judge the interface against the eight Presidential UX rules'
    run = await wrap([...base, '--driver', passing], { MW_DESIGN_PRINCIPLE: principle })
    assert.equal(run.result.verdict, 'pass')
    assert.equal(readLog('passing').env.MW_DESIGN_PRINCIPLE, principle)
    assert(!('MW_DESIGN_PRINCIPLE' in readLog('preview').env), 'the preview never sees the principle')
    await gone(readLog('preview').pids)
    await cleaned(run.dir)
    run = await wrap([...base, '--driver', passing])
    assert.equal(run.result.verdict, 'pass')
    assert(!('MW_DESIGN_PRINCIPLE' in readLog('passing').env))
    await gone(readLog('preview').pids)

    // The operator's expected copy digest reaches the driver as MW_QA_COPY, and --no-requests as
    // MW_QA_NO_REQUESTS. Only the digest crosses; an invalid, empty or misplaced --copy blocks before
    // any preview or browser session.
    const expect = crypto.createHash('sha256').update('Synthetic copy value 7').digest('hex')
    run = await wrap([...base, '--driver', passing, '--copy', expect, '--no-requests'])
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.equal(readLog('passing').env.MW_QA_COPY, expect)
    assert.equal(readLog('passing').env.MW_QA_NO_REQUESTS, '1')
    await gone(readLog('preview').pids)
    await cleaned(run.dir)
    run = await wrap([...base, '--driver', passing])
    assert.equal(run.result.verdict, 'pass')
    assert(!('MW_QA_COPY' in readLog('passing').env) && !('MW_QA_NO_REQUESTS' in readLog('passing').env))
    await gone(readLog('preview').pids)
    // The trusted clipboard mode reaches the driver as MW_QA_CLIPBOARD; an invalid mode blocks first.
    run = await wrap([...base, '--driver', passing, '--clipboard', 'unavailable'])
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.equal(readLog('passing').env.MW_QA_CLIPBOARD, 'unavailable')
    await gone(readLog('preview').pids)
    fs.rmSync(logOf('passing'), { force: true })
    fs.rmSync(logOf('preview'), { force: true })
    run = await wrap([...base, '--driver', passing, '--clipboard', 'granted'])
    assert.equal(run.result.verdict, 'blocked')
    assert.match(run.result.reason, /--clipboard needs the mode unavailable/)
    assert(!fs.existsSync(logOf('passing')) && !fs.existsSync(logOf('preview')))
    for (const [name, args, reason] of [
      ['invalid copy digest', [...base, '--driver', passing, '--copy', 'nope'], /--copy needs a SHA-256 digest/],
      ['empty copy digest', [...base, '--driver', passing, '--copy', ''], /--copy needs a SHA-256 digest/],
    ]) {
      fs.rmSync(logOf('passing'), { force: true })
      fs.rmSync(logOf('preview'), { force: true })
      run = await wrap(args)
      assert.equal(run.result.verdict, 'blocked', name)
      assert.match(run.result.reason, reason, name)
      assert(!fs.existsSync(logOf('passing')) && !fs.existsSync(logOf('preview')), `${name}: nothing started`)
    }
    // Evidence from the driver is only valid bound to the assigned revision: an empty or mismatched
    // revision, or a match status outside the bounded set, blocks instead of passing through.
    const evidenceDriver = (name, evidence) => driver(name, `shot(1); shot(2); video(); observe(revision)
console.log(JSON.stringify({ verdict: 'pass', reason: 'Fine', evidence: ${JSON.stringify(evidence)} })); process.exitCode = 0`)
    const soundViews = { desktop: { actions: 1, writes: 1, api: 1, fallback: 0, denied: 0, matched: 1, wrong: 0, served: 1, write: 0, external: 0, externalWrite: 0 } }
    run = await wrap([...base, '--driver', evidenceDriver('wrong-rev-evidence', { revision: 'other', viewport: 'desktop', actions: 1,
      copy: { writes: 1, api: 1, fallback: 0, denied: 0, bytes: 3, match: 'matched' },
      requests: { served: 1, write: 0, external: 0, externalWrite: 0, blocked: 0 }, views: soundViews })])
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'The interactive QA evidence names another revision')
    await gone(readLog('preview').pids)
    run = await wrap([...base, '--driver', evidenceDriver('empty-rev-evidence', { revision: '', viewport: 'desktop', actions: 1,
      copy: { writes: 0, api: 0, fallback: 0, denied: 0, bytes: 0, match: 'none' },
      requests: { served: 0, write: 0, external: 0, externalWrite: 0, blocked: 0 } })])
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'The interactive QA evidence names another revision')
    await gone(readLog('preview').pids)
    run = await wrap([...base, '--driver', evidenceDriver('bad-match-evidence', { revision: 'abc123', viewport: 'desktop', actions: 1,
      copy: { writes: 1, api: 1, fallback: 0, denied: 0, bytes: 3, match: 'sha256:ff' },
      requests: { served: 1, write: 0, external: 0, externalWrite: 0, blocked: 0 } })])
    assert.equal(run.result.verdict, 'blocked')
    assert.equal(run.result.reason, 'The interactive QA evidence carries an invalid match status')
    await gone(readLog('preview').pids)
    // Sound, revision-bound evidence passes with the bounded fields, saturated counts and views kept.
    run = await wrap([...base, '--driver', evidenceDriver('ok-evidence', { revision: 'abc123', viewport: 'desktop', actions: 2,
      copy: { writes: 2, api: 1, fallback: 1, denied: 0, bytes: 5000, match: 'matched' },
      requests: { served: 3, write: 1, external: 1, externalWrite: 1, blocked: 1 }, views: soundViews })])
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.deepEqual(Object.keys(run.result.evidence).sort(), ['actions', 'copy', 'requests', 'revision', 'viewport', 'views'])
    assert.equal(run.result.evidence.copy.bytes, 999)
    assert.deepEqual(run.result.evidence.views, soundViews)
    await gone(readLog('preview').pids)
    await cleaned(run.dir)
    const withCopy = checkScenarios({ version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/', copy: expect, noRequests: true } } })
    assert.equal(withCopy.scenarios.x.copy, expect)
    assert.equal(withCopy.scenarios.x.noRequests, true)
    for (const bad of ['nope', expect.toUpperCase(), expect.slice(1), '']) {
      assert.throws(() => checkScenarios({ version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/', copy: bad } } }), Error, bad)
    }
    for (const bad of [false, 'yes', 1]) {
      assert.throws(() => checkScenarios({ version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/', noRequests: bad } } }), Error, String(bad))
    }
    for (const bad of ['granted', true, 1]) {
      assert.throws(() => checkScenarios({ version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/', clipboard: bad } } }), Error, String(bad))
    }
    const withMode = checkScenarios({ version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/', clipboard: 'unavailable' } } })
    assert.equal(withMode.scenarios.x.clipboard, 'unavailable')

    const marker = path.join(work, 'candidate-ran')
    const inTree = tree => {
      const file = path.join(tree, 'start-preview')
      fs.writeFileSync(file, `#!/bin/sh\ntouch '${marker}'\n`, { mode: 0o755 })
      return ['--launcher', file, '--model', model, '--driver', passing]
    }
    for (const [name, args, reason] of [
      // Launch failures are configuration a person must fix: they hold as ordinary blocked
      // verdicts with their own reason, never as a retryable environment fault.
      ['non-loopback origin', ['--launcher', remote, '--model', model, '--driver', passing], /loopback/],
      // A preview that never announces an origin holds for human attention too.
      ['silent launcher', ['--launcher', silent, '--model', model, '--start-seconds', '1', '--driver', passing], /in time/],
      // The untouched preview-serve template exits 78 with no fixture selected: a serve step a
      // person must add is missing setup, not a retryable environment fault.
      ['template launcher', ['--launcher', refuser, '--model', model, '--driver', passing], /Setup missing: the preview launcher reported missing setup/],
      ['launcher in the checkout', inTree, /outside the candidate checkout/],
      ['relative launcher', ['--launcher', 'start-preview', '--model', model, '--driver', passing], /absolute/],
    ]) {
      fs.rmSync(logOf('passing'), { force: true })
      run = await wrap(args)
      assert.equal(run.code, 0, name)
      assert.equal(run.result.verdict, 'blocked', name)
      assert.match(run.result.reason, reason, name)
      if (/Environment fault/.test(reason)) assert.equal(run.result.environment, true, name)
      assert(!fs.existsSync(logOf('passing')), `${name}: the driver never ran`)
    }
    assert(!fs.existsSync(marker), 'candidate files are never executed')
    await gone([...readLog('remote').pids, ...readLog('silent').pids])

    // Scenarios are chosen from explicit metadata: a work link, then the first listed feature whose
    // paths changed, then the operator's title keywords, then the default. Never a list of work items.
    const examples = path.join(__dirname, '../scripts/qa-scenarios')
    const exampleFile = path.join(examples, 'mainworks.json'), sampleFile = path.join(examples, 'fixtures', 'mainworks-mixed', 'fixture.json')
    const { map: mainworks } = loadScenarios(exampleFile, path.join(examples, 'fixtures'), [])
    const pick = env => selectScenario(mainworks, { MW_TITLE: '[UX] Lead guide', ...env }).name
    // The shipped example ships no per-item list: the guide page is reached through the files the
    // candidate changes (guide.go, documents.go or product.js, which open /product/guide).
    assert.equal(mainworks.work && Object.keys(mainworks.work).length ? Object.keys(mainworks.work).length : 0, 0, 'the shipped example carries no per-item work list')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/guide.go' }), 'product-guide')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/documents.go' }), 'product-guide')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/product.js' }), 'product-guide')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/features.go' }), 'product-features')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/guide/page.html' }), 'guide')
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/agents.js' }), 'lead')
    // A change across several features takes the first listed feature.
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/help.js\nv3/internal/dashboard/product.js' }), 'product-guide')
    // Title keywords are the fallback when no changed path matches, and the unrelated candidate
    // without a default stays missing setup instead of inheriting another scenario.
    assert.equal(pick({ MW_ID: '9', MW_UX_PATHS: '', MW_TITLE: 'Rework the Project guide documents' }), 'product-guide')
    assert.throws(() => pick({ MW_ID: '9', MW_UX_PATHS: '' }), /Setup missing: no QA scenario/)
    assert.throws(() => pick({ MW_ID: '9', MW_UX_PATHS: 'README.md', MW_TITLE: 'Tune the fleet report' }), /Setup missing: no QA scenario/)
    // An unrelated candidate keeps its own scenario: gitops dispatch or merge changes and feature-list
    // changes never inherit the product-guide scenario, because the shipped example routes no
    // gitops or feature-list path to it and carries no per-item work list to flip them.
    assert.throws(() => pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/gitops/dispatch.go' }), /Setup missing: no QA scenario/)
    assert.throws(() => pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/gitops/merge.go' }), /Setup missing: no QA scenario/)
    assert.throws(() => pick({ MW_ID: '9', MW_UX_PATHS: 'v3/internal/ledger/features.go', MW_TITLE: 'Update the feature list' }), /Setup missing: no QA scenario/)
    // The delivery-queue scenarios select the busy fixtures by explicit links only, and the
    // fixtures pin the exact counts of the reproduced diagnostic: 4 validating and 59 waiting
    // with four busy lanes, 1 and 62 with one. The lanes, not MW_TEST_SLOTS,
    // produce the concurrent validations at this revision, so the fixtures record
    // diagnostic.concurrent_lanes and never present the slot capacity as the lane count.
    const queued = name => { const s = { ...mainworks.scenarios[name], name }
      return { scenario: s, dir: fixtureFor(mainworks, s, path.join(examples, 'fixtures')) } }
    for (const [name, file, chains] of [['delivery-queue', 'mainworks-queued', 4], ['delivery-queue-single', 'mainworks-queued-single', 1]]) {
      const { scenario, dir } = queued(name)
      assert.equal(scenario.fixture, file, name)
      assert.equal(scenario.path, '/factory?stage=queued', name)
      assert.equal(fs.existsSync(path.join(dir, 'fixture.json')), true, file + ' fixture is installed')
      const fixture = JSON.parse(fs.readFileSync(path.join(dir, 'fixture.json'), 'utf8'))
      const valid = fixture.work.filter(w => w.stage === 'validation').length
      assert.equal(fixture.work.length, 63, file + ' models the 63-change diagnostic')
      assert.equal(new Set(fixture.work.map(w => w.title)).size, 63, file + ' changes are distinct')
      assert.equal(fixture.work.filter(w => w.stage === 'queued').length, 63 - chains, file + ' waiting count')
      assert.equal(valid, chains, file + ' validating count')
      assert.equal(fixture.queue.length, 63 - chains, file + ' recorded queue reasons')
      assert(fixture.queue.every(q => q.reason === 'lane' && q.blocker_stage === 'validation'),
        file + ' records the lane hold the ledger reports in this state')
      assert.equal(fixture.diagnostic.changes, 63, file + ' diagnostic change count')
      assert.equal(fixture.diagnostic.concurrent_lanes, chains, file + ' concurrent lane count')
      assert.equal(fixture.diagnostic.loop_workers, 8, file + ' loop worker count')
      assert.equal(fixture.diagnostic.validating, chains, file + ' diagnostic validating count')
      assert.equal(fixture.diagnostic.queued_waiting, 63 - chains, file + ' diagnostic waiting count')
      assert.equal(typeof fixture.settings?.test_slots, 'number', file + ' records /api/settings as reported')
      assert.equal(fixture.generator, 'scripts/qa-scenarios/generate-queued.sh', file + ' names its generator')
      assert.match(fixture.revision, /^[0-9a-f]{40}$/, file + ' evidences the revision it was recorded on')
      assert(fixture.work.every(w => w.updated_at && Number.isInteger(w.epoch)), file + ' records the full work snapshot')
    }
    // The committed queued examples are historical samples: a commit cannot contain its own
    // hash, so the recorded revision is the revision the example was recorded on — valid
    // provenance, never the revision under test. Here each fixture is checked through the
    // same shared helper the browser check and the generator test use (shape, counts and
    // the exact recording ID, expected = the fixture's own recorded revision), plus that the
    // two committed examples share one recording revision. The exact candidate identity is
    // asserted against FRESH output by tests/qa-scenarios-generate.cjs, which runs the
    // generator on this checkout with MW_REVISION and rejects any other valid 40-hex SHA.
    // For browser QA of an assigned candidate, generate fresh fixtures and render those.
    const { assertFixture } = require('./qa-scenarios-queued.cjs')
    const committedRevisions = ['mainworks-queued', 'mainworks-queued-single'].map((name, i) => {
      const fixture = JSON.parse(fs.readFileSync(path.join(examples, 'fixtures', name, 'fixture.json'), 'utf8'))
      const chains = i === 0 ? 4 : 1
      assertFixture(fixture, chains, fixture.revision, name + ' (committed historical example)')
      const text = fs.readFileSync(path.join(examples, 'fixtures', name, 'fixture.json'), 'utf8')
      assert.doesNotMatch(text, /token|secret|passw|api[_-]?key|\bsk-|private key|bearer/i, name + ' no credentials')
      for (const address of text.match(/[\w.+-]+@[\w.-]+/g) ?? []) assert.match(address, /\.invalid$/, name)
      return fixture.revision
    })
    assert.equal(new Set(committedRevisions).size, 1,
      'the committed queued examples share one recorded revision, got ' + committedRevisions.join(' vs '))
    const linked = checkScenarios({ ...JSON.parse(fs.readFileSync(exampleFile, 'utf8')), work: { 9: 'work-journeys' } })
    assert.deepEqual(selectScenario(linked, { MW_ID: '9', MW_UX_PATHS: 'v3/internal/dashboard/product.js' }),
      { name: 'work-journeys', fixture: 'mainworks-mixed', path: '/factory#work', source: 'work 9',
        asserts: [{ flow: 'work-journeys', suite: 'v3/tests/factory.cjs', assertion: 'fleet-delay-loading-state' }] })
    const one = { version: 1, fixtures: ['a'], scenarios: { x: { fixture: 'a', path: '/' } } }
    for (const bad of [{ ...one, version: 2 }, { ...one, scenarios: { x: { fixture: 'a', path: 'https://203.0.113.5/' } } },
      { ...one, features: [{ id: 'f', paths: ['../web'], scenario: 'x' }] }, { ...one, work: { 3: 'y' } }, { ...one, default: 'y' },
      { ...one, titles: [{ scenario: 'y', keywords: ['ab'] }] }, { ...one, titles: [{ scenario: 'x' }] },
      { ...one, titles: [{ scenario: 'x', keywords: [] }] }, { ...one, titles: [{ scenario: 'x', keywords: ['a', 'a'] }] },
      { ...one, titles: 'x' }]) {
      assert.throws(() => checkScenarios(bad), Error, JSON.stringify(bad))
    }
    assert.deepEqual(checkScenarios({ ...one, titles: [{ scenario: 'x', keywords: ['Alpha', 'beta-x'] }] }).titles,
      [{ scenario: 'x', keywords: ['alpha', 'beta-x'] }])
    assert.deepEqual(selectScenario(checkScenarios({ ...one, titles: [{ scenario: 'x', keywords: ['spare'] }] }), { MW_ID: '9', MW_TITLE: 'Fit the spare part' }).source, 'title keywords')
    // asserts name exact journey, suite and assertion IDs. A suite alone, a repeat or an unsafe name is invalid.
    const outage = { flow: 'inbox-translate', suite: 'inbox-translate.spec.ts', assertion: 'simulated-outage' }
    assert.deepEqual(checkScenarios({ ...one, scenarios: { x: { fixture: 'a', path: '/', asserts: [outage] } } }).scenarios.x.asserts, [outage])
    assert.deepEqual(checkScenarios(one).scenarios.x.asserts, [])
    for (const asserts of [[{ flow: outage.flow, suite: outage.suite }], [outage, outage], [{ ...outage, assertion: '$(touch x)' }],
      [{ ...outage, flow: '../x' }], 'inbox-translate.spec.ts', [{ ...outage, assertion: 7 }]]) {
      assert.throws(() => checkScenarios({ ...one, scenarios: { x: { fixture: 'a', path: '/', asserts } } }), Error, JSON.stringify(asserts))
    }
    // The Coordinator's evidence passes only for this work item and revision, bounded and structured.
    const evidenceFile = path.join(work, 'evidence.json')
    const read = (body, env = {}) => {
      fs.writeFileSync(evidenceFile, typeof body === 'string' ? body : JSON.stringify(body))
      return readEvidence({ MW_ID: '7', MW_REVISION: 'abc123', MW_TEST_EVIDENCE: evidenceFile, ...env })
    }
    const proof = { status: 'passed', cases: 2, assertions: ['simulated-outage'] }
    const good = { status: 'matched', work: 7, revision: 'abc123', flows: { 'inbox-translate': { 'inbox-translate.spec.ts': proof } } }
    assert.deepEqual(read(good), good)
    assert.deepEqual(read({ status: 'stale', work: 7, revision: 'abc123', flows: good.flows }), { status: 'stale', work: 7, revision: 'abc123' })
    for (const [name, body, env] of [
      ['another work item', { ...good, work: 8 }],
      ['another revision', { ...good, revision: 'def456' }],
      ['another MW_ID', good, { MW_ID: '9' }],
      ['unsafe MW_ID', good, { MW_ID: '7 ' }],
      ['zero cases', { ...good, flows: { x: { unit: { ...proof, cases: 0 } } } }],
      ['skipped suite', { ...good, flows: { x: { unit: { ...proof, status: 'skipped' } } } }],
      ['unsafe assertion', { ...good, flows: { x: { unit: { ...proof, assertions: ['$(touch x)'] } } } }],
      ['unsafe journey', { ...good, flows: { 'not a flow': { unit: proof } } }],
      ['unknown status', { ...good, status: 'passed' }],
      ['not json', 'not json'],
      ['oversized', JSON.stringify({ ...good, padding: 'x'.repeat(70000) })],
    ]) {
      assert.deepEqual(read(body, env), { status: 'missing' }, name)
    }
    assert.deepEqual(readEvidence({ MW_ID: '7', MW_REVISION: 'abc123' }), { status: 'missing' }, 'no evidence')
    // The example holds only synthetic records: mixed features, journey work links, a guide and a Lead,
    // plus the recorded busy delivery queues of the reproduction.
    const queuedFiles = ['mainworks-queued', 'mainworks-queued-single']
      .map(name => path.join(examples, 'fixtures', name, 'fixture.json'))
    for (const file of [exampleFile, sampleFile, ...queuedFiles]) {
      const text = fs.readFileSync(file, 'utf8')
      // Report only the offending word, never the whole file, so a failure names its cause.
      const secret = text.match(/token|secret|passw|api[_-]?key|\bsk-|private key|bearer/i)
      assert(!secret, `${file} holds credential-like text: ${secret?.[0]}`)
      for (const address of text.match(/[\w.+-]+@[\w.-]+/g) ?? []) assert.match(address, /\.invalid$/, file)
    }
    const sample = JSON.parse(fs.readFileSync(sampleFile, 'utf8'))
    const journeys = new Set(sample.features.flatMap(feature => feature.journeys))
    assert(sample.features.some(f => f.journeys.length) && sample.features.some(f => !f.journeys.length), 'features are mixed')
    assert(sample.work.length && sample.work.every(item => item.journeys.every(j => journeys.has(j))), 'work links name fixture journeys')
    assert(sample.work.some(item => item.journeys.length), 'some work links a journey')
    assert(sample.guide?.synthetic === true && sample.lead?.synthetic === true, 'the guide and Lead are synthetic')

    const fixtures = path.join(work, 'fixtures'), scenarioFile = path.join(work, 'scenarios.json')
    fs.mkdirSync(path.join(fixtures, 'synthetic'), { recursive: true })
    const scenarioMap = links => fs.writeFileSync(scenarioFile, JSON.stringify({ version: 1, fixtures: ['synthetic', 'absent'],
      scenarios: { settings: { fixture: 'synthetic', path: '/settings' }, lead: { fixture: 'synthetic', path: '/lead' },
        missing: { fixture: 'absent', path: '/' }, stray: { fixture: 'unlisted', path: '/' } },
      work: links, features: [{ id: 'settings', paths: ['web/settings/'], scenario: 'settings' }] }))
    const scenarioArgs = (launcher = preview) => ['--launcher', launcher, '--model', model, '--driver', passing, '--scenarios', scenarioFile, '--fixtures', fixtures]
    scenarioMap({ 7: 'lead' })
    run = await wrap(scenarioArgs(), { MW_ID: '8', MW_UX_PATHS: 'api/invoice.go\nweb/settings/page.js', MW_GUIDANCE_DIR: path.join(work, 'guide') })
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    const seeded = readLog('preview')
    assert.deepEqual(Object.keys(seeded.env).sort(), ['HOME', 'MW_QA_FIXTURE', 'MW_QA_FIXTURE_DIR', 'MW_QA_SCENARIO', 'MW_REVISION', 'MW_SCENARIO_TREE', 'PATH'])
    assert.equal(seeded.env.MW_QA_SCENARIO, 'settings')
    assert.equal(seeded.env.MW_QA_FIXTURE, 'synthetic')
    assert.equal(seeded.env.MW_QA_FIXTURE_DIR, path.join(fixtures, 'synthetic'))
    assert.match(readLog('passing').argv[0], /^http:\/\/127\.0\.0\.1:\d+\/settings$/)
    assert.equal(readLog('passing').env.MW_QA_SCENARIO_NOTE, 'scenario settings chosen by feature settings; start page /settings')
    await gone(seeded.pids)
    run = await wrap(scenarioArgs(), { MW_UX_PATHS: 'web/settings/page.js' })
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.equal(readLog('preview').env.MW_QA_SCENARIO, 'lead')
    assert.equal(readLog('passing').env.MW_QA_SCENARIO_NOTE, 'scenario lead chosen by work 7; start page /lead')
    assert.match(readLog('passing').argv[0], /\/lead$/)
    assert(!('MW_QA_HOLDS' in readLog('passing').env), 'a scenario without holds sends none to the driver')
    await gone(readLog('preview').pids)
    // Loading holds travel from the scenario to the driver exactly as configured, so a script-only hold stays script-only.
    const holdFile = path.join(work, 'hold-scenarios.json'), scriptOnly = { script: ['/app.js'], widths: [390, 1440], visible: '#loading', hidden: '#data' }
    fs.writeFileSync(holdFile, JSON.stringify({ version: 1, fixtures: ['synthetic'], default: 'held',
      scenarios: { held: { fixture: 'synthetic', path: '/settings', holds: scriptOnly } } }))
    run = await wrap(['--launcher', preview, '--model', model, '--driver', passing, '--scenarios', holdFile, '--fixtures', fixtures])
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.deepEqual(JSON.parse(readLog('passing').env.MW_QA_HOLDS), scriptOnly)
    await gone(readLog('preview').pids)

    // A scenario's copy digest and noRequests gate are forwarded like --copy and --no-requests;
    // combining --copy with --scenarios is refused.
    fs.writeFileSync(scenarioFile, JSON.stringify({ version: 1, fixtures: ['synthetic'],
      scenarios: { copying: { fixture: 'synthetic', path: '/settings', copy: expect, noRequests: true, clipboard: 'unavailable' } }, work: { 7: 'copying' } }))
    fs.rmSync(logOf('passing'), { force: true })
    run = await wrap(scenarioArgs())
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.equal(readLog('passing').env.MW_QA_COPY, expect)
    assert.equal(readLog('passing').env.MW_QA_NO_REQUESTS, '1')
    assert.equal(readLog('passing').env.MW_QA_CLIPBOARD, 'unavailable')
    await gone(readLog('preview').pids)
    await cleaned(run.dir)
    fs.rmSync(logOf('passing'), { force: true })
    fs.rmSync(logOf('preview'), { force: true })
    run = await wrap([...scenarioArgs(), '--copy', expect])
    assert.equal(run.result.verdict, 'blocked')
    assert.match(run.result.reason, /--copy cannot be combined/)
    assert(!fs.existsSync(logOf('passing')) && !fs.existsSync(logOf('preview')))
    scenarioMap({ 7: 'lead' })

    // Missing setup and unknown fixtures are blocked before any preview or browser session starts.
    for (const [name, links, env, args, reason] of [
      ['missing fixture', { 7: 'missing' }, {}, scenarioArgs(), /^Setup missing: fixture absent is not installed/],
      ['unknown fixture', { 7: 'stray' }, {}, scenarioArgs(), /^Unknown fixture unlisted/],
      ['no scenario', {}, { MW_ID: '9', MW_UX_PATHS: 'README.md' }, scenarioArgs(), /^Setup missing: no QA scenario for work 9/],
      ['fixtures only', {}, {}, ['--launcher', preview, '--model', model, '--driver', passing, '--fixtures', fixtures], /together/],
      ['start path with scenarios', { 7: 'lead' }, {}, [...scenarioArgs(), '--path', '/help'], /--path cannot be combined/],
      ['missing fixtures directory', { 7: 'lead' }, {}, [...scenarioArgs().slice(0, -1), path.join(work, 'no-fixtures')], /^Setup missing: the fixtures directory does not exist/],
    ]) {
      scenarioMap(links)
      for (const file of ['preview', 'passing']) fs.rmSync(logOf(file), { force: true })
      run = await wrap(args, env)
      assert.equal(run.code, 0, name)
      assert.equal(run.result.verdict, 'blocked', name)
      assert.match(run.result.reason, reason, name)
      assert(!fs.existsSync(logOf('preview')) && !fs.existsSync(logOf('passing')), `${name}: nothing started`)
    }
    fs.writeFileSync(scenarioFile, 'not json')
    run = await wrap(scenarioArgs())
    assert.match(run.result.reason, /^Setup missing: the scenario file is invalid: it is not JSON/)
    scenarioMap({ 7: 'lead' })
    fs.rmSync(logOf('passing'), { force: true })
    run = await wrap(scenarioArgs(refuser))
    assert.equal(run.result.verdict, 'blocked')
    assert.match(run.result.reason, /^Setup missing: the preview launcher does not provide fixture synthetic$/)
    assert(!fs.existsSync(logOf('passing')), 'no browser session after a launcher refusal')

    // Trusted rendered-state expectations: a visible element, optional literal text and a minimum count, from the
    // operator's scenario file only.
    assert.deepEqual(checkExpect({ selector: 'main h1', text: 'Settings' }, 'x'), { selector: 'main h1', text: 'Settings' })
    assert.deepEqual(checkExpect({ selector: '#hot button.not-hot:not([disabled])', min: 2 }, 'x'), { selector: '#hot button.not-hot:not([disabled])', min: 2 })
    for (const good of ['section > p.summary', 'a[href="/x"]', 'h1, h2', 'ul li:nth-child(2)', '[data-lead-roster]']) {
      assert.deepEqual(checkExpect({ selector: good }, 'x'), { selector: good }, good)
    }
    for (const bad of [null, {}, { selector: '' }, { selector: ' h1' }, { selector: '<script>' }, { selector: 'h1..' }, { selector: 'h1 {' },
      { selector: '[unclosed' }, { selector: 'h1 >' }, { selector: 'h1', text: '' }, { selector: 'h1', text: 7 }, { selector: 'h1', text: '<b>' },
      { selector: 'h1', min: 0 }, { selector: 'h1', min: 1.5 }, { selector: 'h1', script: 'alert(1)' }, { selector: 'a'.repeat(257) }]) {
      assert.throws(() => checkExpect(bad, 'x'), Error, JSON.stringify(bad))
    }
    assert.deepEqual(checkScenarios({ ...one, scenarios: { x: { fixture: 'a', path: '/', expect: { selector: 'h1' } } } }).scenarios.x.expect, { selector: 'h1' })
    assert(!('expect' in checkScenarios(one).scenarios.x), 'a scenario without expect keeps its shape')
    assert.throws(() => checkScenarios({ ...one, scenarios: { x: { fixture: 'a', path: '/', expect: { selector: '}' } } } }), /expect selector/)
    // The shipped examples keep their scenarios unchanged, without expect. The Mainworks fixture configures a Lead and
    // holds runnable and held work and a reference report linked to its regression. The clinic example is a second,
    // unrelated app without a Lead.
    assert(Object.values(mainworks.scenarios).every(s => !('expect' in s)), 'the shipped scenarios keep their behaviour')
    assert(sample.lead && sample.work.some(item => item.held) && sample.work.some(item => !item.held && item.stage !== 'released'), 'runnable and held work')
    const report = sample.reports?.[0], regression = sample.work.find(item => item.id === report?.regression)
    assert(report?.synthetic === true && regression?.held === true && sample.work.some(item => item.id === regression.regressionOf), 'a reference report links a regression')
    const clinic = JSON.parse(fs.readFileSync(path.join(examples, 'clinic.json'), 'utf8'))
    const clinicSample = JSON.parse(fs.readFileSync(path.join(examples, 'fixtures', 'clinic-sample', 'fixture.json'), 'utf8'))
    assert(!('lead' in clinicSample), 'the clinic app has no Lead role')
    assert(clinic.scenarios.schedule?.fixture === 'clinic-sample' && clinic.fixtures.includes('clinic-sample'), 'the clinic schedule scenario uses its own fixture')
    assert(clinicSample.work.filter(item => !item.held && item.stage !== 'released').length >= 2, 'the clinic fixture holds two runnable items')

    // With expect the wrapper preflights the state before the session, which checks it again and still needs its own verdict.
    const expectFile = path.join(work, 'expect-scenarios.json')
    const expectArgs = extra => ['--launcher', preview, '--model', model, '--driver', expecting, '--scenarios', expectFile, '--fixtures', fixtures, ...extra]
    const expectRun = async (map, env = {}, extra = []) => {
      fs.writeFileSync(expectFile, JSON.stringify(map))
      fs.rmSync(logOf('expecting'), { force: true })
      const result = await wrap(expectArgs(extra), env)
      const runs = readLog('expecting')
      await gone([...readLog('preview').pids, ...runs.map(r => r.pid)])
      return { ...result, runs }
    }
    const leadMap = selector => ({ version: 1, fixtures: ['synthetic'], default: 'lead',
      scenarios: { lead: { fixture: 'synthetic', path: '/lead', ...(selector ? { expect: { selector } } : {}) } } })
    run = await expectRun(leadMap('#ready'))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'pass', reason: 'A fresh verdict from the session' })
    assert.deepEqual(run.runs.map(r => [r.flag, r.expect]), [['--expect', { selector: '#ready' }], ['--expect-session', { selector: '#ready' }]])
    run = await expectRun(leadMap(null))
    assert.equal(run.result.verdict, 'pass', 'a scenario without expect runs as before')
    assert.deepEqual(run.runs.map(r => r.flag), [null])
    for (const [name, selector, extra, reason] of [
      ['missing element', '#missing', [], 'Setup missing: fixture for scenario lead did not show the expected element'],
      ['unrecognized wording', '#unsafe', [], 'Setup missing: fixture for scenario lead did not render its expected state'],
      ['preflight timeout', '#hang', ['--preflight-seconds', '1'], 'Setup missing: scenario lead did not render its expected state in time on the preview'],
    ]) {
      run = await expectRun(leadMap(selector), {}, extra)
      assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason, setup: true }, name)
      assert.deepEqual(run.runs.map(r => r.flag), ['--expect'], `${name}: no session after a failed preflight`)
      assert.deepEqual(run.files, [], `${name}: no evidence`)
      assert.doesNotMatch(run.out, /Acme/, `${name}: page content never reaches the result`)
    }
    run = await expectRun(leadMap('#session'))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'Setup missing: fixture for scenario lead redirected the scenario start path', setup: true })
    assert.deepEqual(run.runs.map(r => r.flag), ['--expect', '--expect-session'])
    // A wrong revision is no fixture fault and keeps its own reason.
    run = await expectRun(leadMap('#stale'))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'Wrong version' })
    // The second app's shipped scenario file takes the same expectations unchanged.
    fs.mkdirSync(path.join(fixtures, 'clinic-sample'), { recursive: true })
    run = await expectRun({ ...clinic, scenarios: { ...clinic.scenarios, schedule: { ...clinic.scenarios.schedule, expect: { selector: '#missing' } } } },
      { MW_UX_PATHS: 'web/schedule/week.tsx' })
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'Setup missing: fixture for scenario schedule did not show the expected element', setup: true })

    // An unloadable page is an environment fault, not a QA block: the wrapper probes the scenario's
    // declared unavailable state before any model session, reports the fixed reason and never holds.
    // The Validator retries such an attempt without charging the item.
    const envMap = (start, fault, extra = {}) => ({ version: 1, fixtures: ['synthetic'],
      scenarios: { guide: { fixture: 'synthetic', path: start, unavailable: { selector: fault }, ...extra } },
      features: [{ id: 'guide', paths: ['v3/internal/dashboard/guide.go'], scenario: 'guide' }] })
    const envEnv = { MW_UX_PATHS: 'v3/internal/dashboard/guide.go' }
    // A guide-page candidate routed by the very feature whose paths changed gets the same
    // retryable environment fault: the wrapper cannot charge the item for a preview fault,
    // because it cannot know which candidate broke the page — the environment is retried free.
    run = await expectRun(envMap('/fault', 'p.warn'), envEnv)
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', environment: true,
      reason: 'Environment fault: scenario guide start page did not load on the preview' })
    assert.deepEqual(run.runs.map(r => r.flag), ['--expect'], 'the fault probe starts no session')
    assert.deepEqual(run.files, [], 'the fault probe records no evidence')
    assert.doesNotMatch(run.out, /Guide unavailable/, 'page content never reaches the result')
    // The same fault for a candidate routed by title keywords, which did not touch the files
    // that render the page: identical retryable environment fault.
    const titleMap = start => ({ ...envMap(start, 'p.warn'),
      titles: [{ scenario: 'guide', keywords: ['guide'] }] })
    run = await expectRun(titleMap('/fault'), { MW_UX_PATHS: 'README.md', MW_TITLE: 'Rework the guide layout' })
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', environment: true,
      reason: 'Environment fault: scenario guide start page did not load on the preview' })
    assert.deepEqual(run.runs.map(r => r.flag), ['--expect'], 'the environment probe starts no session')
    assert.deepEqual(run.files, [], 'the environment probe records no evidence')
    assert.doesNotMatch(run.out, /Guide unavailable/, 'page content never reaches the result')
    // A healthy preview keeps its scenario: the fault state is absent, so the session runs as before.
    run = await expectRun(envMap('/settings', '#absent'), envEnv)
    assert.equal(run.result.verdict, 'pass', run.result.reason)
    assert.deepEqual(run.runs.map(r => r.flag), ['--expect', null], 'a probe that finds no fault is followed by the session')
    // A probe that runs out of time is the environment fault for every candidate: a hung or slow
    // preview is the operator's environment, never a defect of the candidate, so even a
    // feature-routed candidate that changed the rendering files is retried without charging it.
    run = await expectRun(envMap('/settings', '#hang'), envEnv, ['--preflight-seconds', '1'])
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', environment: true,
      reason: 'Environment fault: scenario guide start page did not load on the preview' })
    assert.deepEqual(run.runs.map(r => r.flag), ['--expect'], 'a timed-out probe starts no session')
    // The same timeout for a candidate that did not change those files is the preview's fault too.
    run = await expectRun(titleMap('/settings'), { MW_UX_PATHS: 'README.md', MW_TITLE: 'Rework the guide layout' }, ['--preflight-seconds', '1'])
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', environment: true,
      reason: 'Environment fault: scenario guide start page did not load on the preview' })
    // A probe answered with the driver's own blocked reason — a wrong served revision here — keeps
    // that reason and its ordinary hold instead of becoming the retryable environment fault.
    run = await wrap(['--launcher', preview, '--model', model, '--driver', expecting, '--path', '/stale'])
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'Wrong version' })
    assert.equal(run.result.environment, undefined, 'a driver block is no environment fault')
    // A --path wrapper whose start page changes its route or hash keeps its documented behaviour:
    // the driver's redirect verdict is kept as an ordinary block, never looped as environment faults.
    run = await wrap(['--launcher', preview, '--model', model, '--driver', expecting, '--path', '/redirect'])
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'redirected the scenario start path' })
    assert.equal(run.result.environment, undefined, 'a start-path redirect is no environment fault')
    await gone(readLog('preview').pids)
    // With a healthy expectation too, the fault probe separates an unloadable page from missing fixture data.
    const bothMap = (start, fault) => ({ version: 1, fixtures: ['synthetic'], default: 'lead',
      scenarios: { lead: { fixture: 'synthetic', path: start, expect: { selector: '#ready' }, unavailable: { selector: fault } } } })
    run = await expectRun(bothMap('/fault', 'p.warn'))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', environment: true,
      reason: 'Environment fault: scenario lead start page did not load on the preview' })
    run = await expectRun(bothMap('/settings', '#absent'))
    assert.deepEqual(run.result, { revision: 'abc123', verdict: 'blocked', reason: 'Setup missing: fixture for scenario lead did not show the expected element', setup: true })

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

    const real = await browserCases(fixtures)
    console.log(`Interactive QA wrapper passed success, missing video, model error, defect, stale revision, crash, launcher, scenario, missing setup, SIGTERM, SIGKILL and cleanup checks${real ? ' and a real browser run' : ''}`)
  } finally {
    fs.rmSync(work, { recursive: true, force: true })
  }
})().catch(error => {
  console.error(error)
  process.exitCode = 1
})
