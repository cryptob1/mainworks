// Concern: the coordination snapshot read's one jittered retry, so a single failed read never fails a cycle.
import { setTimeout as delay } from 'node:timers/promises';

/** The pause before the one retry of a failed snapshot read: a second or so, jittered so loops never retry in step. */
export const snapshotRetryDelayMs = (random: () => number = Math.random) => Math.round(500 + random() * 1000);

/**
 * GY-5882: a read that ran out its own time is not retried. Retrying a timeout doubled the loop's
 * wait — two 30 s attempts inside one 60 s cycle step — and the supervisor's watchdog then killed a
 * loop that was merely waiting on a slow snapshot. A read that failed fast (a refused connection, a
 * reset socket) is still retried after the jittered pause; a timeout is the measured wait itself.
 */
export const snapshotTimedOut = (error: unknown) => {
  const name = (error as { name?: unknown } | null)?.name;
  return name === 'TimeoutError' || name === 'AbortError'
    || /aborted due to timeout|timed out|statement timeout|canceling statement/i.test(error instanceof Error ? error.message : String(error));
};

/**
 * The coordination snapshot read, retried once unless it timed out. The read is an idempotent GET,
 * and one refused or reset read is usually the network or a restarting server, not a fault worth a
 * failed cycle and its backoff: it is tried again after a jittered pause, and only a second failure
 * fails the cycle (GY-187). `master run` wraps its snapshot effect in this.
 */
export function retriedSnapshot<T>(read: () => Promise<T>, pause: () => number = snapshotRetryDelayMs): () => Promise<T> {
  return async () => {
    try { return await read(); }
    catch (error) { if (snapshotTimedOut(error)) throw error; await delay(pause()); return read(); }
  };
}
