import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MainTopBar } from '../web/components/top-bar.js';

// GY-5802: GY-5657 made a page that has never read say it is checking, not Reconnecting, so only a page that read once and then lost
// the connection says Reconnecting. unit:caretaker-filings-list rendered its offline case with no first read and so expected the old wording.
test('unit:caretaker-filings-pinned — offline before the first read the Caretaker count says checking; offline after a read it says Reconnecting', () => {
  const bar = (lastUpdated: string | null) => renderToStaticMarkup(createElement(MainTopBar, { view: 'work', setView: () => {}, status: undefined, selected: null, features: {}, work: [], observedAt: 0, connected: false, lastUpdated } as unknown as Parameters<typeof MainTopBar>[0]));
  assert.match(bar(null), /<summary class="caretaker-count"><span class="caretaker-label">Caretaker: <\/span>checking…<\/summary>/);
  assert.doesNotMatch(bar(null), /Reconnecting/);
  assert.match(bar('2026-12-08T20:00:00.000Z'), /<summary class="caretaker-count">Reconnecting…<\/summary>/);
});
