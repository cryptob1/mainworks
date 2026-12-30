// Renders the recorded delivery-queue fixtures on the real dashboard with system Chromium:
//   CHROMIUM=/usr/bin/chromium NODE_PATH=/work/node_modules node v3/tests/qa-scenarios-queued.cjs
// The fixture directories under scripts/qa-scenarios/fixtures hold the state that the running
// Coordinator itself reported in the reproduction by generate-queued.sh (disposable Git and
// PostgreSQL, real mw CLI, eight-worker loop, sentinel-held QA stage). The temporary preview
// serves that recorded state with fresh leases, the way a trusted launcher seeds a disposable
// ledger. Backend evidence and visual assertions stay separate: the counts and the queue
// reasons come from the recorded /api/state output, and the browser assertions only check
// that the dashboard renders those counts, the lane explanations, Settings and no overflow at
// desktop and phone widths. The delivery dial folds queued and verifying items into the
// Testing station, so the waiting counts are read from the testing station's split and its
// dial label, and #job names the oldest waiting test instead of a queue count. The lane hold
// the ledger records carries the lane capacity it observed, so the expected #queue-why and
// item note are derived from each fixture's own recorded queue entry, including its
// test_lanes phrase when present. Settings is the authority on the per-host slot capacity;
// it does not name the chain count that produced the recorded queue, and this check never
// claims it does. The /factory?stage=queued route is the legacy deep link that folds into the
// same testing filter. Network isolation is enforced at the outer sandbox boundary, not here:
// this process talks only to 127.0.0.1 and renders recorded state; the reproducible run of
// generate-queued.sh under an unsharing sandbox is what proves the offline isolation. The
// browser is launched without the Playwright seatbelt because the container kernel cannot
// create the sandbox namespaces; the outer boundary is what isolates the run. This is a
// fixture check, never a substitute for approving real work.
'use strict'
const assert = require('node:assert/strict')
const http = require('node:http')
const fs = require('node:fs')
const path = require('node:path')

const root = path.join(__dirname, '..')
const examples = path.join(root, 'scripts', 'qa-scenarios')
const dashboard = path.join(root, 'internal', 'dashboard')
const LEASE_MS = 15 * 60000

// A launcher that seeds a fresh preview from the recorded fixture. Running validation items
// get fresh leases that outlast the whole run so the busy state stays inspectable; the
// recorded work snapshot and queue reasons, including the lane hold with its blocker, are
// served unchanged.
function seed(fixtureDir) {
  const fixture = JSON.parse(fs.readFileSync(path.join(fixtureDir, 'fixture.json'), 'utf8'))
  const now = Date.now()
  const work = fixture.work.map(w => w.stage === 'validation'
    ? { ...w, expires: new Date(now + LEASE_MS).toISOString() }
    : { ...w })
  const state = () => ({ qa_enabled: false, paused: false, work, events: [], queue: fixture.queue })
  return { fixture, state }
}

// Temporary preview: dashboard assets from the candidate tree, APIs from the recorded state.
// It binds the loopback interface only and serves nothing else.
function serve(state, settings) {
  const files = {
    '/factory': ['factory.html', 'text/html'],
    '/dispatch.js': ['dispatch.js', 'text/javascript'],
    '/dashboard.css': ['dashboard.css', 'text/css'],
    '/pager.js': ['pager.js', 'text/javascript'],
    '/theme.js': ['theme.js', 'text/javascript'],
    '/agents.js': ['agents.js', 'text/javascript'],
    '/help.js': ['help.js', 'text/javascript'],
  }
  let revision = ''
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://x')
    const file = files[url.pathname]
    if (file) {
      res.writeHead(200, { 'content-type': file[1] + '; charset=utf-8', 'cache-control': 'no-store' })
      return res.end(fs.readFileSync(path.join(dashboard, file[0])))
    }
    if (url.pathname === '/api/state') {
      res.writeHead(200, { 'content-type': 'application/json' })
      return res.end(JSON.stringify(state()))
    }
    if (url.pathname === '/api/version') {
      res.writeHead(200, { 'content-type': 'application/json' })
      return res.end(JSON.stringify({ revision }))
    }
    if (url.pathname === '/api/settings') {
      res.writeHead(200, { 'content-type': 'application/json' })
      return res.end(JSON.stringify(settings))
    }
    if (url.pathname === '/api/agents') {
      res.writeHead(200, { 'content-type': 'application/json' })
      return res.end(JSON.stringify({ agents: [], registry: false, health_readable: false }))
    }
    res.writeHead(404); res.end('not found')
  })
  server.setRevision = r => { revision = r }
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('preview did not start in time')), 5000)
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => { clearTimeout(timer); resolve(server) })
  })
}

