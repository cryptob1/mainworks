// Concern: pull-request delivery (graphyard.json delivery.pullRequests). The loop merges each verified
// change into its own base branch as "Merge GY-N: TITLE". After the batch gate verifies a base commit,
// this delivers every change that commit carries:
//   1. a pull request against `target` from branch mainworks-pr/GY-N, holding only that change;
//   2. the same change on the staging branch, on its own tip;
//   3. once the staging deploy is done (its workflow run, or a fixed wait), the e2e run against staging;
//   4. green: a comment on each PR, which a person merges. Red: a rework item "Fix staging e2e for GY-N"
//      for the builder; when it merges, its change updates the same PR and staging, and e2e runs again,
//      up to maxRounds, after which the PR says why it stopped.
import { execFile } from 'node:child_process';
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { promisify } from 'node:util';
import { deliveryFlow, pullRequestDeliverySchema } from './model-boundary/delivery-policy.js';
import type { DeployAttempt, DeployRun } from './deploy-commands.js';
import { stateDirectory } from './install/layout.js';

export type PullRequestDelivery = ReturnType<typeof pullRequestDeliverySchema.parse>;
export type Runner = (command: string, args: string[], options?: { cwd?: string; env?: NodeJS.ProcessEnv; timeoutMs?: number }) => Promise<string>;
const execFileAsync = promisify(execFile);
const defaultRunner: Runner = async (command, args, options = {}) =>
  (await execFileAsync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024, timeout: options.timeoutMs ?? 600_000 })).stdout;

const mergeSubject = /^Merge (GY-\d+): (.*)$/;
const reworkTitle = /^Fix staging e2e for (GY-\d+)(?: \(round (\d+)\))?: /;
export const prBranch = (key: string) => `mainworks-pr/${key}`;
/** A rework item's title for `feature`'s `round`, unique per round so each is a new item. */
export const reworkItemTitle = (feature: string, round: number, title: string) => `Fix staging e2e for ${feature} (round ${round}): ${title}`.slice(0, 200);
const trailer = (merge: string) => `Mainworks-Merge: ${merge}`;
/** Local only: the PR commit whose staging e2e verdict was posted. Until it matches the PR branch, the feature is verified again. */
const verifiedRef = (feature: string) => `refs/mainworks-verified/${feature}`;

export interface FilePort { (item: { title: string; description: string }): Promise<string> }
export interface DeliveryInput {
  root: string; commit: string; config: PullRequestDelivery;
  /** Files a rework item; absent, a red run only comments on the PR. */
  file?: FilePort | null;
  run?: Runner; now?: () => Date; sleep?: (ms: number) => Promise<void>;
  /** How far back on the base's first-parent line changes are looked for. */
  window?: number;
}

/** One delivered change: the feature it belongs to, its PR, and the round (0: the feature itself; n: its nth rework). */
interface Delivered { feature: string; title: string; pr: string; round: number }

