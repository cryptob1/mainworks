# Upgrade a paused V3 installation

`scripts/mw-upgrade` replaces the engine, and optionally the Help deck, in one legacy V3 transfer directory on a trusted Linux host. Use it when the directory holds a regular `./mw` and `./dashboard.env` and two systemd user units run that binary: `mw3-prod-PROJECT.service` (`mw serve`) and `mw3-coordinator-PROJECT.service`. Symlink-managed installations use `mw-release` instead, see [rollout](rollout.md).

The script plans by default. `apply` and `rollback` are explicit. It never resumes work, switches writers, deploys an application, changes project policy, edits the database, downloads anything or updates itself. It touches only the two matching units, `./mw`, `./dashboard.env`, the private `.mw-upgrade/` directory and, for a deck, `help-decks/REVISION/`.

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

The trusted candidate worker is upgraded separately from the engine with `scripts/mw-candidate-worker`, which installs, preflights, rolls back and recovers the worker under its own root. It never downloads anything or touches the transfer directory or the units above, so an engine upgrade here neither updates nor requires the candidate worker; follow [candidate worker](candidate-worker.md) for that installation.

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

1. saves `./mw` and `./dashboard.env` under `.mw-upgrade/backup-TIME-ID/` (mode 0700),
2. stops the Coordinator unit, then the dashboard unit,
3. atomically replaces `./mw` with the checked copy and, for a deck, moves it to the private `help-decks/REVISION/` and sets only `MW_HELP_DECK` in `./dashboard.env`,
4. starts both units and waits until both are active, `/api/version` reports the new revision, `/api/state` is still paused and idle and `/help/deck/` serves the supplied deck.

Every other line of `./dashboard.env`, the project file, credentials and the paused state are preserved. If any step fails, the script restores both files, restarts both units, verifies the previous revision and exits 1. Exit 3 means restoration also failed. Then inspect `systemctl --user status` and restore from `.mw-upgrade/backup-*` by hand.

## 5. Verify

```sh
systemctl --user is-active mw3-prod-PROJECT mw3-coordinator-PROJECT
curl -s http://127.0.0.1:18754/api/version
curl -s http://127.0.0.1:18754/api/state | jq '.paused'
```

Open `/help` and follow the presentation link when a deck was supplied. Review the Activity list. Resuming work is a separate operator decision with `./mw resume`.

With the project's environment loaded, run `./mw qa-setup` to check browser QA readiness for the upgraded binary. It is read-only and changes no policy. See [Check readiness](qa.md#check-readiness).

## 6. Roll back

While the project is still paused and idle, run

```sh
cd /srv/mainworks/PROJECT
/opt/mainworks/bin/mw-upgrade rollback --project PROJECT --port 18754
```

Rollback requires the files installed by the last `apply` to be unchanged and the dashboard to serve that revision. It stops both units, restores the saved `./mw` and `./dashboard.env`, starts both units and verifies the previous revision and the paused state. Edits to `dashboard.env` made after the upgrade block rollback. Reapply them afterwards. Backups and `help-decks/` stay in place until you remove them. If the schema changed, do not rely on rollback alone. Follow the rehearsed database restore.

## Test the script

From `v3/`, run the disposable check. It uses a fake `systemctl` and a local fake dashboard and touches no real unit.

```sh
python3 tests/mw-upgrade.py
```

## Feature discovery

Mainworks adds `mw discover`, which asks the configured Lead to propose missing features, user journeys and test and case links for `MW_FEATURE_MAP`. It adds no database table or stored ledger field, so `rollback` alone is enough. Proposals stay in a private file until accepted. After upgrading, follow [feature discovery](discovery.md#upgrade).
