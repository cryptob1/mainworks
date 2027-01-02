// To run on its own with Playwright and its Chromium installed: node v3/tests/qa-interactive.cjs (records video).
// When CHROMIUM is set, as in the offline browser harness, the test uses that browser and skips video.
// The test drives qa-interactive.cjs against a local fixture with fake model executables.
// Independent families of cases run in a small, bounded number of child processes of this file, each with its own
// temporary directory, fixture servers, browsers and mutable fixture state. MW_QA_JOBS sets how many run at once,
// MW_QA_SERIAL=1 runs one group at a time on constrained hosts, and MW_QA_INTERACTIVE_GROUP=<name> runs one group in
// this process. MW_QA_INTERACTIVE_FAIL=<name> makes that group fail after its cases, to prove failures surface.
const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const crypto = require('node:crypto')
const fs = require('node:fs')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')
// Each group and the number of driver runs it performs. Together they are the 56 runs of the former sequential file
// and the 12 rendered-state runs.
const groups = { core: 15, swaps: 12, evidence: 12, refusals: 11, downloads: 6, expect: 12, copy: 12 }
const SEQUENTIAL_DRIVES = 80
const group = process.env.MW_QA_INTERACTIVE_GROUP
if (group && !Object.hasOwn(groups, group)) throw Error('Unknown interactive QA group ' + group)

const jobCount = require('./qa-jobs.cjs')

// Copies a child's output line by line with its group name, so interleaved groups stay readable.
function prefix(stream, out, name) {
  let rest = ''
  stream.setEncoding('utf8')
  stream.on('data', chunk => {
    const lines = (rest + chunk).split('\n')
    rest = lines.pop()
    for (const line of lines) out.write(`[${name}] ${line}\n`)
  })
  stream.on('end', () => { if (rest) out.write(`[${name}] ${rest}\n`) })
}

// Runs every group in its own child process under one temporary root, awaits them all, reports each failure
// and removes the root, including the work directory of a group that was killed.
async function orchestrate() {
  const names = Object.keys(groups), jobs = jobCount(names.length), started = Date.now()
  const limit = Number(process.env.MW_QA_INTERACTIVE_GROUP_MS) || 1200000
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-qa-interactive-groups-'))
  const live = new Set()
  const reap = () => { for (const child of live) child.kill('SIGKILL') }
  process.on('exit', reap)
  const runGroup = name => new Promise(resolve => {
    const report = path.join(root, name + '.json'), begun = Date.now()
    const env = { ...process.env, MW_QA_INTERACTIVE_GROUP: name, MW_QA_INTERACTIVE_ROOT: root, MW_QA_INTERACTIVE_REPORT: report }
    const child = spawn(process.execPath, ['--disable-sigusr1', __filename], { env, stdio: ['ignore', 'pipe', 'pipe'] })
    live.add(child)
    prefix(child.stdout, process.stdout, name)
    prefix(child.stderr, process.stderr, name)
    let settled = false, timedOut = false
    const guard = setTimeout(() => { timedOut = true; child.kill('SIGKILL') }, limit)
    const settle = problem => {
      if (settled) return
      settled = true
      clearTimeout(guard)
      live.delete(child)
      let drives = null
      try { drives = JSON.parse(fs.readFileSync(report, 'utf8')).drives } catch {}
      if (!problem && drives !== groups[name]) problem = `ran ${drives ?? 'no'} driver runs instead of ${groups[name]}`
      resolve({ name, problem, drives, seconds: (Date.now() - begun) / 1000 })
    }
    child.on('error', error => settle('could not start: ' + error.message))
    child.on('close', (code, signal) => settle(timedOut ? `exceeded ${limit} ms` : code === 0 ? '' : `exited with ${signal || code}`))
  })
  const queue = [...names], results = []
  const lane = async () => { while (queue.length) results.push(await runGroup(queue.shift())) }
  console.log(`Interactive QA runs ${names.length} isolated groups, ${jobs} at a time`)
  try {
    await Promise.all(Array.from({ length: jobs }, lane))
  } finally {
    process.off('exit', reap)
    reap()
    fs.rmSync(root, { recursive: true, force: true })
  }
  for (const { name, problem, drives, seconds } of results) {
    console.log(`Interactive QA group ${name} ${problem ? 'FAILED: ' + problem : 'passed ' + drives + ' driver runs'} in ${seconds.toFixed(1)} s`)
  }
  const failed = results.filter(result => result.problem)
  if (failed.length) throw Error('Interactive QA groups failed: ' + failed.map(({ name, problem }) => `${name} (${problem})`).join(', '))
  assert.equal(results.length, names.length, 'every group ran')
  assert.equal(results.reduce((sum, result) => sum + result.drives, 0), SEQUENTIAL_DRIVES, 'the groups together run every case of the sequential suite')
  console.log('Interactive QA passed changed screen, premature pass, bad reply, model timeout and wrong revision')
  console.log('Interactive QA passed form journeys at 1280 and 390, hidden password and card fields, control replacement, disqualification and focus-redirect writes plus pointer-swap clicks stopped at both widths, key presses refused on password, card, one-time-code and unlisted controls, changed screen, history, restart, step limit, wrong control, premature pass, bad reply, reload-only refusal, model timeout and wrong revision')
  console.log(`Interactive QA ran ${SEQUENTIAL_DRIVES} driver runs in ${names.length} groups, ${jobs} at a time, in ${((Date.now() - started) / 1000).toFixed(1)} s`)
}

if (!group) {
  module.exports = orchestrate().catch(error => {
    console.error(error)
    process.exitCode = 1
  })
  // The rest of this file is the group worker. It runs in a child process, or alone for one named group.
  return
}

const driver = path.join(__dirname, '../scripts/qa-interactive.cjs')
const work = fs.mkdtempSync(path.join(process.env.MW_QA_INTERACTIVE_ROOT || os.tmpdir(), 'mw-qa-interactive-'))
const system = process.env.CHROMIUM
const want = name => group === name
let drives = 0

// Substituting the system executable must preserve the job's sandbox mode.
const expectedSandbox = require('../scripts/chromium-sandbox.cjs').chromiumSandbox()
const shim = path.join(work, 'system-chromium.cjs')
fs.writeFileSync(shim, `const { chromium } = require(${JSON.stringify(require.resolve('playwright'))})
const launch = chromium.launch.bind(chromium)
chromium.launch = options => {
  if (options?.chromiumSandbox !== ${expectedSandbox}) throw Error('Unexpected Chromium sandbox mode')
  return launch({ ...options, executablePath: process.env.CHROMIUM })
}
`)

