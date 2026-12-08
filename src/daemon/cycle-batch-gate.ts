// One main gate and scheduled diagnostics beside the cycle, using the merge writer's trial runner and git.
import { schedulesPaused } from '../master/profiles.js';
import { configFile, readConfig, readConfigWithName } from '../model/repository-policy.js';
import { featureMapCaseId } from '../app-feature-check.js';
import { smokeProof } from '../model/proof.js';
import { judgeSmoke } from '../model/smoke-failure.js';
import type { Work } from '../model.js';
import { bootstrapGate, clearGateNote, gateFailedNamingNoTest, gateLimitMs, type DiagnosePort, gateOutcomeReason, gateRecordPath, hostLoadFor, type HostLoad, mergeFilings, mergeFlakes, readGateRecord, runDiagnostics, runGate, writeGateRecord, type CheckFailure, type GatePorts, type GateRecord } from '../batch-gate.js';
import type { FlakeBurstMachine } from '../model/flake-burst.js';
import { mainworksRepository } from '../scenarios.js';
import { releaseNotesPath, releaseNote, appendReleaseNote } from '../release-notes.js';
import { deployRecordPath, readDeployRecord } from '../deploy-watch.js';
import { branchDeployLine, deployLines, readBranchDeploys, readBranchDeployTargets } from '../deploy-commands.js';
import { notCovered, servedPreviewCases } from '../merge-writer/served-previews.js';
import { onboardingCase } from '../onboarding-time.js';
import { baseStillFails, relandItemFor, revertMergeCommit, serveLandings, serveRangeCommits, tipRevertsMerge, trialAndPushRevert, type ServeRevertPorts } from '../merge-writer/serve-revert.js';
import { gateTrialKey as gateKey, trialStartOwner, trialStartWaiting } from '../merge-writer/trial-load.js';
import { caseDetails, caseFailed, caseOutputs, lines, outputLines, recordGateE2eRuns, shardedCatalog, type CatalogRun } from './catalog-shards.js';
import { heavyTrial, oweServeRevertRecord, sharedTurns, trialShareAllowance, type MergeWriterReads } from './cycle-merge-writer.js';
import { criterionProofs, e2eProofsOf, openFlakyItem, type MergeTrialRun } from '../merge-writer/executor.js';
import type { Cycle } from './cycle.js';
import { actionLine } from './run.js';
import { actionDetailMax, message, storeAction, type DaemonState } from './state.js';
import { batchGateFlights as flights, busyTrialSlots } from './trial-slots.js';
import { holdingMergePushes } from './gate-revert-hold.js';
import { fileLoopFault, gateFiledItem, readProjectCapabilities, reportFault } from './control-plane.js';
import { hostCausesClearedAt } from '../dispatch/host-cause.js';
import { hostCausesClearPath } from '../dispatch/cursor.js';
import { repairedProof } from '../model/unproduced-attestation.js';
import { currentEvidence } from '../model/evidence.js';
import { EnvironmentFault, declaredEnvironments, environmentSecretsFile, environmentStatePath, localEnvironment, loopLifecycle, trustedCheckout, type AppEnvironment } from '../app-environments.js';
import { installSecretsDirectory } from '../e2e/steps.js';
import { declarationSlot, heavyJobsDirectory, liveSlots } from '../master/verification-slots.js';
import { existsSync } from 'node:fs';
import { readdir } from 'node:fs/promises';
import { join } from 'node:path';
import { createHash } from 'node:crypto';
import { readOutcome, readTrialRunSpec, trialRunsDirectory, type TrialRunHandle } from '../merge-writer/trial-run.js';
import { runFiles } from '../runner/pi.js';

/** Diagnostics job identity; keep the historic digest for runs without e2e cases, and separate reruns from first runs (GY-5101). */
const trialInput = (proofs: readonly string[], files: readonly string[], e2e: readonly string[], rerun = false) =>
  createHash('sha256').update(JSON.stringify(rerun ? ['rerun', proofs, files, e2e] : e2e.length ? [proofs, files, e2e] : [proofs, files])).digest('hex');

/**
 * GY-5099: whether a run recorded for another verified commit may stand in for this sweep's job.
 * One still going is adopted (GY-3811), and so is one whose recorded verdict passed; one that
 * failed belongs to the commit that ran it, and filed against this one it names a fault this
 * commit never had.
 */
async function replayable(directory: string): Promise<boolean> {
  const outcome = await readOutcome(directory);
  return !outcome || outcome.ok && outcome.run.build !== 'fail' && !outcome.run.e2e?.some(caseFailed) && !outcome.run.tests.failed.length;
}

/** Adopt this diagnostics job for `commit` from the record, then unfinished disk runs oldest first (GY-3811, GY-3974). */
async function adoptDiagnosticsTrial(file: string, root: string, commit: string, job: { proofs: readonly string[]; files: readonly string[]; e2e: readonly string[]; rerun?: boolean },
  adopt: NonNullable<MergeWriterReads['adoptTrialRun']>): Promise<{ handle: TrialRunHandle; commit: string; fromDisk: boolean } | null> {
  const latest = readGateRecord(file), input = trialInput(job.proofs, job.files, job.e2e, job.rerun);
  const recorded = latest?.diagnosticsTrials?.find(run => run.input === input);
  const earlier = recorded && (recorded.commit === commit || await replayable(recorded.directory)) ? recorded : undefined;
  const runsRoot = trialRunsDirectory(root), wanted = JSON.stringify([job.proofs, job.files, job.e2e]);
  const onDisk: { commit: string; directory: string; startedAt: string; fromDisk: boolean }[] = [];
  for (const entry of await readdir(runsRoot).catch(() => [] as string[])) {
    const directory = join(runsRoot, entry);
    if (directory === latest?.inFlight?.run?.directory || directory === earlier?.directory || existsSync(runFiles(directory).exit)) continue;
    const spec = await readTrialRunSpec(directory);
    if (spec?.key === gateKey && JSON.stringify([spec.proofs, spec.changedFiles, spec.e2eProofs]) === wanted) onDisk.push({ commit: spec.head, directory, startedAt: spec.startedAt, fromDisk: true });
  }
  onDisk.sort((a, b) => a.startedAt.localeCompare(b.startedAt));
  for (const { commit, directory, fromDisk } of [...earlier ? [{ ...earlier, fromDisk: false }] : [], ...onDisk]) {
    const handle = await adopt({ key: gateKey, head: commit, mergeSha: commit, directory });
    if (handle) return { handle, commit, fromDisk };
  }
  return null;
}

/** Standing fetch refusal: retry with backoff and distinguish remote authorization from host SSH faults. */
export const fetchRefusalKey = 'fetch-refusal';
/** How long the loop waits before refetching after the refusal's `attempts`-th failure: one minute doubling, capped at fifteen. */
export const fetchRetryBackoffMs = (attempts: number) => Math.min(60_000 * 2 ** Math.max(0, attempts - 1), 15 * 60_000);
/** git's generic trailer for every refused remote read; the remote's own words come above it. */
const genericFetchFailure = /^fatal: (?:Could not read from remote repository|could not read from remote repository)/;
/** The remote's refusal, as one line quoting it: the first non-generic line of git's stderr, else the error's own words. */
export function fetchRefusalLine(repository: string, baseBranch: string, error: unknown): string {
  const failed = error as { stderr?: unknown };
  const quoted = `${typeof failed?.stderr === 'string' ? failed.stderr : ''}\n${message(error)}`.split('\n')
    .map(line => line.trim()).filter(line => line && !genericFetchFailure.test(line));
  const refusal = (quoted[0] ?? message(error).split('\n')[0] ?? 'the fetch failed').slice(0, 300);
  // GY-3470: ssh refusing one of its own configuration files never reached the remote — a host fault, not the owner's authorization.
  const sshConfig = /Bad owner or permissions on (\S+)/.exec(refusal);
  if (sshConfig) return `The fetch of ${baseBranch} for ${repository} never reached the remote: ssh refuses its configuration file ${sshConfig[1]} ("${refusal}"). This is the host's SSH configuration, not the repository's authorization: make that file owned by root or by the loop's user and writable only by its owner, and the loop retries with backoff until then.`.slice(0, actionDetailMax);
  // GY-3464: only GitHub's SAML SSO refusal earns the authorisation advice; any other failure is reported in its own words.
  if (!/SAML SSO/i.test(refusal)) return `The fetch of ${baseBranch} for ${repository} fails: "${refusal}". Fix what it names, and the loop retries with backoff until then.`.slice(0, actionDetailMax);
  return `The remote refuses the fetch of ${baseBranch} for ${repository}: "${refusal}". The owner must authorise the merge writer's access — authorise the SSH key for the SAML organization on GitHub (Settings → SSH and GPG keys → Configure SSO → Authorize), or reinstall with --push-auth gh so the merge writer fetches over https with the gh login — and the loop retries with backoff until then.`.slice(0, actionDetailMax);
}

