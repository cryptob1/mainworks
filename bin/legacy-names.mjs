/** The sole compatibility boundary for installations created under the former product name. */
export const legacyName = 'graphyard';
export const legacyPrefix = 'GRAPHYARD';
/** Read an existing install's setting without changing the environment inherited by its children. */
export function installedSetting(name, env) {
    const bare = name.replace(/^(?:GRAPHYARD|MAINWORKS)_/, '');
    return env[`MAINWORKS_${bare}`] ?? env[`GRAPHYARD_${bare}`];
}
/** Reuse a running install's state: existing processes keep their original paths. */
export async function reuseInstalledState(root) {
    const { existsSync } = await import('node:fs');
    const { symlink } = await import('node:fs/promises');
    const { join } = await import('node:path');
    const old = join(root, `.${legacyName}`), current = join(root, '.mainworks');
    if (existsSync(old) && !existsSync(current))
        await symlink(`.${legacyName}`, current);
}
/** Rewrite generated command references, leaving credentials, database names and live paths intact. */
export async function migrateInstalledCommands(directory, roots, unitDirectory) {
    const { existsSync } = await import('node:fs');
    const { lstat, readFile, readdir, rename, writeFile } = await import('node:fs/promises');
    const { join } = await import('node:path');
    const command = new RegExp(`\\b${legacyName}(?=\\.mjs(?:[\\s"']|$)|[\\s"'])`, 'g');
    const rewrite = async (file) => {
        const info = await lstat(file).catch((error) => { if (error.code === 'ENOENT')
            return null; throw error; });
        if (!info?.isFile())
            return false;
        const before = await readFile(file, 'utf8');
        const launcher = new RegExp(`[^\\s\"']*/bin/${legacyName}\\.mjs`, 'g');
        const after = before.replace(launcher, join(directory, 'bin', 'mainworks.mjs')).replace(command, 'mainworks');
        if (after === before)
            return false;
        const pending = `${file}.name-migration`;
        await writeFile(pending, after, { mode: info.mode & 0o777 });
        await rename(pending, file);
        return true;
    };
    for (const root of roots) {
        await reuseInstalledState(root);
        for (const name of ['connection.json', 'master.json'])
            await rewrite(join(root, '.mainworks', name));
    }
    const units = await readdir(unitDirectory).catch((error) => { if (error.code === 'ENOENT')
        return []; throw error; });
    const changedUnits = [];
    for (const name of units) {
        if (!name.endsWith('.service')) continue;
        if (!name.startsWith(`${legacyName}-`) && !name.startsWith('mainworks-'))
            continue;
        const file = join(unitDirectory, name), text = await readFile(file, 'utf8');
        if ([directory, ...roots].some(root => text.includes(`${root}/`))) {
            await rewrite(file);
            changedUnits.push(name);
        }
    }
    for (const name of ['cli-path', 'start.sh'])
        await rewrite(join(directory, name));
    return changedUnits;
}

export async function retireInstalledLauncher(directory) {
    const { existsSync } = await import('node:fs');
    const { unlink } = await import('node:fs/promises');
    const { join } = await import('node:path');
    const oldLauncher = join(directory, 'bin', `${legacyName}.mjs`);
    if (existsSync(join(directory, 'bin', 'mainworks.mjs')))
        await unlink(oldLauncher).catch((error) => { if (error.code !== 'ENOENT')
            throw error; });
}
/** The original unit prefix remains valid while a running install reuses its units. */
export const installedMasterUnit = new RegExp(`^(?:${legacyName}|mainworks)-master[A-Za-z0-9@._-]*\\.service$`);
export const installedUnitPrefix = new RegExp(`^(${legacyName}|mainworks)-master`);
export const oldLoopUnit = `${legacyName}-master.service`;
export const oldExecutorUnit = `${legacyName}-executor@.service`;
export const oldTrialImage = `${legacyName}-trial:local`;
/** Existing PostgreSQL identities belong to the data, not to the release being installed. */
export function installedDatabaseIdentity(url) {
    if (url) {
        const parsed = new URL(url);
        if (parsed.username === legacyName && parsed.pathname === `/${legacyName}`)
            return { user: legacyName, database: legacyName };
    }
    return { user: 'mainworks', database: 'mainworks' };
}
/** Keep an existing Compose project's volume and database together on its first renamed deployment. */
export function installedComposeNames(text, installId) {
    const old = new RegExp(`^name:\\s*${legacyName}-`, 'm').test(text);
    const prefix = old ? legacyName : 'mainworks';
    return { project: `${prefix}-${installId}`, volume: `${prefix}-data`, user: prefix, database: prefix };
}
export const oldRepositoryConfigName = `${legacyName}.json`;

