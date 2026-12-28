import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const v3 = fileURLToPath(new URL('../', import.meta.url))
const reference = path.join(v3, 'demo/reference/qa.cjs')
const interactive = path.join(v3, 'scripts/qa-interactive.cjs')

// Each disposable child gets a synthetic kernel view and a failing browser.
// No browser, host mount, network access or namespace changes are needed.
const fixture = String.raw`
const fs = require('node:fs')
const marker = '/mw-chromium-outer-sandbox'
const profile = process.env.FIXTURE
Object.defineProperty(process, 'platform', { value: profile === 'non-linux' ? 'darwin' : 'linux' })
const lstat = fs.lstatSync, stat = fs.statSync, read = fs.readFileSync
fs.lstatSync = (file, ...args) => {
  if (file !== marker) return lstat(file, ...args)
  if (profile.startsWith('legacy') || profile === 'native') throw Object.assign(Error('absent'), { code: 'ENOENT' })
  if (profile === 'unreadable') throw Object.assign(Error('capability inaccessible'), { code: 'EACCES' })
  return { isCharacterDevice: () => profile !== 'file', rdev: profile === 'wrong-device' ? 0x105 : 0x103 }
}
fs.statSync = (file, ...args) => {
  if (file === '/proc/1/exe') {
    if (profile === 'native') throw Object.assign(Error('private'), { code: 'EACCES' })
    return { dev: 1, ino: profile === 'legacy-impostor' ? 7 : 8 }
  }
  if (file === '/usr/bin/bwrap') return { dev: 1, ino: 8, uid: profile === 'legacy-mapped' ? 65534 : 0, mode: 0o755 }
  return stat(file, ...args)
}
fs.readFileSync = (file, ...args) => {
  if (file === '/proc/1/cmdline') {
    const flags = ['/usr/bin/bwrap', '--unshare-all', '--unshare-user']
    if (profile === 'legacy-argument') flags.push('--', '/bin/sh')
    if (profile !== 'legacy-nested') flags.push('--disable-userns')
    return [...flags, '--die-with-parent', '--new-session', '--', 'node', ''].join('\0')
  }
  if (file === '/proc/self/status') return 'NoNewPrivs:\t' + (profile === 'legacy-privileged' ? 0 : 1) + '\nCapEff:\t0000000000000000\n'
  if (file === '/proc/self/uid_map') return profile === 'legacy-host' ? '0 0 4294967295\n' : '1000 1000 1\n'
  if (file === '/proc/net/dev') return 'interfaces\nheaders\n lo: 0\n' + (profile.endsWith('-network') ? ' eth0: 0\n' : '')
  if (file !== '/proc/self/mountinfo') return read(file, ...args)
  if (profile === 'unreadable-mounts') throw Object.assign(Error('capability inaccessible'), { code: 'EACCES' })
  const root = profile.endsWith('writable-root') ? 'rw' : 'ro'
  const mode = profile === 'writable-marker' ? 'rw' : 'ro'
  const dest = profile === 'lookalike' ? marker + '-other' : marker
  return '31 1 0:1 / / ' + root + ',nosuid - tmpfs tmpfs rw\n' +
    '32 31 0:2 /null ' + dest + ' ' + mode + ',nosuid - devtmpfs devtmpfs rw\n'
}
const playwright = { chromium: { async launch(options) {
  fs.appendFileSync('calls', JSON.stringify(options) + '\n')
  throw Error('genuine launch failure\noriginal browser diagnostic')
} } }
const Module = require('node:module'), load = Module._load
Module._load = function (name, ...args) {
  if (name === 'playwright') return playwright
  return load.call(this, name, ...args)
}
module.exports = playwright
`

for (const [profile, sandbox] of Object.entries({
  native: true, isolated: false, 'non-linux': true, file: true, 'wrong-device': true,
  'writable-root': true, 'writable-marker': true, lookalike: true, unreadable: null,
  'unreadable-mounts': null, legacy: false, 'legacy-nested': true, 'legacy-argument': true,
  'legacy-impostor': true, 'legacy-privileged': true, 'legacy-host': true, 'legacy-network': true,
  'legacy-mapped': false, 'legacy-writable-root': true, 'marker-network': true,
})) {
  test(`Chromium launch policy in ${profile}`, t => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'mw-chromium-'))
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
    const preload = path.join(dir, 'fixture.cjs'), calls = path.join(dir, 'calls')
    fs.writeFileSync(preload, fixture)
    fs.writeFileSync(path.join(dir, 'mw-chromium-outer-sandbox'), 'candidate')
    for (const driver of [reference, interactive]) {
      fs.writeFileSync(calls, '')
      const env = {
        PATH: process.env.PATH, HOME: dir, FIXTURE: profile, MW_REVISION: 'sample',
        MW_REFERENCE_PLAYWRIGHT: preload, MW_REFERENCE_CHROMIUM: '/fixture/chromium',
        MW_QA_DIR: dir, MW_QA_RESULT: path.join(dir, 'result.json'),
        MW_OBSERVED_REVISION: path.join(dir, 'observed'), MW_SCENARIO_TREE: dir,
        MW_CHROMIUM_SANDBOX: '0', MW_GATE_NESTED: '1', CHROMIUM: '/fixture/chromium',
      }
      const run = spawnSync(process.execPath, ['--disable-sigusr1', '--require', preload, driver, 'http://127.0.0.1/', '/model'],
        { cwd: dir, env, encoding: 'utf8', timeout: 10000 })
      assert.equal(run.status, driver === reference ? 0 : 75, run.stderr)
      const launches = fs.readFileSync(calls, 'utf8').split('\n').filter(Boolean).map(line => JSON.parse(line))
      const options = { chromiumSandbox: sandbox }
      if (driver === reference) options.executablePath = env.MW_REFERENCE_CHROMIUM
      assert.deepEqual(launches, sandbox === null ? [] : [options], driver)
      assert.match(run.stderr, sandbox === null ? /capability inaccessible/ : /original browser diagnostic/)
      const result = JSON.parse(run.stdout)
      assert.equal(result.verdict, 'blocked')
      assert.equal(fs.existsSync(env.MW_OBSERVED_REVISION), false)
      if (driver === reference) {
        if (sandbox !== null) {
          assert.ok(run.stderr.includes(`Reference QA Chromium sandbox: ${sandbox ? 'native' : 'isolated runner'}`))
        }
        assert.deepEqual(JSON.parse(fs.readFileSync(env.MW_QA_RESULT, 'utf8')), result)
        assert.match(result.reason, sandbox === null ? /capability inaccessible/ : /genuine launch failure/)
      }
    }
  })
}
