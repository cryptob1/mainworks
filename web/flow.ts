import type { Dashboard } from './pages/dashboard';
import type { FlowAnswer, FlowReport } from '../src/server/flow';

/**
 * GY-5456: GET /api/flow as a page reads it. The server answers its stored report with its age and never
 * computes in the read; until it has stored one it answers `measured: false`, which reads here as a failed
 * read, so the page keeps its last report and reads again.
 */
export function flowReport(api: Dashboard['api'], signal?: AbortSignal): Promise<FlowReport> {
  return api('flow', undefined, signal).then((body: FlowAnswer | null | undefined) => {
    if (!body || ('measured' in body && body.measured === false)) throw new Error('Goal merges are not measured yet');
    return body;
  });
}
