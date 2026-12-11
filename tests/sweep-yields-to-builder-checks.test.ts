// GY-5795: at 14:49Z 12-11 the non-blocking post-verify sweep took all 4 heavy-job slots on the only ready build machine for up to
// 45 minutes while 18 Builder trial checks waited "for a free build machine". The sweep and the daily run are now one heavy job at the
// lowest priority: one build-machine slot, taken after every queued merge trial and every waiting Builder check that could take it; their
// suite runs whole on that machine and their catalog in parts on it, taking a free slot more only while nothing waits for one.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { until } from './helpers/until.js';
import { gitRepo } from './helpers/git-repo.js';
import { mergeTrialRunFixture, mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';
import { batchGatePorts } from '../src/daemon/batch-gate-ports.js';
import { mergeWriterReads } from '../src/daemon/cycle-merge-writer.js';
import { loopConfig } from './helpers/loop-fixture.js';
import { runBuilderTrial } from '../src/merge-writer/worker-check.js';
import { acquireVerificationSlot, heldSlots, slotHolders, slotsDirectoryVariable, sweepLabel, testMergeLabel, writeMachines, type HeldSlot } from '../src/master/verification-slots.js';
import type { MergeTrialRun, runMergeTrial } from '../src/merge-writer/executor.js';
import type { HostReading } from '../src/merge-writer/remote-shards.js';
import { machineName } from '../src/model/machine-load.js';

const build = 'gy-compute@build-a', commit = 'b'.repeat(40), since = 'a'.repeat(40);
const ids = Array.from({ length: 6 }, (_, index) => `case-${index + 1}`);

/** A loop whose slots live in `slots`, a 12-core Lead and a 24-core build machine (4 heavy-job slots), with the catalog `ids`, each case about 3.5 minutes. */
async function world(label: string) {
  const root = await temporaryDirectory(label);
  const slots = await temporaryDirectory('slots', root);
  writeMachines(slots, [{ name: 'lead', local: true, away: false, cores: 12, busy: 0, celsius: 40 }, { name: build, away: false, cores: 24, busy: 0, celsius: 40 }]);
  const saved = { slots: process.env[slotsDirectoryVariable], poll: process.env.MAINWORKS_VERIFICATION_POLL_MS };
  process.env[slotsDirectoryVariable] = slots; process.env.MAINWORKS_VERIFICATION_POLL_MS = '10';
  const restore = () => {
    for (const [name, value] of [[slotsDirectoryVariable, saved.slots], ['MAINWORKS_VERIFICATION_POLL_MS', saved.poll]] as const) if (value === undefined) delete process.env[name]; else process.env[name] = value;
  };
  const sweepSlots = () => heldSlots(slots).filter(entry => entry.owner?.label === sweepLabel);
  const suites: { trialHost?: string; files: readonly string[] }[] = [], here: string[] = [], parts: { host: string; cases: string[]; sweepSlots: number }[] = [];
  let open = true, running = 0, mostAtOnce = 0;
  const reading: HostReading = { name: build, cores: 24, busy: 0, steal: 0, celsius: null, limit: 90, away: false };
  const reads = mergeWriterReadsFixture({
    git: async args => {
      if (args[0] === 'diff') return 'src/a.ts\n';
      if (args[0] === 'ls-tree') return ids.map(id => `${args.includes('-r') ? 'e2e/cases/' : ''}${id}.json`).join('\n');
      const path = args[0] === 'show' ? args[1]!.slice(args[1]!.indexOf(':') + 1) : '';
      if (path === 'tests/helpers/timing-baseline.json') return JSON.stringify({ files: { 'tests/slow.test.ts': 200_000 } });
      if (path.startsWith('e2e/cases/')) return JSON.stringify({ id: path.slice(10, -5), steps: [{ kind: 'command', name: 'runs', run: 'node tests/slow.test.ts' }] });
      if (path === 'tests/slow.test.ts') return 'export const ok = true;\n';
      return '';
    },
    // The loop's own merge-writer trial, its runMergeTrial substituted: a trial on this machine queues for a heavy-job slot there.
    trial: mergeWriterReads(loopConfig({ repository: 'o/r' }), root, async () => '', { base: `${root}/managed`, record: async () => ({}),
      trial: async input => {
        const proofs = input.e2eProofs ?? [];
        if (proofs.length) here.push(...proofs); else suites.push({ ...(input.trialHost ? { trialHost: input.trialHost } : {}), files: input.changedFiles });
        return mergeTrialRunFixture({ tests: { passed: 1, failed: [], files: input.changedFiles.length }, e2e: proofs.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 })) } as unknown as MergeTrialRun);
      } }).trial,
    gate: {
      root, repository: 'o/r',
      catalogHosts: async () => ({ hosts: [reading], close: async () => {},
        run: async (host, _index, cases) => {
          parts.push({ host, cases: [...cases], sweepSlots: sweepSlots().length });
          mostAtOnce = Math.max(mostAtOnce, ++running);
          await until(() => open, 'the test lets the part finish', 30_000);
          await new Promise(resolve => setTimeout(resolve, 30));
          running--;
          return cases.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
        } }),
    },
  });
  const diagnose = () => batchGatePorts({ ...reads, git: reads.git! }, []).diagnose(commit, since);
  return { root, slots, restore, sweepSlots, suites, here, parts, diagnose, mostAtOnce: () => mostAtOnce, hold: () => { open = false; }, open: () => { open = true; } };
}

