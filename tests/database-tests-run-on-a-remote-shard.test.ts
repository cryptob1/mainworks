import { test } from 'node:test';
import { withEnv } from './helpers/env.js';
import assert from 'node:assert/strict';
import { readFileSync, symlinkSync } from 'node:fs';
import { readdir, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { liveServersUnder } from '../src/postgres-stop.js';
import { remoteableTestFile, type HostReading } from '../src/merge-writer/remote-shards.js';
import { runTrial } from '../src/merge-writer/trial.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { writeTempOwner } from '../src/tmp-reclaim.js';
import { git, shardHosts, shardRepository } from './helpers/shard-hosts.js';
import { mergeGateConfigFixture, trialOptionsFixture } from './helpers/merge-writer-cycle.js';

// GY-3612 AC-1: a real test file that calls withDatabase runs and passes on a remote shard:
// the shard starts the shared pre-migrated Postgres cluster in its container, sets
// MAINWORKS_TEST_DATABASE_URL, and stops and removes the cluster when the shard ends.

const source = fileURLToPath(new URL('..', import.meta.url));
const dbFile = 'tests/work-replay.test.ts';

const nonTemplatePostgresDirs = async (root: string) =>
  (await readdir(root).catch(() => [] as string[])).filter(name => name.startsWith('mainworks-postgres-') && !name.startsWith('mainworks-postgres-template-') && !name.endsWith('.owner'));

test('integration:database-tests-run-on-a-remote-shard — a real withDatabase test file passes on the remote host and leaves no Postgres process or data directory behind', { timeout: 300_000 }, async () => {
  const dbSource = readFileSync(join(source, dbFile), 'utf8');
  assert.equal(remoteableTestFile(dbSource), true, `${dbFile} is remoteable`);

  const image = 'mainworks-trial:db-remote-shard';
  const hosts = await shardHosts('db-remote-shard', ['box'], { [image]: `sha256:${'db12'.repeat(16)}` });
  // The shard owns one temporary directory. The trial boundary mounts a private scratch over the
  // coordinator's /var/tmp (trialContainerWords), so the directory sits under /tmp, which the
  // stand-in container shares, with a short name so Postgres socket paths fit. It carries an owner
  // marker and a mainworks-* name, the names the test runner's sweep (tests/helpers/run-tests.ts)
  // reclaims once the owner is gone, so a killed run's leftovers are swept; this file's after hook
  // removes it on a normal run.
  // check.sh exports it as TMPDIR before anything else: library hydration, the shard runner's
  // shared pre-migrated template and every Postgres data directory live there and only there, so
  // the in-shard proof never reads the host's shared /tmp (a sibling run's live
  // /tmp/mainworks-postgres-* cannot fail it), and the coordinator-side checks below inspect the
  // very directory the shard used: no live server under it, no non-template data directory, and
  // the template present.
  const shardTmp = await temporaryDirectory('mainworks-db-shard', '/tmp');
  await writeTempOwner(shardTmp);
  const quotedShardTmp = `'${shardTmp.replace(/'/g, `'\\''`)}'`;
  const checkScript = [
    '#!/bin/sh',
    `export TMPDIR=${quotedShardTmp}`,
    'test -d "$TMPDIR" || { echo "shard temporary directory $TMPDIR is missing" >&2; exit 1; }',
    // GY-3305 in reverse: this checkout's node_modules is read-only, so the package's postinstall
    // links (native/lib/libicui18n.so.60 and kin) are missing and hydratePostgresLibraries cannot
    // make them. Mirror it into a writable copy and put that on the loader path, exactly the way
    // an install whose lifecycle scripts ran behaves; where the links exist this does nothing.
    'lib=$(ls -d node_modules/@embedded-postgres/*/native/lib 2>/dev/null | head -1)',
    'if [ -n "$lib" ] && [ ! -e "$lib/libicui18n.so.60" ] && [ -e "$lib/libicui18n.so.60.2" ]; then',
    '  h="${TMPDIR:-/tmp}/mainworks-hydrated-pg-lib"',
    '  rm -rf "$h"; cp -r "$lib" "$h"',
    '  for pair in libicudata.so.60.2:libicudata.so.60 libicudata.so.60.2:libicudata.so libicui18n.so.60.2:libicui18n.so.60 libicui18n.so.60.2:libicui18n.so libicuuc.so.60.2:libicuuc.so.60 libicuuc.so.60.2:libicuuc.so; do',
    '    [ -e "$h/${pair##*:}" ] || ln -s "${pair%%:*}" "$h/${pair##*:}"',
    '  done',
    '  export LD_LIBRARY_PATH="$h${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"',
    'fi',
    'node --import tsx ' + JSON.stringify(join(source, 'tests/helpers/run-tests.ts')) + ' "$@" || exit 1',
    'tpl=$(find "${TMPDIR:-/tmp}" -maxdepth 1 -type d -name \'mainworks-postgres-template-*\' | head -1)',
    'test -f "$tpl/PG_VERSION" || { echo "no pre-migrated Postgres template under $TMPDIR" >&2; exit 1; }',
    'stray=$(find "${TMPDIR:-/tmp}" -maxdepth 1 -type d -name \'mainworks-postgres-*\' ! -name \'mainworks-postgres-template-*\')',
    'test -z "$stray" || { echo "Postgres data directories left behind: $stray" >&2; exit 1; }',
    'echo "shard template proof: $tpl"',
  ].join('\n').concat('\n');
  const repository = await shardRepository('db-remote-shard-repo', [], {
    'package.json': JSON.stringify({ name: 'fixture', type: 'module', scripts: { build: 'true' } }),
    'mainworks.json': mergeGateConfigFixture([{ check: 'test', command: 'sh scripts/check.sh', selection: { command: 'node scripts/select.mjs' } }]),
    'scripts/check.sh': checkScript,
    [dbFile]: dbSource,
  });
  // Drop package-lock.json so the stand-in warm image uses `-none` and keeps the repo's linked node_modules.
  await rm(join(repository.root, 'package-lock.json'), { force: true });
  for (const path of ['src', 'scripts/ci-tests.mjs', 'tests/helpers', 'node_modules']) {
    symlinkSync(join(source, path), join(repository.root, path));
  }
  git(repository.root, 'add', '-A');
  git(repository.root, 'commit', '-qm', 'link sources for real database test');
  const sha = git(repository.root, 'rev-parse', 'HEAD');

  const run: ChildRun = async (command, args, options) => {
    if (command === 'npm') return '';
    if (command === 'node' && args[0] === 'scripts/select.mjs') return dbFile;
    if (command === 'env' && args.includes('tests/helpers/run-tests.ts')) return defaultChildRun(command, args, { ...options, wrapper: undefined });
    return defaultChildRun(command, args, { ...options, env: { ...process.env, ...options?.env, PATH: `${hosts.bin}:${process.env.PATH}` } });
  };
  const reading = (name: string, cores: number, busy: number): HostReading => ({ name, cores, busy, steal: 0, celsius: 60, limit: 92, away: false });
  const timings: string[] = [];
  await withEnv({ MAINWORKS_TRIAL_IMAGE: image }, async () => {
    const result = await runTrial(trialOptionsFixture({
      root: repository.root, base: await temporaryDirectory('db-remote-shard-base'), mergeSha: sha,
      changedFiles: [dbFile], cores: 2, run, onTiming: step => timings.push(step),
      remote: { hosts: ['gy-compute@box'], read: async () => [reading('this-machine', 2, 2), reading('gy-compute@box', 8, 0)] },
    }));
    assert.equal(result.build, 'pass', result.logTail);
    assert.deepEqual({ passed: result.tests.passed, failed: result.tests.failed }, { passed: 1, failed: [] }, result.logTail);
    assert.ok(timings.some(step => /^tests: shard \d+ on gy-compute@box$/.test(step)), `expected shard on remote host, got: ${timings.join(', ')}`);
    assert.match(result.logTail, /\[gy-compute@box\]/, result.logTail);
    assert.match(result.logTail, /replay reads the baseline/, result.logTail);
    assert.match(result.logTail, /shard template proof: .*mainworks-postgres-template-[0-9a-f]+/, result.logTail);
  });

  assert.deepEqual(liveServersUnder(shardTmp), [], 'no Postgres process left behind');
  assert.deepEqual(await nonTemplatePostgresDirs(shardTmp), [], 'no Postgres data directory left behind');
  assert.ok((await readdir(shardTmp)).some(name => name.startsWith('mainworks-postgres-template-')), 'the remote shard built/used the shared pre-migrated Postgres template in its own directory');
});