export async function deliverPullRequests(input: DeliveryInput): Promise<DeployAttempt> {
  const { root, commit, config } = input, run = input.run ?? defaultRunner, now = input.now ?? (() => new Date());
  const sleep = input.sleep ?? (ms => new Promise(done => setTimeout(done, ms)));
  const startedAt = now().toISOString(), log: string[] = [];
  const say = (line: string) => { log.push(line); };
  const finish = (problem: string | null, exitCode: number): DeployAttempt => {
    const runs: DeployRun[] = [{ stage: 'uat', commit, startedAt, endedAt: now().toISOString(), exitCode, tail: log.slice(-20) }];
    return { commit, runs, problem };
  };
  const git = (args: string[], cwd = root) => run('git', ['-c', 'credential.helper=', '-c', 'credential.helper=!gh auth git-credential', ...args], { cwd, env: { GIT_TERMINAL_PROMPT: '0' } });
  const gh = (args: string[]) => run('gh', args, { cwd: root });
  try {
    await git(['fetch', '-q', 'origin', `+refs/heads/${config.target}:refs/mainworks-delivery/target`, `+refs/heads/${config.staging.branch}:refs/mainworks-delivery/staging`, '+refs/heads/mainworks-pr/*:refs/mainworks-delivery/pr/*']);
    // The merge writer pushes the managed base branch; when that is the target itself, the change is already there unverified.
    if (await git(['merge-base', '--is-ancestor', commit, 'refs/mainworks-delivery/target']).then(() => true, () => false))
      return finish(`Pull-request delivery needs its own integration base branch: ${commit.slice(0, 12)} is already on ${config.target}. Set the repository's base branch to one such as "mainworks", not ${config.target}.`, 1);
    const merges = (await git(['log', '--first-parent', '--merges', '--reverse', '-n', String(input.window ?? 40), '--format=%H%x09%s', commit])).split('\n')
      .map(line => line.split('\t')).flatMap(([sha, subject]) => { const match = mergeSubject.exec(subject ?? ''); return sha && match ? [{ sha, key: match[1]!, title: match[2]! }] : []; });
    const work = mkdtempSync(join(tmpdir(), 'mainworks-delivery-'));
    const delivered: Delivered[] = [];
    try {
      // Applies `merge`'s change onto `onto` as one commit carrying its trailer; null when it does not apply.
      const applyOnto = async (merge: string, onto: string, message: string): Promise<string | null> => {
        const tree = join(work, 'tree');
        await git(['worktree', 'remove', '--force', tree]).catch(() => '');
        await git(['worktree', 'add', '-q', '--detach', tree, onto]);
        const patch = join(work, 'change.patch');
        writeFileSync(patch, await git(['diff', '--binary', `${merge}^1`, merge]));
        try { await git(['apply', '--3way', '--index', patch], tree); }
        catch (error) { say(`${message}: does not apply onto ${onto.replace('refs/mainworks-delivery/', '')}: ${String((error as { stderr?: string }).stderr ?? error).split('\n')[0]}`); return null; }
        await git(['-c', 'user.name=Mainworks', '-c', 'user.email=mainworks@localhost', 'commit', '-q', '--allow-empty', '-m', message, '-m', trailer(merge)], tree);
        return (await git(['rev-parse', 'HEAD'], tree)).trim();
      };
      const holds = async (ref: string, merge: string) => (await git(['log', '--format=%B', ref]).catch(() => '')).includes(trailer(merge));
      for (const merge of merges) {
        const rework = reworkTitle.exec(merge.title);
        const feature = rework ? rework[1]! : merge.key, round = rework ? Number(rework[2] ?? 1) : 0;
        const featureTitle = rework ? merge.title.replace(reworkTitle, '') : merge.title;
        const prRef = `refs/mainworks-delivery/pr/${feature}`;
        const sha = async (ref: string) => (await git(['rev-parse', '-q', '--verify', ref]).catch(() => '')).trim();
        const hasPr = !!await sha(prRef), onPr = hasPr && await holds(prRef, merge.sha);
        // Pushed everywhere and its verdict posted: done. Pushed but never verified (a setup failure): verified again below.
        if (onPr && await holds('refs/mainworks-delivery/staging', merge.sha) && await sha(verifiedRef(feature)) === await sha(prRef)) continue;
        if (rework && !hasPr) { say(`${merge.key} reworks ${feature}, which has no pull request; skipped`); continue; }
        const message = rework ? `${feature}: fix staging e2e (round ${round})` : `${feature}: ${featureTitle}`;
        // 1. The pull request: its branch cut from the target, or its existing branch for a rework.
        if (!onPr) {
          const prCommit = await applyOnto(merge.sha, hasPr ? prRef : 'refs/mainworks-delivery/target', message);
          if (!prCommit) return finish(`${merge.key} does not apply cleanly onto ${hasPr ? prBranch(feature) : config.target}; resolve it on the base branch and the next verified commit delivers it.`, 1);
          await git(['push', '-q', 'origin', `${prCommit}:refs/heads/${prBranch(feature)}`]);
          await git(['update-ref', prRef, prCommit]);
          if (hasPr) say(`${feature}: pull request updated with rework round ${round}`);
        }
        // The PR itself, checked apart from its branch: a branch pushed before a failed create still gets its PR.
        if (!hasPr || !(await gh(['pr', 'list', '--head', prBranch(feature), '--state', 'all', '--json', 'number', '--jq', '.[0].number']).catch(() => '')).trim()) {
          await gh(['pr', 'create', '--base', config.target, '--head', prBranch(feature), '--title', `${feature}: ${featureTitle}`,
            '--body', `Built and verified by Mainworks (${feature}). The same change is on \`${config.staging.branch}\`; the staging e2e result is commented here, and a failure is reworked on this PR.`]);
          say(`${feature}: pull request opened against ${config.target}`);
        }
        // 2. The same change on staging, on its latest tip.
        if (!await holds('refs/mainworks-delivery/staging', merge.sha)) {
          const stagingCommit = await applyOnto(merge.sha, 'refs/mainworks-delivery/staging', message);
          if (!stagingCommit) return finish(`${merge.key} does not apply cleanly onto ${config.staging.branch}; its pull request is open, and staging needs the conflict resolved by hand.`, 1);
          await git(['push', '-q', 'origin', `${stagingCommit}:refs/heads/${config.staging.branch}`]);
          await git(['update-ref', 'refs/mainworks-delivery/staging', stagingCommit]);
          say(`${feature}: on ${config.staging.branch} at ${stagingCommit.slice(0, 12)}`);
        }
        delivered.push({ feature, title: featureTitle, pr: prBranch(feature), round });
      }
    } finally {
      await git(['worktree', 'remove', '--force', join(work, 'tree')]).catch(() => '');
      rmSync(work, { recursive: true, force: true });
    }
    if (!delivered.length) { say(`Nothing new to deliver in ${commit.slice(0, 12)}.`); return finish(null, 0); }

    // 3. The staging deploy of the staged tip, then e2e against staging.
    const staged = (await git(['rev-parse', 'refs/mainworks-delivery/staging'])).trim();
    if (config.staging.workflow) {
      let runId = '';
      for (let attempt = 0; attempt < 60 && !runId; attempt++) {
        runId = (await gh(['run', 'list', '--workflow', config.staging.workflow, '--branch', config.staging.branch, '--commit', staged, '--json', 'databaseId', '--jq', '.[0].databaseId']).catch(() => '')).trim();
        if (!runId) await sleep(5_000);
      }
      if (!runId) return finish(`No ${config.staging.workflow} run started for ${staged.slice(0, 12)} on ${config.staging.branch} within 5 minutes.`, 1);
      say(`Waiting for the staging deploy (run ${runId}) of ${staged.slice(0, 12)}`);
      // Polls the run (gh run watch refuses fine-grained tokens), for up to an hour.
      let conclusion = '';
      for (let attempt = 0; attempt < 240 && !conclusion; attempt++) {
        const state = (await gh(['api', `repos/{owner}/{repo}/actions/runs/${runId}`, '--jq', '.status + " " + (.conclusion // "")']).catch(() => '')).trim().split(' ');
        if (state[0] === 'completed') conclusion = state[1] || 'unknown'; else await sleep(15_000);
      }
      if (conclusion !== 'success') return finish(`The staging deploy (run ${runId}) of ${staged.slice(0, 12)} ${conclusion ? `ended ${conclusion}` : 'did not finish within an hour'}; see it on GitHub Actions.`, 1);
    } else await sleep(config.staging.waitSeconds * 1000);
    const e2e = await stagingE2e(root, staged, config, git, run);
    // A case whose declared secrets are missing never ran: setup to finish, not the change's failure to rework.
    const unset = e2e.passed ? null : /(declared secret \S+ is not set[^\n]*|\S+ must be a regular file with mode 0600)/.exec(e2e.tail)?.[1];
    if (unset) { say(`Staging e2e could not run: ${unset}`); return finish(`Staging e2e could not run: ${unset}. Add it, then the next verified commit runs it again; no rework was filed.`.slice(0, 500), 1); }
    say(e2e.passed ? `Staging e2e passed on ${staged.slice(0, 12)}` : `Staging e2e failed on ${staged.slice(0, 12)}`);

    // 4. The verdict on each PR: green asks for the merge; red reworks it, up to maxRounds.
    const features = [...new Map(delivered.map(entry => [entry.feature, entry])).values()];
    const problems: string[] = [];
    for (const entry of features) {
      const pr = (await gh(['pr', 'list', '--head', entry.pr, '--state', 'open', '--json', 'number', '--jq', '.[0].number']).catch(() => '')).trim();
      // The verdict below is posted once per PR commit; a setup failure above returns first, so the next run verifies again.
      await git(['update-ref', verifiedRef(entry.feature), `refs/mainworks-delivery/pr/${entry.feature}`]);
      if (!pr) { say(`${entry.feature}: no open pull request (merged or closed); nothing to report`); continue; }
      const comment = (body: string) => pr ? gh(['pr', 'comment', pr, '--body', body]).catch(() => '') : Promise.resolve('');
      if (e2e.passed) { await comment(`Staging e2e passed on ${config.staging.url} (${staged.slice(0, 12)}). Ready to merge into \`${config.target}\`.`); continue; }
      const rounds = Math.max(0, ...delivered.filter(item => item.feature === entry.feature).map(item => item.round));
      if (rounds >= config.maxRounds || !input.file) {
        await comment(`Staging e2e failed on ${config.staging.url} (${staged.slice(0, 12)})${rounds >= config.maxRounds ? ` after ${rounds} rework rounds; Mainworks stopped reworking it` : ''}.\n\n\`\`\`\n${e2e.tail}\n\`\`\``);
        problems.push(`${entry.feature}: staging e2e failed${rounds >= config.maxRounds ? `; rework stopped after ${rounds} rounds` : ''}`);
        continue;
      }
      const key = await input.file({ title: reworkItemTitle(entry.feature, rounds + 1, entry.title),
        description: `Staging e2e failed for ${entry.feature} (pull request ${entry.pr}) on ${config.staging.url} at ${staged.slice(0, 12)}. Fix the change so these pass; the fix is delivered to the same pull request and to ${config.staging.branch}, and e2e runs again.\n\nFailure output:\n${e2e.tail}` });
      await comment(`Staging e2e failed on ${config.staging.url} (${staged.slice(0, 12)}); Mainworks filed ${key} (round ${rounds + 1} of ${config.maxRounds}) to fix it on this PR.\n\n\`\`\`\n${e2e.tail}\n\`\`\``);
      problems.push(`${entry.feature}: staging e2e failed; rework ${key} filed`);
    }
    return finish(problems.length ? problems.join('; ').slice(0, 500) : null, e2e.passed ? 0 : 1);
  } catch (error) {
    say(String((error as { stderr?: string }).stderr || (error as Error).message || error).trim().split('\n').slice(-3).join(' '));
    return finish(`Pull-request delivery of ${commit.slice(0, 12)} failed: ${log.at(-1)}`.slice(0, 500), 1);
  }
}

