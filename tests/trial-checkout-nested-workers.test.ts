import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, realpathSync } from 'node:fs';
import { mkdir, statfs } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { allocateSessionCheckout, removeSessionCheckout } from '../src/install/worktree-root.js';
import { notSecret } from '../src/model/registry-keys.js';
import { databaseUrl } from './helpers/postgres.js';
import { headlessWorkers } from './helpers/headless-workers.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// #6003: the nested fixture the protected scenarios run — headless workers whose scratch, account
// PATH and TMPDIR sit inside a trial checkout. Under the legacy gate name the registry's credential
// check refuses the account's PATH, and the failed setup must tear its control plane and DB down at
// once; under the name the real allocator gives the same inputs, the same workers set up, claim,
// commit and submit. Both checkouts are then removed by the managed cleanup.

const gateSha = '1073e19' + 'f'.repeat(33);
const gateId = '13d0aa55-1234-4567-89ab-cdef01234567';
const legacyName = 'mainworks-trial-batch-gate-1073e19-13d0aa55';

// A worktree root must sit on durable storage; when the host's tmpdir is a tmpfs, the fixture's
// scratch goes beside the suite's other test data instead.
const TMPFS_MAGIC = 0x01021994;
const scratchParent = async (): Promise<string | undefined> => {
  try { if (Number((await statfs(tmpdir())).type) !== TMPFS_MAGIC) return undefined; } catch { return undefined; }
  const parent = resolve(import.meta.dirname, '../.mainworks/test-data/tmp');
  await mkdir(parent, { recursive: true });
  return parent;
};

test('integration:trial-checkout-nested-workers — nested headless workers under a real allocated gate checkout: the legacy name is refused and torn down promptly, the compact name runs a worker to its submission', { timeout: 240_000 }, async () => {
  const base = await temporaryDirectory('trial-nested', await scratchParent());
  // Warm this process's database cluster before any TMPDIR points into a checkout: the shared
  // template is placed under the tmpdir current at first use, and the legacy checkout below is
  // removed mid-test, which would take a template parked inside it — and its postmaster — with it.
  await databaseUrl('trial-nested-prewarm');
  const saved = { cwd: process.cwd(), PATH: process.env.PATH, TMPDIR: process.env.TMPDIR };
  const enter = async (worktree: string) => {
    const temporary = join(worktree, 'tmp');
    await mkdir(temporary, { recursive: true });
    process.chdir(worktree);
    process.env.TMPDIR = temporary;
  };
  const restore = () => {
    process.chdir(saved.cwd);
    process.env.PATH = saved.PATH;
    if (saved.TMPDIR === undefined) delete process.env.TMPDIR; else process.env.TMPDIR = saved.TMPDIR;
  };
  try {
    // The exact failing component, as the installed allocator named it.
    const legacy = join(base, legacyName);
    await enter(join(legacy, 'checkout'));
    const refused = await headlessWorkers('nested-legacy', 120, 'nested-legacy', false);
    const began = Date.now();
    let failure: unknown = null;
    try { await refused.configure([{ name: 'nested-legacy', kind: 'claude' }]); } catch (error) { failure = error; } finally { await refused.stop(); }
    assert.ok(failure, 'the registry refuses the account whose PATH names the legacy checkout');
    assert.match(String((failure as Error).message ?? failure), /PATH/);
    assert.ok(Date.now() - began < 30_000, `the refused setup failed and tore down promptly (${Date.now() - began} ms)`);
    restore();
    await removeSessionCheckout(base, base, legacy, async () => '');
    assert.equal(existsSync(legacy), false, 'the legacy checkout is removed');

    // The same inputs through the real allocator.
    const gate = await allocateSessionCheckout(base, 'trial', 'batch-gate', gateSha, gateId);
    await enter(gate.worktree);
    const workers = await headlessWorkers('nested-compact', 120, 'nested-compact', false);
    try {
      await workers.configure([{ name: 'nested-compact', kind: 'claude' }]);
      const home = realpathSync(workers.homes.get('nested-compact')!);
      assert.ok(home.startsWith(`${realpathSync(gate.worktree)}/`), `the account's home sits inside the checkout: ${home}`);
      assert.equal(notSecret(`${join(home, 'bin')}:${workers.bin}:/usr/bin:/bin`), true);
      const work = await workers.readyItem('GY-9790');
      const launched = await workers.dispatch(work);
      assert.equal(launched.epoch, 1);
      const item = await workers.submitted(work.id, 1);
      assert.equal(item.lease, null, 'the nested worker submitted and its lease ended');
    } finally { await workers.stop(); }
    restore();
    await removeSessionCheckout(base, base, gate.directory, async () => '');
    assert.equal(existsSync(gate.directory), false, 'the compact checkout is removed');
  } finally { restore(); }
});
