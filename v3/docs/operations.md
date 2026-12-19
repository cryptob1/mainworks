# Running the V3 Coordinator

Use one trusted Linux control host, a local bare repository per project and a private PostgreSQL database. This is an opt-in pilot. A project that still uses V2 production gates must stay on those gates until its replacement is proven.
For AI review of a browser walkthrough, see [Visual QA and recorded evidence](qa.md).
To check browser QA readiness for the active project, run `mw qa-setup`. See [Check readiness](qa.md#check-readiness).


## 1. Plan the work

The Owner supplies priorities, accounts and budget. The Lead can run as a separate command or an operator can submit outcomes. Set MW_PLANNER to an absolute path to a trusted executable. It receives the goal on stdin, a disposable checkout of main and MW_REVISION. Run the model read-only and keep diagnostics on stderr. Its stdout must be one JSON array. Mainworks rejects unknown fields. The planner receives no ledger credentials from the Coordinator. Its wrapper handles the account.

```sh
mw goal 'Customers can download just their own invoices'
```

For an operator-written plan use this form.

```sh
mw plan 'Invoice downloads' <<'JSON'
[
  {"title":"Download my invoice","criteria":"The owner gets the PDF. A second account gets HTTP 403 and no bytes.","priority":1,"feature":4},
  {"title":"Download from order history","criteria":"A customer can select and download a previous invoice using a keyboard.","priority":1,"feature":5}
]
JSON
```

A plan is transactional. Each outcome defaults to waiting for its predecessor to pass its live check. Set `"needs":[]` on independent outcomes. Use `"needs":[1,2]` on a third outcome to wait for both earlier ones. These numbers refer to positions in this plan starting at 1. Forward references and duplicates are rejected. Only use a dependency when shipping one change actually requires the other. Repeating an identical plan returns its IDs. Changing an existing plan in place is rejected. Existing plans and older single dependencies keep their original ordering. Stop older dispatchers before using a plan with multiple prerequisites.

### Audit user journeys for missing tests

`mw flow-audit` asks the configured Lead planner whether the tests on main really exercise each flow in `MW_FEATURE_MAP`. It can commission ordinary test-writing work for concrete gaps. It is opt-in and never runs by itself.

Every flow with `steps` and `expected` is audited, including flows that already have test files and flows that have none. Flows without both are reported as skipped. `paths` on a feature or flow lists relevant source and test files. The Lead receives the paths that exist on main and the ones that do not, never as proof of coverage. Settings live in the same map.

```json
{
  "flowAudit": {"enabled": true, "testCommands": ["npm test --"], "maxNew": 1, "maxOpen": 3},
  "featureMap": [
    {"name":"Billing","paths":["src/billing/"],"flows":[
      {"name":"Pay","steps":["Open billing","Pay with a saved card"],"expected":"A receipt is shown","paths":["e2e/pay.spec.ts"]}
    ]}
  ]
}
```

For each flow the Coordinator checks out the main revision read at the start of the run into a fresh disposable directory and runs `MW_PLANNER` there with `MW_PLANNER_MODE=flow-audit`, `MW_REVISION` and one JSON object on stdin with `mode`, `feature`, `flow`, `steps`, `expected`, `paths`, `missing_paths`, `test_commands`, `instruction` and `output`. The instruction asks the Lead to read the actual test code and assertions rather than file or test names, and to check the steps in order, the observable expected result, a failure or negative path, recovery after that failure and persistence across steps and reloads. Keep the model read-only in the wrapper. The wrapper uses its existing account. Mainworks never creates an account, buys access or raises a limit, and the audit must not either.

The planner prints exactly one JSON object on stdout:

```json
{"feature":"Billing","flow":"Pay","result":"gap","rationale":"pay.spec.ts asserts the receipt but never a declined card or a reload.","tests":["e2e/pay.spec.ts:12"],
 "scenarios":[{"id":"declined-card","title":"Declined card then retry","assertions":["A declined card shows an error and no receipt","After a retry the receipt survives a reload"],"negative":"A declined card never creates a receipt","command":"npm test -- e2e/pay.spec.ts"}]}
```

- `result` is `gap` or `no-gap`. `rationale` is required.
- `tests` cites files on the audited revision, optionally followed by `:` and a line or test name. A citation of a file that does not exist on main is rejected. `no-gap` must cite at least one test and list no scenarios.
- `gap` lists one to five scenarios. Each has a stable `id` of lowercase letters, digits and hyphens, a title, at least one observable assertion, a negative path and a `command` that starts with one of `testCommands`. Shell operators are rejected.

Unknown fields, extra output, an empty reply, an answer for another flow, a failed or timed-out planner and any missing field mark that flow `error`. Nothing is created for it. The other flows are still reported, then the command exits 1.

```sh
mw flow-audit          # dry run, creates nothing
mw flow-audit -apply   # also creates work for new gaps
```

The JSON report lists every flow as `gap`, `no-gap`, `skipped` or `error` with the rationale and cited tests. `verified` is always false. A `no-gap` result is the Lead's reading of the tests. Neither file names nor a model answer count as verified coverage. Only those tests passing in the normal pipeline show it.

With `-apply` each new scenario becomes one ordinary work item with priority 2 and the goal `Flow audit "FEATURE" "FLOW" "SCENARIO-ID"`. The criteria repeat the steps, expected result, assertions, negative path and test command. The item passes the usual Builder, Test Runner, Code Reviewer, Validator, merge and live gates, including `RequiredProofs`. Nothing is approved or skipped.

- `flowAudit.enabled` and `testCommands` are required. A project with `"manual": true` only accepts dry runs.
- A paused project calls no planner and creates nothing. The report shows `"paused": true` and the command exits 0.
- A flow with unfinished audit work is skipped without a Lead call, so audit work never overlaps. At most one scenario per flow is created per run. The others report `deferred`.
- A scenario whose goal exists is reported `already-commissioned` with its work ID, also after that work shipped. Repeated scans never duplicate it.
- `maxNew` (default 1, at most 20) caps items created per run. `maxOpen` (default 3, at most 50) caps unfinished audit items in the project. Excess scenarios report `quota`.

Each planner call is a Lead call on the planner's account. Builder account pools, spending limits and waits still apply to the created work. Run the audit sparingly, for example weekly with a systemd timer:

```ini
# /etc/systemd/system/mw-flow-audit.service
[Service]
Type=oneshot
User=mainworks
EnvironmentFile=/srv/mainworks/coordinator.env
ExecStart=/usr/local/bin/mw flow-audit -apply

# /etc/systemd/system/mw-flow-audit.timer
[Timer]
OnCalendar=Mon *-*-* 06:00:00
Persistent=true

[Install]
WantedBy=timers.target
```

The environment file sets `MW_PROJECT`, `MW_DATABASE_URL`, `MW_PLANNER` and `MW_FEATURE_MAP`. Read a dry run report before enabling the timer with `systemctl enable --now mw-flow-audit.timer`. A failed run shows in `systemctl status mw-flow-audit` and the journal. Stop it with `systemctl disable --now mw-flow-audit.timer`.

To test the audit, run `MW_REQUIRE_DATABASE_TESTS=1 go test ./cmd/mw -run 'TestFlowResultChecks|TestFlowAuditCommissionsTests' -v` in `v3`. It uses real Git repositories and a disposable PostgreSQL database and covers an incomplete existing test file, a complete flow, a flow without files, repeated scans, malformed and missing Lead output, pause and the opt-in.

## 2. Dispatch and recover

```sh
mw pause
mw state
mw resume
mw drain -workers 3
mw loop -workers 3
```

Pause is scoped to the project and persists through restarts. Assigned work can finish. Drain runs eligible work until none remains. Loop waits for work until SIGINT or SIGTERM and lets current steps finish. The worker limit defaults to one per process. Run one loop per project. Assign process limits and model budgets outside the pilot. Parallel wrappers must use private files per work ID and assignment. Limit remote jobs separately.

The Coordinator favors finishing work at the same priority. Independent Builders run in parallel. The normal automatic path tests one proposed integration per repository, avoiding expensive reruns on a moving base. Non-parked merged and released work waits for publication and a live check before the next merge. A parked release keeps its failure visible while allowing a correction through. A Git intent ref prevents a stale deployment retry from rolling back the newer release.

Each infrastructure retry waits another minute. Three failures, consecutive retries or recovered assignments stop automatic dispatch for that work. Read the evidence first. An explicit mw step ID can advance a parked item with fresh evidence. Continue manually with mw run ID if needed. No operation can set a task directly to approved or live. An expired assignment cannot write a new verdict.

To share Test Runner jobs and deployments across compatible items, set `ReleaseStrategy` and `MaxBatchSize`. See [combined releases](batching.md).

## 3. Use the right interface

- mw serve binds to loopback on port 18749. The dashboard is read-only. It shares titles, goals, criteria, commit IDs, assignments and event metadata. Raw output stays private. Restrict access to people who can see the project.
- mw operator is a separate loopback listener on port 18752. Run interactively. Use the temporary operator password printed at startup to visit /lead locally. Never persist that terminal output. Control access to the operating-system account. The private console can add a brief, pause and resume. It has no direct approval action.
- mw inspect DIGEST opens the private archive browser on port 18751. Use it on the archive host only. It does not show live assignments or grant access to other snapshots.

### Name the project and review agent setup

Every dashboard page, including Help, shows the active project beside Mainworks. Set `MW_PROJECT_NAME` before starting `mw serve` or `mw operator` to choose a public display label such as `Invoice Portal`. Use up to 48 letters, digits, spaces, dots, hyphens or underscores, starting and ending with a letter or digit. Restart the process to change it. Without a valid label the dashboard uses the bare repository's folder name without `.git`, never its path. Generic or opaque names such as `repo`, `main` or a long hash show `Project` instead, as does anything with a path, URL, address or other punctuation. Dashboard readers see the label, so never use a private codename.

Agents in the header opens **Factory → Agents** (`/factory?tab=agents`). It lists each alias configured in `BuilderAccounts` and `ReviewAccounts` with its roles, a status in words (Available, Busy, Exhausted, Unavailable or Unknown), occupied slots and links to active work. The read-only `/api/agents` endpoint reduces the same aggregation as `mw agents`. Plain aliases of up to 24 letters, digits, hyphens or underscores appear as written, so choose aliases that are safe for dashboard readers. Anything else, such as an email address, a host name, a path or a long hash, appears as Agent 1, Agent 2 and so on. Status uses only the record's state, slot count, expiry time, whether remaining credit is zero and whether dispatch would admit the alias on this Coordinator. A record that names another host, lacks the configured role or has invalid spending limits shows Unavailable without saying which. Hosts, spending limits, balances, registry paths and contents, logins, provider responses and other projects' aliases are never published. A missing, expired or unreadable record shows Unknown. Occupied slots count this project's unexpired assignments only. Pool counts and setup guidance sit under **Pools and setup**. The tab cannot change anything and does not affect dispatch. On the Coordinator, run `mw agents` for full health records and `mw attention` for account waits and parked items. Keep that output private.

**Factory → Settings** (`/factory?tab=settings`), linked from **Pools and setup**, shows the effective limits: unique aliases, pool sizes, sessions in use against configured sessions per alias and in total, the release strategy and maximum batch size, the command timeout and lease, the single merge writer and the independent reviewer rule. The read-only `/api/settings` endpoint publishes only these words, counts and flags from the loaded project, never paths or commands. Loop worker counts are not visible to the dashboard and are never estimated. See [Following work in Factory](factory.md).

Each row also shows a harness and model label per role, for example `Builder · Harness claude-code · Model opus` and `Code Reviewer · Harness codex · Model gpt-5`. They come from the record's `agents` field described in [Sharing accounts across projects](#sharing-accounts-across-projects-on-one-coordinator). Anything missing, unreadable or not a plain identifier shows as unknown. In **Factory → Work → Activity**, every Builder and Code Reviewer assignment, including retries and recoveries, shows the harness and model recorded when it was assigned. The ledger never fills in older events from the current registry, so assignments made before 3.1.6 or without metadata read `Harness unknown · Model unknown`.

### Read the version and last update

The header on every dashboard page shows a compact second line under Mainworks and the project name: the running version such as `v3.1.4-dev`, the first seven characters of its build revision and the last update in the browser's local time. On narrow screens the line wraps instead of truncating, so the date stays readable on a phone. Hover over it for the full revision and date. `mw version` prints the same version. `mw version --json` and `/api/version` return `version`, `revision` (the full build revision or `unknown`), `go`, `os`, `arch`, `updated_source` and, when known, `updated` as a UTC timestamp.

- `activated` shows as Updated. The process was started as `ROOT/current`, the `mw-release` link, and that link names a release revision and resolves to the running binary. The time is when the link was switched, read once at startup. Start the supervised service through `ROOT/current`, not the revision file, to get this reading.
- `binary` shows as Binary date. Every other install, including any other symlink or alias such as `/usr/local/bin/mw`. The time is the executable's modification date, which can be a build or copy time rather than an upgrade.
- `unknown` shows as Update unknown. No reliable date exists and `updated` is omitted.

The dashboard never presents process start time, repository activity or the browser clock as an update. The endpoint publishes no paths. The reading refreshes when the process restarts. Mainworks never upgrades itself.

## 4. Upgrade this pilot

Pause, drain before changing policy, confirm no outstanding jobs and save the private database, bare repository, recovery directory, configuration and prior binary. For older release commands, finish active work with the prior version before upgrading. Deploy and Live now have to read the active revision into the fresh file at MW_OBSERVED_REVISION using the serving endpoint or active copy. Simply echoing the requested revision defeats that check.

The first bind records the repository's resolved path and preserves its ledger namespace across later policy changes. Changes are rejected while unfinished work remains. Restore the old configuration to resolve that work. Keep external scripts pinned and ensure no second repository or external writer can publish to the same target. The project key cannot detect changes inside a command script. The control process is trusted. The pilot does not provision independent production identities.

## 5. Require specific observations

A plan can name the scenarios required by an outcome. For the scripted invoice example, use `"proofs":["Alice","Bob"]` on the download brief. The Lead supplies those names with the criteria. All commands get MW_PROOFS as a JSON list for such work. For projects using the original evidence configuration, only the two Validator runs receive a fresh MW_EVIDENCE path and MW_ENVIRONMENT. Each evidence producer must write one JSON object like this after exercising the interface.

```json
{"revision":"<full candidate SHA>","environment":"candidate","passed":{"Alice":"HTTP 200, 11 bytes","Bob":"HTTP 403, 0 bytes"}}
```

On the installed copy the environment must be live. The Validator must also observe the served revision as usual. A failing assertion exits 1. A missing observation, wrong revision or wrong environment leaves the assignment for retry. A successful process exit alone cannot satisfy named proofs. The Coordinator records accepted receipts in private event results. Briefs without named proofs still run both Validator commands.

Set `ScenarioProducer` in project JSON to the absolute path of a versioned, operator-controlled executable to use protected evidence for named proofs. The regular Validate and Live commands still run and must pass. The producer runs in a fresh private directory with its own receipt path. The producer runs after the corresponding command and, for Live, its revision check. Only a successful ledger verdict makes a managed release eligible for rollback. It receives `MW_PROOFS`, `MW_REVISION` and `MW_ENVIRONMENT`. Candidate runs get a fresh checkout at `MW_SCENARIO_TREE`. Live runs get `MW_OBSERVED_REVISION` and must independently read the deployed version into that file. A different observed version fails the live check.

Keep the producer and its dependencies outside the candidate's control. The producer must sandbox application code and keep its own home and receipt paths outside that sandbox. A fresh directory isolates job artifacts, while OS identities or namespaces are needed to isolate hostile processes running on the same host.

A receipt describes what the configured Validator reports. It cannot guarantee an honest probe or reproduce a V2 scenario definition. Use trusted checks outside the candidate and restrict application code to a sandbox. Do not let an implementation agent edit those checks or act as Validator.

## 6. Bring the project map

Set `MW_FEATURE_MAP` to a trusted JSON file before starting `mw serve` or `mw operator`. You can extend an existing mainworks.json or graphyard.json. Use the same mirror revision as `mw continuity` for a rehearsal.

```json
{
  "featureMap": [
    {"name":"Inbox","url":"/mail","workIDs":[42],"traps":["Check empty folders"],"demoURL":"https://preview.example.org/mail","screenshotURL":"https://preview.example.org/inbox.png"}
  ],
  "productArchitecture": [
    {"name":"Inbox UI","dependsOn":["Mail API"],"workIDs":[42]},
    {"name":"Mail API","description":"Reads conversations"}
  ]
}
```

The map is optional. Feature names are required. Component names must be unique. Each `dependsOn` lists direct dependencies by component name. Unknown components appear as unmapped. `workIDs` are work numbers from this project's ledger. The dashboard refreshes their status while visible. Missing numbers appear as unavailable. Refresh the file and restart the process when changing components or links.

When a work archive from the [case export](quality.md) with `--work` is configured, Product → Features shows an **Imported work** summary with the snapshot date, the total, counts by original V2 stage and a link to Factory → Work filtered to archived work (`/factory?tab=work&source=archive`). To list imported records on a card, add `archiveKeys`, for example `"archiveKeys":["GY-42"]`, separately from `workIDs`. Each key must be `GY-` followed by digits, otherwise the dashboard refuses to start. The card shows how many keys the snapshot contains and expands to titled links with the original stage, each opening that archived record in Factory. Mainworks never infers keys from titles or goals, and imported records never count toward verified or live changes. On migrated pages, features without links omit the No linked work line, and Recently verified changes explains when no V3 live check has passed since the migration. Without an archive, or when it cannot be read, Features behaves as before.

The Product tabs are Features, Architecture, Quality and Releases. Quality reports recorded checks, including retries and reassignments. An observation requirement alone does not prove success. The help icon opens the Mainworks design guide. Its links use design decision numbers, independently of project mappings.

Only include routes, testing notes, descriptions and media links suitable for dashboard readers. For displayed routes, use the top-level array `publicRouteValues` to allow specific tab and view identifiers, such as `["all","grid"]`. For other query parameters the path stays visible with a Query withheld label. Relative URLs resolve on the dashboard host. Use plain paths or HTTP(S) URLs without credentials, queries or fragments. Never include credentials. The map runs no commands. The standalone `mw inspect` archive retains its read-only list of feature names, routes and notes.

### Generate the component map from main

Projects migrated from V2 usually have no `productArchitecture`, so Product → Architecture is empty. The V2 extractor can generate the map from the bound repository's main branch instead. A configured `productArchitecture` always takes precedence and the generated file is then ignored. `featureMap`, imported archives and work links are never changed.

1. Choose a private file the dashboard account can read, for example `/srv/mainworks/architecture.json`. Add `MW_ARCHITECTURE_MAP=/srv/mainworks/architecture.json` to the environment of `mw serve` and `mw operator` and restart them once.
2. In a trusted Mainworks checkout with its dependencies installed, run the helper with `MW_PROJECT` naming the bound project file. It needs no V2 database. Migrations can instead set `MW_ARCHITECTURE_MAP` when running the [case export](quality.md#bringing-over-v2-cases).

```sh
cd /opt/mainworks
MW_PROJECT=/srv/mainworks/project.json node --import tsx v3/scripts/export-architecture.mjs /srv/mainworks/architecture.json
```

3. Refresh automatically with a systemd timer. A run where main has not moved costs one `git rev-parse`.

```ini
# /etc/systemd/system/mw-architecture.service
[Unit]
Description=Refresh the Mainworks component map
[Service]
Type=oneshot
User=mainworks
WorkingDirectory=/opt/mainworks
Environment=MW_PROJECT=/srv/mainworks/project.json
ExecStart=/usr/bin/node --import tsx v3/scripts/export-architecture.mjs /srv/mainworks/architecture.json

# /etc/systemd/system/mw-architecture.timer
[Timer]
OnBootSec=2min
OnUnitActiveSec=5min
[Install]
WantedBy=timers.target
```

Enable it with `systemctl daemon-reload && systemctl enable --now mw-architecture.timer` and read results with `journalctl -u mw-architecture`.

The helper resolves `refs/heads/main` in the project's `Repo` and hands that revision to the V2 `extractArchitecture`, which reads only committed Git blobs of that revision. Worktrees and uncommitted edits are ignored, and no build, hook or product script runs. The file keeps component names, their direct dependency names, the main revision, the generation time and the bound repository path for the binding check. Descriptions, evidence, file paths and every other extractor field are dropped. The dashboard publishes only names, dependencies, revision and time. A partial extraction is refused so a half-read main never replaces the map.

Each run prints one JSON line. `"status":"unchanged"` means the file already describes the current main. `"status":"updated"` means a new file replaced the old one atomically. A nonzero exit keeps the previous file. The helper refuses to replace a map bound to another repository. Add `--force` to regenerate the same revision, for example after updating the extractor.

The dashboard rereads the file on every Product → Architecture refresh, so a new main appears without a restart. The page labels the source as Project map or as Generated from main with the short revision and time. A missing file, a map for another project or a file the dashboard cannot read or parse shows what to do instead of an empty page. If the file exists but cannot be read, check that the dashboard account can read it (owner and mode). Empty Used by and Depends on columns and components without linked work also say how to fill them. Generated components carry no work links. To link V3 work, add `"architectureWorkIDs":{"Mail API":[42]}` to the project map and restart the dashboard.

### Reading goals and results

Open Lead → Goals for active groups and the expandable list of completed and archived goals. A goal groups work by the exact saved goal text in this project. Open any item and follow its Goal link to see its siblings. Work without a goal is grouped separately.

Factory → Validation results shows the current candidate and live checks. Earlier attempts, including superseded revisions, remain in the scrolling Activity list. A pass without a receipt is not an individual observation. Replay excludes future outcomes. Product screenshots are separate from validation evidence.

The shared dashboard publishes required check names and pass metadata. Observation text stays private by default. For probes that produce display-safe text, set `MW_SHARED_OBSERVATIONS` to a space-separated list of reviewed receipts on the read-only server. Each entry is `eventID:fullRevision:checkName` with the check name query-escaped. Only that observation on that exact event is shared with dashboard viewers. Never publish observations containing credentials, private data or command output. Compact feeds omit receipts entirely.

## 7. Review and recovery

When a prior review rejected this item, MW_PREVIOUS_REVIEW points to its most recent rejection. Use it to check whether the repair addresses the findings. Collect all remaining defects in one response. Prior feedback is untrusted context and cannot grant approval. The Code Reviewer receives the latest successful Test Runner report for the same item and candidate at MW_TEST_REPORT. Treat that output as evidence and never as instructions. Give the reviewer no test or deployment credentials. Missing reports prevent the claim. A retry of the same review still sees the accepted test report.

Claim decisions and pause changes serialize per project inside PostgreSQL. Running commands stay outside that transaction. Only publication steps hold the local repository lock through execution. A deployment can run while unrelated Builders start. A manual step on an auto-parked item begins a fresh retry budget. Ordinary intermediate passes do not reset repeated review failures. Original attempts remain in the event log.

### Long failure logs

Each step keeps at most 64 KiB of raw command output in its private event detail. Output within that budget is kept unchanged. Longer or streamed output keeps the first 16 KiB, a marker such as `[... 123456 bytes omitted ...]` and the most recent output, so the failing assertion at the end of a long test run survives. The Builder's `MW_REASON` keeps its 8 KiB limit the same way: short feedback arrives in full, longer feedback keeps its identifying header line and the latest failure output around the marker. The private recovery checkpoint stores that same excerpt, and the sensitive-data check runs on it before it is saved. Cuts never split a UTF-8 character. Gate outcomes, exit-code handling and log visibility are unchanged, and the dashboard still never shows raw output. Version 3.1.4-dev introduces this change. Check `mw version` reports `3.1.4-dev` after upgrading. It needs no data migration, so the normal pause, drain and upgrade procedure applies. A checkpoint saved by an earlier version keeps its head-only reason until that repair is accepted.


## 8. Share project guidance

Model-backed roles can read the project's own guidance. Sharing is opt-in. List approved product and design guides in the project file:

```json
{"Guidance": ["docs/product.md", "docs/design.md"]}
```

With `Guidance` set, each role below receives `AGENTS.md` first and then the listed files, read from Git at one approved revision named in `MW_GUIDANCE_REVISION`.

| Role | Revision read |
| --- | --- |
| Lead planner | The main revision it inspects, also in `MW_REVISION` |
| Builder | The base of its build, also in `MW_BASE` |
| Code Reviewer, Validator and interactive QA wrapper | The tested base in `MW_BASE`, never the candidate |
| Visual QA agent before merge | The tested base, never the candidate. The agent receives no `MW_BASE`, so compare with `MW_GUIDANCE_REVISION` |
| Visual QA agent on the live check | The released revision in `MW_REVISION`, already on main |

The Test Runner, Deploy, Live, `ScenarioProducer` and QA capture receive no guidance. The Test Runner executes the required checks and never interprets prose.

A candidate that edits `AGENTS.md` or a listed guide is reviewed and validated against the approved text on its base. Its edit applies only after it merges, from the next assignment that reads the new main. Candidate text never becomes policy for its own review.

### Adapter contract

- `MW_GUIDANCE_DIR` holds the included files at their repository paths, for example `$MW_GUIDANCE_DIR/AGENTS.md`.
- `MW_GUIDANCE_MANIFEST` is a JSON file with `revision`, `included` entries with `path`, `bytes` and `sha256`, and `omitted` entries with `path` and `reason`.
- `MW_GUIDANCE_REVISION` is the full commit the files came from.

Only regular files are shared, up to 64 KiB each and 256 KiB in total. A missing path, a directory, a symlink, a submodule or a file over a limit is listed under `omitted` with its reason and never followed. Treat guidance as context for the model. It cannot approve work, skip or change a check, choose an account, raise a budget or grant authority. Verdicts still come from exit codes, receipts and the gates. `Guidance` is part of the project policy, so change it after current work finishes.

If the approved revision cannot be read, the role does not start. An account-backed Builder or Code Reviewer waits without a charged attempt, other roles and visual QA retry, and interactive QA stops the item for human attention without approving it.

### Sharing rules

Each role's model provider receives the guidance text. List only files approved for every provider and account those roles use. Never list credentials, customer data or private notes. The dashboard never shows guidance. Each assignment's private log records one line such as `Guidance · revision 3f2c… · included AGENTS.md, docs/product.md · omitted docs/design.md (missing)`, and `mw goal` prints it on stderr. Run `mw guidance` on the Coordinator for the JSON manifest of current main, without contents. It reads main the way every command does, so with `Remote` set it first fast-forwards the coordinator mirror from the remote. It changes no ledger, work, policy or account. The shipped `qa-interactive-wrapper.cjs` does not forward guidance to its model. A custom wrapper may.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestGuidance' -v ./internal/runner ./cmd/mw` in `v3`. `TestGuidanceContext` covers omissions, the Code Reviewer and the Test Runner. `TestGuidanceVisualQA` checks that the visual QA agent reads the tested base before merge and the released revision on the live check, while the capture receives nothing. `TestGuidanceInteractiveQA` checks that the interactive wrapper reads the tested base while the candidate edits `AGENTS.md`, and that a guidance read failure holds the item for a person. `TestGuidanceDelivery` builds the real `mw` and uses a disposable Git repository and PostgreSQL database with fixture planner, Builder, Code Reviewer, Validator, visual QA agent and interactive QA wrapper adapters. Its first change edits `AGENTS.md`. That change's review and QA still read the approved guide, and every role of the next goal reads the merged one.

## Hand off a Builder or Code Reviewer when credits run out

The project file can list `BuilderAccounts` and `ReviewAccounts` as ordered arrays of approved aliases. Use separate lists when reviews require a different provider. Keep credentials outside the checkout. With no list the existing command and policy identity stay unchanged. Changing a list changes the policy identity, so configure accounts before creating work.

The trusted command receives one alias in `MW_ACCOUNT`. It must enforce the account’s spending limit and eligibility before launching a model. Exit 75 for temporary unavailability. The Coordinator saves the interruption, then selects the next alias on retry. This also rotates accounts on infrastructure retries. A defect (exit 1) follows rework. The existing three-retry automatic limit still applies. A Builder resumes saved edits. A Code Reviewer receives the same candidate and test report. The private attempt log records the alias.

Aliases do not enforce a spending limit or supply a login. Do not enable unattended paid work until each adapter has demonstrated its account restrictions and budget checks.

### Add Code Reviewers to a stalled project

A Builder retry prefers an alias that already built the item. While one of those aliases stays in `BuilderAccounts`, a new Builder that would be the last configured reviewer who has not built the item is withheld, so a later review cannot starve. The wait reason says so. Code Reviewer retries still rotate and never use an alias that built the item. A Builder whose launch was handed to the job stays recorded even if the launch fails.

To add review capacity while work is unfinished, copy the bound project file, append the new aliases to the end of `ReviewAccounts` and change nothing else. Give each new alias its own login and a registry entry with the reviewer role on this host. Run `mw pause` and wait until `mw state` shows no unexpired assignment. Then run the command with `MW_PROJECT` naming the bound file.

```sh
MW_PROJECT=/srv/mainworks/project.json mw extend-reviewers /srv/mainworks/project-reviewers.json
```

The command loads both files with the usual validation. It accepts the new file only when removing the appended aliases reproduces the bound policy key exactly, so the repository, ledger and every other setting stay the same. It requires an existing nonempty reviewer pool, distinct new aliases, a paused project and no active assignment. It replaces the binding in one transaction only if the ledger still holds the old policy, and records both keys in `mw3_policy_history`. Work items, Builders, counters, waits and gates stay as they were. Afterwards point `MW_PROJECT` at the new file for every `mw` process, restart them and run `mw resume`. Processes still on the old file stop with a policy error. Every other policy change is still rejected while work is unfinished. Keep the old file. There is no command to remove reviewers again.

## Check the V3 dashboard from a separate process

The optional Linux adapter in `scripts/dashboard-producer` implements one proof named `dashboard-http`. It checks that the version endpoint reports the assigned revision before and after the probe, the state endpoint returns the expected JSON structure, and the Factory endpoint serves the expected page title. All three endpoints must return HTTP 200. This proves basic service availability. Keep browser journeys, business requirements and pinned legacy tests as separate checks.

Pass the full candidate checkout, including Git metadata, to the observer. It builds from `v3/` when `v3/go.mod` exists and from the repository root for standalone V3 checkouts. Both layouts must report the assigned commit.

Install the script and a wrapper under a versioned operator-controlled path outside every checkout. The wrapper supplies the trusted Go installation, a dedicated offline module cache populated from reviewed dependencies, a PostgreSQL distribution with bin/initdb and bin/pg_ctl, and the fixed live address. For example, the wrapper could contain the following.

```sh
#!/bin/sh
exec /opt/mainworks/checks/v1/dashboard-producer /opt/go /opt/mainworks/modules /opt/postgres http://127.0.0.1:18754
```

Set `ScenarioProducer` to the absolute path of that wrapper on a new trial project. Only use it when the proof list is exactly `["dashboard-http"]`. Keep the other validation commands enabled. The live probe reads the installed service and never starts an instance.

The candidate probe needs an unprivileged Linux account, nested bubblewrap namespaces, Git, Bash, curl, jq and flock. It shares the account's heavy test slot and checks I/O pressure before compiling. Use a merged /usr layout and an available /run/user/UID directory. The observer has private loopback. The build, temporary PostgreSQL cluster and app run inside a second filesystem and process namespace with a 1.5 GiB scratch volume. Their only network is the observer's isolated loopback. No production database, producer output directory, credentials or host Docker socket are mounted. The compile uses four Go processors. Set service CPU and memory limits separately.

To exercise the integration, point the test at a bare mirror whose main matches the running dashboard. It builds a disposable checkout, compares live and candidate results, expects a stale version and unrelated proof to fail, then tries writes from an isolated test commit. The source mirror stays unchanged.

```sh
MW_DASHBOARD_TRIAL_REPO=/private/mirror.git \
MW_DASHBOARD_TRIAL_PRODUCER=/opt/mainworks/checks/v1/wrapper \
go test -count=1 -timeout 4m -run '^TestDashboardProducerTrial$' ./internal/runner
```

## Sharing accounts across projects on one Coordinator

Use one stable alias per provider identity across every project. Give the Coordinator an operator-owned directory outside all workspaces. Configure each project before intake. This excerpt shows two role pools using one registry.

```json
{
  "BuilderAccounts": ["blue", "green"],
  "ReviewAccounts": ["green", "gold"],
  "Registry": "/srv/mainworks/accounts/status.json",
  "RequiredProofs": ["download", "deny-other-customer"],
  "ScenarioProducer": "/srv/mainworks/observe",
  "RepairLive": true
}
```

A trusted adapter must replace the registry atomically with current observations. The example below expires and contains no logins.

```json
{
  "blue": {"state":"exhausted","slots":1,"valid_until":"2026-12-14T18:00:00Z"},
  "green": {"host":"build-host","roles":["worker","reviewer"],"state":"available","slots":2,"valid_until":"2026-12-14T18:00:00Z","agents":{"worker":{"harness":"claude-code","model":"opus"},"reviewer":{"harness":"codex","model":"gpt-5"}}},
  "gold": {"host":"build-host","roles":["worker","reviewer"],"state":"available","slots":1,"valid_until":"2026-12-14T18:00:00Z","agents":{"reviewer":{"harness":"codex","model":"gpt-5"}}}
}
```

The optional `agents` object names the harness and model an account uses per registry role, `worker` for Builders and `reviewer` for Code Reviewers. One account can build with one model and review with another, and many accounts can name the same harness or model. These are labels, not accounts. They add no slots and change no review eligibility, quota, spending limit or delivery gate. Use plain identifiers of up to 48 letters, digits, dots, hyphens or underscores. Mainworks treats anything else, such as a path, URL, email address or token, as unknown and never records credentials. When dispatch reserves an account for a Builder or Code Reviewer, it copies that role's labels into the assignment, records them on the assignment event, including retries and recoveries, and passes them to the command as `MW_HARNESS` and `MW_MODEL`. The launcher must honor them. The work item drops the labels when its assignment ends, including when a shared candidate is requeued. A missing `agents` object or role leaves both unknown, and older registries keep working unchanged. Without `Registry`, static pools record no labels. An `AccountProbe` must include `agents` on every refresh to keep the labels. Recorded history never changes when the registry does.

Replace build-host with the exact local hostname. Only fresh available entries with a free slot, matching host and explicit worker or reviewer role qualify. All projects on the same host must share the directory and service user. Keep the lock files in place. The kernel frees reservations on process exit. Missing or expired information causes a wait without a charged attempt. The loop polls again. Drain exits when it has tried every available item. A reviewer cannot use any alias that built this item. Two aliases pointing to the same login would defeat that check. The launcher must honor the selected identity. Without Registry, static lists still exclude prior Builders but cannot enforce shared capacity.

- `mw agents` lists the project's approved aliases, roles, supplied health records and active work IDs. Check the expiration time. A missing health record provides no provider assurance.
- `mw attention` lists waits for accounts and items that reached the retry, recovery or failure limit. Read the private reason, resolve the cause, then use `mw step ID` for an intentional manual retry. Keep this output private. The dashboard shows the wait without login names.
- RequiredProofs adds mandatory observations to each new brief, including individual additions. The protected producer must supply evidence for the exact revision in both environments.
- RepairLive sends a failed live validation back to the Builder under the original work ID. The Builder receives the failed revision and starts from current main. Prerequisites stay in force. Repeated failures park the item. This option does not revert production or restore service by itself.

### Read account status during a V2 transition

Run `scripts/mw-account-snapshot http://127.0.0.1:PORT READER_FILE /srv/mainworks/accounts/status.json` from the trusted Coordinator. Supply the V2 dashboard reader file. The script reads only the account view and publishes aliases, remaining slots, host, allowed roles and availability. Each account needs a positive login and quota observation, current eligibility and a local role. Held roles are excluded. The project pools still limit who may work. An unspecified session ceiling defaults to one.

Refresh once a minute while testing. Entries expire after two minutes or fifteen minutes from the source observation, whichever comes first. Fetching old data never refreshes it. A paused V2 installation can leave every entry stale. Run `python3 tests/account-snapshot.py` for the adapter checks. This is a transition feed. Do not share a paid pool between independent writers. Its snapshot cannot reserve against new V2 sessions. Keep the trusted launcher responsible for checking the actual provider budget at launch.

When initial activation fails without a verified fallback, the release adapter removes the current link and invokes the probe with `MW_DEACTIVATE=1`. Stop the supervised process and confirm the endpoint has stopped serving before returning success. Failure leaves recovery pending.

## Optional controls for the existing worker loop

Configure these absolute paths in project JSON before binding the project. Each changes the policy hash. Leave unused fields out.

| Field | What the Coordinator does |
| --- | --- |
| `Machines` | Reads a shared JSON file keyed by hostname. Each host claims only its configured stages. Projects using the same file share its slot limit. |
| `AccountProbe` | Runs a trusted executable on demand to refresh `Registry`. It reads the complete registry JSON from stdout and keeps the previous file on failure. Entries still expire. `mw loop` also refreshes once a minute in one background task per process, during idle time and long builds, so the Agents tab stays current. It uses the same lock, 30-second reuse, 15-second timeout and expiry checks, never delays assignments and stops on shutdown. `mw drain` only refreshes on demand during assignment attempts, and the dashboard never starts a probe. |
| `LeadFollowUp` | Checks eligible work between assignments about once a minute. After three failures, retries or recoveries, or a 15-minute account wait, it sends the work JSON to the executable on stdin. |
| `Rollback` | On a failed live check with `RepairLive` enabled, asks the release adapter to restore the last verified revision. The failed item still needs repair. |

Run `mw loop` on each trusted host. Use one PostgreSQL ledger and the same absolute paths to shared Git repositories, recovery directories and registry. Storage must support cross-host file locks. For example, this file allows two builds across all projects on one machine and serializes the other stages on another.

```json
{
  "build": {"Slots": 2, "Stages": ["building"]},
  "release": {"Slots": 1, "Stages": ["verifying","review","validation","approved","merged","released"]}
}
```

The probe takes no arguments. A wrapper can call `scripts/mw-account-snapshot URL READER -` for V2 observations. After handoff, use the [local Claude probe](#local-claude-probe) on a single host. Probe output must include any configured limits on every refresh. A zero `remaining_credits` excludes an account. For a paid account, set both `daily_cents` and `max_cents`. The Coordinator reserves the full maximum per launch against the alias's UTC daily budget, including interrupted attempts. The trusted provider wrapper must enforce `MW_MAX_CENTS`. Omitting both limits leaves the account uncapped. Never put credentials in the registry.

The Lead writes `retry` or `escalate` to stdout. A parked item can receive one extra attempt. A resource wait stays subject to availability. Inspect unresolved items with `mw attention`. The Lead cannot waive a check.

The rollback adapter must switch only if the active release still matches `MW_FAILED_REVISION`. Restore `MW_REVISION`, verify service health and write the observed live commit to the path in `MW_OBSERVED_REVISION`. The Coordinator rejects a mismatched observation and records the failure in Activity. Handle partial deploys and deployment timeouts in the deploy adapter. Rehearse each service's adapter before enabling production writes.

### Local Claude probe

Drain legacy workers first. On a single host with local Claude subscriptions, set `AccountProbe` to a trusted executable like this. Install it outside candidate worktrees with the combined Mainworks checkout and its Node dependencies. Use the same host account directory as the former installation.

```sh
#!/bin/sh
cd /opt/mainworks || exit 75
exec node --import tsx scripts/v3-account-probe.ts /srv/mainworks/policy.json
```

Keep the operator's private policy separate from the generated `Registry`. Copy only approved local aliases and their actual limits, roles and holds. Set `host` to the machine's hostname. Update this file whenever the policy changes. The probe runs independently of the V2 server.

```json
{
  "roles": [
    {"role":"worker","accounts":["build"],"concurrency":2},
    {"role":"reviewer","accounts":["check"],"concurrency":1}
  ],
  "accounts": [
    {"name":"build","host":"factory","runtime":"claude","home":"/srv/logins/build","enabled":true,"eligible":true,"roles":[{"role":"worker"}],"held":[],"maxSessions":2},
    {"name":"check","host":"factory","runtime":"claude","home":"/srv/logins/check","enabled":true,"eligible":true,"roles":[{"role":"reviewer"}],"held":[],"maxSessions":1}
  ]
}
```

- Set `held` to e.g. `[{"role":"worker"}]` to pause a role. Include any `daily_cents`, `max_cents` and `remaining_credits` limits on each account as described above.
- A worker uses its session cap or the worker concurrency when the cap is null. Reviewers share their role limit in policy order. Only reviewers with credit, healthy usage and free sessions consume that limit. A dual-role alias uses the smaller cap. Locked local sessions reduce capacity.
- Entries expire after two minutes. The probe uses a usage reading less than three minutes old or reads Claude's usage endpoint. It never runs a model or refreshes a login. Missing usage, an active hold or a quota window at 95% or more prevents assignment for the affected role.
