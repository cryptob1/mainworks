import { legacyPrefix } from '../../bin/legacy-names.mjs';
// Concern: a merge trial's environment — the credential-free child environment and confinement, temporary and checkout roots, the kept base build, the repository's declared checks, and one attempt's host, image, install and build steps.
import { randomUUID } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, realpathSync, statfsSync } from 'node:fs';
import { chmod, cp, mkdir, mkdtemp, readdir, readFile, readlink, realpath, rm, stat, symlink, utimes, writeFile } from 'node:fs/promises';
import { availableParallelism, homedir, tmpdir } from 'node:os';
import { basename, delimiter, dirname, join, matchesGlob, relative, isAbsolute, resolve } from 'node:path';
import { inheritedVariables } from '../child-runner.js';
import { allocateSessionCheckout, removeTree, verifyWorktreeRoot, volatileFilesystem, type FilesystemProbe } from '../install/worktree-root.js';
import { isolatedTestEnvironment, npmCiEnvironment } from '../cli/test-isolation.js';
import { affectedPackages, affectedPackagesFrom, buildArgv, buildStepFailure, declaredBuildArgvFromText, installArgv, packageManager, packageManagerFrom } from '../package-manager.js';
import { pinnedNodePath } from '../node-pin.js';
import { readTempOwner, tempOwnerGone, tempOwnerMarker, writeTempOwner } from '../tmp-reclaim.js';
import { clearTrialCheckout, keptBuildPlacePrefix, keptPlaceEntry, reclaimTrialCheckouts, trialCheckoutPrefix } from './trial-checkouts.js';
import { machineName } from '../model/machine-load.js';
import { assertIsolatableHostControlEndpoints, bwrapOnPath, credentialMaskWords, hostFilesystemWords, hostProcessLaunchTargets, processLaunchMaskWords } from '../master/confinement.js';
import { socketConfinementWords } from '../master/socket-confinement.js';
import { configHome } from '../install/secrets.js';
import { trialContainerBoundary, trialContainerDependencies, trialImage } from './trial-container.js';
import { commitDependencies, dependencyKey, warmDependencies } from './trial-caches.js';
import { shellQuote } from '../shell-quote.js';
import { supportsCheckImages, supportsNetworkedE2e } from '../host-shim.js';
import { HostDroppedError, isOverloadedHost, overloadedHostReason, readShardHosts, recordHeatFallback, rereadHotHosts, shardSshSession, type ShardSshSession, realFreeCores, remoteShardSession, shardHosts, underHeatLimit, readyHost, hostNotReadyReason, type HostReading } from './remote-shards.js';
import { repositoryTrialImage, trialDockerfile, TrialRepositoryImageError } from './repository-trial-image.js';
import { checkServiceVariables, startCheckServices, tcpAcceptProbe, type CheckServices } from '../compose-preview.js';
import { diskFloorBytes, gateTrialKey, trialLoad, trialStartOwner } from './trial-load.js';
import { setting } from '../setting.js';
import { stateDirectory } from '../install/layout.js';
import { errorMessage, networkPoolFault, type Ended } from './trial-log.js';
import { type TrialAttempt } from './trial-attempt-log.js';
import type { TrialRun } from './trial.js';
import { mergeGateSchema } from '../model-boundary/delivery-policy.js';
import { configFile, configPath, readConfig } from '../model/repository-policy.js';
import type { GateCheck } from '../model/delivery-policy.js';

const dropOwned = async (directory: string) => { await rm(directory, { recursive: true, force: true }).catch(() => {}); await rm(tempOwnerMarker(directory), { force: true }).catch(() => {}); };

/**
 * The variables a trial child never sees by name, besides every MAINWORKS_* (or earlier-prefix) and HERDR_* one and
 * every credential-bearing name (`credentialTrialVariable`): the gh/ssh helpers, and the host's
 * temporary-directory overrides (GY-1549: the loop's systemd unit inherits TMPDIR=/var/tmp from
 * environment.d). runTrial sets its own in their place (`trialTemporaryRoot`).
 */
export const withheldTrialVariables = ['GH_CONFIG_DIR', 'GH_TOKEN', 'GITHUB_TOKEN', 'SSH_AUTH_SOCK', 'GIT_SSH_COMMAND', 'CODEX_HOME', 'CLAUDE_CONFIG_DIR', 'TMPDIR', 'TMP', 'TEMP'] as const;
/**
 * Whether a variable name is credential-bearing and must not reach the trial child (GY-1548): the
 * named helpers above, plus any name carrying a token, secret, password, private key, API key,
 * access key or credential (so AWS_SECRET_ACCESS_KEY, NPM_TOKEN and the like never ride into the
 * child or its diagnostic record when a runner echoes its environment).
 */
export const credentialTrialVariable = (name: string) =>
  (withheldTrialVariables as readonly string[]).includes(name)
  || /(?:TOKEN|SECRET|PASSWORD|PASSWD|PRIVATE_KEY|API_KEY|ACCESS_KEY|CREDENTIAL)/i.test(name);