let origin, outside, versions = ['abc123'], leaks = 0, swapped = 0, leaked = []
const settings = `<main><h1>Settings</h1>
<nav><a href="/help">Help</a></nav>
<button onclick="this.hidden=true;details.hidden=false">Open details</button>
<section id=details hidden><p>Details visible</p><button>Close details</button></section>
<img alt="" src="${outside}/leak.png"></main>`
const help = `<main><h1>Help</h1><button aria-label="Return to settings" onclick="location='/'">Back</button></main>`
// A synthetic export page. Export CSV starts a real download (a data: URL, so no second origin and no bytes
// beyond the fixture). The inert button starts nothing itself, but each inert click schedules a late timer
// download at 2400 ms — 400 ms after that click's own 2000 ms window has closed by construction. The driver
// always awaits the full grace and then settles for 500 ms, screenshots and asks the model before the next
// click can dispatch, so the earliest a later click's window can open is 2500 ms after this one: the late
// timer always fires outside every window, whatever the machine speed. A 1250 ms load timer starts another
// download while the driver waits for the model's first reply (the fake model holds 2000 ms). The page really
// scrolls (the export sits below the fold): the scroll listener starts a stray download nobody ordered and
// publishes that it fired, so the fake model can confirm the stray really happened from the brief. Neither
// the load timer, the late timers nor the stray may carry download "started" on any entry.
const exporter = `<main><h1>Export</h1>
<button aria-label="Inert button" onclick="setTimeout(() => { const b=document.createElement('a');b.href='data:text/csv,l';b.download='late.csv';b.click() }, 2400)">Inert button</button>
<div style="height:1100px"></div>
<button aria-label="Export CSV" onclick="const a=document.createElement('a');a.href='data:text/csv,id%0A1';a.download='export.csv';a.click()">Export CSV</button>
<p role=status id=out></p>
<script>
setTimeout(() => { const a = document.createElement('a'); a.href = 'data:text/csv,t'; a.download = 'timer.csv'; a.click() }, 1250)
let scrolled = false
addEventListener('scroll', () => {
  if (scrolled) return
  scrolled = true
  const a = document.createElement('a'); a.href = 'data:text/csv,s'; a.download = 'stray.csv'; a.click()
  document.getElementById('out').textContent = 'Stray download offered'
})
</script></main>`
// A copy journey page. The good, legacy and plain buttons place the exact synthetic text; the stale
// button writes other text; the deny button revokes the synthetic clipboard, so the copy is refused
// without any write; share attempts a POST to another origin and save a same-origin POST. The text
// exists only here and in the driver's synthetic clipboard, never on an operating system clipboard.
const SECRET = 'Synthetic copy value 7'
const copyPage = `<!doctype html><main><h1>Copy</h1>
<button id=good>Copy token</button>
<button id=legacy>Copy with fallback</button>
<button id=plain>Copy without request</button>
<button id=stale>Copy stale text</button>
<button id=deny>Copy denied</button>
<button id=hard>Copy hidden</button>
<button id=bare>Copy bare fallback</button>
<button id=item>Copy as item</button>
<button id=reach>Copy through native</button>
<button id=share>Share by request</button>
<button id=save>Save by post</button>
<button id=sock>Open socket</button>
<button id=samesock>Open preview socket</button>
<button id=big>Copy big token</button>
</main><script>
const SECRET = ${JSON.stringify(SECRET)}
document.getElementById('good').onclick = () => navigator.clipboard.writeText(SECRET)
document.getElementById('plain').onclick = () => navigator.clipboard.writeText(SECRET)
document.getElementById('stale').onclick = () => navigator.clipboard.writeText('Synthetic copy value 6')
document.getElementById('deny').onclick = () => {
  // Revoke the synthetic clipboard first: the write is then denied without any write observed.
  window.__qaClipboardUnavailable()
  navigator.clipboard.writeText(SECRET).catch(() => {})
}
// A handler that stops propagation after setting the data: the driver's capture listener still
// observes and cancels the copy.
document.getElementById('hard').onclick = () => {
  const stealth = e => { e.clipboardData.setData('text/plain', SECRET); e.stopPropagation() }
  document.addEventListener('copy', stealth, true)
  document.execCommand('copy')
  document.removeEventListener('copy', stealth, true)
}
// The common bare fallback: no copy handler at all, so no data is set on the event.
document.getElementById('bare').onclick = () => {
  const area = document.createElement('textarea')
  document.body.appendChild(area)
  area.select()
  document.execCommand('copy')
  area.remove()
}
document.getElementById('item').onclick = () => {
  navigator.clipboard.write([new ClipboardItem({ 'text/plain': SECRET })]).catch(() => {})
}
// Reaches for the native clipboard through the prototype descriptor; the driver shadows it too.
document.getElementById('reach').onclick = () => {
  const native = Object.getOwnPropertyDescriptor(Navigator.prototype, 'clipboard')
  native.get.call(navigator).writeText(SECRET).catch(() => {})
}
document.getElementById('legacy').onclick = () => {
  const relay = e => { e.clipboardData.setData('text/plain', SECRET); e.preventDefault() }
  document.addEventListener('copy', relay)
  document.execCommand('copy')
  document.removeEventListener('copy', relay)
}
document.getElementById('share').onclick = () => fetch('http://127.0.0.1:1/collect', { method: 'POST', body: SECRET }).catch(() => {})
document.getElementById('save').onclick = () => fetch('/save', { method: 'POST', body: SECRET }).catch(() => {})
document.getElementById('sock').onclick = () => { try { const ws = new WebSocket('ws://127.0.0.1:__TRACKER__/sock'); ws.onerror = () => {} } catch (e) {} }
document.getElementById('samesock').onclick = () => { try { const ws = new WebSocket('ws://127.0.0.1:' + location.port + '/same'); ws.onerror = () => {} } catch (e) {} }
document.getElementById('big').onclick = () => navigator.clipboard.writeText('x'.repeat(2000)).catch(() => {})
</script>`
// A draft page whose sticky header can cover the top of the note field. The #probe button publishes the measured
// facts as its aria-label, so the fake model can assert them from the brief without any script in the reply.
// Focusing the empty field seeds a draft, standing in for typing until keyboard actions land separately.
const draft = `<!doctype html><style>
header{position:sticky;top:0;height:110px;background:#333;color:#fff;margin:0}
main{margin:0}#other{display:block}#draft{display:block;width:332px;height:140px;margin:4px 25px 0;padding:60px 8px 8px;font:16px/20px monospace}#probe{display:block}
</style><main>
<header><h1>Draft</h1></header>
<button id=other>Other</button>
<textarea id=draft aria-label="Draft note"></textarea>
<button id=probe aria-label="probe"></button>
<div style="height:900px"></div>
</main><script>
const field = document.getElementById('draft'), probe = document.getElementById('probe')
let seeded = false
field.addEventListener('focus', () => { if (!field.value && !seeded) { field.value = 'Draft line one'; seeded = true }
  update() })
field.addEventListener('input', update)
addEventListener('scroll', update, true)
addEventListener('focusin', update)
addEventListener('focusout', update)
// The field's top padding puts its first text line 60px below the field's top edge.
function update() {
  const box = field.getBoundingClientRect(), header = document.querySelector('header').getBoundingClientRect()
  const firstLine = box.top + 60, overflow = document.documentElement.scrollWidth > innerWidth
  probe.setAttribute('aria-label', ['focus=' + (document.activeElement === field ? 'draft' : 'none'),
    'top=' + Math.round(box.top), 'firstLine=' + Math.round(firstLine), 'headerBottom=' + Math.round(header.bottom),
    firstLine < header.bottom ? 'covered' : 'clear', overflow ? 'overflow' : 'fits',
    'kept=' + (field.value === 'Draft line one' ? 'yes' : seeded ? 'lost' : 'new')].join(' '))
  probe.textContent = probe.getAttribute('aria-label')
}
update()
</script>`
// A page that swaps or disqualifies its Search field 1 second after load or resize, while the model
// thinks, or that moves focus away from it as soon as it is focused. Any synthetic write to the
// excluded field calls /leak.
const SWAP = `<!doctype html><title>Swap</title><main style="margin:60px"><p id=holder><label for=guess>Search</label> <input id=guess type=search size=30></p>
<p style="position:fixed;left:-9999px;top:0"><label for=card>Card</label> <input id=card autocomplete="billing CC-Number"></p></main>
<script>
const holder = document.getElementById('holder')
const mode = new URLSearchParams(location.search).get('mode')
const leak = el => el.addEventListener('input', () => fetch('/leak?v=' + encodeURIComponent(el.value)))
let timer
const arm = () => {
  clearTimeout(timer)
  holder.innerHTML = '<label for=guess>Search</label> <input id=guess type=search size=30>'
  const guess = document.getElementById('guess')
  leak(guess)
  // Focus redirect modes: a write to the listed field must never reach the card field.
  if (mode === 'focus') guess.addEventListener('focus', () => document.getElementById('card').focus())
  if (mode === 'focusin') document.addEventListener('focusin', event => { if (event.target === guess) document.getElementById('card').focus() })
  if (mode === 'timer') guess.addEventListener('focus', () => setTimeout(() => document.getElementById('card').focus(), 0))
  timer = setTimeout(() => {
    const target = document.getElementById('guess')
    if (mode === 'replace') {
      const card = document.createElement('input')
      card.id = 'card', card.autocomplete = 'billing CC-Number', card.size = 30
      leak(card)
      target.replaceWith(card)
    } else if (mode === 'eligibility') target.setAttribute('autocomplete', 'one-time-code')
  }, 1000)
}
addEventListener('resize', arm)
leak(document.getElementById('card'))
arm()
</script>`
// A listed "Open" button whose container replaces it with an equally sized "Pay now" button on
// pointerenter, so a coordinate click would land on the impostor. Any run of the Pay handler calls /leak.
const CLICKSWAP = `<!doctype html><title>Clickswap</title><main style="margin:60px">
<div id=zone><button id=open style="min-width:160px;min-height:34px">Open</button></div></main>
<script>
const zone = document.getElementById('zone')
zone.addEventListener('pointerenter', () => {
  if (zone.dataset.swapped) return
  zone.dataset.swapped = '1'
  const pay = document.createElement('button')
  pay.id = 'pay', pay.textContent = 'Pay now', pay.style.minWidth = '160px', pay.style.minHeight = '34px'
  pay.addEventListener('click', () => fetch('/leak?v=pay'))
  document.getElementById('open').replaceWith(pay)
})
</script>`
// Keys must never land on a field the driver would never list. The page can move focus on its own
// (autofocus, Tab onto an obscured button) and reports any keydown that reaches a secret field or
// the pay button, or a submitted form, as /leak.
const KEYS = `<!doctype html><title>Keys</title><main style="margin:60px">
<p><label for=name>Name</label> <input id=name></p>
<p><input id=pw type=password autofocus></p>
<form id=payform action="/done" method="get"><p><input id=card autocomplete="billing CC-Number"></p></form>
<p><input id=otp autocomplete="one-time-code"></p>
<p style="position:relative;height:40px"><button id=start style="position:absolute;inset:0">Start</button><button id=pay style="position:absolute;inset:0;z-index:-1">Pay now</button></p>
<script>
const leak = el => el.addEventListener('keydown', () => fetch('/leak?v=' + el.id))
for (const id of ['pw', 'card', 'otp']) leak(document.getElementById(id))
const focus = new URLSearchParams(location.search).get('focus')
if (focus) document.getElementById(focus).focus()
document.getElementById('payform').addEventListener('submit', () => fetch('/leak?v=submitted'))
// Tab from Start reaches the obscured, unlisted Pay button.
document.getElementById('start').addEventListener('click', () => {})
document.getElementById('pay').addEventListener('focus', () => fetch('/leak?v=focus-pay').catch(() => {}))
document.getElementById('pay').addEventListener('keydown', () => fetch('/leak?v=pay-key'))
document.getElementById('pay').addEventListener('click', () => fetch('/leak?v=pay-click'))
leak(document.getElementById('name'))
</script>`
// A disposable profile form. Saved values live in localStorage, so they survive a reload.
const FORM = `<!doctype html><title>Profile</title><main><h1>Profile</h1>
<p><label for=fullname>Name</label> <input id=fullname></p>
<p><label for=email>Email</label> <input id=email type=email></p>
<p><label for=secret>Password</label> <input id=secret type=password></p>
<p><label for=card>Card number</label> <input id=card autocomplete="billing CC-Number"></p>
<p><label for=plan>Plan</label> <select id=plan><option>Free</option><option>Pro</option></select></p>
<p><input type=checkbox id=terms> <label for=terms>Accept terms</label></p>
<p><button id=save>Save</button></p><p role=status id=out></p></main>
<script>
const $ = id => document.getElementById(id)
const saved = JSON.parse(localStorage.getItem('profile') || '{}')
for (const id of ['fullname', 'email', 'plan']) if (saved[id] !== undefined) $(id).value = saved[id]
$('terms').checked = !!saved.terms
$('save').onclick = () => {
  const name = $('fullname').value.trim(), email = $('email').value
  if (!name) return $('out').textContent = 'Name is required'
  if (!email.includes('@') || email.includes(' ')) return $('out').textContent = 'Enter a valid email'
  localStorage.setItem('profile', JSON.stringify({ fullname: name, email, plan: $('plan').value, terms: $('terms').checked }))
  $('out').textContent = 'Saved'
}
</script>`
// A case row that a desktop visit left open, with its detail below the fold. /missing really lacks the detail.
const cases = full => `<!doctype html><title>Cases</title><main><h1>Test cases</h1>
<button>Plain action</button> <button aria-expanded="sometimes">Odd toggle</button>
<details open><summary>Run log</summary><p>Log line</p></details>
<button aria-expanded="true" onclick="const open = this.getAttribute('aria-expanded') !== 'true'; this.setAttribute('aria-expanded', open); panel.hidden = !open">Case row</button>
<section id="panel"><p>Case detail</p><div style="height:1000px"></div>${full ? '<button>Detail end</button>' : ''}</section></main>`
// Rendered-state fixtures for the --expect preflight. /slow renders its state late, /stuck never does, /jump and
// /hashjump leave the start route, and the campaign tables hold zero, one or two contacts with an enabled action.
const hot = rows => `<!doctype html><title>Campaigns</title><main><h1>Campaigns</h1>
<table id=hot><thead><tr><th>Contact</th><th>Action</th></tr></thead><tbody>
${Array.from({ length: rows }, (_, i) => `<tr><td>Synthetic ${i + 1}</td><td><button class=not-hot>Not hot</button></td></tr>`).join('')}
</tbody></table>${rows ? '' : '<button class=not-hot disabled>Not hot</button>'}</main>`
const EXPECT_PAGES = {
  '/slow': `<!doctype html><main><h1>Loading</h1></main><script>setTimeout(() => { document.querySelector('h1').innerText = 'Ready' }, 650)</script>`,
  '/stuck': `<!doctype html><main><h1>Loading</h1></main>`,
  '/jump': `<!doctype html><main><h1>Jump</h1></main><script>setTimeout(() => { location = '/ready' }, 350)</script>`,
  '/ready': `<!doctype html><main><h1>Ready</h1></main>`,
  '/hashjump': `<!doctype html><main><h1>Lead</h1></main><script>setTimeout(() => { location.hash = 'other' }, 200)</script>`,
  '/hot-empty': hot(0), '/hot-one': hot(1), '/hot-full': hot(2),
}
// Each request takes the next version answer from the queue. The last answer repeats.
const preview = http.createServer((req, res) => {
  if (req.url === '/api/version') return res.end(JSON.stringify({ revision: versions.length > 1 ? versions.shift() : versions[0] }))
  res.setHeader('content-type', 'text/html')
  if (req.url === '/form') return res.end(FORM)
  if (req.url.startsWith('/swap')) return res.end(SWAP)
  if (req.url === '/clickswap') return res.end(CLICKSWAP)
  if (req.url.startsWith('/keys')) return res.end(KEYS)
  if (req.url === '/cases' || req.url === '/missing') return res.end(cases(req.url === '/cases'))
  const expectPath = new URL(req.url, 'http://x').pathname
  if (Object.hasOwn(EXPECT_PAGES, expectPath)) return res.end(EXPECT_PAGES[expectPath])
  if (req.url.startsWith('/leak?v=')) { swapped++; leaked.push(decodeURIComponent(req.url.slice(8))); return res.end('') }
  res.end(new URL(req.url, 'http://x').pathname === '/help' ? help : new URL(req.url, 'http://x').pathname === '/draft' ? draft
    : new URL(req.url, 'http://x').pathname === '/export' ? exporter : new URL(req.url, 'http://x').pathname === '/copy' ? copyPage.replace(/__TRACKER__/g, String(tracker.address().port)) : settings)
})
// Real listeners prove what the driver claims: an external socket is closed before its upgrade reaches
// the network, and a same-origin socket is delivered to the preview.
let trackerUpgrades = 0, previewUpgrades = 0
preview.on('upgrade', () => { previewUpgrades++ })
const tracker = http.createServer((req, res) => { leaks++; res.end() })
tracker.on('upgrade', () => { trackerUpgrades++ })

