// Trusted V3 ScenarioProducer prerequisite. Start from the installed release, never the proposed tree.
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { featureMapCaseId } from '../app-feature-check.js';
import { gateChecks, gateLimitMs } from '../batch-gate.js';
import { runMergeTrial, type MergeTrialInput } from '../merge-writer/executor.js';
import { repositoryTrialImageTag, trialDockerfile } from '../merge-writer/repository-trial-image.js';
import { trialImage } from '../merge-writer/trial-container.js';
import { gateTrialKey } from '../merge-writer/trial-load.js';
import { releaseCore } from './batch-gate-ports.js';
import { caseFailed, lines } from './catalog-shards.js';

const sha = /^[0-9a-f]{40}$/;

// Trial image tags include the checkout path. This checkout is unique to one invocation.
async function installedTrial(input: MergeTrialInput) {
  const file = spawnSync('git', ['show', input.mergeSha + ':' + trialDockerfile], { cwd: input.root, encoding: 'utf8' });
  const tag = file.status === 0 ? repositoryTrialImageTag(input.root, trialImage(), file.stdout) : null;
  try {
    return await runMergeTrial(input);
  } finally {
    if (tag) spawnSync('docker', ['image', 'rm', tag], { stdio: 'ignore', timeout: 60_000 });
  }
}

export async function candidateGate(baseTip: string, env: NodeJS.ProcessEnv, trial = installedTrial) {
  const { MW_SCENARIO_TREE: tree, MW_REVISION: mergeSha, MW_ENVIRONMENT, MW_PROOFS } = env;
  if (MW_ENVIRONMENT !== 'candidate' || !tree || !isAbsolute(tree) || !mergeSha || !sha.test(mergeSha) || !sha.test(baseTip))
    throw new Error('Expected a V3 candidate checkout and exact candidate and verified commit IDs');
  const proofs: string[] = JSON.parse(MW_PROOFS ?? '');
  const bound = proofs.filter(p => p.startsWith('e2e:')).map(p => p.slice(4).replace(/@sha256:[0-9a-f]{64}$/, ''));
  const scratch = mkdtempSync(join(tmpdir(), 'mw-candidate-gate-'));
  try {
    // A checkout-free copy prevents tracked paths (including node_modules) becoming host mounts.
    const root = join(scratch, 'repo');
    execFileSync('git', ['clone', '--quiet', '--no-checkout', tree, root]);
    const git = (...args: string[]) => execFileSync('git', args, { cwd: root, encoding: 'utf8' }).trim();
    if (git('rev-parse', 'HEAD') !== mergeSha) throw new Error('Candidate HEAD differs from MW_REVISION');
    git('merge-base', '--is-ancestor', baseTip, mergeSha);
    const core = (rev: string) => releaseCore(async file => git('show', rev + ':' + file));
    const required = await core(baseTip);
    if (!required.length) throw new Error('Verified release has no gate cases');
    const files = git('diff', '--no-renames', '--name-only', '-z', baseTip, mergeSha).split('\0');
    // V3 supplies bound cases in MW_PROOFS. Keep the verified set even if the proposal removes one.
    const checks = await gateChecks({
      core: async rev => [...required, ...await core(rev), ...bound],
      catalog: async rev => [baseTip, rev].flatMap(id => lines(git('ls-tree', '--name-only', id + ':e2e/cases')))
        .filter(file => file.endsWith('.json')).map(file => file.slice(0, -5)),
    }, { merges: [] }, mergeSha, [], files);
    const cases = checks.filter(check => check.startsWith('e2e:'));
    for (const proof of cases) {
      const id = proof.slice(4);
      if (id === featureMapCaseId) continue;
      if (!/^[a-zA-Z0-9._-]+$/.test(id)) throw new Error('Invalid case ID');
      const spec = JSON.parse(git('show', mergeSha + ':e2e/cases/' + id + '.json'));
      if (spec.secrets?.length || (spec.environment && spec.environment !== 'local'))
        throw new Error('Requires separate protected environment for ' + proof);
    }
    const input: MergeTrialInput = {
      key: gateTrialKey, root, base: join(scratch, 'worktrees'), baseTip, mergeSha,
      changedFiles: [], boundOnly: true, proofs: cases, proofFiles: [], e2eProofs: cases,
      remote: { hosts: [] }, timeoutMs: gateLimitMs,
      environment: { PATH: '/usr/local/bin:/usr/bin:/bin', HOME: scratch },
    };
    const result = await trial(input);
    const failed = cases.filter(proof => {
      const entry = result.e2e?.find(e => e.proof === proof);
      return !entry || entry.deferred || caseFailed(entry);
    });
    if (result.build !== 'pass' || result.tests.failed.length || failed.length) {
      console.error('Candidate gate failed', ...(result.build === 'pass' ? [] : ['build']), ...result.tests.failed, ...failed);
      return 1;
    }
    console.log('Candidate gate passed', mergeSha, ...cases);
    return 0;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  candidateGate(process.argv[2], process.env).then(code => { process.exitCode = code; })
    .catch(error => { console.error(error.message); process.exitCode = 75; });
}