// Stop the server and every socket, even when an assertion failed.
function stop(server) {
  return new Promise(resolve => {
    if (!server) return resolve()
    server.close(() => resolve())
    server.closeAllConnections()
    setTimeout(resolve, 2000).unref()
  })
}

// Shared fixture-shape check with the exact recording-ID assertion. expectedRevision is
// the exact 40-hex revision the fixture must record. For the freshly generated recordings
// the generator test passes MW_REVISION, so a stale or different recording — including any
// other valid 40-hex SHA — fails here. For the committed historical examples the wrapper
// test passes each fixture's own recorded revision, so provenance and shape are checked
// without demanding that a commit contain its own hash.
function assertFixture(fixture, chains, expectedRevision, name) {
  assert.equal(fixture.diagnostic.changes, 63, name + ' diagnostic change count')
  assert.equal(fixture.diagnostic.validating, chains, name + ' validating count')
  assert.equal(fixture.diagnostic.queued_waiting, 63 - chains, name + ' waiting count')
  assert.equal(fixture.diagnostic.concurrent_lanes, chains, name + ' concurrent lane count')
  assert.equal(fixture.diagnostic.loop_workers, 8, name + ' loop worker count')
  assert.equal(fixture.generator, 'scripts/qa-scenarios/generate-queued.sh', name + ' names its generator')
  assert.equal(fixture.work.length, 63, name + ' models the 63-change diagnostic')
  assert.equal(new Set(fixture.work.map(w => w.title)).size, 63, name + ' changes are distinct')
  assert.equal(fixture.work.filter(w => w.stage === 'validation').length, chains, name + ' validating stage')
  assert.equal(fixture.work.filter(w => w.stage === 'queued').length, 63 - chains, name + ' queued stage')
  assert.equal(fixture.queue.length, 63 - chains, name + ' recorded queue reasons')
  assert(fixture.queue.every(q => q.reason === 'lane' && q.blocker_stage === 'validation'),
    name + ' records the lane hold the ledger reports in this state')
  assert.equal(typeof fixture.settings?.test_slots, 'number', name + ' records /api/settings as reported')
  assert(fixture.work.every(w => w.updated_at && Number.isInteger(w.epoch)), name + ' records the full work snapshot')
  // The exact recording identity. This is the assertion that makes a stale recording fail:
  // the expected revision comes from the caller, never inferred from the fixture itself.
  assert.match(expectedRevision, /^[0-9a-f]{40}$/, name + ' expected revision is a 40-hex SHA')
  assert.equal(fixture.revision, expectedRevision,
    name + ' recorded revision ' + fixture.revision + ' must equal the expected ' + expectedRevision)
}