/** Run checks under the gate deadline, retaining failing case details and output (GY-3142, GY-3265). */
async function trialFailures(reads: MergeWriterReads, commit: string, checks: readonly string[], files: readonly string[], timeoutMs: number, trusted: () => string | null = () => null, skipFaults = false, signal?: AbortSignal, onStep?: (step: string) => void, localOnly = false, rerun = false, machines?: () => readonly FlakeBurstMachine[]): Promise<{ failed: string[]; passed: string[]; details: Record<string, string>; outputs: Record<string, string[]>; assertions: Record<string, string>; flaked: string[]; loads: Record<string, HostLoad> }> {
  const cases = checks.filter(check => check.startsWith('e2e:'));
  const tests = checks.includes('affected') ? files : checks.filter(check => check.startsWith('test:')).map(check => check.slice(5));
  const environments = await gateEnvironments(reads, commit, cases, trusted());
  const runCases = cases.filter(proof => !(proof in environments.unknown) && !environments.untrusted.includes(proof));
  const trial = (origins: Record<string, string>, skipped: readonly string[]) => {
    const proofs = runCases.filter(proof => !skipped.includes(proof));
    // GY-5144: an e2e-only gate trial (such as an e2e-catalog local lane or an e2e rerun) has no test checks to run, so skip selection instead of overwriting its phase/step with "selection".
    const e2eOnly = cases.length > 0 && !checks.includes('affected') && tests.length === 0;
    return reads.trial(commit, tests, { key: gateKey, type: 'chore', criteria: proofs.length ? [{ id: 'AC-1', text: 'The batch gate cases pass', proofs }] as Work['criteria'] : [], ...(Object.keys(origins).length ? { environments: origins } : {}), ...(localOnly ? { localOnly: true } : {}), ...(rerun ? { rerun: true } : {}), ...(e2eOnly ? { boundOnly: true } : {}) }, trusted() ?? undefined, onStep, undefined, undefined, undefined, signal, timeoutMs);
  };
  // GY-3296: an environment wait or fault throws for the gate, which retries; the diagnostics (`skipFaults`)
  // leave that environment's cases out and run the rest, so an outage never reruns the whole suite.
  const run = await inNamedEnvironments(environments, commit, skipFaults, trial);
  await recordGateE2eRuns(reads, commit, run.e2e);
  const failed = [...Object.keys(environments.unknown), ...(run.build === 'fail' ? ['build'] : []), ...(run.e2e ?? []).filter(caseFailed).map(entry => entry.proof), ...run.tests.failed.map(file => `test:${file}`)];
  // GY-3305: a failing test check keeps its own identity in the record's detail — the browser
  // suite's failing spec, test and error from the trial's verdict — and one whose run named no
  // failing test says so explicitly: teardown warnings can neither crowd it out of the tail nor
  // pass for a diagnosis that was never made.
  const testDetail = run.failingCase ?? (run.tests.failed.length ? 'the run named no failing test or error: nothing in its output establishes a cause' : null);
  const details = Object.fromEntries([
    ...Object.entries(environments.unknown),
    ...(run.build === 'fail' && run.failingCase ? [['build', run.failingCase]] : []),
    ...Object.entries(caseDetails(run.e2e ?? [])),
    ...(testDetail ? run.tests.failed.slice(0, 1).map(file => [`test:${file}`, testDetail]) : []),
  ]);
  const logTail = (run.logTail ?? '').split('\n').filter(line => line.trim()).slice(-outputLines);
  const outputs = { ...caseOutputs(run.e2e ?? []), ...Object.fromEntries(failed.filter(check => !check.startsWith('e2e:') && logTail.length).map(check => [check, logTail])) };
  const matchingFailed = failed.filter(check => checks.includes(check) || (check.startsWith('test:') && checks.includes('affected')));
  const currentMachines = machines?.(), caseHosts = new Map((run.e2e ?? []).map(entry => [entry.proof, entry.host]));
  const loads = Object.fromEntries(matchingFailed.map(check => [check, hostLoadFor(check.startsWith('e2e:') ? caseHosts.get(check) : undefined, currentMachines)]));
  // GY-5289: the cases and test files this run executed and passed; a crashed test group names none.
  const passed = [...(run.build === 'pass' && checks.includes('build') ? ['build'] : []), ...(run.e2e ?? []).filter(entry => !caseFailed(entry)).map(entry => entry.proof),
    ...(run.groups ?? []).filter(group => group.status === 0 || (group.failed.length && !group.signal)).flatMap(group => group.files).filter(file => !run.tests.failed.includes(file)).map(file => `test:${file}`)];
  return { failed: matchingFailed, passed: passed.filter(check => !failed.includes(check)), details, outputs,
    assertions: run.assertions ?? {}, flaked: run.flaked?.files ?? [], loads };
}

/** Resolve named environments at the trusted base; undeclared cases fail, newly declared cases wait (GY-3296). */
async function gateEnvironments(reads: MergeWriterReads, commit: string, cases: readonly string[], base: string | null) {
  const none = { named: new Map<string, string[]>(), unknown: {} as Record<string, string>, untrusted: [] as string[], definitions: {} as Record<string, AppEnvironment>, cwd: null as string | null, lifecycle: null as ReturnType<typeof loopLifecycle> | null };
  const git = reads.git, gate = reads.gate;
  if (!git || !gate || !cases.length) return none;
  // One grep names the few case files that declare any environment; only those are read.
  const declaring = lines(await git(['grep', '-l', '"environment"', commit, '--', 'e2e/cases/']).catch(() => ''))
    .map(line => line.slice(line.indexOf(':') + 1)).filter(path => cases.includes(`e2e:${path.slice('e2e/cases/'.length, -'.json'.length)}`));
  const wanted = new Map<string, string[]>();
  for (const path of declaring) {
    let name = localEnvironment;
    try { name = JSON.parse(await git(['show', `${commit}:${path}`])).environment ?? localEnvironment; } catch { /* the trial names a case that does not parse */ }
    if (name !== localEnvironment) wanted.set(name, [...wanted.get(name) ?? [], `e2e:${path.slice('e2e/cases/'.length, -'.json'.length)}`]);
  }
  if (!wanted.size) return none;
  const show = (at: string) => readConfigWithName(file => git(['show', `${at}:${file}`])).catch(() => null);
  const baseShown = base ? await show(base) : null;
  const commitShown = await show(commit);
  const declarationFile = commitShown?.file ?? baseShown?.file ?? configFile;
  const definitions = baseShown ? declaredEnvironments(baseShown.value) : {};
  const atCommit = declaredEnvironments(commitShown?.value ?? null);
  const result = { ...none, named: new Map<string, string[]>(), definitions };
  for (const [name, proofs] of wanted) {
    if (definitions[name]) result.named.set(name, proofs);
    else if (atCommit[name]) result.untrusted.push(...proofs);
    else for (const proof of proofs) result.unknown[proof] = `case ${proof.slice(4)} names environment "${name}", which ${declarationFile} e2e.environments does not declare: declare it with up and down commands, or remove "environment" to run on local`;
  }
  if (result.named.size) {
    result.cwd = await trustedCheckout(git, gate.root, base!);
    result.lifecycle = gate.environments ?? loopLifecycle(environmentStatePath(gate.root), () => join(installSecretsDirectory(gate.root), environmentSecretsFile));
  }
  return result;
}

