import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { cp, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { gitRepo } from './helpers/git-repo.js';
import {
  executionSourceSha, executionSourceTree, verifyExecutedSlowTickReceipt, verifyExecutionDependencies,
  executeSlowTickReceiptRuns, independentSlowTickExecution, pinnedProofFile, pinnedSourceSha, pinnedSourceTree, requiredPasses,
  retainedFailedSlowTickAttempts, retainedFailedSlowTickFixtures, retainedReceiptDirectory, retainedSlowTickReceipt, runLogName,
  slowTickProof, verifyIndependentExecution, verifyRetainedArtifact, verifyRetainedFailedAttemptFixture, verifySlowTickReceipt,
  type RetainedFailedAttemptFixture, type SanitizedLogBinding, type SlowTickReceipt, type SlowTickReceiptRun,
} from './helpers/slow-tick-repeat-receipt.js';

// GY-1907: the twenty-pass receipt GY-1886's AC-1 asked for is a record, not a claim. The retained
// receipt (tests/helpers/slow-tick-repeat-receipt.ts) binds unit:slow-tick-names-cause to the exact
// source it ran on and lists every run it executed; these checks keep it meaningful. They are
// bounded: the judgements run on fixtures, and the one execution here is the proof itself, which
// re-runs the pinned source twenty consecutive times and refuses a receipt that binds another head,
// holds fewer runs than it claims, loses its order, or records any failure.

/** A receipt run's stamp, on the fixture day: run n starts in minute n-1 and ends in minute n, so the sequence is ordered and consecutive. */
const at = (minute: number) => `2026-10-17T09:${String(minute).padStart(2, '0')}:00.000Z`;
const digest = (run: number) => `${String(run % 10).repeat(8)}-${'b'.repeat(56)}`.replace(/-/g, '');
const aRun = (run: number, overrides: Partial<SlowTickReceiptRun> = {}): SlowTickReceiptRun => ({
  run, startedAt: at(run - 1), endedAt: at(run), exitCode: 0, durationMs: 5_000 + run,
  executed: 1, failed: 0, skipped: 0, passed: true, logDigest: digest(run), ...overrides,
});
const aReceipt = (overrides: Partial<SlowTickReceipt> = {}, runs: SlowTickReceiptRun[] = Array.from({ length: requiredPasses }, (_, index) => aRun(index + 1))): SlowTickReceipt => ({
  schema: 1, proof: slowTickProof, pinnedSource: pinnedSourceSha, pinnedTree: pinnedSourceTree,
  command: ['node', '--import', 'tsx', '--test', '--test-reporter=tap', pinnedProofFile],
  recordedAt: at(requiredPasses),
  environment: { node: 'v24.5.0', platform: 'linux', arch: 'x64', cpus: 24, ci: false },
  runs, passed: runs.length, consecutivePasses: runs.length,
  artifact: 'tests/fixtures/some-retained-run-logs', ...overrides,
});
const faultsOf = (receipt: SlowTickReceipt) => verifySlowTickReceipt(receipt).faults;
const includesFault = (faults: string[], expected: string) => faults.some(fault => fault.includes(expected));

test('unit:slow-tick-receipt-source-binding — a receipt is judged by the source it binds: another head, another tree or another proof name is refused, and the exact pinned source passes', () => {
  assert.deepEqual(faultsOf(aReceipt()), [], 'a receipt bound to the exact pinned source verifies');
  const anotherHead = faultsOf(aReceipt({ pinnedSource: 'e'.repeat(40) }));
  assert.ok(includesFault(anotherHead, 'not the exact'), `another head's sha is refused by name: ${anotherHead.join(' | ')}`);
  const anotherTree = faultsOf(aReceipt({ pinnedTree: 'f'.repeat(40) }));
  assert.ok(includesFault(anotherTree, 'tree'), `another tree is refused by name: ${anotherTree.join(' | ')}`);
  const anotherProof = faultsOf(aReceipt({ proof: 'unit:some-other-proof' }));
  assert.ok(includesFault(anotherProof, slowTickProof), `another proof's receipt is refused: ${anotherProof.join(' | ')}`);
  // The binding is to the commit and its tree together: the retained receipt carries both.
  assert.equal(retainedSlowTickReceipt.pinnedSource, pinnedSourceSha);
  assert.equal(retainedSlowTickReceipt.pinnedTree, pinnedSourceTree);
});

test('unit:slow-tick-offline-source — historical and sanitized receipts require distinct exact pairs', () => {
  assert.equal(executionSourceSha, 'e9ee131bd60bc65672c075528ccf1f2d9d59f2d1');
  assert.equal(executionSourceTree, '5d92580c88c29e5f30c98889510d590e5f4c1dc1');
  const fresh = aReceipt({ pinnedSource: executionSourceSha, pinnedTree: executionSourceTree });
  assert.deepEqual(verifyExecutedSlowTickReceipt(fresh).faults, []);
  assert.equal(verifySlowTickReceipt(fresh).ok, false);
  assert.equal(verifyExecutedSlowTickReceipt(retainedSlowTickReceipt).ok, false);
  for (const mixed of [{ ...fresh, pinnedSource: pinnedSourceSha }, { ...fresh, pinnedTree: pinnedSourceTree }]) {
    assert.equal(verifyExecutedSlowTickReceipt(mixed).ok, false);
    assert.equal(verifySlowTickReceipt(mixed).ok, false);
  }
  const fixture = retainedFailedSlowTickFixtures[0];
  const changed = { ...fixture.receipt, pinnedSource: executionSourceSha, pinnedTree: executionSourceTree };
  assert.ok(includesFault(verifyRetainedFailedAttemptFixture({ ...fixture, receipt: changed }).faults, 'historical failure must bind'));
});

test('unit:slow-tick-offline-missing — a checkout with a lookalike proof cannot supply the fixture', async () => {
  const { root, git } = await gitRepo({ label: 'slow-tick-offline', files: { [pinnedProofFile]: slowTickProof } });
  git('update-ref', `refs/replace/${executionSourceSha}`, 'HEAD');
  let started = 0;
  await assert.rejects(executeSlowTickReceiptRuns({ root, runs: 1, onRun: () => started++ }), new RegExp(`missing offline slow-tick fixture ${executionSourceSha}`));
  assert.equal(started, 0);
});

test('unit:slow-tick-offline-dependencies — missing or modified pinned dependencies stop execution', async () => {
  const files = {
    [pinnedProofFile]: slowTickProof, 'package.json': '{}',
    'src/engine.ts': 'engine', 'src/store.ts': 'store', 'src/model.ts': 'model',
    'tests/helpers/temp-dirs.ts': 'scratch', 'src/transitive.ts': 'transitive',
  };
  const { root, git } = await gitRepo({ label: 'slow-tick-dependencies', files });
  const listing = git('ls-tree', '-rz', 'HEAD');
  await verifyExecutionDependencies(root, listing);
  for (const file of ['tests/helpers/temp-dirs.ts', 'src/model.ts'] as const) {
    const without = listing.split('\0').filter(entry => !entry.endsWith(`\t${file}`)).join('\0');
    await assert.rejects(verifyExecutionDependencies(root, without), { message: `missing execution dependency ${file} in ${executionSourceTree}` });
    await rm(join(root, file));
    await assert.rejects(verifyExecutionDependencies(root, listing), { message: `missing extracted execution dependency ${file}` });
    await writeFile(join(root, file), `${files[file]}\n`);
    await assert.rejects(verifyExecutionDependencies(root, listing), { message: `altered execution dependency ${file}` });
    await writeFile(join(root, file), files[file]);
  }
  await writeFile(join(root, 'src/transitive.ts'), 'changed');
  await assert.rejects(verifyExecutionDependencies(root, listing), /altered execution dependency src\/transitive\.ts/);
});

test('unit:slow-tick-receipt-sequence — twenty ordered consecutive executed passes, or the receipt is refused: a missing run, a hole, a reordering, a failure, a crash, a skip or a lost log is named', () => {
  const short = faultsOf(aReceipt({}, aReceipt().runs.slice(1)));
  assert.ok(includesFault(short, `not the required ${requiredPasses}`), `nineteen runs are refused: ${short.join(' | ')}`);
  const holed = aReceipt({}, aReceipt().runs.map((run, index) => index >= 6 ? aRun(index + 2) : run));
  const hole = faultsOf(holed);
  assert.ok(includesFault(hole, 'numbered'), `a receipt that skips run 7 is refused: ${hole.join(' | ')}`);
  const reordered = aReceipt({}, [aRun(2), aRun(1), ...Array.from({ length: requiredPasses - 2 }, (_, index) => aRun(index + 3))]);
  const order = faultsOf(reordered);
  assert.ok(includesFault(order, 'execution order'), `a swapped pair is refused: ${order.join(' | ')}`);
  const broke = aReceipt({ passed: 9, consecutivePasses: 9 }, aReceipt().runs.with(9, aRun(10, { exitCode: 1, failed: 1, passed: false })));
  const failure = faultsOf(broke);
  assert.ok(includesFault(failure, 'a failure breaks the sequence') && includesFault(failure, 'consecutive passes are 9'), `a failed run is refused and names the break: ${failure.join(' | ')}`);
  const misdeclared = faultsOf(aReceipt({ passed: 19, consecutivePasses: 19 }));
  assert.ok(includesFault(misdeclared, 'consecutive passes are 19, not 20') && includesFault(misdeclared, '19 passed run(s) of 20'), `a receipt that under-declares its own runs is refused: ${misdeclared.join(' | ')}`);
  const crashed = faultsOf(aReceipt({}, aReceipt().runs.with(14, aRun(15, { exitCode: null, executed: 0, passed: false }))));
  assert.ok(includesFault(crashed, 'exited null') && includesFault(crashed, 'executed no case'), `a crashed run is refused: ${crashed.join(' | ')}`);
  const skipped = faultsOf(aReceipt({}, aReceipt().runs.with(2, aRun(3, { skipped: 1, passed: false }))));
  assert.ok(includesFault(skipped, 'skipped'), `a skipped case is refused: ${skipped.join(' | ')}`);
  const lost = faultsOf(aReceipt({}, aReceipt().runs.with(19, aRun(20, { logDigest: 'not-a-digest' }))));
  assert.ok(includesFault(lost, 'log digest'), `a run without its log digest is refused: ${lost.join(' | ')}`);
  const unordered = aReceipt(); unordered.runs[7].startedAt = at(0);
  const disorder = faultsOf(unordered);
  assert.ok(includesFault(disorder, 'not ordered'), `a run that starts before its predecessor ended is refused: ${disorder.join(' | ')}`);
  const noArtifact = faultsOf(aReceipt({ artifact: '  ' }));
  assert.ok(includesFault(noArtifact, 'artifact reference'), `a receipt without a durable artifact reference is refused: ${noArtifact.join(' | ')}`);
  const bare = faultsOf(aReceipt({ environment: { node: '', platform: 'linux', arch: 'x64', cpus: 0, ci: false } }));
  assert.ok(includesFault(bare, 'node') && includesFault(bare, 'processors'), `a receipt without its runner environment is refused: ${bare.join(' | ')}`);
});

test('unit:slow-tick-receipt-retained — the retained receipt verifies against the exact pinned source and holds twenty executed passes with their artifact', () => {
  const verdict = verifySlowTickReceipt(retainedSlowTickReceipt);
  assert.deepEqual(verdict.faults, [], `the retained receipt verifies: ${verdict.faults.join(' | ')}`);
  assert.equal(retainedSlowTickReceipt.runs.length, requiredPasses);
  assert.equal(retainedSlowTickReceipt.consecutivePasses, requiredPasses);
  assert.equal(retainedSlowTickReceipt.passed, requiredPasses);
  for (const run of retainedSlowTickReceipt.runs) {
    assert.equal(run.exitCode, 0, `run ${run.run} exited 0`);
    assert.ok(run.executed >= 1 && run.failed === 0 && run.skipped === 0, `run ${run.run} executed the proof cleanly`);
  }
});

test('unit:slow-tick-receipt-durable-artifact — the receipt\'s artifact is a committed repository path whose run logs match their digests; a host path or a log that does not match is refused, and the failed attempt is retained beside it', () => {
  assert.equal(retainedSlowTickReceipt.artifact, retainedReceiptDirectory);
  const durable = verifyRetainedArtifact(retainedSlowTickReceipt, { tracked: true });
  assert.deepEqual(durable.faults, [], `every run log is committed and matches its digest: ${durable.faults.join(' | ')}`);
  const hostPath = faultsOf(aReceipt({ artifact: '/home/someone/.mainworks/worktrees/GY-1907-2/.mainworks/receipts/slow-tick' }));
  assert.ok(includesFault(hostPath, 'absolute host path'), `a workstation path is refused: ${hostPath.join(' | ')}`);
  const escaping = faultsOf(aReceipt({ artifact: '../elsewhere/run-logs' }));
  assert.ok(includesFault(escaping, 'leaves the repository'), `a path outside the repository is refused: ${escaping.join(' | ')}`);
  const tampered = verifyRetainedArtifact({ ...retainedSlowTickReceipt, runs: retainedSlowTickReceipt.runs.with(4, { ...retainedSlowTickReceipt.runs[4], logDigest: 'a'.repeat(64) }) });
  assert.ok(includesFault(tampered.faults, 'run 5\'s retained log digests to') && includesFault(tampered.faults, 'is not this receipt'), `a digest the retained log does not match is refused: ${tampered.faults.join(' | ')}`);
  const unretained = verifyRetainedArtifact(aReceipt());
  assert.ok(includesFault(unretained.faults, `run 1's log is not retained at tests/fixtures/some-retained-run-logs/${runLogName(1)}`), `a reference that resolves to nothing is refused: ${unretained.faults.join(' | ')}`);
  // A failure breaks the sequence and is retained: the first execution's receipt and logs are committed and refused as a twenty-pass claim.
  assert.ok(retainedFailedSlowTickAttempts.length >= 1);
  assert.equal(retainedFailedSlowTickFixtures.length, retainedFailedSlowTickAttempts.length);
  for (const fixture of retainedFailedSlowTickFixtures) {
    const { receipt, sanitizedLogs } = fixture;
    const kept = verifyRetainedFailedAttemptFixture(fixture, { tracked: true });
    assert.deepEqual(kept.faults, [], `the failed attempt at ${receipt.artifact} verifies with its explicit negative-fixture binding: ${kept.faults.join(' | ')}`);
    assert.equal(receipt.pinnedSource, pinnedSourceSha);
    const verdict = verifySlowTickReceipt(receipt);
    assert.equal(verdict.ok, false, 'the failed attempt is never accepted as a passing receipt');
    assert.ok(includesFault(verdict.faults, 'a failure breaks the sequence'), 'the failed attempt is refused as a twenty-pass receipt');
    // General artifact verification stays strict: sanitized logs never pass as original byte identity.
    const strict = verifyRetainedArtifact(receipt, { tracked: true });
    if (sanitizedLogs.length > 0) {
      assert.equal(strict.ok, false, 'general artifact verification remains strict when a failed attempt log is sanitized');
      assert.equal(strict.faults.length, sanitizedLogs.length, `only sanitized runs diverge from original digests: ${strict.faults.join(' | ')}`);
      for (const binding of sanitizedLogs) {
        assert.ok(includesFault(strict.faults, `run ${binding.run}'s retained log digests to ${binding.sanitizedDigest}, not the receipt's ${binding.originalDigest}`), `strict check names the original vs sanitized digest for run ${binding.run}: ${strict.faults.join(' | ')}`);
      }
    } else {
      assert.deepEqual(strict.faults, [], `an unsanitized failed attempt at ${receipt.artifact} verifies strictly: ${strict.faults.join(' | ')}`);
    }
  }
});

test('unit:slow-tick-sanitized-failed-attempt-binding — the sanitized failed-attempt log is bound separately to its exact sanitized bytes, modifying those bytes breaks the binding, and the historical failure remains rejected', async () => {
  const fixture: RetainedFailedAttemptFixture = retainedFailedSlowTickFixtures[0];
  const binding: SanitizedLogBinding = fixture.sanitizedLogs[0];
  assert.equal(binding.run, 1);
  assert.equal(binding.originalDigest, '02e137aab6520447678d9d35d78cebc9b34670df7506b666e384bfaee8c49491');
  assert.equal(fixture.receipt.runs[0].logDigest, binding.originalDigest, 'the historical receipt preserves the original unsanitized digest');
  assert.equal(binding.sanitizedDigest, 'd2c59fb88b9d2ce3ca25edca3f1001ab66c6ab4c740fa331837894ad47c4676f');
  assert.notEqual(binding.sanitizedDigest, binding.originalDigest, 'sanitized bytes are bound separately, never as original byte identity');
  assert.equal(fixture.receipt.passed, 0);
  assert.equal(fixture.receipt.consecutivePasses, 0);
  assert.equal(verifySlowTickReceipt(fixture.receipt).ok, false, 'the historical failure is still rejected, never a pass');
  // Modifying a single byte of the sanitized log breaks the negative-fixture binding.
  const tempRoot = await mkdtemp(join(tmpdir(), 'slow-tick-sanitized-fixture-'));
  try {
    const copiedArtifact = join(tempRoot, fixture.receipt.artifact);
    await cp(join(process.cwd(), fixture.receipt.artifact), copiedArtifact, { recursive: true });
    assert.deepEqual(verifyRetainedFailedAttemptFixture(fixture, { root: tempRoot }).faults, [], 'an unmodified copy of the sanitized negative fixture verifies');
    const logPath = join(copiedArtifact, runLogName(binding.run));
    await writeFile(logPath, `${await readFile(logPath, 'utf8')}\n`);
    const modified = verifyRetainedFailedAttemptFixture(fixture, { root: tempRoot });
    assert.equal(modified.ok, false, 'modifying the sanitized log breaks the binding');
    assert.ok(includesFault(modified.faults, `run ${binding.run}'s retained sanitized log digests to`) && includesFault(modified.faults, `not the bound sanitized digest ${binding.sanitizedDigest}`), `modified sanitized bytes are refused by digest: ${modified.faults.join(' | ')}`);
  } finally { await rm(tempRoot, { recursive: true, force: true }); }
  // Claiming original byte identity, mismatching the historical digest, or passing a passing receipt is refused.
  const claimedOriginal = verifyRetainedFailedAttemptFixture({ ...fixture, sanitizedLogs: [{ ...binding, sanitizedDigest: binding.originalDigest }] });
  assert.ok(includesFault(claimedOriginal.faults, 'claims original byte identity'), `claiming original byte identity is refused: ${claimedOriginal.faults.join(' | ')}`);
  const wrongOriginal = verifyRetainedFailedAttemptFixture({ ...fixture, sanitizedLogs: [{ ...binding, originalDigest: 'b'.repeat(64) }] });
  assert.ok(includesFault(wrongOriginal.faults, 'does not match the receipt\'s'), `a wrong original provenance digest is refused: ${wrongOriginal.faults.join(' | ')}`);
  const passingFixture = verifyRetainedFailedAttemptFixture({ receipt: retainedSlowTickReceipt, sanitizedLogs: [] });
  assert.ok(includesFault(passingFixture.faults, 'never a passing receipt'), `a passing receipt is refused as a failed-attempt fixture: ${passingFixture.faults.join(' | ')}`);
});

test('unit:slow-tick-independent-execution-retained — the retained output of the hosted CI runner\'s execution verifies the committed receipt by digest at the pinned source with twenty exit-0 runs; another receipt, another source or a failed run is refused', async () => {
  const receiptDigest = createHash('sha256').update(await readFile(join(process.cwd(), retainedReceiptDirectory, 'receipt.json'))).digest('hex');
  assert.deepEqual(verifyIndependentExecution(independentSlowTickExecution, receiptDigest).faults, [], 'the CI execution verified this exact committed receipt');
  assert.equal(independentSlowTickExecution.head.length, 40);
  assert.ok(includesFault(verifyIndependentExecution(independentSlowTickExecution, 'f'.repeat(64)).faults, 'does not verify'), 'an execution of another receipt is refused');
  const otherSource = { ...independentSlowTickExecution, output: independentSlowTickExecution.output.map(line => line.replace(pinnedSourceSha, 'e'.repeat(40))) };
  assert.ok(includesFault(verifyIndependentExecution(otherSource, receiptDigest).faults, 'does not verify'), 'an execution at another source is refused');
  const failedRun = { ...independentSlowTickExecution, output: independentSlowTickExecution.output.map(line => line.replace('exit statuses 0,0,0', 'exit statuses 0,1,0')) };
  assert.ok(includesFault(verifyIndependentExecution(failedRun, receiptDigest).faults, 'run 2 exited 1'), 'a failed run breaks the sequence');
  const missingRun = { ...independentSlowTickExecution, output: independentSlowTickExecution.output.map(line => line.replace('exit statuses 0,', 'exit statuses ')) };
  assert.ok(includesFault(verifyIndependentExecution(missingRun, receiptDigest).faults, '19 exit statuses'), 'a missing run is refused');
  const local = { ...independentSlowTickExecution, output: independentSlowTickExecution.output.map(line => line.replace('ci true', 'ci false')) };
  assert.ok(includesFault(verifyIndependentExecution(local, receiptDigest).faults, 'not run on a CI runner'), 'a run on a non-CI host is refused');
});

// CI's sharded suite sits at its 6-minute bound per shard, and this execution takes ~110 s of
// twenty sequential runs (far more on a slower disk), so a shard leaves it to the proof producer,
// which runs the whole file. A bounded runner — the merge trial bounds a file at five minutes —
// cannot host the 900 s this test declares either, and defers the same way; the runner that
// enforces a bound names it to the file (MAINWORKS_FILE_TIMEOUT_MS, tests/helpers/bounded-tests.mjs).
const deferred = process.env.SHARD
  ? 'a CI shard leaves the twenty-run execution to the proof producer'
  : Number(process.env.MAINWORKS_FILE_TIMEOUT_MS ?? Infinity) < 900_000
    ? `a runner bounding this file at ${process.env.MAINWORKS_FILE_TIMEOUT_MS} ms leaves the twenty-run execution to the proof producer`
    : false;

test('integration:slow-tick-exact-head-twenty-consecutive — twenty offline runs verify at the sanitized source separately from historical evidence', { timeout: 900_000, skip: deferred }, async t => {
  const execution = await executeSlowTickReceiptRuns();
  try {
    const verdict = verifyExecutedSlowTickReceipt(execution.receipt);
    assert.deepEqual(verdict.faults, [], `the executed receipt verifies: ${verdict.faults.join(' | ')}`);
    assert.equal(execution.receipt.pinnedSource, executionSourceSha);
    assert.equal(execution.receipt.pinnedTree, executionSourceTree);
    assert.equal(verifySlowTickReceipt(execution.receipt).ok, false);
    assert.equal(execution.receipt.runs.length, requiredPasses);
    assert.equal(execution.receipt.consecutivePasses, requiredPasses);
    assert.equal(execution.receipt.passed, 20);
    for (const run of execution.receipt.runs) {
      const tap = await readFile(join(process.cwd(), execution.receipt.artifact, runLogName(run.run)), 'utf8');
      assert.ok(tap.includes(`ok 1 - ${slowTickProof}`), `run ${run.run} holds the passing case`);
      assert.match(tap, /^# skipped 0$/m);
      assert.match(tap, /^# fail 0$/m);
      assert.equal(run.executed, 1);
      assert.equal(run.skipped, 0);
    }
    const logs = verifyRetainedArtifact(execution.receipt, { root: process.cwd() });
    assert.deepEqual(logs.faults, [], `every executed run's log matches its digest: ${logs.faults.join(' | ')}`);
    const last = join(process.cwd(), execution.receipt.artifact, runLogName(requiredPasses));
    await writeFile(last, `${await readFile(last, 'utf8')}\n`);
    assert.ok(includesFault(verifyRetainedArtifact(execution.receipt).faults, `run ${requiredPasses}'s retained log digests to`));
    const retained = verifySlowTickReceipt(retainedSlowTickReceipt);
    assert.deepEqual(retained.faults, [], `the retained receipt still verifies: ${retained.faults.join(' | ')}`);
    const retainedLogs = verifyRetainedArtifact(retainedSlowTickReceipt);
    assert.deepEqual(retainedLogs.faults, [], `the retained receipt's logs still match: ${retainedLogs.faults.join(' | ')}`);
    // The execution's output names what it verified, so the independent producer's retained
    // evidence identifies the pinned source, the retained receipt (by digest) and its own runs.
    const retainedDigest = createHash('sha256').update(await readFile(join(process.cwd(), retainedReceiptDirectory, 'receipt.json'))).digest('hex');
    const { environment, runs } = execution.receipt;
    t.diagnostic(`verified ${retainedReceiptDirectory}/receipt.json sha256 ${retainedDigest} for ${slowTickProof} at ${pinnedSourceSha} (tree ${pinnedSourceTree})`);
    t.diagnostic(`sanitized execution at ${executionSourceSha} (tree ${executionSourceTree}): ${runs.length} consecutive passes, ${runs.reduce((sum, run) => sum + run.skipped, 0)} skips on node ${environment.node} ${environment.platform}/${environment.arch}, ${environment.cpus} cpus, ci ${environment.ci}; exit statuses ${runs.map(run => run.exitCode).join(',')}; log sha256 ${runs.map(run => run.logDigest.slice(0, 12)).join(',')}`);
  } finally { await execution.release({ logs: true }); }
});
