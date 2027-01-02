# Presidential UX audit

Audit of the main dashboard screens against the Presidential UX rules in [DESIGN.md](../docs/DESIGN.md) (owner decision, 2027-01-01). Screens in order of how often they are used: the decision each serves, the rule it breaks today with evidence (dashboard files under `v3/internal/dashboard/`), and the smallest change that would fix it. Plain statements, no scores. Every finding below is filed as a work item at the end, most used screen first; nothing is redesigned here.

| Screen | Decision it serves | Breaks today (evidence) | Smallest fix |
|---|---|---|---|
| Overview (`/overview`, reports.html) | Where do I steer next | Rule 1: the Needs attention · Now panel lands in `#report` after the Delivered panel — `root.append(outcomes)` (Delivered) runs before `root.append(decisions)`, and `#lead-chat`/`#operator` are hidden on this page (`$('lead-chat').hidden=page!=='lead'`, `enableOperator()` only for `/lead` and `/product/guide`) | Render the Needs attention panel before the Delivered panel [W1] |
| Lead (`/lead`, reports.html) | What to tell the Lead, and what work to add | Rule 3: the Add a standalone task form (`#operator`, shown on `/lead` and `/product/guide`) asks "Feature number (0 for none)" — a raw integer identifying a Mainworks design decision, not a product capability (header comment in product.js; factory.html labels the value **Guide decision**); rule 3: reaching the Lead is a three-step list ending in "run `mw lead`" (`#lead-herdr`); rule 5: "Older tabs may be named Mainworks master" | Replace the raw feature number input with named options or omit it when unmapped [W2]; make the Herdr action the only visible step, fold the terminal fallback into Details [W3]; one plain sentence [W4] |
| Factory Delivery (`/factory`, factory.html) | Is delivery moving; what is blocked | Rule 7: the hold recommendation lives only in the inspector, not under the strip; rule 5: "Inspect work & replay" is internal wording | Copy the one-line hold note under the strip [W5]; rename to "Inspect work" [W6] |
| Factory Work (`/factory?tab=work`, factory.html) | Which item needs hold, unhold or retry | Rule 1: `renderTickets` sorts the list by `stamp(a.updated_at)`, and a blocked item appears only as "· Blocked" appended to its stage badge (`w.hold`, read from the item live and replay-computed in `inspectWork`), so blocked items are found by scanning a list ordered by last update | Sort `wait='attention'` items first [W7] |
| Product (`/product`, features.go, reports.html) | Is the product what I asked for | Rule 3: features and checks are listed with no "so what"; rule 6: Quality lists routine passing runs | One-line "what shipped last" above the list [W8]; collapse routine passing runs behind a count [W9] |
| Releases (`/releases`, reports.html) | Is it safe to keep shipping | Rule 8: a failed install row shows the failure but no next step | Give failed rows the hold-style one-line next step [W10] |
| Factory Agents (`/factory?tab=agents`, factory.html) | Do I need to change crew capacity | Rule 3: `#agent-summary` reports raw counts ("N configured · x Busy · y Available") with no conclusion, so the owner works out whether capacity is fine; rule 5: "Shared registry" (`#pool-registry`) in the Pools and setup details | State the conclusion (capacity fine or which pool is short) in `#agent-summary` [W11]; rename to "Account registry" [W12] |
| Factory Settings (`/factory?tab=settings`, factory.html) | Are the limits right | Rule 5: two visible labels are internal config names — "Machines file" and "TestRunner" (while `#limit-machines` already reads "✓ Configured"; `#limit-runner` reads Allowed hosts / Coordinator); rule 4: the QA planner (`#qa-planner`) takes free-form numbers | Use plain labels for the two limits [W13]; mark the pre-filled (`#qa-reset`) values recommended [W14] |
| Factory Machines (`/factory?tab=machines`, factory.html) | Is a host about to fail | Rule 6: routine CPU/memory readings for healthy hosts are always shown | One summary line for healthy hosts, expand only offenders [W15] |
| Performance (`/performance`, reports.html) | None today — that is the finding | Rule 2/8: "See how often changes ship and how long they take" but no decision and no next step | Open with the number against target and link to Factory Settings [W16] |

Work items, most used screen first:

1. Overview: render the Needs attention · Now panel before the Delivered panel in `#report`.
2. Lead: replace the standalone-task raw "Feature number (0 for none)" input with named options (or omit it when unmapped).
3. Lead: make the Herdr action the only visible step; fold the `mw lead` fallback into Details.
4. Lead: replace the workspace/tab wording with one plain sentence.
5. Factory Delivery: surface the one-line hold recommendation under the strip.
6. Factory Delivery: rename "Inspect work & replay" to "Inspect work".
7. Work tab: sort attention items first in the list rendered by `renderTickets`.
8. Product: add a one-line "what shipped last" summary above the feature list.
9. Product: collapse routine passing runs in Quality behind a count, expanding on demand.
10. Releases: add the one-line next-step sentence to failed release rows.
11. Agents: in `#agent-summary`, state the conclusion — capacity is fine, or which pool is short — instead of raw counts.
12. Agents: rename "Shared registry" to "Account registry".
13. Settings: replace the "Machines file" and "TestRunner" labels with plain names.
14. Settings: mark the pre-filled QA values as recommended in the labels.
15. Machines: summarise healthy hosts in one line; expand CPU/memory detail only for offenders.
16. Performance: open with throughput against target and link to the place to change it.
