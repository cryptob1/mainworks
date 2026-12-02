import { z } from 'zod';
import type { Work } from './work.js';

/**
 * What a change makes true, in one owner-facing sentence: written by the builder when it submits a
 * head (`complete GY-N EPOCH --head SHA --outcome "…"`) and bound to that head, as a product review
 * binds to the head it judged. A cosmetic line for the board and the change page: it gates nothing,
 * proves nothing, and a missing or useless one only leaves the stage word in its place.
 */
export interface Outcome { text: string; sha: string; by: string; at: string }

declare module './work.js' {
  interface Work {
    outcome?: Outcome | null;
  }
}

/** One line, one idea: what `--outcome` accepts. */
export const outcomeTextSchema = z.string().trim().min(1).max(200).refine(text => !/[\r\n]/.test(text), 'The outcome is one line');

/** The sentence for the item's current head, or null: a sentence written for another head never carries over. */
export const outcomeText = (work: Pick<Work, 'outcome' | 'candidate'>): string | null =>
  work.outcome && work.candidate && work.outcome.sha === work.candidate.sha ? work.outcome.text : null;

/** The outcome a submission of `head` leaves: the one it names, else the standing one only while it is for that same head. */
export const submittedOutcome = (current: Outcome | null | undefined, head: string, text: string | undefined, by: string, at: string): Outcome | null =>
  text ? { text, sha: head, by, at } : current?.sha === head ? current : null;

/** The flag in the builder's completion step; `guide complete` says what the sentence is. One word, so the brief keeps its budget. */
export const outcomeFlag = '--outcome=SENTENCE';
