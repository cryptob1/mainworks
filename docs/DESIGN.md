# Design principles

## First principle: Presidential UX (owner decision, 2027-01-01)

Presidential UX: design every screen as if the user were the President of the United States with a large staff of assistants. The product is the staff: it gathers the data, does the analysis and prepares the decision. The user only decides. The goal is the least possible cognitive load and the easiest possible decision.

This is the first principle of Mainworks's own product and design documents and of every app a Mainworks factory builds, including the apps of existing Mainworks users. The shipped engine carries the same text as the standard design principle (v3 `internal/design`); this section quotes it and a shipped test fails when the copy drifts. The eight rules:

1. Lead with the decision. The first thing on a screen is what needs deciding and the recommended answer; evidence sits one level down, one click away.
2. One screen, one decision, most important first. No hunting, no dashboards that make the user work out what matters.
3. Bring the data to the user. Pre-fill, summarise and state the "so what". Never ask for something the system can find out itself.
4. Few choices. A recommended default plus at most two or three alternatives, each with its consequence in one line.
5. Plain language. No jargon, internal identifiers or raw logs; numbers come with their context (against what, since when, good or bad).
6. Exceptions only. Routine success is not reported; interrupt the user only for a decision or a real risk.
7. Every screen answers three questions at a glance: what needs my decision, what do you recommend, what happens if I say yes.
8. No dead ends. State is always known, the next step is always offered, and a decision can be undone where that is possible.

Example of the principle on Mainworks's own dashboard (its own audit item): the Factory tab leads with what needs the owner's decision — an attention row naming the held work and the recommended next step — instead of a list of raw stage events (rules 1, 2 and 7). A project upgrade that has not yet adopted the principle gets exactly one work item in its own ledger to add it to `docs/DESIGN.md` and audit its main screens; see [operations](../v3/docs/operations.md) and `mw design-principle`.

Concrete rules that make work here look like it belongs, each with an example from this repository. Product intent is in [PRODUCT.md](PRODUCT.md), trust boundaries in [SECURITY.md](SECURITY.md), and build and test commands in [AGENTS.md](../AGENTS.md).

## Copy and tone

The UX standard in [AGENTS.md](../AGENTS.md) is the base rule. In practice:

