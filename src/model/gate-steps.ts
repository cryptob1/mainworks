import type { GateRecord } from '../batch-gate.js';

/** The key under which a gate flight records one step's failed checks: the commit and its sorted checks. */
export const stepKey = (commit: string, checks: readonly string[]) => `${commit} ${[...checks].sort().join(' ')}`;
/** A re-run of every check of the batch on its tip — a batch of build and smoke alone — keeps its own result beside the batch run's. */
export const rerunKey = (tip: string, run: readonly string[], batch: readonly string[]) => { const key = stepKey(tip, run); return key === stepKey(tip, batch) ? `${key} rerun` : key; };

/** The cases of a flight in progress as its outcome will record them: the first run's verdict, each re-run's where it answered; null before the first run settled. */
export function gatedCases(flight: GateRecord['inFlight']): Record<string, 'pass' | 'fail'> | null {
  const first = flight?.checks && flight.results?.[stepKey(flight.tip, flight.checks)];
  if (!first) return null;
  // GY-5699: each failing case re-runs alone.
  const failed = (check: string) => first.includes(check) && (flight!.results![rerunKey(flight!.tip, [check], flight!.checks!)] ?? first).includes(check);
  return Object.fromEntries(flight!.checks!.filter(check => check.startsWith('e2e:')).map(check => [check.slice(4), failed(check) ? 'fail' : 'pass']));
}
