# Apply model patches in a trusted launcher

Local launchers apply each model's patch with `git apply --recount`. That
fails on valid multi-file unified diffs without `diff --git` separators: git
cannot find the file boundaries, so the first file is reported as not
applying even though `git apply --check` accepts the same bytes without
`--recount`. A blank line between file sections fails the same way: with
`--recount`, git recounts the blank into the preceding hunk. `apply-model-patch`
is the shared, tested replacement for that one call. It changes nothing about
the launcher's checks and adds none of its own: path restrictions, isolation,
review, cost and proof checks all stay where they are. One observable detail
differs from calling `git apply` directly: any whitespace warnings git prints
while applying are captured, and a refusal is reported as a single
`apply-model-patch:` message instead of git's raw stderr.

[apply-model-patch](../scripts/apply-model-patch) builds candidates in order
and checks each with `git apply --check` before applying anything:

1. the original patch bytes, unchanged, with the launcher's options;
2. the same original bytes again without `--recount` — only for multi-file
   patches with timestamped section headers, where `--recount` itself is
   what breaks the valid patch (the bytes are never rewritten);
3. the same patch with `diff --git a/... b/...` boundaries, canonical
   `a/`/`b/` names and `new file mode`/`deleted file mode` lines inserted —
   only when the patch has no Git headers of its own and every path, hunk
   header and section layout parses cleanly;
4. the original bytes with blank lines between file sections removed — only
   when the layout parses cleanly and there are such blanks to remove.

The first candidate whose check passes is applied byte for byte with the same
options that passed the check. `git apply` is atomic, so a bad hunk anywhere
leaves the whole tree untouched; `--reject`, `--include` and `--exclude` are
never added.

A hunk body line such as `--- a/fake`, which is just a removed line starting
with `-- `, never opens a section and is never mistaken for a path: hunks are
consumed by their declared counts, a trailing `\ No newline at end of file`
marker is part of the hunk, and the path gate uses the same count-aware
section parser. A blank context line inside a hunk (trailing space stripped
in transit) is hunk content and is kept.

The helper refuses to run unless the target resolves to a real directory
inside a git working tree, is the top of that working tree (git apply from a
subdirectory silently ignores out-of-scope files and exits 0), and is never
a bare repository or a `.git` directory. It also refuses patches whose paths
are absolute, escape the target with `..`, or touch anything under `.git/` —
this covers every path a patch can name: the `---`/`+++` headers, the
`diff --git a/... b/...` boundaries, and the `rename from`/`rename to` and
`copy from`/`copy to` extended headers, whether they appear inside a file
section or in the preamble before the first `---`/`+++` pair. Nothing runs
before those checks pass.

## Use

From the launcher, replace the existing `git apply --recount "$patch"` call
with a single helper invocation and keep the launcher's own contract:

```sh
# was: git -C "$worktree" apply --recount "$patch" || die "patch rejected"
stderr=$(apply-model-patch --target "$worktree" --recount --patch "$patch" 2>&1 >/dev/null)
status=$?
if [ "$status" -ne 0 ]; then
    printf '%s\n' "$stderr" >&2
    exit "$status"
fi
```

The status is captured **before** anything prints, so a refusal always
propagates: exit status 0 means the patch applied exactly, with nothing on
stderr. Anything else is a refusal — the helper exits non-zero and writes an
`apply-model-patch:` message to stderr. Pass that message straight to the
model (the snippet re-prints it on stderr) and report the failure as before,
without retrying a partial apply. Note about `set -e`: under `set -e` the
snippet is never reached — the failed assignment aborts the script with the
helper's exit status, the captured message is lost, and nothing is printed
on the shell's behalf. If the launcher runs under `set -e`, either call the
helper in a plain `if` (which disables `errexit` for the test) or append an
`|| { ... }` block that prints the message before exiting (which keeps
errexit satisfied because the compound command succeeds); the snippet's
assignment itself is not errexit-protected, so leave it as it is only when
you handle the status as shown;
do not rely on the shell to surface the refusal message.

That call site is itself under test, including the shell example above:
`test_launcher_style_call_site` in `tests/apply-model-patch.py` invokes the
helper the way a launcher does and asserts both the success contract
(exit 0, empty stderr) and the refusal contract (non-zero exit, stderr
prefixed `apply-model-patch:`, tree untouched), and
`test_doc_use_snippet_shell_exit_status` runs the documented shell snippet
against a refused patch and a valid patch, asserting non-zero exit with the
stderr passed through on refusal and exit 0 with no output on success.

