import { symlink } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { onSearchPath } from '../../src/runtime-binary.js';
import { temporaryDirectory } from './temp-dirs.js';

// The caller has system tools and no agent runtimes. A host may install
// Claude next to Git, so removing whole PATH entries loses both.
export async function askCallerPath(): Promise<string> {
  const dir = await temporaryDirectory('ask-caller-bin');
  const tools = ['git', 'bash', 'tar', 'chmod'];
  if (process.platform === 'linux') tools.push('ionice', 'nice');
  await symlink(process.execPath, join(dir, 'node'));
  for (const name of tools) {
    const file = onSearchPath(name);
    if (!file) throw new Error(`Missing ${name} for the ask fixture`);
    await symlink(resolve(file), join(dir, name));
  }
  return dir;
}