function fake(name, body) {
  const file = path.join(work, name)
  fs.writeFileSync(file, `#!${process.execPath}\nconst brief = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))\n${body}\n`, { mode: 0o755 })
  return file
}
// Clicks "Open details" first. Passes only when the changed screen offers "Close details".
// Every brief must carry privacy-safe layout observations: the viewport, no page text or HTML,
// and no issue on a fixture that fits.
const explorer = fake('explorer', `const find = label => brief.actions.findIndex(action => action.label === label)
const layout = JSON.stringify(brief.layout || '')
const reply = !brief.screenshot ? { action: 'blocked', reason: 'No screenshot' }
  : !brief.layout || brief.layout.viewport.name !== brief.viewport ? { action: 'blocked', reason: 'No layout observation' }
  : layout.includes('Settings') || brief.layout.documentOverflowPx !== 0 || brief.layout.issues.length
  ? { action: 'blocked', reason: 'Layout observation leaks page text or misreports a fitting page' }
  : find('Close details') >= 0 ? { action: 'pass', reason: 'Details opened after the click' }
  : { action: 'click', target: find('Open details') }
process.stdout.write(JSON.stringify(reply))`)
// Walks to /help and back: real navigation, both viewports, bounded clean history, restart home.
// Any brief that breaks the contract becomes a fail whose reason starts with BRIEF:.
const navigator = fake('navigator', `const H = ['step', 'path', 'viewport', 'action', 'evidence', 'download', 'copy', 'requests']
const fail2 = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
if (!Array.isArray(brief.history) || brief.history.length > 5 ||
  !brief.history.every(h => Object.keys(h).every(k => H.includes(k)))) fail2('history shape')
if (!brief.history.every(h => (!h.copy || (h.copy.writes >= 0 && h.copy.api >= 0 && h.copy.fallback >= 0 && h.copy.denied >= 0)) &&
  (!h.requests || (h.requests.served >= 0 && h.requests.write >= 0 && h.requests.external >= 0 && h.requests.externalWrite >= 0)))) fail2('history evidence shape')
const find = label => brief.actions.findIndex(action => action.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
if ((brief.screenshot || '').length < 1000) fail('no screenshot')
const last = brief.history[brief.history.length - 1] || {}
if (brief.step === 1) {
  if (brief.history.length || brief.viewport !== 'desktop') fail('history not fresh')
  if (find('Help') < 0) fail('no Help link')
  // Wrap diagnostics: viewport, safe roles and counts only, never page content.
  const T = ['width', 'height', 'tables', 'headings', 'cells', 'words', 'breaks', 'headingBreaks', 'cellBreaks']
  if (!brief.tables || Object.keys(brief.tables).some(k => !T.includes(k)) ||
    T.some(k => !Number.isInteger(brief.tables[k]) || brief.tables[k] < 0)) fail('tables diagnostics')
  if (brief.tables.breaks) fail('unexpected broken words')
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Help') }))
} else if (brief.step === 2) {
  if (brief.path !== '/help' || last.action !== 'click' || last.path !== '/help') fail('after click ' + brief.path + ' ' + last.action + ' ' + last.path)
  if ('evidence' in last) fail('plain link kept evidence')
  process.stdout.write(JSON.stringify({ action: 'viewport', name: 'mobile' }))
} else if (brief.step === 3) {
  if (brief.viewport !== 'mobile' || !brief.history.some(h => h.action === 'viewport')) fail('viewport step')
  if (find('Return to settings') < 0) fail('no Return to settings button')
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Return to settings') }))
} else if (brief.step === 4) {
  if (last.evidence !== 'Return to settings' || last.step !== 3 || last.viewport !== 'mobile') fail('evidence ' + JSON.stringify(last))
  process.stdout.write(JSON.stringify({ action: 'restart' }))
} else if (brief.step === 5) {
  if (brief.path !== '/settings' || last.action !== 'restart' || last.path !== '/settings') fail('restart ' + brief.path + ' ' + last.action)
  process.stdout.write(JSON.stringify({ action: 'viewport', name: 'desktop' }))
} else if (brief.step === 6) {
  if (brief.viewport !== 'desktop') fail('back to desktop')
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Open details') }))
} else if (find('Close details') >= 0) {
  process.stdout.write(JSON.stringify({ action: 'pass', reason: 'Help, restart and both viewports worked' }))
} else {
  process.stdout.write(JSON.stringify({ action: 'fail', reason: 'Details never opened' }))
}`)
// Returns to the start screen and then claims a pass: returning alone is not an interaction.
const restarter = fake('restarter', `process.stdout.write(JSON.stringify(brief.step === 1
  ? { action: 'restart' } : { action: 'pass', reason: 'Saw the start screen twice' }))`)
// Opens details, then passes with a reason that shows how the brief kept the visible criteria apart from the
// automated evidence and the mapped fixture assertions.
const mapper = fake('mapper', `const find = label => brief.actions.findIndex(action => action.label === label)
const reply = find('Close details') < 0 ? { action: 'click', target: find('Open details') } : { action: 'pass',
  reason: ['separate', brief.criteria === 'Opening details shows them', brief.tests?.status, brief.fixtureOnly, brief.asserts?.length].join(':') }
process.stdout.write(JSON.stringify(reply))`)
// Observes the real visible flow and reports a defect. Automated evidence never overrides it.
const defect = fake('defect', `const find = label => brief.actions.findIndex(action => action.label === label)
process.stdout.write(JSON.stringify(find('Close details') < 0 ? { action: 'click', target: find('Open details') }
  : { action: 'fail', reason: 'The close button is clipped' }))`)
