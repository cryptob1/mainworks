# Local pre-merge checks for a Mainworks trial

`mw-gate` is an opt-in Test Runner command for a trusted, isolated copy of Mainworks. It runs the two kinds of local checks declared in the V2 `mainworks.json` at `dbfcab80840`. It has no authority to merge or deploy.

1. Build with `go build -o bin/mw-gate ./cmd/mw-gate`. Run `go test ./cmd/mw-gate` for local temporary Git fixture tests.
2. Use a **new** disposable pilot project. Set `TestRunner` to the absolute path of the binary. The working directory must be the root of the exact candidate checkout. Prepare Node, npm, project dependencies, browser binaries and test services in the trusted trial environment. A local wrapper may prepare the checkout before invoking the binary. Changing the configured command changes the project’s ledger identity.
3. The Coordinator supplies `MW_BASE` and `MW_REVISION`. The adapter checks ancestry, HEAD and tracked contents. It reads the command list from the base commit. A proposal cannot remove checks from its own trial by editing the list.
4. Review the named RUN, PASS and SKIP lines in the assignment report. The Code Reviewer receives this report through `MW_TEST_REPORT`. Reported file counts indicate selected inputs. The first twelve paths are shown. The report does not count individual test assertions.

## How selection works

- `browser-tests/` runs `npm run test:browser` when a changed path matches a declared exact file or directory prefix. A move counts both its old and new path. A `check:browser-tests/` entry in `MW_PROOFS` forces this check even outside those paths. Unknown named checks stop the trial.
- `test` runs the declared selector with changed paths as arguments and `MAINWORKS_SELECTION_BASE` set to the base commit. Its first line must start with `affected: ` or `full: `. Every listed test must match the configured pattern and exist in the committed candidate. Repeated or invalid paths stop the run. A full or empty selection runs every matching committed file. This is deliberately more expensive for documentation-only changes where V2 may select zero files.
- The adapter runs applicable commands in order. A check exiting 1 returns a defect. Unsupported configuration, absence of applicable checks, selector errors and other command failures return 75 for retry. The enclosing Coordinator limits runtime. The local commands share one disposable checkout.

## Evidence and limits

An isolated trial copied the real V2 policy and `scripts/ci-tests.mjs` from the pinned commit. Changing a fixture under `web/` invoked the browser command and selected the importing test out of two files. A second change caused the fixture browser command to fail and the adapter returned 1. The fixture used small replacement test commands. The full Mainworks browser suite and release process remain unproven.

Use this with trusted code only. The selector, npm scripts, tests and dependencies run from the candidate with the Test Runner’s privileges. The adapter checks process results. It cannot prove that a modified script exercised the intended behavior. Production still needs independently protected runners, checks for policy changes, evidence for each required scenario, and the separate 15 core E2E cases. This adapter does not implement remote execution, service provisioning, duration-based sharding, workflow-only checks or release gates. Keep the existing production writer and checks in place.

## Optional Linux isolation

Use this profile on an unprivileged Linux test host with Bubblewrap at `/usr/bin/bwrap`, user namespaces enabled, and the tools installed under `/usr`. It was exercised with Bubblewrap 0.13.1. Keep the wrapper and gate binary in an operator-controlled directory outside the candidate checkout.

1. Run `MW_TEST_BWRAP=1 go test -count=1 ./cmd/mw-gate`. The opt-in test requires Python 3 and Git. Without the environment flag, the namespace test is skipped.
2. Build the binary as above. Set the new pilot project's `TestRunner` command to `/absolute/path/scripts/mw-gate-isolated /absolute/path/bin/mw-gate`. Use absolute paths to trusted files. The listener and Coordinator need no filesystem grants inside the sandbox.
3. Prepare a clean, standalone disposable checkout with dependencies already present. Check every file under it, including Git metadata and ignored files, for private data, shared mounts and sockets. Use a trusted dependency preparation process. A dependency installer started before this wrapper runs outside its protection.
4. Run the pilot. The wrapper has no fallback to running on the host. It preserves a check failure as exit 1 and reports a setup failure as exit 75 for retry. Examine the assignment log before retrying.

The wrapper exposes the checkout at `/work` and the gate binary read-only. It mounts system executables, libraries and shared data read-only, creates a private process tree, minimal devices, and a fresh home under a 512 MiB temporary filesystem. It passes only the two revision IDs and proof names from the Coordinator, along with a fixed runtime environment. The network namespace has its own loopback interface. Tests can start and contact a service inside the same sandbox.

The test opened a listener on the host and confirmed that only a separate listener inside the namespace was reachable from the check. It checked that a synthetic private file was absent both directly and through a checkout symlink, host variables were absent, and writes to the checkout were denied. The isolated V2 selector trial also passed and the fixture defect still returned 1.

This profile covers the local Test Runner only. It does not isolate Builders or Validators, establish the trustworthiness of project scripts, protect data placed in the checkout, or cap total memory, CPU or process count. It uses the host kernel and system packages. Tools that require writable sources, host services, external networking or nested user namespaces need a different reviewed environment. The full Mainworks browser and release suites have not been qualified inside this profile.
