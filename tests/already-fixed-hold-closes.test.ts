import { after, test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { chmod, mkdir, realpath, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { itemObservation } from './helpers/observation-fixture.js';
import { deliverThroughLedger } from './helpers/ledger-delivery.js';
import type { Engine } from '../src/engine.js';
import type { Store } from '../src/store.js';
import { server } from '../src/server.js';
import { gitRunnerFor } from '../src/merge-writer/local-observation.js';
import { runCycle } from '../src/daemon/cycle.js';
import { daemonEffects } from '../src/daemon/effects.js';
import { emptyDaemonState, type DaemonState } from '../src/daemon/state.js';
import { alreadyFixedClosure, isClosed, isDelivered } from '../src/model/closure.js';
import { plainStatus } from '../src/model/plain-status.js';
import { type MasterConfig, type WorkerProfile } from '../src/master/profiles.js';
import { loopConfig, loopEffects } from './helpers/loop-fixture.js';
import type { Principal, Work } from '../src/model.js';
import { coordinationViewHeader } from '../src/server/work-view.js';
import { listen } from './helpers/http-server.js';
import { apiOk } from './helpers/api.js';

// GY-5160: GY-5156 and GY-5157 sat in ready for over an hour, each held by its worker's blocker
// "Already fixed on main by GY-5152 / GY-5151", while the bottleneck named the Lead and no actor
// closed them. The loop now closes such an item on its next pass, as superseded by the fix the
// blocker names, through the close route and its own checks; a refusal is one note naming the item
// and why it cannot be closed. Driven through the loop's own cycle and its production effect
// against a temporary control plane.
const proof = 'integration:already-fixed-hold-closes';
const repository = 'owner/already-fixed';
const operator: Principal = { id: 'human-operator', role: 'admin', sessionKind: 'human' };
const coordinator: Principal = { id: 'master-loop', role: 'coordinator', sessionKind: 'ai' };
const worker: Principal = { id: 'builder', role: 'worker' };
const credentials = [operator, coordinator, worker].map(principal => ({ ...principal, token: `already-fixed-${principal.id}-${'x'.repeat(32)}` }));
const token = (id: string) => credentials.find(credential => credential.id === id)!.token;
const loopId = 'already-fixed-loop-operator';
/** What a blocked fixture item must prove; the two items delivered as fixes prove only the fixture case the ledger helper records. */
const criteria = () => [{ id: 'AC-1', text: 'Works', proofs: [proof, 'e2e:fixture'] }];
const deliveredCriteria = () => [{ id: 'AC-1', text: 'Works', proofs: ['e2e:fixture'] }];
let store: Store, engine: Engine, close: (() => Promise<void>) | undefined, url: string, checkout: string, config: MasterConfig, agentToken: string;

const call = (bearer: string, method: 'GET' | 'POST', path: string, body?: unknown) =>
  apiOk(url, bearer, path, { method, body, headers: path === 'work-snapshot' ? { [coordinationViewHeader]: 'coordination' } : {} as Record<string, string> });
const reload = async (id: string): Promise<Work> => call(token(operator.id), 'GET', `work/${id}`);
const closedEvents = async (id: string) => (await store.pool.query("SELECT actor, payload FROM events WHERE work_id=$1 AND kind='work.closed' ORDER BY seq", [id])).rows as { actor: string; payload: { details: { reason: string } } }[];

/** A ready item its worker claimed and then blocked on, through the routes a worker uses. */
async function blocked(title: string, reason: (key: string) => string): Promise<Work> {
  const item = await call(token(operator.id), 'POST', 'work', { why: 'w', simplest: 's', title, type: 'bug', criteria: criteria(), policy: { checks: ['test'], review: true } }) as Work;
  await call(token(operator.id), 'POST', `work/${item.id}/ready`, {});
  const claimed = await call(token(worker.id), 'POST', `work/${item.id}/claim`, {}) as Work;
  return call(token(worker.id), 'POST', `work/${item.id}/blocked`, { epoch: claimed.epoch, reason: reason(item.key) }) as Promise<Work>;
}

useTestStore('already-fixed-hold-closes', { leaseSeconds: 300, repository }, async ctx => {
  const root = await realpath(await temporaryDirectory('already-fixed'));
  ({ root: checkout } = await gitRepo({ root: join(root, 'checkout'), files: { 'README.md': '# Fixture\n' }, origin: true }));
  ({ store, engine } = ctx); engine.gitRunner = gitRunnerFor(checkout); engine.baseBranch = 'main';
  const secrets = await realpath(await temporaryDirectory('already-fixed-secrets'));
  agentToken = `loop-agent-${randomUUID()}`; const credentialFile = join(secrets, 'operator.token');
  await mkdir(secrets, { recursive: true }); await writeFile(credentialFile, agentToken); await chmod(credentialFile, 0o600);
  const profile = { name: 'one', principal: 'builder', agentName: 'agent-one', mode: 'launch', kind: 'claude', credentialFile: '/srv/one.token', agentArgs: [], approvals: 'auto', environment: {} } as WorkerProfile;
  ({ url, close } = await listen(server(engine, credentials)));
  config = loopConfig({ url, credentialFile: '/outside/c.token', cliPath: '/outside/mainworks.mjs', repository, hostId: 'h', masterAgentName: 'm',
    operatorAgent: { id: loopId, credentialFile }, workers: [profile], run: { masterHeartbeatMinutes: 240 } });
  await call(token(operator.id), 'POST', 'operator-agents', { id: loopId, displayName: 'Loop', capabilities: [], scope: { repositories: [repository], workItems: ['*'] }, token: agentToken, reason: 'the loop applies its decisions' });
});
after(async () => { await close?.(); });

/** The loop over this control plane: its production close effect, with every call that effect makes recorded. */
function world() {
  const posts: { path: string; key: string; status: number }[] = [];
  const fetcher: typeof fetch = async (input, init) => {
    const response = await fetch(input, init);
    posts.push({ path: new URL(String(input)).pathname.replace('/api/', ''), key: new Headers(init?.headers).get('Idempotency-Key') ?? '', status: response.status });
    return response;
  };
  const snapshot = async () => ({ work: (await call(token(coordinator.id), 'GET', 'work-snapshot')).work as Work[], now: new Date().toISOString() });
  const production = daemonEffects(checkout, () => config, { snapshot, fetcher, mutate: async (path, data) => call(token(coordinator.id), 'POST', path, data) });
  const state: DaemonState = emptyDaemonState(config);
  const effects = loopEffects({ snapshot, close: production.close!, credentials: async () => ({}), dispatchTick: async () => {},
    dispatch: async () => { assert.fail('every item is blocked or closed, so nothing is launched'); } });
  return { posts, state, cycle: () => runCycle(config, state, effects, Date.now, undefined, () => {}),
    notes: (item: Work) => Object.entries(state.actions).filter(([key]) => key.startsWith(`already-fixed-close:${item.id}:`)),
    posted: () => posts.map(post => [post.path, post.status] as [string, number]).sort() };
}
/** A real merge of `branch` on main, pushed to the base branch the control plane's checkout reads. */
function land(branch: string, file: string, message: string) {
  git(checkout, 'checkout', '-q', '-b', branch);
  writeFile(join(checkout, file), `${file}\n`);
  git(checkout, 'add', '-A'); git(checkout, 'commit', '-q', '-m', message);
  git(checkout, 'checkout', '-q', 'main'); git(checkout, 'merge', '-q', '--no-ff', '-m', message, branch);
  git(checkout, 'push', '-q', 'origin', 'main');
  return git(checkout, 'rev-parse', 'HEAD');
}
/** The item submitted by its worker is delivered the one way production delivers now: the merge writer's ledger. */
async function deliver(item: Work, sha: string) {
  const submitted = await engine.observe(item.id, (await engine.store.workItem(item.id))!.revision,
    itemObservation(item, sha, 'b'.repeat(40), { reviews: [{ reviewer: 'independent', sha, state: 'APPROVED', body: 'Approved.' }] }));
  return deliverThroughLedger(engine, submitted.id, git(checkout, 'rev-parse', 'HEAD'));
}

test(`${proof} — on its next pass the loop closes a ready item whose blocker says main already fixes it, as superseded by the fix the blocker names; one that cannot be closed gets one note`, { timeout: 120_000 }, async () => {
  // The fix: an item a worker built and submitted, delivered on a real merge commit that reaches the base branch.
  const fix = await lifecycle(engine, operator, { type: 'bug', title: 'Known red on main: test:tests/cli-renewal-hang.test.ts', criteria: deliveredCriteria() },
    { claim: worker, workspace: { host: 'test', path: '/tmp/already-fixed/fix', branch: 'mainworks/gy-1-1' }, submit: { pr: 1 } });
  const base = git(checkout, 'rev-parse', 'HEAD');
  const mergeSha = land('mainworks/gy-1-1', 'fix.txt', `Merge ${fix.key}`);
  assert.equal((await deliver(fix, 'a'.repeat(40))).stage, 'done');
  // A commit on a side branch that never reached main.
  git(checkout, 'checkout', '-q', '-b', 'side'); writeFile(join(checkout, 'side.txt'), 'side\n'); git(checkout, 'add', '-A'); git(checkout, 'commit', '-q', '-m', 'unlanded'); git(checkout, 'checkout', '-q', 'main');
  const unlanded = git(checkout, 'rev-parse', 'side');
  // An item still in flight, which one blocker names as its fix.
  const other = await lifecycle(engine, operator, { type: 'bug', title: 'Known red on main: the second fix', criteria: deliveredCriteria() },
    { claim: worker, workspace: { host: 'test', path: '/tmp/already-fixed/second', branch: 'mainworks/gy-2-1' }, submit: { pr: 2 } });

  // The state the incident left: ready items, each held by its worker's blocker.
  const byItem = await blocked('Diagnostic failure on main: test:tests/cli-renewal-hang.test.ts', key =>
    `Already fixed on main by ${fix.key} (merge commit ${mergeSha}, direct child of failing sweep commit ${base}). ${fix.key} fixed the exact 34 !== 3 assertion in tests/cli.test.ts and pinned unit:cli-renewal-hang-pinned in tests/cli-renewal-hang.test.ts. Verified on HEAD ${base.slice(0, 10)} with 'node --import tsx --test tests/cli-renewal-hang.test.ts' (1 pass, 0 fail). Close/drop ${key} as duplicate of ${fix.key}.`);
  const byCommit = await blocked('Diagnostic failure on main: test:tests/smoke-installed-masters-compiled-pinned.test.ts', key =>
    `Already fixed on main; nothing is left to change. The sweep of ${base} (merged 01:29Z) failed because tests/capacity-wait-no-wake.test.ts had no entry in tests/helpers/compiled-launch-tests.d/. It was fixed exactly that before this item was filed: merge ${mergeSha} (2026-12-07T01:58Z) adds tests/helpers/compiled-launch-tests.d/capacity-wait-no-wake.json and the pin tests/smoke-installed-masters-compiled-pinned-pinned.test.ts. This worktree started at the base tip ${base.slice(0, 10)}, which holds that merge. Next action: mainworks lead close ${key} REASON --superseded-by ${mergeSha}.`);
  const undelivered = await blocked('Diagnostic failure on main: fixed by an item not yet delivered', key => `Already fixed on main by ${other.key} (merge commit ${'c'.repeat(40)}), which is still in flight.`);
  const offBase = await blocked('Diagnostic failure on main: names a commit that never landed', () => `Already fixed on main in merge ${unlanded}.`);
  const unknown = await blocked('Diagnostic failure on main: names an item that does not exist', () => 'Already fixed on main by GY-99999.');
  const person = await blocked('Diagnostic failure on main: needs a person', () => 'the staging credential expired; the owner must issue a new token');
  const code = await blocked('Diagnostic failure on main: a failing test', () => 'tests failed: AssertionError: expected 2 to equal 3 in tests/export.test.ts');
  for (const item of [byItem, byCommit, undelivered, offBase, unknown, person, code]) {
    assert.deepEqual([item.stage, item.ready, item.lease, item.pipeline?.interventions.blocked], ['ready', true, null, 1], `${item.key} sits in ready, held by its blocker`);
  }

  const { posts, cycle, notes, posted } = world();

  // The next pass: closed, each as superseded by the fix its blocker names, with the blocker as the reason.
  await cycle();
  const closedItem = await reload(byItem.id);
  assert.equal(closedItem.stage, 'done', `${byItem.key} is closed on the loop's next pass, not left held`);
  assert.ok(isClosed(closedItem) && !isDelivered(closedItem), 'closed, and counted as no delivery');
  assert.deepEqual([closedItem.closure!.kind, closedItem.closure!.ref, closedItem.closure!.from, closedItem.closure!.by], ['superseded', fix.key, 'ready', loopId]);
  assert.equal(closedItem.closure!.reason, byItem.blocker);
  assert.equal(closedItem.blocker, null);
  const closedCommit = await reload(byCommit.id);
  assert.deepEqual([closedCommit.stage, closedCommit.closure!.kind, closedCommit.closure!.ref], ['done', 'superseded', mergeSha]);
  for (const item of [closedItem, closedCommit]) {
    const events = await closedEvents(item.id);
    assert.deepEqual(events.map(event => event.actor), [loopId], `${item.key}: one closing, by the loop's identity`);
    assert.equal(events[0]!.payload.details.reason, item.closure!.reason);
    assert.match(plainStatus(item, Date.now()).sentence, new RegExp(`^Closed as superseded \\(${item.closure!.ref}\\): `), 'the owner reads what it was closed as and why');
  }

  // What the loop cannot close: one note naming the item and the control plane's reason; the item stays as it was.
  for (const [item, why] of [
    [undelivered, `${other.key} is not delivered, so it has not superseded ${undelivered.key}`],
    [offBase, `Commit ${unlanded} is not an ancestor of the base branch`],
    [unknown, 'GY-99999 is not an existing work item'],
  ] as const) {
    const held = await reload(item.id);
    assert.deepEqual([held.stage, held.blocker, held.closure ?? null], ['ready', item.blocker, null], `${item.key} is not closed on a refusal`);
    assert.equal(notes(item).length, 1, `one note for ${item.key}: ${JSON.stringify(notes(item))}`);
    const [key, note] = notes(item)[0]!;
    assert.deepEqual([key, note.work, note.state, note.principal], [`already-fixed-close:${item.id}:${item.blockedAt}`, item.key, 'failed', loopId]);
    assert.match(note.detail, new RegExp(`^Could not close ${item.key}.*: .*${why}`));
  }

  // A blocker that does not say main fixes the item is nobody's to close here: it stays, with no note.
  for (const item of [person, code]) {
    const held = await reload(item.id);
    assert.deepEqual([held.stage, held.blocker], ['ready', item.blocker]);
    assert.deepEqual(notes(item), []);
  }
  assert.equal((await reload(fix.id)).stage, 'done', 'the delivered fix is untouched');
  assert.notEqual((await reload(other.id)).stage, 'done', 'the item still in flight is untouched');
  assert.deepEqual(posted(), [
    [`work/${byCommit.id}/close`, 200], [`work/${byItem.id}/close`, 200], [`work/${offBase.id}/close`, 422], [`work/${undelivered.id}/close`, 422], [`work/${unknown.id}/close`, 422],
  ].sort(), `one close post per item whose blocker says main already fixes it: ${JSON.stringify(posts)}`);
  assert.deepEqual(posts.slice(0, 2).map(post => post.key), [`already-fixed-close:${byItem.id}:${byItem.blockedAt}`, `already-fixed-close:${byCommit.id}:${byCommit.blockedAt}`]);

  // The pass after: the closed items are not posted again; each refusal is tried again and stays one note.
  const afterFirst = posts.length;
  await cycle();
  assert.deepEqual(posts.slice(afterFirst).map(post => [post.path, post.status, post.key]).sort(), [
    [`work/${offBase.id}/close`, 422, `already-fixed-close:${offBase.id}:${offBase.blockedAt}`], [`work/${undelivered.id}/close`, 422, `already-fixed-close:${undelivered.id}:${undelivered.blockedAt}`],
    [`work/${unknown.id}/close`, 422, `already-fixed-close:${unknown.id}:${unknown.blockedAt}`],
  ].sort());
  assert.equal((await closedEvents(byItem.id)).length, 1);
  for (const item of [undelivered, offBase, unknown]) assert.deepEqual([notes(item).length, notes(item)[0]![1].state, notes(item)[0]![1].attempts], [1, 'failed', 2], `${item.key}: still one note`);

  // The named fix lands: the retry that stood refused now closes the item, and its note gives way.
  land('mainworks/gy-2-1', 'second.txt', `Merge ${other.key}`);
  assert.equal((await deliver(other, 'd'.repeat(40))).stage, 'done');
  await cycle();
  const late = await reload(undelivered.id);
  assert.deepEqual([late.stage, late.closure!.kind, late.closure!.ref], ['done', 'superseded', other.key], `${undelivered.key} closes once the fix it names is delivered`);
  assert.deepEqual([notes(undelivered).length, notes(undelivered)[0]![1].state], [1, 'done']);
  assert.deepEqual([(await reload(offBase.id)).stage, notes(offBase)[0]![1].state, notes(offBase)[0]![1].attempts], ['ready', 'failed', 3], 'the item naming a commit that never landed is still held, on its one note');
  assert.deepEqual([(await reload(unknown.id)).stage, notes(unknown)[0]![1].attempts], ['ready', 3], 'and so is the one naming an item that does not exist');
});

test(`${proof} — while the control plane cannot judge the fix the item is noted and tried again; the first pass that can closes it`, { timeout: 120_000 }, async () => {
  // What earlier passes could not close is closed by hand, so the passes below meet only their own item.
  for (const open of (await call(token(coordinator.id), 'GET', 'work-snapshot')).work)
    if (open.stage !== 'done' && alreadyFixedClosure(open.blocker ?? '', open.key)) await call(token(operator.id), 'POST', `work/${open.id}/close`, { kind: 'obsolete', reason: 'Closed by hand: the fix it names never landed' });
  const { cycle, notes, posted } = world();
  const fix = await lifecycle(engine, operator, { type: 'bug', title: 'Known red on main: a fix the control plane cannot vouch for yet', criteria: deliveredCriteria() },
    { claim: worker, workspace: { host: 'test', path: '/tmp/already-fixed/third', branch: 'mainworks/gy-3-1' }, submit: { pr: 3 } });
  const mergeSha = land('mainworks/gy-3-1', 'third.txt', `Merge ${fix.key}`);
  assert.equal((await deliver(fix, 'f'.repeat(40))).stage, 'done');
  const item = await blocked('Diagnostic failure on main: the control plane has no checkout', () => `Already fixed on main in merge ${mergeSha}.`);
  // Without a checkout the control plane cannot verify the commit is on the base branch, so it answers 503.
  const runner = engine.gitRunner; engine.gitRunner = null;
  try { await cycle(); } finally { engine.gitRunner = runner; }
  assert.deepEqual([(await reload(item.id)).stage, posted()], ['ready', [[`work/${item.id}/close`, 503]]]);
  assert.equal(notes(item).length, 1, `one note: ${JSON.stringify(notes(item))}`);
  assert.match(notes(item)[0]![1].detail, /^Could not close GY-\d+, whose blocker says main already fixes it: Mainworks refused work\/[0-9a-f-]+\/close \(503\): The control plane has no checkout to verify that the superseding commit is on the base branch$/);
  // With a checkout again, the next pass closes it and the note gives way.
  await cycle();
  const closed = await reload(item.id);
  assert.deepEqual([closed.stage, closed.closure!.kind, closed.closure!.ref], ['done', 'superseded', mergeSha]);
  assert.deepEqual([notes(item).length, notes(item)[0]![1].state, notes(item)[0]![1].attempts], [1, 'done', 2]);
  assert.deepEqual(posted(), [[`work/${item.id}/close`, 200], [`work/${item.id}/close`, 503]]);
});

test(`${proof} — a blocker closes an item only when it says main already fixes it and names the fix`, () => {
  const key = 'GY-5156';
  for (const [blocker, ref] of [
    ['Already fixed on main by GY-5152 (merge commit ed3a80db331f3ec406ed338070d9c279577d3ebd, direct child of failing sweep commit 404aa4aecb3a6c5acb2f7af446f747d578464c7e). Close/drop GY-5156 as duplicate of GY-5152.', 'GY-5152'],
    ['Already fixed on main; nothing is left to change. The sweep of 404aa4aecb3a (merged 01:29Z) failed. GY-5151 fixed exactly that: merge 2cb5e80f12676df296ef459edea56167860b6f4e adds the entry. Close GY-5157.', 'GY-5151'],
    ['Already fixed on main; nothing is left to change. The sweep of 404aa4aecb3a (merged 01:29Z) failed: merge 2cb5e80f12676df296ef459edea56167860b6f4e adds the entry. Close GY-5156.', '2cb5e80f12676df296ef459edea56167860b6f4e'],
    ['Fixed on main in merge abc1234.', 'abc1234'],
    ['GY-5152 already fixed this and it landed on main as merge commit fff0001.', 'GY-5152'],
    ['main already has the fix: merge fff0001.', 'fff0001'],
    ['Already on main; GY-9 fixed it.', 'GY-9'],
    ['Already fixed on the base branch by GY-9.', 'GY-9'],
    ['The fix already landed on main as merge fff0002.', 'fff0002'],
    ['It already merged into main in GY-9.', 'GY-9'],
  ] as const) assert.deepEqual(alreadyFixedClosure(blocker, key), { ref }, blocker);
  for (const blocker of [
    'the staging credential expired; the owner must issue a new token',
    'tests failed: AssertionError: expected 2 to equal 3 in tests/export.test.ts',
    'Already fixed in this branch; the trial host has no image to run the proofs (merge fff0001 pending)',
    'Already fixed on main', 'Already fixed on main by GY-5156 itself.',
    'GY-5152 holds the host slot GY-5156 waits for',
    'waits on GY-5152 to go live',
    'I already ran the suite like GY-5152 did; nothing fails in main, but the staging credential expired',
    'on main the test already failed before my change; GY-5152 saw it too',
    "The flaky test already failed on main in GY-5152's trial; a credential is needed to rerun it",
    'GY-5152 already touched this on main, but the export still fails here: the staging credential expired',
    'The sweep of this already ran on main; GY-5152 holds the slot I need',
    'Already done on main, like GY-5152 was; a token is needed to finish',
  ]) assert.equal(alreadyFixedClosure(blocker, key), null, blocker);
});
