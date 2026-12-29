import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

// Offline provisioning (GY-5149 / GY-5154): a test machine without network can supply the exact release
// archive Dockerfile's trial stage pins (opencode-linux-x64-baseline.tar.gz) as a read-only file at
// /inputs/opencode.tar.gz. When that file exists it takes precedence over any opencode on PATH and over a
// download: its bytes are checked against the Dockerfile's sha256 BEFORE extraction (a mismatch fails the
// test), the verified copy is extracted into a temporary directory, and the archive itself is never
// written. Without the file, an opencode on PATH reporting the pinned version is used, else the pinned
// release is downloaded and checked the same way.

export type OpencodeInstall = { kind: 'release'; version: string; url: string; sha256: string } | { kind: 'npm'; version: string };

export const offlineOpencodeArchive = '/inputs/opencode.tar.gz';

/** True when `opencode --version` output names exactly `version`, bare (2.4.5) or as OpenCode prints it (opencode v2.4.5). */
export function reportsOpencodeVersion(output: string, version: string): boolean {
  return output.trim().split(/\s+/).some(token => token === version || token === `v${version}`);
}

function extractVerified(archive: Buffer, spec: OpencodeInstall & { kind: 'release' }, source: string, binDir: string): string {
  assert.equal(createHash('sha256').update(archive).digest('hex'), spec.sha256, `sha256 mismatch for ${source}`);
  const tgz = join(binDir, 'opencode.tar.gz');
  writeFileSync(tgz, archive);
  const extracted = spawnSync('tar', ['-xzf', tgz, '-C', binDir, 'opencode'], { encoding: 'utf8' });
  assert.equal(extracted.status, 0, `tar extract failed: ${extracted.stderr}${extracted.stdout}`);
  const bin = join(binDir, 'opencode');
  chmodSync(bin, 0o755);
  return bin;
}

/** The opencode the trial stage installs: the offline archive if supplied, else PATH, else the pinned download. */
export async function resolveTrialOpencode(spec: OpencodeInstall, root: string, env: NodeJS.ProcessEnv, archivePath = offlineOpencodeArchive): Promise<string> {
  const binDir = join(root, 'opencode-bin');
  if (spec.kind === 'release' && existsSync(archivePath)) {
    mkdirSync(binDir, { recursive: true });
    const bin = extractVerified(readFileSync(archivePath), spec, archivePath, binDir);
    const reported = spawnSync(bin, ['--version'], { env, encoding: 'utf8', timeout: 15_000 });
    const output = `${reported.stdout}${reported.stderr}`;
    assert.ok(reported.status === 0 && reportsOpencodeVersion(output, spec.version), `${archivePath} opencode does not report ${spec.version}: ${output}`);
    return bin;
  }

  const onPath = spawnSync('opencode', ['--version'], { env, encoding: 'utf8', timeout: 15_000 });
  if (onPath.status === 0 && reportsOpencodeVersion(`${onPath.stdout}${onPath.stderr}`, spec.version)) return 'opencode';

  mkdirSync(binDir, { recursive: true });
  if (spec.kind === 'release') {
    const response = await fetch(spec.url);
    assert.equal(response.status, 200, `download ${spec.url} returned HTTP ${response.status}`);
    return extractVerified(Buffer.from(await response.arrayBuffer()), spec, spec.url, binDir);
  }
  const installed = spawnSync('npm', ['install', '--prefix', binDir, '--no-save', '--no-audit', '--no-fund', `opencode-ai@${spec.version}`], { env, encoding: 'utf8', timeout: 120_000 });
  assert.equal(installed.status, 0, `npm install opencode-ai@${spec.version} failed: ${installed.stderr}${installed.stdout}`);
  return join(binDir, 'node_modules', '.bin', 'opencode');
}

/** What Dockerfile's trial stage installs: the pinned release archive and its sha256, or an npm version. */
export function trialOpencodeInstall(dockerfile: string): OpencodeInstall {
  const trial = dockerfile.split(/^FROM /m).find(stage => / AS trial\r?\n/.test(stage)) ?? '';
  const release = trial.match(/https:\/\/github\.com\/anomalyco\/opencode\/releases\/download\/v(\d+\.\d+\.\d+)\/opencode-linux-x64[^\s"']+\.tar\.gz/);
  if (release) {
    const hash = trial.match(/([0-9a-f]{64})\s+\/tmp\/opencode\.tar\.gz/);
    assert.ok(hash, 'Dockerfile trial stage pins a sha256sum for /tmp/opencode.tar.gz');
    return { kind: 'release', version: release[1]!, url: release[0], sha256: hash[1]! };
  }
  const npm = trial.match(/\bopencode-ai@(\d+\.\d+\.\d+)\b/);
  assert.ok(npm, 'Dockerfile trial stage installs opencode (release binary or opencode-ai@<version>)');
  return { kind: 'npm', version: npm[1]! };
}