test('unit:tests/sweep-yields-to-builder-checks.test.ts — with Builder checks and a merge trial queued, the sweep holds at most one build-machine slot and each of them takes a freed slot ahead of it; nothing of the sweep runs on the Lead', { timeout: 90_000 }, async () => {
  const line = await world('sweep-yields');
  const held: HeldSlot[] = [], order: string[] = [], violations: string[] = [];
  const builders = new Map<string, { waiting: boolean; finish?: () => void }>();
  const sampler = setInterval(() => {
    const sweeping = line.sweepSlots().length, waiting = [...builders].filter(([, check]) => check.waiting).map(([key]) => key);
    if (waiting.length && sweeping > 1) violations.push(`the sweep held ${sweeping} slots while ${waiting.join(', ')} waited`);
    // What master status shows as heavyJobs.holders: none of the sweep's on this machine.
    for (const holder of slotHolders(line.slots)) if (holder.label === sweepLabel && holder.host !== machineName(build)) violations.push(`the sweep holds a slot on ${holder.host}`);
  }, 5);
  sampler.unref();
  let sweep: ReturnType<typeof line.diagnose> | null = null;
  const results: Promise<unknown>[] = [], stop = new AbortController();
  let stopped = false;
  try {
    // The Lead is full, and four merge trials hold the build machine's four slots.
    for (const label of ['session suite A', 'session suite B']) held.push(await acquireVerificationSlot({ directory: line.slots, label, pollMs: 10 }));
    for (const key of ['GY-M1', 'GY-M2', 'GY-M3', 'GY-M4']) held.push(await acquireVerificationSlot({ directory: line.slots, label: testMergeLabel(key), step: 'merge trial', preferHost: true, pollMs: 10 }));
    assert.deepEqual(held.slice(2).map(slot => slot.host), [build, build, build, build]);

    // Three Builder checks wait for the build machine; they poll far slower than the sweep, as a real check's 15 s poll does.
    const repo = await gitRepo({ root: `${line.root}/repo`, files: { 'a.txt': 'a\n' } });
    repo.git('commit', '-q', '--allow-empty', '-m', 'head');
    const head = repo.git('rev-parse', 'HEAD');
    const trial = (async (input: Parameters<typeof runMergeTrial>[0]) => {
      const check = builders.get(input.key!)!;
      check.waiting = false; order.push(input.key!);
      if (!stopped) await new Promise<void>(done => { check.finish = done; });
      return { build: 'pass', tests: { passed: ['a.test.ts'], failed: [], files: 1 }, logTail: '' };
    }) as unknown as typeof runMergeTrial;
    for (const key of ['GY-B1', 'GY-B2', 'GY-B3']) {
      builders.set(key, { waiting: true });
      results.push(runBuilderTrial({ root: repo.root, base: line.root, baseBranch: 'main', head, work: { key, criteria: [] }, trial, slots: line.slots, pollMs: 300, signal: stop.signal }));
    }
    // A fifth merge trial queues for a slot, and the sweep of the verified commit starts.
    const merge = acquireVerificationSlot({ directory: line.slots, label: testMergeLabel('GY-M5'), step: 'merge trial', preferHost: true, pollMs: 10 }).then(slot => { order.push('GY-M5'); held.push(slot); return slot; });
    await new Promise(resolve => setTimeout(resolve, 400));
    line.hold();
    sweep = line.diagnose();
    void sweep.then(() => order.push('sweep done'));
    const sweepStarted = () => line.suites.length > 0 || line.sweepSlots().length > 0;
    await new Promise(resolve => setTimeout(resolve, 200));
    assert.equal(sweepStarted(), false, 'the sweep waits while every slot is held');

    // Each freed slot goes first to the queued merge trial, then to the Builder checks while they may hold more, and only then to the sweep.
    const started = () => order.filter(key => key.startsWith('GY-B')).length;
    const free = async (index: number, next: string, taken: () => boolean) => {
      held[index]!.release();
      await until(() => taken() || sweepStarted(), `${next} takes the freed slot`, 10_000);
      assert.equal(sweepStarted(), false, `the sweep leaves the freed slot to ${next}`);
    };
    await free(2, 'the queued merge trial', () => order.includes('GY-M5'));
    await merge;
    await free(3, 'a waiting Builder check', () => started() === 1);
    await free(4, 'another waiting Builder check', () => started() === 2);
    // Two Builder checks hold the half of the machine they may; the third cannot take the next slot, so the sweep does.
    held[5]!.release();
    await until(() => line.suites.length === 1, 'the sweep takes the slot no waiting check could take');
    assert.equal(line.sweepSlots().length, 1, 'the sweep holds one slot');
    assert.deepEqual(line.suites[0], { trialHost: build, files: ['src/a.ts'] }, 'its affected tests run whole on the build machine');
    await until(() => line.parts.length === 1, 'its catalog starts on its slot');

    // A Builder check ends: the waiting one takes its slot ahead of the sweep, whose next part asks for one more at once.
    const [first] = [...builders].find(([, check]) => check.finish)!;
    builders.get(first)!.finish!();
    line.open();
    const third = [...builders.keys()].find(key => !order.includes(key))!;
    await until(() => order.includes(third), `${third} takes the freed slot`, 10_000);
    assert.equal(violations.length, 0, violations.join('; '));

    // Everyone else finishes; the sweep runs its remaining parts and ends.
    for (const check of builders.values()) await until(() => !!check.finish, 'every check runs').then(() => check.finish!());
    held.splice(0).forEach(slot => slot.release());
    await sweep;
    await Promise.all(results);
    assert.deepEqual(violations, []);
    assert.deepEqual(line.here, [], 'no catalog case ran on the Lead');
    assert.ok(line.parts.every(part => part.host === build), 'every catalog part ran on the build machine');
    assert.deepEqual(line.parts.flatMap(part => part.cases).sort(), ids.map(id => `e2e:${id}`).sort(), 'every case ran once');
    assert.equal(line.sweepSlots().length, 0, 'the sweep gives its slots back');
  } finally {
    clearInterval(sampler);
    stopped = true; stop.abort();
    line.open();
    for (const check of builders.values()) check.finish?.();
    held.splice(0).forEach(slot => slot.release());
    await Promise.allSettled([...results, ...sweep ? [sweep] : []]);
    line.restore();
  }
});

test('unit:tests/sweep-yields-to-builder-checks.test.ts — with no other heavy job queued, the sweep uses the free build-machine slots and finishes', { timeout: 60_000 }, async () => {
  const line = await world('sweep-free');
  try {
    const result = await line.diagnose();
    assert.deepEqual(result.failed, [], 'the sweep finishes with nothing failing');
    assert.deepEqual(line.suites, [{ trialHost: build, files: ['src/a.ts'] }], 'its affected tests run whole on the build machine');
    assert.ok(line.parts.length >= 3, `the catalog runs in parts (${line.parts.length})`);
    assert.ok(line.mostAtOnce() > 1 && line.parts.some(part => part.sweepSlots > 1), `the free slots run parts at once (${line.mostAtOnce()})`);
    assert.ok(line.parts.every(part => part.sweepSlots <= 4), 'never more than the machine has');
    assert.deepEqual(line.here, [], 'no catalog case ran on the Lead');
    assert.deepEqual(line.parts.flatMap(part => part.cases).sort(), ids.map(id => `e2e:${id}`).sort(), 'every case ran once');
    assert.equal(line.sweepSlots().length, 0, 'the sweep gives its slots back');
  } finally { line.restore(); }
});
