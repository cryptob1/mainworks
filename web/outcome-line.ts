import { formatDuration } from '../src/model/duration';
import { outcomeText } from '../src/model/outcome';
import type { Work } from '../src/model';

/** A row-length cap: the first sentence, cut at a word under 90 characters. The full text stays on the change page. */
export const oneLine = (text: string) => { const first = text.split(/(?<=[.;:])\s/)[0]; return first.length > 90 ? `${first.slice(0, 88).replace(/\s+\S*$/, '')}…` : first; };

const mergedAt = (item: Work) => Date.parse(item.delivery?.mergedAt ?? item.observation?.mergedAt ?? '');

/**
 * A merged change's finished line, as the owner reads it on return: what is now true, how long the
 * builders worked on it (first claim to merge) and when it merged. Null for anything unmerged or
 * without a sentence for its head, so the page shows what it showed before.
 */
export function doneLine(item: Work): { text: string; worked: string | null; at: string } | null {
  const text = outcomeText(item), merged = mergedAt(item);
  if (!text || !Number.isFinite(merged)) return null;
  const claimed = Date.parse(item.pipeline?.attempts?.[0]?.claimedAt ?? '');
  return { text, worked: Number.isFinite(claimed) && merged >= claimed ? formatDuration((merged - claimed) / 60000) : null,
    at: new Date(merged).toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' }) };
}
