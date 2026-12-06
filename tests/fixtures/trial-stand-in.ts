// GY-4971: a stand-in for the detached trial process (src/merge-writer/trial-main.ts). It runs the real
// runTrial on a real checkout under the given trials folder, cancelled by SIGTERM as trial-main is; any
// step past git hangs on a real child that, like a step tearing down containers, does not stop on SIGTERM.
import { writeFileSync } from 'node:fs';
import { defaultChildRun } from '../../src/child-runner.js';
import { runTrial } from '../../src/merge-writer/trial.js';
import { TrialCancelledError } from '../../src/merge-writer/trial-log.js';

const [repo, mergeSha, base, trials, temporary, mode, ready] = process.argv.slice(2) as [string, string, string, string, string, 'complete' | 'hang', string];
const stop = new AbortController();
process.once('SIGTERM', () => stop.abort(new TrialCancelledError('the trial run was stopped')));
try {
  await runTrial({
    root: repo, base, mergeSha, changedFiles: [], timeoutMs: Number(process.env.STAND_IN_TIMEOUT_MS ?? 120_000), key: 'GY-4971', retries: 0,
    environment: { PATH: process.env.PATH! }, temporaryRoots: [temporary], checkoutRoots: [trials], probe: async path => ({ probed: path, volatile: null, freeBytes: 1e12 }),
    signal: stop.signal,
    run: async (command, args, options) => {
      if (command === 'git' || mode === 'complete') return command === 'git' ? defaultChildRun(command, args, options) : '';
      writeFileSync(ready, `${command} ${args.join(' ')}\n`);
      return defaultChildRun('sh', ['-c', 'trap "" TERM; exec sleep 600'], { group: true, timeoutMs: options?.timeoutMs, ...(options?.signal ? { signal: options.signal } : {}) });
    },
  });
  console.log('verdict');
} catch (error) {
  console.log(`ended: ${error instanceof Error ? error.name : String(error)}`);
}
