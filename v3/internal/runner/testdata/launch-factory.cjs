// Offline Factory check of launch failure reasons over the real coordinator
// API and dashboard. A fake Code Reviewer passes the registry, then reports
// unavailable before any model request with one MW_LAUNCH_CODE and exit 75. Factory must
// show the stage, the no-verdict outcome, whether an eligible alternate can
// proceed and the actual retry at desktop and phone widths, and never aliases,
// raw output or paths. The retry must then run on the other reviewer.
// Run from any checkout: CHROMIUM=... MW_LAUNCH_DATABASE_URL=... node internal/runner/testdata/launch-factory.cjs
// Without MW_LAUNCH_DATABASE_URL it starts a disposable cluster from MW_TEST_POSTGRES_BIN, PATH or a
// standard PostgreSQL install. v3/tests/metrics.cjs, the gate's browser harness, runs it after its
// other checks, so its desktop and phone result appears in every UI check report.
// SQL goes through launch-sql.go, built here with pgx, so no psql client is needed.
const { execFileSync, spawn } = require('node:child_process')
const { chromium } = require('playwright')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const http = require('node:http')
const net = require('node:net')
const os = require('node:os')
const path = require('node:path')

const repo = path.resolve(__dirname, '..', '..', '..')
const executable = p => { try { fs.accessSync(p, fs.constants.X_OK); return true } catch { return false } }
const versions = (dir, prefix) => { try { return fs.readdirSync(dir).filter(n => n.startsWith(prefix)).sort((a, b) => parseFloat(b.slice(prefix.length)) - parseFloat(a.slice(prefix.length))).map(n => path.join(dir, n, 'bin')) } catch { return [] } }
const pgbin = [process.env.MW_TEST_POSTGRES_BIN, ...(process.env.PATH || '').split(path.delimiter),
  ...versions('/usr/lib/postgresql', ''), ...versions('/usr', 'pgsql-'), '/usr/local/pgsql/bin', '/opt/postgres/bin']
  .find(d => d && executable(path.join(d, 'initdb')) && executable(path.join(d, 'pg_ctl'))) || ''
const python3 = process.env.PYTHON3 || ['/usr/bin/python3', '/usr/local/bin/python3', '/bin/python3']
  .find(p => { try { fs.accessSync(p, fs.constants.X_OK); return true } catch { return false } }) || 'python3'
if (!process.env.CHROMIUM) { console.error('set CHROMIUM to the browser executable'); process.exit(1) }
const root = fs.mkdtempSync(path.join(os.tmpdir(), 'mwlaunch-'))
const run = (file, args, env = {}) => execFileSync(file, args, { env: { ...process.env, ...env }, stdio: 'pipe' }).toString()
const alternate = 'An eligible alternate account can proceed on the retry.'
const sentence = 'Launch failed before any model request: the account was not available.'
let server, cluster

function database() {
  if (process.env.MW_LAUNCH_DATABASE_URL) return process.env.MW_LAUNCH_DATABASE_URL
  assert.ok(pgbin, 'set MW_LAUNCH_DATABASE_URL or MW_TEST_POSTGRES_BIN')
  cluster = path.join(root, 'pg')
  run(path.join(pgbin, 'initdb'), ['-D', path.join(cluster, 'data'), '-A', 'trust', '-U', 'mw', '-E', 'UTF8', '--no-locale', '--no-sync'])
  execFileSync(path.join(pgbin, 'pg_ctl'), ['-D', path.join(cluster, 'data'), '-l', path.join(cluster, 'log'), '-w', '-t', '60',
    '-o', `-c listen_addresses='' -k ${cluster} -c fsync=off`, 'start'], { stdio: 'ignore' })
  return `postgres://mw@/postgres?host=${encodeURIComponent(cluster)}`
}