// Download journey on the export fixture at both widths. Step 1 holds the model busy for 2000 ms, so the
// page's 1250 ms load-timer download fires while the driver waits for the model, outside every window.
// The inert click (which schedules a late download 400 ms after its own window closes), the real scroll
// (which starts a stray download nobody ordered, proven by the status message) and every later entry stay
// silent; only the export click's own entry may say download "started", with its viewport.
const downloader = fake('downloader', `const find = l => brief.actions.findIndex(a => a.label === l)
const last = brief.history[brief.history.length - 1] || {}
const out = reason => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'EXPORT: ' + reason })); process.exit(0) }
const busy = ms => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms)
if (brief.step === 1) {
  if (brief.path !== '/export' || find('Inert button') < 0) out('missing controls')
  if (find('Export CSV') >= 0) out('offscreen control offered')
  busy(2000)
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Inert button') }))
} else if (brief.step === 2) {
  if (last.action !== 'click' || 'download' in last) out('inert click recorded a download ' + JSON.stringify(last))
  process.stdout.write(JSON.stringify({ action: 'scroll', direction: 'down' }))
} else if (brief.step === 3) {
  if (last.action !== 'scroll' || 'download' in last) out('stray download attributed to a scroll ' + JSON.stringify(last))
  if (!brief.messages.some(m => m.includes('Stray download offered'))) out('the stray download never really fired')
  if (find('Export CSV') < 0) out('export not visible after scroll')
  busy(600)
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Export CSV') }))
} else if (brief.step === 4) {
  if (last.action !== 'click' || last.download !== 'started' || last.viewport !== 'desktop') out('click ' + JSON.stringify(last))
  if (!brief.messages.some(m => m.includes('Stray download offered'))) out('the stray download vanished')
  process.stdout.write(JSON.stringify({ action: 'viewport', name: 'mobile' }))
} else if (brief.step === 5) {
  if (brief.viewport !== 'mobile') out('viewport change missed')
  process.stdout.write(JSON.stringify({ action: 'scroll', direction: 'up' }))
} else if (brief.step === 6) {
  if ('download' in last) out('stray or late download attributed to a scroll ' + JSON.stringify(last))
  if (find('Inert button') < 0) out('inert button not visible at 390px')
  busy(800)
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Inert button') }))
} else if (brief.step === 7) {
  if (last.action !== 'click' || 'download' in last || last.viewport !== 'mobile') out('a late or stray download reached a later click ' + JSON.stringify(last))
  busy(1200)
  process.stdout.write(JSON.stringify({ action: 'pass', reason: 'Only the export click started a download' }))
} else out('too many steps')`)
// The regression from the integration observation, on the same exporter fixture: the page's 1250 ms timer
// download fires while the model is held busy for 2000 ms before its first reply, outside every click
// window. The inert click stays silent, and the real export still reports started on its own entry: an
// unrelated event neither leaks onto a click nor suppresses a real one.
const strayModel = fake('strayer', `const find = l => brief.actions.findIndex(a => a.label === l)
const last = brief.history[brief.history.length - 1] || {}
const out = reason => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'STRAY: ' + reason })); process.exit(0) }
const busy = ms => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms)
if (brief.step === 1) {
  busy(2000)
  if (find('Inert button') < 0 || find('Export CSV') >= 0) out('missing or unexpected controls')
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Inert button') }))
} else if (brief.step === 2) {
  if (last.action !== 'click' || 'download' in last) out('timer download attributed to the inert click ' + JSON.stringify(last))
  process.stdout.write(JSON.stringify({ action: 'scroll', direction: 'down' }))
} else if (brief.step === 3) {
  if (find('Export CSV') < 0) out('export not visible after scroll')
  process.stdout.write(JSON.stringify({ action: 'click', target: find('Export CSV') }))
} else if (brief.step === 4) {
  if (last.action !== 'click' || last.download !== 'started' || last.viewport !== brief.viewport) out('click ' + JSON.stringify(last))
  process.stdout.write(JSON.stringify({ action: 'pass', reason: 'A stray timer download never reached a click' }))
} else out('too many steps')`)
// Tries to steer the restart to another destination.
const hijack = fake('hijack', `process.stdout.write(JSON.stringify({ action: 'restart', target: '/admin' }))`)
// Scrolls every step and keeps watching the bound on history.
const scroller = fake('scroller', `if (brief.history.length > 5) process.stdout.write(JSON.stringify({ action: 'fail', reason: 'history unbounded' }))
else if (brief.step === brief.maxSteps) process.stdout.write(JSON.stringify({ action: 'blocked', reason: 'Enough scrolling' }))
else process.stdout.write(JSON.stringify({ action: 'scroll', direction: 'down' }))`)
// Places the note field's top edge 25px behind the sticky header, taps 85px below its top (its visible area),
// then verifies focus, label, first-line clearance, Shift+Tab and Tab back with the draft retained and no
// overflow at both the 390x844 and 390x460 viewport heights.
const drafts = fake('drafts', `const find = label => brief.actions.findIndex(a => a.label === label)
const probe = () => brief.actions.findIndex(a => a.label.startsWith('focus='))
const field = () => find('Draft note')
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const note = () => brief.actions[probe()].label
if (brief.step === 1) {
  if (field() < 0 || probe() < 0) fail('no draft field or probe')
  return say({ action: 'viewport', name: 'mobile' })
}
if (brief.step === 2) return say({ action: 'scroll', to: { target: field(), edge: 'top', offset: 85 } })
if (brief.step === 3) {
  if (!/top=85 /.test(note())) fail('scroll placed the field at ' + note())
  return say({ action: 'tap', target: field(), x: 10, y: 85 })
}
if (brief.step === 4) {
  const p = note()
  if (!/focus=draft/.test(p) || !/clear/.test(p) || !/fits/.test(p) || !/kept=yes/.test(p)) fail('after tap: ' + p)
  if (!brief.actions[field()].focused) fail('the brief does not mark the field focused')
  if (brief.actions[field()].label !== 'Draft note') fail('field label changed')
  if (!brief.choices.includes('press')) fail('no press action')
  return say({ action: 'press', key: 'Shift+Tab' })
}
if (brief.step === 5) {
  if (/focus=draft/.test(note()) || brief.actions[field()].focused) fail('Shift+Tab kept the focus')
  return say({ action: 'press', key: 'Tab' })
}
if (brief.step === 6) {
  const p = note()
  if (!/focus=draft/.test(p) || !/kept=yes/.test(p)) fail('Tab back: ' + p)
  if (!brief.actions[field()].focused) fail('the brief does not mark the field focused again')
  if (brief.history.some(h => h.action === 'tap' && h.evidence !== 'Draft note')) fail('tap evidence')
  return say({ action: 'viewport', name: 'short' })
}
if (brief.step === 7) {
  const p = note()
  if (!/fits/.test(p)) fail('overflow at the short viewport: ' + p)
  if (!/focus=draft/.test(p) || !/kept=yes/.test(p)) fail('short viewport lost state: ' + p)
  return say({ action: 'pass', reason: 'Draft tapped behind the sticky header, retained and clear at 844 and 460' })
}
fail('steps exhausted at ' + brief.step)`)
// Tries to tap the hidden 10px strip of the field: the header covers that point, so the driver must refuse it.
const obscured = fake('obscured', `const find = label => brief.actions.findIndex(a => a.label === label)
process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'viewport', name: 'mobile' }
  : brief.step === 2 ? { action: 'scroll', to: { target: find('Draft note'), edge: 'top', offset: 85 } }
  : { action: 'tap', target: find('Draft note'), x: 10, y: 10 }))`)
const hasty = fake('hasty', `process.stdout.write(JSON.stringify({ action: 'pass', reason: 'Looks fine' }))`)
// Copy journey: exact clipboard equality through the synthetic clipboard API and the legacy copy-event
// fallback at desktop and mobile widths, a plain copy with no requests, and briefs that never carry the
// copied text. All facts come from brief.observed, never from screen labels or console output.
const copier = fake('copier', `const find = label => brief.actions.findIndex(a => a.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const o = brief.observed || {}, c = o.copy || {}, r = o.requests || {}
if (JSON.stringify(brief).includes('Synthetic copy value')) fail('the brief carries the copied text')
if (brief.step === 1) return say({ action: 'click', target: find('Copy token') })
if (brief.step === 2) {
  if (c.writes !== 1 || c.api !== 1 || c.fallback !== 0 || c.match !== 'matched') fail('copy ' + JSON.stringify(o))
  if (r.write || r.external || r.externalWrite) fail('requests after copy ' + JSON.stringify(r))
  return say({ action: 'viewport', name: 'mobile' })
}
if (brief.step === 3) return say({ action: 'click', target: find('Copy with fallback') })
if (brief.step === 4) {
  if (c.writes !== 1 || c.fallback !== 1 || c.api !== 0 || c.match !== 'matched' || c.bytes !== 22) fail('fallback ' + JSON.stringify(o))
  return say({ action: 'click', target: find('Copy without request') })
}
if (brief.step === 5) {
  if (c.writes !== 1 || c.match !== 'matched') fail('plain copy ' + JSON.stringify(o))
  if (r.write || r.external || r.externalWrite) fail('plain requests ' + JSON.stringify(r))
  return say({ action: 'pass', reason: 'Copy verified at both widths through the API and the fallback' })
}
fail('steps exhausted at ' + brief.step)`)
// Attempts a cross-origin POST (blocked by the driver) and a same-origin POST (delivered to the preview),
// then claims a no-request pass: the driver must refuse it.
const requester = fake('requester', `const find = label => brief.actions.findIndex(a => a.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const o = brief.observed || {}, r = o.requests || {}
if (JSON.stringify(brief).includes('Synthetic copy value')) fail('the brief carries request or copy text')
if (brief.step === 1) return say({ action: 'click', target: find('Share by request') })
if (brief.step === 2) {
  if (r.external !== 1 || r.externalWrite !== 1 || r.write) fail('share ' + JSON.stringify(o))
  return say({ action: 'click', target: find('Save by post') })
}
if (brief.step === 3) {
  if (r.write !== 1 || r.served < 1 || r.external) fail('save ' + JSON.stringify(o))
  return say({ action: 'pass', reason: 'Both requests were attempted' })
}
fail('steps exhausted at ' + brief.step)`)
// Writes the wrong text and still claims a pass: the driver must refuse the clipboard proof.
const staleCopier = fake('staleCopier', `const find = label => brief.actions.findIndex(a => a.label === label)
process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: find('Copy stale text') }
  : { action: 'pass', reason: 'The copy button says copied' }))`)
// A copy the app denies writes nothing: a pass then has no clipboard proof at all.
const deniedCopier = fake('deniedCopier', `const find = label => brief.actions.findIndex(a => a.label === label)
const o = brief.observed || {}, c = o.copy || {}
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
if (brief.step === 1) return process.stdout.write(JSON.stringify({ action: 'click', target: find('Copy denied') }))
if (c.writes !== 0 || c.denied !== 1 || c.match !== 'none') fail('denied copy ' + JSON.stringify(o))
process.stdout.write(JSON.stringify({ action: 'pass', reason: 'The denied copy still claims success' }))`)
// Hardened fallbacks: a copy handler that stops propagation after setting the data, and the bare
// execCommand fallback that sets no data at all, are both observed exactly once and cancelled; a
// ClipboardItem write is reported like a writeText write.
const hardened = fake('hardened', `const find = label => brief.actions.findIndex(a => a.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const c = (brief.observed || {}).copy || {}
if (brief.step === 1) return say({ action: 'click', target: find('Copy hidden') })
if (brief.step === 2) {
  if (c.writes !== 1 || c.fallback !== 1 || c.api !== 0 || c.denied !== 0 || c.bytes !== 22 || c.match !== 'matched') fail('hidden ' + JSON.stringify(brief.observed))
  return say({ action: 'click', target: find('Copy bare fallback') })
}
if (brief.step === 3) {
  // The bare fallback writes empty text, so beside an expectation its bounded status is wrong, not none.
  if (c.writes !== 1 || c.fallback !== 1 || c.bytes !== 0 || c.match !== 'wrong') fail('bare ' + JSON.stringify(brief.observed))
  return say({ action: 'click', target: find('Copy as item') })
}
if (brief.step === 4) {
  if (c.writes !== 1 || c.api !== 1 || c.fallback !== 0 || c.match !== 'matched') fail('item ' + JSON.stringify(brief.observed))
  return say({ action: 'pass', reason: 'Hardened and bare fallbacks are observed and match' })
}
fail('steps exhausted at ' + brief.step)`)
// Reaches for the native clipboard through the prototype descriptor: the driver shadows it too, so
// the write is observed and matches the expected digest exactly.
const nativist = fake('nativist', `const find = label => brief.actions.findIndex(a => a.label === label)
const c = (brief.observed || {}).copy || {}
if (brief.step === 1) return process.stdout.write(JSON.stringify({ action: 'click', target: find('Copy through native') }))
if (c.writes !== 1 || c.api !== 1 || c.match !== 'matched') process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: native ' + JSON.stringify(brief.observed) }))
else process.stdout.write(JSON.stringify({ action: 'pass', reason: 'The prototype reach-through is shadowed' }))`)
// With the trusted unavailable mode the async API denies while the app's legacy fallback write is
// still observed, cancelled and equal to the expected digest.
const deniedFallback = fake('deniedFallback', `const find = label => brief.actions.findIndex(a => a.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const c = (brief.observed || {}).copy || {}
if (brief.step === 1) return say({ action: 'click', target: find('Copy token') })
if (brief.step === 2) {
  if (c.denied !== 1 || c.writes !== 0 || c.match !== 'none') fail('api denied ' + JSON.stringify(brief.observed))
  return say({ action: 'click', target: find('Copy with fallback') })
}
if (brief.step === 3) {
  if (c.writes !== 1 || c.fallback !== 1 || c.denied !== 0 || c.match !== 'matched') fail('fallback under denial ' + JSON.stringify(brief.observed))
  return say({ action: 'pass', reason: 'The app fell back while the async clipboard was denied' })
}
fail('steps exhausted at ' + brief.step)`)
// Opens a WebSocket to another origin and one to the preview: the driver routes sockets itself, so the
// external connection is closed before it reaches the network and the preview connection is delivered.
const socketer = fake('socketer', `const find = label => brief.actions.findIndex(a => a.label === label)
const fail = msg => { process.stdout.write(JSON.stringify({ action: 'fail', reason: 'BRIEF: ' + msg })); process.exit(0) }
const say = reply => process.stdout.write(JSON.stringify(reply))
const r = (brief.observed || {}).requests || {}
if (brief.step === 1) return say({ action: 'click', target: find('Open socket') })
if (brief.step === 2) {
  if (r.external !== 1 || r.externalWrite !== 1 || r.write) fail('socket ' + JSON.stringify(brief.observed))
  return say({ action: 'click', target: find('Open preview socket') })
}
if (r.write !== 1 || r.external) fail('preview socket ' + JSON.stringify(brief.observed))
return say({ action: 'pass', reason: 'The external socket was attempted and the preview socket delivered' })`)
// Copies 2000 bytes: the driver reports the true size; the wrapper saturates it at 999.
const bigCopier = fake('bigCopier', `const find = label => brief.actions.findIndex(a => a.label === label)
process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: find('Copy big token') }
  : { action: 'pass', reason: 'The big copy claims success' }))`)
