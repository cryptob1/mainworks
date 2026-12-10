// Concern: GY-5662 — every main breakage is recorded with its culprit and failing case, and judged by the
// Builder check's selection (a failing step's tests and every file the dependency map links to them, as the
// gate's `testScope` follows them): caught when that scope reaches a file the culprit changed, missed when not.
import type { Work } from './model.js';
import { isBaseRepair, isGateRepair, isHotfix } from './model/merge-queue.js';
import { parseCase, parseStepFile } from './e2e/case.js';
import { commandStepFiles } from './e2e/runner.js';
import { relandTitle } from './merge-writer/serve-revert.js';

/** One breakage of main: the culprit's item, head and merge, the failing case and step, the tests that step runs, and the verdict. */
export interface Breakage {
  item: string; head: string; mergeSha: string; check: string; step: string | null; tests: string[];
  /** When it was recorded, and what recorded it: the release check's revert, or the fix item that named the culprit. */
  at: string; via: string;
  /** The culprit's changed files the step's tests reach; none is a miss. */
  reached: string[];
  /** The culprit landed again since (its own item or its re-land), so this record named the wrong item. */
  relanded?: boolean;
}

export interface BreakagePorts {
  git(args: string[]): Promise<string>;
  files(from: string, to: string): Promise<string[]>;
  testScope?(commit: string, test: string): Promise<ReadonlySet<string>>;
  /** The item's current document, whose merge ledger names a fast-forwarded landing. */
  item?(key: string): Pick<Work, 'mergeLedger'> | null | undefined;
}

/** The culprit as it landed: its merge, the tip before it, and its head. */
export interface CulpritLanding { item: string; sha: string; before: string; head: string }

const days30 = 30 * 24 * 60 * 60 * 1000;
const kept = 200;
const testPath = /(?:tests|browser-tests)\/[\w./-]+\.(?:test|spec)\.[cm]?[jt]sx?/g;

/** The newest first-parent `Merge KEY` landing at or before `tip`, else the landing its merge ledger names (a fast-forward), or null. */
export async function culpritLanding(ports: Pick<BreakagePorts, 'git' | 'item'>, key: string, tip: string): Promise<CulpritLanding | null> {
  const line = (await ports.git(['log', '--first-parent', '-1', '--format=%H %P', '-E', `--grep=^Merge ${key}\\b`, tip]).catch(() => '')).trim();
  const [sha, before, head] = line.split(/\s+/);
  if (sha && before) return { item: key, sha, before, head: head ?? sha };
  const ledger = ports.item?.(key)?.mergeLedger;
  return ledger?.mergeSha && ledger.baseTip && ledger.head && ['pushed', 'reconciled'].includes(ledger.state) ? { item: key, sha: ledger.mergeSha, before: ledger.baseTip, head: ledger.head } : null;
}

/** A landing the release check reverted, with its head (the merge's second parent, or the landing itself). */
export async function revertedLanding(ports: Pick<BreakagePorts, 'git'>, landing: { item: string; sha: string; before: string }): Promise<CulpritLanding> {
  const parents = (await ports.git(['log', '-1', '--format=%P', landing.sha])).trim().split(/\s+/);
  return { ...landing, head: parents[1] ?? landing.sha };
}

/** The test files a case's step runs at `commit` (every step's when `step` names no index). */
async function caseTests(ports: Pick<BreakagePorts, 'git'>, commit: string, id: string, step: number | null): Promise<string[]> {
  const file = `e2e/cases/${id}.json`, directory = `e2e/cases/${id}.d`;
  try {
    const steps = [...parseCase(file, await ports.git(['show', `${commit}:${file}`])).steps];
    const names = (await ports.git(['ls-tree', '--name-only', commit, `${directory}/`]).catch(() => '')).split('\n').map(name => name.trim()).filter(name => name.endsWith('.json')).sort();
    for (const name of names) steps.push(...parseStepFile(name, await ports.git(['show', `${commit}:${name}`])));
    const chosen = step !== null && steps[step - 1] ? [steps[step - 1]!] : steps;
    return [...new Set(chosen.flatMap(entry => entry.kind === 'command' ? commandStepFiles(entry) : []))];
  } catch { return []; }
}

/** The culprit's changed files that `tests` reach at its merge, as the Builder check's selection reaches them. */
async function reachedBy(ports: BreakagePorts, landing: Pick<CulpritLanding, 'sha' | 'before'>, tests: readonly string[]): Promise<string[]> {
  const scope = new Set<string>(tests);
  if (ports.testScope) for (const test of tests) for (const file of await ports.testScope(landing.sha, test)) scope.add(file);
  return (await ports.files(landing.before, landing.sha)).filter(file => scope.has(file));
}

