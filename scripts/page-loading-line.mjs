// GY-5651: the one reading of a dashboard page's loading line — the line the page is still on, verifying, reading,
// loading or reconnecting — shared by the QA walk (scripts/goal-review-pages.mjs) and the page guard that stands in
// for it (browser-tests/seeded/GY-5651.spec.ts). Evaluated in the page: it takes nothing from this module.

/**
 * The loading line the page shows, or null; with `settled`, true once the page has its text and shows none.
 *
 * A loading line is a line of its own: a run of text that opens with the verb and ends at its ellipsis, wherever a
 * line of the page lays it (a terminal's 'Working' before its own 'Reconnecting…'). A sentence that only carries the
 * verb inside it is no page still loading: the Caretaker list reports the line a browser was stuck on — 'Dashboard
 * stuck on “Loading tests…” for over 10 s' — and read as a loading line it left every page whose list the walk opened
 * filed as stuck.
 */
export function shownLoadingLine(settled = false) {
  const line = /^\s*(?:Verifying|Reading|Loading|Reconnecting)[^…]*…/, walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    // Each run of text once, and only text on screen: a closed fold's or a hidden element's is not.
    if (node.previousSibling?.nodeType === Node.TEXT_NODE || !node.parentElement?.checkVisibility({ visibilityProperty: true })) continue;
    let text = node.data;
    for (let sibling = node.nextSibling; sibling?.nodeType === Node.TEXT_NODE; sibling = sibling.nextSibling) text += sibling.data;
    const shown = line.exec(text);
    if (shown) return settled ? false : shown[0].trim();
  }
  return settled ? !!document.body.innerText.trim() : null;
}
