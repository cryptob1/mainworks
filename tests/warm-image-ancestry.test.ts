import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChildRun } from '../src/child-runner.js';
import { warmBase, warmImageTag, warmLockHash } from '../src/merge-writer/remote-shard-images.js';

// A v2 trial reuses a cached warm image only when it is the base tip's own or a verified ancestor of the
// base tip; an image from unrelated history, or whose ancestry git cannot tell, is never reused: a fresh seed is built.
const image = 'mainworks-trial:ancestry-fixture', digest = `sha256:${'ab'.repeat(32)}`;
const [older, base, head, stranger] = ['1', '2', '3', '4'].map(digit => digit.repeat(40)) as [string, string, string, string];
const lockA = '{"name":"fixture","lockfileVersion":3,"packages":{}}', lockB = '{"name":"fixture","lockfileVersion":3,"packages":{"node_modules/x":{}}}';
const hashA = warmLockHash(lockA), hashB = warmLockHash(lockB);
type Ancestry = (ancestor: string, of: string) => 'yes' | 'no' | 'unknown';

/** A fake Docker and git: images are tags in a map; a build records a commit; `git rev-parse --disambiguate` resolves short names
 *  (uniquely by default, or by `resolve`); `git merge-base` takes only full commits and answers by `ancestry`. */
function fakeHost(input: { locks: Record<string, string>; ancestry: Ancestry; cached: string[]; buildFails?: boolean; resolve?: (prefix: string) => string }) {
  const tags = new Map<string, string>([[image, digest], ...input.cached.map(tag => [tag, `sha256:${'cd'.repeat(32)}`] as [string, string])]);
  const calls: string[] = [];
  const run: ChildRun = async (command, args) => {
    calls.push([command, ...args].join(' '));
    if (command === 'git') {
      const [, , verb, ...rest] = args;
      if (verb === 'show') {
        const lock = input.locks[rest[0]!.split(':')[0]!];
        if (lock === undefined) throw new Error('fatal: path not in tree');
        return lock;
      }
      if (verb === 'rev-parse') {
        const prefix = rest[0]!.replace(/^--disambiguate=/, '');
        if (input.resolve) return input.resolve(prefix);
        return [older, base, head, stranger].filter(commit => commit.startsWith(prefix)).join('\n');
      }
      if (verb === 'merge-base') {
        if (!/^[0-9a-f]{40}$/.test(rest[1]!)) throw new Error(`fatal: merge-base was handed an unresolved name ${rest[1]}`);
        const answer = input.ancestry(rest[1]!, rest[2]!);
        if (answer === 'yes') return '';
        throw Object.assign(new Error(answer === 'no' ? 'not an ancestor' : `fatal: Not a valid commit name ${rest[1]}`), { status: answer === 'no' ? 1 : 128 });
      }
      if (verb === 'cat-file') throw new Error('fatal: path not in tree');
    }
    if (command === 'docker') {
      if (args[0] === 'image' && args[1] === 'inspect') {
        const id = tags.get(args.at(-1)!);
        if (!id) throw new Error(`Error: No such image: ${args.at(-1)}`);
        return id;
      }
      if (args[0] === 'images') return [...tags.keys()].filter(tag => tag.startsWith(`${args[1]}:`)).join('\n');
      if (args[0] === 'commit') { tags.set(args.at(-1)!, `sha256:${'ef'.repeat(32)}`); return ''; }
      if (args[0] === 'tag') { tags.set(args[2]!, tags.get(args[1]!)!); return ''; }
      if (args[0] === 'image' && args[1] === 'rm') { tags.delete(args[2]!); return ''; }
      if (args[0] === 'run' || args[0] === 'rm') return '';
    }
    if (command === 'sh') {
      if (input.buildFails) throw Object.assign(new Error('build failed'), { stderr: 'npm ci: the lockfile does not match package.json' });
      return '';
    }
    throw new Error(`unexpected ${command} ${args.join(' ')}`);
  };
  const select = () => warmBase({ root: '/repo', sha: head, baseTip: base, image, run, deadline: Date.now() + 60_000 }, 'v2');
  return { tags, calls, select, built: () => calls.some(call => call.startsWith('docker commit ')) };
}
const sameLock = { [older]: lockA, [base]: lockA, [head]: lockA, [stranger]: lockA };

