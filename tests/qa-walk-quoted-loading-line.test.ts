import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { defaultChildRun } from '../src/child-runner.js';
import { goalShotsTool } from '../src/master/goal-review.js';
import { listen } from './helpers/http-server.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5651: the QA walk reads the loading line a page is on where the page shows it, not where the page talks about one. Two
// static pages, as tests/qa-live-explore.test.ts serves its tall page: one whose only disclosure reports the line a browser
// was stuck on, as the Caretaker list does, and one with that disclosure and a disclosure of its own that stays on a loading
// line. The first files nothing; the second names its own disclosure, never the reporting one — which, read from the whole
// page's text, the live walk blamed on Map, Tests and Lead for the line their list reported.
test('e2e:qa-walk-quoted-loading-line — a disclosure that reports a stuck loading line is not filed as the page stuck on one, and a disclosure that stays on a loading line still is', { timeout: 120_000 }, async () => {
  const pageHtml = `<!doctype html><html><head><style>body{margin:0}</style></head><body><header><details><summary>Caretaker: 1 fault</summary><p>Dashboard stuck on “Loading work…” for over 10 s · Work</p></details></header><main><p>All caught up.</p></main><script>
    if (location.hash === '#stuck') document.querySelector('main').innerHTML = '<details><summary>Awaiting release</summary><p role="status">Loading work…</p></details>';
  </script></body></html>`;
  const server = createServer((_req, res) => { res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' }); res.end(pageHtml); });
  const bound = await listen(server);
  try {
    const scratch = await temporaryDirectory('qa-walk-quoted-line');
    const tokenFile = join(scratch, 'coordinator.token'), out = join(scratch, 'shots');
    await writeFile(tokenFile, 'x'.repeat(32), { mode: 0o600 });
    const stdout = await defaultChildRun(process.execPath, [goalShotsTool, '--url', bound.url, '--token-file', tokenFile, '--explore', '--pages', 'quoted,stuck', '--viewports', '390x844', '--out', out], { cwd: process.cwd(), timeoutMs: 90_000 });
    const report = JSON.parse(stdout.trim().split('\n').at(-1)!) as { shots: string[]; defects: { route: string; symptom: string; detail: string; screenshot: string }[] };
    assert.deepEqual(report.shots, ['goal-review-quoted-390.png', 'goal-review-stuck-390.png']);
    // The walk opened the reporting list on both pages: its reported line is on each page's text.
    for (const page of ['quoted', 'stuck']) assert.match(await readFile(join(out, `goal-review-${page}-390.txt`), 'utf8'), /Dashboard stuck on “Loading work…” for over 10 s/);
    // Neither page is filed for that line; the page whose own disclosure stays on a loading line is filed for it.
    assert.deepEqual(report.defects, [{ route: 'stuck', symptom: 'stuck_loading', detail: 'Opening "Awaiting release" on the stuck page leaves "Loading work…" showing at 390 px', screenshot: 'goal-review-stuck-390.png' }]);
  } finally { server.closeAllConnections(); await bound.close(); }
});
