// Concern: `mainworks branches` — preview, or apply, the retirement of delivered factory task branches (src/master/branch-retire.ts).
import { defineCommands } from './registry.js';

export const branchCommands = defineCommands([
  {
    name: 'branches',
    help: [
      '  branches [--remote NAME] [--apply]',
      '                                Preview the delivered task branches (mainworks/gy-N-E) safe to',
      '                                retire here, or on remote NAME alone; --apply deletes them at',
      '                                their expected ids after writing a manifest that restores them',
    ],
    async run(context) {
      const words = [context.id, ...context.args].filter((word): word is string => typeof word === 'string');
      const at = words.indexOf('--remote'), remote = at >= 0 ? words[at + 1] : null, apply = words.includes('--apply');
      const extra = words.filter((word, index) => word !== '--apply' && !(at >= 0 && (index === at || index === at + 1)));
      if ((at >= 0 && (!remote || remote.startsWith('-'))) || extra.length) throw new Error('Use branches [--remote NAME] [--apply]');
      const [{ retireMergedBranches, recordsFrom }, { runChild }, { branchRetireRemote }] = await Promise.all([import('../master/branch-retire.js'), import('../child-runner.js'), import('../daemon/cycle-merge-writer.js')]);
      const status = await context.api('status');
      const now = Date.parse(status?.now ?? '') || Date.now();
      const root = context.repositoryRoot();
      context.print(await retireMergedBranches({
        root, run: runChild, scope: remote ? 'remote' : 'local', remote, apply, baseBranch: String(status?.baseBranch ?? 'main'),
        remoteBranches: branchRetireRemote(root, runChild),
        records: recordsFrom(key => context.api(`work/${encodeURIComponent(key)}`), () => now),
      }));
    },
  },
]);
