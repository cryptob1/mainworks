import type { Work } from '../../src/model';
import type { Dashboard } from '../pages/dashboard';
import { itemHumanOnlyRows, openHumanOnly, type HumanRequestRow } from '../../src/model/human-request';
import { humanAsk } from '../../src/model/human-ask';
import { bottleneckLine, type Bottleneck } from '../../src/model/overview-bottleneck';
import { formatDuration } from '../../src/model/duration';
import { friendlyName } from '../fun';

/** The open decisions only a person can make, longest waiting first: the server's list, or the work's own when status has none. */
export const humanOnlyRows = (work: readonly Work[], status: any, now: number): HumanRequestRow[] =>
  [...(status?.humanOnly ?? openHumanOnly(work.map(item => ({ work: item })), now))].sort((a, b) => b.waitedMs - a.waitedMs);

/** Who recovers the bottleneck, as the page names them. */
export const bottleneckOwner = (bottleneck: Bottleneck) => bottleneck.worker ? friendlyName(bottleneck.worker) ?? bottleneck.worker : bottleneck.owner;

/**
 * GY-5120: the Overview's bottleneck and the owner's decisions, on a glass panel over the Map, the
 * page that opens after sign-in. Every other Overview fact is one click away through its link.
 */
export default function OverviewBrief({ work, status, observedAt, setSelected, setView }: Dashboard) {
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const bottleneck = (status?.bottleneck ?? null) as Bottleneck | null;
  const requests = itemHumanOnlyRows(humanOnlyRows(work, status, now));
  return <aside className="panel map-brief" aria-label="Needs attention" data-map-brief>
    {bottleneck && <div role="alert" className="map-brief-bottleneck">
      {/* With an item the line opens it; without one it opens the Lead, who recovers it, as the Overview's recovery does. */}
      <button type="button" className="overview-alert overview-row" data-map-bottleneck onClick={() => bottleneck.item ? setSelected(bottleneck.item.id) : setView('lead')}>
        <span>{bottleneckLine(bottleneck, now)}</span><span>{bottleneckOwner(bottleneck)} · {bottleneck.count} affected ›</span>
      </button>
      <p className="muted" data-map-bottleneck-next>{bottleneck.next}</p>
    </div>}
    {requests.slice(0, 3).map(row => <button key={row.request.id} type="button" className="overview-row" data-map-decision onClick={() => setSelected(row.id)}>
      <span>{humanAsk(row.request)}</span><span>Decision · {formatDuration(row.waitedMs / 60000)} ›</span>
    </button>)}
    {requests.length > 3 && <button type="button" className="text-button" onClick={() => setView('needs-you')}>Open all decisions ({requests.length})</button>}
    {!bottleneck && !requests.length && <p className="muted">Nothing needs you.</p>}
    <a href="#home" className="map-brief-link">Overview ›</a>
  </aside>;
}
