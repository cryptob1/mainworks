import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
import { legacyName as legacy } from '../src/install/legacy-names.js';
const migration = 'src/install/legacy-names.ts';

test(`unit:no-${legacy}-references — tracked paths and content use Mainworks outside the sole migration module`, () => {
  const paths = execFileSync('git', ['ls-files', '-z'], { cwd: root, encoding: 'utf8' }).split('\0').filter(Boolean);
  const pattern = new RegExp(legacy, 'i');
  const matches = paths.filter(path => path !== migration && (pattern.test(path) || pattern.test(readFileSync(new URL(`../${path}`, import.meta.url), 'utf8'))));
  assert.deepEqual(matches, [], 'only the named migration module may contain the former product name');
});
