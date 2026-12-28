// Concern: GY-3275 — a managed repository extends the trial image with its own toolchain.
// A repository may commit `mainworks.trial.Dockerfile`, whose `FROM` names the build arg
// `MAINWORKS_TRIAL_IMAGE`: it layers the repository's toolchain over the image Mainworks runs
// trials in. The merge writer builds it from the trial's base tip (and a head that edits the file
// from that head too, see runTrialAttempt) and caches the built image by the file's digest and the base
// image. For V3 the identity includes the configured project and every build input.
import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { mkdir, mkdtemp, stat, writeFile } from 'node:fs/promises';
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

/** V3 supplies an identity only when the recipe matches the trusted release. */
export interface CandidateTrialImage {
  repository?: string;
  onCleanup: (release: () => Promise<void>) => void;
  report: (line: string) => void;
}

const candidateLabel = 'org.mainworks.cache=v3-candidate-v1';
const candidateKey = 'org.mainworks.v3-trial-key';
type Docker = (args: string[]) => Promise<string>;

// Docker lists newest images first. Keep eight idle families plus every active
// user, including a trial between container runs or sending a warm image.
// The temporary build tag doubles as the user's reference until gate exit.
async function pruneCandidateImages(docker: Docker, namespace: string) {
  const tags = (await docker(['images', repositoryTrialImageRepository, '--filter', 'label=' + candidateLabel, '--format', '{{.Tag}}'])).split('\n');
  const active = new Set<string>();
  for (const tag of tags) {
    const use = /^v3-use-(\d+)-([1-9]\d*)-[0-9a-f]{12}-([0-9a-f]{64})$/.exec(tag);
    if (!use) continue;
    // Only the owner's PID namespace can establish that it has exited.
    if (use[1] === namespace) {
      try { process.kill(Number(use[2]), 0); }
      catch (error) {
        if ((error as NodeJS.ErrnoException).code === 'ESRCH') {
          await docker(['image', 'rm', repositoryTrialImageRepository + ':' + tag]).catch(() => {});
          continue;
        }
      }
    }
    active.add('v3-' + use[3]);
  }
  const idle = tags.filter(tag => /^v3-[0-9a-f]{64}$/.test(tag) && !active.has(tag));
  for (const tag of idle.slice(8)) await docker(['image', 'rm', repositoryTrialImageRepository + ':' + tag]).catch(() => {});
}

