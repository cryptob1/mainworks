import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync } from 'node:fs';
import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { basename, join } from 'node:path';
import { acquireKeptBaseBuild, keptBaseBuild, keptBaseBuildMarker } from '../src/merge-writer/trial-environment.js';
import { tempOwnerMarker, writeTempOwner } from '../src/tmp-reclaim.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

const proof = 'unit:trial-kept-lock-lifetime';
const acquisition = (base: string) => {
  const sha = 'a'.repeat(40);
  const unexpected = async (): Promise<string> => assert.fail('a blocked acquisition must not touch Git');
  return { base, sha, entry: keptBaseBuild(base, sha), needsExclusive: true, deadline: 100, now: () => 0,
    nearRoot: async () => null, gitAt: unexpected, gitRoot: unexpected, onTimeout: (detail: string) => new Error(detail) };
};

test(`${proof} — missing and invalid kept-lock parents fail without entering the contention wait`, async () => {
  const root = await temporaryDirectory('kept-parent');
  const base = join(root, 'trials'), options = acquisition(base);
  const take = () => acquireKeptBaseBuild({ ...options, onWait: () => assert.fail('filesystem error became contention') });
  await assert.rejects(take(), { code: 'ENOENT', path: `${options.entry}.lock` });
  assert.equal(existsSync(base), false);
  await writeFile(base, 'invalid parent');
  await assert.rejects(take(), { code: 'ENOTDIR', path: `${options.entry}.lock` });
  assert.equal(await readFile(base, 'utf8'), 'invalid parent');
  await rm(base);
  await mkdir(base);
  await writeFile(`${options.entry}.lock`, 'invalid lock');
  await assert.rejects(take(), { code: 'EEXIST' });
  assert.equal(await readFile(`${options.entry}.lock`, 'utf8'), 'invalid lock');
});

test(`${proof} — cancelling or timing out a contender leaves the live builder and its evidence alone`, async () => {
  const base = await temporaryDirectory('kept-owner'), options = acquisition(base);
  const lock = `${options.entry}.lock`, owner = tempOwnerMarker(lock);
  await mkdir(lock);
  await writeTempOwner(lock);
  const before = await readFile(owner, 'utf8');
  const controller = new AbortController();
  let waits = 0;
  await assert.rejects(acquireKeptBaseBuild({ ...options, signal: controller.signal,
    onWait: () => { waits++; controller.abort(new Error('cancelled contender')); } }), /cancelled contender/);
  assert.equal(waits, 1);
  await assert.rejects(acquireKeptBaseBuild({ ...options, now: () => options.deadline,
    onWait: () => assert.fail('expired deadline scheduled a wait') }), /waited for another pass/);
  assert.equal(await readFile(owner, 'utf8'), before);
  assert.deepEqual(readdirSync(base).sort(), [basename(lock), basename(owner)].sort());
  assert.equal(existsSync(keptBaseBuildMarker(options.entry)), false);
});