async function main() {
  const url = database()
  const sqlBin = path.join(root, 'sql')
  execFileSync('go', ['build', '-o', sqlBin, path.join(__dirname, 'launch-sql.go')], { cwd: repo, stdio: 'pipe' })
  const sql = query => run(sqlBin, [url, query])
  execFileSync(python3, [path.join(repo, 'demo', 'setup.py'), path.join(root, 'pilot')], { cwd: repo, stdio: 'pipe' })
  const projectPath = path.join(root, 'pilot', 'project.json')
  const project = JSON.parse(fs.readFileSync(projectPath))
  const failedAlias = path.join(root, 'failed-alias')
  Object.assign(project, {
    Registry: path.join(root, 'accounts.json'),
    Builder: 'git -c user.email=b@localhost -c user.name=b commit -qm "$MW_TITLE" --allow-empty',
    TestRunner: 'exit 0',
    Validate: 'exit 0',
    BuilderAccounts: ['brick'],
    ReviewAccounts: ['alpha', 'beta'],
    Review: `test -e ${JSON.stringify(failedAlias)} && exit 0
printf '%s' "$MW_ACCOUNT" > ${JSON.stringify(failedAlias)}
printf availability > "$MW_LAUNCH_CODE"
exit 75`,
  })
  fs.writeFileSync(projectPath, JSON.stringify(project))
  const validUntil = new Date(Date.now() + 3600000).toISOString()
  const account = roles => ({ host: os.hostname(), roles, state: 'available', slots: 1, valid_until: validUntil })
  fs.writeFileSync(project.Registry, JSON.stringify({ brick: account(['worker']), alpha: account(['reviewer']), beta: account(['reviewer']) }))
  const mw = path.join(root, 'mw')
  execFileSync('go', ['build', '-o', mw, './cmd/mw'], { cwd: repo, stdio: 'pipe' })
  const home = path.join(root, 'home')
  fs.mkdirSync(home)
  const env = { MW_PROJECT: projectPath, MW_DATABASE_URL: url, HOME: home }
  const id = Number(run(mw, ['add', '-title', 'Explain the launch failure', '-criteria', 'empty is fine'], env).trim())
  assert.ok(Number.isInteger(id) && id > 0, 'mw add printed the work ID')
  const step = () => {
    sql(`UPDATE mw3_work SET body=body-'retry_at' WHERE id=${id}`)
    try { return run(mw, ['step', String(id)], env) } catch (e) { return String(e.stdout || '') }
  }
  step()
  step()
  step() // the review launch fails before any model request
  const failed = fs.readFileSync(failedAlias, 'utf8')
  assert.ok(['alpha', 'beta'].includes(failed), 'a reviewer alias launched')

  const port = await new Promise(resolve => {
    const probe = net.createServer()
    probe.listen(0, '127.0.0.1', () => { const p = probe.address().port; probe.close(() => resolve(p)) })
  })
  server = spawn(mw, ['serve', '-port', String(port)], { env: { ...process.env, ...env }, stdio: 'ignore' })
  const get = route => new Promise((resolve, reject) => http.get({ host: '127.0.0.1', port, path: route }, r => {
    let body = ''
    r.on('data', c => { body += c })
    r.on('end', () => resolve({ status: r.statusCode, body }))
  }).on('error', reject))
  for (let i = 0; ; i++) {
    try { if ((await get('/api/version')).status === 200) break } catch {}
    assert.ok(i < 60, 'mw serve did not start')
    await new Promise(r => setTimeout(r, 500))
  }

  // The shared API carries fixed text and no private fields.
  const state = JSON.parse((await get('/api/state')).body)
  const item = state.work.find(w => w.id === id)
  assert.ok(item, 'the item is on the shared API')
  for (const field of ['launches', 'account', 'builders', 'retry_builders']) assert.ok(!(field in item), 'private field ' + field)
  assert.equal(item.reason || '', '', 'private reason')
  assert.equal(item.launch_note, alternate)
  const event = state.events.filter(e => e.work_id === id && e.action === 'retry').at(-1)
  assert.ok(event?.summary?.startsWith(sentence + ' Code review stopped before reaching a verdict'), 'public launch summary')
  assert.equal(event.detail, '', 'raw output stays private')

  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM })
  try {
    const page = await browser.newPage()
    const errors = []
    page.on('pageerror', e => errors.push(e))
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 860 })
      await page.goto(`http://127.0.0.1:${port}/factory?work=${id}&stage=review`)
      await page.locator('#detail .prompt', { hasText: alternate }).waitFor()
      assert.match(await page.locator('#detail .badge').first().textContent(), new RegExp('#' + id + ' \u00b7 Review'))
      const prompt = await page.locator('#detail .prompt').textContent()
      assert.match(prompt, /Automatic retry eligible after /, 'the actual retry is dated')
      const detail = await page.locator('#detail').textContent()
      assert.ok(detail.includes('Code review interrupted \u00b7 will run again'), 'the no-verdict outcome')
      assert.ok(detail.includes(sentence), 'the fixed launch sentence')
      assert.doesNotMatch(detail, /alpha|beta|brick|MW_LAUNCH|launch-code|exit status|\/tmp\//, 'no aliases, raw output or paths')
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no horizontal overflow at ' + width)
    }
    // A parked item has no automatic retry, so Factory shows no alternate note.
    sql(`UPDATE mw3_work SET body=jsonb_set(body,'{retries}','3') WHERE id=${id}`)
    sql(`UPDATE mw3_changes SET stamp=md5(random()::text)`)
    await page.goto(`http://127.0.0.1:${port}/factory?work=${id}&stage=review`)
    await page.locator('#detail', { hasText: 'Auto-parked' }).waitFor()
    assert.ok(!(await page.locator('#detail').textContent()).includes(alternate), 'no alternate note on a parked item')
    sql(`UPDATE mw3_work SET body=jsonb_set(body,'{retries}','1') WHERE id=${id}`)
    sql(`UPDATE mw3_changes SET stamp=md5(random()::text)`)
    assert.deepEqual(errors, [])
  } finally {
    await browser.close()
  }

  // The actual retry runs on the other reviewer, read from the private audit trail.
  step()
  const audit = JSON.parse(run(mw, ['state'], env))
  const passed = audit.events.filter(e => e.work_id === id && e.actor === 'Code Reviewer' && e.action === 'passed').at(-1)
  const alias = passed?.detail?.match(/^Account (\S+)$/m)?.[1]
  assert.ok(alias && alias !== failed, 'the retry ran on the other reviewer, got ' + alias)
  console.log('launch-factory.cjs passed at 1440 and 390 px; the retry moved to the other reviewer')
}

// Exported so a harness that requires this file waits for it; a failure sets exit status 1.
module.exports = main().catch(e => { console.error('launch-factory.cjs FAILED'); console.error(e); process.exitCode = 1 }).finally(() => {
  if (server) server.kill('SIGTERM')
  if (cluster) try { execFileSync(path.join(pgbin, 'pg_ctl'), ['-D', path.join(cluster, 'data'), '-m', 'immediate', 'stop'], { stdio: 'ignore' }) } catch {}
  fs.rmSync(root, { recursive: true, force: true, maxRetries: 3 })
})