/**
 * GY-3296: each named environment `gateEnvironments` resolved for `commit` is provisioned around
 * `trial`, the next inside the one before, each handing its URL to its own cases (`origins`, by case
 * id) and torn down after. An environment wait or fault throws; with `skipFaults` (the diagnostics)
 * that environment's cases are left out instead (`skipped`) and the rest run.
 */
async function inNamedEnvironments(environments: Awaited<ReturnType<typeof gateEnvironments>>, commit: string, skipFaults: boolean,
  trial: (origins: Record<string, string>, skipped: readonly string[]) => Promise<MergeTrialRun>): Promise<MergeTrialRun> {
  const named = [...environments.named];
  const nest = async (index: number, origins: Record<string, string>, skipped: readonly string[]): Promise<MergeTrialRun> => {
    if (index === named.length) return trial(origins, skipped);
    const [name, proofs] = named[index]!;
    try {
      return await environments.lifecycle!.use(name, environments.definitions[name]!, commit, environments.cwd!,
        url => nest(index + 1, { ...origins, ...Object.fromEntries(proofs.map(proof => [proof.slice(4), url])) }, skipped),
        run => !(run.e2e ?? []).some(entry => proofs.includes(entry.proof) && (entry.failed > 0 || entry.executed === 0)));
    } catch (error) {
      if (!skipFaults || !(error instanceof EnvironmentFault) || error.environment !== name) throw error;
      return nest(index + 1, origins, [...skipped, ...proofs]);
    }
  };
  return nest(0, {}, []);
}

/** Attest outstanding repair proofs once per candidate head, only after a verified outcome (GY-3443). */
async function recordRepaired(record: GateRecord, work: readonly Work[], attest: NonNullable<MergeWriterReads['attest']>, now: number, note: (key: string, state: 'done' | 'failed', detail: string) => void) {
  const last = record.lastOutcome;
  if (last?.outcome !== 'verified' || !last.tip) return;
  const owing = work.filter(item => item.stage !== 'done' && item.candidate && item.criteria?.some(criterion => criterion.proofs.includes(repairedProof))
    && !currentEvidence(item, repairedProof, new Date(now)));
  for (const item of owing) {
    const head = item.candidate!.sha;
    try {
      await attest(item, repairedProof, `The batch gate verified ${last.tip} at ${last.finishedAt}`, `batch-gate-repaired:${item.id}:${head}:${item.policyRevision}:${last.tip}`);
      note(`batch-gate-repaired:${item.key}`, 'done', `Recorded ${repairedProof} on ${item.key} head ${head.slice(0, 12)}: the batch gate verified ${last.tip.slice(0, 12)}`);
    } catch (error) { note(`batch-gate-repaired:${item.key}`, 'failed', `Could not record ${repairedProof} on ${item.key}: ${message(error)}`); }
  }
}

/** `entries`' merges reverted one after another onto `tip`: the last revert commit, or the first revert that does not apply and where. */
async function revertOnto<T extends { sha: string; before: string; subject: string }>(git: NonNullable<MergeWriterReads['git']>, tip: string, entries: readonly T[]): Promise<{ sha: string } | { entry: T; at: string; conflict: string[] }> {
  let current = tip;
  for (const entry of entries) {
    const revert = await revertMergeCommit(git, { mergeSha: entry.sha, before: entry.before, baseTip: current, subject: entry.subject });
    if ('conflict' in revert) return { entry, at: current, conflict: revert.conflict };
    current = revert.revertSha;
  }
  return { sha: current };
}

/** The cycle the gate step runs under, as the control plane's fault reporter reads it (GY-5085); a hand-built cycle without a config has no upstream rule and files host causes into its own install. */
type GateCycle = Pick<Cycle, 'state' | 'effects' | 'snapshot' | 'now' | 'log'> & Partial<Pick<Cycle, 'config'>>;

