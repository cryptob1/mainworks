import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import { builtinModules } from 'node:module';
import { mkdir, readFile, rename, writeFile } from 'node:fs/promises';
import { join, posix } from 'node:path';
import { resolveRelativeImport } from '../cli/relative-imports.js';
import { configFile, configFiles } from '../model/repository-policy.js';
import { extractors as defaultExtractors } from './extractors/index.js';
import { words, type Evidence, type Extractor, type SourceExtract, type Unit } from './units.js';

export type { Evidence };

/**
 * The architecture document of one revision of a TypeScript/Node repository (GY-4973): its components
 * (workspace packages, source directories, external packages), what each is for, how big it is, and
 * the links between them with file:line evidence. Everything is read from committed blobs, never the
 * worktree, and each blob's facts are cached by its object id.
 */
export interface ArchitectureDocument {
  schema: 'mainworks.architecture/1';
  revision: string;
  previous_revision: string | null;
  components: Component[];
  edges: Edge[];
  /** Ids no longer in the map, with the component a merge folded each into. */
  retired: { id: string; name: string; merged_into: string | null }[];
  /** What the extractors could not tell statically (a catch-all route, an app nothing starts), with the reason. */
  unknown: { subject: string; reason: string; evidence: Evidence[] }[];
  warnings: string[];
  stats: { blobs: number; blobs_read: number; blobs_cached: number };
}

export interface Component {
  id: string;
  name: string;
  kind: 'module' | 'library' | 'external' | 'service' | 'job' | 'storage';
  /** The partition rule that made this a component: workspace-package, source-directory, root-modules, override or external-package; for a service, job or storage the extractor that found it. */
  rule: string;
  paths: string[];
  manifest: string | null;
  responsibility: { text: string; rule: string };
  size: { modules: number; lines: number; bytes: number; excluded: number };
  /** For a service or job: the modules reachable from its entries and from no other service or job. */
  modules: string[];
  /** Services, jobs and storage (GY-4974): what starts it, from which entry modules, and the deploy-file lines that say so. */
  deploy?: {
    command: string | null;
    entries: string[];
    evidence: Evidence[];
    /** Components holding modules it reaches that another service or job reaches too. */
    libraries: string[];
    /** A job's loops: one per loop its entry starts. */
    wings: { name: string; evidence: Evidence[] }[];
  };
  /** Storage: its tables, each with the line that defines it. */
  tables?: { name: string; evidence: Evidence[] }[];
}

export interface Edge {
  from: string;
  to: string;
  /** deploy: compose depends_on or a URL naming the store; data: a query or ORM call on a table; event: a table one service inserts into and another polls. */
  kind: 'import' | 'call' | 'dependency' | 'deploy' | 'data' | 'event';
  confidence: 'observed' | 'inferred';
  table?: string;
  evidence: Evidence[];
}

/** GY-4976: a pass that met its read bound first: the blobs it still has to read, cached for the next pass. */
export interface PartialExtraction { schema: 'mainworks.architecture/1'; revision: string; partial: true; stats: { blobs: number; blobs_read: number; blobs_cached: number; blobs_remaining: number } }

export type Git = (args: string[], input?: string) => Promise<string>;
interface SourceFacts {
  imports: { specifier: string; line: number; text: string }[];
  routes: { method: string; path: string; line: number; text: string }[];
  calls: { path: string; inferred: boolean; line: number; text: string }[];
  lines: number;
  bytes: number;
  generated: boolean;
  comment: string | null;
  /** The specifiers a pure re-export barrel forwards to, else null. */
  reexports: string[] | null;
  /** Calls of `…Loop(` and `setInterval(` a job's entry makes. */
  loops: { name: string; line: number; text: string }[];
  /** Routes whose path holds `*`: the routes behind them cannot be listed statically. */
  catchAll: { path: string; line: number; text: string }[];
  /** Each extractor's facts, by extractor name. */
  extracted: Record<string, SourceExtract>;
}
type Facts = SourceFacts | { text: string };

const pythonPattern = /\.py$/;
const sourcePattern = /\.[cm]?[jt]sx?$|\.py$/;
const testPattern = /\.(test|spec)\.[cm]?[jt]sx?$|(?:^|\/)(?:test_[^/]+|[^/]+_test)\.py$/;
/** Directories that hold no product source: dependencies, build output, vendored code, fixtures and tests. */
const skippedSegment = /^(\..+|node_modules|dist|build|out|coverage|vendor|third_party|fixtures|__fixtures__|__mocks__|__tests__|tests?|specs?|[\w.-]+-tests|__pycache__|venv)$/;
const builtins = new Set(builtinModules);
const factsVersion = 3;

export const defaultGit = (repo: string): Git => (args, input) => new Promise((resolve, reject) => {
  const child = execFile('git', ['-C', repo, ...args], { encoding: 'latin1', maxBuffer: 1 << 30 }, (error, stdout, stderr) => error ? reject(new Error(`git ${args[0]}: ${stderr.trim() || error.message}`)) : resolve(stdout));
  if (input !== undefined) child.stdin!.end(input);
});
/** git output read as latin1 keeps one character per byte; this turns a slice of it back into UTF-8 text. */
const utf8 = (latin1: string) => Buffer.from(latin1, 'latin1').toString('utf8');

const lineOf = (source: string, offset: number) => source.slice(0, offset).split('\n').length;
const lineText = (source: string, line: number) => (source.split('\n')[line - 1] ?? '').trim();