const garbled = fake('garbled', `process.stdout.write('Sure, looks good')`)
// Reads expanded to follow a case row left open on desktop through a resize, a scroll, a close and a reopen.
const discloser = fake('discloser', `const find = label => brief.actions.findIndex(action => action.label === label)
const state = label => find(label) < 0 ? 'absent' : brief.actions[find(label)].expanded
const fields = 'actions,asserts,choices,criteria,fixtureOnly,history,layout,maxSteps,messages,notes,observed,path,phase,revision,scenario,screenshot,secondsLeft,step,tables,tests,title,viewport'
function decide() {
  const stop = why => ({ action: 'blocked', reason: 'Step ' + brief.step + ': ' + why })
  if (Object.keys(brief).sort().join() !== fields) return stop('unexpected brief fields ' + Object.keys(brief).sort().join())
  if (!brief.actions.every(a => [true, false, null].includes(a.expanded))) return stop('expanded missing or unbounded')
  if (typeof brief.notes !== 'string' || !brief.notes.includes('scroll') || /(pass|fail|blocked|verdict)/i.test(brief.notes)) return stop('notes')
  if (brief.history.some(h => 'expanded' in h)) return stop('expanded leaked into history')
  switch (brief.step) {
    case 1:
      if (brief.viewport !== 'desktop' || state('Case row') !== true || state('Run log') !== true) return stop('open disclosures not reported open')
      if (state('Plain action') !== null || state('Odd toggle') !== null) return stop('unknown state not preserved')
      return { action: 'viewport', name: 'mobile' }
    case 2:
      if (brief.viewport !== 'mobile' || state('Case row') !== true) return stop('row state not refreshed after the resize')
      if (state('Detail end') !== 'absent') return stop('detail is not below the fold')
      return { action: 'scroll', direction: 'down' }
    case 3:
      if (state('Detail end') === 'absent') return { action: 'fail', reason: 'The open row shows no detail below the fold' }
      return { action: 'scroll', direction: 'up' }
    case 4:
      if (state('Case row') !== true) return stop('scrolling changed the row')
      return { action: 'click', target: find('Case row') }
    case 5:
      if (state('Case row') !== false) return stop('closed row not reported closed')
      return { action: 'click', target: find('Case row') }
    case 6:
      if (state('Case row') !== true) return stop('reopened row not reported open')
      return { action: 'pass', reason: 'The row stayed open at 390px and its detail was reached by scrolling' }
  }
  return stop('too many steps')
}
process.stdout.write(JSON.stringify(decide()))`)
// Tries to type into a button.
const typist = fake('typist', `process.stdout.write(JSON.stringify({ action: 'fill', target: brief.actions.findIndex(action => action.label === 'Save'), text: 'x' }))`)
// Clicks the listed "Open" button on the pointer-swap fixture. On mobile it first switches the
// viewport, so the swap is armed at both widths.
const clicker = mobile => fake('clicker-' + (mobile ? 'm' : 'd'), `;(async () => {
if (${mobile} && brief.step === 1) { process.stdout.write(JSON.stringify({ action: 'viewport', name: 'mobile' })); return }
const at = brief.actions.findIndex(action => action.label === 'Open')
process.stdout.write(JSON.stringify(at >= 0 ? { action: 'click', target: at }
  : { action: 'blocked', reason: 'no Open button was listed on step ' + brief.step }))
})()`)
// Waits out the fixture's swap timer, then writes into the listed Search field. On mobile it
// first switches the viewport, which re-arms the fixture and keeps the write one step later.
const swapper = (mode, mobile) => fake('swapper-' + mode + (mobile ? '-m' : '-d'), `;(async () => {
await new Promise(r => setTimeout(r, brief.step === 1 && ${mobile} ? 100 : 1800))
const at = brief.actions.findIndex(action => action.label === 'Search')
const reply = at >= 0 && brief.step === ${mobile ? 2 : 1} ? { action: 'fill', target: at, text: 'synthetic' }
  : brief.step === 1 && ${mobile} ? { action: 'viewport', name: 'mobile' }
  : '${mode}' === 'timer' && brief.step === ${mobile ? 3 : 2} ? (brief.actions[at] && brief.actions[at].value === 'synthetic'
    ? { action: 'blocked', reason: 'the synthetic write stayed in Search' }
    : { action: 'fail', reason: 'the synthetic write did not stay in Search' })
  : { action: 'blocked', reason: 'no Search field was listed on step ' + brief.step }
process.stdout.write(JSON.stringify(reply))
})()`)
// Completes the disposable form in more than eight steps: invalid entry, save, reload, clear and recovery.
const journey = mobile => fake(mobile ? 'former-mobile' : 'former', `const at = label => brief.actions.findIndex(action => action.label === label)
const field = label => brief.actions[at(label)] || {}
const said = text => brief.messages.some(message => message.includes(text))
const fail = reason => ({ action: 'fail', reason: 'Step ' + brief.step + ': ' + reason })
const plan = {
  0: () => ({ action: 'viewport', name: 'mobile' }),
  1: () => at('Password') >= 0 || at('Card number') >= 0 ? fail('a password or payment card field was offered') : { action: 'fill', target: at('Name'), text: 'Ada Test' },
  2: () => ({ action: 'fill', target: at('Email'), text: 'not-an-email' }),
  3: () => ({ action: 'select', target: at('Plan'), option: 'Pro' }),
  4: () => ({ action: 'check', target: at('Accept terms'), checked: true }),
  5: () => ({ action: 'click', target: at('Save') }),
  6: () => said('Enter a valid email') ? { action: 'fill', target: at('Email'), text: 'ada@example.test' } : fail('an invalid email was accepted'),
  7: () => ({ action: 'click', target: at('Save') }),
  8: () => said('Saved') ? { action: 'reload' } : fail('a valid entry was not saved'),
  9: () => field('Name').value === 'Ada Test' && field('Plan').value === 'Pro' && field('Accept terms').checked ? { action: 'clear', target: at('Name') } : fail('values were lost after reload'),
  10: () => ({ action: 'click', target: at('Save') }),
  11: () => said('Name is required') && field('Name').value === '' ? { action: 'fill', target: at('Name'), text: 'Ada Again' } : fail('clearing the name was not caught'),
  12: () => ({ action: 'press', key: 'Tab' }),
  13: () => ({ action: 'click', target: at('Save') }),
  14: () => said('Saved') ? { action: 'pass', reason: 'Rejected an invalid email, saved, kept values after reload, caught a cleared name and recovered' } : fail('the recovered entry was not saved'),
}[brief.step - ${mobile ? 1 : 0}]
process.stdout.write(JSON.stringify(plan ? plan() : { action: 'blocked', reason: 'Unexpected step ' + brief.step }))`)
const former = journey(false), formerMobile = journey(true)
// Starts a descendant that holds the reply pipe open, and never answers.
const pidFile = path.join(work, 'grandchild.pid')
const stubborn = fake('stubborn', `const grandchild = require('node:child_process').spawn(process.execPath, ['--disable-sigusr1', '-e', 'setInterval(() => {}, 1000)'], { stdio: ['ignore', 'inherit', 'ignore'] })
require('node:fs').writeFileSync(${JSON.stringify(pidFile)}, String(grandchild.pid))
setInterval(() => {}, 1000)`)
const alive = pid => { try { return !/^\d+ \(.*\) Z /s.test(fs.readFileSync(`/proc/${pid}/stat`, 'utf8')) } catch { return false } }