/** The pinned upgrader invokes its old path after npm ci. Only that in-flight
 * upgrade gets a temporary entry, which immediately runs the current command. */
export async function prepareForwardHandover(root) {
    const { existsSync } = await import('node:fs');
    const { mkdir, readFile, writeFile } = await import('node:fs/promises');
    const { join, resolve, dirname } = await import('node:path');
    const { execFileSync } = await import('node:child_process');
    root = resolve(root);
    if (!root.includes(`/.${legacyName}/cli-releases/`) && !existsSync(join(root, `.${legacyName}`, 'upgrade.json'))) return false;
    const name = `bin/${legacyName}.mjs`;
    await writeFile(join(root, name), "#!/usr/bin/env node\nimport './mainworks.mjs';\n", { mode: 0o755 });
    const exclude = execFileSync('git', ['-C', root, 'rev-parse', '--path-format=absolute', '--git-path', 'info/exclude'], { encoding: 'utf8' }).trim();
    await mkdir(dirname(exclude), { recursive: true });
    const before = await readFile(exclude, 'utf8').catch(error => { if (error.code === 'ENOENT') return ''; throw error; });
    if (!before.split('\n').includes(`/${name}`)) await writeFile(exclude, `${before}${before.endsWith('\n') || !before ? '' : '\n'}/${name}\n`);
    return true;
}

/** Carry a signed-in browser and its preferences across the rename once. */
export function migrateBrowserStorage(storage) {
    for (const key of Object.keys(storage)) {
        if (!key.startsWith(`${legacyName}-`) && !key.startsWith(`${legacyName}.`)) continue;
        const current = `mainworks${key.slice(legacyName.length)}`;
        if (storage.getItem(current) === null) storage.setItem(current, storage.getItem(key));
        storage.removeItem(key);
    }
}

/** A managed repository can keep its committed policy until its own rename lands. */
export function installedConfigPath(root, exists) {
    const current = `${root}/mainworks.json`, previous = `${root}/${oldRepositoryConfigName}`;
    return exists(current) || !exists(previous) ? current : previous;
}

/** Run under the existing schema migration transaction and advisory lock. The view
 * lets an older release see the newer generation and refuse an unsafe rollback. */
export const migrateSchemaNamesSql = `DO $$ BEGIN
  IF to_regclass('mainworks_schema') IS NULL AND to_regclass('${legacyName}_schema') IS NOT NULL THEN
    ALTER TABLE ${legacyName}_schema RENAME TO mainworks_schema;
    ALTER TABLE mainworks_schema RENAME COLUMN ${legacyName}_version TO mainworks_version;
    CREATE VIEW ${legacyName}_schema AS SELECT version, applied_at, mainworks_version AS ${legacyName}_version FROM mainworks_schema;
  END IF;
END $$;`;
export async function readPreviousSchema(db) {
    const found = (await db.query(`SELECT to_regclass('${legacyName}_schema') AS oid`)).rows[0].oid;
    if (!found) return null;
    return (await db.query(`SELECT COALESCE(MAX(version),0) AS version, (SELECT ${legacyName}_version FROM ${legacyName}_schema ORDER BY version DESC LIMIT 1) AS release, obj_description(to_regclass('${legacyName}_schema'),'pg_class') AS digest FROM ${legacyName}_schema`)).rows[0];
}

/** Backups stay readable by the releases before the rename, which a rollback restores with. */
export const backupFormat = `${legacyName}-backup-v1`;
export const backupVersionField = `${legacyName}Version`;
