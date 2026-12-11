import { test } from 'node:test';
import assert from 'node:assert/strict';
import { bootstrapGate, diagnosticsIntervalMs, runDiagnostics } from '../src/batch-gate.js';
import { batchGatePorts } from '../src/daemon/cycle-batch-gate.js';
import type { Work } from '../src/model.js';
import { mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';

// A diagnostic check that fails again after the items filed for it were done is filed a third time
// within 7 days held for the Lead, so it stops starting new sessions; earlier filings are dispatchable.

const key = 'diagnostic:e2e:catalog';
const day = diagnosticsIntervalMs;

function install() {
  const items: Work[] = [], filed: { hold?: boolean; holdReason?: string }[] = [];
  let clock = Date.parse('2026-11-26T04:00:00Z');
  const reads = mergeWriterReadsFixture({
    now: () => clock, git: async () => '',
    createWork: async input => {
      const name = `GY-${10 * (items.length + 1)}`, at = new Date(clock).toISOString();
      filed.push(input as { hold?: boolean; holdReason?: string });
      items.push({ id: `id-${name}`, key: name, faultKey: key, stage: 'backlog', createdAt: at, stageEnteredAt: at, updatedAt: at } as unknown as Work);
      return { key: name };
    },
  });
  const record = bootstrapGate('owner/project', 'b'.repeat(40));
  let tips = 0;
  /** Closes the last filed item, waits `days`, and runs the diagnostics on a newer main where the check still fails. */
  const failAgain = async (days: number) => {
    if (items.length) items.at(-1)!.stage = 'done';
    clock += days * day;
    record.verified = String.fromCharCode(99 + tips++).repeat(40);
    record.diagnosticsAt = null;
    const ports = { ...batchGatePorts(reads, items), diagnose: async () => ({ failed: ['e2e:catalog'], catalogMs: 1 }), run: async (_commit: string, checks: readonly string[]) => [...checks] };
    assert.deepEqual(await runDiagnostics(ports, record), ['e2e:catalog']);
  };
  return { filed, failAgain };
}

test('unit:diagnostic-repeat-held — the 1st and 2nd filings of a check are dispatchable, the 3rd within 7 days is held for the Lead', async () => {
  const world = install();
  await world.failAgain(0);
  await world.failAgain(1);
  assert.equal(world.filed.length, 2);
  assert.ok(world.filed.every(input => !input.hold && !input.holdReason), 'the first two filings are dispatchable as before');
  await world.failAgain(1);
  assert.equal(world.filed.length, 3, 'the third failure is still filed, so it stays visible');
  assert.equal(world.filed[2]!.hold, true, 'held out of dispatch');
  assert.equal(world.filed[2]!.holdReason, 'This check has failed again after 2 fixes; held for the Lead to decide.');
});

test('unit:diagnostic-repeat-held — filings spread outside 7 days are not held', async () => {
  const world = install();
  await world.failAgain(0);
  await world.failAgain(4);
  await world.failAgain(4);
  assert.equal(world.filed.length, 3);
  assert.ok(world.filed.every(input => !input.hold), 'only one earlier filing is within the window, so none is held');
});
