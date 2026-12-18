# Reading Product → Quality

For an overview of each validation stage and what it records, see [Validation and evidence](factory.md#validation-and-evidence).

- **Test cases** lists one row per imported case. Search by name, ID or category. Filter by type and result, then page through 20, 40 or 80 cases at a time. The date identifies the historical snapshot.
- **Current checks** lists the observations required by work in this project and its configured browser suites. Expand a check to read shared evidence, see the revision and open the work item. A suite verdict covers the whole job.
- **Validation history** shows attempts, failures and outcomes over a selected period. A change can fail an automated run and later reach Live. This time range only affects history.

The project file selected by `MW_FEATURE_MAP` can include `proofNames` (a map from proof key to readable label) and `browserSuites` (an array of objects with `name` and `description`). These are display fields. Only shared evidence supplies a named result. A grouped test job cannot tell us which individual test failed.

## Feature flows

Product → Features can show how people use each feature. Add `flows` to an entry in the `featureMap` of the file selected by `MW_FEATURE_MAP`. Each flow has a `name`, ordered `steps` a person performs, the observable `expected` result and the exact `proofs` a Validator receipt must name.

```json
{
  "featureMap": [
    {
      "name": "Invoices",
      "url": "/invoices",
      "workIDs": [7],
      "flows": [
        {
          "name": "Download an invoice",
          "steps": ["Sign in as a customer", "Open Invoices", "Select Download on the latest invoice"],
          "expected": "A PDF of that customer's invoice downloads",
          "proofs": ["invoice-download", "invoice-owner"]
        }
      ]
    }
  ]
}
```

Operator setup:

1. List the V3 work that delivers the flow in `workIDs`. Nothing is matched by title, feature number or stage.
2. Require the same proof names on that work so its Validator receipts record them. Names must match exactly.
3. Restart `mw serve`. A missing or duplicate flow name, a blank step, a blank or padded proof name, or a flow proof named `dashboard-http` or `e2e:served-head` stops the dashboard from loading the map.

Each feature card lists its flows in expandable sections with the steps, expected result, required proofs and separate Candidate and Live results labelled with the receipt revision. **Product → Quality** shows a summary of the same results above the views.

A flow passes in an environment only when the latest Validator verdict for one linked work item in that environment is a pass for the item's current revision that names every required proof. Results read:

- **Passed** · every proof is recorded on the current revision.
- **Missing proof** · the receipt omits at least one named proof. The missing names are listed.
- **Stale** · the receipt names an earlier revision than the work's current candidate.
- **Latest check failed** · the most recent validation in that environment failed.
- **Untested** · no validation verdict in that environment since the latest test run or base change.
- **No work linked** or **No proofs named** · the map does not supply what a pass needs. Features without flows show **No user flows defined**.

Scope: flows read existing explicit links and shared receipts from `/api/state`. Work stages, browser suite verdicts, imported V2 history and generic readiness checks such as `dashboard-http` and `e2e:served-head` never count. Observations appear only where the receipt shares them. Others read **Observation not shared**. Flows add no database, gate or test run. To exercise the page, start `mw serve` with `MW_FEATURE_MAP=$PWD/tests/product.json` and run `MW_URL=http://127.0.0.1:PORT node tests/flows.cjs`.

## Bringing over V2 cases

Use a trusted restored V2 checkout with its original dependencies and a read-only DATABASE_URL for the restored database. Set `MW_PROJECT` to the destination V3 project file so the snapshot is bound to its bare repository path. From that checkout run the following with the actual repository and backup time.

```sh
node --import tsx /path/to/v3/scripts/export-cases.mjs OWNER/REPO 2026-12-13T22:19:36Z > cases.json
```

Review the exported titles and IDs for the dashboard audience. Set `repository` in the project feature map to the same OWNER/REPO. The dashboard withholds mismatched snapshots. Set `MW_CASE_ARCHIVE` to the absolute path of that file and restart the V3 dashboard. Repeat for each new snapshot. Omit the variable for projects without an archive.

When the checkout contains `src/architecture/extract.ts` and `MW_ARCHITECTURE_MAP` names the dashboard's generated map, the same export also refreshes Product → Architecture from the bound repository's main. Its status goes to stderr so cases.json stays unchanged. Without the extractor a one-line notice on stderr says the map was left unchanged. See [Generate the component map from main](operations.md#generate-the-component-map-from-main).

Open **Product → Quality**. Select **Test cases** to search the imported results. The page opens with E2E selected when repository cases are available. All cases includes registry and historical entries without definitions. Search names, IDs or categories. Failing uses the latest result. Flaky uses V2's own classification. Pass rates exclude skipped and withdrawn runs. The snapshot supplies historical summaries only. It never runs a case, approves a change or supplies V3 evidence.

With the server running and MW_CASE_ARCHIVE set to the exported snapshot, run `MW_URL=http://127.0.0.1:18977 node tests/archive.cjs EXPECTED_CASE_ID` using the actual server address and Playwright. This compares every exported result with the HTTP response and exercises the filters.

### Pilot verification on December 14

A separate Chromium run against the local V3 server used the restored Mainworks export from December 13 at 22:19 UTC. The HTTP response matched 775 exported entries including 666 repository E2E cases. Searching for `account-availability-one-authority` displayed its recorded Passed verdict. The E2E filters returned five latest failures and 49 flaky cases. This checks historical reporting. It does not rerun those cases against V3. The disposable invoice gate uses a separate project without access to this archive.

For `--work`, record the source repository and digest together **at backup time**. In the trusted legacy server environment, use the installed CLI and a new private backup path. This example assumes a Docker server with the CLI in its working directory.

```bash
set -eo pipefail
umask 077
docker exec -i "$SOURCE_SERVER" node --input-type=module - bin/mainworks.mjs "$REMOTE_BACKUP" < scripts/backup-receipt.mjs > receipt.json
docker exec "$SOURCE_SERVER" cat "$REMOTE_BACKUP" > ledger.backup
gzip -dc ledger.backup | node internal/migrate/backup.mjs --history > source.json
export MW_SOURCE_IDENTITY="$PWD/source.json"
export MW_SOURCE_RECEIPT="$PWD/receipt.json"
```

Use cat instead of gzip for plain backups. Protect both files. Restore this exact backup in isolation before running the exporter above with --work. The receipt must be independent of the manifest. For preexisting backups use an original source record linking repository, digest and takenAt. Without that record omit work. The reader verifies the digest before writing the date and work fields. The exporter compares the receipt, manifest and restored fields. Architecture labels are ignored. This optional dashboard export is separate from V1 migration. Mainworks itself can add --include-seeded with --work to retain built-in cases after a rename recognized by that release’s isReleaseRepository function.

## Read a work item's evidence

Open **Factory → Work**, select the item and read **Validation results**. Candidate and live checks have separate verdicts. **View screenshot** opens the image shared for that exact attempt. A passing text check can have no screenshot. Expand **Activity** to see previous attempts, including why a change returned for rework.

For the read-only dashboard, set MW_ACTIVITY_FILE to an operator-reviewed JSON file outside the checkout. Use one file per installation. Key entries by event ID from private `mw state`. Copy the work ID, actor, action and revision exactly. Restart the dashboard after replacing the file. Example entries follow.

```json
{
  "32": {"work_id":7,"actor":"Code Reviewer","action":"failed","revision":"REVISION","summary":"A second customer could still download the invoice."},
  "46": {"work_id":7,"actor":"Validator","action":"passed","revision":"REVISION","screenshot":"/evidence/46.png"}
}
```

The example assumes a reverse proxy serves `/evidence/` from a directory of approved images on the same origin. The built-in dashboard does not host files at that path. When using a separate image server, supply its full HTTPS URL. Open the link from a dashboard browser and confirm it returns the expected image.

Live screenshots require a passed Live check and a matching revision in the served revision receipt, even without named proofs. Failed or interrupted Live checks can still carry explanations. An expected revision alone cannot identify the deployment shown in a screenshot.

Publish only reviewed images on a server accessible to the same audience. Use a unique URL for each run. Never use a feature preview or a later screenshot as proof of an earlier run. A missing summary falls back to the failed step and a pointer to the private log. The private operator can inspect the original command output with `mw state | jq '.events[] | select(.work_id == 7 and .action == "failed")'`. These display notes cannot change a verdict.

### Publish screenshots from the dashboard itself

Start `mw serve` with `MW_PUBLIC_SCREENSHOTS` set to a dedicated directory of reviewed images. Never point it at the QA archive. Name each PNG `EVENT-WORK-REVISION.png` with the event ID, work ID and full revision from private `mw state`. List the names of passed validations, including automated ones without an AI verdict:

```sh
mw state | jq -r '.events[] | select(.actor == "Validator" and .action == "passed" and .revision != "") | "\(.id)-\(.work_id)-\(.revision).png"'
```

Copy the reviewed image itself to that name, for example `cp shot.png "$MW_PUBLIC_SCREENSHOTS/46-7-REVISION.png"`. Do not use a symlink. The next refresh shows a thumbnail and **View screenshot** in Factory and Product → Quality. Select the thumbnail to open the full image. No restart is needed.

The dashboard serves a file at `/screenshots/NAME` only when it names a recorded Validator pass of that exact revision and is a regular PNG file stored directly in that directory. A live pass also needs the same served revision. Symlinks, files that do not start with the PNG signature and any other name return 404, and the directory is never listed. A screenshot from MW_ACTIVITY_FILE takes precedence for the same event.
