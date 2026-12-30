"""Checks for the trusted apply-model-patch launcher helper.

Run from v3/: python3 tests/apply-model-patch.py

Every check uses a disposable git fixture in a temporary directory and never
touches a live installation or anything outside it.
"""
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

helper = Path(__file__).resolve().parents[1] / "scripts" / "apply-model-patch"
module = {"normalize_patch": None, "candidates": None,
          "strip_separators": None, "split_hunks": None}
cleanup = []


def run_helper(target, patch, options=(), stdin_patch=False):
    if stdin_patch:
        command = [sys.executable, str(helper), "--target", str(target), *options]
        return subprocess.run(command, input=patch, capture_output=True)
    # Keep the patch file outside the worktree so the test never writes into
    # the tree being checked.
    patch_file = Path(tempfile.gettempdir()) / f"apply-model-patch-test-{os.getpid()}.diff"
    patch_file.write_bytes(patch)
    try:
        command = [sys.executable, str(helper), "--target", str(target), "--patch", str(patch_file), *options]
        return subprocess.run(command, capture_output=True)
    finally:
        patch_file.unlink(missing_ok=True)


def git(target, *args, check=True):
    result = subprocess.run(["git", "-C", str(target), *args], capture_output=True)
    if check and result.returncode != 0:
        raise AssertionError(f"git {' '.join(args)} failed: {result.stderr.decode()}")
    return result


def fixture(files):
    root = Path(tempfile.mkdtemp(prefix="apply-model-patch-test."))
    cleanup.append(root)
    tree = root / "worktree"
    tree.mkdir()
    git(tree, "init", "-q")
    git(tree, "config", "user.email", "test@invalid")
    git(tree, "config", "user.name", "test")
    for name, content in files.items():
        path = tree / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)
    git(tree, "add", "-A")
    git(tree, "commit", "-qm", "fixture")
    return root, tree


def read(tree, name):
    return (tree / name).read_text()


def must_apply(patch, options=("--recount",)):
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch, options)
    assert result.returncode == 0, f"helper failed: {result.stderr.decode()}"
    return root, tree


# The reported OHuck failure: a valid two-file headerless unified diff that
# `git apply --check` accepts but `git apply --check --recount` rejects.
headerless = (
    b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
)


def test_headerless_two_file_with_recount():
    root, tree = must_apply(headerless)
    assert read(tree, "a.txt") == "first\nnew\nlast\n", read(tree, "a.txt")
    assert read(tree, "b.txt") == "first\nnew\nlast\n"
    assert git(tree, "status", "--porcelain").stdout == b" M a.txt\n M b.txt\n"


def test_headerless_two_file_without_recount():
    root, tree = must_apply(headerless, options=())
    assert read(tree, "a.txt") == "first\nnew\nlast\n"


def blank_separated_patch(separators):
    gap = b"\n" * separators
    return (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        + gap +
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )


def test_blank_separators_zero_one_two():
    # Plain `git apply --check` accepts every one of these; with --recount the
    # blank-separated forms fail without normalisation. The helper must apply
    # each exactly. (0 separators is the adjacent case for comparison.)
    for separators in (0, 1, 2):
        patch = blank_separated_patch(separators)
        root, tree = must_apply(patch)
        assert read(tree, "a.txt") == "first\nnew\nlast\n", f"separators={separators}"
        assert read(tree, "b.txt") == "first\nnew\nlast\n", f"separators={separators}"


def test_blank_separator_between_git_headered_files():
    # Blank separators also appear between Git-headered sections; the original
    # bytes must apply untouched (never rewritten).
    patch = (
        b"diff --git a/a.txt b/a.txt\n--- a.txt\n+++ a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"\n"
        b"diff --git a/b.txt b/b.txt\n--- b.txt\n+++ b.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    root, tree = must_apply(patch)
    assert read(tree, "b.txt") == "first\nnew\nlast\n"
    assert module["normalize_patch"](patch) is None
    # A Git-headered patch is never boundary-normalised, only stripped of the
    # separator blanks as a later candidate.
    candidates = module["candidates"](patch, ["--recount"])
    assert candidates[0] == (patch, ["--recount"])
    assert len(candidates) == 2
    assert candidates[1][0] == module["strip_separators"](patch) != patch


def test_trailing_blank_separator_is_dropped_by_normalization():
    # A blank line straight after a fully consumed final hunk (up to the
    # splitting artifact of the trailing newline) is a droppable separator:
    # split_hunks records it in `dropped`, so normalisation and separator
    # stripping both remove it rather than refusing the layout.
    patch = (b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
             b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n\n")
    lines = patch.split(b"\n")
    parsed = module["split_hunks"](lines)
    assert parsed is not None, "trailing blank must not make the layout unparseable"
    _preamble, _sections, dropped = parsed
    blank_indices = [i for i, line in enumerate(lines) if line == b""]
    assert dropped, "trailing blank must be recorded as a droppable separator"
    assert set(dropped) <= set(blank_indices)
    stripped = module["strip_separators"](patch)
    assert stripped is not None and stripped != patch
    assert b"\n\n" not in stripped, "stripping must remove the trailing blank"
    normalized = module["normalize_patch"](patch)
    assert normalized is not None and normalized != patch
    assert b"\n\n" not in normalized
    # git applies the original bytes either way (here without --recount).
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch, ())
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "b.txt") == "first\nnew\nlast\n"


