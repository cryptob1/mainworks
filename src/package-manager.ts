// GY-3200: which package manager a checkout uses, read from its lockfile, and the command lines
// the merge trial, worktree setup, worker verification and the serve pass run through it.
import { existsSync, globSync, mkdirSync, readFileSync, readdirSync, realpathSync, cpSync, symlinkSync } from 'node:fs';
import { delimiter, dirname, join, relative, resolve } from 'node:path';
import { npmCiArgs } from './cli/test-isolation.js';
import { configPath } from './model/repository-policy.js';

export type PackageManager = { name: 'npm' } | { name: 'pnpm'; version: string; workspace: boolean; turbo: boolean };

// Tolerant on purpose: a manifest a merge broke is its failed install or build, never a thrown
// host error — the root manifest's own rule (PRRT_kwDOUZby-s6tZbNG). An unreadable one reads as {}.
type Manifest = { name?: unknown; packageManager?: unknown; dependencies?: Record<string, unknown>; devDependencies?: Record<string, unknown>; peerDependencies?: Record<string, unknown>; optionalDependencies?: Record<string, unknown> };
const readManifest = (dir: string): Manifest => {
  try { return JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8')) ?? {}; } catch { return {}; }
};

/** pnpm-lock.yaml means pnpm, at package.json packageManager's version (else 10); anything else is npm, as before. */
export function packageManagerFrom(files: { pnpmLock: boolean; workspace: boolean; turboJson: boolean; manifest?: Manifest | string | null }): PackageManager {
  if (!files.pnpmLock) return { name: 'npm' };
  const manifest: Manifest = typeof files.manifest === 'string' ? (() => { try { return JSON.parse(files.manifest) ?? {}; } catch { return {}; } })() : (files.manifest ?? {});
  const declared = typeof manifest.packageManager === 'string' ? /^pnpm@([^+\s]+)/.exec(manifest.packageManager)?.[1] : undefined;
  const turbo = files.turboJson && !!(manifest.devDependencies?.turbo ?? manifest.dependencies?.turbo);
  return { name: 'pnpm', version: declared ?? '10', workspace: files.workspace, turbo };
}
export function packageManager(root: string): PackageManager {
  return packageManagerFrom({ pnpmLock: existsSync(join(root, 'pnpm-lock.yaml')), workspace: existsSync(join(root, 'pnpm-workspace.yaml')), turboJson: existsSync(join(root, 'turbo.json')), manifest: readManifest(root) });
}

/** pnpm through npm's own registry access and cache: no corepack or host install. */
export const pnpm = (version: string, ...args: string[]) => ['npm', 'exec', '--yes', '--', `pnpm@${version}`, ...args];

/** Work 6066: a pnpm installed on this host (npm's global layout: `<dir>/pnpm` beside `lib/node_modules/pnpm`),
 * at exactly `version`, usable as a seed. */
export function hostPnpm(version: string, path: string | undefined): { bin: string; manifest: string } | null {
  for (const dir of (path ?? '').split(delimiter)) {
    if (!dir) continue;
    const bin = join(dir, 'pnpm');
    if (!existsSync(bin)) continue;
    const manifest = resolve(dir, '..', 'lib', 'node_modules', 'pnpm', 'package.json');
    try {
      if (existsSync(manifest) && JSON.parse(readFileSync(manifest, 'utf8')).version === version) return { bin, manifest };
    } catch { /* an unreadable manifest is not a usable seed */ }
  }
  return null;
}

/** The pnpm bin one of these npm cache roots holds for `version` (the layout `npm exec --yes` installs
 * and seedPnpmCache writes), or null. The trial's sandboxed install step shares only _cacache and
 * _npx, so this lookup is what lets it run pnpm without registry access. */
export function cachedPnpmBinIn(cacheRoots: readonly (string | undefined | null)[], version: string): string | null {
  for (const cache of cacheRoots) {
    if (!cache) continue;
    const npx = join(cache, '_npx');
    let entries: string[];
    try { entries = readdirSync(npx); } catch { continue; }
    for (const entry of entries) {
      const bin = join(npx, entry, 'node_modules', '.bin', 'pnpm');
      const pkg = join(npx, entry, 'node_modules', 'pnpm', 'package.json');
      try {
        if (existsSync(bin) && existsSync(pkg) && JSON.parse(readFileSync(pkg, 'utf8')).version === version) return bin;
      } catch { /* an unreadable manifest is not a usable bin */ }
    }
  }
  return null;
}

/** Seed `cacheRoot`'s npx cache with the pnpm package at `bin` (its package manifest at `manifest`)
 * for `version`: the whole package directory tree (the host bin is a symlink into it, so copying
 * only the launcher would leave its siblings behind), plus `.bin/pnpm` linked to the package's bin
 * entry — the layout cachedPnpmBinIn reads, in a directory name npx's content hashes never use.
 * Seeding is idempotent and best-effort: two trials sharing one cache may both seed (the second
 * sees an existing package and link and keeps them), and any seeding error — unwritable or full
 * cache, unreadable bin — resolves as null instead of throwing, so the trial falls through to the
 * `npm exec --yes -- pnpm@VERSION` fallback. Returns the seeded bin, or null when the manifest is
 * unreadable or names another version. */
export function seedPnpmCache(version: string, cacheRoot: string, bin: string, manifest: string): string | null {
  try {
    if (JSON.parse(readFileSync(manifest, 'utf8')).version !== version) return null;
    const pkg = dirname(manifest);
    const into = join(cacheRoot, '_npx', `pnpm-seed-${version}`, 'node_modules');
    const seeded = join(into, '.bin', 'pnpm');
    mkdirSync(join(into, '.bin'), { recursive: true });
    if (!existsSync(join(into, 'pnpm'))) cpSync(pkg, join(into, 'pnpm'), { recursive: true });
    // The bin entry, inside the copied package: the host bin may be a symlink, so follow it to the
    // real launcher and link to it relative to .bin, exactly as npm lays `.bin` out. Another trial
    // seeding the same cache concurrently may have linked it already — keep that link.
    if (!existsSync(seeded)) {
      const realBin = realpathSync(bin);
      const target = join('..', 'pnpm', relative(pkg, realBin));
      try { symlinkSync(target, seeded); } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== 'EEXIST') throw error;
      }
    }
    return seeded;
  } catch { return null; }
}

