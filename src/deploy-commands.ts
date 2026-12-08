// Concern: a project's declared deploy commands (GY-4116): after the release check verifies a main
// commit, the loop on the host runs deploy.uat, then the UAT e2e cases, then deploy.production.
import { spawn } from 'node:child_process';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { caseDirectory, loadCases } from './e2e/case.js';
import { projectCaseSuite } from './release-project.js';
import { setting } from './setting.js';
import { servedCommit } from './production-watch.js';
import type { ReleaseStageView } from './server/routes/release-stage.js';
import { configFile, configName, configPath } from './model/repository-policy.js';

export interface DeployRun { stage: 'uat' | 'production'; commit: string; startedAt: string; endedAt: string; exitCode: number | null; tail: string[] }
/** What the loop recorded for one verified commit: each command it ran, or the one line naming what to add. */
export interface DeployAttempt { commit: string; runs: DeployRun[]; problem: string | null; /** The changes the commit carries, by item key, as the loop recorded them. */ items?: string[] }

/** `~/.config/mainworks/<install>/deploy.env`, mode 0600: the variables both deploy commands run with. */
export const deployEnvFile = (installDirectory: string) => join(installDirectory, 'deploy.env');

/** KEY=VALUE lines; blank lines and `#` comments skipped, surrounding quotes dropped. */
export function readDeployEnv(file: string): Record<string, string> {
  const env: Record<string, string> = {};
  for (const line of readFileSync(file, 'utf8').split('\n')) {
    const match = /^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*?)\s*$/.exec(line);
    if (match && !line.trimStart().startsWith('#')) env[match[1]!] = match[2]!.replace(/^(['"])(.*)\1$/, '$2');
  }
  return env;
}

/** The one line naming what to add before anything deploys; null when both commands and the env file are there. */
export function deployProblem(deploy: { uat?: string | null; production?: string | null } | null | undefined, envFile: string, file: string = configFile): string | null {
  if (!deploy?.uat) return `Add delivery.deploy.uat to ${file}: the command that deploys $MAINWORKS_CANDIDATE_SHA to UAT.`;
  if (!deploy.production) return `Add delivery.deploy.production to ${file}: the command that deploys $MAINWORKS_CANDIDATE_SHA to production.`;
  if (!existsSync(envFile)) return `Add ${envFile} (mode 0600) with the variables the deploy commands need.`;
  if ((statSync(envFile).mode & 0o077) !== 0) return `Run chmod 600 ${envFile}: the deploy env file holds secrets.`;
  return null;
}

/** Each env file value replaced by `***`, longest first, so no secret reaches a record. */
const mask = (text: string, values: readonly string[]) =>
  [...values].filter(value => value.length >= 3).sort((a, b) => b.length - a.length).reduce((out, value) => out.split(value).join('***'), text);

export type DeployShell = (command: string, cwd: string, env: NodeJS.ProcessEnv) => Promise<{ exitCode: number | null; output: string }>;
const shell: DeployShell = (command, cwd, env) => new Promise(accept => {
  const child = spawn('sh', ['-c', command], { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let output = '';
  const keep = (chunk: Buffer) => { output = (output + chunk.toString('utf8')).slice(-64_000); };
  child.stdout.on('data', keep); child.stderr.on('data', keep);
  child.on('error', error => accept({ exitCode: null, output: `${output}${error.message}` }));
  child.on('close', code => accept({ exitCode: code, output }));
});

/**
 * Runs deploy.uat for `commit`, then — when it exits 0 and `uatCases` passes — deploy.production,
 * each with MAINWORKS_CANDIDATE_SHA and the env file's variables. A missing command or env file runs
 * nothing and names what to add.
 */
export async function runDeployCommands(input: { deploy: { uat?: string | null; production?: string | null } | null | undefined; commit: string; root: string; envFile: string;
  /** Runs the UAT e2e cases: null when they pass, else the one line saying why production waits. */
  uatCases: (env: Record<string, string>) => Promise<string | null>; shell?: DeployShell; now?: () => Date;
  /** GY-4901: the stages to run; both unless the Release test stage runs one at a time. */
  stages?: readonly DeployRun['stage'][] }): Promise<DeployAttempt> {
  const problem = deployProblem(input.deploy, input.envFile, configName({ existsSync }, { join }, input.root));
  if (problem) return { commit: input.commit, runs: [], problem };
  const fileEnv = readDeployEnv(input.envFile), values = Object.values(fileEnv), now = input.now ?? (() => new Date()), run = input.shell ?? shell;
  const env = { ...process.env, ...fileEnv, MAINWORKS_CANDIDATE_SHA: input.commit };
  const runs: DeployRun[] = [];
  for (const stage of input.stages ?? ['uat', 'production'] as const) {
    const startedAt = now().toISOString();
    const result = await run(input.deploy![stage]!, input.root, env);
    const tail = mask(result.output, values).trimEnd().split('\n').slice(-20);
    runs.push({ stage, commit: input.commit, startedAt, endedAt: now().toISOString(), exitCode: result.exitCode, tail });
    if (result.exitCode !== 0) break;
    const failed = stage === 'uat' ? await input.uatCases(fileEnv) : null;
    if (failed) return { commit: input.commit, runs, problem: failed };
  }
  return { commit: input.commit, runs, problem: null };
}

/** GY-4901: the control plane's Release record, as the loop's coordinator identity reads it, moves a pointer and reports what a stage runs. */
export type ReleaseStageCall = (path: 'release-stage/loop' | 'release-stage/move', body: unknown) => Promise<ReleaseStageView>;

/** Where a stage answers the commit it runs: `<address>/version`, as JSON commit or sha, or plain text. */
export const versionUrl = (address: string) => new URL('version', address.endsWith('/') ? address : `${address}/`).href;

/** After a deploy: what the stage runs, read from its address and reported beside the pointer, which shows a mismatch as one fault. */
async function checkRunning(release: ReleaseStageCall, stage: 'test' | 'live', commit: string, address: string, fetcher: typeof fetch) {
  const running = await servedCommit(versionUrl(address), fetcher).then(value => ({ running: value, error: null }), (error: Error) => ({ running: null, error: error.message.slice(0, 300) }));
  await release('release-stage/loop', { check: { stage, commit, ...running } });
}

/** The loop's port: the checkout's declared commands for `commit`, the install's env file, and its uat-targeted cases against MAINWORKS_UAT_URL (falling back to that setting's former name). */
export async function deployProject(root: string, installDirectory: string, commit: string, release?: ReleaseStageCall, fetcher: typeof fetch = fetch): Promise<DeployAttempt> {
  const declared = JSON.parse(readFileSync(configPath({ existsSync }, { join }, root), 'utf8')).delivery?.deploy;
  if (declared?.adapter !== 'command') return { commit, runs: [], problem: null };
  const stage = release ? (await release('release-stage/loop', {})).settings : null;
  const attempt = await runDeployCommands({ deploy: declared, commit, root, envFile: deployEnvFile(installDirectory), stages: stage?.enabled ? ['uat'] : undefined, uatCases: async env => {
    const cases = !existsSync(join(root, caseDirectory)) ? [] : (await loadCases(root)).filter(entry => entry.definition.target === 'uat');
    if (!cases.length) return null;
    const uatUrl = setting('UAT_URL', env);
    if (!uatUrl) return `Add MAINWORKS_UAT_URL to ${deployEnvFile(installDirectory)} so the UAT e2e cases run before production.`;
    const result = await projectCaseSuite(root, setting('UAT_TOKEN', env) ?? '', { cases, select: () => true }).run(uatUrl, null);
    return result.passed ? null : `UAT e2e cases failed on ${commit.slice(0, 12)}, so production was not deployed: ${result.detail ?? ''}`.slice(0, 500);
  } });
  // With the Release test stage on, a verified commit goes to the test stage only; live waits for an approval.
  if (stage?.enabled && attempt.runs[0]?.exitCode === 0) {
    await release!('release-stage/move', { stage: 'test', commit, why: 'Passed the release check on main and deployed to the test stage' });
    await checkRunning(release!, 'test', commit, stage.testUrl, fetcher);
  }
  return attempt;
}

/** Approved commits whose production deploy failed in this loop process: tried once, not every pass. */
const failedLive = new Set<string>();

/**
 * GY-4901: the loop's pass for the Release test stage: once a named approver approved the commit on
 * test, deploy.production runs for that same commit, the live pointer moves to it and what live runs
 * is read back. Null when nothing waits with an approval.
 */
export async function promoteApproved(root: string, installDirectory: string, release: ReleaseStageCall, fetcher: typeof fetch = fetch): Promise<DeployAttempt | null> {
  const view = await release('release-stage/loop', {}), approval = view.waiting?.approval;
  if (!view.settings.enabled || !approval || failedLive.has(approval.commit)) return null;
  const declared = JSON.parse(readFileSync(configPath({ existsSync }, { join }, root), 'utf8')).delivery?.deploy;
  const attempt = await runDeployCommands({ deploy: declared, commit: approval.commit, root, envFile: deployEnvFile(installDirectory), stages: ['production'], uatCases: async () => null });
  if (attempt.runs[0]?.exitCode !== 0) failedLive.add(approval.commit);
  else {
    await release('release-stage/move', { stage: 'live', commit: approval.commit, why: `Approved by ${approval.by} after it ran on the test stage` });
    await checkRunning(release, 'live', approval.commit, view.settings.liveUrl, fetcher);
  }
  return attempt;
}

/** One line per run for status: stage, commit, exit and when it ended. */
export const deployLines = (attempt: DeployAttempt | null | undefined): string[] => !attempt ? [] : [
  ...attempt.runs.map(run => `${run.stage === 'uat' ? 'UAT' : 'Production'} deploy of ${run.commit.slice(0, 12)}: ${run.exitCode === 0 ? 'done' : `failed (exit ${run.exitCode ?? 'none'})`}, ${run.startedAt} to ${run.endedAt}`),
  ...(attempt.problem ? [attempt.problem] : []),
];