## Test

```sh
python3 tests/apply-model-patch.py
```

The checks use disposable git fixtures only: the two-file headerless patch
both with and without `--recount`, blank separators (0, 1 and 2) between
headerless and Git-headered files, the same patch with missing trailing
newlines, a real blank context line inside a hunk, a Git-headered patch,
a mismatched second file leaving the first untouched (with and without a
blank separator), headerless creation and deletion, hunk content that
resembles headers — including removed `-- ../x` and added `++ .git/...`
lines — beside existing Git metadata, a headerless section whose `---` and
`+++` names differ (never rewritten into an accidental rename), and epoch-
timestamp creation/deletion markers on `---`/`+++` — a tab-separated stamp
denoting exactly 1970-01-01 00:00:00 UTC, git's rule, including offsets like
`-0800` with nanoseconds (mapped to
`new file mode`/`deleted file mode`, never rewritten into a modification
that empties a deleted file; ambiguous both-side epochs are refused, and any
other timestamped header is left unnormalised so the original bytes stay
the first candidate; when such a timestamped header appears in a multi-file
patch, the original bytes are also retried without `--recount` as a second
candidate, because recount itself is what breaks the valid patch there —
the bytes are never rewritten or the timestamps stripped), path
restrictions including
`rename`/`copy` extended headers that name `.git/` or escaping paths (both
inside sections and in a headerless Git preamble before a normal section),
valid `rename`/`copy` extended headers that apply, target gates (including
a subdirectory target), the candidate order (original bytes first, never
boundary-normalising a patch that already has Git headers), the exact
normalisation, the launcher-style call site, the doc's Use shell snippet and
the doc's rollout/rollback consistency.

## Roll out

Scope: the OpenSDR subscriptions launcher used for Builder and Review.
Native Pi takes a different code path and is out of scope for this helper —
do not edit it as part of this rollout.

1. **Confirm the current launcher first.** The last observed hash is
   SHA256 `fa31f80a8215ebdcabe2cbb7685cebc7e2762d61b91f17eca19bfdc2839ab5ba`
   (read-only inspection, 2026-12-20), but that observation is not operator
   confirmation and the deployed copy may have changed since. The install
   path is installation-specific, so find the launcher copies on the host
   rather than assuming a fixed location:

   ```sh
   sha256sum /path/to/subscriptions/launcher   # discover the real path first
   ```

   Compare against the value above **and** against the operator's own
   last-approved record. Do not roll out while any copy differs from
   either the observed hash or that record: reconcile the surprise first.

2. Run `python3 tests/apply-model-patch.py` in a checkout of this release.
3. Install the helper next to the launcher, outside every checkout, for
   example `/srv/example/bin/apply-model-patch`, owned by root and not
   writable by the service user.
4. **Record the rollback artifacts before editing anything.** For each
   launcher copy, save its pre-rollout content and append its hash to the
   shared before-hash file (the first `>>` creates it):

   ```sh
   cp -p /path/to/subscriptions/launcher \
         /path/to/subscriptions/launcher.pre-apply-model-patch
   sha256sum /path/to/subscriptions/launcher >> launcher-before.sha256
   ```

   (repeat per launcher copy — every copy's hash lands in the same
   `launcher-before.sha256`; keep `launcher.pre-apply-model-patch` next to
   the launcher, outside every checkout, and `launcher-before.sha256` in a
   directory you control). These are the only rollback artifacts; do not
   proceed until both exist for every copy.
5. Recheck step 1's list, then edit the launcher copies to call the helper
   instead of `git apply --recount`. Keep the worktree, patch file and all
   other checks exactly as they were. Record the new hashes as
   `launcher-after.sha256`.
6. Exercise one disposable fixture patch per installation through the
   launcher before the next real work item runs.

## Roll back

For each launcher copy, restore the saved pre-rollout content and confirm
it byte for byte against the before-hash file, which holds one line per
copy:

```sh
cp -p /path/to/subscriptions/launcher.pre-apply-model-patch \
      /path/to/subscriptions/launcher
sha256sum -c launcher-before.sha256
```

Then remove the helper once no unit starts a launcher that calls it. The
helper holds no state, keeps no files and touches no database, so the revert
is exactly the launcher edit in reverse. A patch that applied through the
helper needs no undo: it is an ordinary commit in the worktree like any
other applied patch.
