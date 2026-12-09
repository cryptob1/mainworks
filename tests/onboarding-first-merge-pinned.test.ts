// GY-5536: the daily onboarding run's scratch install lives under /var/tmp, so its trial's writable
// directories mount inside the container's private /var/tmp, itself a directory in the trial's session
// directory. Docker makes a missing mount point inside another bind mount as root, on the host, so the
// scratch install could not be removed (EACCES rmdir). The trial's own user now makes every such mount point first.
import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readdir, rm, stat } from 'node:fs/promises';
import { join } from 'node:path';
import test from 'node:test';
import { trialContainerWords } from '../src/merge-writer/trial-container.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

test('unit:onboarding-first-merge-pinned — a writable directory under /var/tmp gets its mount point inside the private /var/tmp made by the trial user, so the trial leaves nothing it cannot remove', async () => {
  const scratch = await temporaryDirectory('onboarding-first-merge');
  const session = join(scratch, 'trial', 'mainworks-trial-gy-1-aaaaaaa-bbbbbbbb');
  await mkdir(session, { recursive: true });
  const install = await mkdtemp('/var/tmp/mainworks-onboarding-');
  try {
    const temporary = await mkdtemp(join(install, 'gy-t')), kept = join(scratch, 'kept'), state = join(scratch, 'state');
    await mkdir(kept); await mkdir(state);
    trialContainerWords([session, temporary, kept], [], 'mainworks-trial:test', 'bridge', undefined, undefined, [[state, join(kept, 'deep', '.mainworks')]]);
    const [privateVarTmp] = (await readdir(session)).filter(name => name.startsWith('var-tmp-'));
    for (const point of [join(session, privateVarTmp!, temporary.slice('/var/tmp/'.length)), join(kept, 'deep', '.mainworks')]) {
      const info = await stat(point).catch(() => null);
      assert.ok(info?.isDirectory(), `${point} is made before Docker mounts onto it`);
      assert.equal(info!.uid, process.getuid!(), 'the mount point belongs to the trial\'s own user');
    }
  } finally {
    await rm(install, { recursive: true });
    await rm(scratch, { recursive: true });
  }
});
