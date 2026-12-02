import { useEffect, useRef, useState } from 'react';
import { cadenceText, days, type Schedule } from '../../src/model/schedules';
import { EmptyState, PageHeader, PageSection } from '../components/page-layout';

type Listed = Schedule & { next: string | null };
const when = (at: string) => new Date(at).toLocaleString(undefined, { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });

/** Scheduled work (admin): a goal stated once, filed as a fresh work item at each due time. */
export default function SchedulesPage({ api }: { api: (path: string, data?: unknown) => Promise<any> }) {
  const [schedules, setSchedules] = useState<Listed[] | null>(null);
  const [every, setEvery] = useState<'day' | 'weekday' | 'week'>('week');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  const load = async () => {
    const version = ++request.current;
    try { const next = await api('schedules'); if (version === request.current) { setSchedules(next.schedules); setError(''); } }
    catch (e) { if (version === request.current) setError((e as Error).message); }
  };
  useEffect(() => { void load(); return () => { request.current++; }; }, []);
  const act = async (path: string, data: unknown) => {
    setBusy(true);
    try { await api(path, data); await load(); return true; } catch (e) { setError((e as Error).message); return false; } finally { setBusy(false); }
  };
  const toggle = ({ id, title, description, every, day, time, timeZone, enabled }: Listed) =>
    act('schedules', { id, title, description, every, ...(every === 'week' ? { day } : {}), time, timeZone, enabled: !enabled });
  const active = schedules?.filter(s => s.enabled).length ?? 0;

  return <>
    <PageHeader title="Schedules" fact={schedules === null ? (error ? 'Schedules could not be read.' : 'Reading schedules…') : schedules.length ? `${schedules.length} ${schedules.length === 1 ? 'schedule' : 'schedules'}, ${active} active.` : 'None yet.'}/>
    {error && <p role="alert" className="amber">{error}</p>}
    <PageSection title="New schedule">
      <form onSubmit={async e => {
        e.preventDefault(); const form = e.currentTarget, f = new FormData(form);
        const saved = await act('schedules', { title: f.get('title'), description: f.get('description'), every, ...(every === 'week' ? { day: Number(f.get('day')) } : {}), time: f.get('time'), timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone, enabled: true });
        if (saved) form.reset();
      }}>
        <label>Title<input name="title" required maxLength={150} placeholder="Summarize what changed in competitors' docs"/></label>
        <label>What to do each time (optional)<textarea name="description" rows={3} maxLength={5000}/></label>
        <label>Every<select value={every} onChange={e => setEvery(e.currentTarget.value as typeof every)}>
          <option value="day">Day</option><option value="weekday">Weekday</option><option value="week">Week</option>
        </select></label>
        {every === 'week' && <label>On<select name="day" defaultValue="1">{days.map((name, i) => <option key={name} value={i}>{name}</option>)}</select></label>}
        <label>At<input name="time" type="time" required defaultValue="09:00"/></label>
        <p className="muted">Each time, a new work item is filed and goes through the normal flow.</p>
        <button disabled={busy}>Add schedule</button>
      </form>
    </PageSection>
    {schedules !== null && !schedules.length ? <EmptyState title="No schedules.">A schedule files the same goal as a new work item on a day and time you pick.</EmptyState>
      : schedules !== null && <PageSection title="Schedules" count={schedules.length}>
        {schedules.map(s => <div className="criterion" key={s.id} data-schedule>
          <strong>{s.title}</strong>
          <p>{cadenceText(s)} · {s.enabled && s.next ? `next ${when(s.next)}` : 'paused'}</p>
          {s.last && <p className={s.last.error ? 'amber' : 'muted'}>{s.last.item ? `Last filed ${s.last.item} for ${when(s.last.slot)}.` : `Could not file for ${when(s.last.slot)}: ${s.last.error}`}</p>}
          <button type="button" className="text-button" disabled={busy} onClick={() => void toggle(s)}>{s.enabled ? 'Pause' : 'Resume'}</button>{' '}
          <button type="button" className="text-button" disabled={busy} onClick={() => { if (confirm(`Delete the schedule "${s.title}"?`)) void act(`schedules/${s.id}/remove`, {}); }}>Delete</button>
        </div>)}
      </PageSection>}
  </>;
}