/** The gate's ports over the merge writer's reads; `state` is the loop's, which holds its merge pushes during a revert and keeps a revert record the control plane did not take; `cycle` is the one the step runs under. */
export function batchGatePorts(reads: MergeWriterReads & { git: NonNullable<MergeWriterReads['git']> }, work: readonly Work[], trusted: () => string | null = () => null, state?: DaemonState, cycle?: GateCycle): GatePorts & { diagnose: DiagnosePort } {
  const git = reads.git;
  // GY-3973: the work a run holds predates its own filings, so an item these ports filed is open to them until a later cycle's work says otherwise.
  const filed = new Set<string>();
  const anotherRepository = reads.gate?.repository.toLowerCase() !== mainworksRepository;
  const file = async ({ refile, host, ...input }: Parameters<GatePorts['file']>[0]) => {
    // GY-5085: a host cause on another repository's install is Mainworks's to hear of, never that repository's work. It goes through the
    // reporter the control plane's own faults use (GY-3233): filed once to the upstream install, else one standing attention line. The
    // reporter's row decides when a refused filing is asked again, so the gate's record never dedups it (faultDedup below).
    if (host && cycle?.config && anotherRepository) {
      await reportFault({ state: cycle.state, effects: cycle.effects, log: cycle.log, snapshot: cycle.snapshot, config: cycle.config, clock: cycle.now() },
        gateFiledItem(input, reads.baseBranch, mainworksRepository), `${host.found} Fix: ${host.fix}`);
      return { item: null };
    }
    const ref = trusted() ?? `refs/remotes/origin/${reads.baseBranch}`;
    const capabilities = await readProjectCapabilities(git, ref).catch(() => undefined);
    const result = await fileLoopFault(
      { work, now: reads.now(), createWork: reads.createWork, note: reads.note },
      gateFiledItem(input, reads.baseBranch, reads.gate?.repository ?? '', capabilities),
      input.description,
      // A recurrence after a done item goes under a key naming that item: the store holds the bare key for it.
      refile ? `${input.key}:${refile}` : input.key,
      !!refile,
    );
    if (result.action === 'filed' && result.item) filed.add(result.item);
    return { item: result.action === 'unwired' ? null : result.item };
  };
  const seen = { assertions: {} as Record<string, string>, flaked: new Set<string>(), steps: {} as Record<string, string | null>, failures: {} as Record<string, CheckFailure>, loads: {} as Record<string, HostLoad> };
  const machines = () => reads.machines?.() ?? state?.hosts ?? [];
  const catalog = async (commit: string) => {
    // GY-3336: a repository with no e2e/cases directory — a fresh install of a repository Mainworks
    // has never gated — answers an empty catalog, not a failing gate: `ls-tree COMMIT:e2e/cases`
    // errors "Not a valid object name" on a path the commit does not hold.
    let ids: string[];
    try { ids = lines(await git(['ls-tree', '--name-only', `${commit}:e2e/cases`])).filter(name => name.endsWith('.json')).map(name => name.slice(0, -5)); }
    catch { return []; }
    if (!ids.length) return [];
    // GY-4519: gate runs never read the install's secrets, so cases declaring a non-empty secrets
    // list cannot pass here and run in release / post-deploy runs instead.
    const candidates = lines(await git(['grep', '-l', '"secrets"', commit, '--', 'e2e/cases/']).catch(() => ''))
      .map(line => line.slice(line.indexOf(':') + 1))
      .filter(path => path.startsWith('e2e/cases/') && path.endsWith('.json') && !path.slice('e2e/cases/'.length).includes('/'));
    const withheld = new Set<string>();
    for (const path of candidates) {
      try {
        const parsed = JSON.parse(await git(['show', `${commit}:${path}`]));
        if (Array.isArray(parsed?.secrets) && parsed.secrets.length > 0) withheld.add(path.slice('e2e/cases/'.length, -'.json'.length));
      } catch { /* a case that does not parse stays in the catalog so the gate reports it */ }
    }
    return withheld.size ? ids.filter(id => !withheld.has(id)) : ids;
  };
  // git grep exits 1 when no file has a non-blank line.
  const countNonBlankLines = (commit: string, directory: string) => git(['grep', '-I', '-c', '[^[:space:]]', commit, '--', directory]).then(
    out => lines(out).reduce((total, line) => total + (Number(line.slice(line.lastIndexOf(':') + 1)) || 0), 0),
    error => { if ((error as { status?: unknown })?.status === 1) return 0; throw error; });
  // GY-3199: only the install gating Mainworks itself publishes refs/graphyard/verified; GY-5364: any repository with delivery.integrationBranch fast-forwards its base branch on every verified commit.
  const pushVerified = reads.gate?.repository.toLowerCase() === mainworksRepository && reads.pushVerified ? reads.pushVerified : null;
  const fastForwardBase = reads.fastForwardBase ?? null;
  const publish = fastForwardBase || pushVerified
    ? async (commit: string) => {
        if (fastForwardBase) await fastForwardBase(commit);
        if (pushVerified) await pushVerified(commit);
      }
    : undefined;
  return {
    now: reads.now,
    fetch: reads.fetch,
    ...(publish ? { publish } : {}),
    codeSize: async commit => {
      const source = await countNonBlankLines(commit, 'src');
      const tests = await countNonBlankLines(commit, 'tests');
      return source === 0 && tests === 0 ? null : { source, tests };
    },
    landings: async (from, to) => serveLandings(await serveRangeCommits(git, from, to), work),
    files: async (from, to) => lines(await git(['diff', '--name-only', from, to])),
    catalog,
    core: async commit => {
      try {
        const config = JSON.parse(await readConfig(file => git(['show', `${commit}:${file}`])));
        return [...new Set([...(config.e2e?.serve || config.featureMap ? [featureMapCaseId] : []), ...(config.gate?.core ?? [])])];
      } catch { return []; }
    },
    seen,
    run: async (commit, checks, files, timeoutMs, signal, onStep, rerun) => {
      const ran = await trialFailures(reads, commit, checks, files, timeoutMs, trusted, !!rerun, signal, onStep, false, !!rerun, machines);
      Object.assign(seen.assertions, ran.assertions);
      Object.assign(seen.loads, ran.loads);
      for (const file of ran.flaked) seen.flaked.add(file); for (const check of checks) if (check.startsWith('e2e:')) seen.steps[`${commit} ${check}`] = ran.details[check] ?? null; // GY-4900: each e2e check's failing step at its commit, so the gate tells a smoke step already failing on the verified commit from one the batch introduced
      for (const check of ran.failed) seen.failures[`${commit} ${check}`] = { detail: ran.details[check] ?? null, output: ran.outputs[check] ?? [] };
      return ran.failed;
    },
    without: async (commit, reverted) => {
      const applied = await revertOnto(git, commit, reverted);
      return 'sha' in applied ? applied.sha : null;
    },
    // GY-4020: from main as it stands to the leased push, the merge writer's pushes on `state` wait for the revert.
    // GY-5046: before and while the trial runs, yield when main already reverts the culprit — no second push or re-land.
    revert: (landing, gated, check, prior = [], onStep, knownRed) => holdingMergePushes(state, landing.item.key, reads.now, async () => {
      const checkLanded = async (at: string): Promise<{ alreadyRevertedAt: string } | null> =>
        (await tipRevertsMerge(git, at, landing.sha)) ? { alreadyRevertedAt: at } : null;
      const yieldIfLanded = async () => checkLanded((await reads.fetch()).toLowerCase());
      // Merges may have landed while the gate ran: the revert goes onto main as it stands now.
      const tip = (await reads.fetch()).toLowerCase();
      const landed = await checkLanded(tip);
      if (landed) return landed;
      const all = [...prior, landing], applied = await revertOnto(git, tip, all);
      if (!('sha' in applied)) return { held: `the revert of ${applied.entry.item.key}'s merge ${applied.entry.sha.slice(0, 12)} does not apply cleanly on ${applied.at.slice(0, 12)}: ${applied.conflict.slice(0, 20).join(', ')}` };
      const current = applied.sha;
      // GY-5283: the revert's trial runs the build and the failing check alone, never the revert diff's test selection (on 12-07 one such trial
      // ran over 1 h 40 min holding every merge push); the next batch run verifies the reverted tip in full. A revert that removed what the
      // check tests — a case or test file the culprit added (GY-3409) — trials the build alone, so it never fails as missing. A `test:` check
      // naming no file is a run that failed without naming its file: nothing narrows to it, so its revert keeps the diff's own checks.
      const caseId = check.startsWith('e2e:') ? check.slice(4) : null, testFile = check.startsWith('test:') ? check.slice(5) : null;
      const holds = (at: string, path: string) => git(['cat-file', '-e', `${at}:${path}`]).then(() => true, () => false);
      const trialCheck = caseId ? caseId === featureMapCaseId || (await catalog(current)).includes(caseId) ? check : 'build'
        : !testFile || (await holds(current, testFile)) ? check : (await holds(landing.sha, testFile)) ? 'build' : undefined;
      const stop = new AbortController(), watchMs = reads.revertWatchMs ?? 20_000;
      let yielded: { alreadyRevertedAt: string } | null = null;
      const watch = (async () => {
        while (!stop.signal.aborted) {
          await new Promise<void>(resolve => {
            const t = setTimeout(resolve, watchMs);
            t.unref?.();
            stop.signal.addEventListener('abort', () => { clearTimeout(t); resolve(); }, { once: true });
          });
          if (stop.signal.aborted) return;
          try {
            yielded = await yieldIfLanded();
            if (yielded) { stop.abort(); return; }
          } catch {
            // Transient fetch failure: keep watching on the next loop cycle.
          }
        }
      })();
      let pushed: Awaited<ReturnType<typeof trialAndPushRevert>>;
      // GY-5283: the trial runs the check itself, so it judges the reverted tip as the gate judged the batch (GY-4900): smoke failing there only at the
      // step the verified commit already fails is that known red — the one the batch was excused — not a break the revert missed.
      let trialled: MergeTrialRun | null = null;
      const atKnownStep = (entry: string) => entry === smokeProof
        && judgeSmoke(seen.steps?.[`${trusted()} ${smokeProof}`] ?? null, trialled?.e2e?.find(proof => proof.proof === entry)?.failingStep).known;
      const reportKnownRed = knownRed && (async (failing: readonly string[], output: string) => knownRed(failing.filter(entry => entry !== trialCheck || atKnownStep(entry)), output));
      try {
        // A case of the check that names a declared environment runs against one the gate provisions around the trial, as in its own runs (GY-3296).
        const trial: ServeRevertPorts['trial'] = async (sha, changed, item, options) => {
          const signal = options?.signal ? AbortSignal.any([options.signal, stop.signal]) : stop.signal;
          const environments = await gateEnvironments(reads, sha, e2eProofsOf(item), trusted());
          trialled = await inNamedEnvironments(environments, sha, false, origins =>
            reads.trial(sha, changed, Object.keys(origins).length ? { ...item, environments: origins } : item, undefined, options?.onStep, undefined, undefined, undefined, signal));
          return trialled;
        };
        pushed = await trialAndPushRevert({
          trial,
          push: async (sha, baseTip) => {
            yielded = (await yieldIfLanded().catch(() => null)) ?? yielded;
            if (yielded || stop.signal.aborted) return 'rejected';
            // Stop watching before our own push so a tip check never races with or misreads our own revert.
            stop.abort();
            return reads.push(sha, baseTip);
          },
        }, { revertSha: current, baseTip: tip, culpritKey: landing.item.key, mergeSha: landing.sha, onStep, startMs: reads.revertStartMs,
          ...(trialCheck ? { check: trialCheck } : { files: lines(await git(['diff', '--name-only', tip, current])) }),
          ...(reportKnownRed ? { knownRed: reportKnownRed } : {}) });
      } catch (error) {
        stop.abort();
        await watch.catch(() => undefined);
        if (yielded) return yielded;
        throw error;
      } finally {
        stop.abort();
        await watch.catch(() => undefined);
      }
      // Yield only when main already held the revert before this push (trial aborted or leased push refused).
      if (yielded && ('held' in pushed || 'retry' in pushed)) return yielded;
      if ('held' in pushed) return { held: pushed.held };
      if ('retry' in pushed) return { retry: pushed.retry, ...(pushed.retry === baseStillFails ? { revertSha: current } : {}) };
      // GY-4068: the control plane judges a revert record against its checkout's refs/remotes/origin/<base>, which a push to an
      // explicit URL leaves where it was: main is fetched first, as a merge is before it is reconciled. A fetch that fails here
      // costs only the record below: the push already stands, and a refused record is owed to the loop.
      await reads.fetch().catch(() => null);
      const failingCase = check.startsWith('e2e:') ? check.slice(4) : null, failingReason = `the batch gate's check ${check} failed`;
      for (const entry of all) {
        const reland = relandItemFor(entry.item, { serve: gated, failingCase: failingCase ?? check, failingStep: null, failingReason, mergeSha: entry.sha, baseBranch: reads.baseBranch });
        // A build or test failure names no case: the re-land carries the original criteria alone.
        const filed = (await reads.createWork?.(failingCase ? reland : { ...reland, criteria: entry.item.criteria.map(({ id, text, proofs }) => ({ id, text, proofs: [...proofs] })) }, `gate-reland:${entry.sha}`).catch(() => null))?.key ?? null;
        // GY-4068: the revert goes on the reverted item's ledger as a loop serve revert's does (settleServeRevertFlight), so the flow numbers count it.
        const receipt = { serve: gated, mergeSha: entry.sha, revertSha: current, reland: filed, failingCase: failingCase ?? check, failingStep: null, failingReason, at: new Date(reads.now()).toISOString() };
        // The push already stands, so the run goes on whatever the control plane answers; a record it does not take is owed to the loop, which writes it again.
        await reads.record(entry.item, { kind: 'serve-revert', outcome: 'reverted', reason: null, ...receipt }).catch(() => oweServeRevertRecord(state, { culprit: entry.item.key, ...receipt }));
      }
      // The check itself is no known red to report: the batch's break was the gate's verdict, and this revert answered it.
      const reported = 'knownRed' in pushed ? pushed.knownRed?.filter(entry => entry !== trialCheck) : undefined;
      return { revertSha: current, ...(reported?.length ? { knownRed: reported } : {}) };
    }),
    file,
    // GY-5085: a host cause sent upstream, or raised as a line, is reported on each run that hits it: the reporter's standing row keeps it to one.
    faultDedup: key => work.some(item => item.faultKey === key) || (!!cycle?.config && anotherRepository && key.startsWith('host-cause:')),
    // GY-3973: an item the cycle's work lists is open until it is done; a closed one is not listed at all.
    open: item => filed.has(item) || work.some(entry => entry.key === item && entry.stage !== 'done'),
    flaky: check => openFlakyItem(work, check)?.key ?? null,
    machines,
    // The full suite (a package.json change selects every test) — or, for a post-verify sweep, the tests the change since `since` affects — and the whole catalog, each its own trial so the catalog's time is its own; then, daily, the preview cases in a repository that holds them.
    diagnose: async (commit, since) => {
      // GY-3779: a trial that crashes or times out is that check's failure, not the run's end: the
      // catalog and onboarding still run and the day's run is recorded.
      const survive = (check: string, run: Promise<CatalogRun>): Promise<CatalogRun> =>
        run.catch((error: unknown) => ({ failed: [check], details: { [check]: message(error) } as Record<string, string>, outputs: {} as Record<string, string[]> }));
      const suite = await survive(since ? 'affected-tests' : 'full-suite', trialFailures(reads, commit, ['build', 'affected'], since ? lines(await git(['diff', '--name-only', since, commit])) : ['package.json'], gateLimitMs, trusted, false, undefined, undefined, false, false, machines));
      const held = await catalog(commit), cases = held.map(id => `e2e:${id}`), started = reads.now();
      // GY-3874: the whole catalog, sharded across the ready test machines and this one, within the 45-minute limit.
      const { failed, passed = [], details, outputs, loads, shards } = cases.length ? await shardedCatalog(reads, commit, cases, started + gateLimitMs,
        group => survive('e2e-catalog', trialFailures(reads, commit, group, [], gateLimitMs, trusted, true, undefined, undefined, true, false, machines)), machines) : { failed: [], passed: [], details: {}, outputs: {}, loads: {}, shards: [] }, catalogMs = reads.now() - started;
      const previews = reads.gate?.previews;
      const previewCases = since || !servedPreviewCases.some(id => held.includes(id)) ? []
        : previews ? await previews(commit) : notCovered(commit, new Date(reads.now()).toISOString(), 'this loop runs no served preview cases');
      // GY-3747: a repository holding the onboarding case times a fresh repository to its first merge.
      const onboarding = !since && held.includes(onboardingCase) ? await reads.gate?.onboarding?.(commit) : undefined;
      // GY-3305: the suite trial's details ride with the catalog's — a failing test check (the browser
      // suite among them) keeps its identity whichever trial named it.
      return { failed: [...new Set([...suite.failed, ...failed])], passed: [...suite.passed ?? [], ...passed], catalogMs, shards, previewCases, ...(onboarding ? { onboarding } : {}), details: { ...suite.details, ...details }, outputs: { ...suite.outputs, ...outputs }, loads: { ...suite.loads, ...loads } };
    },
  };
}

