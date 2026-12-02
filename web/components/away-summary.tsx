import { useEffect, useState } from 'react';
import type { Work } from '../../src/model';
import type { Board } from '../groups';
import { awaySummary, clock } from '../attention';

/** A stopwatch from `since` (epoch ms) as the board's clock read it at `now`, ticking every second from there: the activity line's timer. */
export function LiveTimer({ since, now }: { since: number; now: number }) {
  // Each read of the board re-bases the clock, so the seconds ticked here are never counted twice.
  const [base, setBase] = useState(() => ({ at: Date.now(), now })), [tick, setTick] = useState(base.at);
  if (base.now !== now) { const at = Date.now(); setBase({ at, now }); setTick(at); }
  useEffect(() => { const timer = setInterval(() => setTick(Date.now()), 1000); return () => clearInterval(timer); }, []);
  return <span className="live-timer mono" data-live-timer>{clock(base.now - since + Math.max(0, tick - base.at))}</span>;
}

const notificationsSupported = () => typeof Notification !== 'undefined';

/**
 * "While you were away": what needs the owner, what is working and what finished since this browser
 * last looked, in one line; and, while desktop notifications are not yet allowed, the one button that
 * asks. Nothing at all when there is nothing to say and nothing to ask.
 */
export function AwaySummary({ work, board, since }: { work: readonly Work[]; board: Board | null | undefined; since: number | null }) {
  const [permission, setPermission] = useState(() => notificationsSupported() ? Notification.permission : 'denied');
  const { line, finished } = awaySummary(work, board, since);
  const ask = permission === 'default';
  if (!line && !ask) return null;
  return <p className="away-summary" data-away-summary>
    {line && <span>{line}{finished ? <span className="muted"> since you last looked</span> : null}</span>}
    {ask && <button type="button" className="text-button" data-notify-me onClick={() => void Notification.requestPermission().then(setPermission)}>Notify me</button>}
  </p>;
}
