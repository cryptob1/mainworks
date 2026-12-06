/** The sole compatibility boundary for installations created under the former product name. */
export const legacyName = 'graphyard';
export const legacyPrefix = 'GRAPHYARD';

/** Read an existing install's setting without changing the environment inherited by its children. */
export function installedSetting(name: string, env: Record<string, string | undefined>) {
  const bare = name.replace(/^GRAPHYARD_/, '');
  return env[`MAINWORKS_${bare}`] ?? env[`GRAPHYARD_${bare}`];
}