/** The e2e command from a checkout of the staging tip, against the staging URL; without a command, the repository's uat cases. */
async function stagingE2e(root: string, staged: string, config: PullRequestDelivery, git: (args: string[], cwd?: string) => Promise<string>, run: Runner): Promise<{ passed: boolean; tail: string }> {
  const env = { BASE_URL: config.staging.url, TARGET_URL: config.staging.url, PLAYWRIGHT_BASE_URL: config.staging.url, MAINWORKS_UAT_URL: config.staging.url };
  if (!config.e2e) {
    const { loadCases } = await import('./e2e/case.js');
    const { projectCaseSuite } = await import('./release-project.js');
    // No case directory means no cases; a case that does not load fails delivery rather than passing it.
    const cases = (existsSync(join(root, 'e2e', 'cases')) ? await loadCases(root) : []).filter(entry => entry.definition.target === 'uat');
    if (!cases.length) return { passed: true, tail: 'No uat e2e cases are declared; add e2e/cases/*.json with "target": "uat", or delivery.pullRequests.e2e.' };
    const result = await projectCaseSuite(root, '', { cases, select: () => true }).run(config.staging.url, null);
    return { passed: result.passed, tail: String(result.detail ?? '').slice(-3000) };
  }
  const checkout = mkdtempSync(join(tmpdir(), 'mainworks-e2e-'));
  try {
    await git(['worktree', 'add', '-q', '--detach', checkout, staged]);
    try { const out = await run('sh', ['-c', config.e2e], { cwd: checkout, env, timeoutMs: 3_600_000 }); return { passed: true, tail: out.slice(-3000) }; }
    catch (error) { const failed = error as { stdout?: string; stderr?: string; message?: string }; return { passed: false, tail: `${failed.stdout ?? ''}${failed.stderr ?? ''}`.slice(-3000) || String(failed.message) }; }
  } finally {
    await git(['worktree', 'remove', '--force', checkout]).catch(() => '');
    rmSync(checkout, { recursive: true, force: true });
  }
}

