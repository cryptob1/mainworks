// Concern: GY-3275 — a managed repository extends the trial image with its own toolchain.
// A repository may commit `mainworks.trial.Dockerfile`, whose `FROM` names the build arg
// `MAINWORKS_TRIAL_IMAGE`: it layers the repository's toolchain over the image Mainworks runs
// trials in. The merge writer builds it from the trial's base tip (and a head that edits the file
// from that head too, see runTrialAttempt) and caches the built image by the file's digest and the base
// image, so two trials of one base build it once (a change the file does not name, a COPY the
// Dockerfile leaves untouched, rides a later edit of the file).
import { createHash, randomUUID } from 'node:crypto';
import { mkdir, mkdtemp, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { ChildRun } from '../child-runner.js';
import { dockerEnvironment } from '../compose-preview.js';
import { imageLock, withHostLock } from '../host-lock.js';
import { trialImage } from './trial-container.js';

/** The file a repository commits to extend the trial image; its `FROM` names the build arg `MAINWORKS_TRIAL_IMAGE`. */
export const trialDockerfile = 'mainworks.trial.Dockerfile';
/** Where a repository's extended trial image is tagged, beside the trial images the leftovers report already counts. */
export const repositoryTrialImageRepository = 'mainworks-trial-repo';
export const toolchainLabel = 'org.mainworks.cache=go-toolchain-v1';

/** The tag a repository's Dockerfile builds under: the digest of the file's content, the base image and the checkout naming the repository — so an edit of the file changes it and two repositories never share one. */
export const repositoryTrialImageTag = (repository: string, base: string, dockerfile: string) =>
  `${repositoryTrialImageRepository}:${createHash('sha256').update(`${repository}\0${base}\0${dockerfile}`).digest('hex').slice(0, 24)}`;

// Only this audited recipe has a known, complete COPY input set. An
// unfamiliar recipe stays checkout-scoped until its inputs are known.
export const knownToolchain = (file: string) =>
  createHash('sha256').update(file).digest('hex') === 'ea83bd12df21a2530779dcc1b26df6250e33d6dc162c9bb1eb99d8a984c642f0';

export function toolchainTag(baseId: string, tree: string, recipe: string) {
  if (!/^sha256:[a-f0-9]{64}$/.test(baseId) || !knownToolchain(recipe)) throw new Error('Unverified trial image inputs');
  for (const path of ['v3/go.mod', 'v3/go.sum']) {
    if (!tree.split('\n').some(line => /^100(644|755) blob /.test(line) && line.endsWith('\t' + path)))
      throw new Error('Missing regular build input ' + path);
  }
  return repositoryTrialImageTag('mainworks-go-toolchain-v1', baseId, recipe + '\0' + tree);
}

/** GY-3275: the repository's trial image could not be built — the trial host's Docker, not the head's: no verdict, not retried, and reported upstream like a fetch fault (GY-3249). */
const trialRepositoryImageFaultPrefix = `Trial-host fault: the trial host could not build the repository's trial image (${trialDockerfile}): `;
export class TrialRepositoryImageError extends Error {
  constructor(readonly detail: string) {
    super(`${trialRepositoryImageFaultPrefix}${detail}`);
    this.name = 'TrialRepositoryImageError';
  }
}

/**
 * The image this repository's trials run in (GY-3275): its `mainworks.trial.Dockerfile` at `tip`
 * built over the base trial image through the
 * build arg `MAINWORKS_TRIAL_IMAGE` and tagged by the file's digest and the base image, so a second
 * trial of the same base reuses the built image (`docker image inspect`). A repository that commits
 * no file runs the standard image (null) and nothing is built. A build that fails throws
 * `TrialRepositoryImageError`: the trial host's fault for the base tip, the head's own for its edit.
 */
export async function repositoryTrialImage(input: {
  /** The coordinator checkout whose object store holds the tip. */
  root: string;
  /** The commit the Dockerfile and its build context are read from: the base tip, or a head that edits the file. */
  tip: string;
  /** The trial's scratch, where the build's context worktree goes. */
  scratch: string;
  /** The trial's environment: the docker client resolves on its PATH, as the Compose services' does. */
  env: Record<string, string>;
  run: ChildRun;
  timeoutMs: number;
  log?: (line: string) => void;
  /** Called once a build actually starts (GY-2963: a slow build names where the trial is); a cached image starts no step. */
  onStep?: (step: string) => void;
}): Promise<string | null> {
  try { await input.run('git', ['-C', input.root, 'cat-file', '-e', `${input.tip}:${trialDockerfile}`], { timeoutMs: input.timeoutMs }); }
  catch { return null; }
  const dockerfile = String(await input.run('git', ['-C', input.root, 'show', `${input.tip}:${trialDockerfile}`], { timeoutMs: input.timeoutMs }));
  const base = trialImage();
  const docker = (args: string[]) => input.run('docker', args, { env: dockerEnvironment(input.env, { DOCKER_HOST: 'unix:///var/run/docker.sock' }), timeoutMs: input.timeoutMs });
  let tag = repositoryTrialImageTag(input.root, base, dockerfile);
  let baseId: string | undefined;
  const inputs = ['v3/go.mod', 'v3/go.sum'];
  if (knownToolchain(dockerfile)) {
    const tree = String(await input.run('git', ['-C', input.root, 'ls-tree', '-r', input.tip, '--', ...inputs, '.dockerignore', trialDockerfile + '.dockerignore'], { timeoutMs: input.timeoutMs }));
    for (const file of ['.dockerignore', trialDockerfile + '.dockerignore']) {
      if (tree.split('\n').some(line => line.endsWith('\t' + file))) inputs.push(file);
    }
    baseId = String(await docker(['image', 'inspect', '--format', '{{.Id}}', base])).trim();
    tag = toolchainTag(baseId, tree, dockerfile);
  }
  try { await docker(['image', 'inspect', tag]); return tag; } catch { /* not built yet: built below */ }
  let waited = false;
  return withHostLock(imageLock, async () => {
    if (waited) { try { await docker(['image', 'inspect', tag]); return tag; } catch { /* still not built */ } }
    const context = await mkdtemp(join(input.scratch, 'trial-image-'));
    input.onStep?.('install: repository image');
    input.log?.(`building ${trialDockerfile} of ${input.tip.slice(0, 12)} as ${tag} over ${base}`);
    // BuildKit resolves FROM as a named reference. Pin this build to the
    // inspected ID even if the configured trial tag moves while we wait.
    const pinned = baseId && `mainworks-trial-base:${randomUUID()}`;
    try {
      if (baseId && pinned) {
        // Read exactly the blobs in the key, without checkout filters,
        // .gitattributes or unrelated candidate files.
        await mkdir(join(context, 'v3'));
        await writeFile(join(context, trialDockerfile), dockerfile);
        for (const path of inputs) {
          const contents = await input.run('git', ['-C', input.root, 'cat-file', 'blob', `${input.tip}:${path}`], { timeoutMs: input.timeoutMs });
          await writeFile(join(context, path), contents);
        }
        await docker(['tag', baseId, pinned]);
      } else await input.run('git', ['-C', input.root, 'worktree', 'add', '--detach', context, input.tip], { timeoutMs: input.timeoutMs });
      await docker(['build', '--build-arg', `MAINWORKS_TRIAL_IMAGE=${pinned ?? base}`, '--file', join(context, trialDockerfile), '--tag', tag, ...(pinned ? ['--label', toolchainLabel] : []), context]);
      return tag;
    } catch (error) {
      if ((error as { timedOut?: boolean }).timedOut) throw error; // the trial's deadline ended it, not the Dockerfile
      const failed = error as { stdout?: unknown; stderr?: unknown; message?: string };
      const output = `${failed.stdout ?? ''}${failed.stderr ?? ''}`.trim().slice(-600) || failed.message || String(error);
      throw new TrialRepositoryImageError(output);
    } finally {
      if (pinned) {
        try { await docker(['image', 'rm', pinned]); } catch { /* best effort */ }
      } else {
        try { await input.run('git', ['-C', input.root, 'worktree', 'remove', '--force', context], { timeoutMs: input.timeoutMs }); } catch { /* the context goes with the trial's scratch anyway */ }
        try { await input.run('git', ['-C', input.root, 'worktree', 'prune'], { timeoutMs: input.timeoutMs }); } catch { /* best effort */ }
      }
    }
  }, { holder: 'a repository trial image build', onWait: () => { waited = true; } });
}
