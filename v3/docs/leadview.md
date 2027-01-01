# The sandboxed Lead view

A Lead chat runs in a network sandbox. It can read the repository but not the
project database, so before this view it either had no factory visibility or
silently returned success while its database connections were denied. The Lead
view is a minimal project-scoped read-only snapshot of factory status, recent
events and single work items, written as plain files the Lead can read.

## How it works

- The project setting `LeadView` names one directory outside the repository.
- Every `mw` command for the project that opens the ledger captures the
  snapshot twice: once before the command runs, so the view exists and is
  fresh while it works, and once after it finishes, so the view carries the
  command's own change (`mw add`, `mw step`, `mw run`, `mw resume`, ...). The
  long-running commands `mw loop`, `mw serve` and `mw operator` also recapture
  every 30 seconds while they work (`MW_LEADVIEW_INTERVAL` shortens this for
  tests and tight operator loops; values below one second are ignored). Each
  snapshot carries a `captured_at` timestamp, and a capture older than the
  snapshot already on disk is discarded, so concurrent commands — including
  concurrent `mw` processes — can never regress the view: the freshness check
  and the final rename share one exclusive file lock in the view directory.
- The snapshot is the shared dashboard projection, further stripped: raw
  runner output (including the failure detail dashboards keep for operators),
  hold notes, attention text, the private Lead plan and its bookkeeping,
  account and model assignments, QA bookkeeping, agent records and queue
  reasons beyond the recorded dispatch facts are dropped from both events and
  work items. At most the 100 most recent events are kept. The directory is
  created with mode 0700 and the snapshot is written 0600 through a unique
  temporary file and an atomic rename, so other local users read nothing and
  readers never see a half-written file.
- The Lead reads it with no database, no Git and no network:

```sh
mw lead-view [-max-age SECONDS] status
mw lead-view events
mw lead-view item ID
```

- The reader opens no connection at all. It rejects missing, corrupt, stale
  (older than five minutes by default), future-dated (more than two minutes
  ahead of the reading clock), wrong-project and foreign-format snapshots
  with a nonzero exit and one actionable line. It never claims success
  without data.

## Setup

The view directory must be a canonical absolute path outside the repository.
The setup validates the path, keeps every unrelated project setting including
unknown fields, preserves the file mode, never silently overwrites a configured
value and writes a rollback backup before it replaces the file:

```sh
mw lead-view-setup -dir /var/lib/mainworks/leadview
mw lead-view-setup          # read-only readiness report, nonzero while unusable
```

`LeadView` is a view location, not delivery policy. It stays out of the project
key, so it can be wired at any time and no pause is needed. Any `mw` command
for the project captures the first snapshot; rerun one whenever the readiness
report says the snapshot is missing, stale or otherwise unusable. The report
applies the same five-minute staleness limit the Lead-side reader applies, so
it never calls a snapshot ready that the reader would reject.

The view works on every V3 project the coordinator itself accepts, including
upgraded installations that run under an approved legacy isolated full-gate
policy (`MW_LEGACY_ISOLATED_POLICY`). Plain project loading rejects such
projects by design, so the Lead view commands load the project the way the
running coordinator does and grant no capability beyond reading files. On
such a project the Lead's environment must carry the same
`MW_LEGACY_ISOLATED_POLICY` value as the coordinator: without it even the
read-only `mw lead-view` commands refuse the project, exactly as coordinator
startup does. If you see "set MW_PROJECT to the project JSON file" from
`mw lead-view` on a legacy isolated project, export that variable for the
Lead sandbox as well.

## Repair

The reader's error says what to do. In every case the answer is one coordinator
command, for example `mw state`, which recaptures the snapshot atomically in
the current format before and after it runs. This also repairs a snapshot a
wrong clock dated into the future: readers reject such a file outright, and
the next coordinator refresh replaces it instead of dropping the new capture,
so the view can never silently freeze. After an upgrade to a newer snapshot
layout the old file is rejected by format version until that recapture
happens; downgrading `mw` likewise refuses the newer file until the older
binary recaptures it. Restarting the coordinator loses nothing: the next
command or the next periodic tick recaptures the view from the ledger.

## Rollback

To unwire the view, restore the backup written beside the project file
(`project.json.lead-view-setup.bak`) while nothing else changed, or remove the
`LeadView` key from the project file. The view directory and its snapshot hold
only shared dashboard data and can be deleted at any time. Isolation, operator
authority and every write gate are untouched: the Lead gains read-only files
and nothing else.

## Verification

`v3/scripts/verify-v3` runs the Lead view tests with verbose output on the
provisioned host, with `MW_REQUIRE_DATABASE_TESTS=1` so a missing disposable
PostgreSQL fails instead of skipping:

```sh
cd v3
env -u MW_DATABASE_URL -u MW_PROJECT -u MW_LEGACY_ISOLATED_POLICY MW_REQUIRE_DATABASE_TESTS=1 \
  go test -v -count=1 ./internal/leadview
env -u MW_DATABASE_URL -u MW_PROJECT -u MW_LEGACY_ISOLATED_POLICY MW_REQUIRE_DATABASE_TESTS=1 \
  go test -v -count=1 ./internal/runner -run '^TestLoadViewApprovedLegacyIsolated$'
env -u MW_DATABASE_URL -u MW_PROJECT -u MW_LEGACY_ISOLATED_POLICY MW_REQUIRE_DATABASE_TESTS=1 \
  go test -v -count=1 ./cmd/mw -run '^(TestLeadView[A-Za-z]*|TestRunWithoutArgumentsPrintsUsage)$'
```

The script requires an executed `--- PASS` line for each named test, including
`TestLeadViewServesSandboxedLead` (the real coordinator, two disposable
projects, a connection-denied Lead, restarts and the format-2 upgrade), refuses
any `--- SKIP` and requires an `ok` line for each package. A missing line exits
75, never a pass.