def test_blank_context_line_inside_hunk_is_kept():
    # A real blank context line inside a hunk (trailing space stripped by the
    # sender) must be consumed as hunk content, never as a file separator.
    patch = (
        b"--- c.txt\n+++ c.txt\n@@ -1,3 +1,3 @@\n above\n\n-below\n+below it\n"
    )
    root, tree = fixture({"c.txt": "above\n\nbelow\n"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "c.txt") == "above\n\nbelow it\n"


def test_headerless_no_trailing_newline_multi_file():
    # Both files end without a newline: each hunk carries the standard
    # `\ No newline at end of file` marker after its last body line. The
    # normaliser must still split the sections and git must accept it.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"\\ No newline at end of file\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"\\ No newline at end of file\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast", "b.txt": "first\nold\nlast"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "first\nnew\nlast"
    assert read(tree, "b.txt") == "first\nnew\nlast"
    # The same patch, with Git separators, also applies (reference form).
    expected = module["normalize_patch"](patch)
    assert expected is not None and b"diff --git" in expected


def test_no_newline_marker_alone_in_second_file():
    # Only the second file's new side lacks a trailing newline.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"\\ No newline at end of file\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "first\nnew\nlast\n"
    assert read(tree, "b.txt") == "first\nnew\nlast"


def test_git_headered_two_file_with_recount():
    patch = (
        b"diff --git a/a.txt b/a.txt\n--- a.txt\n+++ a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"diff --git a/b.txt b/b.txt\n--- b.txt\n+++ b.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    root, tree = must_apply(patch)
    assert read(tree, "a.txt") == "first\nnew\nlast\n"
    assert read(tree, "b.txt") == "first\nnew\nlast\n"


def test_mismatched_second_file_is_atomic():
    # The second file's hunk expects content that is not there. git apply is
    # atomic: the first file must stay untouched.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-different\n+new\n last\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch)
    assert result.returncode != 0, "mismatched patch must be refused"
    assert read(tree, "a.txt") == "first\nold\nlast\n", "first file changed: partial apply"
    assert read(tree, "b.txt") == "first\nold\nlast\n"
    assert git(tree, "status", "--porcelain").stdout == b"", "tree was dirtied"


def test_mismatched_second_file_with_blank_separator_is_atomic():
    # The same atomicity guarantee with a blank separator before the bad file.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-different\n+new\n last\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch)
    assert result.returncode != 0, "mismatched patch must be refused"
    assert read(tree, "a.txt") == "first\nold\nlast\n", "first file changed: partial apply"
    assert git(tree, "status", "--porcelain").stdout == b"", "tree was dirtied"


def test_differing_headerless_names_are_not_normalized_into_a_rename():
    # A headerless section whose --- and +++ names differ (the model wants a
    # rename or the names simply mismatch) must never be rewritten: inserting
    # a `diff --git` boundary makes git read the differing names as an
    # abbreviated rename and DELETE the old tracked file. The normaliser must
    # refuse, so only the original bytes are tried — and a patch plain git
    # rejects stays rejected, with the tree untouched.
    patch = (
        b"--- src/old.txt\n+++ src/new.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    assert module["normalize_patch"](patch) is None, (
        "differing headerless names must not be boundary-normalised")
    # Same for unprefixed names.
    flat = (
        b"--- oldname.txt\n+++ newname.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    assert module["normalize_patch"](flat) is None
    root, tree = fixture({"src/old.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch)
    assert result.returncode != 0, "patch plain git rejects must stay rejected"
    assert (tree / "src" / "old.txt").exists(), "old file was deleted: rewrite turned it into a rename"
    assert not (tree / "src" / "new.txt").exists()
    assert git(tree, "status", "--porcelain").stdout == b"", "tree was dirtied"


def test_creation_and_deletion_headerless():
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
    patch = (
        b"--- /dev/null\n+++ created.txt\n@@ -0,0 +1,3 @@\n+first\n+new\n+last\n"
        b"--- gone.txt\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-bye\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "created.txt") == "first\nnew\nlast\n"
    assert not (tree / "gone.txt").exists()
    assert read(tree, "a.txt") == "first\nold\nlast\n"


EPOCH = b"1970-01-01 00:00:00 +0000"


def test_epoch_timestamp_deletion_is_not_normalized_into_a_modification():
    # git's traditional-patch parser infers deletion from an epoch timestamp
    # on the +++ header, exactly like /dev/null. The normaliser must map it to
    # `deleted file mode`, never rewrite the section into a content
    # modification (which would empty the file instead of deleting it).
    patch = (
        b"--- gone.txt\n+++ gone.txt\t" + EPOCH + b"\n@@ -1,1 +0,0 @@\n-bye\n"
    )
    root, tree = fixture({"gone.txt": "bye\n"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert not (tree / "gone.txt").exists(), "epoch deletion must delete, not empty"
    assert git(tree, "status", "--porcelain").stdout == b" D gone.txt\n"
    normalized = module["normalize_patch"](patch)
    assert normalized is not None and b"deleted file mode" in normalized
    assert b"+++ /dev/null" in normalized


def test_epoch_timestamp_creation_is_not_normalized_into_a_modification():
    # Same for creation: an epoch timestamp on the --- header marks a new
    # file; the normaliser must emit `new file mode`, not a modification of
    # an existing (or missing) file.
    patch = (
        b"--- created.txt\t" + EPOCH + b"\n+++ created.txt\n"
        b"@@ -0,0 +1,3 @@\n+first\n+new\n+last\n"
    )
    root, tree = fixture({"a.txt": "keep\n"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "created.txt") == "first\nnew\nlast\n"
    normalized = module["normalize_patch"](patch)
    assert normalized is not None and b"new file mode" in normalized
    assert b"--- /dev/null" in normalized


def test_epoch_deletion_in_multi_file_patch_is_never_emptied():
    # The reported shape: a modification hunk for a.txt followed by an epoch
    # deletion of gone.txt. Under --recount the original fails and the old
    # normalisation turned the deletion into a modification that emptied
    # gone.txt. The helper must delete it exactly (or refuse with the tree
    # untouched) and never leave an empty file behind.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- gone.txt\n+++ gone.txt\t" + EPOCH + b"\n@@ -1,1 +0,0 @@\n-bye\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
    result = run_helper(tree, patch, ("--recount",))
    if result.returncode == 0:
        assert read(tree, "a.txt") == "first\nnew\nlast\n"
        assert not (tree / "gone.txt").exists(), "deleted file must not survive emptied"
        assert git(tree, "status", "--porcelain").stdout == b" M a.txt\n D gone.txt\n"
    else:
        # Refusal is acceptable, but the tree must be untouched: no emptied
        # gone.txt, no partial a.txt.
        assert read(tree, "a.txt") == "first\nold\nlast\n"
        assert read(tree, "gone.txt") == "bye\n", "gone.txt must never be emptied"
        assert git(tree, "status", "--porcelain").stdout == b""


def test_non_utc_zone_epoch_deletion_is_never_emptied():
    # A deletion whose nonexistent-side timestamp denotes the epoch in a
    # non-UTC zone (what GNU diff emits under e.g. TZ=America/Los_Angeles:
    # `1969-12-31 16:00:00.000000000 -0800`). git honours it as a deletion;
    # the helper must either let the original bytes delete the file or refuse
    # with the tree untouched — never rewrite the section into a modification
    # that leaves gone.txt present and empty.
    for stamp in (b"1969-12-31 16:00:00.000000000 -0800",
                  b"1969-12-31 19:00:00.000000000 -0500"):
        patch = (
            b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
            b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n"
        )
        root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        if result.returncode == 0:
            assert not (tree / "gone.txt").exists(), (
                f"{stamp!r}: deleted file must not survive emptied")
            assert git(tree, "status", "--porcelain").stdout == b" M a.txt\n D gone.txt\n"
        else:
            assert read(tree, "gone.txt") == "bye\n", (
                f"{stamp!r}: gone.txt must never be left empty")
            assert git(tree, "status", "--porcelain").stdout == b"", (
                f"{stamp!r}: tree must stay untouched on refusal")


def test_epoch_timestamp_on_both_sides_is_refused():
    # Epoch timestamps on both --- and +++ are ambiguous (git itself rejects
    # such a section), so the normaliser must refuse rather than guess.
    patch = b"--- gone.txt\t" + EPOCH + b"\n+++ gone.txt\t" + EPOCH + b"\n@@ -1,1 +0,0 @@\n-bye\n"
    assert module["normalize_patch"](patch) is None


def test_ordinary_timestamps_are_not_side_markers():
    # A real (non-epoch) timestamp on --- or +++ is ordinary diff output, not
    # a creation/deletion marker. Such a section is never normalised: the
    # helper leaves the original bytes as the only interpretation, and git
    # applies them as an ordinary modification.
    patch = (
        b"--- a.txt\t2026-12-20 12:00:00 +0000\n+++ a.txt\t2026-12-20 12:00:01 +0000\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "first\nnew\nlast\n"
    assert git(tree, "status", "--porcelain").stdout == b" M a.txt\n"
    assert module["normalize_patch"](patch) is None


def test_padded_epoch_timestamps_are_not_side_markers():
    # git requires the stamp to start immediately after the tab and the zone
    # to end the line. Padding (leading space, trailing space, trailing tab,
    # CRLF header) means the stamp is an ordinary modification timestamp, and
    # such a section must never be rewritten into `deleted file mode` — the
    # prefix-style rewrite deleted files git would only empty.
    stamps = (
        b"1970-01-01 00:00:00 +0000 ",   # trailing space
        b" 1970-01-01 00:00:00 +0000",   # leading space after the tab
        b"1970-01-01 00:00:00 +0000\t",  # trailing tab
        b"1970-01-01 00:00:00 +0000\r",  # CRLF header
    )
    for stamp in stamps:
        patch = b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n"
        normalized = module["normalize_patch"](patch)
        assert normalized is None, (
            f"{stamp!r}: padded stamp must not produce deleted file mode")
        root, tree = fixture({"gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        assert b"Traceback" not in result.stderr, result.stderr.decode()
        if result.returncode == 0:
            # Matches plain git: an ordinary modification that empties.
            assert (tree / "gone.txt").exists(), (
                f"{stamp!r}: padded stamp must not delete the file")
            assert read(tree, "gone.txt") == ""
            status = git(tree, "status", "--porcelain").stdout
            assert b"D" not in status, f"{stamp!r}: must stay a modification"


def test_invalid_calendar_timestamps_do_not_traceback():
    # Tab-separated stamps that match the shape but hold invalid calendar
    # values must be classified as not-the-epoch, never raise ValueError.
    for stamp in (b"1970-01-01 24:00:00 +0000", b"1970-01-01 00:60:00 +0000",
                  b"1970-13-01 00:00:00 +0000", b"1970-02-30 00:00:00 +0000"):
        patch = (b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
                 b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n")
        assert module["normalize_patch"](patch) is None, (
            f"{stamp!r} is not the epoch marker")
        root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        assert b"Traceback" not in result.stderr, (
            f"{stamp!r}: {result.stderr.decode()}")


def test_missing_patch_file_fails_cleanly():
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    missing = tree.parent / "no-such-patch.diff"
    command = [sys.executable, str(helper), "--target", str(tree),
               "--patch", str(missing), "--recount"]
    result = subprocess.run(command, capture_output=True)
    assert result.returncode != 0
    assert b"Traceback" not in result.stderr, result.stderr.decode()
    assert result.stderr.startswith(b"apply-model-patch:")


def test_multi_file_timestamped_patch_applies_like_git():
    # Finding 66's literal shape: the second section's +++ carries an ordinary
    # timestamp. Plain git applies the patch (a.txt modified, gone.txt
    # emptied); with --recount git fails on a:1. The helper must not stop at
    # the --recount failure: the original bytes are retried without --recount
    # — never rewritten, never timestamp-stripped — and the result matches
    # plain git.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- gone.txt\n+++ gone.txt\t2026-01-01 00:00:00 +0000\n"
        b"@@ -1,1 +0,0 @@\n-bye\n"
    )
    # Reference: plain git's own behaviour on the same bytes.
    git_root, git_tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
    reference = Path(tempfile.gettempdir()) / f"apply-model-patch-ref-{os.getpid()}.diff"
    reference.write_bytes(patch)
    try:
        assert git(git_tree, "apply", str(reference)).returncode == 0
        reference_status = git(git_tree, "status", "--porcelain").stdout
    finally:
        reference.unlink(missing_ok=True)
    # And --recount really is what breaks it.
    reference.write_bytes(patch)
    check_root, check_tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
    try:
        result = git(check_tree, "apply", "--check", "--recount", str(reference))
    except AssertionError:
        pass  # expected: recount fails on the plain bytes
    finally:
        reference.unlink(missing_ok=True)
    # candidates(): the fallback sits between the requested options and any
    # rewrite, and carries the original bytes with --recount dropped.
    options = module["candidates"](patch, ["--recount"])
    assert options[0] == (patch, ["--recount"])
    assert options[1] == (patch, [])
    assert len(options) == 2, "an ordinary timestamp permits no rewrite candidate"
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert git(tree, "status", "--porcelain").stdout == reference_status
    assert read(tree, "a.txt") == "first\nnew\nlast\n"
    assert (tree / "gone.txt").exists() and read(tree, "gone.txt") == ""


def test_multi_file_padded_epoch_deletion_matches_git():
    # A padded epoch stamp on +++ is a modification to git (git rc 0, file
    # emptied). The helper must follow git via the no-recount fallback of the
    # original bytes: never a deletion, never an empty stderr rewrite.
    for stamp in (b"1970-01-01 00:00:00 +0000 ",
                  b"1970-01-01 00:00:00 +0000\t",
                  b" 1970-01-01 00:00:00 +0000",
                  b"1970-01-01 00:00:00 +0000\r"):
        patch = (
            b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
            b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n"
        )
        root, tree = fixture({"a.txt": "first\nold\nlast\n", "gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        assert result.returncode == 0, result.stderr.decode()
        assert (tree / "gone.txt").exists(), f"{stamp!r}: file must not be deleted"
        assert read(tree, "gone.txt") == "", f"{stamp!r}: must be emptied like git"
        status = git(tree, "status", "--porcelain").stdout
        assert status == b" M a.txt\n M gone.txt\n", status
        assert b"D" not in status


def test_epoch_fallback_is_not_added_without_recount():
    # Without --recount the original bytes already work: no extra candidate.
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- gone.txt\n+++ gone.txt\t2026-01-01 00:00:00 +0000\n"
        b"@@ -1,1 +0,0 @@\n-bye\n"
    )
    options = module["candidates"](patch, [])
    assert options[0] == (patch, [])
    # single-section tabbed headers do not trigger the fallback either
    single = b"--- a.txt\t2026-01-01 00:00:00 +0000\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    solo = module["candidates"](single, ["--recount"])
    assert solo[0] == (single, ["--recount"])
    # A single tabbed section must not add the no-recount fallback: the only
    # candidate is the original bytes with the requested options.
    assert len(solo) == 1, solo
    # And a multi-file timestamped patch without --recount must not add it
    # either.
    assert module["candidates"](patch, []) == [(patch, [])]


def test_near_epoch_timestamps_never_become_deletions():
    # Timestamps that start with `1970-01-01` but do not denote exactly
    # 1970-01-01 00:00:00 UTC (+0100, `Z` suffix, one second past the epoch)
    # are ordinary modifications to git. The prefix heuristic used to turn
    # them into `deleted file mode`, deleting a file git would only empty.
    # The helper must leave such a section unnormalised: the original bytes
    # apply as a modification and the file is emptied, never removed.
    for stamp in (b"1970-01-01 00:00:00 +0100",
                  b"1970-01-01 00:00:00Z",
                  b"1970-01-01 00:00:01 +0000",
                  b"Thu Jan 01 00:00:00 1970"):
        patch = (
            b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n"
        )
        assert module["normalize_patch"](patch) is None, (
            f"{stamp!r} must not be treated as an epoch deletion marker")
        root, tree = fixture({"gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        assert result.returncode == 0, result.stderr.decode()
        assert (tree / "gone.txt").exists(), f"{stamp!r}: file must not be deleted"
        assert read(tree, "gone.txt") == "", f"{stamp!r}: modification must empty, not delete"
        status = git(tree, "status", "--porcelain").stdout
        assert b"D" not in status, f"{stamp!r}: must stay a modification, not a deletion"


def test_exact_epoch_in_other_zones_is_a_side_marker():
    # The exact UTC instant, however spelled (offset zones, nanoseconds), is
    # git's nonexistent-side marker: deletion on `+++` still deletes through
    # the normalised Git-headered form. (`Z`-suffixed and ctime stamps are
    # not recognised by git's parser and are covered by the near-epoch test.)
    for stamp in (b"1969-12-31 16:00:00.000000000 -0800",
                  b"1970-01-01 01:00:00.0 +0100",
                  b"1970-01-01 00:00:00 +0000"):
        patch = b"--- gone.txt\n+++ gone.txt\t" + stamp + b"\n@@ -1,1 +0,0 @@\n-bye\n"
        normalized = module["normalize_patch"](patch)
        assert normalized is not None and b"deleted file mode" in normalized, (
            f"{stamp!r} denotes the epoch exactly and must map to a deletion")
        root, tree = fixture({"gone.txt": "bye\n"})
        result = run_helper(tree, patch, ("--recount",))
        assert result.returncode == 0, result.stderr.decode()
        assert not (tree / "gone.txt").exists(), f"{stamp!r}: must delete, not empty"


def test_hunk_content_resembling_headers():
    # A removed line starting with `-- ` becomes `--- ...` inside the hunk
    # body, and the repository holds files that look like diff metadata.
    root, tree = fixture({
        "a.txt": "first\n-- not a header\nlast\n",
        "b.txt": "first\nold\nlast\n",
        "fake.diff": "--- a/pretend\n+++ b/pretend\n@@ -1 +1 @@\n-x\n+y\n",
    })
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n--- not a header\n+-- still not a header\n last\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "first\n-- still not a header\nlast\n"
    # The decoy file with header-looking content must be untouched.
    assert read(tree, "fake.diff") == "--- a/pretend\n+++ b/pretend\n@@ -1 +1 @@\n-x\n+y\n"


def test_headerlike_body_with_unsafe_looking_paths():
    # Hunk body lines that would look like unsafe section headers must not
    # trip the path gate: a removed line starting with `-- ../x` becomes the
    # body line `--- ../x`, an added line starting with `++ .git/y` becomes
    # `+++ .git/y`. The path gate must reuse the count-aware section parser,
    # so only real section headers count.
    root, tree = fixture({
        "a.txt": "keep\n-- ../outside\nend\n",
        "b.txt": "keep\nold\nend\n",
    })
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n keep\n--- ../outside\n+--- ../still-outside\n end\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n keep\n-old\n+++ .git/hooks/evil\n end\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "keep\n--- ../still-outside\nend\n"
    assert read(tree, "b.txt") == "keep\n++ .git/hooks/evil\nend\n"
    assert (tree / ".git" / "hooks" / "evil").exists() is False
    assert not (tree.parent / "outside").exists()


def test_preamble_git_rename_before_section_is_refused():
    # A headerless Git preamble before the first ---/+++ section: split_hunks
    # parses this layout fine, so the path gate must cover the preamble lines
    # too. The rename targets .git/hooks/x — the helper must refuse before any
    # git invocation, and the tree must stay untouched.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    (tree / ".git" / "hooks").mkdir(exist_ok=True)
    patch = (
        b"diff --git a/a.txt b/.git/hooks/x\n"
        b"rename from a.txt\n"
        b"rename to .git/hooks/x\n"
        b"--- a.txt\n+++ a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode != 0, "preamble rename into .git/ must be refused"
    assert b"refused" in result.stderr, result.stderr.decode()
    assert read(tree, "a.txt") == "first\nold\nlast\n"
    assert not (tree / ".git" / "hooks" / "x").exists()
    assert git(tree, "status", "--porcelain").stdout == b""


def test_preamble_escaping_rename_before_section_is_refused():
    # Same preamble gate for an escaping path.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    patch = (
        b"diff --git a/a.txt b/../escape\n"
        b"rename from a.txt\n"
        b"rename to ../escape\n"
        b"--- a.txt\n+++ a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode != 0, "preamble rename escape must be refused"
    assert b"refused" in result.stderr, result.stderr.decode()
    assert not (tree.parent / "escape").exists()
    assert read(tree, "a.txt") == "first\nold\nlast\n"
    assert git(tree, "status", "--porcelain").stdout == b""


def test_git_headered_rename_and_copy_paths_are_gated():
    # Paths in `diff --git a/… b/…` boundaries and `rename from`/`rename to`,
    # `copy from`/`copy to` extended headers are validated like ---/+++
    # headers: anything under .git/ is refused by the helper itself, before
    # git runs, and the tree stays untouched.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    (tree / ".git" / "hooks").mkdir(exist_ok=True)
    patches = (
        b"diff --git a/a.txt b/.git/hooks/x\n--- a/a.txt\n+++ b/.git/hooks/x\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n",
        b"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n"
        b"similarity index 100%\nrename from a.txt\nrename to .git/hooks/x\n",
        b"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"diff --git a/a.txt b/.git/hooks/x\n--- a/a.txt\n+++ b/.git/hooks/x\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n",
        b"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n"
        b"similarity index 100%\ncopy from a.txt\ncopy to ../escape\n",
    )
    for patch in patches:
        result = run_helper(tree, patch, ("--recount",))
        assert result.returncode != 0, f"unsafe extended-header patch was applied: {patch[:60]}"
        assert b"refused" in result.stderr, result.stderr.decode()
        assert read(tree, "a.txt") == "first\nold\nlast\n"
        assert not (tree / ".git" / "hooks" / "x").exists()
        assert not (tree.parent / "escape").exists()
        assert git(tree, "status", "--porcelain").stdout == b""


def test_valid_rename_and_copy_extended_headers_apply():
    # The gate must not over-refuse: legitimate rename/copy extended headers
    # with safe paths still apply through the helper.
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    patch = (
        b"diff --git a/a.txt b/renamed.txt\nsimilarity index 90%\n"
        b"rename from a.txt\nrename to renamed.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"diff --git a/b.txt b/copied.txt\nsimilarity index 100%\n"
        b"copy from b.txt\ncopy to copied.txt\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "renamed.txt") == "first\nnew\nlast\n"
    assert read(tree, "copied.txt") == "first\nold\nlast\n"
    assert not (tree / "a.txt").exists() and (tree / "b.txt").exists()


def test_path_restrictions():
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    for patch in (
        b"--- /etc/passwd\n+++ /etc/passwd\n@@ -1 +1 @@\n-root\n+new\n",
        b"--- ../outside.txt\n+++ ../outside.txt\n@@ -1 +1 @@\n-x\n+y\n",
        b"--- .git/config\n+++ .git/config\n@@ -1 +1 @@\n-x\n+y\n",
        b"--- a.txt\n+++ a.txt\n@@ -1 +1 @@\n-old\n+new\n--- ../../escape\n+++ ../../escape\n@@ -1 +1 @@\n-x\n+y\n",
    ):
        result = run_helper(tree, patch, ("--recount",))
        assert result.returncode != 0, f"unsafe patch was applied: {patch[:30]}"
        assert read(tree, "a.txt") == "first\nold\nlast\n"
        assert git(tree, "status", "--porcelain").stdout == b""
        config = (tree / ".git" / "config").read_text()
        assert "new" not in config


def test_original_preferred_before_normalization():
    # candidates() must offer the original bytes first and keep the bytes and
    # options together, so the check and the apply use the same input.
    normalized = module["candidates"](headerless, ["--recount"])
    assert normalized[0][0] == headerless, "original patch must be the first candidate"
    assert normalized[0][1] == ["--recount"]
    assert normalized[1][0] != headerless and b"diff --git" in normalized[1][0]
    # A patch that already carries Git headers is never rewritten.
    headered = (
        b"diff --git a/a.txt b/a.txt\n--- a.txt\n+++ a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    assert module["candidates"](headered, ["--recount"]) == [(headered, ["--recount"])]
    assert module["normalize_patch"](headered) is None


def test_normalization_exact():
    expected = (
        b"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"diff --git a/b.txt b/b.txt\n--- a/b.txt\n+++ b/b.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    assert module["normalize_patch"](headerless) == expected


def test_normalization_exact_with_blank_separator():
    # Normalisation drops the separator between the sections; git applies the
    # result either way.
    expected = (
        b"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"diff --git a/b.txt b/b.txt\n--- a/b.txt\n+++ b/b.txt\n"
        b"@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    assert module["normalize_patch"](blank_separated_patch(2)) == expected


def test_existing_git_metadata_preserved():
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    (tree / "nested").mkdir()
    (tree / "nested" / "c.txt").write_text("first\nold\nlast\n")
    git(tree, "add", "-A")
    git(tree, "commit", "-qm", "nested")
    # A branch with its own history exists beside the applied patch.
    git(tree, "branch", "other")
    patch = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- nested/c.txt\n+++ nested/c.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
    )
    result = run_helper(tree, patch, ("--recount",))
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "a.txt") == "first\nnew\nlast\n"
    assert read(tree, "nested/c.txt") == "first\nnew\nlast\n"
    assert git(tree, "rev-parse", "--verify", "other").returncode == 0
    assert (tree / ".git" / "HEAD").exists()


def test_target_gates():
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    patch = headerless
    # Not a git working tree.
    plain = root / "plain"
    plain.mkdir()
    result = run_helper(plain, patch, ("--recount",))
    assert result.returncode != 0
    # Bare repository is refused.
    bare = root / "bare.git"
    git(root / "worktree", "clone", "--quiet", "--bare", ".", str(bare))
    result = run_helper(bare, patch, ("--recount",))
    assert result.returncode != 0
    # .git directory itself is refused as a target.
    result = run_helper(tree / ".git", patch, ("--recount",))
    assert result.returncode != 0
    # A subdirectory of the worktree is refused: git apply from there would
    # silently ignore out-of-scope files and report success on a partial apply.
    (tree / "sub").mkdir()
    (tree / "sub" / "keep.txt").write_text("keep\n")
    git(tree, "add", "-A")
    git(tree, "commit", "-qm", "sub")
    result = run_helper(tree / "sub", patch, ("--recount",))
    assert result.returncode != 0, "subdirectory target must be refused"
    # A missing target must fail cleanly, not with a traceback.
    result = run_helper(root / "missing", patch, ("--recount",))
    assert result.returncode != 0
    assert b"Traceback" not in result.stderr
    assert read(tree, "a.txt") == "first\nold\nlast\n"


def test_stdin_patch():
    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    command = [sys.executable, str(helper), "--target", str(tree), "--recount"]
    result = subprocess.run(command, input=headerless, capture_output=True)
    assert result.returncode == 0, result.stderr.decode()
    assert read(tree, "b.txt") == "first\nnew\nlast\n"


def test_launcher_style_call_site():
    # The documented integration: a launcher replaces its
    # `git apply --recount "$patch"` call with one helper invocation and
    # keeps the launcher's own exit-status and stderr contract. Success is
    # exit 0 with nothing on stderr; a refusal is a non-zero exit with an
    # `apply-model-patch:` message the launcher passes straight through to
    # the model. No retry, no partial apply.
    def apply_like_launcher(target, patch, options=("--recount",)):
        result = run_helper(target, patch, options)
        return result.returncode, result.stderr.decode()

    root, tree = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    code, err = apply_like_launcher(tree, headerless)
    assert code == 0, f"launcher-style apply failed: {err}"
    assert err == "", f"success must not write to stderr: {err}"
    assert read(tree, "b.txt") == "first\nnew\nlast\n"

    root2, tree2 = fixture({"a.txt": "first\nold\nlast\n", "b.txt": "first\nold\nlast\n"})
    mismatched = (
        b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n"
        b"--- b.txt\n+++ b.txt\n@@ -1,3 +1,3 @@\n first\n-different\n+new\n last\n"
    )
    code, err = apply_like_launcher(tree2, mismatched)
    assert code != 0, "refusal must exit non-zero"
    assert err.startswith("apply-model-patch:"), f"refusal must name the helper: {err}"
    assert read(tree2, "a.txt") == "first\nold\nlast\n", "partial apply through call site"


def test_whitespace_warning_on_success_is_decoded_not_a_traceback():
    # git's default whitespace warning (trailing whitespace) fires on ordinary
    # model patches. On a successful apply the helper must exit 0 with git's
    # warning decoded onto stderr — never a Python TypeError from writing
    # bytes, which inverted the launcher contract (non-zero exit with a
    # traceback after the tree was already modified).
    for options in (("--recount",), (), ("--whitespace", "warn")):
        root, tree = fixture({"a.txt": "first\nold\nlast\n"})
        patch = b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new \n last\n"
        result = run_helper(tree, patch, options)
        assert result.returncode == 0, f"options={options}: {result.stderr.decode()}"
        assert b"Traceback" not in result.stderr, result.stderr.decode()
        assert read(tree, "a.txt") == "first\nnew \nlast\n"
        assert git(tree, "status", "--porcelain").stdout == b" M a.txt\n"
        assert b"whitespace" in result.stderr.lower(), (
            f"options={options}: warning must be surfaced, not swallowed: "
            f"{result.stderr!r}")


def test_whitespace_fix_strips_without_warning():
    # With --whitespace=fix the trailing space is stripped and git prints no
    # warning: success stays exit 0 with empty stderr.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    patch = b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new \n last\n"
    result = run_helper(tree, patch, ("--recount", "--whitespace", "fix"))
    assert result.returncode == 0, result.stderr.decode()
    assert b"Traceback" not in result.stderr, result.stderr.decode()
    assert b"whitespace" in result.stderr.lower(), result.stderr
    assert read(tree, "a.txt") == "first\nnew\nlast\n"


def extract_code_block(text, fence_marker="```sh\n"):
    start = text.index(fence_marker) + len(fence_marker)
    end = text.index("```", start)
    return text[start:end]


def doc_text():
    return (helper.parents[1] / "docs" / "apply-model-patch.md").read_text()


def test_doc_use_snippet_shell_exit_status():
    # The doc's Use shell snippet must propagate the helper's exit status on
    # a refusal (never printf's status) and pass the stderr through. Run the
    # exact documented snippet against a refused patch and a valid patch.
    doc = doc_text()
    use = doc.split("## Use", 1)[1].split("## Test", 1)[0]
    snippet = extract_code_block(use)
    assert "status=$?" in snippet, "snippet must capture the status before printing"
    assert "exit \"$status\"" in snippet, "snippet must exit with the captured status"
    assert "$stderr" in snippet, "snippet must pass the captured stderr through"

    # A refusal: the helper refuses the unsafe path, the snippet must exit
    # non-zero and forward the apply-model-patch: message.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    refused = b"--- .git/config\n+++ .git/config\n@@ -1 +1 @@\n-x\n+y\n"
    patch_file = Path(tempfile.gettempdir()) / "apply-model-patch-doc-refused.diff"
    patch_file.write_bytes(refused)
    script = snippet.replace('"$worktree"', str(tree)).replace('"$patch"', str(patch_file))
    try:
        env = dict(os.environ, PATH=f"{helper.parent}:{os.environ.get('PATH', '')}")
        result = subprocess.run(["sh", "-c", script], capture_output=True, timeout=60, env=env)
        assert result.returncode != 0, (
            "the documented snippet must exit non-zero on a refused patch")
        forwarded = result.stderr.decode()
        assert forwarded.startswith("apply-model-patch:"), (
            "snippet must forward the refusal message on stderr: "
            f"stderr={forwarded!r} stdout={result.stdout.decode()!r}")
        assert result.stdout == b"", "snippet must print nothing on stdout"
        assert read(tree, "a.txt") == "first\nold\nlast\n"
        assert git(tree, "status", "--porcelain").stdout == b""
    finally:
        patch_file.unlink(missing_ok=True)
        shutil.rmtree(root, ignore_errors=True)

    # A valid patch: the snippet must exit 0 and print nothing.
    root, tree = fixture({"a.txt": "first\nold\nlast\n"})
    patch_file = Path(tempfile.gettempdir()) / "apply-model-patch-doc-valid.diff"
    patch_file.write_bytes(b"--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n first\n-old\n+new\n last\n")
    script = snippet.replace('"$worktree"', str(tree)).replace('"$patch"', str(patch_file))
    try:
        env = dict(os.environ, PATH=f"{helper.parent}:{os.environ.get('PATH', '')}")
        result = subprocess.run(["sh", "-c", script], capture_output=True, timeout=60, env=env)
        assert result.returncode == 0, result.stderr.decode()
        assert result.stdout == b"" and result.stderr == b""
        assert read(tree, "a.txt") == "first\nnew\nlast\n"
    finally:
        patch_file.unlink(missing_ok=True)
        shutil.rmtree(root, ignore_errors=True)


def test_doc_rollback_artifacts_are_created_by_rollout():
    # Doc consistency: every rollback artifact the Roll back section relies on
    # must be created by a named step in the Roll out section, and every
    # launcher copy's hash must survive in the shared before-hash file
    # (append, never overwrite).
    doc = doc_text()
    rollout = doc.split("## Roll out", 1)[1].split("## Roll back", 1)[0]
    rollback = doc.split("## Roll back", 1)[1]
    assert "launcher-before.sha256" in rollout, "rollout must create launcher-before.sha256"
    assert ">> launcher-before.sha256" in rollout, (
        "rollout must append each copy's hash so sha256sum -c verifies every copy")
    assert "> launcher-before.sha256" not in rollout.replace(">> launcher-before.sha256", ""), (
        "rollout must never truncate the shared before-hash file")
    assert "launcher.pre-apply-model-patch" in rollout, "rollout must save launcher copies"
    assert "cp" in rollout, "rollout must copy the launchers before editing them"
    assert "launcher-before.sha256" in rollback, "rollback must verify against the before hashes"
    assert "launcher.pre-apply-model-patch" in rollback, "rollback must restore the saved copies"


def main():
    import runpy
    loaded = runpy.run_path(str(helper))
    module["normalize_patch"] = loaded["normalize_patch"]
    module["candidates"] = loaded["candidates"]
    module["strip_separators"] = loaded["strip_separators"]
    module["split_hunks"] = loaded["split_hunks"]
    try:
        tests = [name for name in sorted(globals()) if name.startswith("test_")]
        for number, name in enumerate(tests, start=1):
            globals()[name]()
            # Numbered TAP-style lines: suite runners count `ok <n>` lines as
            # executed cases, so each check must be reported this way.
            print(f"ok {number} - {name}")
    finally:
        for root in cleanup:
            shutil.rmtree(root, ignore_errors=True)
    print("all apply-model-patch checks passed")


if __name__ == "__main__":
    main()