/** Every background flight releases its slot even if recording its failure throws. */
async function settleFlight(job: () => Promise<void>, failed: (error: unknown) => void | Promise<void>, settled: () => void) {
  try { await job(); }
  catch (error) { await failed(error); }
  finally { settled(); }
}

const stopped = new WeakSet<object>(), gateRuns = new WeakMap<object, AbortController>(), verifiedPushes = new WeakMap<object, Promise<void>>(), tagPushes = new WeakMap<object, Promise<void>>(), deploys = new WeakMap<object, Promise<void>>(), branchDeployFlights = new WeakMap<object, Set<string>>();
/** GY-4802: how long batchGateStep waits on a verified-ref catch-up push before letting it finish beside the cycle. */
export const verifiedPushWaitMs = 10_000;
/** GY-3450: when the gate flight began and whether one of its checks has started (holds its host heavy-job slot). */
const gateStarts = new WeakMap<object, { since: number; started: boolean }>();
/** GY-3450: a gate in flight this long with no check started raises the stall alarm, naming the slot holders. */
export const gateStartStallMs = 5 * 60_000;
export const gateStallKey = 'batch-gate:stalled';
/** Who holds the host's heavy-job slots, as the alarm names them. */
const slotHolders = async () => (await liveSlots(heavyJobsDirectory())).filter(entry => entry.slot < declarationSlot)
  .map(entry => entry.owner ? `${entry.owner.label}${entry.owner.project ? ` (${entry.owner.project})` : ''} [pid ${entry.owner.pid}]` : `slot-${entry.slot}`).join('; ') || 'nothing';

/** Journal background flight outcomes here; the cycle has already logged its own actions. */
function standingLine(cycle: Pick<Cycle, 'state' | 'now' | 'log'>, key: string, kind: 'attention' | 'merge', state: 'done' | 'failed', detail: string, attempts = 1) {
  const entry = storeAction(cycle.state, key, { kind, work: null, principal: null, state, detail, attempts, epoch: null, cycle: cycle.state.cycle, at: new Date(cycle.now()).toISOString() });
  cycle.log(actionLine(cycle.state.cycle, entry));
}