async function check(browser, fixtureDir, chains) {
  const { fixture, state } = seed(fixtureDir)
  const name = path.basename(fixtureDir)
  assertFixture(fixture, chains, fixture.revision, name)
  let server
  try {
    server = await serve(state, fixture.settings)
    assert.equal(server.address().address, '127.0.0.1', name + ': the preview binds loopback only')
    server.setRevision(fixture.revision)
    const origin = 'http://127.0.0.1:' + server.address().port
    const valid = chains
    const queued = 63 - chains
    // The lane hold the ledger recorded in this state, including the lane
    // capacity it observed. The expected explanations derive from it.
    const lane = fixture.queue[0]
    const blocker = lane.blocker
    const blockerStage = lane.blocker_stage
    const blockerLabel = blockerStage === 'verifying' ? 'Testing'
      : blockerStage.charAt(0).toUpperCase() + blockerStage.slice(1)
    const lanesPhrase = lane.test_lanes
      ? lane.lanes_busy + ' of ' + lane.test_lanes + ' test lanes in use. '
      : ''
    const expectedWhy = lanesPhrase + queued + ' waiting on earlier work, including #' +
      blocker + ' · ' + blockerLabel + '.'
    const firstQueued = fixture.work.find(w => w.stage === 'queued').id
    // Every recorded reason is the lane hold the ledger reports in this state.
    assert.equal(fixture.queue.length, queued)
    for (const q of fixture.queue) {
      assert.equal(q.reason, 'lane', name + ': reason')
      assert.equal(q.blocker, blocker, name + ': blocker')
      assert.equal(q.blocker_stage, blockerStage, name + ': blocker stage')
    }
    for (const [view, viewport] of [['desktop', { width: 1280, height: 800 }], ['phone', { width: 390, height: 844 }]]) {
      const context = await browser.newContext({ viewport, serviceWorkers: 'block' })
      try {
        const page = await context.newPage()
        page.setDefaultTimeout(10000)
        await page.goto(origin + '/factory?stage=queued', { waitUntil: 'domcontentloaded' })
        // Actual waiting and active counts, rendered from the recorded state. Queued items
        // fold into the Testing station, so its split carries the waiting count.
        const testingSplit = page.locator('#flow .station[data-stage="testing"] .split')
        await testingSplit.filter({ hasText: queued + ' waiting' }).waitFor()
        assert.equal(await testingSplit.textContent(), queued + ' waiting')
        // #job names the unfinished total and the oldest waiting test, not a queue count.
        const job = await page.locator('#job').textContent()
        assert.ok(job.startsWith('63 unfinished · Oldest waiting test updated'),
          name + ' ' + view + ': #job summary, got: ' + job.slice(0, 80))
        assert.doesNotMatch(job, new RegExp((queued + 1) + ' waiting|[1-9]0 unfinished'))
        const validationSplit = await page.locator('#flow .station[data-stage="validation"] .split').textContent()
        assert.equal(validationSplit.trim(), valid + ' running')
        // Dial labels keep every component of the count, including zeros. The queued dial
        // stage is Testing, which folds queued and verifying items.
        assert.equal(
          await page.locator('#flow .station[data-stage="testing"] svg').getAttribute('aria-label'),
          'Testing, ' + queued + ' of 63 unfinished · 0 running · ' + queued + ' waiting')
        assert.equal(
          await page.locator('#flow .station[data-stage="validation"] svg').getAttribute('aria-label'),
          'Validation, ' + valid + ' of 63 unfinished · ' + valid + ' running · 0 waiting')
        // The queue explanation is the lane hold the ledger records in this state, derived
        // from the fixture's own recorded entry, capacity phrase included.
        const why = await page.locator('#queue-why').textContent()
        assert.equal(why.trim(), expectedWhy)
        assert.doesNotMatch(why, /ready for the next Test Runner|Eligible now/)
        // Open one waiting item: its note explains the lane hold and the retest rule.
        await page.goto(origin + '/factory?tab=work&work=' + firstQueued, { waitUntil: 'domcontentloaded' })
        await page.locator('#detail').filter({ hasText: 'Waiting for #' + blocker + ' · ' + blockerLabel + '.' }).waitFor()
        const detail = await page.locator('#detail').textContent()
        assert.match(detail, /If the earlier change fails, we retest on the latest main\./)
        if (lanesPhrase) assert.ok(detail.includes(lanesPhrase.trim()), name + ' ' + view + ': item note carries the lane capacity')
        // Settings reports the per-host slot capacity exactly as the Coordinator recorded it.
        // It is the capacity that was in effect, not the chain count that produced this queue.
        // The dashboard renders the number itself under the "Slots per host" definition term.
        const slots = fixture.settings.test_slots
        await page.goto(origin + '/factory?tab=settings', { waitUntil: 'domcontentloaded' })
        await page.locator('#limit-testslots').waitFor()
        const slotsText = (await page.locator('#limit-testslots').textContent()).trim()
        assert.equal(slotsText, String(slots), name + ' ' + view + ': Settings shows the recorded slot capacity')
        const slotsRow = await page.locator('dt', { hasText: 'Slots per host' }).textContent()
        assert.equal(slotsRow.trim(), 'Slots per host')
        // No horizontal overflow at this width.
        const overflow = await page.evaluate(() => document.scrollingElement.scrollWidth - document.scrollingElement.clientWidth)
        assert.ok(overflow <= 1, view + ': horizontal overflow of ' + overflow + 'px on Settings')
        // After Settings the queue still reads the same, from the testing station's split.
        await page.goto(origin + '/factory?stage=queued', { waitUntil: 'domcontentloaded' })
        await page.locator('#flow .station[data-stage="testing"] .split')
          .filter({ hasText: queued + ' waiting' }).waitFor()
        const flowOverflow = await page.evaluate(() => document.scrollingElement.scrollWidth - document.scrollingElement.clientWidth)
        assert.ok(flowOverflow <= 1, view + ': horizontal overflow of ' + flowOverflow + 'px on the delivery view')
        console.log('qa-scenarios-queued ' + name + ' ' + view + ': ' + valid + ' validating, ' + queued +
          ' waiting on the recorded lane hold, explanations and Settings ok, no overflow')
      } finally {
        await context.close()
      }
    }
  } finally {
    await stop(server)
  }
}