/** The trial child's environment: the isolated test one, with every credential and Mainworks control removed and git's global configuration off. */
export function trialEnvironment(environment: NodeJS.ProcessEnv = process.env): Record<string, string> {
  const kept = Object.fromEntries(Object.entries(isolatedTestEnvironment(environment)).filter(([name]) => !new RegExp(`^(${legacyPrefix}_|MAINWORKS_|HERDR_|LC_)`).test(name) && name !== 'LANG' && !credentialTrialVariable(name)));
  // Use the running Node installation before host version-manager shims: the trial's empty
  // home intentionally cannot supply the host's mise trust/configuration to those shims.
  // The private image supplies C.UTF-8, not the service manager's host locales.
  // Normalize every inherited category before builds, tests and E2E start.
  return { ...kept, LANG: 'C.UTF-8', LC_ALL: 'C.UTF-8', PATH: [dirname(process.execPath), kept.PATH].filter(Boolean).join(delimiter), GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null' };
}

/**
 * GY-2997: the trial child's home and caches belong to its allocation. The
 * installed Chromium lives in the read-only image, while its profiles use scratch. Preserve
 * explicit host mise resolution for launcher tooling; candidate commands use the
 * private container's toolchain without mounting the host home.
 */
export function trialHomeVariables(home: string, host: NodeJS.ProcessEnv = process.env, installedBrowsers = existsSync('/etc/mainworks-trial')): Record<string, string> {
  const shared: Record<string, string> = {};
  for (const [kind, base, fallback] of [
    ['CONFIG', 'XDG_CONFIG_HOME', '.config'], ['CACHE', 'XDG_CACHE_HOME', '.cache'],
    ['DATA', 'XDG_DATA_HOME', '.local/share'], ['STATE', 'XDG_STATE_HOME', '.local/state'],
  ] as const) {
    const name = `MISE_${kind}_DIR`;
    const directory = host[base] ?? (host.HOME ? join(host.HOME, fallback) : undefined);
    if (host[name] !== undefined) shared[name] = host[name];
    else if (directory) shared[name] = join(directory, 'mise');
  }
  return { ...shared, npm_config_cache: join(home, '.npm'), PLAYWRIGHT_BROWSERS_PATH: installedBrowsers ? '/opt/mainworks-browsers' : join(home, '.cache', 'ms-playwright'), HOME: home, XDG_CONFIG_HOME: join(home, '.config'), XDG_CACHE_HOME: join(home, '.cache'), XDG_DATA_HOME: join(home, '.local', 'share'), XDG_STATE_HOME: join(home, '.local', 'state') };
}
/** GY-3269: the operator's gh config directory (GH_CONFIG_DIR, else XDG_CONFIG_HOME/gh, else ~/.config/gh) — the gh login that, under --push-auth gh, is itself the merge writer's credential, and is no trial's to read even when a deploy key is. */
export const ghConfigDirectory = (environment: NodeJS.ProcessEnv = process.env) =>
  environment.GH_CONFIG_DIR || join(environment.XDG_CONFIG_HOME || join(environment.HOME ?? homedir(), '.config'), 'gh');
/** GY-2997: what a trial child must not read by its absolute path: the operator config home (coordinator credentials, the deploy key's default place), the operator's gh config directory (the gh login), the deploy key wherever it is configured, and the loop's runtime directory (its session bus and sockets). */
export const trialHiddenPaths = (credentialFile: string | undefined, environment: NodeJS.ProcessEnv = process.env, uid = process.getuid?.()): string[] =>
  [...new Set([configHome(setting('CONFIG_HOME', environment)), ghConfigDirectory(environment), credentialFile, environment.XDG_RUNTIME_DIR, uid === undefined ? undefined : `/run/user/${uid}`].filter((path): path is string => !!path && isAbsolute(path)))];
/**
 * The bubblewrap words every trial child runs under: a read-only host, private devices and
 * scratch, host launch sockets hidden, credential masks, then only the trial's allocated
 * directories bound writable. The child sees only
 * its own processes and dies with the runner, so a killed trial leaves nothing behind.
 */
export function trialConfinement(hidden: readonly string[], reexposed: readonly (string | null)[], bwrap = bwrapOnPath() ?? 'bwrap', readable: readonly string[] = [], environment: NodeJS.ProcessEnv = process.env): string[] {
  const masks = credentialMaskWords({ configHome: '', extraPaths: hidden, own: [], cli: [] }, []);
  const binds = [...new Set(reexposed.filter((path): path is string => !!path && existsSync(path)).map(path => realpathSync(path)))];
  // Its own PID namespace and a fresh /proc, so no host process's /proc/<pid>/root leads back past the masks.
  const scratch = binds.at(-1);
  if (!scratch) throw new Error('A trial sandbox requires an allocated writable directory');
  // Keep the short allocated temporary path in the child: nested trials and cleanup
  // must refer to their own allocation, including through the namespace aliases.
  return [bwrap, '--die-with-parent', ...hostFilesystemWords(scratch, environment, binds),
    ...masks, ...readable.filter(existsSync).map(path => realpathSync(path)).flatMap(path => ['--ro-bind', path, path]),
    ...binds.flatMap(path => ['--bind', path, path]),
    ...processLaunchMaskWords({ ...hostProcessLaunchTargets(undefined, environment), secretsBus: null }, []), '--',
    ...socketConfinementWords(binds)];
}

export const trialLookupEntries = ['node_modules', '.git', 'package.json'] as const;
export const durableTemporaryRoot = (home = homedir()) => join(home, '.gy', 'tmp');
export const trialTemporaryRoots = (own = tmpdir(), home = homedir()): string[] => [...new Set(['/tmp', own, durableTemporaryRoot(home)])];
export function lookupPoisoned(directory: string, exists: (path: string) => boolean = existsSync): boolean {
  for (let at = directory; ; at = dirname(at)) {
    if (trialLookupEntries.some(entry => exists(join(at, entry)))) return true;
    if (dirname(at) === at) return false;
  }
}
export const trialTemporaryRoot = (sessionDirectory: string, roots: readonly string[] = trialTemporaryRoots(), exists: (path: string) => boolean = existsSync,
  volatile: (path: string) => string | null = volatileFilesystem) =>
  roots.find(root => exists(root) && !volatile(root) && !lookupPoisoned(root, exists)) ?? sessionDirectory;
export function trialTemporaryRootReport(root: string, { roots = trialTemporaryRoots(), exists = existsSync, volatile = volatileFilesystem,
  size = path => { try { const info = statfsSync(path); return Number(info.blocks) * Number(info.bsize); } catch { return null; } } }: {
  roots?: readonly string[]; exists?: (path: string) => boolean; volatile?: (path: string) => string | null; size?: (path: string) => number | null } = {}) {
  const floor = diskFloorBytes({ run: (() => { try { return JSON.parse(readFileSync(join(stateDirectory(root), 'master.json'), 'utf8')).run ?? {}; } catch { return {}; } })() });
  const chosen = trialTemporaryRoot('the trial session directory', roots, exists, volatile);
  const skipped = roots.filter(path => exists(path) && volatile(path)).map(path => `${path} is a ${volatile(path)}, so trials do not use it`);
  const bytes = exists(chosen) ? size(chosen) : null;
  const fits = bytes === null || bytes >= floor;
  return { path: chosen, skipped, status: fits ? 'pass' as const : 'fail' as const,
    ...(fits ? {} : { fix: `${chosen} holds ${(bytes! / 1e9).toFixed(1)} GB in all, under the ${(floor / 1e9).toFixed(1)} GB disk floor, so trials there would wait forever: move ${durableTemporaryRoot()} to a larger durable volume, or lower run.diskFloorGb in .mainworks/master.json` }) };
}
export const trialCheckoutRoots = (home = homedir()): string[] => [join(home, '.gy', 'trials')];
export const trialExcludedRoots = (own = tmpdir(), home = homedir()): string[] => [...new Set(['/tmp', '/var/tmp', own, durableTemporaryRoot(home)])];
const within = (path: string, root: string) => { const to = relative(root, path); return to === '' || !to.startsWith('..') && !isAbsolute(to); };
export async function trialCheckoutRoot(roots: readonly string[], minFreeBytes: number, probe?: FilesystemProbe, excluded: readonly string[] = trialExcludedRoots(),
  reclaim: (root: string) => Promise<string[]> = reclaimTrialCheckouts): Promise<string | null> {
  for (const root of roots) {
    if (excluded.some(temporary => within(root, temporary))) continue;
    try {
      const taking = reclaim(root);
      const choose = async (): Promise<string | null> => {
        await verifyWorktreeRoot(root, { minFreeBytes, ...(probe ? { probe } : {}) });
        await mkdir(root, { recursive: true });
        return lookupPoisoned(root) ? null : root;
      };
      const first = await choose().catch(() => null);
      if (first) return first;
      await taking.catch(() => []);
      const retried = await choose().catch(() => null);
      if (retried) return retried;
    } catch { /* the next root */ }
  }
  return null;
}
export const trialTemporaryPrefix = 'gy-t';
/** GY-3589/GY-3640: commit-keyed kept built tree under the trial worktree root, reused across passes. */
const keptBaseBuildPrefix = 'mainworks-base-build-';
export const keptBuildLimit = 4;
export const keptBaseBuild = (base: string, sha: string) => join(base, `${keptBaseBuildPrefix}${sha.toLowerCase()}`);
export const keptBaseBuildMarker = (directory: string) => `${directory}.built`;
export const keptBaseBuildSha = (name: string): string | null =>
  new RegExp(`^${keptBaseBuildPrefix}([0-9a-f]{40})(?:\\.built|(?:\\.lock|\\.use-[0-9a-f-]+)(?:\\.owner)?)?$`).exec(name)?.[1] ?? null;
const ownerLive = async (directory: string) => { const owner = await readTempOwner(directory).catch(() => null); return !owner || !tempOwnerGone(owner); };
const lockLive = async (entry: string) => existsSync(`${entry}.lock`) && await ownerLive(`${entry}.lock`);
const claimKeptUse = async (entry: string) => {
  const use = `${entry}.use-${randomUUID()}`;
  try { await mkdir(use, { recursive: true }); await writeTempOwner(use); } catch (error) { await dropOwned(use); throw error; }
  return { use, release: () => dropOwned(use) };
};
const takeKeptLock = async (entry: string): Promise<string | null> => {
  const lock = `${entry}.lock`;
  try { await mkdir(lock); }
  catch (error) {
    if ((error as NodeJS.ErrnoException).code !== 'EEXIST' || await ownerLive(lock)) return null;
    await dropOwned(lock);
    try { await mkdir(lock); } catch { return null; }
  }
  await writeTempOwner(lock).catch(() => {});
  return lock;
};
async function keptBuildUses(entry: string, own: string | null = null): Promise<string[]> {
  const live: string[] = [];
  for (const name of await readdir(dirname(entry)).catch(() => [] as string[])) {
    const use = join(dirname(entry), name);
    if (!name.startsWith(`${basename(entry)}.use-`) || name.endsWith('.owner') || use === own) continue;
    if (await ownerLive(use)) live.push(use);
    else await dropOwned(use);
  }
  return live;
}
/** GY-3679: hold commit `sha`'s kept built tree for a preview, or null if not built and idle. */
export async function useKeptBaseBuild(base: string, sha: string): Promise<{ tree: string; release(): Promise<void> } | null> {
  const entry = keptBaseBuild(base, sha);
  if (!existsSync(keptBaseBuildMarker(entry))) return null;
  const held = await claimKeptUse(entry);
  if (!existsSync(keptBaseBuildMarker(entry)) || await lockLive(entry)) { await held.release(); return null; }
  return { tree: await realpath(entry), release: held.release };
}
const keptLockWaiters = new Map<string, Set<() => void>>();
const notifyKeptLock = (entry: string) => { const set = keptLockWaiters.get(entry); if (!set) return; keptLockWaiters.delete(entry); for (const wake of set) wake(); };
const waitKeptLock = (entry: string, signal?: AbortSignal) => new Promise<void>(resolve => {
  const set = keptLockWaiters.get(entry) ?? keptLockWaiters.set(entry, new Set()).get(entry)!, done = () => { clearTimeout(timer); signal?.removeEventListener('abort', done); set.delete(done); if (!set.size) keptLockWaiters.delete(entry); resolve(); };
  set.add(done); const timer = setTimeout(done, 500); signal?.addEventListener('abort', done, { once: true });
});
export async function acquireKeptBaseBuild(options: {
  base: string; sha: string; entry: string; needsExclusive: boolean; deadline: number; now: () => number; signal?: AbortSignal;
  nearRoot: () => Promise<string | null>; gitAt: (cwd: string, args: string[], signal?: AbortSignal) => Promise<string>; gitRoot: (args: string[], signal?: AbortSignal) => Promise<string>;
  onTimeout: (detail: string) => Error; onWait?: () => void;
}): Promise<{ tree: string; reused: boolean; releaseLock(): Promise<void>; releaseUse(): Promise<void> } | null> {
  const { base, sha, entry, needsExclusive, deadline, now, signal, nearRoot, gitAt, gitRoot, onTimeout, onWait } = options;
  const takeBack = async (target: string) => {
    await rm(keptBaseBuildMarker(target), { force: true }).catch(() => {});
    const tree = await readlink(target).catch(() => target);
    try { await gitRoot(['worktree', 'remove', '--force', tree]); } catch { /* not registered or gone */ }
    await removeTree(tree === target ? tree : dirname(tree)).catch(() => {});
    if (tree !== target) await rm(keptPlaceEntry(dirname(tree)), { force: true }).catch(() => {});
    await rm(target, { recursive: true, force: true }).catch(() => {});
  };
  const shas = new Set((await readdir(base).catch(() => [] as string[])).flatMap(name => { const found = keptBaseBuildSha(name); return found && found !== sha ? [found] : []; }));
  const idle: { entry: string; usedAt: number }[] = [];
  for (const other of shas) {
    const target = keptBaseBuild(base, other);
    if (await lockLive(target) || (await keptBuildUses(target)).length) continue;
    idle.push({ entry: target, usedAt: await stat(keptBaseBuildMarker(target)).then(found => found.mtimeMs, () => 0) });
  }
  for (const { entry: target } of [...idle.filter(tree => tree.usedAt).sort((a, b) => b.usedAt - a.usedAt).slice(keptBuildLimit), ...idle.filter(tree => !tree.usedAt)]) {
    await takeBack(target);
    await dropOwned(`${target}.lock`);
  }
  let lock: string | null = null, heldUse: { use: string; release: () => Promise<void> } | null = null, reused = false;
  const releaseLock = async () => { if (!lock) return; const held = lock; lock = null; await dropOwned(held); notifyKeptLock(entry); };
  const releaseUse = async () => { if (heldUse) await heldUse.release(); heldUse = null; };
  const ready = async () => {
    if (!existsSync(keptBaseBuildMarker(entry)) || (lock === null && await lockLive(entry))) return false;
    try { return (await gitAt(entry, ['rev-parse', 'HEAD'])).trim().toLowerCase() === sha && (await gitAt(entry, ['status', '--porcelain'])).trim() === ''; }
    catch { return false; }
  };
  try {
    for (;;) {
      if (!needsExclusive && existsSync(keptBaseBuildMarker(entry)) && !await lockLive(entry)) {
        heldUse = await claimKeptUse(entry);
        if (await ready()) { reused = true; break; }
        await releaseUse();
      }
      if ((lock = await takeKeptLock(entry))) {
        if (!needsExclusive && await ready()) { heldUse = await claimKeptUse(entry); await releaseLock(); reused = true; break; }
        if ((await keptBuildUses(entry)).length) { await releaseLock(); return null; }
        heldUse = await claimKeptUse(entry);
        if (await ready()) { if (!needsExclusive) await releaseLock(); reused = true; break; }
        await takeBack(entry);
        const near = await nearRoot();
        if (near) await symlink(join(await mkdtemp(join(near, keptBuildPlacePrefix)), 'checkout'), entry);
        await gitRoot(['worktree', 'add', '--detach', near ? await readlink(entry) : entry, sha], signal);
        break;
      }
      if (now() >= deadline) throw onTimeout(`waited for another pass to build ${sha.slice(0, 12)}`);
      signal?.throwIfAborted();
      onWait?.(); await waitKeptLock(entry, signal);
    }
    const tree = await realpath(entry);
    if (basename(dirname(tree)).startsWith(keptBuildPlacePrefix)) await writeFile(keptPlaceEntry(dirname(tree)), entry).catch(() => {});
    if (reused) { const at = new Date(); await utimes(keptBaseBuildMarker(entry), at, at).catch(() => {}); }
    return { tree, reused, releaseLock, releaseUse };
  } catch (error) { await releaseLock(); await releaseUse(); throw error; }
}
export const trialTemporaryMode = 0o1700;
export const trialTemporaryVariables = (directory: string) => ({ TMPDIR: directory, TMP: directory, TEMP: directory, TURBO_CACHE_DIR: join(directory, 'turbo') });

export const noTestCheckConfigured = 'no test check configured';
export type TrialCheckDeclaration = Pick<GateCheck, 'check' | 'command' | 'paths' | 'selection' | 'services'>;
export type RepositoryTrialCheck = { check: string; argv: string[]; paths?: string[]; selection?: GateCheck['selection']; services?: GateCheck['services'] };
export const checkCommandArgv = (command: string): string[] | null => {
  const parts = command.trim().split(/\s+/).filter(Boolean);
  return parts.length ? parts : null;
};
export function declaredPreMerge(text: string, file: string = configFile): { preMerge: TrialCheckDeclaration[] | null } | { refusal: string } {
  let config: { delivery?: { mergeGate?: { preMerge?: unknown } } };
  try { config = JSON.parse(text); } catch (error) { return { refusal: `${file} is not valid JSON: ${error instanceof Error ? error.message : String(error)}` }; }
  const declared = config?.delivery?.mergeGate?.preMerge;
  if (declared === undefined || declared === null) return { preMerge: null };
  const parsed = mergeGateSchema.shape.preMerge.safeParse(declared);
  if (!parsed.success) return { refusal: `${file} delivery.mergeGate.preMerge is invalid: ${parsed.error.issues.slice(0, 3).map(issue => `${issue.path.join('.')}: ${issue.message}`).join('; ')}` };
  for (const entry of parsed.data) {
    if (!entry.selection) continue;
    if (!checkCommandArgv(entry.selection.command)) return { refusal: `${file} check ${entry.check} declares an empty selection command` };
    try { new RegExp(entry.selection.pattern); } catch { return { refusal: `${file} check ${entry.check} declares selection pattern ${JSON.stringify(entry.selection.pattern)}, which is no regular expression` }; }
  }
  return { preMerge: parsed.data };
}
export function repositoryTrialChecks(input: { preMerge?: readonly TrialCheckDeclaration[] | null; scripts?: Record<string, unknown> | null; manager?: { test: string[]; run: string[] } }): RepositoryTrialCheck[] {
  const fromPolicy = (input.preMerge ?? [])
    .filter(entry => entry.command && !/^(?:build|compile)$/i.test(entry.check))
    .flatMap(entry => {
      const argv = checkCommandArgv(entry.command!);
      return argv ? [{ check: entry.check, argv, ...(entry.paths ? { paths: entry.paths } : {}), ...(entry.selection ? { selection: entry.selection } : {}), ...(entry.services ? { services: entry.services } : {}) }] : [];
    });
  if (fromPolicy.length) return fromPolicy;
  const scripts = input.scripts ?? {}, fallback: RepositoryTrialCheck[] = [];
  const { test, run } = input.manager ?? { test: ['npm', 'test'], run: ['npm', 'run'] };
  if (typeof scripts.test === 'string') fallback.push({ check: 'test', argv: test });
  if (typeof scripts.typecheck === 'string') fallback.push({ check: 'typecheck', argv: [...run, 'typecheck'] });
  if (typeof scripts['test:browser'] === 'string') fallback.push({ check: 'test:browser', argv: [...run, 'test:browser'] });
  return fallback;
}
export function trialTestGateStatus(root: string): { configured: true; via: 'checks'; checks: string[] } | { configured: false; detail: typeof noTestCheckConfigured } {
  let preMerge: TrialCheckDeclaration[] | null = null, scripts: Record<string, unknown> | null = null;
  try { preMerge = (JSON.parse(readFileSync(configPath({ existsSync }, { join }, root), 'utf8')) as { delivery?: { mergeGate?: { preMerge?: TrialCheckDeclaration[] } } }).delivery?.mergeGate?.preMerge ?? null; } catch { /* absent */ }
  try { scripts = (JSON.parse(readFileSync(join(root, 'package.json'), 'utf8')) as { scripts?: Record<string, unknown> }).scripts ?? null; } catch { /* absent */ }
  const checks = repositoryTrialChecks({ preMerge, scripts });
  return checks.length ? { configured: true, via: 'checks', checks: checks.map(entry => entry.check) } : { configured: false, detail: noTestCheckConfigured };
}
/** runTrialAttempt's environment: hosts, checkout, kept base build, image, install and build, and services. */
export function trialAttemptEnvironment(a: TrialAttempt) {
  const makeGate = () => { let wait: Promise<void> | null = null; return async (fn: () => Promise<void>) => { while (wait) await wait; let done!: () => void; wait = new Promise<void>(resolve => { done = resolve; }); try { await fn(); } finally { wait = null; done(); } }; };
  const readHostsFor = (transport: ShardSshSession, cores = a.cpu.cores(), hostsFile?: string) =>
    (named: readonly string[]) => (a.input.remote?.read ?? ((targets, shared) => readShardHosts(targets, a.run, cores, shared, hostsFile)))(named, transport);
  const rereadHot = (readHosts: (named: readonly string[]) => Promise<HostReading[]>, initial: readonly HostReading[], eligible?: (reading: HostReading) => boolean) =>
    rereadHotHosts(initial, async named => (await readHosts(named)).slice(1), { delayMs: a.input.remote?.heatRereadMs, sleep: a.input.remote?.heatSleep, ...(eligible ? { eligible } : {}), signal: a.signal });
  const readRemoteHost = async (transport: ShardSshSession, target: string, shortHost: string, extra?: (reading: HostReading) => string | null): Promise<{ reading: HostReading } | { why: string }> => {
    const reading = (await readHostsFor(transport)([target]))[1];
    const why = !reading ? 'away' : !readyHost(reading) ? hostNotReadyReason(reading) : extra?.(reading) ?? null;
    if (!why) return { reading: reading! };
    if (reading && isOverloadedHost(reading)) a.input.onTiming?.(`placement: skipped ${shortHost} (${overloadedHostReason(reading)})`, 0);
    return { why };
  };
  const openRemoteSession = (transport: ShardSshSession | undefined, hosts: HostReading[], extra: Partial<Parameters<typeof remoteShardSession>[0]> = {}) =>
    remoteShardSession({ root: a.input.root, sha: a.input.mergeSha, baseTip: a.input.baseTip, image: a.runImage ?? trialImage(), run: a.run, deadline: a.deadline, signal: a.signal, transport, hosts, onWait: a.imageWait, silenceMs: a.input.remote?.silenceMs, silencePollMs: a.input.remote?.silencePollMs, hostsFile: a.input.remote?.hostsFile,
      withHostStep: (target, body) => a.hostSteps.run(target, a.stepLabel, body), ...extra });
  const recordHeat = (kind: 'check' | 'shard', count: number, hosts: string[]) =>
    recordHeatFallback(a.input.root, { kind, count, at: new Date().toISOString(), hosts }).catch(() => {});
  const initDependencyCache = async (chosenImage: string, withWarm: boolean) => {
    if (!a.input.caches) return;
    const lockfile = await a.gitShow('package-lock.json').catch(() => a.gitShow('pnpm-lock.yaml')).catch(() => null);
    if (lockfile === null) return;
    a.caches = resolve(a.input.root, (await a.gitRoot(['rev-parse', '--git-common-dir'])).trim());
    a.dependencies = dependencyKey(chosenImage, lockfile);
    if (withWarm) a.warm = warmDependencies(a.caches, a.dependencies);
  };
  const enterKeptTree = async (): Promise<boolean> => {
    a.e2eOverlay = a.input.e2eProofs?.length ? await a.diffFromE2e(a.input.root, ['e2e/', 'tests/']) : [];
    a.proofOverlay = await a.editedProofFiles(a.input.root);
    a.needsExclusive = a.e2eOverlay.length > 0 || a.proofOverlay.length > 0;
    let waited = false; const held = await acquireKeptBaseBuild({ base: a.input.base, sha: a.keptSha!, entry: a.keptEntry!, needsExclusive: a.needsExclusive, deadline: a.deadline, now: a.now, signal: a.signal, nearRoot: a.nearCheckoutRoot, gitAt: a.gitAt, gitRoot: a.gitRoot, onTimeout: detail => a.timeoutError('install', detail), onWait: () => { if (!waited) { waited = true; a.input.onStep?.('waiting for base build'); } } });
    if (waited) a.input.onStep?.(a.stepLabel);
    if (!held) { a.needsExclusive = false; a.e2eOverlay = []; a.proofOverlay = []; return false; }
    ({ tree: a.worktree, reused: a.reused, releaseLock: a.releaseKeptLock, releaseUse: a.releaseKeptUse } = held);
    a.kept = a.worktree;
    return true;
  };
  const clear = async (directory: string) => {
    if (directory === a.place) return clearTrialCheckout(directory);
    try { await removeTree(directory); } finally { await rm(tempOwnerMarker(directory), { force: true }).catch(() => {}); }
  };
  // GY-4176: acquire a Lead heavy-job slot only for local-only parts or host-drop fallbacks of a remote trial.
  const withLocalFallbackSlot = async <T>(step: string, part: () => Promise<T>): Promise<T> => {
    if (!a.input.trialHost) return part();
    const slots = await import('../master/verification-slots.js');
    await a.slotGate(async () => {
      if (a.localFallbackSlotDepth > 0) { a.localFallbackSlotDepth++; return; }
      a.localFallbackPreviousStep = a.stepLabel;
      const directory = a.input.slotsDirectory ?? setting(slots.slotsDirectoryVariable);
      if (directory) {
        a.localFallbackSlot = a.input.keepGoing ? await slots.takeIdleSlot(directory, a.input.localSlot ?? 'builder trial check', setting(slots.projectVariable), a.signal, undefined,
          { onWait: line => { if (!a.hostYielded && a.input.yieldHost) { a.hostYielded = true; a.input.yieldHost.release(line); } } }) : await slots.acquireVerificationSlot({
          directory, label: a.input.localSlot ?? slots.testMergeLabel(a.input.key ?? a.input.mergeSha.slice(0, 12)), project: setting(slots.projectVariable), step,
          onWait: () => a.enterStep(slots.waitStep(directory)),
          signal: a.signal, drainable: true,
        });
      }
      a.enterStep(`${step} on this machine`);
      a.localFallbackSlotDepth++;
    });
    let finished = false;
    try { const result = await (a.localFallbackSlot ? inheritedVariables.run({ ...inheritedVariables.getStore(), [slots.heldVariable]: '1' }, part) : part()); finished = true; return result; } // a nested heavy job takes no second slot
    finally {
      if (--a.localFallbackSlotDepth === 0) {
        a.localFallbackSlot?.release(); a.localFallbackSlot = null; a.enterStep(a.localFallbackPreviousStep);
        // The build machine is taken back only when the run goes on there: not after a host-drop fallback finished it here, a failure or an abort.
        if (a.hostYielded) { a.hostYielded = false; if (finished && step !== 'host-drop fallback' && !a.input.signal?.aborted) await a.input.yieldHost!.retake(); }
      }
    }
  };
  const runLocalFallback = <T>(build: boolean, step: string, part: () => Promise<T>) =>
    withLocalFallbackSlot(step, async () => { await ensureLocalReady({ build }); return part(); });
  const prepare = async () => {
    if (a.localPrepared) return;
    a.checkout ??= await allocateSessionCheckout(a.input.base, 'trial', a.input.key ?? 'trial', a.input.mergeSha, randomUUID());
    a.worktree = a.checkout.worktree;
    if (!a.input.temporaryRoots) await mkdir(durableTemporaryRoot(), { recursive: true }).catch(() => {});
    const root = trialTemporaryRoot(a.checkout.directory, a.roots);
    if (root !== a.checkout.directory) a.guarded = root;
    a.temporary = await mkdtemp(join(root, trialTemporaryPrefix)); await chmod(a.temporary, trialTemporaryMode); await writeTempOwner(a.temporary);
    a.home = await mkdtemp(join(root, 'gy-h')); await writeTempOwner(a.home);
    const { XDG_RUNTIME_DIR: _runtime, DBUS_SESSION_BUS_ADDRESS: _bus, ...hostEnv } = trialEnvironment(a.input.environment);
    a.env = { ...hostEnv, ...trialTemporaryVariables(a.temporary!), ...trialHomeVariables(a.home, a.input.environment, true) };
    assertIsolatableHostControlEndpoints({ ...process.env, ...a.input.environment });
    if (!a.keptEntry || !await enterKeptTree()) {
      const near = await a.nearCheckoutRoot();
      if (near) { a.place = await mkdtemp(join(near, trialCheckoutPrefix)); await writeTempOwner(a.place); a.worktree = join(a.place, 'checkout'); }
      await a.gitRoot(['worktree', 'add', '--detach', a.worktree, a.input.mergeSha], a.signal);
    }
    a.localPrepared = true;
  };
  // GY-3275, GY-3420: build repository trial Dockerfile image (base tip, or head when introducing/replacing/gating).
  const image = async (options?: { keepStep?: boolean }): Promise<TrialRun | undefined> => {
    const buildImg = (tip: string) => repositoryTrialImage({ root: a.input.root, tip, scratch: a.temporary!, env: a.env, run: a.run, timeoutMs: a.remaining(),
      log: line => a.log.push(line), ...(options?.keepStep ? {} : { onStep: (label: string) => a.enterStep(label) }) });
    const changed = a.input.changedFiles.includes(trialDockerfile);
    let own: string | null = null;
    if (changed) {
      try { own = await buildImg(a.input.mergeSha); }
      catch (error) {
        if (!(error instanceof TrialRepositoryImageError)) throw error;
        a.log.push(`this head's ${trialDockerfile} does not build: ${error.detail}`);
        a.enter('build');
        return a.failBuild([trialDockerfile]);
      }
    }
    const deleted = changed && own === null;
    let imageTip = a.input.key === gateTrialKey ? a.input.mergeSha : deleted ? null : a.input.baseTip ?? null;
    if (imageTip === null && !deleted) imageTip = (await a.gitRoot(['rev-parse', '--verify', '--quiet', `${a.input.mergeSha}^1`]).catch(() => '')).trim().toLowerCase() || null;
    let chosen: string | null = null;
    try { chosen = (imageTip ? await buildImg(imageTip) : null) ?? own; }
    catch (error) {
      if (!changed || !(error instanceof TrialRepositoryImageError)) throw error;
      a.log.push(`the base tip's ${trialDockerfile} does not build and this head replaces it: the trial runs in this head's image`);
      chosen = own;
    }
    await initDependencyCache(chosen ?? trialImage(), true);
    // GY-4226: give concurrent local trials sharing a kept tree their own private .mainworks bind mount.
    const keptOverlays: [string, string][] = a.kept ? [[await mkdtemp(join(a.checkout!.directory, 'state-')), join(a.kept, '.mainworks')]] : [];
    if (a.kept) await mkdir(join(a.kept, '.mainworks'), { recursive: true });
    a.boundary = trialContainerBoundary([a.checkout!.directory, a.place, a.kept, a.temporary, a.home], [...trialContainerDependencies(a.input.root), ...(a.warm ? [a.warm] : [])], Date.now() + a.remaining(), { ...await trialLoad(a.input.root, a.input.key === gateTrialKey ? 'gate' : 'merge', a.cpu.cores(), a.input.cores ?? availableParallelism()), owner: trialStartOwner(a.input.root, a.input.mergeSha) }, chosen ?? undefined, keptOverlays);
    a.wrapper = a.boundary(); a.unqueued = a.boundary(undefined, false); a.runImage = chosen ?? undefined;
  };
  const prepareRemote = async (): Promise<TrialRun | boolean> => {
    const target = a.input.trialHost!, shortHost = machineName(target);
    a.enterStep(`checkout on ${shortHost}`);
    const transport = a.input.remote?.transport ?? shardSshSession(a.run);
    let session: ReturnType<typeof remoteShardSession> | null = null;
    const closeTransport = () => (session ? session.close() : !a.input.remote?.transport ? transport.close() : Promise.resolve()).catch(() => {});
    try {
      const checked = await readRemoteHost(transport, target, shortHost, reading => supportsNetworkedE2e(reading.verbs) ? null : 'helper lacks run-e2e:1');
      if ('why' in checked) { a.log.push(`[remote] trial host ${target} is not ready (${checked.why}); falling back to this machine`); await closeTransport(); return false; }
      if (a.input.changedFiles.includes(trialDockerfile) || await a.holds(trialDockerfile)) {
        const imaged = await withLocalFallbackSlot('trial image build', async () => { await prepare(); return image(); });
        if (imaged) { await closeTransport(); return imaged; }
      } else await initDependencyCache(a.runImage ?? trialImage(), false);
      session = openRemoteSession(transport, [checked.reading], { onLog: a.onRemoteLog });
      await session.ready(target);
      a.remoteTrial = { host: target, shortHost, reading: checked.reading, transport, session, stepIndex: a.firstRemoteStepIndex }; a.trialRunHost = shortHost;
      return true;
    } catch (error) {
      await closeTransport();
      if (error instanceof HostDroppedError) { a.log.push(`[remote] trial host ${target} dropped checkout (${error.reason}); falling back to this machine`); return false; }
      throw error;
    }
  };
  const cachedPnpmBin = (version: string): string | null => {
    for (const cache of [a.env.npm_config_cache, ...(a.input.run ? [a.input.environment?.npm_config_cache] : [])]) {
      if (!cache) continue;
      const npx = join(cache, '_npx');
      try {
        for (const entry of readdirSync(npx)) {
          const bin = join(npx, entry, 'node_modules', '.bin', 'pnpm');
          const pkg = join(npx, entry, 'node_modules', 'pnpm', 'package.json');
          if (existsSync(bin) && existsSync(pkg) && JSON.parse(readFileSync(pkg, 'utf8')).version === version) return bin;
        }
      } catch { /* cache missing or unreadable */ }
    }
    return null;
  };
  const resolvePnpmArgv = (argv: readonly string[], baseEnv: NodeJS.ProcessEnv = a.env, allowTurbo = false) => {
    if (a.manager.name === 'pnpm' && argv[0] === 'npm' && argv[1] === 'exec' && argv[2] === '--yes' && argv[3] === '--' && argv[4] === `pnpm@${a.manager.version}`) {
      const cached = cachedPnpmBin(a.manager.version);
      if (cached) {
        const rest = argv.slice(5), nextEnv = { ...baseEnv, PATH: `${dirname(cached)}${delimiter}${baseEnv.PATH}` };
        const turboBin = allowTurbo && rest[0] === 'exec' && rest[1] === 'turbo' ? join(a.worktree, 'node_modules', '.bin', 'turbo') : null;
        return turboBin && existsSync(turboBin) ? { command: turboBin, args: rest.slice(2), env: nextEnv } : { command: cached, args: rest, env: nextEnv };
      }
    }
    return { command: argv[0]!, args: argv.slice(1), env: baseEnv };
  };
  const affectedFromGit = async () => {
    const yaml = await a.gitShow('pnpm-workspace.yaml').catch(() => '');
    const tree = (await a.gitRoot(['ls-tree', '-r', '--name-only', a.input.mergeSha]).catch(() => '')).split('\n').filter(f => f === 'package.json' || f.endsWith('/package.json'));
    let pkgDirs: string[] = [];
    const manifests = new Map<string, Record<string, unknown>>();
    const initial = affectedPackagesFrom(a.input.changedFiles, yaml, patterns => {
      const pos = patterns.filter(p => !p.startsWith('!')).map(p => `${p.replace(/\/+$/, '')}/package.json`);
      const neg = ['**/node_modules/**', ...patterns.filter(p => p.startsWith('!')).map(p => `${p.slice(1).replace(/\/+$/, '')}/package.json`)];
      return (pkgDirs = tree.filter(f => pos.some(p => matchesGlob(f, p)) && !neg.some(n => matchesGlob(f, n))).map(dirname));
    }, dir => manifests.get(dir) ?? {});
    if (!pkgDirs.length) return initial;
    await Promise.all(pkgDirs.map(async dir => { try { manifests.set(dir, JSON.parse(await a.gitShow(`${dir}/package.json`)) ?? {}); } catch { manifests.set(dir, {}); } }));
    return affectedPackagesFrom(a.input.changedFiles, yaml, () => pkgDirs, dir => manifests.get(dir) ?? {});
  };
  const installAndBuild = async (options: { remote?: boolean; build?: boolean; keepStep?: boolean } = {}): Promise<TrialRun | undefined> => {
    const remote = !!options.remote, wantBuild = options.build !== false, keepStep = !!options.keepStep;
    const runStep = async (stepPhase: 'install' | 'build', argv: readonly string[], baseEnv: NodeJS.ProcessEnv, allowTurbo = false) => {
      const ran = await a.fetching(stepPhase, remote
        ? () => a.remoteStep(stepPhase, argv, undefined, { network: true })
        : () => { const resolved = resolvePnpmArgv(argv, baseEnv, allowTurbo); return a.child(stepPhase, resolved.command, resolved.args, { env: resolved.env }); });
      if (!remote) {
        if (a.hostEnded(ran) || a.toolchainStartFailed(ran)) throw a.runnerFailure(stepPhase, ran);
        a.readOnly(stepPhase, ran);
      }
      if (!ran.ok) return a.failBuild([], { failingCase: buildStepFailure(`the ${stepPhase} step ${argv.join(' ')}`, ran).failingStep });
    };
    if (remote || !a.localDepsReady) {
      if (!keepStep) a.enterStep(a.stepLabelFor('install', !remote));
      a.nodePackage = await a.holds('package.json');
      if (a.nodePackage) {
        const manifest = await a.readCheckoutFile('package.json', remote).catch(() => undefined);
        a.manager = remote
          ? packageManagerFrom({ pnpmLock: await a.holds('pnpm-lock.yaml'), workspace: await a.holds('pnpm-workspace.yaml'), turboJson: await a.holds('turbo.json'), manifest })
          : packageManager(a.worktree);
        if (a.manager.name === 'pnpm' && a.manager.workspace) {
          const selected = remote ? await affectedFromGit() : affectedPackages(a.worktree, a.input.changedFiles);
          a.log.push(`affected packages: ${selected.summary}`);
          a.affected = selected.packages;
        }
        const scriptsParsed = () => { try { a.packageScripts = manifest === undefined ? undefined : JSON.parse(manifest)?.scripts; return true; } catch { a.enter('build'); return false; } };
        if (remote && !scriptsParsed()) return a.failBuild();
        if (!remote) a.env = { ...a.env, PATH: (await pinnedNodePath(a.worktree, a.env.PATH, async (command, args) => { const ran = await a.child('install', command, args, { env: npmCiEnvironment(a.env) }); if (!ran.ok) throw a.runnerFailure('install', ran); return ran.out; }))! };
        if (!remote && a.reused) {
          a.log.push(`build of ${a.input.mergeSha.slice(0, 12)} reused: an earlier pass already built this commit`);
          if (!keepStep) { a.enter('build'); a.enterStep('build: reused'); }
          a.localBuilt = true;
        } else {
          const hasNpmLock = a.manager.name === 'npm' && await a.holds('package-lock.json');
          let skippedLocal = false;
          if (!remote && a.manager.name === 'npm') {
            const lockfile = (dir: string) => readFile(join(dir, 'package-lock.json'), 'utf8').catch(() => null);
            const [own, merged] = await Promise.all([lockfile(a.input.root), lockfile(a.worktree)]);
            if (!a.kept && existsSync(join(a.input.root, 'node_modules')) && own !== null && own === merged) { await symlink(join(a.input.root, 'node_modules'), join(a.worktree, 'node_modules')); skippedLocal = true; }
            else if (a.warm) {
              await (a.kept ? cp(a.warm, join(a.worktree, 'node_modules'), { recursive: true, verbatimSymlinks: true }) : symlink(a.warm, join(a.worktree, 'node_modules')));
              a.log.push(`dependency image ${a.dependencies!.slice(0, 12)} reused: the same trial image and lockfile installed before, so nothing is installed`);
              skippedLocal = true;
            }
          }
          if (remote && hasNpmLock) a.log.push('dependency image reused in warm image');
          else if (!skippedLocal && (a.manager.name === 'pnpm' || hasNpmLock)) {
            const failed = await runStep('install', installArgv(a.manager), npmCiEnvironment(a.env));
            if (failed) return failed;
            if (!remote && a.manager.name === 'npm' && a.dependencies) {
              await commitDependencies(a.caches, a.dependencies, join(a.worktree, 'node_modules'))
                .then(() => a.log.push(`dependency image ${a.dependencies!.slice(0, 12)} committed for later trials with the same trial image and lockfile`),
                  error => a.log.push(`the dependency image was not committed (the next trial installs again): ${errorMessage(error)}`));
            }
          }
        }
        if (!remote && !scriptsParsed()) return a.failBuild();
      }
      if (!remote) a.localDepsReady = true;
    }
    if (!wantBuild || (!remote && a.localBuilt)) return;
    if (a.nodePackage && (remote || !a.reused)) {
      const declaredBuild = declaredBuildArgvFromText(await readConfig(file => a.readCheckoutFile(file, remote)).catch(() => null), a.manager);
      const argv = declaredBuild ?? buildArgv(a.manager, !remote && a.kept ? null : a.affected);
      if (argv && (declaredBuild || a.packageScripts === undefined || a.packageScripts?.build || (a.manager.name === 'pnpm' && a.manager.workspace))) {
        if (!keepStep) { a.enter('build'); a.enterStep(a.stepLabelFor('build', !remote)); }
        const failed = await runStep('build', argv, a.env, true);
        if (failed) return failed;
      }
    }
    if (!remote) {
      if (a.kept && !a.reused) { await writeFile(keptBaseBuildMarker(a.keptEntry!), `${new Date().toISOString()}\n`).catch(() => {}); if (!a.needsExclusive) await a.releaseKeptLock(); }
      a.localBuilt = true;
    }
  };
  const ensureLocalReady = async (options?: { build?: boolean }) => {
    const wantBuild = options?.build !== false;
    if (a.localDepsReady && (!wantBuild || a.localBuilt)) return;
    await a.readyGate(async () => {
      if (a.localDepsReady && (!wantBuild || a.localBuilt)) return;
      const keepStep = a.remoteTrial !== null;
      await prepare();
      if (!a.boundary) await image({ keepStep });
      await installAndBuild({ remote: false, build: wantBuild, keepStep });
    });
  };
  // GY-3209: run a check beside its declared Compose services, tearing the project down afterwards.
  const withServices = async <T>(check: RepositoryTrialCheck, body: () => Promise<T>): Promise<T | { services: string }> => {
    if (!check.services?.length) return body();
    a.enterStep(`services: ${check.check}`);
    let started: CheckServices;
    try { started = await (a.input.services ?? startCheckServices)({ checkout: a.worktree, services: check.services, scratch: a.temporary!, env: a.env, key: a.input.key ?? 'trial', timeoutMs: a.remaining() }); }
    catch (error) {
      const fault = await networkPoolFault(error, a.env);
      if (fault) throw fault;
      const why = `the services of check ${check.check} did not start: ${errorMessage(error)}`;
      a.log.push(why);
      return { services: why };
    }
    const outer = { env: a.env, wrapper: a.wrapper };
    try {
      a.env = { ...a.env, ...checkServiceVariables(check.services) };
      a.wrapper = a.boundary(started.network);
      const [command, ...args] = tcpAcceptProbe(check.services.map(({ service, port }) => ({ host: service, port })), Math.min(120_000, a.remaining()));
      const ready = await a.child('tests', command!, args);
      if (a.hostEnded(ready)) throw a.runnerFailure('tests', ready);
      if (!ready.ok) return { services: `the services of check ${check.check} accepted no TCP connection: ${ready.out.trim().slice(-300)}` };
      return await body();
    } finally { ({ env: a.env, wrapper: a.wrapper } = outer); await started.close(); }
  };
  const remoteTrialReady = async (checkLabel: string): Promise<boolean> => {
    if (!a.remoteTrial) return false;
    const checked = await readRemoteHost(a.remoteTrial.transport, a.remoteTrial.host, a.remoteTrial.shortHost);
    if ('why' in checked) { a.log.push(`[remote] check ${checkLabel} runs on this machine: ${a.remoteTrial.host} is ${checked.why}`); return false; }
    a.remoteTrial.reading = checked.reading;
    return true;
  };
  // GY-3645: run a Compose-service check without selection whole on a ready compute host, else fall back locally.
  const onHost = async (check: RepositoryTrialCheck): Promise<Ended | null> => {
    const here = (reason: string, from: readonly string[] = []) => {
      a.log.push(`[remote] check ${check.check} runs on this machine: ${reason}`);
      for (const host of from) a.input.onHostCheck?.({ check: check.check, host, fallback: reason.slice(0, 500) });
      return null;
    };
    const runCheckOnHost = async (session: ReturnType<typeof remoteShardSession>, hostName: string, stepHost: string, hostCores: number): Promise<Ended | null> => {
      try {
        a.enterStep(`tests: ${check.check} on ${stepHost}`);
        const services = check.services!.map(({ service, port }) => ({ service, port }));
        const probe = tcpAcceptProbe(services.map(({ service, port }) => ({ host: service, port })), 120_000);
        const ended = await session.check(hostName, { file: check.services![0]!.file, services, cpus: Math.max(1, hostCores),
          argv: ['/bin/sh', '-c', `${probe.map(shellQuote).join(' ')} && exec ${check.argv.map(shellQuote).join(' ')}`] });
        a.input.onHostCheck?.({ check: check.check, host: hostName });
        for (const { step, ms } of ended.steps) a.input.onTiming?.(`${step}: ${check.check} on ${hostName}`, ms);
        a.log.push(`[remote] check ${check.check} ran on ${hostName}: ${ended.steps.map(({ step, ms }) => `${step} ${a.stepSeconds(ms)}`).join(', ')}`, `$ [${hostName}] ${check.argv.join(' ')}\n${ended.out}`);
        return a.remoteEnded({ ok: ended.status === 0, out: ended.out, status: ended.status });
      } catch (error) {
        if (error instanceof HostDroppedError) { if (/CPU sensor|too hot/i.test(error.reason)) await recordHeat('check', 1, [error.host]); return here(error.message, [error.host]); }
        if (a.isTimedOut(error)) throw a.timeoutError('tests');
        throw error;
      }
    };
    if (a.remoteTrial?.reading.compose) return await remoteTrialReady(check.check) ? runCheckOnHost(a.remoteTrial.session, a.remoteTrial.host, a.remoteTrial.shortHost, a.remoteTrial.reading.cores) : null;
    const hosts = a.input.remote?.hosts ?? await shardHosts();
    if (!hosts.length) return here('no compute host is added');
    const transport = a.input.remote?.transport ?? shardSshSession(a.run);
    let session: ReturnType<typeof remoteShardSession> | null = null;
    try {
      const readHosts = readHostsFor(transport);
      const readings = await rereadHot(readHosts, (await readHosts(hosts)).slice(1), reading => Boolean(reading.compose));
      session = openRemoteSession(transport, readings, { onLog: a.onRemoteLog });
      const host = readings.filter(reading => readyHost(reading) && reading.compose)
        .sort((a, b) => Number(supportsCheckImages(b.verbs)) - Number(supportsCheckImages(a.verbs)) || realFreeCores(b) - realFreeCores(a))[0];
      if (!host) {
        const hotHosts = readings.filter(reading => !reading.away && reading.compose && !underHeatLimit(reading)).map(reading => reading.name);
        if (hotHosts.length) await recordHeat('check', 1, hotHosts);
        return here(`no host is ready (${readings.map(reading => `${reading.name}: ${reading.away ? reading.reason ?? 'away' : !reading.compose ? 'no Docker Compose plugin: install docker-compose-plugin there' : isOverloadedHost(reading) ? overloadedHostReason(reading) : reading.reason ?? 'too hot'}`).join('; ')})`, readings.map(reading => reading.name));
      }
      return await runCheckOnHost(session, host.name, host.name, host.cores);
    } finally { await (session ? session.close() : transport.close()); }
  };
  return { makeGate, readHostsFor, rereadHot, openRemoteSession, recordHeat, clear, withLocalFallbackSlot, runLocalFallback, prepare, image, prepareRemote, installAndBuild, ensureLocalReady, withServices, remoteTrialReady, onHost };
}
