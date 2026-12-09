import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { useTestStore } from './helpers/test-store.js';
import { api, apiOk } from './helpers/api.js';
import type { Store } from '../src/store.js';
import { caretakerFilingKind, caretakerFilingWindowMs, type CaretakerFiling } from '../src/server/routes/caretaker.js';
import type { Principal } from '../src/model.js';
import { MainTopBar } from '../web/components/top-bar.js';

// GY-5436: the loop records where each caretaker fault went through one authenticated route. Each record is stored as a
// caretaker.filing row, /api/status lists the newest record of each fault once for a day, and the Caretaker count opens them.

const owner: Principal = { id: 'owner', role: 'admin', sessionKind: 'human' };
const viewer: Principal = { id: 'viewer', role: 'reader', sessionKind: 'human' };
const loop: Principal = { id: 'loop', role: 'coordinator', sessionKind: 'ai' };
const worker: Principal = { id: 'worker', role: 'worker' };
const peer: Principal = { id: 'peer', role: 'reporter' };
const credentials = [owner, viewer, loop, worker, peer].map(principal => ({ ...principal, token: `${principal.id}-${'x'.repeat(32)}` }));
const token = (actor: Principal) => credentials.find(entry => entry.id === actor.id)!.token;
let url = '', store: Store;
useTestStore('caretaker-filings', { leaseSeconds: 7200, repository: 'owner/project', credentials, storeOptions: { migrated: true } }, ctx => { url = ctx.url; store = ctx.store; });

const filed = { faultKey: 'caretaker-fault:filed', title: 'Claude launcher loops on the folder trust prompt', key: 'GY-5436', href: 'https://mainworks.example.com/#GY-5436', reason: null };
const refused = { faultKey: 'caretaker-fault:refused', title: 'The Lead stops dispatching after a restart', key: null, href: null, reason: '403 Operator permission required' };
const filings = async () => ((await apiOk(url, token(owner), 'status')).caretakerFilings) as CaretakerFiling[];

test('integration:caretaker-filings — the loop records where each caretaker fault went; status lists the newest record of each fault once for a day; no other identity records one', async () => {
  // Nothing is listed before a fault is filed.
  assert.deepEqual(await filings(), []);

  // The loop records a fault Mainworks refused, then one it filed.
  const first = await apiOk(url, token(loop), 'caretaker/filings', { body: refused }) as { id: number; at: string };
  assert.deepEqual(await filings(), [{ ...refused, at: first.at }]);
  await apiOk(url, token(loop), 'caretaker/filings', { body: filed });
  assert.deepEqual((await filings()).map(filing => filing.faultKey), [filed.faultKey, refused.faultKey], 'newest record first');

  // The caretaker reports the refused fault on its next pass and this time it is filed: still one row, the newest record.
  const nowFiled = { ...refused, key: 'GY-5437', href: 'https://mainworks.example.com/#GY-5437', reason: null };
  await apiOk(url, token(loop), 'caretaker/filings', { body: nowFiled });
  assert.deepEqual((await filings()).map(filing => [filing.faultKey, filing.key, filing.href, filing.reason]), [
    [refused.faultKey, 'GY-5437', nowFiled.href, null],
    [filed.faultKey, 'GY-5436', filed.href, null],
  ]);

  // The ledger holds every record, each naming who made it; the operator may record one too.
  await apiOk(url, token(owner), 'caretaker/filings', { body: { faultKey: 'caretaker-fault:local', title: 'Filed on this install', key: 'GY-3', href: '#GY-3', reason: null } });
  const rows = (await store.pool.query(`SELECT actor, payload FROM events WHERE kind = $1 ORDER BY seq`, [caretakerFilingKind])).rows;
  assert.deepEqual(rows.map(row => [row.actor, row.payload.faultKey, row.payload.reason]), [
    ['loop', refused.faultKey, '403 Operator permission required'], ['loop', filed.faultKey, null], ['loop', refused.faultKey, null], ['owner', 'caretaker-fault:local', null],
  ]);

  // A record over a day old leaves the list; the ones just made stay.
  await store.pool.query(`INSERT INTO events(work_id,actor,kind,payload,created_at) VALUES(NULL,'loop',$1,$2, now() - $3::interval)`, [caretakerFilingKind,
    JSON.stringify({ faultKey: 'caretaker-fault:old', title: 'An old fault', key: 'GY-1', href: 'https://mainworks.example.com/#GY-1', reason: null }), `${caretakerFilingWindowMs + 60_000} milliseconds`]);
  assert.deepEqual((await filings()).map(filing => filing.faultKey), ['caretaker-fault:local', refused.faultKey, filed.faultKey], 'a record over a day old is not listed');

  // Without a session the route refuses; a worker, a viewer, a peer's reporter and the caretaker's own identity may record none.
  const anonymous = await fetch(`${url}/api/caretaker/filings`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(filed) });
  assert.equal(anonymous.status, 401);
  const caretakerToken = (await apiOk(url, token(loop), 'caretaker-identity', { body: {} })).token as string;
  for (const bearer of [token(worker), token(viewer), token(peer), caretakerToken]) {
    const refusal = await api(url, bearer, 'caretaker/filings', { body: filed });
    assert.equal(refusal.status, 403, `${JSON.stringify(refusal.body)}`);
  }

  // A malformed record is refused and stores nothing: no blank key, no empty title, reason or address, no unknown field.
  for (const body of [{ ...filed, key: '' }, { ...filed, key: 'gy-1' }, { ...filed, title: '' }, { ...filed, reason: '' }, { ...filed, href: '' }, { ...filed, faultKey: '' }, { ...filed, extra: true }]) {
    const malformed = await api(url, token(loop), 'caretaker/filings', { body });
    assert.equal(malformed.status, 400, `${JSON.stringify(body)}: ${JSON.stringify(malformed.body)}`);
  }
  const after = (await store.pool.query(`SELECT count(*)::int AS count FROM events WHERE kind = $1`, [caretakerFilingKind])).rows[0].count;
  assert.equal(after, 5, 'a refused record stores nothing: the four records and the backdated row are all');
});

