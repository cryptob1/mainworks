# Resume a Builder in the local pilot

If an account runs out of credits, the trusted Builder wrapper should exit 75. A manual run stops. The loop retries after a delay and parks the item at three consecutive infrastructure failures. Restore capacity or select another approved account in the external wrapper, keep the project configuration unchanged and use `mw step ID` to resume a parked item. Mainworks rejects configuration changes while work is unfinished. Account selection and budget authority remain external.

The next Builder sees `MW_RESUMED=1`, the same title, criteria, original repair reason, previous submission when applicable, and a fresh detached checkout of the original base with recovered edits. Inspect `git status` and `git diff`, finish the work, run checks and commit. A wrapper that normally copies starter files should skip that step on resume. Edits from local commits, staged files and working files return as **unstaged changes**. Local commit history and staging choices are discarded. The Test Runner still integrates against current main and all subsequent checks still apply.

## What survives

1. Before launching the Builder the Coordinator writes a private marker next to the bare repository in `<repo>.mw-recovery/<work-id>/checkpoint.json`. The checkout is a sibling of the marker. Keep the parent directory writable and private. The ledger supplies the brief on every assignment. The marker binds the edits to the title, criteria and previous submission.
2. After a timeout, Builder crash or unsuccessful exit, the Coordinator compares the working files against the original base using a separate Git index. It atomically replaces the marker with the edits before removing the interrupted tree. A failed save leaves the active checkout available. The pilot limits saved edits to 32 MiB. If exceeded, move large generated files out of the active tree before retrying.
3. If the Coordinator itself dies, wait for the assignment lease to expire. Check that any detached child processes have stopped. The next claim on the same host recovers the marked tree before replacing it. This covers process loss on an intact filesystem. Disk loss, incomplete writes inside an edited file and background processes continuing to modify files remain risks.
4. After a successful submission the Coordinator waits for the ledger to accept the handoff before deleting the work item's recovery directory. A later rejection begins a fresh repair with the submitted commit available in `$HOME/previous`.

## Boundaries

Recovery carries regular file contents, executable bits and deletions. It skips ignored untracked files, symlinks, Git metadata, hooks, local config, the temporary home, common credential paths and recognized key or token patterns. Some legitimate files matching these filters may need recreation. Never place secrets in the checkout, brief or command output. Pattern matching cannot identify arbitrary credentials or sanitize code intentionally committed for submission. This feature is for trusted single-host projects. It does not provide isolation, cross-machine transfer or backup.
