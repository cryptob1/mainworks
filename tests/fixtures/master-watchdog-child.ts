// A disposable master loop for the watchdog test: it reports the same systemd beats `runDaemon`
// sends and either hangs its first snapshot or fails every snapshot with a read timeout.
//
// Usage: master-watchdog-child.ts hang|fail
import { runDaemon } from '../../src/daemon/run.js';
import { loopConfig, loopEffects, loopState } from '../helpers/loop-fixture.js';

const mode = process.argv[2] === 'hang' ? 'hang' : 'fail';
const config = loopConfig({ hostId: 'watchdog-child' });
const state = loopState(config);
const hung = new Promise<never>(() => {});
const timeout = Object.assign(new Error('The operation was aborted due to timeout'), { name: 'TimeoutError' });

// Production keeps handles that outlive a hung snapshot (timers, sockets, signals). Hold this
// process open the same way so a never-settling read is a hung process, not an unresolved await.
const keepAlive = setInterval(() => {}, 1_000);
const result = await runDaemon(config, state, loopEffects({
  snapshot: async () => mode === 'hang' ? hung : Promise.reject(timeout),
  notify: async beat => { process.send?.({ beat, at: Date.now() }); },
}), {
  intervalMs: 100,
  identity: { pid: process.pid, host: 'watchdog-child' },
  environment: { NOTIFY_SOCKET: '/run/systemd/notify', WATCHDOG_USEC: '400000' },
  signals: ['SIGTERM'],
  log: line => process.send?.({ log: line }),
});
clearInterval(keepAlive);
process.send?.({ done: result.stopped ? 'stopped' : 'completed' });
