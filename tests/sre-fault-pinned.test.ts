// GY-5498: GY-5436 sat in review for 107 minutes. Its headless product review run wrote its exit file
// at 01:54Z with an empty stdout (a pi account on its limit), yet the item's session handle still said
// `running` at 02:12Z. The loop's own session inventory listed every registered headless run as
// `working` until the run's whole settle chain finished, whatever its exit file said, so a run that
// had exited while its settle was still under way read as a live reviewer and its request was never
// relaunched. The inventory now reports a run whose exit file is written as exited, and the next
// dispatch tick ends its handle.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { Work } from '../src/model.js';
import type { SessionHandle, SessionHandleInput } from '../src/model/sessions.js';
import { loadMasterConfig } from '../src/master/config.js';
import { emptyDispatchCursor } from '../src/dispatch/cursor.js';
import { runDispatchTick } from '../src/dispatch/tick.js';
import { closureHandle, type SessionClosure } from '../src/dispatch/session-sweep.js';
import { spawnHeadless, startHeadlessSession } from '../src/headless-session.js';
import { headlessInventory } from '../src/session-inventory.js';
import { fleet, requested } from './helpers/review-fleet.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

const proof = 'unit:sre-fault-pinned';
const productId = '71ed0c34a61ed8d45ccfa452d5ca241f';
const runName = 'review-opencode-1-71ed0c34-3';

/** The control plane's session writes, applied to the in-memory item. */
function applyHandle(item: Work, input: SessionHandleInput) {
  const sessions = item.sessions ?? [], at = new Date().toISOString();
  const existing = sessions.find(handle => handle.id === input.id);
  const next = { ...existing, ...input, updatedAt: at, ...(input.state === 'finished' ? { endedAt: at } : {}) } as SessionHandle;
  item.sessions = existing ? sessions.map(handle => handle === existing ? next : handle) : [...sessions, next];
}

test(`${proof} — a headless product review run that exited is ended on the next dispatch tick, though its settle has not finished`, { timeout: 60_000 }, async () => {
  const host = await fleet({ name: 'opencode-reviewer', agentName: 'review-opencode-1', kind: 'opencode', concurrency: 2 }, 'opencode-reviewer');
  const config = await loadMasterConfig(host.root);
  const base = requested(1);
  const product = { ...base.autoDispatch!.review!, id: productId, kind: 'product' as const, reason: 'product review is required before this user-facing feature merges' };
  const startedAt = new Date(Date.now() - 18 * 60_000).toISOString();
  const handle = { id: productId, kind: 'review', principal: 'graphyard-master', epoch: null, runtime: 'opencode', host: config.hostId!, workspace: 'wC', tab: null, pane: null,
    agentName: runName, role: 'review:product', head: product.sha, attach: null, transcript: null, subject: `${base.key}: product review ${product.sha.slice(0, 12)}`,
    startedAt, updatedAt: startedAt, endedAt: null, state: 'running', outcome: null, observed: 'working', observedAt: startedAt } as SessionHandle;
  const item = { ...base, autoDispatch: { ...base.autoDispatch!, review: null, product }, sessions: [handle] } as Work;

  // The real headless review session: its runtime prints nothing and exits 1, as a spent account does.
  const scratch = await temporaryDirectory('gy-5498-exited-review', join(process.cwd(), '.graphyard'));
  const bin = join(scratch, 'bin'), directory = join(scratch, 'checkout');
  for (const path of [bin, directory]) await mkdir(path, { recursive: true });
  await writeFile(join(bin, 'opencode'), '#!/bin/sh\nexit 1\n', { mode: 0o755 });
  let finishSettle!: () => void;
  const settling = new Promise<void>(resolve => { finishSettle = resolve; });
  const session = await startHeadlessSession({ name: runName, work: base.key, subject: productId, kind: 'opencode', account: 'opencode-a', args: [], environment: { PATH: `${bin}:/usr/bin:/bin` },
    directory, root: host.root, route: 'review', context: {}, prompt: `Review ${base.key}.`, exec: spawnHeadless, startupMs: 0,
    answer: async output => output,
    // The settle chain (ledger close, checkout removal, account release) is still under way.
    settle: () => settling });
  await assert.rejects(session.settled, /no answer accepted/);
  assert.ok(headlessInventory().sessions.some(entry => entry.name === runName), 'the exited run is still registered while its settle runs');

  const effects = { ...host.effects(() => [item], () => config),
    snapshot: async () => ({ work: [item], now: new Date().toISOString() }),
    inventory: async () => headlessInventory(),
    reconcileReviews: async () => ({ reviews: [], released: [], notLive: [] }),
    recordSession: async (work: Work, input: SessionHandleInput) => applyHandle(work, input),
    endSession: async (closure: SessionClosure) => applyHandle(item, closureHandle(closure)),
    launchProductReview: async () => ({ agentName: 'review-opencode-1-71ed0c34-4' }) };
  try {
    const tick = await runDispatchTick(config, emptyDispatchCursor(config), effects, Date.now);
    const closed = tick.closed.find(closure => closure.id === productId);
    assert.ok(closed, 'the exited product review session is closed on the first tick after its exit');
    assert.equal(closed!.report?.closed, 'ended');
    assert.match(closed!.outcome, new RegExp(`reports session ${runName} as exited`));
  } finally { finishSettle(); }
});