async function candidateImage(policy: CandidateTrialImage, docker: Docker, key: string, build: (tag: string, labels: string[]) => Promise<void>) {
  const published = repositoryTrialImageRepository + ':v3-' + key;
  const namespace = String((await stat('/proc/self/ns/pid')).ino);
  const use = repositoryTrialImageRepository + ':v3-use-' + namespace + '-' + process.pid + '-' + randomBytes(6).toString('hex') + '-' + key;
  const started = Date.now();
  return withHostLock(imageLock, async () => {
    let hit = false;
    if (policy.repository) {
      const inspected = await docker(['image', 'inspect', '--format', '{{ index .Config.Labels "' + candidateKey + '" }}', published]).catch(error => {
        // A daemon or transport error cannot authorize replacing a tag in use.
        if (/no such (image|object)/i.test(error.stderr ?? error.message)) return null;
        throw error;
      });
      hit = inspected !== null;
      if (inspected !== null && inspected.trim() !== key) throw new TrialRepositoryImageError('Mismatched V3 candidate image label');
    }
    try {
      if (hit) await docker(['tag', published, use]);
      else {
        // Publish only after the build has succeeded. Untrusted edits never
        // read or write the shared tag, even if a recipe becomes familiar.
        await build(use, ['--label', candidateLabel, '--label', candidateKey + '=' + key]);
        if (policy.repository) await docker(['tag', use, published]);
      }
    } catch (error) {
      await docker(['image', 'rm', use]).catch(() => {});
      throw error;
    }
    policy.onCleanup(() => withHostLock(imageLock, async () => {
      await docker(['image', 'rm', use]);
      await pruneCandidateImages(docker, namespace);
    }, { holder: 'a candidate image cleanup' }));
    policy.report('Candidate image ' + (hit ? 'hit' : policy.repository ? 'built' : 'transient') + ' ' + key + ' in ' + (Date.now() - started) + 'ms');
    return policy.repository ? published : use;
  }, { holder: 'a candidate image build' });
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
  candidateImage?: CandidateTrialImage;
  run: ChildRun;
  timeoutMs: number;
  log?: (line: string) => void;
  /** Called once a build actually starts (GY-2963: a slow build names where the trial is); a cached image starts no step. */
  onStep?: (step: string) => void;
}): Promise<string | null> {
  const git = (...args: string[]) => input.run('git', [...(input.candidateImage ? ['--no-replace-objects'] : []), '-C', input.root, ...args], { timeoutMs: input.timeoutMs });
  if (input.candidateImage) {
    if (!/^[0-9a-f]{40}(?:[0-9a-f]{24})?$/.test(input.tip)) throw new TrialRepositoryImageError('Expected an exact candidate commit');
    const recipe = await git('ls-tree', input.tip, '--', trialDockerfile);
    if (!recipe) return null;
    if (!/^100(644|755) blob /.test(recipe)) throw new TrialRepositoryImageError('Expected a regular trial Dockerfile');
  } else {
    try { await git('cat-file', '-e', `${input.tip}:${trialDockerfile}`); }
    catch { return null; }
  }
  const dockerfile = await git('show', `${input.tip}:${trialDockerfile}`);
  const base = trialImage();
  const docker = async (args: string[]) => input.run('docker', args, { env: dockerEnvironment(input.env, { DOCKER_HOST: 'unix:///var/run/docker.sock' }), timeoutMs: input.timeoutMs });
  let tag = repositoryTrialImageTag(input.root, base, dockerfile);
  let baseId: string | undefined;
  const inputs = ['v3/go.mod', 'v3/go.sum'];
  const known = knownToolchain(dockerfile);
  let contextId = '';
  if (known || input.candidateImage) {
    baseId = (await docker(['image', 'inspect', '--format', '{{.Id}}', base]).catch(() => '')).trim();
    if (!/^sha256:[0-9a-f]{64}$/.test(baseId)) throw new TrialRepositoryImageError('Missing immutable donor image ID');
  }
  if (known) {
    const tree = await git('ls-tree', '-r', input.tip, '--', ...inputs, '.dockerignore', trialDockerfile + '.dockerignore');
    for (const file of ['.dockerignore', trialDockerfile + '.dockerignore']) {
      if (tree.split('\n').some(line => line.endsWith('\t' + file))) inputs.push(file);
    }
    tag = toolchainTag(baseId!, tree, dockerfile);
    contextId = tree;
  } else if (input.candidateImage) {
    contextId = (await git('rev-parse', '--verify', input.tip + '^{tree}')).trim();
    if (!/^[0-9a-f]{40}(?:[0-9a-f]{24})?$/.test(contextId)) throw new TrialRepositoryImageError('Missing immutable build tree ID');
  }
  const build = async (tag: string, labels: string[]) => {
    const context = await mkdtemp(join(input.scratch, 'trial-image-'));
    input.onStep?.('install: repository image');
    input.log?.(`building ${trialDockerfile} of ${input.tip.slice(0, 12)} as ${tag} over ${base}`);
    // BuildKit resolves FROM as a named reference. Pin this build to the
    // inspected ID even if the configured trial tag moves while we wait.
    const pinned = baseId && `mainworks-trial-base:${randomUUID()}`;
    try {
      if (baseId && pinned) await docker(['tag', baseId, pinned]);
      if (known) {
        // Read exactly the blobs in the key, without checkout filters,
        // .gitattributes or unrelated candidate files.
        await mkdir(join(context, 'v3'));
        await writeFile(join(context, trialDockerfile), dockerfile);
        for (const path of inputs) {
          const contents = await git('cat-file', 'blob', `${input.tip}:${path}`);
          await writeFile(join(context, path), contents);
        }
      } else if (input.candidateImage) {
        // No linked worktree's .git file or disposable paths enter COPY.
        await git('--work-tree=' + context, 'restore', '--source=' + contextId, '--worktree', '--', '.');
        // The trusted recipe itself must not be transformed by candidate attributes.
        await writeFile(join(context, trialDockerfile), dockerfile);
      } else await input.run('git', ['-C', input.root, 'worktree', 'add', '--detach', context, input.tip], { timeoutMs: input.timeoutMs });
      await docker(['build', '--build-arg', `MAINWORKS_TRIAL_IMAGE=${pinned ?? base}`, '--file', join(context, trialDockerfile), '--tag', tag, ...labels, context]);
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
  };
  if (input.candidateImage) {
    const policy = input.candidateImage;
    const key = createHash('sha256').update(JSON.stringify([candidateLabel, policy.repository, baseId, contextId, dockerfile])).digest('hex');
    return candidateImage(policy, docker, key, build);
  }
  try { await docker(['image', 'inspect', tag]); return tag; } catch { /* not built yet: built below */ }
  let waited = false;
  return withHostLock(imageLock, async () => {
    if (waited) { try { await docker(['image', 'inspect', tag]); return tag; } catch { /* still not built */ } }
    await build(tag, known ? ['--label', toolchainLabel] : []);
    return tag;
  }, { holder: 'a repository trial image build', onWait: () => { waited = true; } });
}
