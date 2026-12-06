// GY-4900: the master status attention lines that read the gate record. batch-gate.ts keeps the
// record and the run; these read a held batch, bisect-ended notice, in-flight summary and stale diagnostics.
import { existsSync } from 'node:fs';
import { basename, join } from 'node:path';
import { formatAge } from './model/duration.js';
import type { GateRecord } from './batch-gate.js';

export const timeoutHold = (held: GateRecord['held']): boolean => !!held && /timed out twice/.test(held.reason);

const bisectCapPrefix = 'Release check stopped bisecting ';
const codeSizeWindow = 30, dayMs = 24 * 60 * 60_000;

export interface CodeSizeReading { day: string; commit: string; source: number; tests: number }
interface CodeSizeSummary {
  day: string; commit: string; source: number; tests: number;
  sourceChange: number | null; testsChange: number | null; baselineDay: string | null;
}

export function recordCodeSize(readings: readonly CodeSizeReading[] | undefined, reading: CodeSizeReading): CodeSizeReading[] {
  return [...(readings ?? []).filter(entry => entry.day !== reading.day), reading].sort((a, b) => a.day.localeCompare(b.day)).slice(-codeSizeWindow);
}

/** Latest code-base size reading and its change against seven days earlier (or the oldest reading kept). */
export function codeSizeSummary(record: Pick<GateRecord, 'codeSize'> | null): CodeSizeSummary | null {
  if (!record?.codeSize?.length) return null;
  const sorted = [...record.codeSize].sort((a, b) => a.day.localeCompare(b.day));
  const latest = sorted.at(-1)!, prior = sorted.slice(0, -1);
  const targetMs = Date.parse(`${latest.day}T00:00:00Z`) - 7 * dayMs;
  const baseline = prior.findLast(entry => Date.parse(`${entry.day}T00:00:00Z`) <= targetMs) ?? prior[0] ?? null;
  return {
    day: latest.day, commit: latest.commit.slice(0, 12), source: latest.source, tests: latest.tests,
    sourceChange: baseline ? latest.source - baseline.source : null, testsChange: baseline ? latest.tests - baseline.tests : null,
    baselineDay: baseline?.day ?? null,
  };
}

/** GY-4934: the one Home line recorded when a bisect ends after two newest-main confirmations without a culprit. */
export const bisectCapLine = (check: string, item: string | null): string =>
  `${bisectCapPrefix}${check} after it failed on newest main twice without a culprit; recorded as ${item ? `flaky (${item})` : 'a base failure'} and freed trial slots.`;

/** GY-4934: the standing Home line for a bisect-ended base or flaky failure, cleared once a later run verifies main. */
export function releaseCheckNotice(record: Pick<GateRecord, 'held' | 'lastOutcome'> | null): string | null {
  const reason = record?.held?.reason ?? (record?.lastOutcome?.outcome === 'held' ? record.lastOutcome.reason : null);
  return reason && reason.startsWith(bisectCapPrefix) ? reason : null;
}

/** GY-4934: a detached run whose exit file exists on disk is finished, so its step/run are never shown as live. */
export function gateInFlightSummary(flight: GateRecord['inFlight']) {
  if (!flight) return null;
  const exited = !!flight.run && existsSync(join(flight.run.directory, 'exit'));
  return {
    tip: flight.tip.slice(0, 12), startedAt: flight.startedAt,
    step: exited ? null : flight.step ?? null, progress: exited ? null : flight.progress ?? null,
    run: exited || !flight.run ? null : basename(flight.run.directory), waitedMs: flight.waitedMs ?? 0,
    holds: 'first claim on trial slots (up to half; merge trials keep the rest); implementation continues within heat and worker capacity limits',
  };
}

/** Any held gate is one master status attention line naming the hold, reason, and what clears it. */
export function gateHoldAttention(record: Pick<GateRecord, 'held'> | null, now: number): { subject: string; text: string; next: string }[] {
  const held = record?.held;
  if (!held) return [];
  return [{
    subject: 'the batch gate',
    text: `The batch gate is held on ${held.tip.slice(0, 12)} (for ${formatAge(held.at, now)}): ${held.reason}`,
    next: timeoutHold(held)
      ? 'A timeout is the host, not the change: the gate retries on the newest main within one cycle'
      : 'The hold clears when a merge moves main off the held tip: repair what the reason names',
  }];
}

/** Diagnostics that last completed over 30 hours ago are one master status attention line. */
export function diagnosticsAttention(record: Pick<GateRecord, 'diagnosticsAt' | 'diagnosticsRun'> | null, now: number): { subject: string; text: string; next: string }[] {
  if (!record?.diagnosticsAt || now - Date.parse(record.diagnosticsAt) <= 30 * 60 * 60_000) return [];
  const run = record.diagnosticsRun;
  return [{
    subject: 'the daily diagnostics',
    text: `Daily diagnostics last completed ${formatAge(record.diagnosticsAt, now)} ago${run ? `; the last run ${formatAge(run.at, now)} ago ${run.outcome}${run.reason ? `: ${run.reason}` : ''}` : ''}`,
    next: 'The loop retries each cycle: fix what the last run names',
  }];
}