- State in plain words. Example: an agent is Available, Busy, Exhausted, Unavailable or Unknown ([v3/docs/factory.md](../v3/docs/factory.md)).
- One sentence naming the cause and the next step. Example: "Testing failed because the change did not compile; a Builder will rework the change." ([factory.md](../v3/docs/factory.md#why-a-check-failed))
- Never state what is not known. Example: a missing start reads **Start time not recorded** rather than an estimate, and queued work shows no estimated start time ([factory.md](../v3/docs/factory.md)).
- A problem says what to do. Example: a missing or unreadable architecture map shows what to do instead of an empty page ([operations.md](../v3/docs/operations.md#generate-the-component-map-from-main)).
- Primary view first, detail behind a control. Example: Activity shows the first 10 characters of a revision and keeps full revisions under **Revision and assignment details** ([factory.md](../v3/docs/factory.md#read-the-activity)).
- Identifying text never reaches shared views. Example: an alias that looks like an email address or host name appears as Agent 1, Agent 2 ([operations.md](../v3/docs/operations.md#name-the-project-and-review-agent-setup)).

## States

- Every list and panel has a written empty state. Example: Live activity reads **Idle** ([factory.md](../v3/docs/factory.md#watch-live-activity)) and Test cases reads **No imported cases.** ([quality.md](../v3/docs/quality.md#verify-fresh-and-upgraded-installations)).
- Unknown is its own state, never shown as healthy or zero. Example: a host that cannot be read appears offline rather than idle, and missing health never counts as capacity ([factory.md](../v3/docs/factory.md)).
- A failure stays visible until it is resolved. Example: a failed live check remains Released with the reason visible ([contract.md](../v3/docs/contract.md)).

## Layout and accessibility

- Every page works at 390 and 1280 px with no horizontal scroll ([AGENTS.md](../AGENTS.md)). Example: the header version line wraps on narrow screens instead of truncating ([operations.md](../v3/docs/operations.md#read-the-version-and-last-update)).
- Text keeps at least 4.5:1 contrast in the light and dark themes. Example: the Lead page instructions, checked by `v3/tests/owner.cjs` ([operations.md](../v3/docs/operations.md#talk-to-the-project-lead)).
- Everything works from the keyboard. Example: an Agents row opens with Enter or Space on its chevron, and open rows and focus persist through refresh ([factory.md](../v3/docs/factory.md#assign-build-and-review-roles)).
- Use native, labelled controls. Example: **Group by** is a labelled select ([quality.md](../v3/docs/quality.md#group-cases-by-feature-and-user-flow)) and the selected Factory tab carries `aria-current="page"` ([factory.md](../v3/docs/factory.md#tab-views-and-loading)).
- No flash of the wrong view. Example: a deep link to `/factory?tab=machines` never shows the Delivery pipeline first ([factory.md](../v3/docs/factory.md#tab-views-and-loading)).
- Each page has a browser check at narrow and wide widths. Example: `v3/tests/flows.cjs` checks grouping, keyboard access and links at 320 and 1440 px ([quality.md](../v3/docs/quality.md#operational-checks)).

## Where code belongs (V3)

- Entry points live in `v3/cmd/mw`, ledger state in `v3/internal/ledger`, dispatch and stages in `v3/internal/runner`, the dashboard in `v3/internal/dashboard` and trusted wrappers in `v3/scripts`. Example: `mw flow-audit` is `v3/cmd/mw/flowaudit.go` with its ledger side in `v3/internal/ledger/flowaudit.go`. Root `src/` holds the V2 TypeScript code, such as `src/install/` ([AGENTS.md](../AGENTS.md)).
- Ledger changes are transactional, append history and enforce principal identity and lease epochs ([AGENTS.md](../AGENTS.md)). Example: each accepted state change writes its history in the same transaction ([contract.md](../v3/docs/contract.md#what-survives-a-failure)).
- External I/O stays outside coordination transactions ([AGENTS.md](../AGENTS.md)). Example: Git and deployments run outside the database transaction, and the Merge writer checks ancestry after an interruption ([contract.md](../v3/docs/contract.md#what-survives-a-failure)).
- Project-specific work runs through operator-controlled executables outside the repository, named by absolute path. Example: `Planner` and `LeadFollowUp` ([operations.md](../v3/docs/operations.md#lead-setup)).
- Adapters report through exit codes and files, not prose: 0 success, 1 defect, 75 temporarily unavailable ([contract.md](../v3/docs/contract.md#what-survives-a-failure)). Example: the review launcher never mines reason text for a verdict ([operations.md](../v3/docs/operations.md#recover-a-malformed-or-contradictory-reviewer-reply)).
- Model output is strict JSON and unknown fields are rejected. Example: the planner's stdout must be one JSON array ([operations.md](../v3/docs/operations.md#1-plan-the-work)).
- Reading and writing use separate listeners. Example: `mw serve` is read-only and only `mw operator` registers `POST /api/agents/roles` ([factory.md](../v3/docs/factory.md#assign-build-and-review-roles)).

## Naming

- V3 settings are `MW_*` environment variables and PascalCase project keys. Example: `MW_PROJECT`, `TestLanes`, `BuilderAccounts` ([operations.md](../v3/docs/operations.md)). The V2 CLI is `mainworks` with `MAINWORKS_*` settings ([AGENTS.md](../AGENTS.md)).
- Role names are fixed: Lead, Builder, Test Runner, Code Reviewer, Validator, Merge writer, Deployer. Example: the Testing stage keeps the ledger key `verifying` ([contract.md](../v3/docs/contract.md); [factory.md](../v3/docs/factory.md#reading-the-stages)).

## Tests and documents

- V3 Go tests use real Git repositories and disposable PostgreSQL, required with `MW_REQUIRE_DATABASE_TESTS=1`. Example: the flow audit tests ([operations.md](../v3/docs/operations.md#audit-user-journeys-for-missing-tests)). V2 test helpers are in [AGENTS.md](../AGENTS.md).
- Script tests are picked up by filename pattern. Example: `v3/tests/*.py` and `v3/tests/*.mjs` in `v3/tests/suites.json`.
- A V3 procedure lives in `v3/docs/` and ends with the command that tests it. Example: the sections of [operations.md](../v3/docs/operations.md) that close with "To test, run".
- Link instead of copying text. Example: `v3/internal/docchecks/doclinks_test.go` checks relative links and anchors in the planning guide and in these core documents.

## Open questions for the owner

- Tests check pages at 390 and 1440 px ([operations.md](../v3/docs/operations.md#lead-setup)), while [AGENTS.md](../AGENTS.md) names 390 and 1280 px. Which widths are required?
- [AGENTS.md](../AGENTS.md) calls README.md the only user documentation page, yet V3 keeps its guides in `v3/docs/`. Does that rule cover V3?
- The dashboard help opens a Mainworks design guide with numbered decisions ([operations.md](../v3/docs/operations.md#6-bring-the-project-map)). Which one wins when it and this file disagree?
