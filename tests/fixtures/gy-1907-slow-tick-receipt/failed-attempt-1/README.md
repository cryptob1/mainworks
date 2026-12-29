# Failed Attempt 1 (Sanitized Negative Fixture)

This directory retains the historical failed first execution of GY-1907 against pinned source `6d2aabbb31952557c2772935b2f18ba52fb38322` (tree `18677ba6b73eb275c9dc6118697536b0c1945144`), where a host tmpdir reclaim deleted the scratch directory during run 1 (`exitCode: 1`, runs 2-20 never executed).

## Why the receipt digest and `run-01.tap` digest differ

- `receipt.json` is preserved verbatim as the historical FAILED record. Its run 1 `logDigest` (`02e137aab6520447678d9d35d78cebc9b34670df7506b666e384bfaee8c49491`) records the sha256 of the original unsanitized TAP output captured during that run. Rewriting `receipt.json` would alter the historical provenance.
- `run-01.tap` was sanitized after capture to replace a private workstation path in the `embedded-postgres` stack trace with `/home/operator/code/mainworks/...`. Its committed sha256 is `d2c59fb88b9d2ce3ca25edca3f1001ab66c6ab4c740fa331837894ad47c4676f`. Restoring private paths is not allowed, and claiming original byte identity for sanitized bytes would be false.

## How verification enforces the distinction

- General artifact verification (`verifyRetainedArtifact`) remains strict and rejects `failed-attempt-1` because `run-01.tap` does not match the original receipt digest `02e137aab6520447678d9d35d78cebc9b34670df7506b666e384bfaee8c49491`.
- Negative-fixture verification (`verifyRetainedFailedAttemptFixture` in `tests/helpers/slow-tick-repeat-receipt.ts`) binds the exact sanitized bytes of `run-01.tap` (`d2c59fb88b9d2ce3ca25edca3f1001ab66c6ab4c740fa331837894ad47c4676f`) separately while still requiring `receipt.json` to keep the original digest verbatim, requiring runs 2-20 to match their original digests, rejecting any modification to the sanitized bytes, and requiring `verifySlowTickReceipt` to continue rejecting this historical failure.
