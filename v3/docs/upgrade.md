# Upgrade a paused V3 installation

`scripts/mw-upgrade` replaces the engine, and optionally the Help deck, in one legacy V3 transfer directory on a trusted Linux host. Use it when the directory holds a regular `./mw` and `./dashboard.env` and two systemd user units run that binary: `mw3-prod-PROJECT.service` (`mw serve`) and `mw3-coordinator-PROJECT.service`. Symlink-managed installations use `mw-release` instead, see [rollout](rollout.md).

The script plans by default. `apply` and `rollback` are explicit. It never resumes work, switches writers, deploys an application, changes project policy, edits the database, downloads anything or updates itself. It touches only the two matching units, `./mw`, `./dashboard.env`, the private `.mw-upgrade/` directory and, for a deck, `help-decks/REVISION/`.

 Service restart ordering is supported on reboot and upgrade: `mw serve` and the coordinator's `mw loop` probe the configured database before serving or dispatching, bounded by `MW_DATABASE_READY_TIMEOUT`, and recover through the supervisor's retries when PostgreSQL starts later. See [startup readiness](operations.md#startup-readiness).

For an existing self-hosted dual-path gate with unfinished items, follow [the existing-binding procedure](migration-checks.md#existing-binding-with-unfinished-work) before adoption. A reviewed `MW_LEGACY_ISOLATED_POLICY` pin allows a paused engine upgrade without finishing the queue or changing project policy. Qualify both the upgrade and rollback before enabling automatic updates.

## Before adopting 3.1.50-dev

This same-channel patch upgrades 3.1.49-dev without a schema or policy-key format change. The [automatic updater](automatic-updates.md) accepts the strictly newer patch. **Before publishing or enabling adoption**, inspect every `MigrationSandbox` project for location-dependent gates and trusted suite requirements. Follow [dual-path migration](migration-checks.md#migrate-a-dual-path-test-runner-before-adoption) first for self-hosting Mainworks and similar adapters. Disable the update timer until qualified. A build-only `/work` branch cannot replace the full fresh gate. An incompatible configuration can prevent service startup and trigger restoration.

Run `scripts/verify-v3`, `go test ./cmd/mw` and `python3 tests/auto-upgrade.py` from `v3/` on a capable offline build host. Use the reviewed bundle, pause and back up, then plan, apply and verify as below. For unchanged policies, paused rollback restores the previous behavior. Keep affected fresh work parked on that release.

### Operator recovery of parked verification

For the reported Cortex items 39, 44 and 45, record `./mw attention` and `./mw state` privately before upgrading. Confirm each is queued after infrastructure retries with an intact submitted head, no owner and no QA hold. Check the configured dependency digest and scratch capacity. Preserve the project JSON and policy, repository and recovery files. After verifying the installed and served revision, compare the heads again. With operator approval run `./mw resume`, then `./mw step 39` and inspect `./mw state` before repeating for 44 and 45 if still parked and eligible. Stop on unexpected state, changed submission or a further infrastructure fault. Check the Test Runner report for the integrated candidate and full gate, then let normal review, validation and release proceed. Leave successful resumed items 40–43 alone. Never recreate work, use `resume-item` to change its provenance, edit database rows, bypass policy checks or swap binaries manually.

## 1. Package on a trusted build host

Build from a reviewed commit in a clean checkout with an offline module cache. Run from `v3/` (or the root of a standalone checkout).

```sh
rev=$(git rev-parse HEAD)
bundle=$HOME/bundles/mw-$rev
mkdir -p -m 700 "$bundle"
GOPROXY=off go build -mod=readonly -buildvcs=true -o "$bundle/mw" ./cmd/mw
"$bundle/mw" version --json
```

The version output must name `$rev`. To ship the Help deck, copy the seven files `index.html`, `manual.jpg`, `poster.jpg`, `story.mp4`, `story.vtt`, `story.txt` and `Mainworks.pptx` from a reviewed [story](../scripts/story/README.md) build into `$bundle/help-deck/`. Add `architecture.mp4`, `architecture.vtt` and `architecture.txt` only as a complete set. Nothing else may be in the bundle.

```sh
cd "$bundle"
sha256sum mw help-deck/* > SHA256SUMS   # without a deck: sha256sum mw > SHA256SUMS
sha256sum SHA256SUMS
```

Record the manifest digest and `$rev` in the change record, separately from the bundle. Copy the bundle directory to the host, for example with `scp -r`, into a directory owned by the service user. Install `scripts/mw-upgrade` from the same reviewed revision outside the transfer directory, such as `/opt/mainworks/bin/mw-upgrade`.

## 2. Pause, drain and back up

With the project's environment loaded, run `./mw pause` and wait until `./mw state` shows no item with an owner or lease and nothing in `merged` or `released`. The script refuses otherwise. It reads the same answer from the live `/api/state`.

Save the private database before any change. The script never touches it.

```sh
pg_dump -Fc -f "/srv/backups/mw-PROJECT-$(date +%Y%m%d%H%M).dump" "$MW_DATABASE_URL"
```

Also keep a copy of the project JSON, bare repository and recovery directory as in [operations](operations.md#4-upgrade-this-pilot).

**Database compatibility.** V3 creates missing ledger tables at startup and does not drop or rewrite them. Compare the schemas before upgrading.

```sh
git diff OLD_REVISION "$rev" -- v3/internal/ledger/ledger.go v3/internal/ledger/project.go
```

If the `schema` constant and the stored JSON fields are unchanged, the previous binary can read anything the new one writes while paused, and `rollback` is enough. Otherwise rehearse the upgrade and rollback on a copy restored from the dump (`pg_restore -d DISPOSABLE_URL FILE`) first, and roll back such an upgrade only together with that rehearsed database restore.

Mainworks 3.1.6 adds a nullable `agent` column to `mw3_events` at startup. It holds the harness and model recorded for each Builder and Code Reviewer assignment. Earlier binaries do not read it, so a paused rollback from 3.1.6 needs no database restore. Values recorded by 3.1.6 stay in place, and assignments made by an earlier binary read as unknown.

Mainworks 3.1.8-dev changes only the dashboard: the Factory Delivery dials rename Queued to Test queue and split each nonempty stage into running and waiting work items. The ledger schema, stored JSON fields and API responses are unchanged, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater treats it like any release: it installs the bundle only when `mw version --json` reports a strictly newer patch on the same channel, and it never replaces the same version.

Mainworks 3.1.9-dev is also dashboard-only. It adds two optional fields to shared dashboard events (`tests` and `private_qa`, both omitted when empty) and rewrites the Factory activity labels. The ledger schema and the stored JSON of `mw3_work` and `mw3_events` are unchanged, so the previous binary reads anything it writes and `rollback` alone is enough; `mw state` output gains the same optional fields and keeps its raw log detail.

Mainworks 3.1.9-dev also adds an optional generated component map for Product → Architecture. The dashboard reads the file named by `MW_ARCHITECTURE_MAP` only when it is set and adds the read-only `/api/architecture` endpoint. A configured `productArchitecture` still takes precedence. To fill the tab for a migrated project, follow [Generate the component map from main](operations.md#generate-the-component-map-from-main) after upgrading.

Mainworks 3.1.10-dev is optional in every part and changes no stored data. `mw flow-audit [-apply]` is an optional Lead audit that reads the actual test code on this revision and reports, per configured user journey, either no-gap or concrete uncovered scenarios; with `apply` it plans ordinary briefs that pass every usual gate. Its answer is a judgement, never verified coverage: neither file names nor model answers are proof. `mw coverage [-apply]` compares the test files each flow declares in the feature map with the committed tree of main and, with `apply`, plans one ordinary test-writing goal per flow with missing files. It never checks out or runs repository code, and a present file is not evidence that a test passes.

Mainworks 3.1.10-dev also adds required suite evidence to the pre-merge gate: when `MW_REQUIRED_SUITES` (a JSON array of suite IDs) and `MW_SUITE_RESULTS` (a path for the receipt) are both set, `mw-gate` runs the declared suites and writes one receipt naming the revision and each suite's verdict. The ordinary Test Runner, Code Reviewer and Validator gates still decide all work; validator proof receipts for a flow are separate and are not satisfied by test files.

Mainworks 3.1.11-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.10-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch.

Mainworks 3.1.12-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.11-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch.

Mainworks 3.1.13-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.12-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.14-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.13-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.15-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.14-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.16-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.15-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.18-dev lets two batches progress through testing, review and validation together by default. Only the first can publish. If it fails, the next batch is checked again against the corrected base. The default needs no policy change. `mw loop` and `mw drain` start ten workers by default, or one worker per test lane when the project configures more than ten lanes; an explicit `mw loop -workers 1` keeps the original serial behavior. An omitted `TestLanes` keeps the existing policy key, so no queued work is skipped on upgrade. Let active assignments finish before replacing the coordinator. Before downgrading, drain the ordered queue and restore any explicitly changed test lane setting with the current binary. See [ordered merge queue](batching.md).

Mainworks 3.1.17-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.16-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.19-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.18-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.20-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.19-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.22-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.21-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.23-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.22-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.24-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.23-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.25-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.24-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.27-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.26-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.28-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.27-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.29-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.28-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.30-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.29-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.31-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.30-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.32-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.31-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.33-dev is a same-major patch release. It changes no stored data, so the previous binary reads anything it writes and `rollback` alone is enough. The automatic updater installs it wherever a 3.1.32-dev installation runs: it treats it like any release on the same channel and applies the bundle when `mw version --json` reports a strictly newer patch. It never replaces the same version, never downgrades and never crosses between the `-dev` and stable channels.

Mainworks 3.1.34-dev is a same-major patch release. The automatic updater upgrades 3.1.33-dev to 3.1.34-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.33-dev.

Mainworks 3.1.35-dev is a same-major patch release. The automatic updater upgrades 3.1.34-dev to 3.1.35-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.34-dev.

Mainworks 3.1.36-dev is a same-major patch release. The automatic updater upgrades 3.1.35-dev to 3.1.36-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.35-dev.

Mainworks 3.1.37-dev is a same-major patch release. The automatic updater upgrades 3.1.36-dev to 3.1.37-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.36-dev.

Mainworks 3.1.38-dev is a same-major patch release. The automatic updater upgrades 3.1.37-dev to 3.1.38-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.37-dev.

Mainworks 3.1.39-dev is a same-major patch release. The automatic updater upgrades 3.1.38-dev to 3.1.39-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.38-dev.

Mainworks 3.1.40-dev is a same-major patch release. The automatic updater upgrades 3.1.39-dev to 3.1.40-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.39-dev.

Mainworks 3.1.41-dev is a same-major patch release. The automatic updater upgrades 3.1.40-dev to 3.1.41-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.40-dev.

Mainworks 3.1.42-dev is a same-major patch release. The automatic updater upgrades 3.1.41-dev to 3.1.42-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.41-dev.

Mainworks 3.1.43-dev is a same-major patch release. The automatic updater upgrades 3.1.42-dev to 3.1.43-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.42-dev.

Mainworks 3.1.44-dev is a same-major patch release. The automatic updater upgrades 3.1.43-dev to 3.1.44-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.43-dev.

Mainworks 3.1.45-dev is a same-major patch release. The automatic updater upgrades 3.1.44-dev to 3.1.45-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.44-dev.

Mainworks 3.1.46-dev is a same-major patch release. The automatic updater upgrades 3.1.45-dev to 3.1.46-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.45-dev.

Mainworks 3.1.47-dev is a same-major patch release. The automatic updater upgrades 3.1.46-dev to 3.1.47-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.46-dev.

Mainworks 3.1.48-dev is a same-major patch release. The automatic updater upgrades 3.1.47-dev to 3.1.48-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.47-dev.

Mainworks 3.1.49-dev is a same-major patch release. The automatic updater upgrades 3.1.48-dev to 3.1.49-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.48-dev.

Mainworks 3.1.50-dev is a same-major patch release. The automatic updater upgrades 3.1.49-dev to 3.1.50-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.49-dev.

Mainworks 3.1.51-dev is a same-major patch release. The automatic updater upgrades 3.1.50-dev to 3.1.51-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.50-dev.

Mainworks 3.1.52-dev is a same-major patch release. The automatic updater upgrades 3.1.51-dev to 3.1.52-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.51-dev.

Mainworks 3.1.53-dev is a same-major patch release. The automatic updater upgrades 3.1.52-dev to 3.1.53-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.52-dev.

Mainworks 3.1.54-dev is a same-major patch release. The automatic updater upgrades 3.1.53-dev to 3.1.54-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.53-dev.

Mainworks 3.1.55-dev is a same-major patch release. The automatic updater upgrades 3.1.54-dev to 3.1.55-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.54-dev.

Mainworks 3.1.56-dev is a same-major patch release. The automatic updater upgrades 3.1.55-dev to 3.1.56-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.55-dev.

Mainworks 3.1.57-dev is a same-major patch release. The automatic updater upgrades 3.1.56-dev to 3.1.57-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.56-dev.

Mainworks 3.1.58-dev is a same-major patch release. The automatic updater upgrades 3.1.57-dev to 3.1.58-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.57-dev.

Mainworks 3.1.59-dev is a same-major patch release. The automatic updater upgrades 3.1.58-dev to 3.1.59-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.58-dev.

Mainworks 3.1.60-dev is a same-major patch release. The automatic updater upgrades 3.1.59-dev to 3.1.60-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.59-dev.

Mainworks 3.1.61-dev is a same-major patch release. The automatic updater upgrades 3.1.60-dev to 3.1.61-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. This patch changes no stored data, so `rollback` alone is enough to restore 3.1.60-dev.

Mainworks 3.1.62-dev is a same-major patch release. The automatic updater upgrades 3.1.61-dev to 3.1.62-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions.

Mainworks 3.1.63-dev is a same-major patch release. The automatic updater upgrades 3.1.62-dev to 3.1.63-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.63-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.62-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.64-dev is a same-major patch release. The automatic updater upgrades 3.1.63-dev to 3.1.64-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.64-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.63-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.65-dev is a same-major patch release. The automatic updater upgrades 3.1.64-dev to 3.1.65-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.65-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.64-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.66-dev is a same-major patch release. The automatic updater upgrades 3.1.65-dev to 3.1.66-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.66-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.65-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.67-dev is a same-major patch release. The automatic updater upgrades 3.1.66-dev to 3.1.67-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.67-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.66-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.68-dev is a same-major patch release. The automatic updater upgrades 3.1.67-dev to 3.1.68-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.68-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.67-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.69-dev is a same-major patch release. The automatic updater upgrades 3.1.68-dev to 3.1.69-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.69-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.68-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.70-dev is a same-major patch release. The automatic updater upgrades 3.1.69-dev to 3.1.70-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.70-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.69-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.71-dev is a same-major patch release. The automatic updater upgrades 3.1.70-dev to 3.1.71-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.71-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.70-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.72-dev is a same-major patch release. The automatic updater upgrades 3.1.71-dev to 3.1.72-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.72-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.71-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.73-dev is a same-major patch release. The automatic updater upgrades 3.1.72-dev to 3.1.73-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.73-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.72-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.74-dev is a same-major patch release. The automatic updater upgrades 3.1.73-dev to 3.1.74-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.74-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.73-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.75-dev is a same-major patch release. The automatic updater upgrades 3.1.74-dev to 3.1.75-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.75-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.74-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.76-dev is a same-major patch release. The automatic updater upgrades 3.1.75-dev to 3.1.76-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates to 3.1.76-dev, apply the same pause, drain, backup and ledger schema comparison described below for 3.1.75-dev. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.77-dev is a same-major patch release. The automatic updater upgrades 3.1.76-dev to 3.1.77-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.78-dev is a same-major patch release. The automatic updater upgrades 3.1.77-dev to 3.1.78-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.79-dev is a same-major patch release. The automatic updater upgrades 3.1.78-dev to 3.1.79-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.80-dev is a same-major patch release. The automatic updater upgrades 3.1.79-dev to 3.1.80-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.81-dev is a same-major patch release. The automatic updater upgrades 3.1.80-dev to 3.1.81-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.82-dev is a same-major patch release. The automatic updater upgrades 3.1.81-dev to 3.1.82-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.83-dev is a same-major patch release. The automatic updater upgrades 3.1.82-dev to 3.1.83-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.84-dev is a same-major patch release. The automatic updater upgrades 3.1.83-dev to 3.1.84-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.85-dev is a same-major patch release. The automatic updater upgrades 3.1.84-dev to 3.1.85-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.86-dev is a same-major patch release. The automatic updater upgrades 3.1.85-dev to 3.1.86-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.87-dev is a same-major patch release. The automatic updater upgrades 3.1.86-dev to 3.1.87-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.88-dev is a same-major patch release. The automatic updater upgrades 3.1.87-dev to 3.1.88-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.89-dev is a same-major patch release. The automatic updater upgrades 3.1.88-dev to 3.1.89-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.90-dev is a same-major patch release. The automatic updater upgrades 3.1.89-dev to 3.1.90-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.91-dev is a same-major patch release. The automatic updater upgrades 3.1.90-dev to 3.1.91-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.92-dev is a same-major patch release. The automatic updater upgrades 3.1.91-dev to 3.1.92-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.93-dev is a same-major patch release. The automatic updater upgrades 3.1.92-dev to 3.1.93-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.94-dev is a same-major patch release. The automatic updater upgrades 3.1.93-dev to 3.1.94-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.95-dev is a same-major patch release. The automatic updater upgrades 3.1.94-dev to 3.1.95-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.96-dev is a same-major patch release. The automatic updater upgrades 3.1.95-dev to 3.1.96-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.97-dev is a same-major patch release. The automatic updater upgrades 3.1.96-dev to 3.1.97-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.98-dev is a same-major patch release. The automatic updater upgrades 3.1.97-dev to 3.1.98-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.99-dev is a same-major patch release. The automatic updater upgrades 3.1.98-dev to 3.1.99-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.100-dev is a same-major patch release. The automatic updater upgrades 3.1.99-dev to 3.1.100-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.101-dev is a same-major patch release. The automatic updater upgrades 3.1.100-dev to 3.1.101-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.102-dev is a same-major patch release. The automatic updater upgrades 3.1.101-dev to 3.1.102-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.103-dev is a same-major patch release. The automatic updater upgrades 3.1.102-dev to 3.1.103-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.104-dev is a same-major patch release. The automatic updater upgrades 3.1.103-dev to 3.1.104-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.105-dev is a same-major patch release. The automatic updater upgrades 3.1.104-dev to 3.1.105-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.106-dev is a same-major patch release. The automatic updater upgrades 3.1.105-dev to 3.1.106-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.107-dev is a same-major patch release. The automatic updater upgrades 3.1.106-dev to 3.1.107-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Mainworks 3.1.108-dev is a same-major patch release. The automatic updater upgrades 3.1.107-dev to 3.1.108-dev when `mw version --json` reports the strictly newer patch on the same `-dev` channel. It never replaces the same version, downgrades, switches between `-dev` and stable channels or crosses major versions. Before enabling automatic updates, pause, drain, back up and compare the ledger schemas and stored fields as described below. Use `rollback` (section 6) after a completed upgrade or `recover` (section 7) for an interrupted one, together with the rehearsed database restore if the schema or stored fields changed.

Before enabling automatic updates to 3.1.62-dev, pause, drain and back up as described above. Compare the installed and target revisions of `internal/ledger/ledger.go`, `internal/ledger/findings.go` and `internal/ledger/project.go` under `v3/`. Opening the ledger can create `mw3_builder_watch`, `mw3_findings` and `mw3_finding_deliveries` and update an existing findings schema. If the schema or stored fields differ, rehearse the upgrade and rollback on a restored copy of the database first. While paused and idle, use `rollback` (section 6) to restore the previous files after a completed upgrade. For an interrupted upgrade with a pending record, use `recover` (section 7). Neither command reverses database changes. If the schema or stored fields changed, roll back only together with the rehearsed database restore.

Interactive QA can now choose an isolated scenario and starting page with `qa-interactive-wrapper.cjs --scenarios FILE --fixtures DIR`. It is optional and changes no stored data, schema or project policy. Wrappers that use `--path` behave as before, so `rollback` alone is enough. Replace `qa-interactive.cjs` and `qa-interactive-wrapper.cjs` together and follow [Choose a scenario and starting page](qa.md#choose-a-scenario-and-starting-page).

Browser QA can now complete forms and multi-step journeys. It changes no stored data, so `rollback` alone is enough. The optional project settings `InteractiveSteps` and `InteractiveMinutes` default to 8 steps and 10 minutes and never enter the project policy key, because they bound spend, not a check. **Factory → Settings** shows them under Browser QA limits, and `/api/settings` gains the additive fields `interactive_qa`, `interactive_steps` and `interactive_minutes`. An existing operator wrapper keeps working unchanged, because it runs `qa-interactive-wrapper.cjs` with the same arguments and the engine passes the limits in its environment. Copy `qa-interactive.cjs` and `qa-interactive-wrapper.cjs` from the same release into `/opt/mainworks/qa` together. An older pair still works with the new engine but stays at eight steps with only click, scroll and viewport actions, so keep `InteractiveSteps` at 8 or more until both are replaced. The new driver also opens the preview at 1280 by 800 pixels instead of 1440 by 900, and visible settings and upgrade docs describe the wider 1280 viewport, so existing evidence links stay valid. Before installing the bundle, run `go test ./internal/runner -run TestInteractivePackagedUpgrade` on the build host: it runs the released wrapper through an unchanged operator wrapper and checks a 12-step journey is archived. After the upgrade run `./mw qa-setup`, then `node v3/tests/qa-interactive.cjs` and `node v3/tests/qa-interactive-wrapper.cjs` on the QA host, and let a `[UX]` item reach validation. The limits need no pause or drain: when a run stops at a limit, raise `InteractiveSteps` in the project file, restart `mw loop`, and run `mw qa-retry`.

The trusted candidate worker is upgraded separately from the engine with `scripts/mw-candidate-worker`, which installs, preflights, rolls back and recovers the worker under its own root. It never downloads anything or touches the transfer directory or the units above, so an engine upgrade here neither updates nor requires the candidate worker; follow [candidate worker](candidate-worker.md) for that installation.

The dashboard `ScenarioProducer` is also installed outside the transfer directory and is not replaced by this script. This engine passes `MW_DEADLINE` to candidate runs, so an upgraded producer waits for the shared test slot within the assignment deadline. Upgrade the producer separately as in [Check the V3 dashboard from a separate process](operations.md#check-the-v3-dashboard-from-a-separate-process).

## 3. Dry run

Run from the transfer directory as the user that owns both units. Use the dashboard's loopback port.

```sh
cd /srv/mainworks/PROJECT
/opt/mainworks/bin/mw-upgrade plan --project PROJECT --port 18754 \
  --bundle "/srv/incoming/mw-$rev" --manifest "/srv/incoming/mw-$rev/SHA256SUMS" \
  --manifest-sha256 MANIFEST_DIGEST --revision "$rev"
```

The plan checks that the directory is private, both units are loaded and active and run `./mw` from here, the prod unit serves the given port with `./dashboard.env`, and the project is paused with no outstanding work. It verifies the manifest digest, that the bundle holds exactly the listed regular files with matching hashes and complete deck sets, and that the bundle's `mw version --json` reports the revision. It prints the intended change and leaves the installation unchanged. It creates the private `.mw-upgrade/` directory for its lock.

## 4. Apply

Repeat the command with `apply` in place of `plan`. After the same checks the script

1. saves `./mw` and `./dashboard.env` under `.mw-upgrade/backup-TIME-ID/` (mode 0700) and atomically writes the private pending record `.mw-upgrade/pending.json` before anything is stopped,
2. stops the Coordinator unit, then the dashboard unit,
3. atomically replaces `./mw` with the checked copy and, for a deck, moves it to the private `help-decks/REVISION/` and sets only `MW_HELP_DECK` in `./dashboard.env`,
4. starts both units and waits until both are active, `/api/version` reports the new revision, `/api/state` is still paused and idle and `/help/deck/` serves the supplied deck,
5. renames the pending record to `.mw-upgrade/last.json`, which marks the upgrade complete.

Every other line of `./dashboard.env`, the project file, credentials and the paused state are preserved. If any step fails, the script restores both files, restarts both units, verifies the previous revision, files the pending record as `failed.json` in the backup and exits 1. Exit 3 means restoration also failed. The pending record and backup stay in place. Inspect `systemctl --user status`, fix the cause and run `recover` as in section 7.

## 5. Verify

```sh
systemctl --user is-active mw3-prod-PROJECT mw3-coordinator-PROJECT
curl -s http://127.0.0.1:18754/api/version
curl -s http://127.0.0.1:18754/api/state | jq '.paused'
```

Open `/help` and follow the presentation link when a deck was supplied. Review the Activity list. Resuming work is a separate operator decision with `./mw resume`.

The first start of the upgraded engine runs the core documents check: it reads approved main through Git for `AGENTS.md`, the Product document, `docs/DESIGN.md` and `docs/SECURITY.md` and, when one is missing or over its limit, files one docs-only work item in this installation's own ledger. The startup output says what was found and filed. A missing document never blocks claiming, testing, review, merge or release, and no provider runs for the check. See [the automatic core documents check](migration.md#the-automatic-core-documents-check) for the operator view (`mw docs`), the opt-out and the `mw extend-docs` Guidance acceptance.

With the project's environment loaded, run `./mw qa-setup` to check browser QA readiness for the upgraded binary. It is read-only and changes no policy. See [Check readiness](qa.md#check-readiness).

Interactive QA scenarios can now declare `expect`, a trusted visible element with optional text and a minimum count that the fixture must render before any model session. A miss, a redirect or a slow preflight stops as a fixture setup failure that names the scenario and invokes no model. It changes no stored data, schema or project policy, and scenarios without `expect` run as before, so `rollback` alone is enough. Replace `qa-interactive.cjs` and `qa-interactive-wrapper.cjs` together and follow [Preflight the rendered state](qa.md#preflight-the-rendered-state).

## 6. Roll back

While the project is still paused and idle, run

```sh
cd /srv/mainworks/PROJECT
/opt/mainworks/bin/mw-upgrade rollback --project PROJECT --port 18754
```

Rollback requires the files installed by the last `apply` to be unchanged and the dashboard to serve that revision. It stops both units, restores the saved `./mw` and `./dashboard.env`, starts both units and verifies the previous revision and the paused state. Edits to `dashboard.env` made after the upgrade block rollback. Reapply them afterwards. Backups and `help-decks/` stay in place until you remove them. If the schema changed, do not rely on rollback alone. Follow the rehearsed database restore.

## 7. Recover an interrupted upgrade

If `apply` was killed, lost its session, the host restarted during it, or it exited 3, `.mw-upgrade/pending.json` remains. Its presence means the upgrade did not finish. A finished upgrade leaves only `last.json`. While the pending record exists, `plan`, `apply` and `rollback` refuse. Do not resume the project. The units may be stopped, half started or running a new dashboard that does not answer, so recovery never needs the new dashboard to answer. Run

```sh
cd /srv/mainworks/PROJECT
/opt/mainworks/bin/mw-upgrade recover --project PROJECT --port 18754
```

Recovery takes no bundle. Before it stops or starts anything it checks that

- the record names this project and port, and the backup is a private directory whose files still match the recorded digests,
- `./mw` and `./dashboard.env` each match either the saved or the installed digest,
- both units exist and run `./mw` from here, and each is active, inactive or failed rather than changing state,
- when the dashboard unit is active and answers `/api/state`, the project is paused with no item holding an owner or lease and nothing in `merged` or `released`, and the dashboard serves the saved or the installed revision,
- when the dashboard does not answer, the Coordinator is not running the saved `./mw`, because its work could not be checked. A new dashboard that cannot start does not block recovery: its Coordinator started from the installed `./mw` under the same paused ledger.

Any failed check exits 1 and changes nothing. Pause and drain as in section 2, or inspect the files by hand, then run `recover` again. If the saved files already run in both active units and the dashboard reports paused and idle, for example because `apply` was killed before its first stop or an earlier recovery finished its restart, recovery stops nothing and only files the record as `backup-*/recovered.json`. Otherwise it stops both units, restores the exact saved `./mw` and `./dashboard.env` with their modes, starts both units, verifies the previous revision and the paused, idle state and then files the record. A repeated `recover` refuses because nothing is pending. If recovery itself is interrupted or exits 3, fix the cause and run it again: it accepts files it already restored. It never resumes work or changes the pause, never touches the database, runs no daemon and leaves `help-decks/` in place. If the new revision may have changed the schema, follow the rehearsed database restore as for rollback.

A killed `apply` can also leave a private `.mw-upgrade/stage-*` directory with the unpacked bundle. The next `plan`, `apply` or `recover` removes it while holding the lock.

## Test the script

From `v3/`, run the disposable check. It uses a fake `systemctl` and a local fake dashboard and touches no real unit. It also kills `apply` and `recover` around each stop, file swap, start and record publication, uses a new dashboard that never answers, checks that recovery refuses an unpaused or busy project and an unanswerable previous Coordinator without stopping anything, retires a record without disruption when the saved files already run, restores the saved files otherwise, refuses mismatched files and another installation, removes stale stage directories and refuses a repeated run. It prints `mw-upgrade checks passed` on success.

```sh
python3 tests/mw-upgrade.py
```

## Feature discovery

Mainworks adds `mw discover`, which asks the configured Lead to propose missing features, user journeys and test and case links for `MW_FEATURE_MAP`. It adds no database table or stored ledger field, so `rollback` alone is enough. Proposals stay in a private file until accepted. After upgrading, follow [feature discovery](discovery.md#upgrade).
