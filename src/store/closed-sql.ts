/**
 * A done item as the dashboard's board reads it (store/dashboard-snapshot.ts).
 *
 * The board shows a done item's decision state and never its histories, and its counts derive
 * figures from two pipeline fields and the observation's merge facts. The work index stores this
 * form beside the document at write time (src/store/tables/work-index.ts), with the sessions the
 * Workers page counts, so the poll every open browser issues every few seconds reads the index row
 * alone. It used to join work_items and detoast each done document two or three times to read one
 * field of it (GY-4918).
 */
const fields = ['id', 'key', 'revision', 'type', 'priority', 'dependencies', 'exclusiveResources', 'workspaces', 'title', 'stage', 'goal', 'closure', 'delivery', 'releaseDeliveries', 'candidate', 'submission', 'lastAssignment', 'createdAt', 'updatedAt', 'stageEnteredAt', 'humanRequests', 'lastRework', 'policy', 'criteria', 'violations', 'ready', 'nextAction', 'humanRequest', 'goalReview'];

/**
 * The sessions that ended, or were last seen, within a day of now, in their document's order.
 * A session recent at a later read was recent at the write that stored it, so a read filters the
 * stored list by its own clock and loses nothing.
 */
export const recentSessionsSql = (sessions: string) => `(SELECT COALESCE(jsonb_agg(s.value ORDER BY s.position), '[]'::jsonb) FROM jsonb_array_elements(${sessions}) WITH ORDINALITY AS s(value, position)
  WHERE mainworks_timestamptz(COALESCE(s.value->>'endedAt', s.value->>'updatedAt', s.value->>'startedAt')) >= statement_timestamp() - interval '24 hours')`;

/** The board's form of a done item, from its document read once as `d`. */
export const closedWorkSql = (d: string) => `jsonb_build_object(${fields.map(k => `'${k}', ${d}->'${k}'`).join(',')}, 'summary', true, 'gates', '[]'::jsonb, 'evidence', '[]'::jsonb,
  'pipeline', jsonb_build_object('submittedAt', ${d}->'pipeline'->'submittedAt', 'reworkRounds', ${d}->'pipeline'->'reworkRounds'),
  'observation', jsonb_build_object('source', ${d}->'observation'->'source', 'mergedAt', ${d}->'observation'->'mergedAt', 'mergeSha', ${d}->'observation'->'mergeSha'))`;