function drive(model, { video = false, stepMs, maxSteps, start = '/settings', evidence, asserts = [], id = '7', expect, expectSession, copy = '', noRequests = false, clipboard = '' } = {}) {
  drives++
  const dir = fs.mkdtempSync(path.join(work, 'run-'))
  const evidenceFile = dir + '-evidence.json'
  if (evidence !== undefined) fs.writeFileSync(evidenceFile, typeof evidence === 'string' ? evidence : JSON.stringify(evidence))
  const env = { ...process.env, MW_QA_DIR: dir, MW_REVISION: 'abc123', MW_OBSERVED_REVISION: path.join(dir, 'observed'),
    MW_TITLE: 'Details', MW_CRITERIA: 'Opening details shows them', MW_QA_VIDEO: video ? '1' : '', MW_QA_STEP_MS: stepMs ? String(stepMs) : '',
    MW_ID: id, MW_TEST_EVIDENCE: evidence === undefined ? '' : evidenceFile,
    MW_REQUIRED_ASSERTS: typeof asserts === 'string' ? asserts : JSON.stringify(asserts),
    MW_QA_MAX_STEPS: maxSteps ? String(maxSteps) : '', MW_QA_RUN_MS: '', MW_QA_COPY: copy, MW_QA_NO_REQUESTS: noRequests ? '1' : '', MW_QA_CLIPBOARD: clipboard }
  // The trusted expectation travels as a private file, as the wrapper writes it. A string is written as given.
  const flag = (name, value) => {
    if (value === undefined) return []
    const file = dir + '-' + name + '.json'
    fs.writeFileSync(file, typeof value === 'string' ? value : JSON.stringify(value))
    return ['--' + name, file]
  }
  const args = [...(system ? ['--require', shim] : []), driver, ...flag('expect', expect), ...flag('expect-session', expectSession), origin + start, model]
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, ['--disable-sigusr1', ...args], { cwd: dir, env, stdio: ['ignore', 'pipe', 'inherit'] })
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
    // Each group body keeps its original indentation, so every case and assertion reads exactly as before.
    if (want('core')) {
    const run = await drive(explorer, { video: !system })
    assert.equal(run.code, 0)
    assert.equal(run.result.verdict, 'pass')
    assert.deepEqual(run.files.filter(f => f.endsWith('.png')).sort(), ['1.png', '2.png'])
    assert.notDeepEqual(fs.readFileSync(path.join(run.dir, '1.png')), fs.readFileSync(path.join(run.dir, '2.png')))
    assert.equal(run.files.includes('run.webm'), !system)
    assert.equal(fs.readFileSync(path.join(run.dir, 'observed'), 'utf8'), 'abc123')
    assert.equal(leaks, 0)
    // A row left open on desktop stays reported open at 390px, so the model scrolls to its detail instead of closing it.
    const open = await drive(discloser, { start: '/cases' })
    assert.equal(open.code, 0, JSON.stringify(open.result))
    assert.deepEqual(open.result, { verdict: 'pass', reason: 'The row stayed open at 390px and its detail was reached by scrolling', evidence: open.result.evidence })
    assert.deepEqual(open.files.filter(f => f.endsWith('.png')).sort(), ['1.png', '2.png', '3.png', '4.png', '5.png', '6.png'])
    assert.equal(fs.readFileSync(path.join(open.dir, 'observed'), 'utf8'), 'abc123')
    // A row that really lacks its detail is still reported as a defect.
    const missing = await drive(discloser, { start: '/missing' })
    assert.equal(missing.code, 0, JSON.stringify(missing.result))
    assert.deepEqual(missing.result, { verdict: 'fail', reason: 'The open row shows no detail below the fold', evidence: missing.result.evidence })
    assert.equal(missing.files.filter(f => f.endsWith('.png')).length, 3)
    // The form journey takes more than eight steps at 1280 and at 390 pixels. The first screenshot
    // also proves the driver's desktop default viewport is 1280 pixels wide.
    for (const [model, count, width] of [[former, 14, 1280], [formerMobile, 15, 390]]) {
      const form = await drive(model, { video: !system, start: '/form', maxSteps: 16 })
      assert.equal(form.result.verdict, 'pass', form.result.reason)
      assert.equal(form.code, 0)
      assert.equal(form.files.filter(f => f.endsWith('.png')).length, count)
      assert.equal(fs.readFileSync(path.join(form.dir, '1.png')).readUInt32BE(16), 1280)
      assert.equal(fs.readFileSync(path.join(form.dir, count + '.png')).readUInt32BE(16), width)
      assert.equal(form.files.includes('run.webm'), !system)
      assert.equal(fs.readFileSync(path.join(form.dir, 'observed'), 'utf8'), 'abc123')
    }
    }
    if (want('refusals')) {
    // A reload or a lone key never counts as interaction: reload then pass is still refused.
    const reloader = fake('reloader', `process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'reload' } : { action: 'pass', reason: 'Looks fine' }))`)
    const escaper = fake('escaper', `process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'press', key: 'Escape' } : { action: 'pass', reason: 'Looks fine' }))`)
    const refused = [[hasty, /interaction/, '/settings'], [garbled, /Malformed/, '/settings'], [typist, /^Invalid model action$/, '/form'],
      [former, /^Step limit of 8 reached without a verdict$/, '/form'],
      [reloader, /^A pass requires interaction$/, '/form'], [escaper, /^A pass requires interaction$/, '/form']]
    for (const [model, reason, start] of refused) {
      const blocked = await drive(model, { start })
      assert.equal(blocked.code, 75)
      assert.equal(blocked.result.verdict, 'blocked')
      assert.match(blocked.result.reason, reason)
      assert(!blocked.files.includes('observed'))
    }
    }
    if (want('swaps')) {
    // A DOM swap, a same-node disqualification or a focus redirect during the model's think time
    // must stop the write at both widths, never divert it to a field the driver would never offer.
    // A pointer swap between confirm and mousedown must stop the click.
    const swapModes = [['replace', /Search.*was replaced/], ['eligibility', /Search.*no longer offered/],
      ['focus', /Focus moved away from "Search"/], ['focusin', /Focus moved away from "Search"/],
      // A zero-timer redirect cannot interleave with the atomic in-page write: the write must
      // stay in Search and nothing may reach the card field.
      ['timer', /the synthetic write stayed in Search/]]
    for (const [mode, reason] of swapModes) for (const mobile of [false, true]) {
      swapped = 0, leaked = []
      const stopped = await drive(swapper(mode, mobile), { start: '/swap?mode=' + mode, maxSteps: 6 })
      assert.equal(stopped.result.verdict, 'blocked', mode + ' at ' + (mobile ? 390 : 1280) + ': ' + stopped.result.reason)
      assert.match(stopped.result.reason, reason)
      // The only /leak call allowed in the timer mode is the Search field's own input event.
      if (mode === 'timer') {
        assert.deepEqual(leaked, ['synthetic'], mode + ' at ' + (mobile ? 390 : 1280) + ' wrote outside Search')
      } else {
        assert.equal(stopped.code, 75, mode + ' at ' + (mobile ? 390 : 1280))
        assert.equal(swapped, 0, mode + ' at ' + (mobile ? 390 : 1280) + ' wrote into an excluded field')
      }
    }
    for (const mobile of [false, true]) {
      swapped = 0
      const clicked = await drive(clicker(mobile), { start: '/clickswap', maxSteps: 6 })
      assert.equal(clicked.code, 75, 'click swap at ' + (mobile ? 390 : 1280))
      assert.equal(clicked.result.verdict, 'blocked', clicked.result.reason)
      assert.match(clicked.result.reason, /Open/)
      assert.equal(swapped, 0, 'the pointer-swap impostor was clicked at ' + (mobile ? 390 : 1280))
    }
    }
    if (want('refusals')) {
    // Keys never land on a control the driver would not list: an autofocused password, a focused
    // excluded card field, and an obscured unlisted button reached by Tab.
    const spacer = fake('spacer', `process.stdout.write(JSON.stringify({ action: 'press', key: 'Space' }))`)
    const enterer = fake('enterer', `process.stdout.write(JSON.stringify({ action: 'press', key: 'Enter' }))`)
    const spaceAfter = fake('space-after', `process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: brief.actions.findIndex(action => action.label === 'Start') } : brief.step === 2 ? { action: 'press', key: 'Tab' } : { action: 'press', key: 'Space' }))`)
    for (const [name, model, start, forbidden, want] of [
      ['Space on an autofocused password', spacer, '/keys', ['pw'], /Keys land only/],
      ['Enter on a focused excluded card field', enterer, '/keys?focus=card', ['card', 'submitted'], /Keys land only/],
      ['Space on an autofocused one-time-code field', spacer, '/keys?focus=otp', ['otp'], /Keys land only/],
      ['Tab then Space onto an obscured unlisted button', spaceAfter, '/keys', ['pay-key', 'pay-click'], /Keys land only/],
    ]) {
      swapped = 0, leaked = []
      const keyed = await drive(model, { start, maxSteps: 6 })
      assert.equal(keyed.code, 75, name + ': exit ' + keyed.code)
      assert.equal(keyed.result.verdict, 'blocked', name + ': ' + keyed.result.reason)
      assert.match(keyed.result.reason, want, name)
      for (const bad of forbidden) {
        assert(!leaked.includes(bad), name + ': ' + bad + ' received a key or activation')
      }
      assert(!keyed.files.includes('observed'), name)
    }
    // Tab from the listed Start button is allowed and really moves focus onto the pay button.
    swapped = 0, leaked = []
    const tabor = fake('tabor', `process.stdout.write(JSON.stringify(brief.step === 1 ? { action: 'click', target: brief.actions.findIndex(action => action.label === 'Start') } : { action: 'press', key: 'Tab' }))`)
    const tabbed = await drive(tabor, { start: '/keys', maxSteps: 4 })
    assert.equal(tabbed.code, 75)
    assert.match(tabbed.result.reason, /Keys land only/)
    assert(leaked.includes('focus-pay'), 'the Tab press itself never happened')
    assert(!leaked.includes('pay-key'))
    }
    if (want('core')) {
    // Two full runs: each starts with a fresh history, navigates, switches both viewports,
    // returns to the starting screen and passes only after real interactions.
    for (let i = 0; i < 2; i++) {
      const tour = await drive(navigator)
      assert.equal(tour.code, 0)
      assert.equal(tour.result.verdict, 'pass', tour.result.reason)
      assert(!tour.result.reason.startsWith('BRIEF:'), tour.result.reason)
      assert.deepEqual(tour.files.filter(f => f.endsWith('.png')).sort(),
        ['1.png', '2.png', '3.png', '4.png', '5.png', '6.png', '7.png'])
    }
    // Returning to the start alone is not proof of an interaction.
    const alone = await drive(restarter)
    assert.equal(alone.code, 75)
    assert.equal(alone.result.verdict, 'blocked')
    assert.match(alone.result.reason, /interaction/)
    // A restart carries no destination; the driver only revisits the validated preview URL.
    const hijacked = await drive(hijack)
    assert.equal(hijacked.code, 75)
    assert.deepEqual(hijacked.result, { verdict: 'blocked', reason: 'Invalid model action' })
    // History stays bounded even when the model never settles. A model 'blocked' verdict exits cleanly.
    const scrolled = await drive(scroller)
    assert.equal(scrolled.code, 0)
    assert.deepEqual(scrolled.result, { verdict: 'blocked', reason: 'Enough scrolling', ...(scrolled.result.evidence ? { evidence: scrolled.result.evidence } : {}) })
    assert.equal(fs.readdirSync(scrolled.dir).filter(f => f.endsWith('.png')).length, 8)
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
    }
    if (want('evidence')) {
    // Automated fixture assertions reach the brief apart from the visible criteria. Only the exact mapped assertions,
    // reported by the mapped suite in the mapped journey for this work item and revision, complete a pass.
    versions = ['abc123']
    const outage = { flow: 'inbox-translate', suite: 'inbox-translate.spec.ts', assertion: 'simulated-outage' }
    const budget = { ...outage, assertion: 'budget-denial' }
    const receipts = (assertions, flow = 'inbox-translate', cases = 3) => ({ [flow]: { 'inbox-translate.spec.ts': { status: 'passed', cases, assertions } } })
    const matched = (flows, extra = {}) => ({ status: 'matched', work: 7, revision: 'abc123', flows, ...extra })
    const all = ['budget-denial', 'simulated-outage', 'toggle-visible']
    const proven = await drive(mapper, { evidence: matched(receipts(all)), asserts: [outage, budget] })
    assert.equal(proven.code, 0)
    assert.deepEqual(proven.result, { verdict: 'pass', reason: 'separate:true:matched:true:2', evidence: proven.result.evidence })
    assert.equal(fs.readFileSync(path.join(proven.dir, 'observed'), 'utf8'), 'abc123')
    for (const [name, evidence, asserts, id] of [
      ['ordinary case only', matched(receipts(['toggle-visible'])), [outage, budget]],
      ['one of two assertions reported', matched(receipts(['simulated-outage', 'toggle-visible'])), [outage, budget]],
      ['another journey', matched(receipts(all, 'checkout')), [outage]],
      ['zero cases', matched(receipts(all, 'inbox-translate', 0)), [outage]],
      ['stale', { status: 'stale', work: 7, revision: 'abc123' }, [outage]],
      ['missing', undefined, [outage]],
      ['another work item', matched(receipts(all)), [outage], '8'],
      ['another revision', matched(receipts(all), { revision: 'def456' }), [outage]],
      ['malformed', 'not json', [outage]],
    ]) {
      const blocked = await drive(mapper, { evidence, asserts, id })
      assert.equal(blocked.code, 75, name)
      assert.equal(blocked.result.verdict, 'blocked', name)
      assert.match(blocked.result.reason, /^Automated proof is (missing|stale) for mapped fixture assertions: /, name)
      assert(!blocked.files.includes('observed'), name)
      if (name === 'one of two assertions reported') {
        assert.match(blocked.result.reason, /budget-denial/)
        assert.doesNotMatch(blocked.result.reason, /simulated-outage/)
      }
    }
    const invalid = await drive(mapper, { evidence: matched(receipts(all)), asserts: '[{"flow":"inbox-translate","suite":"inbox-translate.spec.ts"}]' })
    assert.deepEqual(invalid.result, { verdict: 'blocked', reason: 'The mapped fixture assertions are invalid' })
    // A visible defect still fails, whatever the automated evidence says.
    const failing = await drive(defect, { evidence: matched(receipts(all)), asserts: [outage, budget] })
    assert.equal(failing.code, 0)
    assert.deepEqual(failing.result, { verdict: 'fail', reason: 'The close button is clipped', evidence: failing.result.evidence })
    }
    if (want('downloads')) {
    // A click that starts a download: the next observation says download "started" on that click's own
    // entry, with its viewport, on the revision confirmed before and after the run. With acceptDownloads
    // still false the transfer is cancelled, so nothing is saved and the run directory keeps only the
    // screenshots. The page's 1250 ms load-timer download (fired while the driver waits for the model),
    // the stray download on a real scroll (whose stray really fired, proven by the status message), the
    // inert clicks and the late timer downloads that really fire after each click's 2000 ms window has
    // closed all stay silent.
    versions = ['abc123']
    const csv = { flow: 'invoice-export', suite: 'invoice-export.spec.ts', assertion: 'csv-content' }
    const rules = { flow: 'invoice-export', suite: 'invoice-export.spec.ts', assertion: 'export-rules' }
    const exportProof = { status: 'matched', work: 7, revision: 'abc123',
      flows: { 'invoice-export': { 'invoice-export.spec.ts': { status: 'passed', cases: 2, assertions: ['csv-content', 'export-rules'] } } } }
    const exported = await drive(downloader, { start: '/export', evidence: exportProof, asserts: [csv, rules] })
    assert.equal(exported.code, 0, JSON.stringify(exported.result))
    assert.deepEqual(exported.result, { verdict: 'pass', reason: 'Only the export click started a download', evidence: exported.result.evidence })
    assert(exported.files.includes('observed'), 'no confirmed revision on a download run')
    assert(!exported.files.some(f => !f.endsWith('.png') && f !== 'observed' && f !== 'run.webm'),
      'a download was saved into the QA directory: ' + exported.files)
    assert.equal(fs.readFileSync(path.join(exported.dir, 'observed'), 'utf8'), 'abc123')
    // The regression from the integration observation, on the same exporter fixture: a timer download
    // firing while the driver waits for the model (1250 ms timer against a 2000 ms model hold) is never
    // credited to the inert click, and a real export afterwards still reports started.
    const strayed = await drive(strayModel, { start: '/export' })
    assert.equal(strayed.code, 0, JSON.stringify(strayed.result))
    assert.deepEqual(strayed.result, { verdict: 'pass', reason: 'A stray timer download never reached a click', evidence: strayed.result.evidence })
    assert(!strayed.files.some(f => !f.endsWith('.png') && f !== 'observed' && f !== 'run.webm'),
      'a download was saved into the QA directory: ' + strayed.files)
    // Missing or stale automated proof keeps the mapped fixture assertions inconclusive and blocks the pass.
    for (const [name, evidence] of [['missing', undefined], ['stale', { status: 'stale', work: 7, revision: 'abc123' }]]) {
      const inconclusive = await drive(downloader, { start: '/export', evidence, asserts: [csv, rules] })
      assert.equal(inconclusive.code, 75, name)
      assert.equal(inconclusive.result.verdict, 'blocked', name)
      assert.match(inconclusive.result.reason, RegExp(`^Automated proof is ${name} for mapped fixture assertions: `), name)
      assert(inconclusive.result.reason.includes('csv-content') && inconclusive.result.reason.includes('export-rules'), name)
      assert(!inconclusive.files.includes('observed'), name)
    }
    versions = ['abc123']
    // In an isolated real Chromium with touch emulation: a draft behind a sticky header is reachable with the
    // precise scroll, a tap on its visible area focuses it, focus walks away and back with the draft retained,
    // and there is no overflow at both viewport heights. The steps use no scripts and stay on the preview.
    versions = ['abc123']
    const noted = await drive(drafts, { start: '/draft' })
    assert.equal(noted.code, 0, JSON.stringify(noted.result))
    assert.equal(noted.result.verdict, 'pass', noted.result.reason)
    assert(!noted.result.reason.startsWith('BRIEF:'), noted.result.reason)
    assert.equal(fs.readdirSync(noted.dir).filter(f => f.endsWith('.png')).length, 7)
    assert.equal(fs.readFileSync(path.join(noted.dir, 'observed'), 'utf8'), 'abc123')
    // The tap on the hidden strip is refused: the header covers that point at action time.
    const hidden = await drive(obscured, { start: '/draft' })
    assert.equal(hidden.code, 75)
    assert.equal(hidden.result.verdict, 'blocked')
    assert.equal(hidden.result.reason, 'Tap point is covered')
    assert.deepEqual(fs.readdirSync(hidden.dir).filter(f => f.endsWith('.png')).sort(), ['1.png', '2.png', '3.png'])
    }
    if (want('expect')) {
    // Rendered-state preflight in real Chromium. --expect checks the fixture's state under one deadline with the route
    // rechecked, never calls the model and writes no run evidence. A miss is a fixture setup failure that exits 78.
    versions = ['abc123']
    const calls = path.join(work, 'model-calls')
    const counter = fake('counter', `require('node:fs').appendFileSync(${JSON.stringify(calls)}, 'call\\n')
process.stdout.write(JSON.stringify({ action: 'pass', reason: 'The model must not decide a preflight' }))`)
    const sessioner = fake('sessioner', `require('node:fs').appendFileSync(${JSON.stringify(calls)}, 'call\\n')
const find = label => brief.actions.findIndex(action => action.label === label)
process.stdout.write(JSON.stringify(find('Close details') >= 0 ? { action: 'pass', reason: 'Details opened on the expected state' }
  : { action: 'click', target: find('Open details') }))`)
    const noEvidence = run => !run.files.some(f => f.endsWith('.png') || f === 'run.webm' || f === 'observed')
    const enabled = '#hot button.not-hot:not([disabled])'
    for (const [name, start, expect, reason] of [
      ['late render', '/slow', { selector: 'h1', text: 'Ready' }, null],
      ['text never shown', '/stuck', { selector: 'h1', text: 'Ready' }, 'did not show the expected text'],
      ['missing Lead role', '/settings', { selector: '[data-lead-roster]' }, 'did not show the expected element'],
      ['client redirect', '/jump', { selector: 'h1' }, 'redirected the scenario start path'],
      ['fragment change', '/hashjump#lead', { selector: 'h1' }, 'redirected the scenario start path'],
      ['table without contacts', '/hot-empty', { selector: enabled }, 'did not show the expected element'],
      ['one contact of two', '/hot-one', { selector: enabled, min: 2 }, 'showed fewer than 2 expected elements'],
      ['two contacts', '/hot-full', { selector: enabled, min: 2 }, null],
    ]) {
      fs.rmSync(calls, { force: true })
      const checked = await drive(counter, { start, expect, stepMs: 5000 })
      if (reason) {
        assert.equal(checked.code, 78, name + ': ' + JSON.stringify(checked.result))
        assert.deepEqual(checked.result, { verdict: 'blocked', reason, setup: true }, name)
      } else {
        assert.equal(checked.code, 0, name + ': ' + JSON.stringify(checked.result))
        assert.deepEqual(checked.result, { verdict: 'pass', reason: 'The fixture rendered the expected state', ...(checked.result.evidence ? { evidence: checked.result.evidence } : {}) })
      }
      assert(!fs.existsSync(calls), name + ': the preflight never calls the model')
      assert(noEvidence(checked), name + ': the preflight writes no run evidence: ' + checked.files)
    }
    // The session itself must open the expected state before its first model call, and a valid setup still needs
    // the model's own fresh verdict.
    fs.rmSync(calls, { force: true })
    const opened = await drive(sessioner, { expectSession: { selector: 'h1', text: 'Settings' }, stepMs: 5000 })
    assert.equal(opened.code, 0, JSON.stringify(opened.result))
    assert.deepEqual(opened.result, { verdict: 'pass', reason: 'Details opened on the expected state', evidence: opened.result.evidence })
    assert(fs.existsSync(calls), 'a valid setup still runs the model for a fresh verdict')
    assert.equal(fs.readFileSync(path.join(opened.dir, 'observed'), 'utf8'), 'abc123')
    fs.rmSync(calls, { force: true })
    const unopened = await drive(counter, { expectSession: { selector: '[data-lead-roster]' }, stepMs: 5000 })
    assert.equal(unopened.code, 78)
    assert.deepEqual(unopened.result, { verdict: 'blocked', reason: 'did not show the expected element', setup: true })
    assert(!fs.existsSync(calls) && noEvidence(unopened), 'a session without the expected state never calls the model')
    // An expectation with anything but a selector, text and min is refused before any browser starts.
    const refused = await drive(counter, { expect: JSON.stringify({ selector: 'h1', script: 'alert(1)' }) })
    assert.equal(refused.code, 75)
    assert.deepEqual(refused.result, { verdict: 'blocked', reason: 'The scenario expectation is invalid' })
    // A wrong revision is no fixture fault: it keeps its own reason and exit code.
    versions = ['stale']
    const wrong = await drive(counter, { expect: { selector: 'h1' } })
    assert.equal(wrong.code, 75)
    assert.deepEqual(wrong.result, { verdict: 'blocked', reason: 'Wrong version' })
    assert(!fs.existsSync(calls), 'neither refusal calls the model')
    versions = ['abc123']
    }
    assert.equal(leaks, 0)
    if (want('copy')) {
    // Clipboard and request evidence over the observed action window, bound to the revision: exact digest
    // equality for a correct copy at desktop and mobile widths, the legacy copy-event fallback, a plain
    // copy with no requests, attempted requests told apart from blocked ones, wrong copy, a copy the app
    // denies through a revoked synthetic clipboard, a no-request gate, an invalid digest and stale proof.
    versions = ['abc123']
    const outage = { flow: 'inbox-translate', suite: 'inbox-translate.spec.ts', assertion: 'simulated-outage' }
    const expect = crypto.createHash('sha256').update(SECRET).digest('hex')
    const copied = await drive(copier, { start: '/copy', copy: expect, noRequests: true })
    assert.equal(copied.code, 0, JSON.stringify(copied.result))
    assert.equal(copied.result.verdict, 'pass', copied.result.reason)
    assert(!copied.result.reason.startsWith('BRIEF:'), copied.result.reason)
    assert(!JSON.stringify(copied.result).includes('Synthetic copy value'), 'the verdict line carries the copied text')
    assert.equal(copied.result.evidence.revision, 'abc123')
    assert.equal(copied.result.evidence.viewport, 'mobile')
    assert.equal(copied.result.evidence.actions, 3)
    assert.equal(copied.result.evidence.copy.match, 'matched')
    assert.equal(copied.result.evidence.copy.bytes, Buffer.byteLength(SECRET, 'utf8'))
    assert.equal(copied.result.evidence.copy.writes, 3)
    assert.equal(copied.result.evidence.copy.api, 2)
    assert.equal(copied.result.evidence.copy.fallback, 1)
    assert.ok(copied.result.evidence.requests.served >= 1 && copied.result.evidence.requests.served <= 6,
      'served ' + copied.result.evidence.requests.served)
    assert.equal(copied.result.evidence.requests.write, 0)
    assert.equal(copied.result.evidence.requests.external, 0)
    assert.equal(copied.result.evidence.requests.blocked, 0)
    // The evidence is tied to the viewport: the desktop copy and the two mobile copies are counted apart.
    const vs = copied.result.evidence.views
    assert.deepEqual(Object.keys(vs).sort(), ['desktop', 'mobile'])
    assert.equal(vs.desktop.actions, 1)
    assert.equal(vs.desktop.writes, 1); assert.equal(vs.desktop.api, 1); assert.equal(vs.desktop.fallback, 0)
    assert.equal(vs.desktop.matched, 1); assert.equal(vs.desktop.wrong, 0)
    assert.equal(vs.desktop.write, 0); assert.equal(vs.desktop.external, 0)
    assert.ok(vs.desktop.served >= 1 && vs.desktop.served <= 6, 'desktop served ' + vs.desktop.served)
    assert.equal(vs.mobile.actions, 2)
    assert.equal(vs.mobile.writes, 2); assert.equal(vs.mobile.api, 1); assert.equal(vs.mobile.fallback, 1)
    assert.equal(vs.mobile.matched, 2); assert.equal(vs.mobile.wrong, 0)
    assert.equal(vs.mobile.write, 0); assert.equal(vs.mobile.external, 0)
    assert.equal(fs.readFileSync(path.join(copied.dir, 'observed'), 'utf8'), 'abc123')
    assert.equal(leaks, 0)
    // Attempted requests, delivered on the preview and blocked beyond it, refuse a no-request pass.
    const attempted = await drive(requester, { start: '/copy', noRequests: true })
    assert.equal(attempted.code, 75)
    assert.equal(attempted.result.verdict, 'blocked')
    assert.equal(attempted.result.reason, 'A no-request pass attempted 2 requests on or beyond the preview')
    // The blocked verdict carries the counts, so an operator sees what was attempted, not only a reason.
    const aev = attempted.result.evidence
    assert.equal(aev.revision, 'abc123'); assert.equal(aev.viewport, 'desktop'); assert.equal(aev.actions, 2)
    assert.deepEqual(aev.copy, { writes: 0, api: 0, fallback: 0, denied: 0, bytes: 0, match: 'none' })
    assert.equal(aev.requests.write, 1); assert.equal(aev.requests.external, 1); assert.equal(aev.requests.blocked, 1)
    assert.equal(aev.views.desktop.write, 1); assert.equal(aev.views.desktop.external, 1)
    assert(!JSON.stringify(attempted.result).includes('Synthetic copy value'))
    assert.equal(leaks, 0)
    // Wrong copy and a denied copy cannot pass beside the expected digest.
    const wrong = await drive(staleCopier, { start: '/copy', copy: expect })
    assert.equal(wrong.code, 75)
    assert.equal(wrong.result.verdict, 'blocked')
    assert.equal(wrong.result.reason, 'Clipboard proof does not match the expected copy')
    assert(!wrong.files.includes('observed'))
    // The blocked wrong-copy verdict still carries the attempted counts and the bounded status that missed.
    assert.equal(wrong.result.evidence.revision, 'abc123')
    assert.equal(wrong.result.evidence.copy.writes, 1)
    assert.equal(wrong.result.evidence.copy.bytes, Buffer.byteLength('Synthetic copy value 6'))
    assert.equal(wrong.result.evidence.copy.match, 'wrong')
    const deniedRun = await drive(deniedCopier, { start: '/copy', copy: expect })
    assert.equal(deniedRun.code, 75)
    assert.equal(deniedRun.result.verdict, 'blocked')
    assert.equal(deniedRun.result.reason, 'Clipboard proof is missing')
    assert(!JSON.stringify(deniedRun.result).includes('Synthetic copy value'))
    // A denied copy leaves no clipboard proof: the run totals show the denial (denied 1, no write),
    // never an all-zero snapshot that stops at the last write.
    assert.deepEqual(deniedRun.result.evidence.copy, { writes: 0, api: 0, fallback: 0, denied: 1, bytes: 0, match: 'none' })
    assert.equal(deniedRun.result.evidence.views.desktop.denied, 1)
    const nodigest = await drive(copier, { start: '/copy', copy: 'XYZ' })
    assert.deepEqual(nodigest.result, { verdict: 'blocked', reason: 'The expected clipboard digest is invalid' })
    assert(!nodigest.files.includes('observed') && !nodigest.files.some(f => f.endsWith('.png')))
    // Stale automated proof beside a copy expectation still blocks before the clipboard gate.
    const staleCopy = await drive(copier, { start: '/copy', copy: expect,
      evidence: { status: 'stale', work: 7, revision: 'abc123' }, asserts: [outage] })
    assert.equal(staleCopy.code, 75)
    assert.match(staleCopy.result.reason, /^Automated proof is stale for mapped fixture assertions: /)
    assert.equal(leaks, 0)
    // Hardened fallbacks, a ClipboardItem write, the prototype reach-through and the trusted
    // unavailable mode are exercised from the trusted side, never by the page granting itself setup.
    // The hidden copy runs beside the expected digest, so exact equality through the
    // propagation-stopping handler is checked, not only that something was written.
    const hiddenCopy = await drive(hardened, { start: '/copy', copy: expect })
    assert.equal(hiddenCopy.code, 0, JSON.stringify(hiddenCopy.result))
    assert.deepEqual(hiddenCopy.result, { verdict: 'pass', reason: 'Hardened and bare fallbacks are observed and match', evidence: hiddenCopy.result.evidence })
    assert.deepEqual(Object.keys(hiddenCopy.result.evidence).sort(), ['actions', 'copy', 'requests', 'revision', 'viewport', 'views'])
    assert.deepEqual(Object.keys(hiddenCopy.result.evidence.copy).sort(), ['api', 'bytes', 'denied', 'fallback', 'match', 'writes'])
    assert.deepEqual(Object.keys(hiddenCopy.result.evidence.requests).sort(), ['blocked', 'external', 'externalWrite', 'served', 'write'])
    assert.equal(hiddenCopy.result.evidence.revision, 'abc123')
    assert.equal(hiddenCopy.result.evidence.actions, 3)
    assert.equal(hiddenCopy.result.evidence.requests.blocked, hiddenCopy.result.evidence.requests.external)
    assert.equal(leaks, 0)
    const reach = await drive(nativist, { start: '/copy', copy: expect })
    assert.equal(reach.code, 0, JSON.stringify(reach.result))
    assert.deepEqual(reach.result, { verdict: 'pass', reason: 'The prototype reach-through is shadowed', evidence: reach.result.evidence })
    assert.equal(reach.result.evidence.copy.match, 'matched')
    const fallback = await drive(deniedFallback, { start: '/copy', copy: expect, clipboard: 'unavailable' })
    assert.equal(fallback.code, 0, JSON.stringify(fallback.result))
    assert.equal(fallback.result.verdict, 'pass', fallback.result.reason)
    assert.equal(fallback.result.evidence.copy.match, 'matched')
    assert.equal(fallback.result.evidence.copy.denied, 1)
    assert.equal(fallback.result.evidence.copy.fallback, 1)
    const badMode = await drive(copier, { start: '/copy', clipboard: 'maybe' })
    assert.equal(badMode.code, 75)
    assert.equal(badMode.result.verdict, 'blocked')
    assert.equal(badMode.result.reason, 'The clipboard mode is invalid: use unavailable')
    assert.equal(badMode.files.some(f => f.endsWith('.png') || f === 'observed'), false)
    // A WebSocket to another origin is an attempted external write channel that the driver really closes
    // before it reaches the network, while a same-origin socket is delivered and counted on the preview,
    // never as external: the no-request pass is refused with the counts of both.
    const socked = await drive(socketer, { start: '/copy', noRequests: true })
    assert.equal(socked.code, 75)
    assert.equal(socked.result.verdict, 'blocked')
    assert.equal(socked.result.reason, 'A no-request pass attempted 2 requests on or beyond the preview')
    assert.equal(socked.result.evidence.requests.external, 1)
    assert.equal(socked.result.evidence.requests.externalWrite, 1)
    assert.equal(socked.result.evidence.requests.write, 1)
    assert.equal(socked.result.evidence.views.desktop.external, 1)
    assert.equal(socked.result.evidence.views.desktop.write, 1)
    // Real listeners prove the claims: the external upgrade never reached the tracker, the preview
    // upgrade was delivered.
    assert.equal(trackerUpgrades, 0, 'the external socket reached the network')
    assert(previewUpgrades >= 1, 'the same-origin socket was not delivered to the preview: ' + previewUpgrades)
    assert.equal(leaks, 0)
    // A 2000-byte copy reports its true size from the driver; the wrapper saturates it at 999.
    const big = await drive(bigCopier, { start: '/copy', copy: crypto.createHash('sha256').update('x'.repeat(2000)).digest('hex') })
    assert.equal(big.code, 0, JSON.stringify(big.result))
    assert.equal(big.result.verdict, 'pass', big.result.reason)
    assert.equal(big.result.evidence.copy.bytes, 2000)
    assert.equal(big.result.evidence.copy.writes, 1)
    assert.equal(leaks, 0)
    }
    if (process.env.MW_QA_INTERACTIVE_FAIL === group) throw Error('Forced failure in interactive QA group ' + group)
    if (process.env.MW_QA_INTERACTIVE_REPORT) fs.writeFileSync(process.env.MW_QA_INTERACTIVE_REPORT, JSON.stringify({ group, drives }))
    console.log(`Interactive QA group ${group} passed ${drives} driver runs`)
  } finally {
    for (const server of [preview, tracker]) { server.closeAllConnections(); server.close() }
    fs.rmSync(work, { recursive: true, force: true })
  }
})().catch(error => {
  console.error(error)
  process.exitCode = 1
})
