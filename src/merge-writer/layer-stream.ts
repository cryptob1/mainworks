import { shellQuote } from '../shell-quote.js';

export async function warmTransfer(tag: string, verbs: readonly string[] | undefined,
  query: (command: string) => Promise<string>, inspect: () => Promise<string>) {
  const source = 'docker save ' + shellQuote(tag), verb = 'receive-image ' + tag;
  if (!verbs?.includes('receive-image:5') || !tag.startsWith('mainworks-warm:')) return { source, verb };
  const inventory = (await query(verb + ' layers')).trim().split('\n').at(-1)!;
  if (!/^layers(?: [0-9a-f]{64}){0,256}$/.test(inventory)) throw new Error('invalid layer inventory');
  const id = await inspect();
  if (!/^sha256:[0-9a-f]{64}$/.test(id)) throw new Error('invalid local image ID');
  return {
    source: `${source} | python3 -I -c ${shellQuote(layerSender)}${inventory.slice(6)}`,
    verb: `${verb} layers ${id}`,
  };
}

// Docker save uses OCI digest paths. Only omit exact blobs the receiver
// advertised. Legacy archives and uncached blobs pass through unchanged.
export const layerSender = String.raw`
import sys, tarfile
known = set(sys.argv[1:])
with tarfile.open(fileobj=sys.stdin.buffer, mode='r|') as source, tarfile.open(fileobj=sys.stdout.buffer, mode='w|') as out:
    for member in source:
        digest = member.name.removeprefix('blobs/sha256/')
        if member.isfile() and member.name.startswith('blobs/sha256/') and digest in known:
            member.name = 'mw-ref/' + digest
            member.pax_headers.pop('path', None)
            member.pax_headers.pop('size', None)
            member.size = 0
            out.addfile(member)
        else:
            out.addfile(member, source.extractfile(member) if member.isfile() else None)
    # Drain any trailing tar padding so docker save can finish normally.
    while sys.stdin.buffer.read(65536): pass
`;

// Per-install cache, never shared across SSH principals. Use a temporary file
// plus rename so an interrupted transfer cannot advertise a partial layer.
export const layerReceiver = String.raw`
import gzip, tarfile
layer_dir = os.path.join(home, '.mainworks', 'layer-cache')
layer_budget = 3 * 1024**3
def cached_layers():
    os.makedirs(layer_dir, mode=0o700, exist_ok=True)
    return {e.name: e.stat() for e in os.scandir(layer_dir)
            if re.fullmatch('[0-9a-f]{64}', e.name) and e.is_file(follow_symlinks=False)}

def inventory(floor, sweep=False):
    import time
    os.makedirs(layer_dir, mode=0o700, exist_ok=True)
    with open(os.path.join(layer_dir, 'lock'), 'a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | (fcntl.LOCK_NB if sweep else 0))
        for path in glob.glob(os.path.join(layer_dir, 'tmp*')):
            if os.path.isfile(path): os.unlink(path)
        layers = cached_layers()
        for digest, info in sorted(layers.items(), key=lambda item: item[1].st_mtime):
            if time.time() - info.st_mtime < 86400 and shutil.disk_usage(layer_dir).free >= floor + layer_budget: break
            os.unlink(os.path.join(layer_dir, digest))
            del layers[digest]
        if not sweep and shutil.disk_usage(layer_dir).free < floor: sys.exit('worker disk below reserve')
        return sorted(layers)[:256]

def verified_layer(f, digest):
    f.seek(0)
    h = hashlib.sha256()
    for chunk in iter(lambda: f.read(1024*1024), b''): h.update(chunk)
    if h.hexdigest() != digest:
        raise ValueError('wrong layer digest')
    f.seek(0)

def receive_layers(raw, dest, floor):
    with open(os.path.join(layer_dir, 'lock'), 'a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        cached = cached_layers()
        used = sum(s.st_size for s in cached.values())
        with gzip.GzipFile(fileobj=raw) as stream, tarfile.open(fileobj=stream, mode='r|') as source, tarfile.open(fileobj=dest, mode='w|') as out:
            for member in source:
                ref = re.fullmatch('mw-ref/([0-9a-f]{64})', member.name)
                blob = re.fullmatch('blobs/sha256/([0-9a-f]{64})', member.name)
                if ref:
                    digest = ref[1]
                    path = os.path.join(layer_dir, digest)
                    with open(path, 'rb') as f:
                        try: verified_layer(f, digest)
                        except ValueError:
                            os.unlink(path)
                            raise
                        member.name = 'blobs/sha256/' + digest
                        member.pax_headers.pop('path', None)
                        member.size = os.fstat(f.fileno()).st_size
                        out.addfile(member, f)
                        os.utime(path, None)
                    continue
                data = source.extractfile(member) if member.isfile() else None
                if blob and data and 1024**2 <= member.size <= layer_budget and blob[1] not in cached and used + member.size <= layer_budget and shutil.disk_usage(layer_dir).free > floor + member.size:
                    with tempfile.NamedTemporaryFile(dir=layer_dir, delete=False) as f:
                        try:
                            shutil.copyfileobj(data, f)
                            verified_layer(f, blob[1])
                            out.addfile(member, f)
                            os.replace(f.name, os.path.join(layer_dir, blob[1]))
                            used += member.size
                        finally:
                            with contextlib.suppress(FileNotFoundError): os.unlink(f.name)
                else: out.addfile(member, data)
            while stream.read(65536): pass
`;
