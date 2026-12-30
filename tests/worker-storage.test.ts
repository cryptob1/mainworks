import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync, existsSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { gzipSync } from 'node:zlib';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { layerReceiver, layerSender } from '../src/merge-writer/layer-stream.js';
import { catalogRelease } from '../src/merge-writer/remote-shard-images.js';
import { toolchainTag } from '../src/merge-writer/repository-trial-image.js';

test('unit:worker-storage — same installed content survives checkout moves, different manifests and Go inputs miss', async () => {
  const root = await temporaryDirectory('worker-key');
  const lookup = async (name: string, digest: string) => {
    const tree = join(root, name, 'tree');
    mkdirSync(tree, { recursive: true });
    writeFileSync(join(tree, 'REVISION'), 'a'.repeat(40));
    writeFileSync(join(tree, '../worker.json'), JSON.stringify({revision:'a'.repeat(40), digest, manifest_sha256:'d'.repeat(64)}));
    return catalogRelease(tree, async () => assert.fail('no git'));
  };
  const first = await lookup('one', 'b'.repeat(64));
  assert.equal(first, await lookup('two', 'b'.repeat(64)));
  assert.notEqual(first, await lookup('three', 'c'.repeat(64)));
  const key = (sum: string) => toolchainTag('sha256:' + '1'.repeat(64),
    '100644 blob x\tv3/go.mod\n100644 blob ' + sum + '\tv3/go.sum', readFileSync('mainworks.trial.Dockerfile','utf8'));
  assert.notEqual(key('a'),key('b'));
});

test('integration:worker-storage — OCI repeat omits cached bytes, restores exact payload and rejects corruption', async () => {
  const root = await temporaryDirectory('worker-layers');
  const data = randomBytes(1100000), hash = createHash('sha256').update(data).digest('hex');
  const path = 'blobs/sha256/' + hash;
  mkdirSync(join(root, 'blobs/sha256'), {recursive:true});
  writeFileSync(join(root, path), data);
  const opts = {cwd:root, maxBuffer:4000000};
  const tar = execFileSync('tar',['-cf','-',path], opts);
  const send = (known: string[]) => execFileSync('python3',['-I','-c',layerSender,...known],{...opts,input:tar});
  const receive = (payload: Buffer) => execFileSync('python3',['-I','-c',`
import os, sys, hashlib, contextlib, tempfile, shutil, fcntl, re
home = os.getcwd()
${layerReceiver}
cached_layers()
receive_layers(sys.stdin.buffer, sys.stdout.buffer, 0)
`],{...opts,input:gzipSync(payload),stdio:['pipe','pipe','pipe']});
  const cold = send([]), warm = send([hash]);
  assert.ok(warm.length < cold.length / 50);
  const baseline = receive(cold);
  assert.deepEqual(receive(warm), baseline);
  for (const payload of [cold,warm]) {
    assert.deepEqual(execFileSync('tar',['-xOf','-',path],{...opts,input:receive(payload)}),data);
  }
  const cached = join(root,'.mainworks/layer-cache',hash);
  writeFileSync(cached,'corrupt');
  assert.throws(()=>receive(warm), /wrong layer digest/);
  assert.ok(!existsSync(cached));
});

test('integration:worker-storage — admission reclaims abandoned scratch and refuses a disk below reserve', async () => {
  const root = await temporaryDirectory('worker-scratch');
  const script = resolve('v3/scripts/worker-scratch');
  execFileSync('bash',['-ec',`
source "$1"
mkdir job.99999999.abcdefgh job.99999998.abcdefgh job.99999997.abcdefgh job.$$.abcdefgh unrelated
for d in job.99999999.abcdefgh job.99999998.abcdefgh job.$$.abcdefgh; do printf 'mainworks-worker-scratch %s' "$d" > "$d.owner"; done
exec 9<job.99999998.abcdefgh
flock 9
df(){ echo 'dummy 0 0 19000000 0% /'; }
worker_scratch "$PWD" && exit 1 || [[ $? == 76 ]]
test ! -e job.99999999.abcdefgh && test ! -e job.99999999.abcdefgh.owner
test -d job.99999998.abcdefgh && test -d job.$$.abcdefgh && test -d unrelated
test -d job.99999997.abcdefgh && test -e job.99999998.abcdefgh.owner
df(){ echo 'dummy 0 0 40000000 0% /'; }
worker_scratch "$PWD"
test -d "$work"
`,'scratch',script],{cwd:root});
});

test('integration:worker-storage — negotiated cleanup keeps active, shared, recent and unowned images', async () => {
  const { hostShimScript } = await import('../src/host-shim-script.js');
  const { warmTransfer } = await import('../src/merge-writer/layer-stream.js');
  const { utimesSync } = await import('node:fs');
  const root = await temporaryDirectory('worker-shim');
  const home = join(root, '.mainworks'), owned = join(home,'images');
  const shared = join(home,'installs','other','.mainworks','images');
  for (const dir of [owned, shared]) mkdirSync(dir,{recursive:true});
  const tags = Array.from({length:14}, (_,i) => 'mainworks-warm:' + String(i).padStart(12,'0') + '-none-aaaaaaaaaaaa');
  for (const [i,tag] of tags.entries()) {
    if (i === 12) continue;
    const path = join(owned,tag.replace(':','_'));
    writeFileSync(path,'');
    if (i !== 11) utimesSync(path,1,1);
    if (i === 10) writeFileSync(join(shared,tag.replace(':','_')),'');
  }
  writeFileSync(join(root,'shim'),hostShimScript);
  writeFileSync(join(root,'docker'),`#!/bin/sh
case "$1" in
  images) printf '%s\\n' ${tags.join(' ')} ;;
  ps) echo ${tags[9]} ;;
  image) if [ "$2" = rm ]; then echo "$3" >> removed; elif [ "$3" = "--format" ]; then exit 1;fi ;;
  *) exit 1 ;;
esac
`,{mode:0o700});
  const ask = async (command: string) => execFileSync('sh',['shim'], {cwd:root, encoding:'utf8',env:{
    PATH:root+':/usr/bin:/bin',HOME:root,SSH_ORIGINAL_COMMAND:command,MAINWORKS_HOST_FLOOR_GB:'0',
  }});
  const id = async () => 'sha256:' + 'e'.repeat(64);
  const old = await warmTransfer(tags[13],['receive-image:4'],ask,id);
  assert.equal(old.verb,'receive-image '+tags[13]);
  assert.ok(!existsSync(join(root,'removed')));
  const plan = await warmTransfer(tags[13],['receive-image:5'],ask,id);
  assert.equal(plan.verb,'receive-image '+tags[13]+' layers '+await id());
  assert.equal(readFileSync(join(root,'removed'),'utf8').trim(),tags[8]);
  // No upload on a cache hit. The next prepare still expires unused blobs.
  const blob = join(home, 'layer-cache', 'b'.repeat(64));
  writeFileSync(blob, 'old');
  utimesSync(blob, 1, 1);
  const { gitRepo } = await import('./helpers/git-repo.js');
  const repo = await gitRepo({ files: { README: 'fixture' } });
  execFileSync('git', ['clone', '-q', '--bare', repo.root, join(home, 'mirrors', 'repo.git')]);
  assert.match(await ask('prepare-run repo ' + repo.head + ' ' + tags[13]), /^run trial-/);
  assert.ok(!existsSync(blob));
  assert.equal(readFileSync(join(root, 'removed'), 'utf8').trim(), tags[8]);
});
