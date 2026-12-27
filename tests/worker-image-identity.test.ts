import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { catalogImage, warmBase, warmImageTag } from '../src/merge-writer/remote-shard-images.js';
import { repositoryTrialImage, trialDockerfile } from '../src/merge-writer/repository-trial-image.js';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

const digest = 'sha256:' + '3'.repeat(64);
process.env.MAINWORKS_LOCK_ROOT = await temporaryDirectory('image-identity-lock');
process.env.HOME = await temporaryDirectory('image-identity-home');

test('integration:worker-image-identity — only a real ancestor can supply a warm image, even with a matching branch name', async () => {
  const { root, head, git } = await gitRepo({ files: { README: 'base' } });
  git('commit', '--allow-empty', '-qm', 'descendant');
  const other = git('rev-parse', 'HEAD');
  git('branch', other.slice(0, 12), head);
  const sibling = warmImageTag(digest, 'none', other);
  const removed: string[] = [];
  const run: ChildRun = (command, args, options) => {
    if (command === 'git') return defaultChildRun(command, args, options);
    if (args[0] === 'images') return [sibling, sibling + '-pinned'].join('\n');
    if (args[1] === 'inspect' && args.at(-1) !== 'trial') throw Error('absent');
    if (args[1] === 'rm') removed.push(args[2]!);
    return digest;
  };
  assert.equal(await warmBase({ root, sha: head, image: 'trial', run, deadline: Date.now() + 30_000 }, 'v2'), warmImageTag(digest, 'none', head));
  assert.deepEqual(removed, []);
});

test('unit:worker-image-identity — a v1 catalog build cannot evict v2 images', async () => {
  const { root, head } = await gitRepo({ files: { README: 'base' } });
  let catalog = '';
  const removed: string[] = [];
  const run: ChildRun = (command, args, options) => {
    if (command === 'git') return defaultChildRun(command, args, options);
    if (args[1] === 'inspect' && args.at(-1) !== 'trial') throw Error('absent');
    if (args[0] === 'commit') catalog = args.at(-1)!;
    if (args[0] === 'images') return ['a', 'b'].map(c => catalog + '-' + c.repeat(12)).join('\n');
    if (args[1] === 'rm') removed.push(args[2]!);
    return digest;
  };
  const result = await catalogImage({ root, commit: head, image: 'trial', run, deadline: Date.now() + 30_000, version: 'v1' });
  assert.equal(result, catalog);
  assert.deepEqual(removed, []);
});

test('integration:worker-image-identity — the Go build uses the inspected base and exact Git blobs, and releases its temporary alias', async () => {
  const files = { [trialDockerfile]: readFileSync(trialDockerfile, 'utf8'), 'v3/go.mod': 'module example\n', 'v3/go.sum': 'sum\n', '.dockerignore': '.git\n', '.gitattributes': '*.mod eol=crlf\n' };
  const { root, head, git } = await gitRepo({ files });
  const scratch = await temporaryDirectory('image-context');
  let pinned = '', builds = 0;
  const run: ChildRun = (command, args, options) => {
    if (command === 'git') return defaultChildRun(command, args, options);
    if (args[1] === 'inspect') {
      if (args[2] === '--format') return digest;
      throw Error('absent');
    }
    if (args[0] === 'tag') {
      assert.equal(args[1], digest);
      pinned = args[2]!;
    }
    if (args[0] === 'build') {
      assert.ok(pinned);
      assert.equal(args[2], 'MAINWORKS_TRIAL_IMAGE=' + pinned);
      for (const file of [trialDockerfile, 'v3/go.mod', '.dockerignore'] as const)
        assert.equal(readFileSync(join(args.at(-1)!, file), 'utf8'), files[file]);
      builds++;
    }
    if (args[1] === 'rm' && args[2] === pinned) pinned = '';
    return '';
  };
  const build = (tip: string) => repositoryTrialImage({ root, scratch, tip, timeoutMs: 30_000, run, env: {} });
  const original = await build(head);
  writeFileSync(join(root, 'v3/go.sum'), 'changed');
  git('commit', '-qam', 'modules');
  assert.notEqual(await build(git('rev-parse', 'HEAD')), original);
  assert.equal(builds, 2);
  assert.equal(pinned, '');
});

test('integration:worker-image-identity — a commit error still cleans the temporary image and build container', async () => {
  const { root, head } = await gitRepo({ files: { 'package-lock.json': '{}' } });
  let image = '', container = '';
  const removed: string[] = [];
  const run: ChildRun = (command, args, options) => {
    if (command === 'git') return defaultChildRun(command, args, options);
    if (args[1] === 'inspect' && args.at(-1) !== 'trial') throw Error('absent');
    if (args[0] === 'commit') {
      container = args.at(-2)!;
      image = args.at(-1)!;
      throw Error('commit interrupted');
    }
    if (args[0] === 'rm' || args[1] === 'rm') removed.push(args.at(-1)!);
    return digest;
  };
  await assert.rejects(warmBase({ root, sha: head, image: 'trial', run, deadline: Date.now() + 30_000 }, 'v1'), /commit interrupted/);
  assert.match(image, /^mainworks-warm-check:/);
  assert.deepEqual(removed, [image, container]);
});