/** Adds one judged breakage, once per culprit and case: it replaces a record of the same case naming another culprit that landed again since, or that main has not verified past since. */
export async function recordBreakage(ports: BreakagePorts, record: { breakages?: Breakage[]; verifiedAt: string | null },
  input: { landing: CulpritLanding; check: string; step: string | null; tests: readonly string[]; at: string; via: string }): Promise<void> {
  const list = record.breakages ?? [];
  if (list.some(entry => entry.item === input.landing.item && entry.check === input.check)) return;
  const reached = await reachedBy(ports, input.landing, input.tests);
  // Culprits recorded together (one revert of several landings) never replace each other.
  const mistaken = (entry: Breakage) => entry.check === input.check && entry.at !== input.at && (entry.relanded || !record.verifiedAt || record.verifiedAt < entry.at);
  record.breakages = [...list.filter(entry => !mistaken(entry)), {
    item: input.landing.item, head: input.landing.head, mergeSha: input.landing.sha, check: input.check, step: input.step, tests: [...input.tests],
    at: input.at, via: input.via, reached,
  }].slice(-kept);
}

/** Marks the records whose culprit lands again in `landed` (its own item or its re-land item). */
export function noteRelanded(record: { breakages?: Breakage[] }, landed: readonly Pick<Work, 'key' | 'title'>[]) {
  for (const entry of record.breakages ?? []) if (landed.some(item => item.key === entry.item || item.title?.startsWith(relandTitle({ key: entry.item })))) entry.relanded = true;
}

/** What a 'Main red' or hotfix item names: the culprit (another item's key), the failing case, its step and any test files. Null unless it names a culprit and a case. */
export function namedBreakage(item: Pick<Work, 'key' | 'title' | 'description' | 'criteria'>) {
  const title = item.title ?? '';
  if (!/^main red\b/i.test(title) && !isHotfix(item) && !isBaseRepair(item) && !isGateRepair(item)) return null;
  const text = `${title}\n${item.description ?? ''}`;
  const culprit = [...text.matchAll(/\bGY-\d+\b/g)].map(match => match[0]).find(key => key !== item.key);
  const tests = [...new Set([...text.matchAll(testPath)].map(match => match[0]))];
  const check = /\b(e2e:[\w-]+|test:\S+)/.exec(text)?.[1] ?? (tests[0] ? `test:${tests[0]}` : null);
  if (!culprit || !check) return null;
  const step = /\bstep (\d+)\b/i.exec(text)?.[1];
  return { culprit, check, step: step ? Number(step) : null, tests };
}

/** Records the breakage a merged fix names, judged at the culprit's landing. */
export async function recordNamedBreakage(ports: BreakagePorts, record: { breakages?: Breakage[]; verifiedAt: string | null }, fix: Pick<Work, 'key' | 'title' | 'description' | 'criteria'>, tip: string, at: string) {
  const named = namedBreakage(fix);
  const landing = named && await culpritLanding(ports, named.culprit, tip);
  if (!named || !landing) return;
  const tests = named.tests.length ? named.tests : named.check.startsWith('test:') ? [named.check.slice(5)] : await caseTests(ports, landing.sha, named.check.slice(4), named.step);
  await recordBreakage(ports, record, { landing, check: named.check, step: named.step ? `step ${named.step}` : null, tests, at, via: fix.key });
}

/** GY-5662 AC-3: the 12-10 breakages, found by hand before the release check recorded them; the gate judges them on its first verified commit after the upgrade. */
export const backfilledBreakages = [
  { culprit: 'GY-5608', check: 'e2e:pipeline-gate-known-red', step: 'step 1', tests: ['tests/pipeline-gate-known-red.test.ts'], at: '2026-12-10T10:03:28Z', via: 'GY-5633' },
  { culprit: 'GY-5025', check: 'e2e:create-work-item', step: 'step 61 (sre-report-fault)', tests: ['tests/sre-report-fault.test.ts'], at: '2026-12-10T07:14:47Z', via: 'GY-5615' },
] as const;

export async function backfillBreakages(ports: BreakagePorts, record: { breakages?: Breakage[]; verifiedAt: string | null }, tip: string) {
  record.breakages ??= [];
  for (const entry of backfilledBreakages) {
    const landing = await culpritLanding(ports, entry.culprit, tip);
    if (landing) await recordBreakage(ports, record, { landing, check: entry.check, step: entry.step, tests: entry.tests, at: entry.at, via: entry.via });
  }
}

const verdict = (entry: Breakage) => `${entry.item} broke ${entry.check}${entry.step ? ` at ${entry.step}` : ''}: `
  + (entry.reached.length ? `caught, its test reaches ${entry.reached.slice(0, 3).join(', ')}` : `missed, its test reaches no file ${entry.item} changed`);

/** Lead status: how many of the last 30 days' breakages the culprit's own Builder check would have caught, the misses and the catches. */
export function breakageReport(list: readonly Breakage[] | undefined, now: number) {
  const recent = (list ?? []).filter(entry => now - Date.parse(entry.at) <= days30);
  if (!recent.length) return null;
  const caught = recent.filter(entry => entry.reached.length);
  return {
    line: `Builder checks would have caught ${caught.length} of ${recent.length} main breakages in 30 days (${Math.round(caught.length * 100 / recent.length)}%)`,
    catchRate: Math.round(caught.length * 100 / recent.length),
    misses: recent.filter(entry => !entry.reached.length).map(verdict),
    caught: caught.map(verdict),
  };
}
