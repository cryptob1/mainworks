# Visual QA

For how optional AI review fits with tests, code review and live checks, see [Validation and evidence](factory.md#validation-and-evidence).

The browser performs the steps. An AI agent inspects the resulting screens for visible defects, such as a clipped action or a confusing error. The agent cannot verify what happens behind a button from a screenshot. Keep the existing tests, access checks and live revision checks.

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

## Find the evidence

Open **Factory → Work**, select an item and open its QA results or activity. Each attempt has its own screenshot links and, if recorded, a **Watch recording** link. The event keeps the verdict and the reason. The video includes the browser journey, not the time spent building or running unrelated tests.

Configure the same private archive path on the runner and dashboard. Keep it stable across upgrades. The archive holds the media while the Ledger records its location. Back them up together. Removing a recording breaks its link. Mainworks does not expire it automatically.

Configure QA after current work finishes. The Coordinator rejects changes to the project policy while work is unfinished. Existing projects without these settings continue their automated checks. Those checks must pass before AI review runs. An attempt that stops before capture has no recording.
