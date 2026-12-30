// Runs scripts/qa-scenarios/generate-queued.sh for real, on this checkout: it builds `mw`
// from the assigned revision, starts a disposable Git repository and PostgreSQL cluster,
// creates 63 distinct changes through the real CLI and records what a running Coordinator
// reports. This is the reproducible busy delivery queue, not the committed examples:
//   MW_REVISION=<40-hex> node v3/tests/qa-scenarios-generate.cjs
// With a Chromium (CHROMIUM=/usr/bin/chromium) the fresh fixtures are also rendered on the
// real dashboard at desktop and phone widths, reusing qa-scenarios-queued.cjs.
// The test exercises cleanup on four exit paths: a complete run, a SIGTERM during the
// active slow QA, the script's own lane-wait deadline (forced short through
// MW_TEST_LANE_WAIT_SECS, so the script exits 1 through its EXIT trap), and the test's own
// harness timeout (forced short while the script pauses for the signal handshake). The
// interruption is deterministic, not a polling race: the run with the signal sets
// MW_TEST_WAIT_TERM=1, the script pauses after it has reported "items validating with
// fresh leases" and before any recording, and the test sends SIGTERM as soon as it has
// read that line; the script fails loudly with exit 2 if the signal never arrives. On no
// path does the test send a bare SIGKILL to bash — that would bypass the script's EXIT
// trap and leak the setsid'd loop, the Coordinator and the daemonized cluster. Instead the
// child runs in its own process group, and timeout, signal handlers and the final cleanup
// all signal that whole group: SIGTERM first, SIGKILL only as an escalation when a
// delivered TERM provably did not stop the group, then the test asserts that no mw,
// adapter or cluster process survives — and that TERM was delivered before any KILL.
// Prerequisites (go, git, PostgreSQL's initdb) are checked first and a missing one fails
// the run loudly instead of degrading the proof.
'use strict'
const assert = require('node:assert/strict')
const { spawn, execSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const root = path.join(__dirname, '..')
const script = path.join(root, 'scripts', 'qa-scenarios', 'generate-queued.sh')
const examples = path.join(root, 'scripts', 'qa-scenarios')

for (const tool of ['go', 'git', 'initdb', 'pg_ctl', 'ps']) {
  // A missing prerequisite makes the reproducibility proof impossible, so fail loudly.
  execSync(`command -v ${tool}`, { stdio: 'pipe' })
}

// The revision label for the fresh recording must be the revision under test. MW_REVISION
// names it; a missing or malformed value is a hard failure, never a silent reuse of the
// committed fixtures' historical recording revision — that would fabricate provenance.
const revision = process.env.MW_REVISION
if (!revision || !/^[0-9a-f]{40}$/.test(revision)) {
  console.error('qa-scenarios-generate: set MW_REVISION to the assigned 40-hex revision;' +
    ' the fresh recording must evidence the revision under test, never the committed examples historical one')
  process.exit(2)
}

// Every script child, the disposable cluster included, holds the script's private TMPDIR in
// its command line or socket path. A leftover process proves a cleanup failure.
function leftovers(dir) {
  const out = execSync(`ps -eo pid,args | grep -F ${JSON.stringify(dir)} | grep -v grep || true`, { encoding: 'utf8' })
  return out.trim()
}

// Kill a spawned child's whole process group. The bash child is the setsid group leader of
// everything it starts, so a group signal reaches the mw loop, the Coordinator and the
// cluster even though a bare SIGKILL to bash would bypass the script's EXIT trap.
// Every delivery is recorded in order, so the test can assert TERM before KILL.
function killGroup(child, sig) {
  const childOrders = orders.get(child)
  if (childOrders) childOrders.push(sig)
  try { process.kill(-child.pid, sig) } catch { try { child.kill(sig) } catch {} }
}
const orders = new Map()

function run(lanes, dir, signal, timeoutMs, envExtra, timeoutAfterMarker) {
  return new Promise((resolve, reject) => {
    // setsid via detached: the bash child leads its own process group, so the harness can
    // signal the whole group on timeout exactly as the script's own trap would.
    const child = spawn('bash', [script, String(lanes), dir], {
      env: { ...process.env, TMPDIR: dir, MW_REVISION: revision,
        MW_TEST_WAIT_TERM: signal ? '1' : '0', ...(envExtra || {}) },
      stdio: ['ignore', 'pipe', 'pipe'],
      detached: true,
    })
    children.add(child)
    orders.set(child, [])
    let out = ''
    let timedOut = false
    let termSent = false
    let escalate = null
    let timerArmed = !timeoutAfterMarker
    // With timeoutAfterMarker the harness timer is armed only once the script has printed
    // the marker line, so the forced timeout deterministically lands on a still-running
    // script (inside its pause) instead of racing however fast the run itself is.
    const armTimer = () => setTimeout(() => {
      timedOut = true
      out += '\nqa-scenarios-generate: timed out waiting for the generator; killing its process group\n'
      termSent = true
      killGroup(child, 'SIGTERM')
      // Escalate only if a TERM was actually delivered and the child is still running:
      // process.kill(-pid) never sets child.killed, so exitCode/signalCode are the only
      // honest liveness check. If TERM already stopped the group, no SIGKILL is sent —
      // the script's EXIT trap completes its own cleanup untouched.
      escalate = setTimeout(() => {
        if (termSent && child.exitCode === null && child.signalCode === null) killGroup(child, 'SIGKILL')
      }, 5000).unref()
    }, timeoutMs)
    let timer = timerArmed ? armTimer() : null
    child.stdout.on('data', d => {
      out += d
      if (!timerArmed && out.includes(timeoutAfterMarker)) {
        timerArmed = true
        timer = armTimer()
      }
    })
    child.stderr.on('data', d => { out += d })
    child.on('error', reject)
    child.on('exit', (code, sig) => {
      children.delete(child)
      clearTimeout(timer)
      if (escalate) clearTimeout(escalate)
      resolve({ code, sig, out, timedOut, signals: orders.get(child) || [] })
    })
    if (signal) {
      // Deterministic handshake: the script waits (bounded) for SIGTERM after printing the
      // fresh-leases line, so send the signal exactly once that line has arrived. The run
      // fails if the signal lands anywhere else, because the script then exits 2 or 0
      // instead of 143.
      const poll = setInterval(() => {
        if (out.includes('items validating with fresh leases')) {
          clearInterval(poll)
          termSent = true
          killGroup(child, 'SIGTERM')
        }
      }, 100)
      child.on('exit', () => clearInterval(poll))
    }
  })
}

// Track every spawned child so the final cleanup and the signal handlers can stop the
// whole group of each, then assert that nothing survived.
const children = new Set()

async function main() {
  const parent = fs.mkdtempSync(path.join(os.tmpdir(), 'qa-scenarios-generate-'))
  process.on('exit', () => { try { fs.rmSync(parent, { recursive: true, force: true }) } catch {} })
  try {
    const fresh = {}
    for (const lanes of [4, 1]) {
      const dir = path.join(parent, 'lanes' + lanes)
      fs.mkdirSync(dir, { recursive: true })
      console.log('qa-scenarios-generate: running generate-queued.sh lanes=' + lanes + ' revision=' + revision)
      const { code, sig, out } = await run(lanes, dir, false, 300000)
      assert.equal(code, 0, 'lanes=' + lanes + ' generator exit, output:\n' + out.slice(-2000))
      assert.equal(sig, null, 'lanes=' + lanes + ' no kill signal')
      const fixture = JSON.parse(fs.readFileSync(path.join(dir, 'fixture.json'), 'utf8'))
      const waiting = 63 - lanes
      assert.equal(fixture.diagnostic.changes, 63, 'lanes=' + lanes + ' change count')
      assert.equal(fixture.diagnostic.concurrent_lanes, lanes, 'lanes=' + lanes + ' concurrent lanes')
      assert.equal(fixture.diagnostic.loop_workers, 8, 'lanes=' + lanes + ' loop workers')
      assert.equal(fixture.diagnostic.validating, lanes, 'lanes=' + lanes + ' validating count')
      assert.equal(fixture.diagnostic.queued_waiting, waiting, 'lanes=' + lanes + ' waiting count')
      assert.equal(fixture.work.length, 63, 'lanes=' + lanes + ' recorded work snapshot')
      assert.equal(new Set(fixture.work.map(w => w.title)).size, 63, 'lanes=' + lanes + ' distinct changes')
      // Exact recording identity through the shared helper: the fresh fixture must record
      // the revision under test exactly; any other valid 40-hex SHA fails (the negative
      // test below proves that the check itself rejects one).
      const { assertFixture } = require('./qa-scenarios-queued.cjs')
      assertFixture(fixture, lanes, revision, 'lanes=' + lanes + ' fresh recording')
      assert.equal(fixture.work.filter(w => w.stage === 'validation').length, lanes, 'lanes=' + lanes + ' validating stage')
      assert.equal(fixture.work.filter(w => w.stage === 'queued').length, waiting, 'lanes=' + lanes + ' queued stage')
      assert.equal(fixture.queue.length, waiting, 'lanes=' + lanes + ' queue reasons')
      assert(fixture.queue.every(q => q.reason === 'lane' && q.blocker_stage === 'validation'),
        'lanes=' + lanes + ': every waiting item carries the lane hold the ledger computes')
      const same = lanes === 4 ? 'mainworks-queued' : 'mainworks-queued-single'
      const example = JSON.parse(fs.readFileSync(path.join(examples, 'fixtures', same, 'fixture.json'), 'utf8'))
      assert.equal(fixture.diagnostic.validating, example.diagnostic.validating,
        'lanes=' + lanes + ' reproduces the committed example count')
      assert.equal(fixture.diagnostic.queued_waiting, example.diagnostic.queued_waiting,
        'lanes=' + lanes + ' reproduces the committed example waiting count')
      const text = fs.readFileSync(path.join(dir, 'fixture.json'), 'utf8')
      assert.doesNotMatch(text, /token|secret|passw|api[_-]?key|\bsk-|private key|bearer/i, 'lanes=' + lanes + ' no credentials')
      for (const address of text.match(/[\w.+-]+@[\w.-]+/g) ?? []) assert.match(address, /\.invalid$/, 'lanes=' + lanes)
      assert.equal(leftovers(dir), '', 'lanes=' + lanes + ': no mw, adapter or cluster process survived the run')
      assert.equal(fs.readdirSync(dir).sort().join(','), 'fixture.json', 'lanes=' + lanes + ': OUTDIR holds only fixture.json')
      fresh[lanes] = dir
      console.log('qa-scenarios-generate lanes=' + lanes + ': recorded ' + lanes + ' validating, ' + waiting +
        ' waiting, revision ' + fixture.revision + ', cleanup clean')
    }
    // Negative exact-ID test: a fresh recording that carries a DIFFERENT but valid 40-hex
    // revision must be rejected by the shared check. This proves the stale-recording guard
    // actually fires, on a real fresh fixture, rather than only passing on the happy path.
    {
      const staleDir = path.join(parent, 'stale')
      fs.mkdirSync(staleDir, { recursive: true })
      const staleFixture = JSON.parse(fs.readFileSync(path.join(fresh[4], 'fixture.json'), 'utf8'))
      staleFixture.revision = '6f5f1a01551a86c65e52dc8b6f582987a3ae318f'
      assert.notEqual(staleFixture.revision, revision, 'the negative test uses a different revision')
      assert.match(staleFixture.revision, /^[0-9a-f]{40}$/, 'the negative test uses a valid 40-hex SHA')
      fs.writeFileSync(path.join(staleDir, 'fixture.json'), JSON.stringify(staleFixture, null, 2))
      const { assertFixture } = require('./qa-scenarios-queued.cjs')
      assert.throws(() => assertFixture(staleFixture, 4, revision, 'stale fresh recording'),
        error => error.message.includes('must equal the expected'),
        'a fresh recording with another valid 40-hex revision is rejected')
      console.log('qa-scenarios-generate negative: a fresh fixture recording ' + staleFixture.revision +
        ' is rejected against the assigned ' + revision)
    }
    // Signal path: TERM while the slow QA holds the lanes, sent through the script's own
    // MW_TEST_WAIT_TERM handshake. The script must die on the signal and leave no child.
    {
      const dir = path.join(parent, 'signal')
      fs.mkdirSync(dir, { recursive: true })
      console.log('qa-scenarios-generate: sending SIGTERM during the active slow QA')
      const { code, sig, out, signals } = await run(4, dir, true, 300000)
      // bash traps TERM and exits 143 through its EXIT trap, so the signal path shows up
      // either as death by SIGTERM or as the normal exit status 143. Any other exit —
      // in particular 0 from a run that recorded anyway, or 2 from a missed handshake —
      // is a failure.
      assert.ok(sig === 'SIGTERM' || code === 143, 'the script died on the signal, got code=' + code + ' sig=' + sig +
        ', output:\n' + out.slice(-2000))
      assert.equal(leftovers(dir), '', 'signal: no mw, adapter or cluster process survived')
      console.log('qa-scenarios-generate signal: exited on SIGTERM with no leftover children' +
        (signals.length ? ' (delivered: ' + signals.join(',') + ')' : ''))
    }
    // Script deadline path: the lane wait forced to expire. The script reports the timeout
    // and exits 1 through its own EXIT trap, which stops the loop and the cluster; nothing
    // outside the script needs to kill anything on this path.
    {
      const dir = path.join(parent, 'deadline')
      fs.mkdirSync(dir, { recursive: true })
      console.log('qa-scenarios-generate: forcing the generator lane-wait deadline to expire')
      // A zero-second deadline is already in the past when the script starts polling, so
      // the expiry is deterministic no matter how fast the loop fills the lanes.
      const { code, sig, out, signals } = await run(4, dir, false, 300000, { MW_TEST_LANE_WAIT_SECS: '0' })
      assert.equal(sig, null, 'deadline: no kill signal')
      assert.equal(code, 1, 'deadline: the script exits 1 through its own EXIT trap, got ' + code +
        ', output:\n' + out.slice(-2000))
      assert.ok(out.includes('timed out waiting for 4 validating items'),
        'deadline: the script reports its own deadline expiry')
      assert.equal(leftovers(dir), '', 'deadline: no mw, adapter or cluster process survived')
      assert.equal(signals.filter(s => s === 'SIGKILL').length, 0, 'deadline: the harness never escalated to SIGKILL')
      console.log('qa-scenarios-generate deadline: script exit 1 through its EXIT trap, no leftover children, no harness SIGKILL')
    }
    // Harness timeout path: the script pauses for the signal handshake (MW_TEST_WAIT_TERM=1)
    // and the harness timer fires first, so run()'s timeout branch is genuinely exercised.
    // TERM goes to the whole process group; SIGKILL is only ever an escalation after a
    // delivered TERM, never an unconditional follow-up that could cut the EXIT trap short.
    {
      const dir = path.join(parent, 'harness-timeout')
      fs.mkdirSync(dir, { recursive: true })
      console.log('qa-scenarios-generate: forcing the harness timeout during the active slow QA')
      // The handshake pause (MW_TEST_WAIT_TERM=1, sent as a raw env override so the test
      // itself sends no signal) holds the script for up to 15s; the harness timer is armed
      // once the pause line appears and fires 2s into the pause, so the timeout branch
      // deterministically interrupts a still-running script.
      const { code, sig, out, timedOut, signals } = await run(4, dir, false, 2000, { MW_TEST_WAIT_TERM: '1' },
        "waiting up to 15s for the test's SIGTERM")
      assert.ok(timedOut, 'harness timeout: the timeout branch fired, output:\n' + out.slice(-2000))
      assert.ok(out.includes('timed out waiting for the generator'), 'harness timeout: reported')
      assert.ok(out.includes("waiting up to 15s for the test's SIGTERM"),
        'harness timeout: TERM landed while the script was still running in its handshake pause')
      assert.ok(signals.includes('SIGTERM'), 'harness timeout: TERM was delivered to the group')
      const termAt = signals.indexOf('SIGTERM')
      const killAt = signals.indexOf('SIGKILL')
      assert.ok(killAt === -1 || killAt > termAt, 'harness timeout: TERM always precedes any SIGKILL')
      assert.ok(sig === 'SIGTERM' || code === 143,
        'harness timeout: the script stopped through the group signal, got code=' + code + ' sig=' + sig)
      assert.equal(leftovers(dir), '', 'harness timeout: no mw, adapter or cluster process survived')
      console.log('qa-scenarios-generate harness-timeout: group TERM delivered' +
        (killAt === -1 ? ', no SIGKILL needed' : ', TERM preceded SIGKILL') + ', no leftover children')
    }
    // Render the fresh fixtures, keeping the fresh proof distinct from the committed examples.
    if (process.env.CHROMIUM) {
      const { chromium } = require('playwright')
      const { check } = require('./qa-scenarios-queued.cjs')
      const browser = await chromium.launch({ executablePath: process.env.CHROMIUM, chromiumSandbox: false })
      try {
        await check(browser, fresh[4], 4)
        await check(browser, fresh[1], 1)
      } finally {
        await browser.close()
      }
      console.log('qa-scenarios-generate: fresh fixtures render the busy lane hold at desktop and phone widths')
    } else {
      console.log('qa-scenarios-generate: CHROMIUM not set, skipped the fresh-fixture browser render')
    }
    console.log('qa-scenarios-generate passed: the real generator reproduces 4 validating/59 waiting and 1/62 on disposable Git and PostgreSQL, and cleans up every child on success, script deadline, signal and harness timeout')
  } finally {
    // Nothing of this test may outlive it: stop every remaining child's group, then
    // assert zero leftovers instead of only logging them.
    for (const child of children) killGroup(child, 'SIGTERM')
    const deadline = Date.now() + 10000
    while (children.size && Date.now() < deadline) {
      for (const child of children) {
        try { process.kill(-child.pid, 0) } catch { children.delete(child) }
      }
      if (children.size) await new Promise(r => setTimeout(r, 200))
    }
    for (const child of children) killGroup(child, 'SIGKILL')
    const left = leftovers(parent)
    assert.equal(left, '', 'qa-scenarios-generate: leftover processes after cleanup:\n' + left)
  }
}

main().catch(error => { console.error(error); process.exit(1) })
// The harness itself can receive INT or TERM (operator Ctrl-C, a gate timeout).
// A bare SIGKILL to bash would bypass the script's EXIT trap and leak the setsid'd
// loop, the Coordinator and the cluster, so like the finally block this handler
// delivers TERM to each group first, lets the trap release the sentinel and stop
// PostgreSQL, and escalates to SIGKILL only for groups a delivered TERM provably
// failed to stop. Cancellation is nonzero even when it races a successful run.
let closing = false
for (const name of ['SIGINT', 'SIGTERM']) process.on(name, async () => {
  if (closing) return
  closing = true
  console.error('qa-scenarios-generate: cancelled by ' + name + '; stopping every generator group')
  for (const child of children) killGroup(child, 'SIGTERM')
  // Bounded wait long enough for the script's trap (sleep 2, re-kill, pg_ctl stop).
  const deadline = Date.now() + 30000
  while (children.size && Date.now() < deadline) {
    for (const child of children) {
      try { process.kill(-child.pid, 0) } catch { children.delete(child) }
    }
    if (children.size) await new Promise(r => setTimeout(r, 200))
  }
  for (const child of children) killGroup(child, 'SIGKILL')
  process.exit(1)
})
