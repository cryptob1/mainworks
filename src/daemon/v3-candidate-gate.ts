// Trusted V3 ScenarioProducer prerequisite. Start from the installed release, never the proposed tree.
import { mkdtempSync, rmSync } from 'node:fs';
import { availableParallelism } from 'node:os';
import { dirname, isAbsolute, join, normalize } from 'node:path';
import { featureMapCaseId } from '../app-feature-check.js';
import { gateChecks, gateLimitMs } from '../batch-gate.js';
import { defaultChildRun } from '../child-runner.js';
import { runMergeTrial, type MergeTrialInput, type MergeTrialRun } from '../merge-writer/executor.js';
import { neverRan, type TrialE2eCase } from '../merge-writer/e2e-trial.js';
import { readShardHosts, type HostReading } from '../merge-writer/remote-shards.js';
import { trialDockerfile } from '../merge-writer/repository-trial-image.js';
import { gateTrialKey } from '../merge-writer/trial-load.js';
import { safeScanFinding } from '../merge-writer/secret-scan.js';
import { maskSecrets } from '../redaction.js';
import { releaseCore } from './batch-gate-ports.js';
import { caseFailed, lines } from './catalog-shards.js';
import { gateTimingCollector, timingReport } from './v3-candidate-timings.js';

const sha = /^[0-9a-f]{40}$/;
// Approved SSH aliases for Docker shard and case execution. Only the trusted producer environment names them.
const sshAlias = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;

