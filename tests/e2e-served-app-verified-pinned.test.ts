import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { parseCase } from '../src/e2e/case.js';
import { requestedView } from '../src/model/setup-checklist.js';
import { allRouteIds, redirects, resolveViewId } from '../web/pages/index.js';

// GY-4997: e2e:served-app-verified failed at step 12 on 1aaa54bf. Step 11 reopened the dashboard at
// "/", and an address with no hash opens the Map (web/pages/setup.tsx initialView, GY-5120). The
// release line is drawn only on Work (PageHeader's onWork), so "failing fixture-home: step 2" never
// showed. Every page the case opens before it reads the release line must land on Work.
const file = 'e2e/cases/served-app-verified.json';

/** The view the dashboard opens at `path`, as initialView and resolveViewId choose it. */
const landsOn = (path: string) => resolveViewId(requestedView(new URL(path, 'http://dashboard.test').hash, [...allRouteIds, ...Object.keys(redirects)]).view ?? 'map');

test('unit:e2e-served-app-verified-pinned — every page served-app-verified opens before reading the release line lands on Work, where the line is drawn', () => {
  const { steps } = parseCase(file, readFileSync(file, 'utf8'));
  const reads: { open: string; text: string }[] = [];
  let open: string | null = null;
  for (const step of steps) {
    if (step.kind !== 'browser') continue;
    if (step.action === 'open') open = step.path!;
    if (step.action === 'expectText' && /^(Live:|failing )/.test(step.text!)) reads.push({ open: open!, text: step.text! });
  }
  assert.deepEqual(reads.map(read => read.text), ['Live: 12345678 · verified', 'failing fixture-home: step 2'], 'the case reads the verified line, then the failing one');
  for (const read of reads) assert.equal(landsOn(read.open), 'work', `"${read.text}" is read after opening ${read.open}, which must open Work`);
  assert.equal(landsOn('/'), 'map', 'an unhashed address opens the Map, which draws no release line');
});
