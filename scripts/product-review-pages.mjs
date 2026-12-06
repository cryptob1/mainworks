// GY-4790: the whole-page screenshots a product review of a web/ change is given — every dashboard
// page the diff touches, full page, at 1280x800 and at 390 px wide, before (the base tip's built
// dashboard) and after (the head's), each rendered on the large fixture of scripts/docs-media-demo.mjs
// (25 not moving, 5 held, 4,000 delivered items, one failing read). The review launcher runs it
// (src/review-page-shots.ts) with the two built dist/ directories and hands the reviewer the files:
//
//   node scripts/product-review-pages.mjs --before DIST --after DIST --pages home,work --out DIR [--root REPO] [--widths 1280,390] [--height 800]
//
// GY-5103: a side may instead be a served control plane (--after-url URL): the head served by its own
// e2e.serve command on the install's own repository and a snapshot of its database, read as the
// local viewer at the real clock, so the screenshots show the install's own data:
//
//   node scripts/product-review-pages.mjs --after-url http://127.0.0.1:4391 --pages home,work --out DIR
//
// Prints one JSON object: {"shots": ["before-home-1280.png", …], "sideways": ["after-work at 390 px scrolls 12 px"]}.

import { mkdir, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const root = resolve(process.argv.find(arg => arg === '--root') ? process.argv[process.argv.indexOf('--root') + 1] : fileURLToPath(new URL('..', import.meta.url)));
const { startDemoServer, launchBrowser, demoPage } = await import(pathToFileURL(join(root, 'scripts/demo-server.mjs')).href);

const arg = (name, fallback) => process.argv.includes(name) ? process.argv[process.argv.indexOf(name) + 1] : fallback;
const sides = Object.fromEntries(['before', 'after'].flatMap(side => {
  const dist = arg(`--${side}`, null), url = arg(`--${side}-url`, null);
  return dist || url ? [[side, { dist, url }]] : [];
}));
const pages = (arg('--pages') ?? '').split(',').map(page => page.trim()).filter(Boolean);
const out = resolve(arg('--out'));
const widths = (arg('--widths') ?? '1280,390').split(',').map(Number).filter(width => width > 0);
const height = Number(arg('--height') ?? 800);
if (!Object.keys(sides).length || !pages.length) { console.error('usage: --before DIST --after DIST --pages a,b --out DIR [--after-url URL]'); process.exit(2); }
await mkdir(out, { recursive: true });

const settle = async page => {
  // Loading lines end in an ellipsis; a page is read once they have gone, or after 15 s whatever it shows.
  await page.waitForFunction(() => !/(?:Reading|Loading)[^\n]*…/.test(document.querySelector('main')?.textContent ?? ''), null, { timeout: 15_000 }).catch(() => {});
  await page.waitForTimeout(400);
};

/** A served control plane's page as a person on that machine first sees it: the local viewer, at the real clock, in the light theme. */
const servedPage = (browser, viewport) => (async () => {
  const context = await browser.newContext({ viewport, colorScheme: 'light' });
  const page = await context.newPage();
  await page.addInitScript(() => localStorage.setItem('mainworks.theme', 'daylight'));
  return page;
})();

const shots = [], sideways = [];
const browser = await launchBrowser();
try {
  for (const [side, { dist, url }] of Object.entries(sides)) {
    const demo = dist ? startDemoServer(dist) : null;
    if (demo) demo.setPhase('large');
    const server = demo?.server;
    let origin = url;
    if (server) {
      await new Promise(done => server.listen(0, '127.0.0.1', done));
      origin = `http://127.0.0.1:${server.address().port}`;
    }
    try {
      for (const width of widths) {
        for (const page of pages) {
          const tab = demo ? await demoPage(browser, root, { width, height }, { signedIn: true }) : await servedPage(browser, { width, height });
          const snapshot = tab.waitForResponse(response => new URL(response.url()).pathname === '/api/work-snapshot' && response.ok());
          await tab.goto(`${origin}/#${page}`);
          await (await snapshot).finished();
          await settle(tab);
          const over = await tab.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
          if (over > 0) sideways.push(`${side}-${page} at ${width} px scrolls ${over} px sideways`);
          const name = `${side}-${page}-${width}.png`;
          await tab.screenshot({ path: join(out, name), fullPage: true });
          // The page's visible text beside its image, so a finding can quote what the page said.
          await writeFile(join(out, `${side}-${page}-${width}.txt`), await tab.evaluate(() => document.body.innerText));
          shots.push(name);
          await tab.context().close();
        }
      }
    } finally {
      server?.close();
    }
  }
} finally {
  await browser.close();
}
console.log(JSON.stringify({ shots, sideways }));
