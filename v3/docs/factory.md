# Following work in Factory

**Delivery** opens at `/factory`. Select a dial to see the work at that stage. The name below the dial tells you which role handles the work. The count includes items waiting for that role. Open **Inspect work & replay** to follow one change through its history.

**Machines** opens at `/factory?tab=machines`. The gauges include load from all projects. Switching tabs retains the work, stage and replay position in the URL. Machine readings always describe the present. Freeze display pauses updates on that page while the factory continues running.

## Reading the stages

| Stage | Role | What happens |
| --- | --- | --- |
| Ready | Builder | Work waits for its prerequisites and a free Builder. |
| Building | Builder | A Builder prepares a commit. |
| Queued | Test Runner | The commit waits for a turn against the current main. |
| Testing | Test Runner | Automated checks run on the proposed merge. |
| Review | Code Reviewer | An independent reviewer compares the change with the requirements. |
| Validation | Validator | The Validator checks the candidate before merge. |
| Approved | Merge writer | The writer checks the base and advances main. |
| Merged | Deployer | The Deployer publishes the revision. |
| Released | Validator | The Validator checks the installed revision. |

**Live** counts changes that passed the deployed check. **Rework** sends findings back to a Builder. A held item needs attention before it can proceed. Open the Mainworks architecture guide for a walkthrough of each stage.

Independent Builders can overlap. The automated path tests one integration at a time per repository. See [dispatch and recovery](operations.md) for worker counts and dependencies.

## Finding current and archived work

Open **Factory → Work**. Current items appear first. Use All work to narrow the list to current or archived items or an original stage. Selecting a dial or replaying events shows only the current pipeline. The date is the backup time. Search a key such as GY-42, a title or a goal. The filters combine. As in Product → Quality, choose 20, 40 or 80 rows per page and use Previous and Next to browse. Choose **No goal recorded** to find ungrouped work. V2 stages keep their original meanings. Done includes closed work, so use V3 Delivery to check current releases.

The optional archive adds read-only metadata to the same list. It never schedules a job or supplies current delivery evidence. To include it, add `--work` to the [case export](quality.md) for a trusted, isolated V2 restore. Review the titles and goal labels for your audience before enabling it on a private dashboard. The work endpoint shares the archive’s repository checks and exposes only keys, titles, goal labels, source stages and the snapshot time. Full records remain in the private migration archive.

### Inspect change impact

In Product → Architecture, select a component. Follow **Used by** to see its direct callers. Indirect callers are grouped by the shortest number of dependency links to the selected component. **Depends on** shows what the selected component calls. Only configured links appear.

Assigned work and items that need attention appear beside component names. Open an unfinished item to inspect its activity. Expand linked changes to browse their latest updates, newest first. A date describes the work item’s last update. The diagram shows the current configured dependencies.

The required check count covers distinct proof names on available linked items. Open a work item to see the evidence. A live check applies to that change and does not measure code coverage.
