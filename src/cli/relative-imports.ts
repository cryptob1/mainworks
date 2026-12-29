import { posix } from 'node:path';

/** Check committed paths, never worktree files that might be untracked or differ from head. */
export async function checkRelativeImports(git: (args: string[]) => Promise<string>, head: string, base: string | null): Promise<void> {
  const changed = await git(base
    ? ['diff', '--name-only', '--diff-filter=AM', '--no-renames', '-z', `${base}...${head}`]
    : ['diff-tree', '--no-commit-id', '--name-only', '--diff-filter=AM', '--no-renames', '-r', '--root', '-z', head]);
  const files = changed.split('\0').filter(file => /\.[cm]?[jt]sx?$/.test(file));
  if (!files.length) return;
  const paths = new Set((await git(['ls-tree', '-r', '-z', head])).split('\0').flatMap(entry => {
    const match = /^\d+ blob [a-f0-9]+\t(.*)$/s.exec(entry);
    return match ? [match[1]!] : [];
  }));
  const { preProcessFile } = await import('typescript');
  for (const file of files) {
    const source = await git(['show', `${head}:${file}`]);
    let location = file;
    let dependencies = paths;
    // The pinned setup copies this validator into the root of its Git archive.
    if (file === 'v3/demo/math/validate.mts' &&
        (await git(['rev-parse', head + ':v3/demo/math/setup.py'])).trim() === '181f9a4ae99e98618fe17910a832cb97ba704bdc') {
      location = 'validate.mts';
      const archive = await git(['ls-tree', '-r', '-z', '--name-only', '20ce030b2a83d37d86d2f841aea171d3a2a63ab4', '--', 'benchmarks/hard-math']);
      dependencies = new Set(archive.split('\0').filter(path => paths.has(path)));
    }
    for (const imported of preProcessFile(source, true, true).importedFiles) {
      if (!/^\.{1,2}\//.test(imported.fileName)) continue;
      if (resolveRelativeImport(location, imported.fileName, dependencies) === null) {
        const line = source.slice(0, imported.pos).split('\n').length;
        throw new Error(`${file}:${line}: relative import '${imported.fileName}' does not resolve to a file in the head; add the missing file or fix the import before complete`);
      }
    }
  }
}

/** The committed file a relative import names, as TypeScript and bundlers resolve it, or null when none of `paths` is that file. */
export function resolveRelativeImport(file: string, specifier: string, paths: ReadonlySet<string>): string | null {
  const target = posix.join(posix.dirname(file), specifier.split(/[?#]/)[0]!);
  // Source imports name the emitted JavaScript; extensionless bundler imports (including dotted names like user.route) also work.
  const candidates = [target];
  if (/\.jsx?$/.test(target)) candidates.push(target.replace(/\.jsx?$/, '.ts'), target.replace(/\.jsx?$/, '.tsx'), target.replace(/\.jsx?$/, '.d.ts'));
  if (/\.[mc]js$/.test(target)) candidates.push(target.replace(/js$/, 'ts'), target.replace(/\.([mc])js$/, '.d.$1ts'));
  for (const extension of ['.ts', '.tsx', '.js', '.jsx', '.mts', '.cts', '.mjs', '.cjs', '.json']) {
    candidates.push(`${target}${extension}`, `${target}/index${extension}`);
  }
  return candidates.find(candidate => paths.has(candidate)) ?? null;
}