/** The loop's port: the repository's pullRequests setting, and the reporter credential that files rework items (MAINWORKS_REPORTER_TOKEN_FILE, else the install's tokens/*-reporter.token). */
export async function pullRequestDeliveryFor(root: string, installDirectory: string, commit: string, env: Record<string, string>): Promise<DeployAttempt | null> {
  const delivery = JSON.parse(readFileSync(join(root, 'graphyard.json'), 'utf8')).delivery;
  if (deliveryFlow(delivery) !== 'pull-request' || !delivery?.pullRequests) return null;
  const config = pullRequestDeliverySchema.parse(delivery.pullRequests);
  const tokens = join(installDirectory, 'tokens');
  const tokenFile = env.MAINWORKS_REPORTER_TOKEN_FILE ?? env.GRAPHYARD_REPORTER_TOKEN_FILE
    ?? (existsSync(tokens) ? readdirSync(tokens).filter(name => name.endsWith('-reporter.token')).map(name => join(tokens, name))[0] : undefined);
  let url: string | undefined;
  try { url = JSON.parse(readFileSync(join(stateDirectory(root), 'master.json'), 'utf8')).url; } catch { /* no recorded server */ }
  const file: FilePort | null = tokenFile && url ? async item => {
    const token = readFileSync(tokenFile, 'utf8').trim();
    const response = await fetch(`${url!.replace(/\/+$/, '')}/api/work`, { method: 'POST', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': `pr-rework-${item.title}` },
      body: JSON.stringify({ title: item.title, description: item.description, type: 'bug', criteria: [],
        why: 'The change failed its staging e2e run, so its pull request cannot be merged yet.', simplest: 'Fix the change so the failing staging e2e cases pass; it reaches the same pull request.' }), signal: AbortSignal.timeout(30_000) });
    const answer = await response.json().catch(() => null) as { key?: string; error?: string } | null;
    if (!response.ok || !answer?.key) throw new Error(`filing the rework item was refused: ${answer?.error ?? response.status}`);
    return answer.key;
  } : null;
  return deliverPullRequests({ root, commit, config, file });
}
