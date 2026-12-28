'use strict'
const fs = require('node:fs')

// Older installed full gates predate the explicit mount. Recognize only
// the restrictive Bubblewrap supervisor inside its private PID namespace.
// Never search the command or candidate arguments for isolation flags.
function legacyGate() {
  const init = fs.statSync('/proc/1/exe')
  const bwrap = fs.statSync('/usr/bin/bwrap')
  if (init.dev !== bwrap.dev || init.ino !== bwrap.ino || (bwrap.mode & 0o022)) return false
  // Host root appears as the overflow UID in a single-user namespace.
  if (bwrap.uid !== 0 && bwrap.uid !== 65534) return false
  const argv = fs.readFileSync('/proc/1/cmdline', 'utf8').split('\0').slice(1)
  const switches = new Set(['--unshare-all', '--unshare-user', '--disable-userns',
    '--die-with-parent', '--new-session', '--clearenv', '--unshare-pid', '--unshare-net',
    '--unshare-ipc', '--unshare-uts', '--unshare-cgroup', '--unshare-cgroup-try'])
  const flags = new Set()
  for (const arg of argv) {
    if (!switches.has(arg)) break
    flags.add(arg)
  }
  return ['--unshare-all', '--unshare-user', '--disable-userns'].every(flag => flags.has(flag))
}

function isolatedJob() {
  const status = fs.readFileSync('/proc/self/status', 'utf8')
  if (!/^NoNewPrivs:\s+1$/m.test(status) || !/^CapEff:\s+0+$/m.test(status)) return false
  const map = fs.readFileSync('/proc/self/uid_map', 'utf8').trim().split(/\s+/)
  if (map.length !== 3 || map[2] !== '1') return false
  const interfaces = fs.readFileSync('/proc/net/dev', 'utf8').trim().split('\n').slice(2)
  return interfaces.length === 1 && /^\s*lo:/.test(interfaces[0])
}

// The capability lives outside the checkout and survives the clean
// environments of the benchmark, Coordinator and interactive QA wrapper.
// Neither executable selection nor a failed namespace probe grants it.
function chromiumSandbox() {
  if (process.platform !== 'linux') return true
  const marker = '/mw-chromium-outer-sandbox'
  let device
  try {
    device = fs.lstatSync(marker)
  } catch (error) {
    if (error.code !== 'ENOENT') throw error
    try {
      if (!legacyGate()) return true
    } catch (probe) {
      // Ordinary hosts often restrict access to PID 1 or lack Bubblewrap.
      if (['ENOENT', 'EACCES', 'EPERM'].includes(probe.code)) return true
      throw probe
    }
  }
  if (device && (!device.isCharacterDevice() || device.rdev !== 0x103)) return true
  const mounts = fs.readFileSync('/proc/self/mountinfo', 'utf8').split('\n').map(line => line.split(' '))
  const readOnly = path => mounts.some(fields => fields[4] === path && fields[5].split(',').includes('ro'))
  return !(readOnly('/') && (!device || readOnly(marker)) && isolatedJob())
}

module.exports = { chromiumSandbox }
