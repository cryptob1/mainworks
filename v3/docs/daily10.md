# Daily 10

Daily 10 teaches operators how their own application works, one question at a time. A compact `Daily 10 · n/10` button sits in the header of every dashboard view: Overview, Product, Factory, Lead, Performance, Releases, the Mainworks guide pages, the private Lead conversation and the archive review listener. It never opens by itself, never interrupts factory controls and stays separate from delivery and approval.

## How questions are made

`mw loop` runs a background side agent once a minute. When today has no set, it checks out the current main revision into a disposable directory and runs the trusted adapter in `MW_DAILY10_ADAPTER` there, with the same guidance environment the Lead planner gets. It asks once per day, also on days when main did not change. Concurrent loops share a lock, so only one asks. HTTP requests use cached questions and never start a model.

Dashboard listeners check cited documents against the [Project guide](operations.md#project-guide) catalog on approved main. A source such as `docs/product.md:12` opens `/product/guide?doc=docs%2Fproduct.md` only when the set matches main and the listener can show that document. Shared viewers do not receive unapproved Markdown or configured guidance paths. Other safe source references remain plain text. The private archive listener serves cached questions without document links.

The adapter receives `MW_ADAPTER_MODE=daily-10`, `MW_REVISION` and one JSON request on stdin with `day`, `revision`, `previous_revision`, `changed_paths`, `recent_changes` (commit subjects), `guidance`, `avoid` (recent questions and every question of the set being replaced, to avoid repeats), `count` and `instruction`. It prints one object and nothing else:

```json
{"questions":[{"question":"...","options":["...","...","..."],"answer":0,"explanation":"...","sources":["src/app.js:12"]}]}
```

Mainworks keeps a set only when every check passes:

- exactly 10 distinct questions, none of them a question in `avoid`, each with 3 or 4 options that differ after ignoring case and spacing, in any order, and `answer` the zero-based index of one of them. Yesterday's set and the set a forced run replaces are on that list, so they cannot come back
- 1 to 3 sources per question, each a file on that revision and, with `:line`, a line inside that file. Lines are numbered as an editor numbers them: in a four-line file that ends with a newline `:4` is accepted and `:5` is rejected. Files of any size are counted from the blob, never skipped
- no source such as `.env`, keys, certificates or names with secret, credential, password or token
- short plain text in the question, every option and the explanation, without code blocks, secret values, private paths such as `/home/` or `/srv/`, `MW_` settings or prompt text

Sources are checked with `git cat-file` on the bare repository. Project code is never executed.

## Approved guides

`guidance` lists the default guidance files (`AGENTS.md`, `CLAUDE.md`, `README.md`, `CHANGELOG.md`, `docs`) followed by the project's configured `Guidance` paths from the project file, each once and only when it exists on the revision. This holds with or without a documentation review.

Set `MW_DOCS_STATUS` to the absolute path of a private JSON file from the documentation review, `{"revision":"<full main revision>","documents":[{"path":"docs/notes.md","status":"reviewed","reason":"..."}]}`, as the documentation audit writes it. Mainworks uses it only when `revision` is exactly the revision being taught. Without the file, when it is malformed or when it names another revision, Daily 10 makes the code-backed questions described above, unchanged.

With a review at the same revision:

- documents with status `reviewed`, which the documentation audit writes, or `current` for hand-written files, that are files on that revision reach the adapter as `guides`, with an instruction to prefer them for topics and for what recent changes mean for operators. Every other status, such as `needs-review`, `missing`, `unknown`, `stale` or `conflict`, and an approved path that is not a file go to `exclude` and leave `guidance`
- a question that cites an excluded document rejects the set
- a question that cites an approved guide, or any other Markdown or plain-text document including one the review does not list, must also cite a code or test file, not Markdown or plain text, on the same revision. A guide alone never proves an answer, an unlisted document never gets a link, and a review for another revision than the checked out one rejects the set
- each `conflict` is reported once to the private `mw loop` log, with its path and revision but never its reason. The private cache keeps the path and a digest of the reason, so the same conflict is not proposed again. Nothing is queued: the operator decides in maintenance
- the adapter is still asked once per run, for exactly ten questions, and the score works as before

A source that is an approved guide is cached with its blob and the link `/product/guide?doc=<encoded repository path>`. The dashboard removes links and blobs by default, so a legacy install never shows a broken link. A listener with the shared document reader serves `dashboard.Daily10HandlerLinked`, which keeps a link only while the reader still shares that path at exactly that blob. Blobs are never served. The browser turns a source into a link only when it starts with `/product/guide?doc=`. The shared document reader is coordinated separately.

One generation, from checkout to the last check, is bounded by `MW_DAILY10_TIMEOUT` (a Go duration, default `10m`). A hung adapter is stopped at the limit, so the lock is released and other loops carry on. When the adapter fails, times out or a check fails, Mainworks records the failed day, keeps the previous set and shows it with its date. It never invents questions. `mw loop` retries a failed day after an hour. `mw daily10` retries at once.

## Set up

1. Install a trusted adapter that calls your approved model account. Use a dedicated executable, not the Lead planner, so this mode stays opt-in and uses the account and privacy settings you already approved for that account.
2. Set `MW_DAILY10_ADAPTER` to its absolute path and `MW_DAILY10_FILE` to an absolute private cache path outside the repository, for example `/srv/mainworks/PROJECT/daily10.json`. Mainworks writes it with mode 0600 beside a `.lock` file. Optionally set `MW_DAILY10_TIMEOUT`.
3. Restart `mw loop`, or run `mw daily10` once. `mw daily10 show` prints what the dashboard serves.
4. Start `mw operator` with `MW_DAILY10_FILE` set. The shared `mw serve` dashboard serves Daily 10 only with `MW_SHARE_DAILY10=1`, like other shared data. The archive review listener reads `MW_DAILY10_FILE` from its own environment.

When to expect the button:

- Without `MW_DAILY10_FILE`, or on `mw serve` without `MW_SHARE_DAILY10=1`, the button stays hidden.
- With `MW_DAILY10_FILE` set but before the first set is made, the button shows `Daily 10 · 0/10` and opens to "Questions for today are not ready yet", or "could not be made" after a failed day.
- With an earlier set and no set for today, it shows that set with its date.

Daily 10 respects `mw pause`. Without `MW_DAILY10_ADAPTER` nothing runs. The dashboard serves questions, options, answers, explanations, source paths and the revision, and guide links only where the listener authorizes them. It never serves the request, raw source, the adapter output, failure details, blobs or reported conflicts.

## Answers

Answers stay in this browser's local storage, per dashboard host, day and revision, across navigation and dashboard refreshes. The first answer counts and cannot be changed. When storage is blocked, answers last until the page closes. Skip moves on, the numbered buttons revisit any question, Close or Escape returns to the header and the score lists every miss with its answer.

## Upgrade

Daily 10 adds no database table and no ledger field, so rollback needs no restore. Fresh and upgraded installations set the variables above. Deleting the cache forgets the history used to avoid repeats.

## Test

```sh
cd v3
go test -count=1 -run 'TestDaily10' -v ./cmd/mw ./internal/dashboard ./internal/guide
MW_REQUIRE_BROWSER_TESTS=1 CHROMIUM=/usr/bin/chromium go test -count=1 -run 'TestDaily10Browser' -v ./cmd/mw
MW_DAILY10_REAL=1 MW_URL=http://127.0.0.1:18752 MW_USER=operator MW_PASS=<temporary password> node tests/daily10.cjs
```

`TestDaily10DocsReview` and `TestDaily10DocsDays` cover the documentation review offline with a fake adapter: `reviewed`, `current`, `needs-review`, `stale`, `unknown`, `missing`, conflicting and secret-named documents, a review for another revision and a malformed file, a guide without code, a stale or conflicting citation, links stored only with their blob, project `Guidance` in the request with and without a review, one adapter call per run, a conflict reported once across runs without its reason, and the fallback. `TestDaily10DocsUnlisted` checks that a document the review does not list never proves an answer alone and gets no link. `TestDaily10GuidancePaths` checks that project `Guidance` joins the default guidance once. `TestDaily10GuideLinks` checks that the dashboard serves links only through an authorizing reader and never serves blobs or conflicts. The mocked `tests/daily10.cjs` checks at 1440 and 390 pixels that an approved guide source renders as a link and any other link value stays text.

`TestDaily10Days` uses a disposable Git repository and a deterministic offline adapter whose questions depend only on the `avoid` list of each request. It needs no database: a stand-in replaces the ledger pause switch, which `mw loop` passes itself. It covers pause, the first day, a repeat on the same day, an unchanged next day with two concurrent loops, a failing adapter that keeps the dated set, the retry backoff, a forced retry, recovery with changed paths and an adapter that tries to bring back the set it replaces. Every successful run checks that the request avoided the replaced set and recent questions and that the new set repeats none of them. `TestDaily10HangingAdapter` stops an adapter that never answers. `TestDaily10Lines` and `TestDaily10QuestionChecks` cover line numbers at the end of a file, files without a final newline, empty and large files, duplicate options anywhere in the list, unsafe option text, source references and the rejection of the previous set.

`TestDaily10Browser` serves the dashboard and guide pages of this build on a local test server and runs `tests/daily10.cjs` in Chromium at 1440 and 390 pixels. It needs node, Playwright and a Chromium it can launch: `CHROMIUM` like the other browser checks, else a system Chromium on `PATH`, else the browser Playwright downloaded. It first launches that browser once, is skipped when it cannot and fails instead when `MW_REQUIRE_BROWSER_TESTS=1`. It checks that each width prints `Daily 10 passed ...`. Every run of `tests/theme.cjs` also runs the mocked `tests/daily10.cjs` with the same browser, so the browser suite prints both `Daily 10 passed answer, feedback, resume, score and storage states at` lines beside the theme lines.

`tests/daily10.cjs` mocks `/api/daily10` with a fixed set by default and checks answer, feedback, the locked first answer, skip, revisit, Escape, resume after navigation, score with misses, blocked storage, stale, empty and disabled states, and the button on every dashboard page. With `MW_DAILY10_REAL=1` it uses the listener's real cache, produced by `mw daily10`, and checks answer, feedback with source and revision, resume and score.