/** The most characters of a failing step, and of each output line, and the most output lines, one diagnostic carries. */
const stepChars = 300, outputChars = 160, outputTail = 5;
/** Untrusted case text made safe for the private log: terminal escapes and control characters removed, secrets masked, one bounded line. */
function bounded(text: string, limit: number): string {
  const flat = maskSecrets(text.replace(/\u001b\[[0-9;?]*[A-Za-z]/g, '')).replace(/[\u0000-\u001f\u007f]+/g, ' ').replace(/\s+/g, ' ').trim();
  return flat.length > limit ? flat.slice(0, limit - 1) + '…' : flat;
}

/**
 * One concise line for a case that did not pass: missing or deferred evidence and cases that never ran are named apart from
 * actual failures, and an actual failure names its failing step and the last lines of its output, redacted and bounded.
 * A case with no result behind a failed build prerequisite (`blockedBy`) never started: it is `not run`, not missing evidence (GY-6104).
 */
export function caseDiagnostic(proof: string, entry: TrialE2eCase | undefined, blockedBy?: string): string {
  if (!entry && blockedBy) return proof + ': not run: the build failed at ' + blockedBy + ' first, so the case never started';
  if (!entry) return proof + ': missing evidence: the trial returned no result for this case';
  if (entry.missing) return proof + ': missing evidence: the candidate holds no case file for it';
  if (entry.deferred) return proof + ': deferred evidence: the case was not run, so it neither passed nor failed';
  const step = entry.failingStep ? bounded(entry.failingStep, stepChars) : '';
  if (entry.hostFailure) return proof + ': not run: the case could not start' + (step ? ': ' + step : '');
  if (neverRan(entry.failingStep) || (entry.executed === 0 && entry.failed === 0)) return proof + ': not run' + (step ? ': ' + step : ': no step executed');
  const output = (entry.output ?? []).slice(-outputTail).map(line => bounded(line, outputChars)).filter(Boolean);
  return proof + ': failed' + (step ? ' at ' + step : '') + (output.length ? ' | output: ' + output.join(' / ') : '');
}

/** The step a failed build names first: its earliest failing prerequisite. */
function prerequisite(result: Pick<MergeTrialRun, 'tests'>): string {
  const first = result.tests.failed[0];
  return first === 'secret-scan' ? first : bounded(first ?? '', stepChars) || 'build';
}

/**
 * The private lines a failed build adds (GY-6104): its earliest failing prerequisite, a secret-scan finding as a validated
 * repository-relative file, line and rule ID only, and how many cases it kept from running. Never the matched value or report.
 */
function buildDiagnostic(result: Pick<MergeTrialRun, 'tests' | 'secretScan'>, unrun: number): string[] {
  const step = prerequisite(result), lines = ['build: failed at ' + step + ', the earliest failing prerequisite'];
  if (step === 'secret-scan') {
    const found = safeScanFinding(result.secretScan?.finding);
    lines.push('build: secret-scan finding ' + (found?.file && found.line && found.rule ? found.file + ':' + found.line + ':' + found.rule : 'location not reported'));
    if (found?.rule && !(found.file && found.line)) lines.push('build: secret-scan rule ' + found.rule);
  }
  if (unrun) lines.push('build: ' + unrun + ' dependent scenario' + (unrun === 1 ? '' : 's') + ' did not run because the build stopped first; they are not failures');
  return lines;
}

/** Whether the trial stopped because the secret scanner itself was unavailable: no verdict on the change, never a finding. */
const scannerUnavailable = (error: unknown) => /\bsecret scan unavailable\b/.test(String((error as { outputTail?: unknown } | null)?.outputTail ?? ''));

/** MW_CANDIDATE_HOSTS: space-separated simple SSH aliases. Unset or blank means this machine only. */
function candidateHosts(value: string | undefined): string[] {
  const hosts = (value ?? '').split(' ').filter(Boolean);
  hosts.forEach((host, index) => {
    if (!sshAlias.test(host) || host.includes('..') || host === 'local' || host === 'localhost' || hosts.indexOf(host) !== index)
      throw new Error('MW_CANDIDATE_HOSTS entry ' + (index + 1) + ' is not a distinct simple SSH alias');
  });
  return hosts;
}

/** The trial's remote settings. Every host reading goes through `read`, which answers no name the operator did not approve. */
function candidateRemote(hosts: readonly string[], repository?: string): NonNullable<MergeTrialInput['remote']> {
  if (!hosts.length) return { hosts: [], read: async () => [] };
  const approved = new Set(hosts);
  const refused = (name: string): HostReading => ({ name, cores: 0, busy: 0, steal: 0, celsius: null, limit: Infinity, away: true, reason: 'not an approved candidate host' });
  return {
    hosts: [...hosts],
    // Only the coordinator supplies this identity. The Git source remains the private worktree.
    ...(repository === undefined ? {} : { candidateRepository: repository }),
    read: async (names, transport) => {
      const allowed = [...new Set(names.filter(name => approved.has(name)))];
      const readings = await readShardHosts(allowed, defaultChildRun, availableParallelism(), transport);
      const byName = new Map(allowed.map((name, index) => [name, readings[index + 1]!]));
      return [readings[0]!, ...names.map(name => byName.get(name) ?? refused(name))];
    },
  };
}

export async function candidateGate(baseTip: string, env: NodeJS.ProcessEnv, trial = runMergeTrial) {
  const { MW_SCENARIO_TREE: tree, MW_REVISION: mergeSha, MW_ENVIRONMENT, MW_PROOFS, MW_SCENARIO_REPOSITORY: repository } = env;
  if (MW_ENVIRONMENT !== 'candidate' || !tree || !isAbsolute(tree) || !mergeSha || !sha.test(mergeSha) || !sha.test(baseTip))
    throw new Error('Expected a V3 candidate checkout and exact candidate and verified commit IDs');
  if (repository !== undefined && (!isAbsolute(repository) || normalize(repository) !== repository))
    throw new Error('Expected a canonical absolute MW_SCENARIO_REPOSITORY');
  // Validate before any checkout or dispatch. Never derive hosts from telemetry, candidate files or secrets.
  const hosts = candidateHosts(env.MW_CANDIDATE_HOSTS);
  const lanes = env.MW_CANDIDATE_E2E_LANES;
  if (lanes !== undefined && lanes !== '' && lanes !== '1' && lanes !== '2')
    throw new Error('MW_CANDIDATE_E2E_LANES must be 1 or 2');
  const proofs: string[] = JSON.parse(MW_PROOFS ?? '');
  const bound = proofs.filter(p => p.startsWith('e2e:')).map(p => p.slice(4).replace(/@sha256:[0-9a-f]{64}$/, ''));
  // The coordinator owns the disposable scenario directory and removes it even if this producer exits early.
  const scratch = mkdtempSync(join(dirname(tree), 'mw-candidate-gate-'));
  const root = join(scratch, 'repo');
  const cleanup: (() => Promise<void>)[] = [];
  const timing = gateTimingCollector();
  let setupMs: number | undefined, wallMs: number | undefined, trialMs: number | undefined, e2eCases: { durationMs?: number; host?: string }[] | undefined;
  const gateStarted = Date.now();
  try {
    // Share only the private scenario Git store. Tracked paths such as node_modules cannot become host mounts.
    await defaultChildRun('git', ['-C', tree, 'worktree', 'add', '--quiet', '--no-checkout', '--detach', root, 'HEAD']);
    const git = async (...args: string[]) => (await defaultChildRun('git', args, { cwd: root })).trim();
    if (await git('rev-parse', 'HEAD') !== mergeSha) throw new Error('Candidate HEAD differs from MW_REVISION');
    await git('merge-base', '--is-ancestor', baseTip, mergeSha);
    const core = (rev: string) => releaseCore(file => git('show', rev + ':' + file));
    const required = await core(baseTip);
    if (!required.length) throw new Error('Verified release has no gate cases');
    const files = (await git('diff', '--no-renames', '--name-only', '-z', baseTip, mergeSha)).split('\0');
    // V3 supplies bound cases in MW_PROOFS. Keep the verified set even if the proposal removes one.
    const checks = await gateChecks({
      core: async rev => [...required, ...await core(rev), ...bound],
      catalog: async rev => (await Promise.all([baseTip, rev].map(id => git('ls-tree', '--name-only', id + ':e2e/cases'))))
        .flatMap(output => lines(output))
        .filter(file => file.endsWith('.json')).map(file => file.slice(0, -5)),
    }, { merges: [] }, mergeSha, [], files);
    const cases = checks.filter(check => check.startsWith('e2e:'));
    for (const proof of cases) {
      const id = proof.slice(4);
      if (id === featureMapCaseId) continue;
      if (!/^[a-zA-Z0-9._-]+$/.test(id)) throw new Error('Invalid case ID');
      const spec = JSON.parse(await git('show', mergeSha + ':e2e/cases/' + id + '.json'));
      if (spec.secrets?.length || (spec.environment && spec.environment !== 'local'))
        throw new Error('Requires separate protected environment for ' + proof);
    }
    const input: MergeTrialInput = {
      key: gateTrialKey, root, base: join(scratch, 'worktrees'), baseTip, mergeSha,
      candidateImage: {
        repository: files.includes(trialDockerfile) ? undefined : repository,
        onCleanup: release => cleanup.push(release), report: line => console.error(line),
      },
      changedFiles: [], boundOnly: true, proofs: cases, proofFiles: [], e2eProofs: cases,
      // Default: no host and a reader that answers none. Configured: the approved aliases and a reader that probes only them.
      remote: {
        ...candidateRemote(hosts, repository),
        ...(lanes === '2' && hosts.length === 1 ? { candidateE2eLanes: 2 as const } : {}),
      }, timeoutMs: gateLimitMs,
      environment: { PATH: '/usr/local/bin:/usr/bin:/bin', HOME: scratch },
    };
    let result: Awaited<ReturnType<typeof trial>>;
    const started = Date.now();
    setupMs = started - gateStarted;
    try {
      result = await trial({ ...input, onTiming: timing.onTiming, onWait: timing.onTiming }).catch((error: unknown) => {
        if (scannerUnavailable(error)) console.error('Candidate gate stopped: build: secret-scan scanner unavailable, the earliest failing prerequisite; the change was not scanned and dependent scenarios did not run');
        throw error;
      });
    } finally { wallMs = Date.now() - started; }
    trialMs = typeof result.durationMs === 'number' && Number.isFinite(result.durationMs) && result.durationMs >= 0 ? result.durationMs : undefined;
    if (result.e2e) e2eCases = cases.map(proof => {
      const entry = result.e2e?.find(item => item.proof === proof);
      if (!entry || entry.missing || entry.deferred || entry.hostFailure || !entry.executed || entry.reusedFrom) return {};
      return { durationMs: entry.durationMs, ...(entry.host ? { host: 'remote' } : {}) };
    });
    const failed = cases.filter(proof => {
      const entry = result.e2e?.find(e => e.proof === proof);
      return !entry || entry.deferred || caseFailed(entry);
    });
    if (result.build !== 'pass' || result.tests.failed.length || failed.length) {
      console.error('Candidate gate failed', ...(result.build === 'pass' ? [] : ['build']), ...result.tests.failed, ...failed);
      // A failed build names its earliest failing prerequisite first; a case with no result never started behind it (GY-6104).
      const blockedBy = result.build === 'pass' ? undefined : prerequisite(result);
      const unrun = blockedBy ? failed.filter(proof => !result.e2e?.some(e => e.proof === proof)).length : 0;
      if (blockedBy) for (const line of buildDiagnostic(result, unrun)) console.error('  ' + line);
      // Private operator diagnostic: each case that did not pass, with its failing step where the trial named one.
      for (const proof of failed) console.error('  ' + caseDiagnostic(proof, result.e2e?.find(e => e.proof === proof), blockedBy));
      return 1;
    }
    console.log('Candidate gate passed', mergeSha, ...cases);
    return 0;
  } finally {
    // Cleanup time is measured whether the trial passed, failed or never reached dispatch; the timing
    // diagnostic is written beside the verdict whenever the gate began its own work, with everything
    // it did not measure left unknown. Candidate image cleanup callbacks run inside the timed cleanup.
    const cleanupAt = Date.now();
    try {
      for (const release of cleanup) await release().catch(() => console.error('Candidate image cleanup failed'));
      await defaultChildRun('git', ['-C', tree, 'worktree', 'remove', '--force', root]).catch(() => {});
      rmSync(scratch, { recursive: true, force: true });
    } finally {
      const ended = Date.now();
      try {
        const report = timingReport({ steps: timing.steps, setupMs: setupMs ?? cleanupAt - gateStarted,
          wallMs, trialMs, e2eCases, cleanupMs: ended - cleanupAt, elapsedMs: ended - gateStarted });
        for (const line of report) console.error(line);
      } catch { /* Private diagnostics must never replace a verdict or the original error. */ }
    }
  }
}
