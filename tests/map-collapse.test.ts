import { test } from 'node:test';
import assert from 'node:assert/strict';
import { COLLAPSE_KEYS, readCollapsed, writeCollapsed } from '../web/pages/map-collapse.js';

// The Map's status card and side card can each be minimised; the choice is kept per browser under its own key.
test('unit:map-collapse — a minimised overlay stays minimised in this browser, each under its own key, and an unchosen one takes its default', () => {
  const saved = new Map<string, string>();
  const store = { getItem: (key: string) => saved.get(key) ?? null, setItem: (key: string, value: string) => { saved.set(key, value); } };
  assert.equal(readCollapsed(COLLAPSE_KEYS.brief, false, store), false, 'open until the viewer minimises it');
  assert.equal(readCollapsed(COLLAPSE_KEYS.panel, true, store), true, 'the default holds until chosen');
  writeCollapsed(COLLAPSE_KEYS.brief, true, store);
  assert.equal(readCollapsed(COLLAPSE_KEYS.brief, false, store), true);
  assert.equal(readCollapsed(COLLAPSE_KEYS.panel, false, store), false, 'the side card keeps its own state');
  writeCollapsed(COLLAPSE_KEYS.brief, false, store);
  assert.equal(readCollapsed(COLLAPSE_KEYS.brief, true, store), false, 'opened again, it stays open');
  assert.equal(readCollapsed(COLLAPSE_KEYS.brief, true, null), true, 'without storage the default holds');
  assert.notEqual(COLLAPSE_KEYS.brief, COLLAPSE_KEYS.panel);
});