/** The facts one source module contributes, whatever component it lands in. */
async function sourceFacts(source: string, extractors: Extractor[]): Promise<SourceFacts> {
  const { preProcessFile } = await import('typescript');
  const lines = source.split('\n');
  const imports = preProcessFile(source, true, true).importedFiles.map(entry => {
    const line = lineOf(source, entry.pos);
    return { specifier: entry.fileName, line, text: (lines[line - 1] ?? '').trim() };
  });
  const routes = [...source.matchAll(/\.(get|post|put|patch|delete|all)\(\s*(['"`])(\/[^'"`$]*)\2/g)].map(match => {
    const line = lineOf(source, match.index);
    return { method: match[1]!.toUpperCase(), path: match[3]!, line, text: (lines[line - 1] ?? '').trim() };
  });
  const calls: SourceFacts['calls'] = [];
  for (const match of source.matchAll(/\bfetch\(\s*(?:(['"])(\/[^'"]*)\1|`([^`]*)`|((?:process\.env|import\.meta\.env)\.\w+|[A-Za-z_$][\w$.]*)\s*\+\s*(['"`])(\/[^'"`]*)\5)/g)) {
    const line = lineOf(source, match.index), text = (lines[line - 1] ?? '').trim();
    if (match[2] !== undefined) calls.push({ path: match[2], inferred: false, line, text });
    else if (match[3] !== undefined) {
      const path = match[3].replace(/^\$\{[^}]*\}/, '');
      if (path.startsWith('/')) calls.push({ path: path.replace(/\$\{[^}]*\}/g, ':param'), inferred: match[3].includes('${'), line, text });
    } else calls.push({ path: match[6]!, inferred: true, line, text });
  }
  const loops = [...source.matchAll(/(?<![\w$.]|function\s+)\b([A-Za-z_$][\w$]*Loop)\s*\(|\bsetInterval\(\s*([\w$.]+)/g)].map(match => {
    const line = lineOf(source, match.index);
    return { name: match[1] ?? match[2]!, line, text: (lines[line - 1] ?? '').trim() };
  });
  const catchAll = [...source.matchAll(/\.(?:get|post|put|patch|delete|all|use)\(\s*(['"`])([^'"`$]*\*[^'"`$]*)\1/g)].map(match => {
    const line = lineOf(source, match.index);
    return { path: match[2]!, line, text: (lines[line - 1] ?? '').trim() };
  });
  const head = lines.slice(0, 5).join('\n');
  const generated = /@generated|DO NOT EDIT|auto-generated|autogenerated/i.test(head) || (source.length > 2000 && source.length / lines.length > 500);
  const withoutComments = source.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^\s*\/\/.*$/gm, '');
  const reexport = /export\s+(?:type\s+)?(?:\*(?:\s+as\s+[\w$]+)?|\{[^}]*\})\s+from\s+(['"])([^'"]+)\1\s*;?/g;
  const reexports = [...withoutComments.matchAll(reexport)].map(match => match[2]!);
  return {
    imports, routes, calls, loops, catchAll, extracted: Object.fromEntries(extractors.filter(entry => entry.source).map(entry => [entry.name, entry.source!(source)])), lines: lines.length, bytes: Buffer.byteLength(source), generated, comment: leadingComment(source),
    reexports: reexports.length && !withoutComments.replace(reexport, '').trim() ? reexports : null,
  };
}

/** The first sentence of a module's leading comment (line comments or a block), or null. */
function leadingComment(source: string): string | null {
  const body = source.replace(/^#!.*\n/, '').replace(/^\s*(['"])use \w+\1;?\s*/, '');
  const block = /^\s*\/\*\*?([\s\S]*?)\*\//.exec(body)?.[1]?.split('\n').map(line => line.replace(/^\s*\*\s?/, '')).join(' ');
  const lines = /^(\s*\/\/.*\n?)+/.exec(body)?.[0].split('\n').map(line => line.replace(/^\s*\/\/\s?/, '')).join(' ');
  return firstSentence(block ?? lines ?? '');
}
function firstSentence(text: string): string | null {
  // Ticket ids are bookkeeping, not responsibility: `GY-12: `, `Concern: ` and `(GY-12, GY-13)` go.
  const clean = text.replace(/\s+/g, ' ').replace(/\s*\((?:[A-Z][A-Z0-9]+-\d+[,;\s]*)+\)/g, '').trim()
    .replace(/^(?:Concern:\s*)?(?:[A-Z][A-Z0-9]+-\d+(?:[,\s]+[A-Z][A-Z0-9]+-\d+)*\s*[:—–-]\s*)?/, '').trim();
  if (!clean || /^(eslint|@ts-|prettier|biome|istanbul)/.test(clean)) return null;
  const end = clean.search(/[.!?](\s|$)/);
  const sentence = (end >= 0 ? clean.slice(0, end + 1) : clean).slice(0, 240);
  return sentence.charAt(0).toUpperCase() + sentence.slice(1);
}

/** The facts one Python source module contributes (imports, routes, docstring and extractor facts). */
function pythonSourceFacts(source: string, extractors: Extractor[]): SourceFacts {
  const lines = source.split('\n');
  const imports: SourceFacts['imports'] = [];
  for (let index = 0; index < lines.length; index++) {
    const raw = lines[index]!, text = raw.trim(), line = index + 1;
    const fromMatch = /^\s*from\s+(\.{1,3}[\w.]*|[\w.]+)\s+import\s+(.+)/.exec(raw);
    if (fromMatch) {
      const mod = fromMatch[1]!, rest = fromMatch[2]!.split('#')[0]!.replace(/[()]/g, '').trim();
      if (/^\.+$/.test(mod)) {
        for (const item of rest.split(',')) {
          const name = item.trim().split(/\s+as\s+/)[0]!.trim();
          if (name && name !== '*') imports.push({ specifier: `${mod}${name}`, line, text });
        }
      } else imports.push({ specifier: mod, line, text });
      continue;
    }
    const importMatch = /^\s*import\s+([\w.,\s]+)/.exec(raw);
    if (importMatch) {
      for (const item of importMatch[1]!.split(',')) {
        const name = item.trim().split(/\s+as\s+/)[0]!.trim();
        if (name) imports.push({ specifier: name, line, text });
      }
    }
  }
  const routes = [...source.matchAll(/\.(get|post|put|patch|delete|all)\(\s*(['"])(\/[^'"]*)\2/g)].map(match => {
    const line = lineOf(source, match.index);
    return { method: match[1]!.toUpperCase(), path: match[3]!, line, text: (lines[line - 1] ?? '').trim() };
  });
  const head = lines.slice(0, 5).join('\n');
  const generated = /@generated|DO NOT EDIT|auto-generated|autogenerated/i.test(head) || (source.length > 2000 && source.length / lines.length > 500);
  const body = source.replace(/^#!.*\n/, '');
  const docstring = /^\s*(?:#.*\n)*\s*(?:"""([\s\S]*?)"""|'''([\s\S]*?)''')/.exec(body);
  const commentLines = /^(\s*#.*\n?)+/.exec(body)?.[0].split('\n').map(l => l.replace(/^\s*#\s?/, '')).join(' ');
  const comment = firstSentence(docstring?.[1] ?? docstring?.[2] ?? commentLines ?? '');
  return {
    imports, routes, calls: [], loops: [], catchAll: [],
    extracted: Object.fromEntries(extractors.filter(entry => entry.source).map(entry => [entry.name, entry.source!(source)])),
    lines: lines.length, bytes: Buffer.byteLength(source), generated, comment, reexports: null,
  };
}

/** Resolve a Python relative or dotted import against the repository's committed file set. */
function resolvePythonImport(fromFile: string, specifier: string, paths: ReadonlySet<string>): string | null {
  if (specifier.startsWith('.')) {
    const dots = /^\.+/.exec(specifier)![0].length;
    const rest = specifier.slice(dots).replace(/\./g, '/');
    let base = posix.dirname(fromFile);
    for (let up = 1; up < dots; up++) base = posix.dirname(base);
    const target = rest ? posix.join(base, rest) : base;
    return [`${target}.py`, `${target}/__init__.py`].find(candidate => paths.has(candidate)) ?? null;
  }
  const rel = specifier.replace(/\./g, '/');
  let dir = posix.dirname(fromFile);
  for (;;) {
    const base = dir === '.' ? rel : posix.join(dir, rel);
    const found = [`${base}.py`, `${base}/__init__.py`].find(candidate => paths.has(candidate));
    if (found) return found;
    if (dir === '.' || dir === '/') return null;
    const parent = posix.dirname(dir);
    if (parent === dir) return null;
    dir = parent;
  }
}

/** The blobs `wanted` names (path → object id), from the cache when it holds their facts, else read in one `git cat-file --batch`. */
async function readFacts(git: Git, wanted: Map<string, string>, cacheDir: string | undefined, extractors: Extractor[], maxReads = Infinity) {
  const cacheFile = cacheDir ? join(cacheDir, 'blob-facts.json') : null;
  let cache: Record<string, Facts> = {};
  if (cacheFile) try {
    const saved = JSON.parse(await readFile(cacheFile, 'utf8')) as { version: number; facts: Record<string, Facts> };
    if (saved.version === factsVersion) cache = saved.facts;
  } catch (error) { if ((error as NodeJS.ErrnoException).code !== 'ENOENT' && !(error instanceof SyntaxError)) throw error; }
  const shas = [...new Set(wanted.values())];
  const stale = (facts: Facts | undefined) => !facts || ('extracted' in facts && extractors.some(entry => entry.source && !facts.extracted[entry.name]));
  const unread = shas.filter(sha => stale(cache[sha])), missing = unread.slice(0, maxReads);
  if (missing.length) {
    const out = await git(['cat-file', '--batch'], `${missing.join('\n')}\n`);
    let at = 0;
    const kindOf = new Map([...wanted].map(([path, sha]) => [sha, pythonPattern.test(path) ? 'py' : sourcePattern.test(path) ? 'js' : 'text']));
    while (at < out.length) {
      const end = out.indexOf('\n', at);
      const [sha, , size] = out.slice(at, end).split(' ');
      const text = utf8(out.slice(end + 1, end + 1 + Number(size)));
      at = end + 2 + Number(size);
      const kind = kindOf.get(sha!);
      cache[sha!] = kind === 'py' ? pythonSourceFacts(text, extractors) : kind === 'js' ? await sourceFacts(text, extractors) : { text };
    }
    if (cacheFile) {
      await mkdir(cacheDir!, { recursive: true });
      const next = `${cacheFile}.${process.pid}.tmp`;
      await writeFile(next, JSON.stringify({ version: factsVersion, facts: cache }));
      await rename(next, cacheFile);
    }
  }
  return { facts: (path: string) => cache[wanted.get(path)!]!, remaining: unread.length - missing.length, stats: { blobs: shas.length, blobs_read: missing.length, blobs_cached: shas.length - unread.length } };
}

interface Override { name: string; paths?: string[]; kind?: Component['kind']; responsibility?: string; service?: string }
/** The declaration's `architecture` block; each malformed part is a warning and is ignored. */
function readOverrides(text: string | undefined, warnings: string[], file: string = configFile): { components: Override[]; exclude: string[] } {
  const result = { components: [] as Override[], exclude: [] as string[] };
  if (text === undefined) return result;
  let config: unknown;
  try { config = JSON.parse(text); } catch { warnings.push(`${file} is not valid JSON; the architecture block is ignored`); return result; }
  const block = (config as { architecture?: unknown })?.architecture;
  if (block === undefined) return result;
  if (!block || typeof block !== 'object' || Array.isArray(block)) { warnings.push(`${file} architecture must be an object; it is ignored`); return result; }
  const { components = [], exclude = [] } = block as { components?: unknown; exclude?: unknown };
  if (!Array.isArray(exclude) || exclude.some(entry => typeof entry !== 'string')) warnings.push(`${file} architecture.exclude must be a list of paths; it is ignored`);
  else result.exclude = exclude.map(entry => entry.replace(/\/+$/, ''));
  if (!Array.isArray(components)) { warnings.push(`${file} architecture.components must be a list; it is ignored`); return result; }
  components.forEach((entry: any, index) => {
    const problem = !entry || typeof entry !== 'object' ? 'must be an object'
      : typeof entry.name !== 'string' || !entry.name.trim() ? 'name must be a non-empty string'
      : entry.paths !== undefined && (!Array.isArray(entry.paths) || entry.paths.some((path: unknown) => typeof path !== 'string')) ? 'paths must be a list of paths'
      : entry.kind !== undefined && !['module', 'library'].includes(entry.kind) ? 'kind must be module or library'
      : entry.responsibility !== undefined && typeof entry.responsibility !== 'string' ? 'responsibility must be a string'
      : entry.service !== undefined && typeof entry.service !== 'string' ? 'service must be a string' : null;
    if (problem) warnings.push(`${file} architecture.components[${index}]: ${problem}; it is ignored`);
    else result.components.push({ ...entry, paths: entry.paths?.map((path: string) => path.replace(/\/+$/, '')) });
  });
  return result;
}

/** Workspace package directories from pnpm-workspace.yaml or package.json `workspaces`: `dir/*`, `dir/**` and exact paths. */
function workspaceGlobs(rootManifest: any, pnpmWorkspace: string | undefined): string[] {
  if (pnpmWorkspace !== undefined) {
    const list = /^packages:\s*\n((?:[ \t]*(?:-.*|#.*)?\n?)*)/m.exec(pnpmWorkspace)?.[1] ?? '';
    return [...list.matchAll(/^[ \t]*-[ \t]*(['"]?)([^'"\n#]+?)\1[ \t]*$/gm)].map(match => match[2]!.trim()).filter(glob => !glob.startsWith('!'));
  }
  const workspaces = rootManifest?.workspaces;
  return (Array.isArray(workspaces) ? workspaces : Array.isArray(workspaces?.packages) ? workspaces.packages : []).filter((glob: unknown) => typeof glob === 'string' && !glob.startsWith('!'));
}
const globMatches = (glob: string, dir: string) => {
  const pattern = glob.replace(/\/+$/, '').split('/').map(part => part === '**' ? '.*' : part.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '[^/]*')).join('/');
  return new RegExp(`^${pattern}$`).test(dir);
};
const packageName = (specifier: string) => specifier.startsWith('@') ? specifier.split('/').slice(0, 2).join('/') : specifier.split('/')[0]!;
const hashId = (seed: string) => `c_${createHash('sha256').update(seed).digest('hex').slice(0, 12)}`;

export interface ExtractOptions {
  repo: string;
  revision: string;
  /** The document of an earlier revision: ids carry over by manifest name, path, then Git rename following. */
  previous?: ArchitectureDocument | null;
  /** Where blob facts are cached by object id; a second extraction of the same revision reads no blob. */
  cacheDir?: string;
  git?: Git;
  /** GY-4976: the most blobs one call reads; past it the call caches what it read and answers a partial extraction. */
  maxReads?: number;
  /** Deploy and storage extractors; src/architecture/extractors/ by default. */
  extractors?: Extractor[];
}

/** Directories that never hold a module the document reads. */
const kept = (path: string) => !path.split('/').slice(0, -1).some(segment => skippedSegment.test(segment));
/** GY-4976: whether a change to this path can change the document; a merge touching none of them maps to the previous revision's. */
export const affectsArchitecture = (path: string) => kept(path) && (posix.basename(path) === 'package.json' || /(^|\/)readme\.md$/i.test(path)
  || (sourcePattern.test(path) && !testPattern.test(path)) || (configFiles as readonly string[]).includes(path) || path === 'pnpm-workspace.yaml'
  || defaultExtractors.some(extractor => extractor.files?.(path)));

export async function extractArchitecture(options: ExtractOptions & { maxReads: number }): Promise<ArchitectureDocument | PartialExtraction>;
export async function extractArchitecture(options: ExtractOptions): Promise<ArchitectureDocument>;
export async function extractArchitecture(options: ExtractOptions): Promise<ArchitectureDocument | PartialExtraction> {
  const git = options.git ?? defaultGit(options.repo);
  const revision = (await git(['rev-parse', '--verify', '-q', `${options.revision}^{commit}`]).catch(() => { throw new Error(`${options.revision} is not a commit in ${options.repo}`); })).trim();
  const tree = new Map<string, string>();
  for (const entry of (await git(['ls-tree', '-r', '-z', revision])).split('\0')) {
    const match = /^\d+ blob ([a-f0-9]+)\t(.*)$/s.exec(entry);
    if (match) tree.set(utf8(match[2]!), match[1]!);
  }
  const paths = new Set(tree.keys());
  const manifests = [...paths].filter(path => posix.basename(path) === 'package.json' && kept(path));
  const sources = [...paths].filter(path => sourcePattern.test(path) && !testPattern.test(path) && kept(path));
  const readmes = [...paths].filter(path => /(^|\/)readme\.md$/i.test(path) && kept(path));
  const extractors = options.extractors ?? defaultExtractors;
  const deployFiles = new Map(extractors.map(extractor => [extractor, [...paths].filter(path => extractor.files?.(path) && kept(path) && !sourcePattern.test(path))]));
  const declaration = configFiles.find(name => tree.has(name));
  const wanted = new Map([...manifests, ...sources, ...readmes, ...[...deployFiles.values()].flat(), ...(declaration ? [declaration] : []), 'pnpm-workspace.yaml'].filter(path => tree.has(path)).map(path => [path, tree.get(path)!]));
  const { facts, stats, remaining } = await readFacts(git, wanted, options.cacheDir, extractors, options.maxReads);
  if (remaining) return { schema: 'mainworks.architecture/1', revision, partial: true, stats: { ...stats, blobs_remaining: remaining } };
  const text = (path: string) => tree.has(path) ? (facts(path) as { text: string }).text : undefined;
  const source = (path: string) => facts(path) as SourceFacts;

  const warnings: string[] = [];
  const overrides = readOverrides(declaration ? text(declaration) : undefined, warnings, declaration);
  const json = (path: string) => { try { return JSON.parse(text(path) ?? 'null'); } catch { warnings.push(`${path} is not valid JSON; it is read as no manifest`); return null; } };
  const rootManifest = json('package.json');
  const globs = workspaceGlobs(rootManifest, text('pnpm-workspace.yaml'));
  const packages = manifests.map(path => posix.dirname(path)).filter(dir => dir !== '.' && globs.some(glob => globMatches(glob, dir)))
    .map(dir => ({ dir, manifest: json(`${dir}/package.json`) ?? {} })).sort((a, b) => b.dir.length - a.dir.length);
  const byManifest = new Map(packages.filter(entry => typeof entry.manifest.name === 'string').map(entry => [entry.manifest.name as string, entry]));
  const under = (path: string, dir: string) => path === dir || path.startsWith(`${dir}/`);

  // Partition: an override's paths, else the workspace package holding the module, else its source directory.
  interface Draft { name: string; kind: Component['kind']; rule: string; paths: Set<string>; manifest: string | null; modules: string[]; dir: string | null; deploy?: Component['deploy']; tables?: Component['tables']; responsibility?: Component['responsibility'] }
  const drafts = new Map<string, Draft>();
  const owner = new Map<string, Draft>();
  const nested = new Set(sources.filter(path => path.split('/').length >= 3).map(path => path.split('/')[0]!));
  for (const path of sources) {
    if (overrides.exclude.some(dir => under(path, dir))) continue;
    const override = overrides.components.find(entry => entry.paths?.some(dir => under(path, dir)));
    const pkg = packages.find(entry => under(path, entry.dir));
    const parts = path.split('/');
    const draft: Omit<Draft, 'modules' | 'paths'> & { path: string } = override?.paths
      ? { name: override.name, kind: override.kind ?? 'module', rule: 'override', path: override.paths.find(dir => under(path, dir))!, manifest: null, dir: null }
      : pkg ? { name: pkg.manifest.name ?? pkg.dir, kind: 'library', rule: 'workspace-package', path: pkg.dir, manifest: pkg.manifest.name ?? null, dir: pkg.dir }
      : parts.length === 1 ? { name: '(root modules)', kind: 'module', rule: 'root-modules', path: '.', manifest: null, dir: '.' }
      : parts.length === 2 && nested.has(parts[0]!) ? { name: `${parts[0]} (root modules)`, kind: 'module', rule: 'root-modules', path: parts[0]!, manifest: null, dir: parts[0]! }
      : parts.length === 2 ? { name: parts[0]!, kind: 'module', rule: 'source-directory', path: parts[0]!, manifest: null, dir: parts[0]! }
      : { name: `${parts[0]}/${parts[1]}`, kind: 'module', rule: 'source-directory', path: `${parts[0]}/${parts[1]}`, manifest: null, dir: `${parts[0]}/${parts[1]}` };
    let entry = drafts.get(draft.name);
    if (!entry) drafts.set(draft.name, entry = { ...draft, paths: new Set(), modules: [] });
    entry.paths.add(draft.path);
    entry.modules.push(path);
    owner.set(path, entry);
  }

  // Links: imports (relative through barrels, bare by manifest name, else an external package), HTTP calls to served routes, workspace: dependencies.
  const externals = new Map<string, Draft>();
  const edges = new Map<string, { from: Draft; to: Draft; kind: Edge['kind']; confidence: Edge['confidence']; table?: string; evidence: Evidence[] }>();
  const link = (from: Draft, to: Draft, kind: Edge['kind'], confidence: Edge['confidence'], evidence: Evidence[], table?: string) => {
    if (from === to) return;
    const key = `${from.kind}:${from.name}\0${to.kind}:${to.name}\0${kind}\0${confidence}\0${table ?? ''}`;
    const edge = edges.get(key) ?? edges.set(key, { from, to, kind, confidence, ...(table ? { table } : {}), evidence: [] }).get(key)!;
    edge.evidence.push(...evidence);
  };
  const targets = (file: string, seen = new Set<string>()): Draft[] => {
    if (seen.has(file)) return [];
    seen.add(file);
    const barrel = owner.has(file) ? source(file).reexports : null;
    if (!barrel) return owner.has(file) ? [owner.get(file)!] : [];
    return barrel.flatMap(specifier => { const next = resolveRelativeImport(file, specifier, paths); return next ? targets(next, seen) : []; });
  };
  const routes = [...owner].flatMap(([path, draft]) => source(path).routes.map(route => ({ ...route, file: path, draft })));
  const segments = (path: string) => path.split(/[?#]/)[0]!.replace(/\/+$/, '').split('/');
  const routeMatches = (route: string, call: string) => {
    const [a, b] = [segments(route), segments(call)];
    return a.length === b.length && a.every((part, index) => part === b[index] || part.startsWith(':') || part === '*' || b[index] === ':param');
  };
  for (const [path, from] of owner) {
    const facts = source(path);
    const isPython = pythonPattern.test(path);
    for (const imported of facts.imports) {
      const evidence = [{ path, line: imported.line, text: imported.text }];
      if (isPython) {
        const file = resolvePythonImport(path, imported.specifier, paths);
        if (file && owner.has(file)) link(from, owner.get(file)!, 'import', 'observed', evidence);
        continue;
      }
      if (/^\.{1,2}\//.test(imported.specifier)) {
        const file = resolveRelativeImport(path, imported.specifier, paths);
        for (const to of new Set(file ? targets(file) : [])) link(from, to, 'import', 'observed', evidence);
        continue;
      }
      const name = packageName(imported.specifier);
      if (!name || imported.specifier.startsWith('node:') || builtins.has(name) || /^[./#~]/.test(name)) continue;
      const pkg = byManifest.get(name);
      const to = pkg ? drafts.get(pkg.manifest.name) : externals.get(name) ?? externals.set(name, { name, kind: 'external', rule: 'external-package', paths: new Set(), manifest: name, modules: [], dir: null }).get(name)!;
      if (to) link(from, to, 'import', 'observed', evidence);
    }
    for (const call of facts.calls) {
      const route = routes.find(entry => routeMatches(entry.path, call.path));
      if (route) link(from, route.draft, 'call', call.inferred ? 'inferred' : 'observed', [{ path, line: call.line, text: call.text }, { path: route.file, line: route.line, text: route.text }]);
    }
  }
  for (const pkg of packages) {
    const from = drafts.get(pkg.manifest.name), manifestText = text(`${pkg.dir}/package.json`) ?? '';
    for (const field of ['dependencies', 'devDependencies', 'peerDependencies', 'optionalDependencies']) {
      for (const [name, range] of Object.entries(pkg.manifest[field] ?? {})) {
        const to = byManifest.has(name) ? drafts.get(name) : undefined;
        if (!from || !to || typeof range !== 'string' || !range.startsWith('workspace:')) continue;
        const offset = manifestText.indexOf(`"${name}"`);
        const line = offset < 0 ? 1 : lineOf(manifestText, offset);
        link(from, to, 'dependency', 'observed', [{ path: `${pkg.dir}/package.json`, line, text: lineText(manifestText, line) }]);
      }
    }
  }

  // Deploy and storage (GY-4974): units from deploy files become services, jobs and storage; each owns the modules only its entries reach.
  const unknown: ArchitectureDocument['unknown'] = [];
  const units = extractors.flatMap(extractor => extractor.units?.({ files: deployFiles.get(extractor)!.map(path => ({ path, text: text(path)! })), paths }) ?? []);
  const consumed = new Set<Unit>();
  const resolved = units.filter(unit => !unit.provides).map(unit => {
    const provider = unit.dockerfile && units.find(other => other.provides?.dockerfile === unit.dockerfile!.path && (unit.dockerfile!.target ? other.provides.stage === unit.dockerfile!.target : other.provides.final));
    if (!provider) return unit;
    consumed.add(provider);
    return { ...unit, command: unit.command ?? provider.command, cwd: posix.join(unit.dockerfile!.context, provider.cwd ?? '.'), serves: unit.serves || provider.serves, evidence: [...unit.evidence, ...provider.evidence] };
  });
  for (const unit of units) if (unit.provides?.final && !consumed.has(unit)) resolved.push({ ...unit, cwd: posix.join(/^Dockerfile$/.test(posix.basename(unit.provides.dockerfile)) ? posix.dirname(unit.provides.dockerfile) : '.', unit.cwd ?? '.') });
  const moduleOf = (file: string) => {
    const stem = file.replace(/\.[cm]?[jt]sx?$/, '');
    const stems = [stem, stem.replace(/(^|\/)(?:dist|build|out)\//, '$1src/'), stem.replace(/(^|\/)(?:dist|build|out)\//, '$1')];
    return [file, ...stems.flatMap(base => ['ts', 'tsx', 'mts', 'cts', 'js', 'mjs', 'cjs'].flatMap(extension => [`${base}.${extension}`, `${base}/index.${extension}`]))].find(path => owner.has(path)) ?? null;
  };
  const pythonModuleOf = (spec: string, dir: string) => {
    const clean = spec.split(':')[0]!;
    if (!clean) return null;
    const rel = clean.endsWith('.py') ? clean : clean.replace(/\./g, '/');
    const base = posix.normalize(posix.join(dir, rel)).replace(/\.py$/, '');
    return [`${base}.py`, `${base}/__main__.py`, `${base}/__init__.py`].find(path => owner.has(path)) ?? null;
  };
  const pythonServers = new Set(['uvicorn', 'gunicorn', 'hypercorn', 'daphne', 'granian']);
  const pythonServerFlags = new Set(['--host', '--port', '-p', '--workers', '-w', '--worker-class', '-k', '--bind', '-b', '--log-level', '--timeout', '-t', '--config', '-c', '--env-file', '--root-path', '--limit-concurrency', '--backlog', '--ssl-keyfile', '--ssl-certfile', '--reload-dir', '--forwarded-allow-ips']);
  const flagsWithValue = new Set(['--import', '-r', '--require', '--loader', '--experimental-loader', '--env-file', '--tsconfig', '-C', '--conditions']);
  // The entry modules a command starts; `ran` keeps the innermost command and `started` the package directories its scripts ran in.
  let ran = '';
  const started = new Set<string>();
  const entriesOf = (command: string, cwd: string, depth = 0): string[] => {
    let dir = cwd;
    const found: string[] = [];
    for (const segment of command.split(/&&|\|\||;/)) {
      const parts = words(segment.trim());
      while (parts[0] && (/^\w+=/.test(parts[0]) || ['exec', 'npx', 'pnpx', 'env'].includes(parts[0]))) parts.shift();
      if (['poetry', 'uv', 'pipenv', 'pdm'].includes(posix.basename(parts[0] ?? '')) && parts[1] === 'run') parts.splice(0, 2);
      if (/^python3?(?:\.\d+)*$/.test(posix.basename(parts[0] ?? '')) && parts[1] === '-m' && (pythonServers.has(parts[2] ?? '') || ['fastapi', 'flask', 'celery'].includes(parts[2] ?? ''))) parts.splice(0, 2);
      const tool = posix.basename(parts[0] ?? '');
      if (tool === 'cd') { dir = posix.join(dir, parts[1] ?? '.'); continue; }
      if (['npm', 'pnpm', 'yarn', 'bun'].includes(tool) && parts[1] !== 'exec' && !(tool === 'bun' && parts[1] && /\.[cm]?[jt]sx?$/.test(parts[1]))) {
        let pkgDir = dir, script: string | null = null;
        for (let index = 1; index < parts.length; index++) {
          const word = parts[index]!;
          const named = /^--(?:filter|workspace)=(.+)$/.exec(word)?.[1] ?? (['--filter', '-F', '--workspace', 'workspace'].includes(word) ? parts[++index] : undefined);
          if (named !== undefined) pkgDir = byManifest.get(named)?.dir ?? pkgDir;
          else if (['--prefix', '--dir', '-C'].includes(word)) pkgDir = posix.join(dir, parts[++index] ?? '.');
          else if (!word.startsWith('-') && !['run', 'run-script'].includes(word) && script === null) script = word;
        }
        const body = (pkgDir === '.' ? rootManifest : packages.find(entry => entry.dir === pkgDir)?.manifest ?? json(`${pkgDir}/package.json`))?.scripts?.[script ?? 'start'];
        started.add(pkgDir);
        if (typeof body === 'string' && depth < 4) found.push(...entriesOf(body, pkgDir, depth + 1));
        continue;
      }
      ran = dir === '.' ? segment.trim() : `${segment.trim()}\` in \`${dir}`;
      if (pythonServers.has(tool)) {
        let pyDir = dir;
        let target: string | null = null;
        for (let index = 1; index < parts.length; index++) {
          const word = parts[index]!;
          const appDir = /^--(?:app-dir|chdir)=(.+)$/.exec(word)?.[1] ?? (['--app-dir', '--chdir'].includes(word) ? parts[++index] : undefined);
          if (appDir !== undefined) { pyDir = posix.join(dir, appDir); continue; }
          if (pythonServerFlags.has(word)) { index++; continue; }
          if (word.startsWith('-')) continue;
          if (!target) target = word;
        }
        const file = target ? pythonModuleOf(target, pyDir) : null;
        if (file) found.push(file);
        continue;
      }
      if (tool === 'fastapi') {
        for (let index = 1; index < parts.length; index++) {
          const word = parts[index]!;
          if (['--host', '--port', '--workers', '--root-path', '--app'].includes(word)) { index++; continue; }
          if (word.startsWith('-') || ['run', 'dev'].includes(word)) continue;
          const file = pythonModuleOf(word, dir);
          if (file) { found.push(file); break; }
        }
        continue;
      }
      if (tool === 'flask' || tool === 'celery') {
        for (let index = 1; index < parts.length; index++) {
          const word = parts[index]!;
          const app = /^--app=(.+)$/.exec(word)?.[1] ?? (['-A', '--app'].includes(word) ? parts[++index] : undefined);
          if (app !== undefined) { const file = pythonModuleOf(app, dir); if (file) found.push(file); break; }
        }
        continue;
      }
      if (/^python3?(?:\.\d+)*$/.test(tool)) {
        for (let index = 1; index < parts.length; index++) {
          const word = parts[index]!;
          if (word === '-m') { const file = parts[++index] ? pythonModuleOf(parts[index]!, dir) : null; if (file) found.push(file); break; }
          if (word === '-c') break;
          if (['-W', '-X'].includes(word)) { index++; continue; }
          if (word.startsWith('-')) continue;
          const file = pythonModuleOf(word, dir);
          if (file) found.push(file);
          break;
        }
        continue;
      }
      const runner = ['node', 'tsx', 'ts-node', 'bun', 'deno', 'nodemon'].includes(tool);
      for (let index = runner ? 1 : 0; index < parts.length; index++) {
        const word = parts[index]!;
        if (flagsWithValue.has(word)) { index++; continue; }
        if (word.startsWith('-') || (runner && ['run', 'watch'].includes(word))) continue;
        const file = moduleOf(posix.normalize(posix.join(dir, word)));
        if (file) { found.push(file); break; }
        if (runner) break;
      }
    }
    return found;
  };
  // Reachability over imports: relative, and bare imports of workspace packages by manifest name.
  const packageEntry = (pkg: typeof packages[number], subpath: string): string[] => {
    if (subpath) return [resolveRelativeImport(`${pkg.dir}/package.json`, `./${subpath}`, paths) ?? moduleOf(`${pkg.dir}/${subpath}`)].filter((path): path is string => !!path && owner.has(path));
    const exported = pkg.manifest.exports;
    const declared = [typeof exported === 'string' ? exported : exported?.['.']?.import ?? exported?.['.']?.default ?? exported?.['.'], pkg.manifest.module, pkg.manifest.main, 'src/index', 'index']
      .filter((value): value is string => typeof value === 'string').map(value => moduleOf(posix.join(pkg.dir, value))).find(Boolean);
    return declared ? [declared] : drafts.get(pkg.manifest.name)?.modules ?? [];
  };
  const reach = (entries: string[]) => {
    const seen = new Set<string>(), queue = [...entries];
    while (queue.length) {
      const path = queue.pop()!;
      if (seen.has(path) || !owner.has(path)) continue;
      seen.add(path);
      const isPython = pythonPattern.test(path);
      for (const imported of source(path).imports) {
        if (isPython) { const file = resolvePythonImport(path, imported.specifier, paths); if (file) queue.push(file); continue; }
        if (/^\.{1,2}\//.test(imported.specifier)) { const file = resolveRelativeImport(path, imported.specifier, paths); if (file) queue.push(file); continue; }
        const name = packageName(imported.specifier), pkg = byManifest.get(name);
        if (pkg) queue.push(...packageEntry(pkg, imported.specifier.slice(name.length + 1)));
      }
    }
    return seen;
  };
  const runtimes = new Map<string, Draft>();
  const unitDrafts = new Map<Unit, Draft>();
  for (const unit of resolved) {
    const rename = overrides.components.find(entry => entry.service === unit.name)?.name ?? unit.name;
    ran = '';
    const entries = unit.entries ?? (unit.command ? entriesOf(unit.command, unit.cwd ?? '.') : []);
    const kind: Component['kind'] = unit.storage ? 'storage' : unit.kind ?? (unit.serves ? 'service' : 'job');
    if (!unit.storage && !entries.length) {
      unknown.push({ subject: rename, reason: unit.command ? `${unit.rule} runs \`${unit.command}\`${ran && ran !== unit.command ? ` (\`${ran}\`)` : ''}, which names no module of this repository` : `${unit.rule} names no command and its image none`, evidence: unit.evidence });
      continue;
    }
    const name = unit.storage ?? rename;
    const key = `${kind}:${name}`;
    const draft = runtimes.get(key) ?? runtimes.set(key, { name, kind, rule: unit.rule, paths: new Set(), manifest: null, modules: [], dir: null, deploy: { command: unit.command ?? null, entries: [], evidence: [], libraries: [], wings: [] } }).get(key)!;
    draft.deploy!.entries = [...new Set([...draft.deploy!.entries, ...entries])].sort();
    draft.deploy!.evidence.push(...unit.evidence);
    for (const evidence of unit.evidence) draft.paths.add(evidence.path);
    unitDrafts.set(unit, draft);
  }
  for (const unit of resolved) for (const connection of unit.connects ?? []) {
    const peer = resolved.find(other => other.name === connection.name && other.evidence[0]?.path === unit.evidence[0]?.path);
    const from = unitDrafts.get(unit), to = peer && unitDrafts.get(peer);
    if (from && to) link(from, to, 'deploy', 'observed', [connection.evidence]);
  }
  const reached = new Map<Draft, Set<string>>();
  const reachedBy = new Map<string, Draft[]>();
  for (const draft of runtimes.values()) {
    if (draft.kind === 'storage') continue;
    const modules = reach(draft.deploy!.entries);
    reached.set(draft, modules);
    for (const path of modules) reachedBy.set(path, [...reachedBy.get(path) ?? [], draft]);
  }
  for (const [draft, modules] of reached) {
    draft.modules = [...modules].filter(path => reachedBy.get(path)!.length === 1);
    draft.deploy!.libraries = [...new Set([...modules].filter(path => reachedBy.get(path)!.length > 1).map(path => owner.get(path)!.name))];
    if (draft.kind === 'job') for (const entry of draft.deploy!.entries) for (const loop of source(entry).loops) {
      draft.deploy!.wings.push({ name: loop.name, evidence: [{ path: entry, line: loop.line, text: loop.text }] });
    }
    draft.responsibility = { text: `Runs ${draft.deploy!.command ? `\`${draft.deploy!.command}\`` : draft.deploy!.entries.join(', ')} (${[...draft.paths].join(', ')}).`, rule: 'deploy-command' };
  }
  // Tables: CREATE TABLE and pgTable definitions; data edges from each component's queries, event edges from inserts to SKIP LOCKED polls.
  const extracted = (path: string) => owner.has(path) ? Object.values(source(path).extracted) : extractors.filter(entry => entry.source && deployFiles.get(entry)!.includes(path)).map(entry => entry.source!(text(path)!));
  const tables = new Map<string, Evidence[]>(), variables = new Map<string, string>();
  for (const path of [...owner.keys(), ...new Set([...deployFiles.values()].flat())]) for (const facts of extracted(path)) for (const table of facts.tables ?? []) {
    tables.set(table.name, [...tables.get(table.name) ?? [], { path, line: table.line, text: table.text }]);
    if (table.variable) variables.set(table.variable, table.name);
  }
  let storage = [...runtimes.values()].find(draft => draft.kind === 'storage' && ['Postgres', 'MySQL'].includes(draft.name));
  if (!storage && tables.size) runtimes.set('storage:Postgres', storage = { name: 'Postgres', kind: 'storage', rule: 'tables', paths: new Set(), manifest: null, modules: [], dir: null, deploy: { command: null, entries: [], evidence: [], libraries: [], wings: [] } });
  if (storage) {
    storage.tables = [...tables].map(([name, evidence]) => ({ name, evidence })).sort((a, b) => a.name.localeCompare(b.name));
    for (const [path, draft] of owner) for (const facts of extracted(path)) for (const access of facts.access ?? []) {
      const table = access.table ?? variables.get(access.variable!);
      if (table && tables.has(table)) link(draft, storage, 'data', 'observed', [{ path, line: access.line, text: access.text }], table);
    }
    const uses = [...owner.keys()].flatMap(path => extracted(path).flatMap(facts => (facts.access ?? []).map(access => ({ ...access, path, table: access.table ?? variables.get(access.variable!) }))));
    for (const poll of uses.filter(access => access.op === 'poll')) for (const insert of uses.filter(access => access.op === 'insert' && access.table === poll.table)) {
      for (const consumer of reachedBy.get(poll.path) ?? []) for (const producer of reachedBy.get(insert.path) ?? []) {
        if (producer !== consumer) link(producer, consumer, 'event', 'inferred', [{ path: insert.path, line: insert.line, text: insert.text }, { path: poll.path, line: poll.line, text: poll.text }], poll.table);
      }
    }
  }
  for (const draft of runtimes.values()) if (draft.kind === 'storage') draft.responsibility = { text: `${draft.name}${draft.tables ? ` with ${draft.tables.length} tables` : ''}.`, rule: 'tables' };
  // Unknown: catch-all routes, and apps no deploy file, start script or bin starts.
  const catchAlls = new Map<Draft, Evidence[]>();
  for (const [path, draft] of owner) for (const route of source(path).catchAll) catchAlls.set(draft, [...catchAlls.get(draft) ?? [], { path, line: route.line, text: route.text }]);
  for (const [draft, evidence] of catchAlls) {
    const routes = [...new Set([...owner].filter(([, entry]) => entry === draft).flatMap(([path]) => source(path).catchAll.map(route => `\`${route.path}\``)))];
    unknown.push({ subject: draft.name, reason: `serves a catch-all route ${routes.join(', ')}; the routes behind it cannot be listed statically`, evidence });
  }
  const entries = [...runtimes.values()].flatMap(draft => draft.deploy!.entries);
  for (const pkg of packages) {
    const name = pkg.manifest.name ?? pkg.dir;
    if (!/(^|\/)apps\//.test(pkg.dir) || started.has(pkg.dir) || entries.some(entry => under(entry, pkg.dir)) || !drafts.get(name)?.modules.length) continue;
    unknown.push({ subject: name, reason: 'no deploy file, start script or bin starts a module of this app', evidence: [{ path: `${pkg.dir}/package.json`, line: 1, text: (text(`${pkg.dir}/package.json`) ?? '').split('\n')[0]!.trim() }] });
  }

  // Responsibility: override, manifest description, README, barrel or index comment, the most-imported module's comment, then the module names.
  const importedCount = new Map<string, number>();
  for (const [path] of owner) for (const imported of source(path).imports) {
    const file = pythonPattern.test(path) ? resolvePythonImport(path, imported.specifier, paths) : (/^\.{1,2}\//.test(imported.specifier) ? resolveRelativeImport(path, imported.specifier, paths) : null);
    if (file && owner.get(file) !== owner.get(path)) importedCount.set(file, (importedCount.get(file) ?? 0) + 1);
  }
  // `src/store.ts` beside `src/store/` that imports from it is that directory's entry.
  const isSiblingEntry = (path: string) => source(path).imports.some(entry => entry.specifier.startsWith(`./${posix.basename(path).replace(sourcePattern, '')}/`));
  const siblingEntries = (dir: string) => ['ts', 'tsx', 'js'].map(extension => `${dir}.${extension}`).filter(path => owner.has(path) && isSiblingEntry(path));
  const responsibility = (draft: Draft): Component['responsibility'] => {
    const override = overrides.components.find(entry => entry.name === draft.name && entry.responsibility);
    if (override) return { text: override.responsibility!, rule: 'override' };
    if (draft.responsibility) return draft.responsibility;
    const description = draft.dir && draft.rule === 'workspace-package' ? packages.find(entry => entry.dir === draft.dir)?.manifest.description : undefined;
    if (typeof description === 'string' && description.trim()) return { text: description.trim(), rule: 'manifest-description' };
    if (draft.kind === 'external') {
      const ranges = [rootManifest, ...packages.map(entry => entry.manifest)].flatMap(manifest => ['dependencies', 'devDependencies', 'peerDependencies'].map(field => manifest?.[field]?.[draft.name]).filter(Boolean));
      return { text: `Third-party package ${draft.name}${ranges.length ? ` ${ranges[0]}` : ''}.`, rule: 'names' };
    }
    const dir = draft.rule === 'root-modules' ? null : draft.dir;
    const readme = dir ? readmes.find(path => posix.dirname(path) === dir) : undefined;
    const paragraph = readme ? firstSentence((text(readme) ?? '').split(/\n\s*\n/).map(part => part.trim()).find(part => part && !part.startsWith('#') && !part.startsWith('![') && !part.startsWith('[!')) ?? '') : null;
    if (paragraph) return { text: paragraph, rule: 'readme' };
    // A directory's index, or its sibling entry, describes the directory.
    const index = dir ? ['ts', 'tsx', 'js', 'mjs'].flatMap(extension => [`${dir}/index.${extension}`, `${dir}/src/index.${extension}`]) : [];
    const barrel = [...index, ...(dir ? siblingEntries(dir) : [])].find(path => owner.has(path) && source(path).comment);
    if (barrel) return { text: source(barrel).comment!, rule: 'barrel-comment' };
    const commented = draft.modules.filter(path => source(path).comment && !isSiblingEntry(path)).sort((a, b) => (importedCount.get(b) ?? 0) - (importedCount.get(a) ?? 0) || a.localeCompare(b));
    if (commented.length) return { text: source(commented[0]!).comment!, rule: 'module-comment' };
    const names = draft.modules.map(path => posix.basename(path).replace(sourcePattern, ''));
    return { text: `Modules ${names.slice(0, 6).join(', ')}${names.length > 6 ? ` and ${names.length - 6} more` : ''}.`, rule: 'names' };
  };

  // Identity: the previous document's id by manifest name, then by path, then by following Git renames of at least half a component's modules.
  const all = [...drafts.values(), ...externals.values()].sort((a, b) => a.name.localeCompare(b.name));
  const previous = options.previous ?? null;
  const ids = new Map<Draft, string>();
  const retired = [...(previous?.retired ?? [])];
  if (previous) {
    const taken = new Set<string>();
    const claim = (draft: Draft, id: string | undefined) => { if (id && !taken.has(id) && !ids.has(draft)) { ids.set(draft, id); taken.add(id); } };
    for (const draft of all) if (draft.kind === 'external') claim(draft, previous.components.find(entry => entry.kind === 'external' && entry.name === draft.name)?.id);
    for (const draft of all) if (draft.manifest && draft.kind !== 'external') claim(draft, previous.components.find(entry => entry.kind !== 'external' && entry.manifest === draft.manifest)?.id);
    for (const draft of all) if (draft.kind !== 'external') claim(draft, previous.components.find(entry => entry.kind !== 'external' && entry.name === draft.name && entry.rule === draft.rule)?.id);
    const renamed = new Map<string, string>();
    const diff = (await git(['diff', '-M', '--name-status', '-z', previous.revision, revision])).split('\0');
    for (let at = 0; at < diff.length;) {
      const status = diff[at] ?? '';
      if (status.startsWith('R') || status.startsWith('C')) { if (status.startsWith('R')) renamed.set(utf8(diff[at + 1]!), utf8(diff[at + 2]!)); at += 3; }
      else at += status ? 2 : 1;
    }
    const followers = new Map<Draft, { id: string; name: string; count: number }[]>();
    for (const old of previous.components) {
      if (['external', 'service', 'job', 'storage'].includes(old.kind) || !old.modules.length) continue;
      const counts = new Map<Draft, number>();
      for (const module of old.modules) {
        const next = owner.get(renamed.get(module) ?? module);
        if (next) counts.set(next, (counts.get(next) ?? 0) + 1);
      }
      const [best, count] = [...counts].sort((a, b) => b[1] - a[1])[0] ?? [];
      if (best && count! * 2 >= old.modules.length) followers.set(best, [...followers.get(best) ?? [], { id: old.id, name: old.name, count: count! }]);
      else if (!taken.has(old.id)) retired.push({ id: old.id, name: old.name, merged_into: null });
    }
    for (const [draft, list] of followers) {
      list.sort((a, b) => b.count - a.count || a.id.localeCompare(b.id));
      if (!ids.has(draft)) for (const entry of list) { claim(draft, entry.id); if (ids.has(draft)) break; }
    }
    for (const [draft, list] of followers) for (const entry of list) if (!taken.has(entry.id)) { retired.push({ id: entry.id, name: entry.name, merged_into: ids.get(draft)! }); taken.add(entry.id); }
  }
  const used = new Set([...ids.values(), ...retired.map(entry => entry.id), ...(previous?.components.map(entry => entry.id) ?? [])]);
  for (const draft of all) {
    if (ids.has(draft)) continue;
    let id = draft.kind === 'external' ? `external:${draft.name}` : hashId(draft.name);
    if (used.has(id)) id = hashId(`${draft.name}@${revision}`);
    ids.set(draft, id);
    used.add(id);
  }

  for (const draft of runtimes.values()) ids.set(draft, `${draft.kind}:${draft.name}`);
  for (const draft of runtimes.values()) if (draft.deploy) draft.deploy.libraries = draft.deploy.libraries.map(name => ids.get(drafts.get(name)!)!).sort();
  const components: Component[] = [...all, ...runtimes.values()].map(draft => {
    const counted = draft.modules.filter(path => !/\.d\.[cm]?ts$/.test(path) && !/\.min\.[cm]?js$/.test(path) && !source(path).generated);
    return {
      id: ids.get(draft)!, name: draft.name, kind: draft.kind, rule: draft.rule, paths: [...draft.paths].sort(), manifest: draft.manifest, responsibility: responsibility(draft),
      size: { modules: draft.modules.length, lines: counted.reduce((sum, path) => sum + source(path).lines, 0), bytes: counted.reduce((sum, path) => sum + source(path).bytes, 0), excluded: draft.modules.length - counted.length },
      modules: [...draft.modules].sort(),
      ...(draft.deploy ? { deploy: draft.deploy } : {}), ...(draft.tables ? { tables: draft.tables } : {}),
    };
  });
  return {
    schema: 'mainworks.architecture/1', revision, previous_revision: previous?.revision ?? null, components,
    edges: [...edges.values()].map(edge => ({ from: ids.get(edge.from)!, to: ids.get(edge.to)!, kind: edge.kind, confidence: edge.confidence, ...(edge.table ? { table: edge.table } : {}), evidence: edge.evidence }))
      .sort((a, b) => a.from.localeCompare(b.from) || a.to.localeCompare(b.to) || a.kind.localeCompare(b.kind) || a.confidence.localeCompare(b.confidence) || (a.table ?? '').localeCompare(b.table ?? '')),
    retired, unknown: unknown.sort((a, b) => a.subject.localeCompare(b.subject)), warnings, stats,
  };
}
