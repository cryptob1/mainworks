import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { useTestStore } from './helpers/test-store.js';
import { api, apiOk } from './helpers/api.js';
import { RefusedResponse } from '../src/model/refusal.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { listen } from './helpers/http-server.js';
import { loopConfig, loopEffects, loopState } from './helpers/loop-fixture.js';
import { mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { defaultChildRun } from '../src/child-runner.js';
import type { HeadlessExec } from '../src/headless-session.js';
import type { Cycle } from '../src/daemon/cycle.js';
import type { DaemonEffects } from '../src/daemon/effects.js';
import { daemonStatePath } from '../src/daemon/state.js';
import { qaWalkStep } from '../src/daemon/qa-walk.js';
import type { selectAccount } from '../src/master/environments.js';
import { qaWalkOnInstall } from '../src/master/goal-review.js';
import { herdrSubcommand, isHerdrCommand } from '../src/master/herdr.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { mainworksRepository } from '../src/scenarios.js';
import { qaViewports } from '../src/model/qa-walk.js';
import type { QaWalkInput } from '../src/qa-walk.js';
import type { Principal, Work } from '../src/model.js';
import type { Store } from '../src/store.js';

// GY-5787: the QA walk serves any project's app. After a deploy, a repository whose configuration
// declares featureMap urls has those urls walked on its served app (the serve record's url) at every
// QA width, its defects filed as the dashboard walk files them; the Mainworks repository still walks
// its dashboard routes; a repository that declares no url is not walked, and lead status says why.
// Over a real control plane, the real browser walk in Playwright's chromium and a real served app;
// only the model is stood in for.

const admin: Principal = { id: 'human-operator', role: 'admin', sessionKind: 'human' };
const coordinator: Principal = { id: 'mainworks-master', role: 'coordinator' };
const operatorToken = `qa-any-app-operator-agent-${'z'.repeat(32)}`;
const credentials = [admin, coordinator].map(principal => ({ ...principal, token: `${principal.id}-token-${'x'.repeat(32)}` }));
const tokenOf = (principal: Principal) => credentials.find(credential => credential.id === principal.id)!.token;
let store: Store, url: string;
useTestStore('qa-walk-any-app', { repository: 'owner/project', credentials }, async ctx => {
  ({ store, url } = ctx);
  await apiOk(url, tokenOf(admin), 'operator-agents', { body: { id: 'master-operator-agent', displayName: 'Master Operator Agent', capabilities: [], scope: { repositories: ['owner/project'], workItems: ['*'] }, token: operatorToken, reason: 'File the QA walk\'s defect items' } });
});

const all = async () => (await store.pool.query('SELECT document FROM work_items')).rows.map(row => row.document as Work);
const coordination = async () => {
  const response = await fetch(`${url}/api/work-snapshot`, { headers: { Authorization: `Bearer ${tokenOf(coordinator)}`, 'X-Mainworks-View': 'coordination' } });
  assert.equal(response.status, 200);
  return await response.json() as { work: Work[]; now: string };
};

/** The project's own served app: a home page that works and an orders page whose alert says it could not load. */
async function servedApp() {
  const reached: string[] = [];
  const page = (body: string) => `<!doctype html><html><head><meta name="viewport" content="width=device-width"><title>Shop</title></head><body>${body}</body></html>`;
  const app = createServer((req, res) => {
    reached.push(`${req.method} ${req.url}`);
    if (req.url === '/') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(page('<h1>Shop</h1><p>Welcome back.</p>')); return; }
    if (req.url === '/orders') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(page('<h1>Orders</h1><p role="alert">Could not load your orders.</p>')); return; }
    res.writeHead(404); res.end();
  });
  const bound = await listen(app);
  return { url: bound.url, reached, close: async () => { app.closeAllConnections(); await bound.close(); } };
}

const featureMap = (features: unknown[]) => `${JSON.stringify({ featureMap: features }, null, 2)}\n`;

