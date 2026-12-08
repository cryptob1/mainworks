import { expect, type Page } from '@playwright/test';

// GY-5355: Overview's strip holds live speed (merges an hour over the last 6 hours) beside planned
// progress (goal merges a day, with its change on the week). From a laptop's width the two sit beside
// each other; on a phone they stack. Either way neither overlaps the other, each stays inside the
// strip and the strip stays on screen.
type Box = { left: number; right: number; top: number; bottom: number };
const stripBoxes = () => {
  const box = (selector: string): Box => { const { left, right, top, bottom } = document.querySelector(selector)!.getBoundingClientRect(); return { left, right, top, bottom }; };
  return { strip: box('[data-velocity]'), speed: box('[data-velocity-speed]'), planned: box('[data-velocity-planned]') };
};

export async function expectStripFits(page: Page, width: number) {
  const { strip, speed, planned } = await page.evaluate(stripBoxes);
  const label = `Overview's strip at ${width} px`;
  expect(speed.left < planned.right && planned.left < speed.right && speed.top < planned.bottom && planned.top < speed.bottom, `${label}: merges/hr and planned/day do not overlap`).toBe(false);
  for (const [name, column] of [['merges/hr', speed], ['planned/day', planned]] as const)
    expect(column.left >= strip.left && column.right <= strip.right && column.top >= strip.top && column.bottom <= strip.bottom, `${label}: ${name} sits inside the strip`).toBe(true);
  expect(strip.left >= 0 && strip.right <= width, `${label}: the strip is on screen`).toBe(true);
  if (width >= 1000) expect(planned.left >= speed.right && planned.top < speed.bottom, `${label}: planned/day sits beside merges/hr`).toBe(true);
  else expect(planned.top >= speed.bottom, `${label}: planned/day stacks under merges/hr`).toBe(true);
}