test('unit:warm-image-ancestry — the base tip\'s own image and a proven ancestor\'s are reused without a build', async () => {
  const own = fakeHost({ locks: sameLock, ancestry: () => 'no', cached: [warmImageTag(digest, hashA, base), warmImageTag(digest, hashA, stranger)] });
  assert.equal(await own.select(), warmImageTag(digest, hashA, base));
  const ancestor = fakeHost({ locks: sameLock, ancestry: (commit, of) => commit === older && of === base ? 'yes' : 'no', cached: [warmImageTag(digest, hashA, older)] });
  assert.equal(await ancestor.select(), warmImageTag(digest, hashA, older));
  assert.ok(ancestor.calls.includes(`git -C /repo merge-base --is-ancestor ${older} ${base}`), 'ancestry of the resolved full commit is checked against the base tip');
  assert.equal(own.built() || ancestor.built(), false, 'no image was built');
});

const unverified: [string, Ancestry][] = [['unrelated history', () => 'no'], ['unknown ancestry', () => 'unknown']];
for (const [kind, ancestry] of unverified) {
  test(`unit:warm-image-ancestry — a cached image of ${kind} is never reused; a fresh seed is built from the base tip`, async () => {
    const stray = warmImageTag(digest, hashA, stranger), host = fakeHost({ locks: sameLock, ancestry, cached: [stray] });
    const chosen = await host.select();
    assert.notEqual(chosen, stray, 'the unverified image is not reused');
    assert.equal(chosen, warmImageTag(digest, hashA, base), 'a fresh image seeded from the trusted base tip');
    assert.ok(host.calls.includes(`git -C /repo merge-base --is-ancestor ${stranger} ${base}`), 'ancestry of the resolved full commit was asked');
    assert.equal(host.built(), true, 'the fresh seed was built');
  });
}

// GY-5382: a cached image's short commit name must resolve to exactly one full object before its ancestry is asked.
const unresolved: [string, (prefix: string) => string][] = [
  ['resolves to no object', () => ''],
  ['is an ambiguous short name', prefix => `${prefix}${'a'.repeat(28)}\n${prefix}${'b'.repeat(28)}`],
  ['cannot be looked up', () => { throw new Error('fatal: not a git repository'); }],
];
for (const [kind, resolve] of unresolved) {
  test(`unit:warm-image-ancestry — a cached image whose commit ${kind} is never reused and its ancestry is never asked`, async () => {
    const stray = warmImageTag(digest, hashA, stranger), host = fakeHost({ locks: sameLock, ancestry: () => 'yes', cached: [stray], resolve });
    const chosen = await host.select();
    assert.equal(chosen, warmImageTag(digest, hashA, base), 'a fresh image seeded from the trusted base tip');
    assert.ok(host.calls.includes(`git -C /repo rev-parse --disambiguate=${stranger.slice(0, 12)}`), 'the short name was resolved');
    assert.equal(host.calls.some(call => call.includes(' merge-base ')), false, 'an unresolved name is never handed to merge-base');
    assert.equal(host.built(), true, 'the fresh seed was built');
  });
}

test('unit:warm-image-ancestry — a changed lockfile seeds from the trial\'s own commit and never under the base tip\'s name', async () => {
  const host = fakeHost({ locks: { [base]: lockA, [head]: lockB }, ancestry: () => 'no', cached: [warmImageTag(digest, hashA, base), warmImageTag(digest, hashB, stranger)] });
  const chosen = await host.select();
  assert.equal(chosen, warmImageTag(digest, hashB, head), 'the seed carries the trial\'s lockfile and commit');
  assert.equal(host.tags.has(warmImageTag(digest, hashB, base)), false, 'the candidate seed is not promoted to the trusted base');
  assert.equal(host.built(), true);
});

test('unit:warm-image-ancestry — with no eligible image and a failing build the trial fails with a clear reason', async () => {
  const stray = warmImageTag(digest, hashA, stranger), host = fakeHost({ locks: sameLock, ancestry: () => 'no', cached: [stray], buildFails: true });
  await assert.rejects(host.select(), /no cached warm image[\s\S]*verified ancestor of 222222222222[\s\S]*could not be built[\s\S]*lockfile does not match/);
});