module.exports = { check, seed, serve, stop, assertFixture, main }

if (require.main !== module) return

main().catch(error => { console.error(error); process.exit(1) })
for (const name of ['SIGINT', 'SIGTERM']) process.on(name, () => process.exit(1))

// Standalone entry: select both recorded fixtures through the published example and render
// them. Exported so the metrics gate can run this suite on the chained require path, where
// require.main is not this module.
async function main() {
  const { loadScenarios, selectScenario, fixtureFor } = require(path.join(root, 'scripts', 'qa-interactive-wrapper.cjs'))
  const { map } = loadScenarios(path.join(examples, 'mainworks.json'), path.join(examples, 'fixtures'), [])
  const picks = { lanes: [], single: [] }
  for (const name of ['delivery-queue', 'delivery-queue-single']) {
    const scenario = { ...map.scenarios[name], name }
    assert.equal(scenario.path, '/factory?stage=queued')
    picks[name === 'delivery-queue' ? 'lanes' : 'single'].push(fixtureFor(map, scenario, path.join(examples, 'fixtures')))
  }
  // The wrapper selects the queued fixtures only by explicit scenario, work or feature links.
  assert.equal(selectScenario(map, { MW_ID: '1', MW_UX_PATHS: 'v3/internal/ledger/dispatch.go' }).name, 'delivery-queue')
  assert.throws(() => selectScenario(map, { MW_ID: '1', MW_UX_PATHS: '' }), /Setup missing/)
  const { chromium } = require('playwright')
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM, chromiumSandbox: false })
  try {
    await check(browser, picks.lanes[0], 4)
    await check(browser, picks.single[0], 1)
  } finally {
    await browser.close()
  }
  console.log('qa-scenarios-queued passed: both recorded delivery-queue fixtures render the busy lane hold at desktop and phone widths')
}