/** GY-3450: raise the stall alarm while the gate in flight has started no check for five minutes; clear it otherwise. */
async function gateStartAlarm(cycle: Pick<Cycle, 'state' | 'effects' | 'now' | 'log'>, file: string) {
  const watch = gateStarts.get(cycle.state), standing = cycle.state.actions[gateStallKey];
  if (watch && !watch.started && cycle.now() - watch.since >= gateStartStallMs) {
    if (standing?.state === 'failed') return;
    const tip = readGateRecord(file)?.inFlight?.tip;
    standingLine(cycle, gateStallKey, 'attention', 'failed', `The batch gate${tip ? ` on ${tip.slice(0, 12)}` : ''} has started no check in ${Math.round((cycle.now() - watch.since) / 60_000)} minutes; the host heavy-job slots are held by ${await slotHolders()}`.slice(0, actionDetailMax));
    await cycle.effects.persist?.(cycle.state);
  } else if (standing) {
    delete cycle.state.actions[gateStallKey];
    await cycle.effects.persist?.(cycle.state);
  }
}
/** Stop gate checks and free their slots; leave detached runs and checkpoints for adoption (GY-3161, GY-3449). */
export const noteBatchGateStopping = (state: object) => { stopped.add(state); gateRuns.get(state)?.abort(); };

/** Serialize read-modify-write per file so checkpoints and diagnostics cannot erase each other. */
const recordWrites = new Map<string, Promise<unknown>>();
function mergeGateRecord(file: string, merge: (latest: GateRecord | null) => GateRecord): Promise<void> {
  const chained = (recordWrites.get(file) ?? Promise.resolve()).then(() => writeGateRecord(file, merge(readGateRecord(file))));
  recordWrites.set(file, chained.catch(() => undefined));
  return chained;
}

/** What a gate's write keeps of the diagnostics' own fields (GY-3147, GY-3193): they recorded them meanwhile. */
const diagnosticFields = (latest: GateRecord | null, current: GateRecord) => {
  const merged = mergeFilings(latest, current, 'gate'), flakes = mergeFlakes(latest?.flakes, current.flakes);
  const published = current.published ?? (latest?.verified === current.verified ? latest?.published : undefined);
  if (published && published === current.verified) clearGateNote(merged, 'verified-ref');
  return { releaseTagged: latest?.releaseTagged ?? current.releaseTagged, catalogMs: latest?.catalogMs ?? current.catalogMs, diagnosticsAt: latest?.diagnosticsAt ?? current.diagnosticsAt, swept: latest?.swept ?? current.swept, diagnosticsRun: latest?.diagnosticsRun ?? current.diagnosticsRun, diagnosticsTrials: latest?.diagnosticsTrials, diagnosticFailures: latest?.diagnosticFailures ?? current.diagnosticFailures, journeysRed: latest?.journeysRed ?? current.journeysRed, previewCases: latest?.previewCases ?? current.previewCases, onboarding: latest?.onboarding ?? current.onboarding, deploy: latest?.deploy ?? current.deploy, ...(published !== undefined ? { published } : {}), ...(flakes ? { flakes } : {}), ...merged };
};

/** The commit served at rollout, which becomes the first verified commit: the deploy record's when it names this repository, else main's tip. */
async function rolloutCommit(root: string, repository: string, reads: MergeWriterReads) {
  const deployed = readDeployRecord(deployRecordPath(root));
  return deployed?.tip && deployed.repository?.toLowerCase() === repository.toLowerCase() ? deployed.tip : (await reads.fetch()).toLowerCase();
}

