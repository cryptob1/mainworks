// Concern: the merge writer's secret scan (GY-2009) — the same pinned gitleaks check the former
// Actions secrets job ran, now part of the trial that gates every merge.
import { createHash } from 'node:crypto';
import { chmod, mkdir, mkdtemp, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { existsSync } from 'node:fs';
import type { ChildRun } from '../child-runner.js';

/** Pinned gitleaks release the former `.github/workflows/ci.yml` secrets job used. */
export const gitleaksVersion = '8.30.1';
const gitleaksArchive = `gitleaks_${gitleaksVersion}_linux_x64.tar.gz`;
const gitleaksUrl = `https://github.com/gitleaks/gitleaks/releases/download/v${gitleaksVersion}/${gitleaksArchive}`;
export const gitleaksSha256 = '551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb';
export const gitleaksIgnorePath = '.github/gitleaksignore.txt';

/** Where the pinned binary is kept across trials: under the managed worktree root, keyed by version and archive digest. */
export const secretScanCacheDirectory = (managedRoot: string) => resolve(managedRoot, '.secret-scan', `gitleaks-${gitleaksVersion}-${gitleaksSha256.slice(0, 12)}`);

/** How a gitleaks run that reported no findings ended: its status or signal, the runner's own reason, and whether the deadline killed it. */
interface SecretScanExecution { status: number | null; signal: string | null; cause?: unknown; timedOut?: boolean }

/** gitleaks' exit status when it found leaks (its default `--exit-code`). Any other ending is no verdict. */
const gitleaksFindingsStatus = 1;

/**
 * The scan's answer: a pass, the merge's failure (`detail` holds gitleaks' report), or no verdict —
 * `unavailable` when the binary could not be had, `execution` when gitleaks ran but did not end with
 * its findings status (a deadline kill, a signal, a spawn or capture failure, an error exit).
 */
export type SecretScanResult = { ok: true } | { ok: false; detail: string; unavailable?: true; execution?: SecretScanExecution; finding?: SecretScanFinding };

/** GY-6104: the earliest finding of a scan, as a validated repository-relative file, line and rule ID; never its value or text. */
export interface SecretScanFinding { file?: string; line?: number; rule?: string }
const findingRule = /^[a-z0-9][a-z0-9-]{0,63}$/, findingPath = /^[A-Za-z0-9_.@+-][A-Za-z0-9_.@+/-]{0,159}$/;
/** The safe parts of a finding: a bounded repository-relative path without empty, `.` or `..` segments or long hex runs, a positive line and a rule ID; null when none is safe. */
export function safeScanFinding(raw: unknown): SecretScanFinding | null {
  if (!raw || typeof raw !== 'object') return null;
  const { file, line, rule } = raw as Record<string, unknown>;
  const safe: SecretScanFinding = {
    ...(typeof file === 'string' && findingPath.test(file) && !/[0-9a-f]{32,}/i.test(file) && file.split('/').every(part => part !== '' && part !== '.' && part !== '..') ? { file } : {}),
    ...(typeof line === 'number' && Number.isInteger(line) && line > 0 && line < 1e7 ? { line } : {}),
    ...(typeof rule === 'string' && findingRule.test(rule) ? { rule } : {}),
  };
  return Object.keys(safe).length ? safe : null;
}
/** The first finding of gitleaks' JSON report, read for its File, StartLine and RuleID alone. */
function secretScanReportFinding(report: string): SecretScanFinding | null {
  try {
    const entries: unknown = JSON.parse(report), first: unknown = Array.isArray(entries) ? entries[0] : undefined;
    if (!first || typeof first !== 'object') return null;
    const { File, StartLine, RuleID } = first as Record<string, unknown>;
    return safeScanFinding({ file: File, line: StartLine, rule: RuleID });
  } catch { return null; }
}

export interface SecretScanInput {
  /** The trial checkout whose HEAD history is scanned. */
  worktree: string;
  /** Where to cache the pinned binary: a durable directory (`secretScanCacheDirectory`) that outlives the trial. */
  cacheDirectory: string;
  /** The tip the change merges onto: only the commits after it are scanned. */
  baseTip?: string;
  /** GY-4176: the commit to scan up to; defaults to `HEAD`. */
  head?: string;
  run: ChildRun;
  /** Download the archive; tests substitute a fake. */
  download?: (url: string) => Promise<Buffer>;
  timeoutMs?: number;
  /** The host platform and architecture; `process.platform`/`process.arch` unless a test names others. */
  platform?: string;
  arch?: string;
  /** The archive digest the download must match; `gitleaksSha256` unless a test's fake archive names its own. */
  sha256?: string;
  /** GY-6104: also write gitleaks' JSON report to a private temporary file, read the earliest finding's file, line and rule from it, then remove it. */
  report?: boolean;
}

/**
 * The argv the trial runs the scan with, redacted, with the repository's ignore file when it has one: the
 * commits the change adds (`baseTip..HEAD`, GY-3171), or HEAD's whole history when no base tip is named.
 */
export const secretScanArgv = (worktree: string, binary = 'gitleaks', ignore = existsSync(join(worktree, gitleaksIgnorePath)), baseTip?: string, head = 'HEAD') =>
  [binary, 'git', '--redact', `--log-opts=${baseTip ? `${baseTip}..${head}` : head}`, ...(ignore ? ['--gitleaks-ignore-path', join(worktree, gitleaksIgnorePath)] : []), worktree];

/** Obtain the pinned binary in `cacheDirectory` once: a later trial finds it there and downloads nothing. */
async function pinnedBinary(input: SecretScanInput, timeoutMs: number): Promise<string> {
  const binary = join(input.cacheDirectory, 'gitleaks');
  if (existsSync(binary)) return binary;
  const platform = input.platform ?? process.platform, arch = input.arch ?? process.arch;
  if (platform !== 'linux' || arch !== 'x64') throw new Error(`the pinned gitleaks archive ${gitleaksArchive} is linux x64 only; this host is ${platform} ${arch}`);
  await mkdir(input.cacheDirectory, { recursive: true });
  const download = input.download ?? (async (url: string) => {
    const response = await fetch(url, { signal: AbortSignal.timeout(timeoutMs) });
    if (!response.ok) throw new Error(`gitleaks download failed (${response.status})`);
    return Buffer.from(await response.arrayBuffer());
  });
  const archive = await download(gitleaksUrl);
  const digest = createHash('sha256').update(archive).digest('hex');
  const pinned = input.sha256 ?? gitleaksSha256;
  if (digest !== pinned) throw new Error(`gitleaks archive sha256 ${digest} does not match ${pinned}`);
  // Extracted beside the cache and renamed into place, so a concurrent trial never runs a half-written binary.
  const staging = await mkdtemp(join(input.cacheDirectory, 'staging-'));
  try {
    const archivePath = join(staging, gitleaksArchive);
    await writeFile(archivePath, archive, { mode: 0o600 });
    await input.run('tar', ['-xzf', archivePath, '-C', staging, 'gitleaks'], { timeoutMs });
    await chmod(join(staging, 'gitleaks'), 0o700);
    await rename(join(staging, 'gitleaks'), binary);
  } finally { await rm(staging, { recursive: true, force: true }); }
  return binary;
}

/**
 * Obtain (once, cached) the pinned gitleaks binary and scan the commits `worktree`'s HEAD adds to `baseTip` with the repository's
 * ignore file. Only gitleaks' findings status fails the scan; a binary that cannot be had (download,
 * digest or platform) is `unavailable`, and a run that ended any other way carries its `execution`:
 * the trial treats both as no verdict (a timeout or runner failure) rather than the merge's failure.
 */
export async function runSecretScan(input: SecretScanInput): Promise<SecretScanResult> {
  const timeoutMs = input.timeoutMs ?? 120_000;
  let binary: string;
  try { binary = await pinnedBinary(input, timeoutMs); }
  catch (error) { return { ok: false, unavailable: true, detail: `secret scan unavailable: ${error instanceof Error ? error.message : String(error)}` }; }
  const [command, ...args] = secretScanArgv(input.worktree, binary, undefined, input.baseTip, input.head);
  // GY-6104: the JSON report goes to a private temporary file, read for the earliest finding's rule, file and line, then removed.
  const reportDirectory = input.report ? await mkdtemp(join(tmpdir(), 'mw-secret-scan-')).catch(() => null) : null;
  const reportFile = reportDirectory ? join(reportDirectory, 'report.json') : null;
  try {
    // The report flags go before the trailing worktree positional, so consumers reading the last argument as the worktree keep working.
    const report = reportFile ? ['--report-format', 'json', '--report-path', reportFile] : [];
    await input.run(command!, [...args.slice(0, -1), ...report, ...args.slice(-1)], { cwd: input.worktree, timeoutMs });
    return { ok: true };
  } catch (error) {
    const failed = error as { status?: number | null; signal?: string | null; cause?: unknown; timedOut?: boolean; stdout?: unknown; stderr?: unknown; message?: string };
    const out = `${typeof failed.stdout === 'string' ? failed.stdout : ''}${typeof failed.stderr === 'string' ? failed.stderr : ''}` || String(failed.message ?? error);
    const detail = out.slice(0, 4000);
    const status = typeof failed.status === 'number' ? failed.status : null, signal = failed.signal ?? null;
    if (status === gitleaksFindingsStatus && signal === null && failed.cause === undefined && !failed.timedOut) {
      const finding = reportFile ? await readFile(reportFile, 'utf8').then(secretScanReportFinding, () => null) : null;
      return { ok: false, detail, ...(finding ? { finding } : {}) };
    }
    return { ok: false, detail, execution: { status, signal, ...(failed.cause !== undefined ? { cause: failed.cause } : {}), ...(failed.timedOut ? { timedOut: true } : {}) } };
  } finally {
    if (reportDirectory) await rm(reportDirectory, { recursive: true, force: true }).catch(() => {});
  }
}
