/** The sole compatibility boundary for installations created under the former product name. */
export const legacyName = 'graphyard';
export const legacyPrefix = 'GRAPHYARD';

/** Read an existing install's setting without changing the environment inherited by its children. */
export function installedSetting(name: string, env: Record<string, string | undefined>) {
  const bare = name.replace(/^(?:GRAPHYARD|MAINWORKS)_/, '');
  return env[`MAINWORKS_${bare}`] ?? env[`GRAPHYARD_${bare}`];
}


/** Reuse a running install's state: existing processes keep their original paths. */
export async function reuseInstalledState(root: string) {
  const { existsSync } = await import('node:fs');
  const { symlink } = await import('node:fs/promises');
  const { join } = await import('node:path');
  const old = join(root, `.${legacyName}`), current = join(root, '.mainworks');
  if (existsSync(old) && !existsSync(current)) await symlink(`.${legacyName}`, current);
}

/** Rewrite generated command references, leaving credentials, database names and live paths intact. */
export async function migrateInstalledCommands(directory: string, roots: string[], unitDirectory: string) {
  const { existsSync } = await import('node:fs');
  const { lstat, readFile, readdir, rename, unlink, writeFile } = await import('node:fs/promises');
  const { join } = await import('node:path');
  const command = new RegExp(`\\b${legacyName}(?=\\.mjs(?:[\\s"']|$)|[\\s"'])`, 'g');
  const rewrite = async (file: string) => {
    const info = await lstat(file).catch((error: NodeJS.ErrnoException) => { if (error.code === 'ENOENT') return null; throw error; });
    if (!info?.isFile()) return;
    const before = await readFile(file, 'utf8'), after = before.replace(command, 'mainworks');
    if (after === before) return;
    const pending = `${file}.name-migration`;
    await writeFile(pending, after, { mode: info.mode & 0o777 });
    await rename(pending, file);
  };
  for (const root of roots) {
    await reuseInstalledState(root);
    for (const name of ['connection.json', 'master.json']) await rewrite(join(root, '.mainworks', name));
  }
  const units = await readdir(unitDirectory).catch((error: NodeJS.ErrnoException) => { if (error.code === 'ENOENT') return []; throw error; });
  for (const name of units) {
    if (!name.startsWith(`${legacyName}-`) && !name.startsWith('mainworks-')) continue;
    const file = join(unitDirectory, name), text = await readFile(file, 'utf8');
    if ([directory, ...roots].some(root => text.includes(`${root}/`))) await rewrite(file);
  }
  for (const name of ['cli-path', 'start.sh']) await rewrite(join(directory, name));
  const oldLauncher = join(directory, 'bin', `${legacyName}.mjs`);
  if (existsSync(join(directory, 'bin', 'mainworks.mjs'))) await unlink(oldLauncher).catch((error: NodeJS.ErrnoException) => { if (error.code !== 'ENOENT') throw error; });
}

/** The original unit prefix remains valid while a running install reuses its units. */
export const installedMasterUnit = new RegExp(`^(?:${legacyName}|mainworks)-master[A-Za-z0-9@._-]*\\.service$`);
export const installedUnitPrefix = new RegExp(`^(${legacyName}|mainworks)-master`);
export const oldLoopUnit = `${legacyName}-master.service`;
export const oldExecutorUnit = `${legacyName}-executor@.service`;
export const oldTrialImage = `${legacyName}-trial:local`;

/** Existing PostgreSQL identities belong to the data, not to the release being installed. */
export function installedDatabaseIdentity(url?: string) {
  if (url) {
    const parsed = new URL(url);
    if (parsed.username === legacyName && parsed.pathname === `/${legacyName}`) return { user: legacyName, database: legacyName };
  }
  return { user: 'mainworks', database: 'mainworks' };
}

/** Keep an existing Compose project's volume and database together on its first renamed deployment. */
export function installedComposeNames(text: string, installId: string) {
  const old = new RegExp(`^name:\\s*${legacyName}-`, 'm').test(text);
  const prefix = old ? legacyName : 'mainworks';
  return { project: `${prefix}-${installId}`, volume: `${prefix}-data`, user: prefix, database: prefix };
}