/** Start one gate and scheduled diagnostics beside the cycle; neither blocks merges. `config` is the cycle's; a hand-built cycle without one gates with smoke on. */
export async function batchGateStep(cycle: Pick<Cycle, 'state' | 'effects' | 'snapshot' | 'now' | 'log'> & Partial<Pick<Cycle, 'config'>>) {
  // GY-5085: the Lead's `host-causes clear` drops the host-cause lines the gate's fault reporter stands (its failed rows), so a run that hits
  // the cause again raises or files one anew; a filed one is not asked again, the upstream already holds its item.
  const clearedAt = cycle.config ? hostCausesClearedAt(hostCausesClearPath(cycle.config)) : null;
  if (clearedAt !== null) for (const [key, action] of Object.entries(cycle.state.actions)) if (key.startsWith('host-cause:') && action.state === 'failed' && clearedAt >= Date.parse(action.at)) delete cycle.state.actions[key];
  const rawReads = cycle.effects.mergeWriter, gate = rawReads?.gate;
  // GY-3450: a drain never stops the gate — it is the deploy path; the diagnostics wait it out (GY-3304).
  if (!rawReads?.git || !gate) return null;
  // GY-4378: serialize the gate's fetch, revert push and verified-ref push with the merge writer's
  // ref turns on the same checkout so concurrent git operations never collide on refs/remotes/origin/*.lock.
  const reads = sharedTurns(cycle.state, rawReads, { holdForGate: false });
  const file = gateRecordPath(gate.root);
  const git = rawReads.git;
  // GY-3336: while the fetch-refusal backoff stands, neither the gate nor its bootstrap fetches —
  // the refusal is the owner's to fix, and the loop has already said so in one standing line.
  const standing = cycle.state.actions[fetchRefusalKey];
  if (standing?.state === 'failed' && cycle.now() - Date.parse(standing.at) < fetchRetryBackoffMs(standing.attempts)) return null;
  const reading: MergeWriterReads = { ...reads, fetch: async () => {
    try {
      const tip = await reads.fetch();
      if (cycle.state.actions[fetchRefusalKey]) { delete cycle.state.actions[fetchRefusalKey]; await cycle.effects.persist?.(cycle.state); }
      return tip;
    } catch (error) {
      // GY-3464: a fetch the stopping loop interrupted says nothing about the remote.
      if (stopped.has(cycle.state)) throw error;
      standingLine(cycle, fetchRefusalKey, 'attention', 'failed', fetchRefusalLine(gate.repository, reads.baseBranch, error), (cycle.state.actions[fetchRefusalKey]?.attempts ?? 0) + 1);
      await cycle.effects.persist?.(cycle.state);
      throw error;
    }
  } };
  const live = flights.get(cycle.state) ?? { gate: null, diagnostics: null };
  flights.set(cycle.state, live);
  let record: GateRecord | null = readGateRecord(file);
  if (!record || record.repository?.toLowerCase() !== gate.repository.toLowerCase()) {
    record = bootstrapGate(gate.repository, await rolloutCommit(gate.root, gate.repository, reading));
    await writeGateRecord(file, record);
  }
  const gated = record;
  const updateRecord = (fallback: GateRecord, patch: (latest: GateRecord | null) => Partial<GateRecord>) =>
    mergeGateRecord(file, latest => ({ ...(latest ?? fallback), ...patch(latest) }));
  // Each mid-flight write keeps the diagnostics' fields and both writers' filings (GY-3147).
  const checkpoint = () => mergeGateRecord(file, latest => ({ ...gated, ...diagnosticFields(latest, gated) }));
  // Gate checks and diagnostics survive restarts as detached runs; named environments run in process.
  // Heavy-slot waits do not consume the gate deadline (GY-3444, GY-3290).
  let heavyWait = false;
  // Ending a gate frees every check/probe slot and prevents later launches (GY-3449, GY-3606).
  let ended = new AbortController();
  const trial: MergeWriterReads['trial'] = async (sha, files, item, base, step, timing, heads, _share, signal, timeout) => {
    // GY-4751: the full-suite diagnostic (no signal, test files) runs every test under the fixed gate limit, so it keeps the machine's
    // cores: cut by the share, its Lead-only test files got 2 lanes and ran past 2700 s. Gate checks and catalog lanes still share.
    const share = signal || !files.length ? Math.max(1, busyTrialSlots(cycle.state)) : 1, flight = gated.inFlight, proofs = criterionProofs(item), run = ended.signal;
    const input = createHash('sha256').update(JSON.stringify([proofs, files])).digest('hex'), e2e = e2eProofsOf(item);
    const { launchTrialRun, adoptTrialRun } = reads, detached = !!launchTrialRun && !!adoptTrialRun && !item.environments;
    const launch = () => launchTrialRun!({ key: gateKey, head: sha, mergeSha: sha, baseTip: base ?? null, changedFiles: [...files], proofs, e2eProofs: e2e,
      reproduce: item.type !== 'chore', cores: null, ...(item.localOnly ? { localOnly: true } : {}), ...(item.boundOnly ? { boundOnly: true } : {}), ...trialShareAllowance(share, timeout, reads.cores) });
    // Adoption precedes image preparation; only new runs checkpoint their directory.
    const detachedTrial = async (adopt: () => Promise<TrialRunHandle | null>, record: (handle: TrialRunHandle) => Promise<void>, onStep = step, gateCheck = false) => {
      let handle = await adopt();
      if (!handle) {
        await reads.ensureTrialImage?.();
        if (gateCheck) { signal?.throwIfAborted(); run.throwIfAborted(); }
        handle = launch();
        await record(handle);
      }
      return handle.trial(onStep, timing, gateCheck ? signal : undefined);
    };
    // Diagnostics adopt across verified commits; each catalog lane keeps its own run, and reruns never adopt the first run's lane (GY-3811, GY-3974, GY-5101).
    if (!signal && detached) {
      const rerun = !!item.rerun, lane = trialInput(proofs, files, e2e, rerun);
      const recordLane = (commit: string, directory: string) => updateRecord(gated, latest => ({
        diagnosticsTrials: [...(latest?.diagnosticsTrials ?? []).filter(entry => entry.input !== lane), { commit, input: lane, directory }] }));
      return detachedTrial(async () => {
        const adopted = await adoptDiagnosticsTrial(file, gate.root, sha, { proofs, files, e2e, rerun }, adoptTrialRun!);
        if (adopted?.fromDisk) await recordLane(adopted.commit, adopted.handle.directory);
        return adopted?.handle ?? null;
      }, handle => recordLane(sha, handle.directory));
    }
    // Gate probes/bisects share its reserved slot and lifetime; diagnostics use an ordinary slot (GY-3800).
    if (flight?.tip !== sha) {
      const other = () => reads.trial(sha, files, item, base, step, timing, heads, share, signal && AbortSignal.any([signal, run]), timeout);
      return signal ? heavyTrial(gateKey, step, signal, other, run, true) : other();
    }
    // GY-3474: what the check is doing now — its wait, then its run's own steps — rides the record for status.
    let active = true;
    const progress = (line: string) => {
      step?.(line);
      if (!active || gated.inFlight?.tip !== sha) return;
      gated.inFlight = { ...gated.inFlight, progress: line.slice(0, 200) };
      void checkpoint().catch(() => undefined);
    };
    const heavy = <T>(job: () => Promise<T>) => heavyTrial(gateKey, line => { heavyWait = true; progress(line); }, signal, () => {
      heavyWait = false; const watch = gateStarts.get(cycle.state); if (watch) watch.started = true;
      progress('starting its check'); return job();
    }, run, true).finally(() => { heavyWait = false; active = false; });
    if (!detached) return heavy(() => reads.trial(sha, files, item, base, progress, timing, heads, share, signal, timeout));
    const earlier = flight.run?.commit === sha && flight.run.input === input ? flight.run : null;
    return heavy(() => detachedTrial(
      () => earlier ? adoptTrialRun!({ key: gateKey, head: sha, mergeSha: sha, directory: earlier.directory }) : Promise.resolve(null),
      async handle => { gated.inFlight = { ...gated.inFlight!, run: { commit: sha, input, directory: handle.directory } }; await checkpoint().catch(() => undefined); }, progress, true)
      .then(result => { if (!stopped.has(cycle.state) && gated.inFlight?.run?.commit === sha && gated.inFlight.run.input === input) { gated.inFlight = { ...gated.inFlight, run: undefined, progress: undefined }; void checkpoint().catch(() => undefined); } return result; }));
  };
  // GY-5085: a host cause goes through the control plane's fault reporter, which reads the cycle.
  const ports = { ...batchGatePorts({ ...reading, git, trial, revertWatchMs: reading.revertWatchMs ?? (cycle.config?.run.intervalSeconds ?? 20) * 1000 }, cycle.snapshot.work, () => readGateRecord(file)?.verified ?? null, cycle.state, cycle), runsSmoke: () => live.runsSmoke!() };
  live.runsSmoke = () => cycle.config?.run.gateSmoke?.enabled !== false; // GY-4960: every batch a flight cuts reads the setting as the cycle that reloaded it, so gateSmoke=off reaches a flight already retrying
  // Only this gate's heavy-slot/container-start waits extend its deadline (GY-3444, GY-3474).
  ports.waiting = () => heavyWait || (!!gated.inFlight && trialStartWaiting('gate', gate.slots, trialStartOwner(gate.root, gated.inFlight.tip)));
  const note = (key: string, state: 'done' | 'failed', detail: string) => standingLine(cycle, key, 'merge', state, detail.slice(0, 1900));
  // Catch up an unpublished verified ref before adopting the gate record; slow pushes finish beside the cycle (GY-3199, GY-4802).
  const clearVerifiedNote = (base: GateRecord, publishedCommit?: string) => {
    clearGateNote(base, 'verified-ref');
    return updateRecord(base, latest => {
      const next = { ...(latest ?? base), ...(publishedCommit && (!latest || latest.verified === publishedCommit) ? { published: publishedCommit } : {}) };
      clearGateNote(next, 'verified-ref');
      return next;
    });
  };
  if (record.verified && record.published === record.verified && record.notes?.some(line => line.startsWith('verified-ref: '))) {
    await clearVerifiedNote(record);
  } else if (ports.publish && record.verified && record.published !== record.verified && !verifiedPushes.has(cycle.state)) {
    const base = record, tip = record.verified, publish = ports.publish;
    const flight = settleFlight(async () => {
      await publish(tip);
      base.published = tip;
      await clearVerifiedNote(base, tip);
    }, error => note('batch-gate:verified-ref', 'failed', `Could not publish the verified commit ${tip.slice(0, 12)} at refs/graphyard/verified: ${message(error)}`), () => { verifiedPushes.delete(cycle.state); });
    verifiedPushes.set(cycle.state, flight);
    let timer: NodeJS.Timeout | undefined;
    try { await Promise.race([flight, new Promise<void>(resolve => { timer = setTimeout(resolve, verifiedPushWaitMs); timer.unref?.(); })]); }
    finally { clearTimeout(timer); }
  }
  if (reads.attest) await recordRepaired(record, cycle.snapshot.work, reads.attest, cycle.now(), note);
  // Read the successful deploy on every cycle, even if verification has since advanced.
  // Retire the former host publisher blocker.
  delete cycle.state.actions['publish-verified:blocker'];
  const deployed = readDeployRecord(deployRecordPath(gate.root));
  if (reads.pushReleaseTag && gate.repository.toLowerCase() === mainworksRepository &&
      deployed?.repository?.toLowerCase() === mainworksRepository && (deployed.verified || deployed.tip === record.verified) &&
      deployed.tip && !deployed.reason && !deployed.failed && !deployed.restore && record.releaseTagged !== deployed.tip && !tagPushes.has(cycle.state)) {
    // GY-3957: the push runs beside the cycle — a slow remote outlasts the step's timeout — one at a time.
    const tagged = record, tip = deployed.tip, push = reads.pushReleaseTag;
    tagPushes.set(cycle.state, settleFlight(async () => {
      const tag = await push(tip);
      tagged.releaseTagged = tip;
      await updateRecord(tagged, () => ({ releaseTagged: tip }));
      note('publish-tag', 'done', `Pushed ${tag}; GitHub Actions publishes the package and images`);
    }, error => note('publish-tag', 'failed', `Could not push the release tag: ${message(error)}`), () => { tagPushes.delete(cycle.state); }));
  }
  // GY-4116: each verified commit runs the project's deploy commands once, beside the cycle.
  if (gate.deploy && record.verified && record.deploy?.commit !== record.verified && !deploys.has(cycle.state)) {
    const commit = record.verified, deploy = gate.deploy, base = record;
    deploys.set(cycle.state, (async () => {
      const attempt = await deploy(commit).catch(error => ({ commit, runs: [], problem: `The deploy commands could not run: ${message(error)}` }));
      // Every merge the record holds when its commit verified is in that commit: the changes this deploy carries.
      const items = base.merges.filter(merge => !merge.reverted).map(merge => merge.item);
      await updateRecord(base, () => ({ deploy: { ...attempt, items } }));
      const failed = attempt.runs.some(run => run.exitCode !== 0) || (!!attempt.problem && !!attempt.runs.length);
      if (attempt.runs.length || attempt.problem) note(`deploy:${commit}`, failed ? 'failed' : 'done', deployLines(attempt).join('; '));
    })().finally(() => deploys.delete(cycle.state)));
  }
  // GY-5368: deploy any configured branch in delivery.deploy.branches whose origin tip moved past its last recorded deploy.
  if (gate.deployBranch) {
    const targets = Object.keys(readBranchDeployTargets(gate.root));
    if (targets.length) {
      let inFlight = branchDeployFlights.get(cycle.state);
      if (!inFlight) branchDeployFlights.set(cycle.state, inFlight = new Set());
      const recorded = readBranchDeploys(gate.root), runBranch = gate.deployBranch;
      for (const branch of targets) {
        if (inFlight.has(branch)) continue;
        inFlight.add(branch);
        void (async () => {
          const tip = (await git(['rev-parse', '--verify', '--quiet', `refs/remotes/origin/${branch}^{commit}`]).catch(() => '')).trim().toLowerCase();
          if (!/^[0-9a-f]{40}$/.test(tip) || recorded[branch]?.commit === tip) return;
          const result = await runBranch(branch, tip).catch(error => ({ branch, commit: tip, url: null, startedAt: new Date().toISOString(), endedAt: new Date().toISOString(), exitCode: null, tail: [], problem: `The ${branch} deploy could not run: ${message(error)}` }));
          if (result) note(`deploy:${branch}:${tip}`, result.exitCode === 0 && !result.problem ? 'done' : 'failed', branchDeployLine(result));
        })().finally(() => inFlight!.delete(branch));
      }
    }
  }
  // The gate starts ahead of queued merge trials on its reserved slot (GY-3444).
  if (!live.gate) {
    gateStarts.set(cycle.state, { since: cycle.now(), started: false });
    live.gate = settleFlight(async () => {
      // A timed-out run starts again at once: runGate cleared its batch, so the retry is cut from
      // main's newest tip; a second timeout holds (GY-3383), which ends the loop. A run that timed
      // out reverting a named culprit keeps it (GY-5284): the retry starts with that revert.
      for (;;) {
        // The batch each checkpoint carries — tip, files, checks, finished steps — is what the next loop adopts after a restart (GY-3135).
        const before = gated.verified;
        ended = new AbortController();
        gateRuns.set(cycle.state, ended);
        const outcome = await runGate({ ...ports, checkpoint, log: line => cycle.log(`[mainworks-master] ${line}`) }, gated).finally(() => ended.abort());
        // The diagnostics' fields and filings are theirs: a gate's write keeps what they recorded meanwhile.
        await checkpoint();
        if (outcome.outcome === 'verified') {
          if (before) {
            const landings = await ports.landings(before, outcome.tip);
            const reverted = new Set(gated.merges.filter(merge => merge.reverted).map(merge => merge.sha));
            await appendReleaseNote(releaseNotesPath(gate.root), releaseNote(outcome.tip, gated.verifiedAt ?? new Date(cycle.now()).toISOString(), landings, reverted));
          }
          if (gate.warmImage) {
            try { await gate.warmImage(outcome.tip); }
            catch (error) { note(`batch-gate:warm-image:${outcome.tip}`, 'failed', `Could not warm the test image for ${outcome.tip.slice(0, 12)}: ${message(error)}`); }
          }
        }
        if (outcome.outcome !== 'idle') {
          const reason = gateOutcomeReason(outcome);
          note(`batch-gate:${outcome.tip}`, outcome.outcome === 'held' ? 'failed' : 'done', `Batch gate on ${outcome.tip.slice(0, 12)}: ${outcome.outcome}${reason !== null ? `: ${reason}` : ''}${outcome.outcome === 'timeout' ? '; retrying now on the newest main' : ''}`);
        }
        if (outcome.outcome !== 'timeout' || stopped.has(cycle.state)) break;
      }
    }, async error => {
      // The stop killed the gate's children, so the failure is no outcome: nothing is written or logged.
      if (stopped.has(cycle.state)) return;
      // The failed run's outcome is the record's last (GY-3141); its batch is settled, so the next cycle runs afresh (GY-3567).
      await checkpoint().catch(() => undefined);
      const paused = gated.lastOutcome?.tip && gateFailedNamingNoTest(gated, gated.lastOutcome.tip);
      note('batch-gate', 'failed', paused
        ? `The batch gate failed naming no failing test; pausing retries on ${gated.lastOutcome!.tip!.slice(0, 12)} so hotfixes and gate repairs can trial: ${message(error)}`
        : `The batch gate failed and runs again next cycle: ${message(error)}`);
    }, () => { live.gate = null; ended.abort(); gateRuns.delete(cycle.state); gateStarts.delete(cycle.state); });
  }
  await gateStartAlarm(cycle, file);
  // Diagnostics start without a slot wait and count toward busy slots.
  if (!live.diagnostics && !reads.drain?.()) {
    live.diagnostics = settleFlight(async () => {
      const fresh = readGateRecord(file) ?? record;
      const failed = await runDiagnostics(ports, fresh, !!cycle.config && schedulesPaused(cycle.config.run, cycle.now()));
      if (failed) {
        // Keep the gate's concurrent changes and merge both writers' filings and flakes (GY-3147, GY-5101).
        await updateRecord(fresh, latest => {
          const flakes = mergeFlakes(latest?.flakes, fresh.flakes);
          return { catalogMs: fresh.catalogMs, diagnosticsAt: fresh.diagnosticsAt, swept: fresh.swept, diagnosticsRun: fresh.diagnosticsRun, diagnosticsTrials: undefined, diagnosticFailures: fresh.diagnosticFailures, journeysRed: fresh.journeysRed, previewCases: fresh.previewCases, onboarding: fresh.onboarding, ...(flakes ? { flakes } : {}), ...mergeFilings(latest, fresh, 'diagnostics') };
        });
        note('batch-gate:diagnostics', 'done', `Diagnostics on ${fresh.verified?.slice(0, 12)}: ${failed.length} failure(s) filed`);
      }
    }, async error => {
      // GY-3779: a thrown run is recorded with its reason, so status shows why the day's run is missing.
      const diagnosticsRun = { at: new Date(cycle.now()).toISOString(), outcome: 'threw' as const, reason: message(error).slice(0, 500) };
      await updateRecord(record, () => ({ diagnosticsRun })).catch(() => undefined);
      note('batch-gate:diagnostics', 'failed', `The diagnostics failed and run again next cycle: ${message(error)}`);
    }, () => { live.diagnostics = null; });
  }
  return { gate: live.gate, diagnostics: live.diagnostics, verifiedPush: verifiedPushes.get(cycle.state) ?? null, tag: tagPushes.get(cycle.state) ?? null, deploy: deploys.get(cycle.state) ?? null };
}