/** The full, frozen install: npm ci (npmCiArgs) as today, or pnpm's frozen-lockfile install. */
export const installArgv = (manager: PackageManager): string[] =>
  manager.name === 'npm' ? ['npm', ...npmCiArgs] : pnpm(manager.version, 'install', '--frozen-lockfile');

/** A change to one of these root files builds and tests the whole workspace. */
const rootTrigger = (file: string) => /^(?:package\.json|pnpm-workspace\.yaml|pnpm-lock\.yaml|turbo\.json|\.npmrc|tsconfig[^/]*\.json)$/.test(file);

/** GY-3250: the workspace packages a change selects: null when a root trigger selects all. */
export interface AffectedPackages { packages: string[] | null; summary: string }

/**
 * The packages a pnpm workspace change affects, from the candidate's own changed files (the trial
 * base to its merge commit, so commits a back-merge brought that the base already holds are not
 * among them): each package holding a changed file, then every package depending on one of those,
 * transitively. A workspace manifest the merge broke is its failed install, never a thrown host
 * error, so an unreadable one reads as empty; a packages list that yields no patterns (flow style,
 * comments) selects all, never silently none. `summary` names each and why, for the trial log.
 */
export function affectedPackagesFrom(
  changedFiles: readonly string[],
  workspaceYaml: string,
  listPackageDirs: (patterns: string[]) => string[],
  readPkg: (dir: string) => Manifest,
): AffectedPackages {
  const trigger = changedFiles.find(rootTrigger);
  if (trigger) return { packages: null, summary: `all (root trigger ${trigger})` };
  const listed = /^packages:\s*\n((?:[ \t]+.*\n?|\s*\n)*)/m.exec(workspaceYaml)?.[1] ?? '';
  const patterns = [...listed.matchAll(/^\s*-\s*['"]?([^'"#\n]+?)['"]?\s*$/gm)].map(match => match[1]!);
  if (!patterns.length) return { packages: null, summary: 'all (packages list not parsed)' };
  const packages = listPackageDirs(patterns).map(dir => {
    const manifest = readPkg(dir);
    return { dir, name: String(manifest.name ?? dir), uses: Object.keys({ ...manifest.dependencies, ...manifest.devDependencies, ...manifest.peerDependencies, ...manifest.optionalDependencies }) };
  }).sort((a, b) => b.dir.length - a.dir.length || a.dir.localeCompare(b.dir));
  const reasons = new Map<string, string>();
  for (const file of changedFiles) {
    const owner = packages.find(entry => file.startsWith(`${entry.dir}/`));
    if (owner) reasons.set(owner.name, 'changed');
  }
  for (let grown = true; grown;) {
    grown = false;
    for (const entry of packages) {
      const used = entry.uses.find(name => reasons.has(name) && name !== entry.name);
      if (used && !reasons.has(entry.name)) { reasons.set(entry.name, `depends on ${used}`); grown = true; }
    }
  }
  return { packages: [...reasons.keys()], summary: reasons.size ? [...reasons].map(([name, why]) => `${name} (${why})`).join(', ') : 'none (no workspace package changed)' };
}
export function affectedPackages(root: string, changedFiles: readonly string[]): AffectedPackages {
  return affectedPackagesFrom(
    changedFiles,
    readFileSync(join(root, 'pnpm-workspace.yaml'), 'utf8'),
    patterns => globSync(patterns.filter(p => !p.startsWith('!')).map(p => `${p}/package.json`), { cwd: root, exclude: ['**/node_modules/**', ...patterns.filter(p => p.startsWith('!')).map(p => `${p.slice(1)}/package.json`)] }).map(dirname),
    dir => readManifest(join(root, dir)),
  );
}

