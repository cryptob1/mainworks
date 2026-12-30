// Factory Delivery, the Work tab and the overview "Needs attention" panel
// show who owns a blocked browser QA hold, what the check could not verify,
// whether evidence exists and who acts next — publicly safe at mobile and
// desktop widths, in the current and the historical view. A hold-waiting
// decision names the factory operator as the next actor; an owner decision
// is only named as conditional on an explicit owner request. Operator
// commands and epoch guidance stay private.
// Self-contained: serves the dashboard files from internal/dashboard and
// mocks only /api/state and /api/fleet in the page. Run from /work with:
//   CHROMIUM=/usr/bin/chromium NODE_PATH=/work/node_modules node v3/tests/hold-explains.cjs
// It is also a receipted suites.json suite: run-suites.py executes it with
// only PATH and the MW_SUITE_* values, so it resolves Playwright from the
// checkout's node_modules and a system Chromium itself and reports one TAP
// case per observed step. Without a browser it fails; it never skips.
const { test } = require('node:test')
const { createServer } = require('node:http')
const { readFile } = require('node:fs/promises')
const { existsSync } = require('node:fs')
const { join, extname } = require('node:path')
const { chromium } = (() => {
  for (const load of [() => require('playwright'),
    () => require(join(__dirname, '..', '..', 'node_modules', 'playwright'))]) {
    try { return load() } catch {}
  }
  throw new Error('playwright is unavailable: run from the checkout with node_modules present')
})()
// The suite environment carries no CHROMIUM value: use one if set, else a
// system Chromium at its usual locations.
function findChromium() {
  if (process.env.CHROMIUM) return process.env.CHROMIUM
  for (const path of ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome', '/usr/bin/google-chrome-stable']) {
    if (existsSync(path)) return path
  }
  return undefined
}
const assert = require('node:assert/strict')

const root = join(__dirname, '..', 'internal', 'dashboard')
const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' }

// Static server for the dashboard pages. API calls are mocked per page.
const server = createServer(async (req, res) => {
  try {
    const path = new URL(req.url, 'http://x').pathname
    const file = path === '/factory' || path === '/overview' || path === '/'
      ? (path === '/factory' ? 'factory.html' : 'reports.html')
      : path.slice(1)
    const data = await readFile(join(root, file))
    res.writeHead(200, { 'content-type': types[extname(file)] || 'application/octet-stream' })
    res.end(data)
  } catch {
    res.writeHead(404); res.end('not found')
  }
})
const listening = new Promise(resolve => server.listen(0, '127.0.0.1', resolve))

