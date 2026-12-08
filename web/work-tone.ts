/**
 * One colour per work state, used wherever a work item's status shows (the Work table's pill, row edge and
 * filter counts). The colours themselves are CSS variables (`--tone-<tone>` in style.css, tuned for each theme);
 * this module only says which tone a status takes.
 */
export const workTones = ['building', 'review', 'queued', 'merging', 'shipped', 'blocked', 'stuck', 'held', 'backlog'] as const;
export type WorkTone = typeof workTones[number];

/** The legend's words for each tone, in the order it shows them. */
export const toneLabel: Record<WorkTone, string> = {
  building: 'Building', review: 'In review', queued: 'Waiting', merging: 'Testing · merging', shipped: 'Shipped',
  blocked: 'Blocked', stuck: 'Needs attention', held: 'Held', backlog: 'Up next',
};

const byLabel: Record<string, WorkTone> = {
  Starting: 'building', Building: 'building', Moving: 'building',
  'In review': 'review',
  'Waiting for review': 'queued', 'Queued for testing': 'queued', Waiting: 'queued',
  Testing: 'merging', Proving: 'merging', Merging: 'merging',
  Shipped: 'shipped', Merged: 'shipped',
  Blocked: 'blocked', 'Needs you': 'stuck',
  Closed: 'held',
  'Up next': 'backlog', Backlog: 'backlog',
};

/**
 * The tone of a work status (`label` from workState). Precedence: stuck when the Lead must act (Needs you, or held
 * at the rework cap after failing three times); then blocked by a recorded blocker; then stuck when its step's clock
 * is overdue; then held by a deliberate hold; else by the label itself.
 */
export function workTone(label: string, flags: { blocked?: boolean; reworkCap?: boolean; overdue?: boolean; held?: boolean } = {}): WorkTone {
  if (label === 'Needs you' || flags.reworkCap) return 'stuck';
  if (flags.blocked || label === 'Blocked') return 'blocked';
  if (flags.overdue) return 'stuck';
  if (flags.held || /^Held\b/.test(label) || (/^Waiting for /.test(label) && label !== 'Waiting for review')) return 'held';
  return byLabel[label] ?? 'building';
}
