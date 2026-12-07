// GY-5104: the goal review's screenshots — the goal's pages on the install's own running dashboard,
// signed in with the loop's credential, full page (up to three screens) at 1280x800 and 390x844. The
// goal opens on the Goals page; any other page the goal names opens at its #id. Beside each image,
// the page's text.
//
//   node scripts/goal-review-pages.mjs --url URL --token-file FILE --goal NAME --pages goals,map [--viewports 1280x800,390x844] --out DIR
//
// Prints one JSON object: {"shots": ["goal-review-goals-1280.png", …], "notes": {"goal-review-map-390.png": "scrolls 40 px sideways"}}
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const { launchBrowser } = await import(pathToFileURL(join(root, 'scripts/demo-server.mjs')).href);
const arg = name => process.argv.includes(name) ? process.argv[process.argv.indexOf(name) + 1] : undefined;
const url = arg('--url')?.replace(/\/$/, ''), goal = arg('--goal'), out = resolve(arg('--out') ?? '.');
const viewports = (arg('--viewports') ?? '1280x800,390x844').split(',').map(size => { const [width, height] = size.split('x').map(Number); return { width, height }; });
const pages = (arg('--pages') ?? 'goals').split(',').map(page => page.trim()).filter(Boolean);
if (!url || !goal || !arg('--token-file')) { console.error('usage: --url URL --token-file FILE --goal NAME --pages a,b --out DIR'); process.exit(2); }
const token = (await readFile(arg('--token-file'), 'utf8')).trim();
await mkdir(out, { recursive: true });

/** Waits until the page has read what it shows (no line still reading, loading or reconnecting), then lets what it fetched settle. */
const settle = async tab => {
  for (let pass = 0; pass < 4; pass++) {
    await tab.waitForFunction(() => !/(?:Reading|Loading|Reconnecting)[^\n]*…/.test(document.body.innerText), null, { timeout: 20_000 }).catch(() => {});
    await tab.waitForTimeout(500);
  }
};
/** Opens every shortened list on the Goals page, so a goal past its list's fifth row can be opened. */
const expandLists = async tab => {
  for (let more = tab.getByRole('button', { name: /^Show \d+ more$/ }); await more.count() > 0; more = tab.getByRole('button', { name: /^Show \d+ more$/ })) await more.first().click();
};
const shots = [], notes = {};
const browser = await launchBrowser();
try {
  for (const viewport of viewports) {
    for (const page of pages) {
      const context = await browser.newContext({ viewport });
      const tab = await context.newPage();
      await tab.addInitScript(value => { localStorage.setItem('mainworks.theme', 'daylight'); localStorage.setItem('mainworks-token', value); }, token);
      await tab.goto(`${url}/#${page}`);
      await settle(tab);
      if (page === 'goals') {
        await expandLists(tab);
        await tab.locator(`[data-goal="${goal.replace(/["\\]/g, '\\$&')}"]`).first().click({ timeout: 20_000 }).catch(() => {});
        await settle(tab);
      }
      const over = await tab.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      const name = `goal-review-${page}-${viewport.width}.png`;
      if (over > 0) notes[name] = `the page scrolls ${over} px sideways at ${viewport.width} px`;
      // The whole page up to three screens tall, so each image stays within the control plane's 2 MB upload.
      const tall = await tab.evaluate(() => document.documentElement.scrollHeight);
      await tab.screenshot({ path: join(out, name), fullPage: true, clip: { x: 0, y: 0, width: viewport.width, height: Math.min(tall, viewport.height * 3) } });
      await writeFile(join(out, name.replace(/\.png$/, '.txt')), await tab.evaluate(() => document.body.innerText));
      shots.push(name);
      await context.close();
    }
  }
} finally { await browser.close(); }
console.log(JSON.stringify({ shots, notes }));