test('hold ownership and missing-evidence views', async t => {
  await listening
  const base = 'http://127.0.0.1:' + server.address().port
  const browser = await chromium.launch({ executablePath: findChromium() })
  const steps = []
  // Each observed step becomes its own TAP subtest, so the receipted suite
  // output lists every checked view compactly.
  const note = async s => { steps.push(s); console.log('observed:', s); await t.test('observed: ' + s, () => {}) }
  try {
    for (const width of [1440, 375]) {
      const page = await browser.newPage({ viewport: { width, height: 812 } })
      page.setDefaultTimeout(5000)
      const errors = []
      page.on('pageerror', e => errors.push(e.message))
      const minute = n => new Date(Date.now() - n * 60000).toISOString()
      // One hold per state, with the attention text exactly as publicHolds
      // publishes it on the shared API view.
      const holds = {
        pending: { id: 8, title: 'Blocked campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the preview did not report the assigned revision identifier. Nothing was approved. No QA media was archived for this attempt. No decision has been recorded yet. The Lead QA investigation runs on its own pass.',
          qa_hold: { state: 'pending', code: 'the preview did not report the assigned revision identifier', detail: 'the preview did not report the assigned revision identifier', evidence: 'No QA media was archived for this attempt.' } },
        // The motivating blocked run: the browser saw the mobile campaign but
        // lacked the revision identifier, the desktop viewport and the full
        // flow. The trusted bounded reason code names the missing checks and
        // the single archived screenshot uses the singular verb.
        blocked: { id: 17, title: 'Proof campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite. Nothing was approved. 1 screenshot of this attempt stays in the private archive. No decision has been recorded yet. The Lead QA investigation runs on its own pass.',
          qa_hold: { state: 'pending', code: 'the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite', detail: 'the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite', evidence: '1 screenshot of this attempt stays in the private archive.' } },
        investigating: { id: 9, title: 'Investigating campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the check asked for more evidence. Nothing was approved. 2 screenshots and 1 recording of this attempt stay in the private archive. The Lead QA is investigating this hold now.',
          qa_hold: { state: 'investigating', detail: 'the check asked for more evidence', evidence: '2 screenshots and 1 recording of this attempt stay in the private archive.' } },
        repair: { id: 10, title: 'Repair campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the fixture for scenario mobile-campaign did not set up its expected state. Nothing was approved. 1 screenshot of this attempt stays in the private archive. A linked repair (#11) is in progress. The held checks rerun automatically once the repair verifies live.',
          qa_hold: { state: 'repair', detail: 'the fixture for scenario mobile-campaign did not set up its expected state', repair: 11, evidence: '1 screenshot of this attempt stays in the private archive.' } },
        recheck: { id: 12, title: 'Recheck campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the browser check could not run. Nothing was approved. No QA media was archived for this attempt. The linked repair #13 verified live. Every held check reruns automatically on the next pass.',
          qa_hold: { state: 'recheck', detail: 'the browser check could not run', repair: 13, evidence: 'No QA media was archived for this attempt.' } },
        waiting: { id: 14, title: 'Waiting campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the run returned missing or invalid screenshots. Nothing was approved. No QA media was archived for this attempt. Next: the factory operator compares the private QA record with this item\'s checks and investigates the preview. The exact missing checks are not listed on this shared view. An owner decision is made only if an owner explicitly requests one.',
          qa_hold: { state: 'waiting', detail: 'the run returned missing or invalid screenshots', evidence: 'No QA media was archived for this attempt.' } },
        // Without Lead QA the runner leaves the hold for the operator: the
        // shared view names the operator instead of a Lead investigation.
        unconfigured: { id: 19, title: 'Unconfigured campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the browser check could not finish. Nothing was approved. No QA media was archived for this attempt. No decision has been recorded yet. No Lead QA or Factory Doctor is configured for this project. Next: the factory operator compares the private QA record with this item\'s checks and investigates the preview. The exact missing checks are not listed on this shared view. An owner decision is made only if an owner explicitly requests one.',
          qa_hold: { state: 'waiting', detail: 'the browser check could not finish', evidence: 'No QA media was archived for this attempt.' } },
        // A Doctor-only project (Factory Doctor configured, no Lead QA):
        // the view names the Factory Doctor as the actor in every automatic
        // branch, read from the trusted setup and never from hold text.
        'doctor-pending': { id: 20, title: 'Doctor campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the browser check could not finish. Nothing was approved. No QA media was archived for this attempt. No decision has been recorded yet. The Factory Doctor investigates this hold on its own pass.',
          qa_hold: { state: 'pending', actor: 'doctor', detail: 'the browser check could not finish', evidence: 'No QA media was archived for this attempt.' } },
        'doctor-investigating': { id: 21, title: 'Doctor investigating campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the check asked for more evidence. Nothing was approved. No QA media was archived for this attempt. The Factory Doctor is investigating this hold now.',
          qa_hold: { state: 'investigating', actor: 'doctor', detail: 'the check asked for more evidence', evidence: 'No QA media was archived for this attempt.' } },
        'doctor-repair': { id: 22, title: 'Doctor dead repair campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the browser check could not finish. Nothing was approved. No QA media was archived for this attempt. The linked repair #23 is missing or archived, so the held checks cannot rerun automatically yet. The Factory Doctor cannot relink a missing or archived repair, and no Lead QA is configured, so the factory operator relinks a live repair or resolves this hold.',
          qa_hold: { state: 'pending', actor: 'operator', repair: 23, detail: 'the browser check could not finish', evidence: 'No QA media was archived for this attempt.' } },
        // An unconfigured project (neither investigator) with a dead linked
        // repair: the actor is the operator, so the heading must follow the
        // actor instead of rendering a Lead QA heading.
        'operator-repair': { id: 25, title: 'Operator dead repair campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the browser check could not finish. Nothing was approved. No QA media was archived for this attempt. The linked repair #26 is missing or archived, so the held checks cannot rerun automatically yet. No Lead QA or Factory Doctor is configured, so the factory operator relinks a live repair or resolves this hold.',
          qa_hold: { state: 'pending', actor: 'operator', repair: 26, detail: 'the browser check could not finish', evidence: 'No QA media was archived for this attempt.' } },
        // A genuine owner request: the view names the owner as the next actor
        // only because the request exists.
        'owner-request': { id: 16, title: 'Owner request campaign', stage: 'validation', updated_at: minute(20),
          attention: 'Interactive QA hold: the verdict was not pass, fail or blocked. Nothing was approved. No QA media was archived for this attempt. The owner asked for a decision on this hold. Next: the owner reviews the recorded evidence and decides; the Lead QA and the factory operator wait on that decision.',
          qa_hold: { state: 'owner-request', detail: 'the verdict was not pass, fail or blocked', evidence: 'No QA media was archived for this attempt.' } },
        // Already resolved in the current view, so the live counts stay at
        // eight blocked; its history carries the hold transitions under replay.
        resolved: { id: 15, title: 'Waiting repair campaign', stage: 'testing', updated_at: minute(20) },
        // A non-QA attention hold: a merged item held after merge. It has no
        // qa_hold public view, so it must never render raw hold text, never
        // appear under 'Blocked browser QA' and never promise a QA remedy.
        // The mock deliberately carries raw operator text to prove the UI
        // gates it, exactly as the review's merged-hold regression did.
        merged: { id: 401, title: 'Merged hold campaign', stage: 'merged', updated_at: minute(12),
          attention: 'PRIVATE-CANARY-merged mw qa-retry 401 22' },
        // A held item retired in the past and active again afterwards: the
        // live stage is not archived, so the replay carries its history and
        // must unblock on the retirement instead of replaying 'Blocked'.
        retired: { id: 18, title: 'Retired campaign', stage: 'queued', updated_at: minute(15) }
      }
      const work = Object.values(holds)
      const events = [
        { id: 80, work_id: 8, actor: 'Validator', action: 'passed', stage: 'testing', at: minute(30) },
        { id: 81, work_id: 8, actor: 'Validator', action: 'attention', stage: 'validation', at: minute(20) },
        // Work 15: the hold transition history. hold-waiting and hold-repair
        // are recorded by the Lead without clearing attention.
        { id: 90, work_id: 15, actor: 'Validator', action: 'passed', stage: 'testing', at: minute(40) },
        { id: 91, work_id: 15, actor: 'Validator', action: 'attention', stage: 'validation', at: minute(35) },
        { id: 92, work_id: 15, actor: 'Lead', action: 'hold-waiting', stage: 'validation', at: minute(30) },
        { id: 93, work_id: 15, actor: 'Lead', action: 'hold-repair', stage: 'validation', at: minute(25) },
        { id: 94, work_id: 15, actor: 'Operator', action: 'attention-resolved', stage: 'testing', at: minute(20) },
        // Work 18: a held item later retired (retired-superseded archives
        // the item without either hold resolution action), then picked up
        // again, so the live item is not archived and its history replays.
        { id: 95, work_id: 18, actor: 'Validator', action: 'passed', stage: 'testing', at: minute(35) },
        { id: 96, work_id: 18, actor: 'Validator', action: 'attention', stage: 'validation', at: minute(30) },
        { id: 97, work_id: 18, actor: 'Operator', action: 'retired-superseded', stage: 'archived', at: minute(25) },
        { id: 98, work_id: 18, actor: 'Lead', action: 'assigned', stage: 'queued', at: minute(15) }
      ]
      await page.route('**/api/state*', r => r.fulfill({ json: { work, paused: false, qa_enabled: true, queue: [], events: r.request().url().includes('overview') ? [] : events } }))
      await page.route('**/api/fleet', r => r.fulfill({ json: [] }))

      // Who acts next and what could not be verified, per hold state.
      const expects = {
        pending: [/did not report the assigned revision identifier/, /No QA media was archived/, /No decision has been recorded yet/, /The Lead QA investigation runs on its own pass/],
        blocked: [/automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite/, /1 screenshot of this attempt stays in the private archive/, /No decision has been recorded yet/],
        investigating: [/asked for more evidence/, /2 screenshots and 1 recording of this attempt stay in the private archive/, /The Lead QA is investigating this hold now/],
        repair: [/scenario mobile-campaign did not set up its expected state/, /repair \(#11\) is in progress/, /rerun automatically once the repair verifies live/],
        recheck: [/repair #13 verified live/, /Every held check reruns automatically on the next pass/],
        waiting: [/missing or invalid screenshots/, /the factory operator compares the private QA record with this item's checks and investigates the preview/, /The exact missing checks are not listed on this shared view/],
        unconfigured: [/the browser check could not finish/, /No decision has been recorded yet/, /No Lead QA or Factory Doctor is configured for this project/, /the factory operator compares the private QA record with this item's checks and investigates the preview/, /An owner decision is made only if an owner explicitly requests one/],
        'doctor-pending': [/the browser check could not finish/, /No decision has been recorded yet/, /The Factory Doctor investigates this hold on its own pass/],
        'doctor-investigating': [/asked for more evidence/, /The Factory Doctor is investigating this hold now/],
        'doctor-repair': [/repair #23 is missing or archived/, /cannot rerun automatically yet/, /The Factory Doctor cannot relink a missing or archived repair/, /the factory operator relinks a live repair or resolves this hold/],
        'operator-repair': [/repair #26 is missing or archived/, /cannot rerun automatically yet/, /No Lead QA or Factory Doctor is configured, so the factory operator relinks a live repair or resolves this hold/],
        'owner-request': [/the verdict was not pass, fail or blocked/, /The owner asked for a decision on this hold/, /the owner reviews the recorded evidence and decides/, /wait on that decision/]
      }
      // The inspector heading names who acts next for each hold state,
      // instead of a blanket 'human attention' label.
      const headings = {
        pending: 'Awaiting Lead QA review',
        blocked: 'Awaiting Lead QA review',
        investigating: 'Lead QA is investigating',
        repair: 'Linked repair in progress',
        recheck: 'Replacement verified · recheck pending',
        waiting: 'Needs attention · operator acts next',
        unconfigured: 'Needs attention · operator acts next',
        'doctor-pending': 'Awaiting the Factory Doctor review',
        'doctor-investigating': 'The Factory Doctor is investigating',
        'doctor-repair': 'Needs attention · operator acts next',
        'operator-repair': 'Needs attention · operator acts next',
        'owner-request': 'Owner decision requested · owner acts next'
      }
      for (const [state, hold] of Object.entries(holds)) {
        if (state === 'resolved' || state === 'retired' || state === 'merged')continue // checked below
        await page.goto(new URL('/factory?work=' + hold.id, base).href, { waitUntil: 'domcontentloaded' })
        await page.locator('#detail h2').getByText(hold.title).waitFor()
        const panel = page.locator('#detail')
        await panel.getByText(headings[state], { exact: true }).waitFor()
        const text = await panel.innerText()
        for (const want of expects[state]) assert.match(text, want, state + ' at ' + width)
        // The full explanation appears exactly once: the concise blocked
        // note in the prompt must not repeat the hold text verbatim.
        const detail = hold.qa_hold.detail
        assert.equal(text.split(detail).length - 1, 1, state + ' repeats the hold explanation at ' + width)
        assert.doesNotMatch(text, /Blocked for human attention/)

        // Privacy: the shared inspector never shows the operator command,
        // epoch guidance, private log or an implied pass.
        for (const banned of [/qa-retry/, /what changed/, /the Coordinator/, /wrapper exit/, /run mw /, /epoch/]) {
          assert.doesNotMatch(text, banned, state + ' leaks ' + banned + ' at ' + width)
        }
        assert.match(text, /Nothing was approved/)
        // A waiting hold names an owner decision only as conditional on an
        // explicit owner request; it never claims one exists.
        if (state === 'waiting') {
          assert.match(text, /An owner decision is made only if an owner explicitly requests one/)
          assert.doesNotMatch(text, /an owner must decide|owner decision is (needed|required)|The owner asked for a decision/i)
        }
        // An owner-request hold is distinguished from the ordinary waiting
        // hold: the request exists, so the owner is the named next actor.
        if (state === 'owner-request') {
          assert.doesNotMatch(text, /An owner decision is made only if an owner explicitly requests one/)
          assert.match(text, /The owner asked for a decision/)
        }
        // An unconfigured project never promises an automatic investigation
        // that will never run, and a Doctor-only project never names a Lead
        // QA or an operator who need not act.
        if (state === 'unconfigured') {
          assert.doesNotMatch(text, /Lead QA investigation runs|Awaiting Lead QA review/)
          assert.doesNotMatch(text, /The owner asked for a decision/)
        }
        // Automatic Doctor branches never name a Lead QA or the operator.
        // The dead-repair case is the honest exception: the Doctor's pass
        // cannot relink a dead link, so the view escalates to the operator.
        if ((state === 'doctor-pending' || state === 'doctor-investigating')) {
          assert.doesNotMatch(text, /Lead QA|factory operator|Awaiting Lead QA review/, 'a Doctor-only hold names another actor at ' + width)
          assert.match(text, /Factory Doctor/)
        }
        if (state === 'doctor-repair') {
          assert.match(text, /Factory Doctor cannot relink/)
        }
        if (state === 'operator-repair') {
          assert.doesNotMatch(text, /Lead QA investigation|Awaiting Lead QA review/, 'an operator-actor hold promises a Lead at ' + width)
        }
        // The badge still reads as blocked; the hold never counts as runnable.
        await page.locator('#detail .badge').getByText('Blocked').waitFor()
        await note('inspector ' + state + ' explains the hold safely at ' + width + 'px')
      }

      // The stage dial counts the blocked items as held, never waiting.
      await page.goto(new URL('/factory', base).href, { waitUntil: 'domcontentloaded' })
      await page.locator('.station').first().waitFor()
      assert.match(await page.locator('[data-stage="validation"] .split').textContent(), /12 blocked/)
      assert.doesNotMatch(await page.locator('[data-stage="validation"] .split').textContent(), /waiting/)
      await note('the Validation dial counts 12 blocked at ' + width + 'px')

      // The Work tab keeps the blocked status and its inspector shows the
      // same explanation with the acting role and next step.
      await page.goto(new URL('/factory?tab=work', base).href, { waitUntil: 'domcontentloaded' })
      const row = page.locator('.ticket').filter({ hasText: '#14' })
      await row.waitFor()
      assert.match(await row.textContent(), /Blocked/)
      assert.doesNotMatch(await row.textContent(), /qa-retry|what changed/)
      await page.goto(new URL('/factory?tab=work&work=14', base).href, { waitUntil: 'domcontentloaded' })
      const workDetail = await page.locator('#detail').innerText()
      assert.match(workDetail, /the factory operator compares the private QA record with this item's checks/)
      assert.match(workDetail, /An owner decision is made only if an owner explicitly requests one/)
      assert.doesNotMatch(workDetail, /qa-retry|what changed|epoch/)
      await note('the Work tab names the acting role and next step at ' + width + 'px')

      // A non-QA attention hold (merged stage, no qa_hold view): visible and
      // blocked, but never labelled browser QA and never showing raw text.
      await page.goto(new URL('/factory?work=401', base).href, { waitUntil: 'domcontentloaded' })
      await page.locator('#detail h2').getByText('Merged hold campaign').waitFor()
      assert.equal(await page.locator('#detail .prompt').textContent(), 'Blocked for human attention. Automatic work stops until a person resolves the hold described below.')
      assert.match(await page.locator('#detail .badge').textContent(), /Blocked/)
      const mergedDetail = await page.locator('#detail').innerText()
      assert.doesNotMatch(mergedDetail, /PRIVATE-CANARY|qa-retry|Blocked for browser QA/)
      assert.match(mergedDetail, /Needs human attention/)
      await page.goto(new URL('/factory?tab=work', base).href, { waitUntil: 'domcontentloaded' })
      const mergedRow = page.locator('.ticket').filter({ hasText: '#401' })
      await mergedRow.waitFor()
      assert.match(await mergedRow.textContent(), /Merged · Blocked/)
      assert.doesNotMatch(await mergedRow.textContent(), /PRIVATE-CANARY|qa-retry|Blocked for browser QA/)
      await note('a merged non-QA hold stays blocked, visible and accurately labelled at ' + width + 'px')

      // The overview "Needs attention" panel shows the actual missing
      // verification, acting role and next step, with no retry.
      await page.goto(new URL('/', base).href, { waitUntil: 'domcontentloaded' })
      const panel = page.locator('section').filter({ hasText: 'Needs attention · Now' })
      await panel.getByText('Blocked browser QA · 12').waitFor()
      const overview = await panel.innerText()
      assert.doesNotMatch(overview, /Operator review required/, 'a hold is not an operator retry decision')
      assert.match(overview, /the preview did not report the assigned revision identifier/)
      assert.match(overview, /the factory operator compares the private QA record/)
      for (const banned of [/qa-retry/, /what changed/, /epoch/]) assert.doesNotMatch(overview, banned, 'overview leaks ' + banned)
      // The merged non-QA hold is grouped separately, with a safe accurate
      // label, and its raw text appears nowhere on the whole page.
      await panel.getByText('Needs attention · 1').waitFor()
      assert.match(overview, /#401 · Merged hold campaign/)
      assert.doesNotMatch(overview, /PRIVATE-CANARY/)
      const wholePage = await page.locator('body').innerText()
      for (const banned of [/PRIVATE-CANARY/, /qa-retry/, /what changed/, /epoch/]) assert.doesNotMatch(wholePage, banned, 'the whole overview page leaks ' + banned)
      await note('the Needs attention panel describes the holds safely at ' + width + 'px')

      // Historical view: the replay shows the recorded hold without private text.
      await page.goto(new URL('/factory?work=8', base).href, { waitUntil: 'domcontentloaded' })
      await page.locator('#detail h2').getByText('Blocked campaign').waitFor()
      const cursor = page.locator('#cursor')
      const max = await cursor.evaluate(el => Number(el.max))
      await cursor.evaluate((el, v) => { el.value = String(v); el.dispatchEvent(new Event('input')) }, max)
      await page.getByText('Blocked for human attention at this point in the replay.', { exact: true }).waitFor()
      const detailText = await page.locator('#detail').innerText()
      for (const banned of [/qa-retry/, /what changed/, /wrapper exit/]) assert.doesNotMatch(detailText, banned, 'replay leaks ' + banned)
      await note('the historical replay shows the hold without private text at ' + width + 'px')

      // Historical hold transitions: work 15 records attention, then the
      // Lead's hold-waiting and hold-repair decisions (recorded without
      // clearing attention). The replay stays blocked through both and
      // unblocks only on a real resolution event.
      await page.goto(new URL('/factory?work=15', base).href, { waitUntil: 'domcontentloaded' })
      await page.locator('#detail h2').getByText('Waiting repair campaign').waitFor()
      const cursor15 = page.locator('#cursor')
      const max15 = await cursor15.evaluate(el => Number(el.max))
      // Timeline for work 15 in the shared events array: attention, then
      // hold-waiting and hold-repair follow. Read the real index instead of
      // counting from the end, so other items' events do not shift it.
      const first = await page.evaluate(() => events.findIndex(e => e.work_id === 15 && e.action === 'attention'))
      const blockedReplay = async () => {
        await page.getByText('Blocked for human attention at this point in the replay.', { exact: true }).waitFor()
        const t = await page.locator('#detail').innerText()
        assert.match(t, /Blocked/, 'replay lost blocked status at ' + width)
        for (const banned of [/qa-retry/, /what changed/, /wrapper exit/, /epoch/]) assert.doesNotMatch(t, banned, 'replay leaks ' + banned)
      }
      for (const step of [first, first + 1, first + 2]) {
        await cursor15.evaluate((el, v) => { el.value = String(v); el.dispatchEvent(new Event('input')) }, Math.min(step, max15))
        await blockedReplay()
      }
      // The real resolution event unblocks the replay.
      await cursor15.evaluate(el => { el.value = el.max; el.dispatchEvent(new Event('input')) })
      await page.getByText('Blocked for human attention at this point in the replay.', { exact: true }).waitFor({ state: 'detached' })
      await note('the replay stays blocked through hold-waiting and hold-repair and clears on resolution at ' + width + 'px')

      // A held item later retired: the replay stays blocked only while the
      // hold is the latest transition. The retirement (retired-superseded,
      // stage archived) ends the hold, so the terminal archived item never
      // replays as blocked. The replayed list carries the badge, because the
      // inspector deselects archived items under replay.
      const ticket18 = async event => {
        await page.goto(new URL('/factory?event=' + event, base).href, { waitUntil: 'domcontentloaded' })
        return page.locator('.ticket[data-id="18"] .badge').textContent()
      }
      assert.match(await ticket18(96), /Validation · Blocked/, 'the held item lost its replay hold at ' + width)
      const retiredBadge = await ticket18(97)
      assert.match(retiredBadge, /Archived/, 'retired badge at ' + width)
      assert.doesNotMatch(retiredBadge, /Blocked/, 'a retired item replays as blocked at ' + width)
      await note('a retired held item replays blocked at the hold and plain archived after retirement at ' + width + 'px')

      assert.deepEqual(errors, [])
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'fits at ' + width)
      await page.close()
      await note('no page errors and the page fits at ' + width + 'px')
    }
    console.log('Hold ownership and missing-evidence views passed on', steps.length, 'observed steps')
  } finally {
    await browser.close().catch(() => {})
    server.close()
    server.closeAllConnections()
  }
})