test('unit:caretaker-filings-list — the Caretaker count always opens the list: each filed fault with its Mainworks item and no backlog line for a local item, a refused one with its reason and no key, five rows and Show N more, and one line with none', () => {
  const markup = (filings: unknown) => renderToStaticMarkup(createElement(MainTopBar, { view: 'work', setView: () => {}, status: { repository: 'owner/project', caretakerFilings: filings },
    selected: null, features: {}, work: [], observedAt: 0, connected: true } as unknown as Parameters<typeof MainTopBar>[0]));
  const rows = (html: string) => html.match(/<li(?:\s[^>]*)?>[\s\S]*?<\/li>/g) ?? [];

  // With no fault at all the quiet count is still the list's disclosure, and the list says so.
  const quiet = markup([]);
  assert.match(quiet, /<details class="caretaker-faults"><summary class="caretaker-count">Caretaker ✓ 0 min ago<\/summary>/);
  assert.match(quiet, /<p class="caretaker-filings-none">No faults filed in 24 h<\/p>/);
  assert.doesNotMatch(quiet, /<ul aria-label="Caretaker faults">/);
  // A status from before the record existed reads the same.
  assert.match(markup(undefined), /No faults filed in 24 h/);
  assert.match(markup(null), /No faults filed in 24 h/);
  assert.doesNotMatch(quiet, /<h3/, 'with nothing at all the one line needs no heading');
  // Under open faults with none filed, the empty part is left out: the open faults stand under their own heading alone.
  const open = renderToStaticMarkup(createElement(MainTopBar, { view: 'work', setView: () => {}, status: { repository: 'owner/project', caretakerFilings: [], caretaker: { faults: [{ summary: 'Builder stalled', view: 'lead' }] } },
    selected: null, features: {}, work: [], observedAt: 0, connected: true } as unknown as Parameters<typeof MainTopBar>[0]));
  assert.match(open, /<div class="caretaker-faults-panel"><h3 class="caretaker-panel-heading">Open here<\/h3><ul aria-label="Caretaker faults">/);
  assert.doesNotMatch(open, /No faults filed|None reported|Faults reported/, 'no empty part above the open faults contradicts the count');

  const seven = [
    { faultKey: 'f7', title: 'Seventh fault', key: null, href: null, reason: '403 Operator permission required', at: '2026-12-08T20:00:00.000Z' },
    { faultKey: 'f6', title: 'Sixth fault', key: 'GY-6', href: 'https://mainworks.example.com/#GY-6', reason: null, at: '2026-12-08T19:00:00.000Z' },
    ...Array.from({ length: 5 }, (_, n) => ({ faultKey: `f${5 - n}`, title: `Fault ${5 - n}`, key: `GY-${5 - n}`, href: `https://mainworks.example.com/#GY-${5 - n}`, reason: null, at: '2026-12-08T18:00:00.000Z' })),
  ];
  const html = markup(seven), shown = rows(html);
  assert.equal(shown.length, 5, 'five rows over five filings');
  assert.match(html, /<h3 class="caretaker-panel-heading">Faults reported · 24 h<\/h3><ul class="caretaker-filings" aria-label="Faults reported · 24 h">/, 'the list is named for every row it holds: filed to Mainworks, filed here or refused');
  assert.doesNotMatch(html, /Fault 1</, 'the oldest filing waits behind the count');
  assert.match(html, /<button type="button" class="text-button" aria-expanded="false">Show 2 more<\/button>/);
  // A refused filing: its reason in one line, and no key at all — no link in its row.
  assert.equal(shown[0], '<li><span>Seventh fault <span class="filing-place">· not filed:</span> 403 Operator permission required</span></li>');
  assert.doesNotMatch(shown[0]!, /GY-\d+|<a /);
  // A fault filed to Mainworks: the item, a link that opens it on Mainworks, and that it is out of this project's backlog.
  assert.equal(shown[1], '<li><a href="https://mainworks.example.com/#GY-6" target="_blank" rel="noreferrer">Sixth fault <span class="filing-place">· filed to Mainworks as <span class="mono">GY-6</span> · not in this project&#x27;s backlog</span></a></li>');

  // On Mainworks's own install the item is this project's: it opens here, and the row claims no backlog line.
  const local = markup([{ faultKey: 'f1', title: 'Fault on this install', key: 'GY-3', href: '#GY-3', reason: null, at: '2026-12-08T20:00:00.000Z' }]);
  const own = rows(local);
  assert.equal(own.length, 1);
  assert.equal(own[0], '<li><a href="#GY-3">Fault on this install <span class="filing-place">· filed as <span class="mono">GY-3</span></span></a></li>');
  assert.doesNotMatch(local, /backlog|Show \d+ more/);

  // A filing that landed but whose answer named no item says that, never 'not filed'.
  const nameless = rows(markup([{ faultKey: 'f8', title: 'Filed unnamed', key: null, href: null, reason: null, at: '2026-12-08T20:00:00.000Z' }]));
  assert.deepEqual(nameless, ['<li><span>Filed unnamed <span class="filing-place">· filed, with no item key in the answer</span> </span></li>']);
});