async function world(repository: string, files: Record<string, string>, appUrl: string | null) {
  const { root } = await gitRepo({ label: 'qa-any-app-repo', files: { 'src/a.ts': '1\n', ...files } });
  const scratch = await temporaryDirectory('qa-any-app-loop');
  const credentialFile = join(scratch, 'coordinator.token');
  await writeFile(credentialFile, tokenOf(coordinator), { mode: 0o600 });
  const config = loopConfig({ url, credentialFile, cliPath: '/bin/mainworks' });
  config.repository = repository;
  const state = loopState(config), lines: string[] = [], walks: QaWalkInput[] = [], prompts: string[] = [];
  const results: Awaited<ReturnType<NonNullable<DaemonEffects['qaWalk']>>>[] = [];
  const headless: HeadlessExec = async (_command, args, options) => { prompts.push(options.stdin ?? args.at(-1) ?? ''); return `Checked.\n${JSON.stringify({ defects: [] })}`; };
  const select: typeof selectAccount = async () => ({ account: { name: 'qa-walk', kind: 'claude', environment: {} } as never, health: null, skipped: [], release: async () => true });
  const createWork = async (body: unknown, requestId: string): Promise<{ key: string }> => {
    const answer = await api(url, operatorToken, 'work', { body, key: requestId });
    if (answer.status !== 200) throw new RefusedResponse(`Mainworks refused work (${answer.status}): ${answer.body?.error ?? ''}`, answer.status, answer.body);
    return answer.body;
  };
  const note = (item: Pick<Work, 'id'>, text: string, key: string) => apiOk(url, tokenOf(coordinator), `work/${item.id}/request`, { body: { type: 'note', reason: text }, key });
  const cycle = async (served: string, launch: 'real' | 'record' = 'real') => {
    const snapshot = await coordination();
    const effects = loopEffects({
      servingCommit: () => served,
      qaWalk: async input => {
        walks.push(input);
        if (launch === 'record') return { defects: [], filed: [], noted: [], refused: [] };
        const result = await qaWalkOnInstall(root, config, input, { run: defaultChildRun, headless, select, createWork, note }); results.push(result); return result;
      },
      mergeWriter: mergeWriterReadsFixture({ serveRecord: async () => ({ commit: served, check: null, url: appUrl }), git: async args => git(root, ...args) }),
    } as Partial<DaemonEffects>);
    return Promise.all(await qaWalkStep({ config, state, effects, snapshot, clock: Date.parse(snapshot.now), log: (line: string) => lines.push(line) } as unknown as Cycle));
  };
  const commit = async (file: string, text: string, message: string) => { await mkdir(join(root, file, '..'), { recursive: true }); await writeFile(join(root, file), text); git(root, 'add', '.'); git(root, 'commit', '-q', '-m', message); return git(root, 'rev-parse', 'HEAD'); };
  const status = async () => {
    await writeFile(daemonStatePath(config), JSON.stringify(state));
    return masterStatusReport(root, config, (path: string, _credential?: string, _timeout?: number, headers: Record<string, string> = {}) => apiOk(url, tokenOf(coordinator), path, { headers }), async (command, args) => isHerdrCommand(command) ? (herdrSubcommand(args)[1] === 'list' ? JSON.stringify({ agents: [] }) : '') : `${'b'.repeat(40)}\n`);
  };
  return { root, config, state, lines, walks, prompts, results, cycle, commit, status, base: git(root, 'rev-parse', 'HEAD') };
}

