# Visual QA

For how optional AI review fits with tests, code review and live checks, see [Validation and evidence](factory.md#validation-and-evidence).

The browser performs the steps. An AI agent inspects the resulting screens for visible defects, such as a clipped action or a confusing error. The agent cannot verify what happens behind a button from a screenshot. Keep the existing tests, access checks and live revision checks.

## Check readiness

Run `mw qa-setup` on the Coordinator with `MW_PROJECT` set, on a new install and after every upgrade. It validates the project file with the same rules as the Coordinator and reports the QA archive, the interactive wrapper, what triggers a run (`InteractivePaths` and `[UX]` titles) and whether the driver is configured. It also reports a missing or invalid project, prints a copyable example with `InteractiveQA`, `InteractivePaths` and `QAArchive`, and lists the next steps.

A configured driver is not a verified run. The command never reports a real run as verified: screenshots are archived for blocked and failed attempts too, so finding them only shows that an attempt ran. Confirm a pass verdict in **Factory → Work** or `mw state`. Sharing is a setting of the `mw serve` process, so the command only reports `MW_SHARE_QA` in its own shell. Check the dashboard's environment file, such as `dashboard.env`, for the setting actually in effect.

The command is read-only. It needs no database, starts no wrapper or model, changes no approval, sharing setting or project policy and prints no credentials. Apply its suggestions only after existing work finishes.

## Connect a project

Configure both executables and an absolute path to a private archive directory in the project file. Create the directory with mode 0700 for the runner. Restrict access and plan retention for recordings and screenshots.

```json
{
  "QACapture": "/opt/mainworks/qa/capture",
  "QAAgent": "/opt/mainworks/qa/review",
  "QAArchive": "/var/lib/mainworks/qa-archive"
}
```

Screenshots and video are available to the operator by default. Only set `MW_SHARE_QA=1` on the shared dashboard server if every viewer is allowed to see that evidence.

Keep both programs outside the candidate repository under operator control. Use a dedicated test account and synthetic records. The model provider will receive the task brief and screenshots. Obtain approval for that data and account usage before enabling review.

## Capture the journey

Install [qa-dashboard.cjs](../scripts/qa-dashboard.cjs) beside Playwright and install Playwright’s Chromium and FFmpeg in the browser directory. This example records the Help page from the first navigation through the final mobile interaction. It captures four screenshots, before and after opening the state machine explanation on desktop and mobile. Adapt the journey to the feature under review.

Use a trusted `capture` wrapper to choose the origin. Serve the candidate in an isolated preview and use a separate address for the live app. Only the candidate stage supplies `MW_SCENARIO_TREE` for a trusted sandbox launcher. Restrict the browser’s network access to the target.

```sh
#!/bin/sh
export PLAYWRIGHT_BROWSERS_PATH=/opt/mainworks/qa/browsers
case "$MW_ENVIRONMENT" in
  candidate) origin=http://127.0.0.1:18080 ;;
  live) origin=http://127.0.0.1:18081 ;;
  *) exit 75 ;;
esac
exec /opt/mainworks/qa/qa-dashboard.cjs "$origin"
```

The script checks `/api/version` against `MW_REVISION` before and after the journey. It writes the confirmed revision to `MW_OBSERVED_REVISION` once recording finishes. A custom capture must write one to eight numbered screenshots to `MW_QA_DIR` starting at `1.png` with no gaps, each up to 8 MiB. A single `run.webm` video up to 128 MiB is optional. The QA agent receives the screenshots and brief. The recording stays in the private archive for human playback.

## Review the images

Install `scripts/qa-codex` as an executable at the location below. Set up an approved, dedicated Codex login with image support and no connected tools. Point the operator’s `review` wrapper at the installed CLI and its private account directory.

```sh
#!/bin/sh
export PATH=/opt/codex/bin:/usr/bin:/bin
export CODEX_HOME=/var/lib/mainworks/qa-codex
exec /opt/mainworks/qa/qa-codex
```

The adapter uses a read-only, ephemeral Codex session. It ignores user configuration, disables shell and browser tools and rejects tool activity. Keep the account isolated from the app, deployment credentials and the Builder. Checks depend on the installed CLI supporting the adapter’s flags and JSON events.

A **pass** explains what looked correct. A **fail** identifies the image and the defect. **Blocked** means the evidence was insufficient. An unavailable model, exhausted account or malformed response cannot approve work.

## Explore interactively

[qa-interactive.cjs](../scripts/qa-interactive.cjs) lets a model drive the browser. Use it only with an isolated candidate preview that holds synthetic records. Mainworks supplies the driver only. Install it beside `qa-dashboard.cjs`. Run it from a trusted wrapper that fixes the preview URL and the model executable.

```sh
#!/bin/sh
export PLAYWRIGHT_BROWSERS_PATH=/opt/mainworks/qa/browsers
[ "$MW_ENVIRONMENT" = candidate ] || exit 75
exec /opt/mainworks/qa/qa-interactive.cjs http://127.0.0.1:18080/help /opt/mainworks/qa/explore
```

The driver checks `/api/version` against `MW_REVISION` before and after the run. It opens sandboxed Chromium. Before each step it saves a viewport screenshot to `MW_QA_DIR`, from `1.png` up to `8.png`. Set `MW_QA_VIDEO=1` to keep `run.webm`. When the run finishes, the driver writes `MW_OBSERVED_REVISION` and prints `{"verdict": ..., "reason": ...}` on stdout.

Each step runs the model executable in an empty directory with only `PATH` set. The model receives one JSON brief on stdin with these fields: `title`, `criteria`, `step`, `maxSteps`, `viewport`, `path`, `choices`, the visible `actions` as `{id, label}` and the base64 PNG `screenshot`. The model must print one JSON object of at most 16 KiB within two minutes. For example:

```json
{"action": "click", "target": 3}
```

The other replies are `{"action": "scroll", "direction": "down"}`, `{"action": "viewport", "name": "mobile"}`, or a `pass`, `fail` or `blocked` action with a `reason`. The model has no shell, code evaluation, file access or address bar. A pass requires at least one click or scroll. The driver prints a blocked verdict and exits 75 in these cases: a malformed reply, a missing reason, a model failure, the ten-minute timeout, a spent step budget, a wrong revision, or leaving the preview.

Each model call runs in its own process group. The driver kills the whole group, including any processes the wrapper started, and blocks the run in three cases: a step exceeds two minutes, the run exceeds ten minutes, or a reply exceeds 16 KiB. `MW_QA_STEP_MS` can only shorten the step limit.

The driver aborts browser requests to other origins, but the host network must enforce isolation. Run the wrapper where Chromium can reach only the preview, for example in a network namespace with a firewall. Only the model executable should reach its provider. Keep provider credentials in that executable's own wrapper and never in the candidate.

To check the driver, run `node v3/tests/qa-interactive.cjs`. It uses a local fixture and fake models, and it records a video. The offline browser harness runs this check after `v3/tests/metrics.cjs` with `CHROMIUM` set. That harness cannot nest user namespaces, so Chromium's own sandbox cannot start there. In that case the test confirms that the driver requests the sandbox. It then launches that browser without the sandbox and skips the video.

To check the reusable wrapper, run `node v3/tests/qa-interactive-wrapper.cjs`. The offline browser harness runs it after the driver test. See [Use the reusable wrapper](#use-the-reusable-wrapper).

## Find the evidence

Open **Factory → Work**, select an item and open its QA results or activity. **Product → Quality** shows the same evidence under Validation history. Each attempt has its own screenshot links and, if recorded, a **Watch recording** link. Visual review appears as **QA agent** and interactive QA as **Browser QA**, each with its own verdict, reason and media. Browser QA links keep the archived `interactive-` file names and the event ID. Only `1.png` to `8.png` and `run.webm` are linked. The video includes the browser journey, not the time spent building or running unrelated tests.

Configure the same private archive path on the runner and dashboard. Keep it stable across upgrades. The archive holds the media while the Ledger records its location. Back them up together. Removing a recording breaks its link. Mainworks does not expire it automatically.

Configure QA after current work finishes. The Coordinator rejects changes to the project policy while work is unfinished. Existing projects without these settings continue their automated checks. Those checks must pass before AI review runs. An attempt that stops before capture has no recording.

## Interactive candidate validation

Some changes need a guided walkthrough of the running candidate before merge. A project can bind a trusted interactive QA wrapper to the paths that carry its user experience.

```json
{
  "QAArchive": "/var/lib/mainworks/qa-archive",
  "InteractiveQA": "/opt/mainworks/qa/interactive",
  "InteractivePaths": ["web/", "src/components/", "styles/app.css"]
}
```

`InteractiveQA` must be an absolute path to an operator-controlled executable outside the candidate repository. Each `InteractivePaths` entry is a relative file or directory prefix. Both settings are part of the project policy, so change them only after current work finishes. `QAArchive` is required. Projects without `InteractiveQA` keep their existing behavior.

The Validator runs the wrapper on the pre-merge candidate after the `Validate` command, required evidence and any visual QA review pass. It runs when the diff from the recorded base to the candidate adds, changes, moves or deletes a path under a configured prefix, or when the work title contains `[UX]`. Live checks, the Code Reviewer, the Merge writer and rollback are unchanged.

### Wrapper contract

Mainworks starts the wrapper directly, without a shell, with a fixed `PATH` and only these variables:

- `MW_REVISION`, `MW_BASE`, `MW_ID`, `MW_TITLE`, `MW_CRITERIA` and `MW_ENVIRONMENT=candidate` describe the assignment.
- `MW_SCENARIO_TREE` is a private checkout of the exact candidate for an isolated preview.
- `MW_UX_PATHS` lists the matching paths, one per line. It is empty for an item marked only with `[UX]`.
- `MW_QA_DIR` receives one to eight numbered screenshots starting at `1.png`, each up to 8 MiB, and an optional `run.webm` up to 128 MiB.
- `MW_OBSERVED_REVISION` receives the revision the isolated preview reported.
- `MW_QA_RESULT` receives `{"revision":"<MW_REVISION>","verdict":"pass|fail|blocked","reason":"..."}`. The reason is required and limited to 4 KiB.
- With `Guidance` set, `MW_GUIDANCE_DIR`, `MW_GUIDANCE_MANIFEST` and `MW_GUIDANCE_REVISION` hold the approved guidance from `MW_BASE`, never the candidate's. The visual QA agent receives the same variables from the tested base before merge and from the released revision on the live check. See [project guidance](operations.md#8-share-project-guidance). The shipped wrapper does not forward guidance to its model.

The wrapper starts the isolated candidate, runs `qa-interactive.cjs` against it with the approved model and dedicated account, writes the result and always stops the preview. Mainworks ships [qa-interactive-wrapper.cjs](../scripts/qa-interactive-wrapper.cjs) for this. A custom wrapper must meet the same contract.

### Use the reusable wrapper

The wrapper starts the operator's preview launcher, runs the existing [qa-interactive.cjs](../scripts/qa-interactive.cjs) driver against the printed origin, writes `MW_QA_RESULT` and stops the preview on every exit path. It checks that the launcher, model and driver are absolute paths outside `MW_SCENARIO_TREE` and never runs a file from the candidate checkout itself. It forwards none of its own environment to the driver except `PLAYWRIGHT_BROWSERS_PATH` and `MW_QA_STEP_MS`, so credentials never reach the preview, browser or model. The Validator's checks are unchanged.

Follow these steps on a new V3 installation. After an upgrade, repeat the first step and the test at the end.

**Install the scripts.** Copy `qa-interactive.cjs` and `qa-interactive-wrapper.cjs` from the same release into `/opt/mainworks/qa`, beside `qa-dashboard.cjs` and Playwright, and make both executable. Install Playwright's Chromium and FFmpeg into `/opt/mainworks/qa/browsers`. Replace both scripts together when you upgrade.

**Provide a trusted test environment.** Write a preview launcher outside the candidate repository, for example `/opt/mainworks/qa/start-preview`. It receives only `PATH`, a private `HOME`, `MW_SCENARIO_TREE` and `MW_REVISION`. It must:

- start the checkout inside a sandbox, such as a container or network namespace, with synthetic records and no production, deployment or provider credentials;
- serve `/api/version` with the candidate revision;
- print the loopback origin, such as `http://127.0.0.1:18080`, as its first line within the start limit;
- keep running until stopped and leave nothing behind when its process group receives SIGTERM.

The wrapper accepts only `http` or `https` origins on `localhost`, `127.0.0.0/8` or `[::1]`. It starts the launcher in its own process group and sends SIGTERM, then SIGKILL after five seconds. A preview that exits during the run blocks a pass.

**Choose a cheap vision model.** Write the model executable, for example `/opt/mainworks/qa/explore`, with the protocol in [Explore interactively](#explore-interactively). A low-cost model with image input is enough, because each step sends one screenshot and a short list of controls. Use a dedicated, approved account. The driver runs the model with only `PATH`, so the executable reads its provider key from a file only it can read. Only this executable may reach the provider.

**Create the operator wrapper.** Mainworks runs `InteractiveQA` without arguments, so fix the configuration in a small script:

```sh
#!/bin/sh
export PLAYWRIGHT_BROWSERS_PATH=/opt/mainworks/qa/browsers
exec /opt/mainworks/qa/qa-interactive-wrapper.cjs --launcher /opt/mainworks/qa/start-preview \
  --model /opt/mainworks/qa/explore --path /
```

`--launcher` and `--model` are required. `--path` is the first page on the preview and defaults to `/`. `--start-seconds` limits how long the launcher may take to print its origin and defaults to 120. `--driver` replaces the driver beside the wrapper and is meant for tests. Set `PLAYWRIGHT_BROWSERS_PATH`, because the driver runs with a private `HOME`. Then set `InteractiveQA` to this script, with `InteractivePaths` and `QAArchive`, once current work finishes.

**Evidence and verdicts.** The wrapper always sets `MW_QA_VIDEO=1`, so the driver saves numbered screenshots and `run.webm` in `MW_QA_DIR`. It writes `{"revision":"<MW_REVISION>","verdict":...,"reason":...}` to `MW_QA_RESULT` and prints the same line to the private log. A pass stands only with `1.png`, a valid video, the assigned revision in `MW_OBSERVED_REVISION` and a running preview. Otherwise it becomes blocked and names the missing evidence. A model error, timeout, driver failure, invalid origin or slow launcher is blocked too. On SIGTERM, SIGINT or SIGHUP the wrapper kills the preview, the driver and every process they started, and records a blocked verdict. SIGKILL cannot be intercepted, so before starting the preview the wrapper starts a small cleanup guard in its own process group, connected to the wrapper by a pipe. If the wrapper dies without finishing, for example when the Validator's time limit kills its process group, the pipe closes and the guard kills the preview and driver groups and every descendant, including Chromium and model calls in their own groups, then removes the scratch directory. The guard finds descendants through `/proc`.

**Protect the media.** Create `QAArchive` with mode 0700 and configure the same path on the runner and the dashboard. The operator dashboard serves the files privately without caching. Set `MW_SHARE_QA=1` only if every viewer of the shared dashboard may see the screenshots and recordings.

**Replay from Work.** Open **Factory → Work**, select the item and open its QA results. Each attempt links its screenshots and recording, stored as `interactive-1.png` onward and `interactive-run.webm`. The recording replays the browser journey from the first page to the verdict.

**Handle human attention.** A blocked verdict, missing evidence or a wrapper failure stops the item with **Needs human attention**. Follow [Recover after human attention](#recover-after-human-attention). For example, a missing video usually means FFmpeg or `PLAYWRIGHT_BROWSERS_PATH` is wrong. Fix the installation, not the candidate, then run `mw qa-retry`.

**Test the installation.** Run `node v3/tests/qa-interactive-wrapper.cjs`. Fixture launchers and drivers check a pass, missing video, a model error, a defect, a stale revision, a driver crash, a non-loopback origin, a silent launcher, a launcher in the checkout, a missing result path, a run interrupted with SIGTERM and a wrapper killed with SIGKILL. The test confirms that every preview and driver process stops, including a helper the driver started in its own process group, and that the scratch directory is removed. The offline browser harness runs this test after `v3/tests/qa-interactive.cjs`. With Playwright's Chromium installed and `CHROMIUM` unset, the test also runs the real driver against a fixture preview and checks the screenshots and video.

### Outcomes

- **Pass** continues to the Merge writer only with a reason, the assigned revision in both `MW_OBSERVED_REVISION` and the result, and valid screenshots.
- **Fail** returns the item to rework with the reason in the private log, like any other validation failure.
- **Blocked**, a non-zero exit, a timeout, missing or invalid screenshots, a different revision, a missing or malformed result, or a run that cannot start, for example without a candidate checkout, scope or archive, stops the item for human attention. It is never approved, retried automatically or released by Lead follow-up.

Every attempt records an interactive QA result with its verdict and reason, separate from the visual QA verdict of the same attempt. An attempt that stops is recorded as blocked with its cause. Media are stored in the same private archive under names starting `interactive-`, including the valid screenshots of an attempt that stopped. The verdict, reason and media follow the same `MW_SHARE_QA` rules as visual QA. The wrapper output stays in the private log.

A held member of a combined release does not hold its batch. Its siblings are requeued for a fresh candidate without blame. The held item waits in the queue and runs alone, from the Test Runner onward, once a person resolves it.

### Recover after human attention

1. `mw attention` lists the item. Its `attention` field states the problem and the exact command to run. **Factory → Work** shows **Needs human attention** with the same text.
2. Inspect the private log with `mw state` and the media on the operator dashboard. Fix the wrapper, preview, model access, account or archive. Do not edit the candidate.
3. On the Coordinator host, run `mw qa-retry ID EPOCH 'what changed'` with the ID and epoch from `mw attention`.

The command has no HTTP endpoint. It refuses an item that changed since you read it, is not waiting for attention, is assigned, or belongs to a different project policy. It records an Operator `attention-resolved` event with your note in the private audit trail and never approves work. The next assignment reruns the held stage in full, including `Validate`, required evidence, visual QA and interactive QA. If main moves before merge, the usual stale-base check requires a fresh test run.

### Verify the integration

Run the focused Go tests after changing this integration:

```sh
cd v3
MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run 'TestInteractive' -v
MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/ledger -run 'TestResolveAttention|TestAttentionDissolvesSharedCandidate' -v
go test ./internal/gitops -run TestChangedPaths -v
```

`TestInteractivePaths`, `TestInteractivePolicy` and `TestInteractiveScope` cover prefix and deletion scope, the `[UX]` marker and policy validation. `TestInteractiveQA` covers pass, fail, blocked with retained screenshots, stale revision, missing reason, no screenshots, an unavailable wrapper, a missing candidate and an archive failure. `TestInteractiveAttention` runs the full flow from hold to `mw qa-retry`, rerun and approval, and checks that the held and passing attempts each keep their own archived evidence. The database tests use `MW_TEST_DATABASE_URL` or a local PostgreSQL installation. `MW_REQUIRE_DATABASE_TESTS=1` makes a missing database fail instead of skipping.
