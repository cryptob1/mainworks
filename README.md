# Mainworks

**A self-hosted software factory for AI coding agents.**

Give a swarm of coding agents one goal. Mainworks coordinates parallel builds, tests each proposed merge, requires independent review, and verifies the deployed code.

[Try the demo](#try-the-demo) · [Connect your agents](v3/docs/operations.md) · [How it works](v3/docs/factory.md) · [Apache 2.0](LICENSE)

![Without Mainworks, scattered warriors follow tangled paths. With Mainworks, a Roman legion advances in formation.](docs/media/agent-swarm.png)

| Without Mainworks | With Mainworks |
| :--- | :--- |
| You juggle agent sessions and branches. | Builders work in parallel on assigned tasks. |
| You chase down failures and relay the logs. | The builder gets the failed check and can try again. |
| You piece together what shipped. | One history connects the task, review, merge, and live check. |

## Try the demo

**Can Bob download Alice’s invoice?** The first change passes its tests and code review. Then Mainworks tries the download as Bob. He gets Alice’s invoice. Validation blocks the merge.

The scripted V3 demo needs Linux, Go 1.25+, recent Git, Python 3, and an empty PostgreSQL database. **No model account or GitHub write access required.** Set `MW_DATABASE_URL` to a disposable database in your shell before you start. Mainworks creates its own tables.

```sh
git clone https://github.com/cryptob1/mainworks.git
cd mainworks
cd v3
go build -o bin/mw ./cmd/mw
mkdir -p .local
export MW_PROJECT="$(python3 demo/setup.py .local/invoices)"
id=$(bin/mw add -title 'Download my invoice' -criteria 'Alice gets invoice 123. Bob gets HTTP 403 and no bytes.' -feature 4)
bin/mw run "$id"  # Expected failure. Look for Bob 200 11 bytes
```

Run the same item again. The scripted builder repairs the bug. Look for **`Bob 403 0 bytes`** in both the validation and live checks.

```sh
bin/mw run "$id"
bin/mw serve
```

Open [Factory](http://127.0.0.1:18749/factory) and choose **Inspect work & replay → Replay**. You can follow the rejected change through repair, merge, and local deployment. See the [full walkthrough](v3/README.md#try-the-scripted-invoice-exercise) for more detail.

## Use your own agents

V3 is a **local pilot**. Start with a disposable project on a trusted Linux host. Your commands run with the host user’s permissions. Keep credentials outside agent workspaces.

- **Plan and build.** [Connect a Lead and builders](v3/docs/operations.md#1-plan-the-work) through command-line adapters. The Lead turns a goal into tasks with acceptance criteria.
- **Test user journeys.** [Map features to tests](v3/docs/quality.md#feature-flows) and [configure browser QA](v3/docs/qa.md). See which behaviors have evidence for a specific revision.
- **Ship and verify.** [Configure delivery](v3/README.md#use-another-trusted-project) so Mainworks can check the running revision after deployment.

Already running V2? See the [V2 guide](README-v2.md) and [migration guide](v3/docs/migration.md). The [original V2 quick start](https://github.com/cryptob1/mainworks/blob/568c736b607186b28679e9fd331c790c976ecf1e/README.md#try-it) is pinned to its original revision.

## Contribute

Found a gap? [Open an issue](https://github.com/cryptob1/mainworks/issues/new) with the goal, what you expected, and what happened. A small, reproducible failing case makes a great first contribution. Read the [repository guide](AGENTS.md) before changing code.