const turboFilters = (packages: readonly string[] | null) => packages === null ? [] : packages.length ? packages.map(name => `--filter=${name}`) : ['--filter=//'];

/**
 * The build: npm's root build script as today; in a pnpm workspace, the affected packages
 * (`affectedPackages`, null for all): turbo builds them (its dependsOn ^build builds their
 * dependencies first); without turbo, pnpm builds them and their dependencies in topological
 * order. Null when a pnpm workspace change affects no package: nothing to build.
 */
export function buildArgv(manager: PackageManager, packages: readonly string[] | null): string[] | null {
  if (manager.name === 'npm') return ['npm', 'run', 'build'];
  if (!manager.workspace) return pnpm(manager.version, 'run', 'build');
  if (manager.turbo) return pnpm(manager.version, 'exec', 'turbo', 'run', 'build', ...turboFilters(packages));
  if (packages?.length === 0) return null;
  return pnpm(manager.version, '--recursive', '--if-present', ...(packages ?? []).map(name => `--filter=${name}...`), 'run', 'build');
}

/** The test check: `npm test` as today, `pnpm test`, or turbo's tests of the affected packages. */
export function testArgv(manager: PackageManager, packages: readonly string[] | null): string[] {
  if (manager.name === 'npm') return ['npm', 'test'];
  if (!manager.turbo || !manager.workspace) return pnpm(manager.version, 'test');
  return pnpm(manager.version, 'exec', 'turbo', 'run', 'test', ...turboFilters(packages));
}

/**
 * GY-4247: the build command mainworks.json declares in `delivery.mergeGate.preMerge` (a check named
 * `build` or `compile`), or null when none is declared. In a pnpm checkout, a leading `pnpm` runs
 * through `pnpm(manager.version, ...)` so no global pnpm binary is required.
 */
export function declaredBuildArgvFromText(text: string | null | undefined, manager: PackageManager): string[] | null {
  if (!text) return null;
  let preMerge: unknown;
  try { preMerge = (JSON.parse(text) as { delivery?: { mergeGate?: { preMerge?: unknown } } })?.delivery?.mergeGate?.preMerge; } catch { return null; }
  if (!Array.isArray(preMerge)) return null;
  const entry = preMerge.find((item): item is { check: string; command: string } =>
    !!item && typeof item === 'object'
    && typeof (item as { check?: unknown }).check === 'string' && /^(?:build|compile)$/i.test((item as { check: string }).check)
    && typeof (item as { command?: unknown }).command === 'string' && !!(item as { command: string }).command.trim());
  if (!entry) return null;
  const parts = entry.command.trim().split(/\s+/).filter(Boolean);
  if (!parts.length) return null;
  return manager.name === 'pnpm' && parts[0] === 'pnpm' ? pnpm(manager.version, ...parts.slice(1)) : parts;
}

/** GY-4247: the build command declared in the repository's declaration file, or null when absent or undeclared. */
export function declaredBuildArgv(root: string, manager: PackageManager): string[] | null {
  try { return declaredBuildArgvFromText(readFileSync(configPath({ existsSync }, { join }, root), 'utf8'), manager); } catch { return null; }
}

const textOf = (value: unknown) => value == null ? '' : Buffer.isBuffer(value) ? value.toString('utf8') : String(value);

/**
 * GY-4247: a failing build or shard step's reason, carrying its exit code or signal and last output
 * lines — never an empty reason (an empty stderr Buffer is truthy in JS and must not hide stdout or
 * the exit status/signal).
 */
export function buildStepFailure(
  step: string,
  failed: { status?: number | null; signal?: string | null; stdout?: unknown; stderr?: unknown; out?: unknown; cause?: unknown; message?: string },
): { failingStep: string; output: string[] } {
  const output = [textOf(failed.stdout), textOf(failed.stderr), textOf(failed.out)]
    .join('\n').split('\n').map(line => line.trim()).filter(line => line && line !== 'undefined').slice(-80);
  const ended = failed.signal ? `signal ${failed.signal}`
    : typeof failed.status === 'number' ? `exit ${failed.status}`
    : failed.cause ? String(failed.cause)
    : null;
  const tail = output.slice(-5).join(' | ').slice(0, 600);
  const failingStep = ended
    ? `${step} failed: ${tail ? `${tail} (${ended})` : ended}`
    : `${step} failed: ${tail || (failed.message || 'unknown error').trim().split('\n')[0] || 'unknown error'}`;
  return { failingStep, output };
}
