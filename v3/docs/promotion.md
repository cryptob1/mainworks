# Promote a staging-Live revision to production

`mw promote` moves one exact revision that already passed staging Live to a
production target. The Coordinator runs the operator's existing production
deploy, observe and rollback adapters and keeps a separate transactional
production record. Staging work items stay unchanged, nothing is rebuilt and a
staging Live verdict is never marked as production Live. Production stays
disabled until the operator sets `Enabled`, and every promotion needs its own
recorded owner decision for its exact revision. A feature request, a work item
or this document is never a revision approval.

## Configure

Set `MW_PROMOTION` in the Coordinator's environment file to a private file
outside every checkout (regular file, not writable by group or others). It is
not project policy, so it never changes the project binding or any gate. The
file holds no secret: it pins each relay's public verification key.

Before any relay is enrolled, install the file disabled with an empty `Relays`
map (never use a dummy key):

```json
{"Enabled": false, "Project": "example", "Repo": "/srv/example/repo.git", "Target": "production",
 "Owners": ["owner"],
 "Relays": {},
 "Deploy": "exec /srv/example/production/deploy",
 "Observe": "exec /srv/example/production/observe",
 "Rollback": "exec /srv/example/production/rollback-production",
 "Seconds": 2100}
```

With this disabled configuration, `mw promote status` explicitly reports
`"enabled": false` and `"enrolled_relays": 0` without running any adapter or
exposing keys, while `approve`, `baseline` and `run` are refused before any
adapter. Once the owner authorizes a relay and its fingerprint is confirmed
out of band, pin it under `Relays`:

```json
{"Enabled": false, "Project": "example", "Repo": "/srv/example/repo.git", "Target": "production",
 "Owners": ["owner"],
 "Relays": {"claude-b": {"PublicKey": "PUBLIC_KEY_HEX_FROM_ENROLLMENT", "Fingerprint": "FINGERPRINT_VERIFIED_OUT_OF_BAND"}},
 "Deploy": "exec /srv/example/production/deploy",
 "Observe": "exec /srv/example/production/observe",
 "Rollback": "exec /srv/example/production/rollback-production",
 "Seconds": 2100}
```

- `Repo` must match the project in `MW_PROJECT`.
- `Seconds` bounds each adapter run and must exceed the adapter's own
  worst case. For OHuck it is **2100**: 120 seconds of settings checks, 1200
  seconds of deployment and 600 seconds of polls. The maximum is 3600. A
  timeout gives no verdict: a timed-out deploy is handled like exit 75.
- Every adapter, including `Rollback`, is required. Each value runs with
  `/bin/sh -ec`; use `exec` and an absolute wrapper path outside every checkout.
- `Relays` names each enrolled relay with its pinned Ed25519 public key
  (32 bytes, lowercase hex) and its fingerprint (lowercase hex SHA-256 of the
  raw key). A mismatched fingerprint refuses the whole file, even while
  `Enabled` is false. A relay is never an owner. `Enabled: true` is refused
  with no enrolled relays. Until a relay is enrolled (see below), `mw promote
  status` reports disabled with zero enrolled relays, and every mutating
  command (`approve`, `baseline` and `run`) is refused before any adapter,
  even if decisions were recorded earlier.

Adapters receive a fresh `HOME`, a short `PATH`, `MW_ENVIRONMENT=production`,
`MW_TARGET`, `MW_REVISION` (one full commit ID), `MW_OBSERVED_REVISION` (a fresh
absolute receipt path) and `MW_LEDGER_LIVE`. `MW_LEDGER_LIVE` is always the
newest revision this ledger verified in production. It never comes from staging,
from a staging `LastLive` or from the revision being promoted, and it is empty
only for the read-only baseline observation. The deploy adapter runs in a
detached checkout of the exact revision. Rollback also receives
`MW_FAILED_REVISION`. Keep the adapters' existing test-mode, configuration,
project, health and webhook protections, their lock and the SSH and runtime
checks unchanged.

## Adapter contract

