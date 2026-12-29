import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { delimiter, join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { reportsOpencodeVersion, resolveTrialOpencode, trialOpencodeInstall, type OpencodeInstall } from './helpers/opencode-release.js';

// The offline /inputs/opencode.tar.gz path of the login-home database test, exercised with a stand-in
// archive whose sha256 the spec pins. The URL is unreachable: any download attempt would fail the test.
const unreachable = 'http://127.0.0.1:9/opencode-linux-x64-baseline.tar.gz';
const sha256 = (bytes: Buffer) => createHash('sha256').update(bytes).digest('hex');

async function standInArchive(label: string, output: string) {
  const root = await temporaryDirectory(label), source = join(root, 'source');
  mkdirSync(source);
  writeFileSync(join(source, 'opencode'), `#!/bin/sh\necho '${output}'\n`, { mode: 0o755 });
  const tgz = join(root, 'opencode.tar.gz');
  const packed = spawnSync('tar', ['-czf', tgz, '-C', source, 'opencode'], { encoding: 'utf8' });
  assert.equal(packed.status, 0, packed.stderr);
  return { root, tgz, sha256: sha256(readFileSync(tgz)) };
}

async function pathOpencode(label: string, output: string) {
  const dir = await temporaryDirectory(label);
  writeFileSync(join(dir, 'opencode'), `#!/bin/sh\necho '${output}'\n`, { mode: 0o755 });
  return { ...process.env, PATH: `${dir}${delimiter}${process.env.PATH ?? ''}` };
}

test('the Dockerfile pins the 2.4.5 release archive and its sha256', () => {
  const spec = trialOpencodeInstall(readFileSync(new URL('../Dockerfile', import.meta.url), 'utf8'));
  assert.equal(spec.kind, 'release');
  assert.equal(spec.version, '2.4.5');
  assert.equal(spec.kind === 'release' && spec.sha256, '51a439e5522d4dd05c2ac8e97cf3cfddeffdc3d4116f644acb901741d940fdff');
});

test('a supplied archive with the pinned bytes is extracted and used offline, ahead of PATH', async () => {
  const archive = await standInArchive('opencode-offline-ok', 'opencode v2.4.5');
  const before = readFileSync(archive.tgz);
  const spec: OpencodeInstall = { kind: 'release', version: '2.4.5', url: unreachable, sha256: archive.sha256 };
  const work = await temporaryDirectory('opencode-offline-ok-work');
  const env = await pathOpencode('opencode-offline-ok-path', 'opencode v2.4.5');
  const bin = await resolveTrialOpencode(spec, work, env, archive.tgz);
  assert.equal(bin, join(work, 'opencode-bin', 'opencode'));
  const ran = spawnSync(bin, ['--version'], { encoding: 'utf8' });
  assert.equal(ran.stdout.trim(), 'opencode v2.4.5');
  assert.deepEqual(readFileSync(archive.tgz), before, 'the supplied archive is left untouched');
});

test('a supplied archive with wrong bytes fails before extraction even with a matching opencode on PATH', async () => {
  const archive = await standInArchive('opencode-offline-bad', 'opencode v2.4.5');
  const spec: OpencodeInstall = { kind: 'release', version: '2.4.5', url: unreachable, sha256: archive.sha256 };
  const env = await pathOpencode('opencode-offline-bad-path', 'opencode v2.4.5');

  const corrupt = Buffer.from(readFileSync(archive.tgz));
  corrupt[corrupt.length - 1] ^= 0xff;
  const corruptPath = join(archive.root, 'corrupt.tar.gz');
  writeFileSync(corruptPath, corrupt);
  const work = await temporaryDirectory('opencode-offline-bad-work');
  await assert.rejects(resolveTrialOpencode(spec, work, env, corruptPath), /sha256 mismatch/);
  assert.equal(existsSync(join(work, 'opencode-bin', 'opencode')), false, 'nothing was extracted');

  const other = await standInArchive('opencode-offline-other', 'opencode v2.4.5 ');
  const otherWork = await temporaryDirectory('opencode-offline-other-work');
  await assert.rejects(resolveTrialOpencode(spec, otherWork, env, other.tgz), /sha256 mismatch/);
  assert.equal(existsSync(join(otherWork, 'opencode-bin', 'opencode')), false, 'nothing was extracted');
});

test('a pinned archive whose binary reports another version is refused', async () => {
  const archive = await standInArchive('opencode-offline-version', 'opencode v2.4.50');
  const spec: OpencodeInstall = { kind: 'release', version: '2.4.5', url: unreachable, sha256: archive.sha256 };
  await assert.rejects(resolveTrialOpencode(spec, await temporaryDirectory('opencode-offline-version-work'), process.env, archive.tgz), /does not report 2\.4\.5/);
});

test('without an archive, a matching opencode on PATH is used as before', async () => {
  const spec: OpencodeInstall = { kind: 'release', version: '2.4.5', url: unreachable, sha256: '0'.repeat(64) };
  const work = await temporaryDirectory('opencode-no-archive');
  const env = await pathOpencode('opencode-no-archive-path', 'opencode v2.4.5');
  assert.equal(await resolveTrialOpencode(spec, work, env, join(work, 'absent.tar.gz')), 'opencode');
});

test('the version check accepts the exact observed forms and nothing near them', () => {
  for (const output of ['opencode v2.4.5', 'opencode v2.4.5\n', '2.4.5', '2.4.5\n', 'v2.4.5'])
    assert.equal(reportsOpencodeVersion(output, '2.4.5'), true, output);
  for (const output of ['opencode v2.4.50', 'opencode v2.4.5-beta', 'v2.4.5.1', '12.4.5', 'opencode v2.4.4', 'opencode2.4.5', 'vv2.4.5', ''])
    assert.equal(reportsOpencodeVersion(output, '2.4.5'), false, output);
});
