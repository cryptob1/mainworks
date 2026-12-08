// Concern: GY-5267 — one QA walk: the goal review's browser walk opens the deployed pages of the live
// dashboard read-only and lists what it sees; a model run checks the deployed items' criteria on its
// screenshots; each defect is filed once under its key (route, symptom), or noted with this deploy's
// sha on the open item that already holds the key.
import type { Work } from './model/work.js';
import { fileLoopFault } from './daemon/control-plane.js';
import { distinctDefects, parseQaJudgeAnswer, qaDefectItem, qaJudgePrompt, qaRepeatNote, type QaDefect } from './model/qa-walk.js';

/** `items`: the deployed items whose criteria the walk checks; `work`: the board, read for the open item of each key. */
export interface QaWalkInput { sha: string; pages: string[]; items: Pick<Work, 'key' | 'title' | 'criteria'>[]; work: Work[] }
export interface QaCapture { shots: { name: string; path: string }[]; defects: QaDefect[]; refused: string[] }
export interface QaWalkPorts {
  url: string;
  capture: (pages: string[]) => Promise<QaCapture>;
  /** One model run over the prompt; answers its whole output. */
  judge: (prompt: string) => Promise<string>;
  createWork: (body: ReturnType<typeof qaDefectItem>, requestId: string) => Promise<{ key: string }>;
  note: (item: Pick<Work, 'id' | 'key'>, text: string, requestId: string) => Promise<unknown>;
  now: () => number;
}

export async function runQaWalk(input: QaWalkInput, ports: QaWalkPorts) {
  const captured = await ports.capture(input.pages);
  if (!captured.shots.length) throw new Error('no page of the live dashboard was captured');
  const judged = input.items.length ? parseQaJudgeAnswer(await ports.judge(qaJudgePrompt({ url: ports.url, sha: input.sha, items: input.items, shots: captured.shots, defects: captured.defects })), captured.shots.map(shot => shot.name)) : [];
  const defects = distinctDefects([...captured.defects, ...judged]), filed: string[] = [], noted: string[] = [];
  for (const defect of defects) {
    const item = qaDefectItem(defect, input.sha, ports.url);
    const result = await fileLoopFault({ work: input.work, now: ports.now(), note: ports.note, createWork: ports.createWork }, item, qaRepeatNote(defect, input.sha), `${item.faultKey}:${input.sha}`, true);
    if (result.action === 'noted') noted.push(result.item);
    if (result.action === 'filed' && result.item) filed.push(result.item);
  }
  return { defects, filed, noted, refused: captured.refused };
}