| Adapter | Exit 0 | Exit 1 | Exit 75, timeout or missing receipt |
|---|---|---|---|
| Deploy | Passes only with the exact `MW_REVISION` in the receipt. Records `deployed`, then observes. | A real failure. Records `failed` and runs the guarded rollback. | No verdict: production may or may not have changed (including refused for contention or drift). Records `inconclusive`. Later runs only observe. Never retried, never rolled back. |
| Observe | Exact `MW_REVISION` in the receipt: `live`. A different full revision fails. | A real negative observation. Before exiting 1 it writes the full revision production actually serves, validated by its own read, to the receipt. After a confirmed deploy: `failed`, then the guarded rollback. After an unconfirmed deploy: see below. | `inconclusive`: nothing is rolled back, rerun to observe again. |
| Rollback | Exact prior verified revision in the receipt: `rolled-back`. | Not restored. | Not restored. |

Observation follows the [observation contract](rollout.md#classify-release-observations).
An Observe adapter that exits 1 must first write the full revision production
actually serves to `MW_OBSERVED_REVISION`, validated by its own read, so a
mismatch names what it saw. After a deployment without an exact receipt (deploy
exit 75, a timeout or an interrupted `deploying` record) the Coordinator only
observes, and an Observe exit 1 is attributed by that receipt:

- A missing or malformed receipt stays `inconclusive`: without a valid observed
  revision the failure is not attributed to the candidate, and nothing is
  deployed or rolled back. Rerun to observe again.
- The prior verified production revision records `not-deployed`: production
  was never changed, nothing is rolled back and another attempt needs a fresh
  owner decision.
- Any third revision stays `inconclusive` as drift and is never rolled back.
- The exact candidate revision with real negative checks records `failed` and
  keeps the guarded rollback.

After a confirmed deploy, Observe exit 1 still records `failed` and runs the
guarded rollback. Exit 75 never leads to a deploy retry or a rollback.

### Rollback wrapper

The rollback wrapper restores `MW_REVISION`, the prior verified production
revision, only while production still serves exactly `MW_FAILED_REVISION`.
When production serves anything else it changes nothing and exits 75, so a
newer release is never overwritten. It writes the restored full revision to
`MW_OBSERVED_REVISION` only after reading it back from production. For example,
with the operator's own read and restore commands:

```sh
#!/bin/sh
set -eu
served=$(/srv/example/production/served-revision) || exit 75
[ "$served" = "$MW_FAILED_REVISION" ] || exit 75
/srv/example/production/restore "$MW_REVISION" || exit 1
restored=$(/srv/example/production/served-revision) || exit 75
[ "$restored" = "$MW_REVISION" ] || exit 1
printf '%s\n' "$restored" > "$MW_OBSERVED_REVISION"
```

When the wrapper does not restore, the Coordinator observes the prior
revision independently. Only an exact receipt settles `rolled-back`;
otherwise the record stays `rollback-failed` and blocks newer promotions.

## Onboard the relay with owner authorization

No relay key exists until the owner authorizes one. Nobody, and no worker,
creates, enrolls, distributes or copies a relay key without that
authorization, and the baseline stays blocked until enrollment completes.
The private signing key is created on the relay's own host and never leaves
it; the Coordinator holds only the public verification key.

1. The owner authorizes onboarding of the named relay (for example
   `claude-b`) for this project and target.
2. On the relay host, the relay creates its key in a new private file. The
   command never overwrites a file and prints only the public key and its
   fingerprint:

   ```sh
   mw promote-relay keygen /home/relay/.mainworks/claude-b.key
   ```

3. The relay sends the public key to the operator. The operator and the
   relay or owner confirm the fingerprint over a separate authenticated
   channel, for example by reading it back, before anything is pinned. A key
   or fingerprint carried inside a decision is never trusted.
4. The operator pins `PublicKey` and `Fingerprint` under the relay's name in
   the promotion file and records the change. Replacing or revoking a relay
   key repeats these steps with a new owner authorization.

This design needs no shared secret. A shared HMAC secret is not supported,
so no secret has to be set up or distributed.

## Record an owner decision

The owner decides; the enrolled relay signs the exact decision bytes with its
Ed25519 key. The key stays in its 0600 file: only its path is passed, never
the key in argv or the environment.

```sh
printf %s '{"scope":"mainworks-production-decision/v1","kind":"promote","project":"example","target":"production","revision":"FULL_SHA","decided_by":"owner","relayed_by":"claude-b","words":"OWNER WORDS","nonce":"UNIQUE_NONCE_1234","at":"2026-12-24T10:00:00Z"}' > decision.json
mw promote-relay sign /home/relay/.mainworks/claude-b.key decision.json > envelope.json
```

`mw promote-relay` opens no project, database or network. The operator then
records the envelope on the Coordinator:

```sh
mw promote approve envelope.json
```

A decision needs the scope `mainworks-production-decision/v1`, an enrolled
relay and a signature that verifies with its pinned key, a configured owner,
the owner's words, the matching project and target, a full revision, a new
nonce and an age under 24 hours. A promote decision also needs a revision
that passed staging Live in this project. The ledger records the kind,
revision, decision-maker, relay and its key fingerprint, words, decision time
and the database session user separately. Any mismatch, replay, unsigned
claim or request-supplied key is rejected.

## Bind the initial production revision

Before the first promotion, and only after the relay is enrolled, record a
`baseline` decision for the revision production serves today, then bind it:

```sh
mw promote baseline FULL_SHA
```

It runs only the Observe adapter, read-only, with `MW_LEDGER_LIVE` empty, and
binds the revision only on an exact receipt. The revision need not have passed
staging, so a legacy production revision can be bound. It is recorded once.
Without it `run` fails closed: there is no empty prior.

## Promote and recover

```sh
mw promote run FULL_SHA
mw promote status
```

`run` refuses before any adapter or record change while `Enabled` is false,
without an unused promote decision for the exact revision, for a revision that
does not descend from the latest production record, and while the latest
record is unsettled. Before deploying it observes the recorded production
revision and fails closed on drift, a mismatch or a missing receipt: nothing
is deployed or rolled back. It then records `deploying` and each outcome as a
separate event. Rerun `run` with the same revision to continue:

- Deploy exit 75 or an interrupted `deploying` record becomes `inconclusive`
  and is only observed, never redeployed or rolled back.
- An observation of the exact revision settles `live`. After an unconfirmed
  deploy, an Observe exit 1 needs a valid observed revision: the prior verified
  revision settles `not-deployed`, which needs a fresh owner decision; a third
  revision or a missing or malformed receipt stays `inconclusive`; only the
  exact candidate revision records `failed`.
- Deploy exit 1 or a failed observation after a confirmed deploy records
  `failed`, and `failed` and `rollback-failed` retry the guarded rollback.

A record that is not the latest is never changed. `live`, `rolled-back` and
`not-deployed` are settled; `rolled-back` stays fenced.

## Rehearse offline

The tests use fake production adapters, disposable relay keys and synthetic
revisions only:

```sh
go test -count=1 -v ./internal/promote
```

They cover approval binding and untrusted claims, pinned relay keys with a
mismatched fingerprint and a request-supplied key, the relay signer, a
disabled promotion refused before any adapter, a legacy production revision
bound read-only with `MW_LEDGER_LIVE` from production history rather than
staging, drift and missing receipts failing closed, deploy exit 75 observed
only without retry or rollback, a refused deploy recorded `not-deployed`,
deploy exit 1 and failed Live with the guarded rollback, a rollback that never
overwrites a newer release, inconclusive observation, an interrupted
deployment, and Observe exit 1 after deploy exit 75 or an interrupted
deployment with a missing or malformed receipt, the prior revision, a third
revision or the failing candidate, each with exact deploy and rollback counts.
For a manual rehearsal, point a disposable promotion file at fake
adapters like those in `internal/promote/promote_test.go`, enroll a disposable
relay key made with `mw promote-relay keygen`, record synthetic decisions and
run: a drift case (the fake observe reports another revision: exit 1 or 75,
nothing deployed), a deploy exit 75 case (then observe only) and a deploy exit
1 case followed by the guarded rollback.

## Install in OHuck

OHuck's sole operator installs this release after independent review and the
required proofs, through the normal [upgrade](upgrade.md). Workers never run
production commands and never change credentials, providers, remotes, SSH or
runtime gates. The operator:

1. Installs the reviewed `rollback-production` wrapper beside the existing
   production adapters and records the checksums of every adapter wrapper.
2. Writes the promotion file with `Enabled` false, `Relays` empty (`{}`),
   `Seconds` 2100 and the existing production deploy and observe adapters,
   upgrades and restarts quietly, then checks `mw promote status` to confirm
   `enabled: false` and `enrolled_relays: 0`.
3. Onboards the claude-b relay only after the owner authorizes it, as above.
4. Records a `baseline` decision, then runs `mw promote baseline` for what
   production serves now.
5. Rehearses offline as above, then sets `Enabled` only after the owner
   specifically approves production promotion for this installation.

Each promotion still needs its own owner decision for its exact revision.
