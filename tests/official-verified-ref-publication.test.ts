import { legacyName } from '../bin/legacy-names.mjs';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { chmod, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { batchGateStep } from '../src/daemon/cycle-batch-gate.js';
import { gateRecordPath, readGateRecord } from '../src/batch-gate.js';
import { guideText } from '../src/guide.js';
import { isReleaseRepository, mainworksRepository, mainworksUpstreamUrl, mainworksVerifiedRef, publishedVersion } from '../src/release.js';
import { gateFixture, runGit } from './helpers/publish-tag-fixture.js';
import { gitRepo } from './helpers/git-repo.js';

// GY-5888: a verified Mainworks release reaches its advertised ref, refs/mainworks/verified, from whichever
// official repository name the coordinator record carries, and a publication its records believe complete is
// still caught up when the remote holds no ref. Every case runs the batch gate step over a real bare Git remote
// through the merge writer's own publication and readback ports.

const proof = 'e2e:official-verified-ref-publication';
const formerRepository = `cryptob1/${legacyName}`, formerRef = `refs/${legacyName}/verified`;
type Fixture = Awaited<ReturnType<typeof gateFixture>>;

/** One cycle to the end of every flight it starts, the verified-ref push included. */
async function settled(f: Fixture) {
  const flights = (await batchGateStep(f.cycle()))!;
  await Promise.all([flights.gate, flights.diagnostics, flights.tag, flights.verifiedPush]);
}
const record = (f: Fixture) => readGateRecord(gateRecordPath(f.coordinator))!;
/** The verified ref on the remote, or null when it holds none. */
function remoteRef(f: Fixture): string | null {
  try { const sha = runGit(f.origin, ['rev-parse', '--verify', '--quiet', mainworksVerifiedRef]); return /^[0-9a-f]{40}$/.test(sha) ? sha : null; }
  catch { return null; }
}
/** Whether the bare `origin` holds `ref`. */
const holds = (origin: string, ref: string) => { try { runGit(origin, ['rev-parse', '--verify', '--quiet', ref]); return true; } catch { return false; } };
const pushes = (f: Fixture) => f.calls.filter(call => call.args.includes('push'));
const refPushes = (f: Fixture) => pushes(f).filter(call => call.args.at(-1)!.endsWith(`:${mainworksVerifiedRef}`));
const readbacks = (f: Fixture) => f.calls.filter(call => call.args.includes('ls-remote'));
const tagOf = (f: Fixture, commit: string) => `v${publishedVersion(commit, new Date(Number(runGit(f.coordinator, ['show', '-s', '--format=%ct', commit])) * 1000))}`;

test(`${proof} — the batch gate publishes refs/mainworks/verified through the merge writer for either official repository name, and never for a fork or another repository`, { timeout: 180_000 }, async () => {
  assert.deepEqual([mainworksRepository, formerRepository, 'Cryptob1/Mainworks', `fork/${legacyName}`, 'fork/mainworks', `${mainworksRepository}-copy`, 'owner/other'].map(isReleaseRepository),
    [true, true, true, false, false, false, false]);
  for (const repository of [mainworksRepository, formerRepository, 'Cryptob1/Mainworks']) {
    const f = await gateFixture(repository, undefined, { verifiedRef: true });
    await settled(f); await settled(f);
    const served = record(f).verified!;
    const commit = await f.merge(); await settled(f); await settled(f);
    assert.equal(record(f).verified, commit);
    assert.equal(remoteRef(f), commit, `${repository}: the verified commit is the ref`);
    assert.equal(readbacks(f).length, 2, `${repository}: each verified commit is read back once`);
    assert.deepEqual(refPushes(f).map(call => call.args), [
      ['-C', f.coordinator, 'push', 'origin', `${served}:${mainworksVerifiedRef}`],
      ['-C', f.coordinator, 'push', 'origin', `${commit}:${mainworksVerifiedRef}`],
    ], `${repository}: the served commit, then each verified commit, goes to exactly the official ref`);
    assert.match(refPushes(f)[0]!.env!.GIT_SSH_COMMAND!, new RegExp(`ssh -i ${f.deployKey} `), 'with the deploy key alone');
    assert.equal(record(f).published, commit);
    assert.equal(await f.reads.remoteVerifiedRef!(), commit, `${repository}: the remote reads back the verified SHA`);
    assert.ok(!pushes(f).some(call => call.args.some(arg => arg.includes(formerRef))), `${repository}: the original ref is never pushed`);
    assert.equal(holds(f.origin, formerRef), false, `${repository}: the remote holds no original ref`);
  }
  for (const repository of [`fork/${legacyName}`, 'fork/mainworks', `${mainworksRepository}-copy`, 'owner/other']) {
    const f = await gateFixture(repository, undefined, { verifiedRef: true });
    await settled(f); await settled(f); await f.merge(); await settled(f); await settled(f);
    assert.equal(remoteRef(f), null, `${repository}: nothing is published at the verified ref`);
    assert.equal(readbacks(f).length, 0, `${repository}: nothing is read back`);
    assert.ok(!pushes(f).some(call => call.args.at(-1)!.endsWith(`:${mainworksVerifiedRef}`)), `${repository}: no push names the official ref`);
  }
});

test(`${proof} — a record that believes it published and a release tag recorded complete still catch a missing verified ref up, read it back, and never push it again`, { timeout: 180_000 }, async () => {
  // The reads the predecessor wired for this name: no verified-ref publication at all, while the record still says published.
  const f = await gateFixture(formerRepository);
  await f.gate();
  const tip = await f.merge(); await f.gate();
  assert.equal(record(f).verified, tip);
  assert.equal(record(f).published, tip, 'the record believes it published');
  assert.equal(remoteRef(f), null, 'but the remote holds no verified ref');
  await f.deploy(tip); await f.gate();
  const tag = tagOf(f, tip);
  assert.equal(record(f).releaseTagged, tip, 'the tag publication is recorded complete');
  assert.equal(pushes(f).length, 1, 'the tag alone was pushed');
  assert.equal(remoteRef(f), null, 'the tag went out; the ref is still missing');

  // The loop restarts onto the release whose reads publish this name's verified ref.
  Object.assign(f.reads, { pushVerified: f.production.pushVerified, remoteVerifiedRef: f.production.remoteVerifiedRef });
  f.restart();
  await settled(f);
  assert.equal(remoteRef(f), tip, 'the missing ref is caught up to the verified commit');
  assert.equal(runGit(f.origin, ['ls-remote', f.origin, mainworksVerifiedRef]), `${tip}\t${mainworksVerifiedRef}`, 'the exact-ref readback resolves the verified SHA');
  assert.equal(readbacks(f).length, 1, 'the remote is read back once');
  assert.deepEqual(refPushes(f).map(call => call.args.at(-1)), [`${tip}:${mainworksVerifiedRef}`], 'the verified commit, pushed once');
  assert.equal(record(f).published, tip);
  assert.equal(pushes(f).length, 2, 'the tag is not pushed again');
  assert.equal(runGit(f.origin, ['rev-parse', `refs/tags/${tag}`]), tip, 'the existing tag is unchanged');

  // Repeating the cycle pushes nothing; a restarted loop reads the ref back once more and still pushes nothing.
  for (let cycle = 0; cycle < 3; cycle++) await settled(f);
  assert.equal(readbacks(f).length, 1, 'repeated cycles read nothing more back for the same verified commit');
  f.restart();
  await settled(f); await settled(f);
  assert.equal(readbacks(f).length, 2, 'a restarted loop reads the ref back once more');
  assert.equal(refPushes(f).length, 1, 'and pushes nothing: the remote already holds the verified commit');
  assert.equal(runGit(f.origin, ['ls-remote', f.origin, mainworksVerifiedRef]), `${tip}\t${mainworksVerifiedRef}`);
  assert.equal(holds(f.origin, formerRef), false, 'the original ref is never advanced');
  assert.ok(!pushes(f).some(call => call.args.some(arg => arg.includes(formerRef))));
});

test(`${proof} — a remote that cannot be read or refuses the verified ref is reported with its own words and retried each cycle, and the commit is recorded published only once the remote takes it`, { timeout: 180_000 }, async () => {
  const f = await gateFixture(formerRepository, undefined, { verifiedRef: true });
  await settled(f); await settled(f);
  const tip = await f.merge(); await settled(f); await settled(f);
  assert.equal(remoteRef(f), tip);
  const key = 'batch-gate:verified-ref', line = () => f.cycle().state.actions[key];
  runGit(f.origin, ['update-ref', '-d', mainworksVerifiedRef]);
  const before = refPushes(f).length;

  // The remote cannot be read: the loop says so and pushes nothing.
  f.restart();
  const read = f.reads.remoteVerifiedRef!;
  f.reads.remoteVerifiedRef = async () => { runGit(f.coordinator, ['ls-remote', join(f.origin, '..', 'nowhere.git'), mainworksVerifiedRef]); return null; };
  await settled(f);
  assert.equal(line()?.state, 'failed');
  assert.match(line()!.detail, new RegExp(`^Could not publish the verified commit ${tip.slice(0, 12)} at ${mainworksVerifiedRef}: the remote could not be read: `));
  assert.equal(refPushes(f).length, before, 'nothing is pushed to a remote that could not be read');
  assert.equal(record(f).published, tip, 'and the record is left as it was');
  f.reads.remoteVerifiedRef = read;

  // The remote reads back but cannot take the write: its ref directory refuses it, and each cycle retries.
  const refs = join(f.origin, 'refs', 'mainworks');
  await chmod(refs, 0o555);
  try {
    await settled(f);
    assert.equal(line()?.state, 'failed');
    assert.match(line()!.detail, new RegExp(`^Could not publish the verified commit ${tip.slice(0, 12)} at ${mainworksVerifiedRef}`));
    assert.match(line()!.detail, /Permission denied.*failed to update ref/s, "the failure carries the remote's own words");
    assert.equal(remoteRef(f), null, 'the refused push moved nothing');
    await settled(f);
    assert.equal(refPushes(f).length, before + 2, 'a refused push is retried on the next cycle');
    assert.equal(line().state, 'failed', 'and keeps being reported while it is refused');
    assert.equal(remoteRef(f), null);
  } finally { await chmod(refs, 0o755); }
  // The remote takes it again: the retry publishes the verified commit and answers the failure.
  await settled(f);
  assert.equal(runGit(f.origin, ['ls-remote', f.origin, mainworksVerifiedRef]), `${tip}\t${mainworksVerifiedRef}`);
  assert.equal(refPushes(f).length, before + 3);
  assert.equal(line().state, 'done');
  assert.match(line()!.detail, new RegExp(`^Published the verified commit ${tip.slice(0, 12)} at ${mainworksVerifiedRef}`));
  assert.equal(record(f).published, tip);
  assert.ok(!record(f).notes?.some(note => note.startsWith('verified-ref: ')), 'no verified-ref note remains');
  await settled(f);
  assert.equal(refPushes(f).length, before + 3, 'a published ref is not pushed again');
});

test(`${proof} — only the record's verified commit is ever published: never main's unverified tip, nothing for a record naming none, and a remote already past the verified commit is left where it is`, { timeout: 180_000 }, async () => {
  const f = await gateFixture(mainworksRepository, undefined, { verifiedRef: true });
  await settled(f); await settled(f);
  const served = record(f).verified!;
  const first = await f.merge(); await settled(f); await settled(f);
  assert.equal(record(f).verified, first);
  // A remote still at the older verified commit is brought forward to the verified one.
  runGit(f.origin, ['update-ref', mainworksVerifiedRef, served]);
  f.restart(); await settled(f);
  assert.equal(remoteRef(f), first);
  assert.deepEqual(refPushes(f).slice(-1).map(call => call.args.at(-1)), [`${first}:${mainworksVerifiedRef}`]);

  // The gate cannot run: main's next tip stays unverified while the ref is missing.
  const unverified = await f.merge();
  assert.notEqual(unverified, first);
  f.reads.trial = async () => { throw new Error('the trial host is unreachable'); };
  runGit(f.origin, ['update-ref', '-d', mainworksVerifiedRef]);
  f.restart(); await settled(f);
  assert.equal(record(f).verified, first, 'the unverified tip is not verified');
  assert.equal(remoteRef(f), first, "the catch-up publishes the verified commit, never main's tip");
  assert.deepEqual(refPushes(f).slice(-1).map(call => call.args.at(-1)), [`${first}:${mainworksVerifiedRef}`]);
  assert.ok(!refPushes(f).some(call => call.args.at(-1)!.startsWith(`${unverified}:`)), 'no push ever names the unverified tip');

  // A record naming no verified commit publishes nothing.
  runGit(f.origin, ['update-ref', '-d', mainworksVerifiedRef]);
  await writeFile(gateRecordPath(f.coordinator), JSON.stringify({ ...record(f), verified: null, published: null, lastOutcome: null, inFlight: null }));
  f.restart(); await settled(f);
  const published = refPushes(f).length;
  assert.equal(remoteRef(f), null, 'no verified commit, no publication');
  assert.equal(record(f).verified, null);

  // A remote already holding a newer commit is never moved backward; a ref that merely shares the name is not read as it.
  runGit(f.origin, ['update-ref', mainworksVerifiedRef, unverified]);
  runGit(f.origin, ['update-ref', `${mainworksVerifiedRef}-copy`, served]);
  await writeFile(gateRecordPath(f.coordinator), JSON.stringify({ ...record(f), verified: first, published: first }));
  f.restart(); await settled(f);
  assert.equal(remoteRef(f), unverified, 'the newer ref stays');
  assert.equal(refPushes(f).length, published, 'nothing is forced over it');
  assert.match(f.cycle().state.actions['batch-gate:verified-ref']!.detail, new RegExp(`already holds ${unverified.slice(0, 12)}`));
  assert.equal(await f.reads.remoteVerifiedRef!(), unverified);
  // Nor is a commit this checkout cannot place: an unrelated history at the ref is left where it is.
  const stray = await gitRepo({ label: 'stray', files: { 'unrelated.txt': 'unrelated\n' } });
  runGit(stray.root, ['push', '-q', '--force', f.origin, `HEAD:${mainworksVerifiedRef}`]);
  f.restart(); await settled(f);
  assert.equal(await f.reads.remoteVerifiedRef!(), runGit(stray.root, ['rev-parse', 'HEAD']), 'the stray ref stays');
  assert.equal(refPushes(f).length, published, 'and nothing is forced over it');
});

test(`${proof} — the guides name the exact-ref readback command, which resolves the verified SHA on the real remote, and the transition off the original ref`, { timeout: 180_000 }, async () => {
  const command = /git ls-remote (\S+) (refs\/mainworks\/verified)/g;
  for (const topic of ['publishing', 'upgrade']) {
    const matches = [...guideText(topic).matchAll(command)];
    assert.ok(matches.length >= 1, `guide ${topic} names the readback command`);
    for (const [, url, ref] of matches) assert.deepEqual([url, ref], [mainworksUpstreamUrl, mainworksVerifiedRef], `guide ${topic}: the command reads exactly the verified ref on the canonical upstream`);
  }
  // The transition off the original ref is documented without spelling the former name where a person reads it.
  const publishing = guideText('publishing');
  assert.ok(!publishing.includes(legacyName), 'guide publishing says Mainworks');
  assert.match(publishing, /git ls-remote https:\/\/github\.com\/cryptob1\/mainworks 'refs\/\*\/verified'/);
  for (const text of ['refs/<former-name>/verified', 'no longer moved', 'No watcher', 'A current watcher', 'A watcher on a stale source', 'checkedAt',
    'mainworks db status', 'mainworks db backup FILE', 'mainworks db verify FILE', 'restore', 'starting the old binaries on the newer database', 'Migrate each stale watcher separately'])
    assert.ok(publishing.includes(text), `guide publishing carries ${text}`);
  assert.match(guideText('upgrade'), /never main's unverified tip/);
  // The command's shape, run against the real remote: the SHA is the verified commit.
  const f = await gateFixture(mainworksRepository, undefined, { verifiedRef: true });
  await settled(f); await settled(f);
  const tip = await f.merge(); await settled(f); await settled(f);
  assert.equal(runGit(f.origin, ['ls-remote', f.origin, mainworksVerifiedRef]), `${tip}\t${mainworksVerifiedRef}`);
  assert.equal(record(f).verified, tip);
});
