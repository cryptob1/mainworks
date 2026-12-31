import { describe, test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { mkdir, utimes } from 'node:fs/promises';
import { join } from 'node:path';
import { randomUUID } from 'node:crypto';
import { allocateSessionCheckout, compactCheckoutKey, removeSessionCheckout, removeUnownedCheckouts, sessionCheckoutName } from '../src/install/worktree-root.js';
import { notSecret } from '../src/model/registry-keys.js';
import { classify } from '../src/master/local-jobs.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// #6003: the batch gate's trial checkout — key `batch-gate` over a merge sha and a session id —
// made the whole directory name entropy-shaped like a random credential, so the registry's secret
// check refused every launch whose PATH or TMPDIR named it, and each Mainworks V3 protected
// scenario ran its accounts twice and hung on tests/quick-exit-cools-account.test.ts. The name
// must stay short and never read as a credential, while keeping the item key readable for
// attribution; legacy and digest-form directories stay removable, and the master's local-job
// attribution must still recognize the gate and an item trial.

const gateSha = '1073e19' + 'f'.repeat(33);
const gateId = '13d0aa55-1234-4567-89ab-cdef01234567';
const legacyName = 'mainworks-trial-batch-gate-1073e19-13d0aa55';

describe('trial checkout naming', { concurrency: true }, () => {
test('unit:trial-checkout-name-compact — the exact failing gate name is replaced by a compact one that is no credential and still a managed session directory', () => {
  const plain = `mainworks-trial-batch-gate-${gateSha.slice(0, 7)}-${gateId.replace(/-/g, '').slice(0, 8)}`;
  assert.equal(plain, legacyName, 'the reported failing name is reproduced exactly');
  assert.equal(notSecret(plain), false, 'the old name reads as a credential to the registry check');

  const name = sessionCheckoutName('trial', 'batch-gate', gateSha, gateId);
  assert.notEqual(name, legacyName);
  // The short sha is dropped — the name is shorter than the failing one — but the readable key
  // stays, joined to the session id by `_` so the name cannot parse as a legacy short-sha name.
  assert.ok(name.length < legacyName.length, `the name is shorter than the failing one: ${name}`);
  assert.equal(notSecret(name), true, 'the short name passes the registry credential check');
  assert.match(name, /^mainworks-trial-[a-z0-9][a-z0-9-]{0,39}_[0-9a-f]{8}$/);
  assert.equal(name, 'mainworks-trial-batch-gate_13d0aa55', 'the gate keeps its readable key');
  // A PATH and a temporary directory that name the checkout are admitted whole.
  assert.equal(notSecret(`/usr/local/bin:/usr/bin:${join('/srv/mainworks/worktrees', name, 'checkout', '.gy', 'tmp')}`), true);
  // An item trial keeps its item key too; a seven-digit item number is not read as a short sha.
  const item = sessionCheckoutName('trial', 'GY-1234567', gateSha, gateId);
  assert.equal(item, 'mainworks-trial-gy-1234567_13d0aa55');
  assert.equal(notSecret(item), true);
  assert.notEqual(item, sessionCheckoutName('trial', 'GY-1234567', gateSha, gateId.replace('13d0aa55', '13d0aa56')));
  // A key with no readable short form (hex-shaped, whose short-key name still reads as a
  // credential) folds into the digest; the digest name is managed and no credential.
  const hexish = sessionCheckoutName('trial', 'a1b2c3d4e5f6', gateSha, gateId);
  assert.match(hexish, /^mainworks-trial-[0-9a-f]{6}-[0-9a-f]{8}$/);
  assert.equal(notSecret(hexish), true);
  // A hex-shaped key whose plain name itself is no credential keeps that plain name.
  assert.equal(sessionCheckoutName('trial', '1073e19', gateSha, gateId), 'mainworks-trial-1073e19-1073e19-13d0aa55');
  assert.match(sessionCheckoutName('trial', 'GY-6064', gateSha, gateId), /^mainworks-trial-gy-6064_[0-9a-f]{8}$/);

  // Identification survives: deterministic in key and session id, distinct per id and per kind,
  // and a short-keyed session keeps its plain, human-readable name — as do proof, review and
  // approval, whose consumers read the key from the name.
  assert.equal(sessionCheckoutName('trial', 'batch-gate', gateSha, gateId), name);
  assert.notEqual(sessionCheckoutName('trial', 'batch-gate', gateSha, randomUUID()), name);
  assert.equal(sessionCheckoutName('proof', 'GY-88', 'a'.repeat(40), '0123abcd-1234-4567-89ab-cdef01234567'), 'mainworks-proof-gy-88-aaaaaaa-0123abcd');
  assert.equal(notSecret(sessionCheckoutName('review', 'GY-89', 'b'.repeat(40), randomUUID())), true);
  assert.match(sessionCheckoutName('approval', 'GY-92', 'c'.repeat(40), randomUUID()), /^mainworks-approval-gy-92-[0-9a-f]{7}-[0-9a-f]{8}$/);
  // The compact key digest is deterministic and distinguishes keys, and is the fallback only for
  // keys with no readable form.
  assert.equal(compactCheckoutKey('trial', 'batch-gate'), compactCheckoutKey('trial', 'batch-gate'));
  assert.notEqual(compactCheckoutKey('trial', 'batch-gate'), compactCheckoutKey('trial', 'GY-91'));
  assert.notEqual(hexish, sessionCheckoutName('trial', 'batch-gate', gateSha, gateId));
  // Every name sessionCheckoutName can return is managed.
  for (const kind of ['proof', 'review', 'approval', 'trial'] as const)
    assert.match(sessionCheckoutName(kind, 'batch-gate', gateSha, gateId), /^mainworks-(proof|review|approval|trial)-[a-z0-9][a-z0-9-]{0,39}-[0-9a-f]{7}-[0-9a-f]{8}$|^mainworks-trial-[a-z0-9][a-z0-9-]{0,39}_[0-9a-f]{8}$|^mainworks-trial-[0-9a-f]{6}-[0-9a-f]{8}$/);
});

test('unit:trial-checkout-name-compact — the gate is attributed as the batch gate and an item trial keeps its item through the short-key name', () => {
  const gateName = sessionCheckoutName('trial', 'batch-gate', gateSha, gateId);
  assert.deepEqual(classify(`/scratch/mainworks/worktrees/${gateName}/checkout`, 'node --test'), { item: null, kind: 'batch gate' });
  const trialName = sessionCheckoutName('trial', 'GY-6064', gateSha, gateId);
  assert.equal(trialName, 'mainworks-trial-gy-6064_13d0aa55', 'the GY-6064 trial keeps its item key');
  assert.deepEqual(classify(`/scratch/mainworks/worktrees/${trialName}/checkout`, 'node --test'), { item: 'GY-6064', kind: 'merge trial' });
  assert.deepEqual(classify('/scratch/mainworks/worktrees/mainworks-trial-gy-1234567_13d0aa55/checkout', 'node --test'), { item: 'GY-1234567', kind: 'merge trial' });
  // A digest-form trial (a key with no readable form): the gate by its digest, another as a merge trial.
  assert.deepEqual(classify(`/scratch/mainworks/worktrees/mainworks-trial-${compactCheckoutKey('trial', 'batch-gate')}-13d0aa55/checkout`, 'node --test'), { item: null, kind: 'batch gate' });
  assert.deepEqual(classify(`/scratch/mainworks/worktrees/mainworks-trial-${compactCheckoutKey('trial', 'GY-6064')}-13d0aa55/checkout`, 'node --test'), { item: null, kind: 'merge trial' });
  // The plain names keep their attribution.
  assert.deepEqual(classify(`/scratch/mainworks/worktrees/${legacyName}/checkout`, 'node --test'), { item: null, kind: 'batch gate' });
  assert.deepEqual(classify('/scratch/mainworks/worktrees/mainworks-review-gy-12-abcdef1-0123abcd/checkout', 'node --test'), { item: 'GY-12', kind: 'review' });
  assert.deepEqual(classify('/scratch/mainworks/worktrees/mainworks-trial-gy-13-abcdef1-0123abcd/checkout', 'node --test'), { item: 'GY-13', kind: 'merge trial' });
  // Nothing else is mistaken for a checkout.
  assert.deepEqual(classify('/home/operator/project', 'node --test').kind, 'other');
});

test('unit:trial-checkout-name-compact — legacy and compact directories are both cleaned up, a live session keeps its own, and removal stays safe', async () => {
  const base = await temporaryDirectory('trial-name-compact');
  const gate = await allocateSessionCheckout(base, 'trial', 'batch-gate', gateSha, gateId);
  assert.match(gate.directory, /mainworks-trial-batch-gate_13d0aa55$/, 'the gate allocates under the short-key name');

  // A directory a session named before the upgrade — the legacy shape — is still a managed
  // session directory: swept once unowned, never refused.
  const legacy = join(base, legacyName);
  await mkdir(legacy, { mode: 0o700 });
  const old = new Date(Date.now() - 2 * 60 * 60_000);
  await utimes(legacy, old, old);
  await utimes(gate.directory, old, old);
  const live = await allocateSessionCheckout(base, 'proof', 'GY-90', gateSha, randomUUID());
  const swept = await removeUnownedCheckouts(base, base, [live.directory], { graceMs: 60 * 60_000, run: async () => '' });
  assert.deepEqual(swept.errors, []);
  assert.ok(swept.removed.includes(legacy), 'the legacy-named directory is swept');
  assert.equal(existsSync(legacy), false);
  assert.equal(existsSync(gate.directory), false, 'the unowned short-key directory is swept too');
  assert.equal(existsSync(live.directory), true, 'a live session keeps its checkout');
  await assert.rejects(removeSessionCheckout(base, base, join(base, 'operator-notes')), /Refusing to remove/, 'only a managed name is ever removed');
  await removeSessionCheckout(base, base, live.directory, async () => '');
  assert.equal(existsSync(live.directory), false);
});
});
