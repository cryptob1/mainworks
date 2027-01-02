# Product principles

Mainworks coordinates AI coding agents that work on the same software project. It is open source and runs on the owner's own infrastructure ([README.md](../README.md)). V3, the Go coordinator in `v3/`, is the current local pilot; the V2 TypeScript coordinator is documented in [README-v2.md](../README-v2.md).

Build and test rules are in [AGENTS.md](../AGENTS.md), visual and code standards in [DESIGN.md](DESIGN.md), and trust boundaries in [SECURITY.md](SECURITY.md).

## Who it is for

- **The owner** describes the change they want and keeps exactly three decisions: goals and priorities, money and accounts, and credentials for people. [AGENTS.md](../AGENTS.md) calls this person the human operator; [v3/docs/operations.md](../v3/docs/operations.md#1-plan-the-work) says the Owner supplies priorities, accounts and budget.
- **The agents.** The Lead turns a goal into tasks and says how to tell when each is done, Builders write code in separate branches and a Code Reviewer checks each change against the request ([README.md](../README.md)). The Test Runner, Validator, Merge writer and Deployer take the later stages ([v3/docs/contract.md](../v3/docs/contract.md)).
- **Dashboard readers** who can see the project. They get a read-only view ([operations.md](../v3/docs/operations.md#3-use-the-right-interface)).

## What it must do for them

1. Turn a goal into tracked work. Repeating an identical goal or plan returns the existing work instead of a duplicate ([operations.md](../v3/docs/operations.md#1-plan-the-work)).
2. Test each change together with the latest code before merge ([README.md](../README.md); stage table in [contract.md](../v3/docs/contract.md)).
3. Require an independent review before merge. A Code Reviewer never uses an alias that built the item ([operations.md](../v3/docs/operations.md#sharing-accounts-across-projects-on-one-coordinator)).
4. Publish one proposed merge at a time in merge order, and only while main still matches the tested base ([contract.md](../v3/docs/contract.md)).
5. Count a change as Live only after the deployed app serves the tested revision and passes its check ([factory.md](../v3/docs/factory.md#validation-and-evidence)).
6. Tell the Builder which check failed and why, so it can try again ([README.md](../README.md); [factory.md](../v3/docs/factory.md#why-a-check-failed)).
7. Show every stage, wait reason and result in one dashboard ([factory.md](../v3/docs/factory.md)).
8. Survive interruption without losing work: state and history in PostgreSQL, submitted commits in Git, and expiring assignments that fence late results ([contract.md](../v3/docs/contract.md#what-survives-a-failure)).

## Principles that decide trade-offs

- Presidential UX first (owner decision, 2027-01-01): design every screen as if the user were the President of the United States with a large staff of assistants; the product gathers the data, does the analysis and prepares the decision, and the user only decides. The full wording and the eight rules are stated once in [DESIGN.md](DESIGN.md) and shipped in the engine; every Mainworks screen and every app a Mainworks factory builds holds to it.
- Build the simplest thing that meets the criteria; prefer deleting code; no gates for hypothetical cases ([AGENTS.md](../AGENTS.md)).
- Autonomy by default: agents act without asking on everything outside the owner's three decisions ([AGENTS.md](../AGENTS.md)).
- Evidence over claims. Missing evidence proves neither success nor a defect ([AGENTS.md](../AGENTS.md)). A successful exit alone cannot satisfy named proofs ([operations.md](../v3/docs/operations.md#5-require-specific-observations)). A candidate pass never stands in for the live check ([factory.md](../v3/docs/factory.md#example-candidate-and-live-proof)). A test file that exists is not a passing test ([quality.md](../v3/docs/quality.md#test-coverage-from-flows)).
- Requirements stay fixed: never weaken a task's requirements to make its implementation pass ([AGENTS.md](../AGENTS.md)).
- An infrastructure fault is not a defect. Exit 75 stops for retry and a moved main requeues the item without a defect ([contract.md](../v3/docs/contract.md)).
- The testing queue stays a hybrid of cheap checks before merge and broad checks on the merged snapshot; read "Choosing a testing queue" in [AGENTS.md](../AGENTS.md) before changing it.

## What it deliberately does not do

- No operation sets a task directly to approved or live, and there is no client-controlled lifecycle-state endpoint ([AGENTS.md](../AGENTS.md); [operations.md](../v3/docs/operations.md#2-dispatch-and-recover)).
- It never creates an account, buys access or raises a limit ([operations.md](../v3/docs/operations.md#talk-to-the-project-lead)).
- The shared dashboard changes nothing and never shows raw logs, reviewer text or observations ([factory.md](../v3/docs/factory.md#read-the-activity)).
- It never upgrades itself ([operations.md](../v3/docs/operations.md#read-the-version-and-last-update)) and does not discover hosts ([factory.md](../v3/docs/factory.md)).
- It never infers priorities: approved goals run in file order ([operations.md](../v3/docs/operations.md#approved-goals-for-an-idle-factory)).
- It does not steer a running agent session; late findings reach the next request ([operations.md](../v3/docs/operations.md#hand-late-review-findings-to-the-next-builder-and-reviewer)).
- Imported V2 records stay inert and never count toward verified or live changes ([contract.md](../v3/docs/contract.md); [operations.md](../v3/docs/operations.md#6-bring-the-project-map)).
- The pilot does not measure model judgment, browser screenshots or throughput ([contract.md](../v3/docs/contract.md)).

## Observable behaviours an end-to-end check should confirm

`TestFreshAndUpgradedInstallations` covers most of these with fixture adapters ([quality.md](../v3/docs/quality.md#verify-fresh-and-upgraded-installations)).

- A goal becomes planned work, and the same goal again creates nothing new.
- A Code Reviewer rejection returns the item to rework, main does not move, and the next revision receives the reason in `MW_REASON`.
- An accepted change passes tests, review, candidate validation, merge, deployment and the live check, and its candidate and live records show the same revision ([README.md](../README.md), change #5982).
- The Validator catches behaviour the tests miss before merge. In the invoice pilot a second customer first received another customer's bytes, then HTTP 403 with zero bytes after rework ([contract.md](../v3/docs/contract.md)).
- While paused, `mw drain` assigns, runs and spends nothing.
- One project's state and pages never show another project's work.
- Every dashboard page works at 390 and 1280 px with no horizontal scroll ([AGENTS.md](../AGENTS.md)).

## Open questions for the owner

- Which generation do these principles target? [AGENTS.md](../AGENTS.md) describes the V2 `mainworks` CLI and npm commands, while [README.md](../README.md) presents V3 as the pilot to start with.
- Is the product for one owner on one trusted Linux host, or also for teams sharing a Coordinator? The sources describe only the former.
- Are there target numbers, such as verified changes live per hour? [AGENTS.md](../AGENTS.md) lists what to track but sets no targets.
- The Project guide reads lowercase `docs/product.md` and `docs/design.md` ([operations.md](../v3/docs/operations.md#project-guide)). Should these files use those names?