test('e2e:qa-walk-any-app — a deploy of a repository declaring featureMap urls walks those urls on its served app at every QA width and files its defect as today; the Mainworks repository still walks its dashboard routes', { timeout: 420_000 }, async () => {
  const app = await servedApp();
  try {
    const w = await world('owner/project', { 'mainworks.json': featureMap([
      { name: 'Home', url: '/', traps: [] },
      { name: 'Orders', url: '/orders', traps: ['Lists the signed-in shopper\'s orders.'] },
      { name: 'Export', command: 'curl -sf "$TARGET_URL/export"', traps: [] },
    ]) }, app.url);
    await w.cycle(w.base);
    assert.equal(w.walks.length, 0, 'the first served commit read is where the walk starts');
    // A served commit the checkout has not fetched yet is read again next cycle.
    await w.cycle('f'.repeat(40));
    assert.equal(w.state.qaWalk.served, w.base, 'an unfetched deploy is not skipped');
    // A deploy that changed no dashboard page: the project's app is still walked.
    const deployed = await w.commit('src/a.ts', '2\n', 'GY-1: orders query');
    await w.cycle(deployed);
    assert.equal(w.walks.length, 1, `the deploy is walked: ${w.lines.join('\n')}`);
    assert.equal(w.walks[0]!.url, app.url, 'on the project\'s served app, not the Mainworks dashboard');
    assert.deepEqual(w.walks[0]!.pages, ['home=/', 'orders=/orders'], 'opening the featureMap urls, and not the command-only feature');
    assert.equal(w.results.length, 1, `the walk ran: ${w.lines.join('\n')}`);
    for (const path of ['/', '/orders'])
      assert.ok(app.reached.filter(line => line === `GET ${path}`).length >= qaViewports.length, `${path} is opened at every QA width: ${app.reached.join(', ')}`);
    assert.deepEqual(app.reached.filter(line => !/^(GET|HEAD) /.test(line)), [], 'read-only');
    assert.ok(w.results[0]!.defects.every(defect => (defect as { symptom: string }).symptom !== 'auth_splash'));

    // The orders page's alert is filed once under its key, as a dashboard defect is.
    const filed = (await all()).filter(item => item.faultKey === 'qa:error_text');
    assert.equal(filed.length, 1, `the error is filed once: ${w.lines.join('\n')}`);
    assert.equal(filed[0]!.type, 'bug');
    assert.match(filed[0]!.title, /^The orders page shows an error/);
    assert.match(filed[0]!.description ?? '', /Could not load your orders/);
    assert.match(filed[0]!.description ?? '', new RegExp(`${app.url.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&')}/orders`), 'naming the address on the served app');
    assert.ok(w.results[0]!.filed.includes(filed[0]!.key));
    assert.doesNotMatch((await w.status()).qa, /not walked/, 'lead status names no missing urls');
  } finally { await app.close(); }

  // The Mainworks repository: a deploy that changed the Overview page walks the dashboard routes, as today.
  const own = await world(mainworksRepository, { 'web/pages/home.tsx': 'export default 1;\n', 'mainworks.json': featureMap([{ name: 'Dashboard', url: '/', traps: [] }]) }, 'http://127.0.0.1:9/');
  await own.cycle(own.base, 'record');
  await own.cycle(await own.commit('web/pages/home.tsx', 'export default 2;\n', 'GY-2: Overview'), 'record');
  assert.equal(own.walks.length, 1);
  assert.equal(own.walks[0]!.pages[0], 'home', 'the changed dashboard page first');
  assert.equal(own.walks[0]!.pages.length, 3, 'and two rotating pages');
  assert.equal(own.walks[0]!.url ?? url, url, 'on the dashboard');
});

test('e2e:qa-walk-any-app — a repository declaring no featureMap url is not walked, and lead status names the missing featureMap urls', { timeout: 120_000 }, async () => {
  const w = await world('owner/project', { 'mainworks.json': featureMap([{ name: 'Export', command: 'curl -sf "$TARGET_URL/export"', traps: [] }]) }, 'http://127.0.0.1:9/');
  await w.cycle(w.base, 'record');
  await w.cycle(await w.commit('src/a.ts', '2\n', 'GY-3: export'), 'record');
  await w.cycle(await w.commit('web/pages/home.tsx', 'export default 1;\n', 'GY-4: a page'), 'record');
  assert.equal(w.walks.length, 0, 'no walk');
  assert.match((await w.status()).qa, /not walked: no featureMap entry in mainworks\.json has a url/);
});
