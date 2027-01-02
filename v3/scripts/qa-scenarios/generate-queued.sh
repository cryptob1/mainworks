#!/usr/bin/env bash
# Reproduce the busy delivery queue of the #6085 diagnostic with the real CLI
# on the assigned revision, then record what the running Coordinator reports.
#
#   MW_REVISION=<40-hex> bash generate-queued.sh LANES OUTDIR   # LANES is 4 or 1
#
# LANES is the number of items the eight-worker `mw loop` advances
# concurrently into the slow QA stage, which equals the project's TestLanes
# capacity: MW_TEST_SLOTS is the per-host adapter capacity, so the concurrent
# validations come from the loop workers filling the ordered lanes while the
# rest wait. The project is created with TestLanes=LANES, because the runner
# defaults to two ordered lanes and cannot carry four concurrent candidates.
#
# The script builds mw from this checkout, starts a disposable PostgreSQL
# cluster and a disposable Git repository, creates 63 distinct synthetic
# changes with `mw add` and advances each with one `mw step` through the
# Builder stage. The script itself advances no item further: an eight-worker
# `mw loop` is the only dispatcher, walking the first items through verifying
# and review into a QA stage that waits on a sentinel file until every lane
# is busy. The script then starts a `mw serve` Coordinator and writes exactly
# one file into OUTDIR: fixture.json, the recorded state the Coordinator
# itself reports. The intermediate state.json and overview.json live in the
# script's disposable work tree and are deleted with it. Everything is
# synthetic and offline: no real records, no credentials, no network calls.
# Every long-running child (the loop, the Coordinator) is launched in its
# own session and process group with setsid when the kernel allows it, and
# the launch is verified; if the environment refuses a separate group, the
# script keeps going and the EXIT trap instead kills each child and every
# descendant it finds under /proc, so cleanup on success, timeout, failure
# and signal never rests on the group grant alone.
# Never point it at a live repository or database.
set -uo pipefail

lanes=${1:-}
out=${2:-}
if [ "$lanes" != 4 ] && [ "$lanes" != 1 ]; then
  echo "usage: MW_REVISION=<40-hex> bash generate-queued.sh 4|1 OUTDIR" >&2
  exit 2
fi
mkdir -p "$out" || exit 2
out=$(cd "$out" && pwd) || exit 2
root=$(cd "$(dirname "$0")/../.." && pwd) || exit 2

# The fixture must evidence the assigned revision. The recorded /api/version
# only carries vcs.revision when the build had git metadata, so the recorder
# passes the revision explicitly and the script refuses to record without it.
revision=${MW_REVISION:-}
if [ "${revision#unknown}" != "$revision" ] || ! [[ "$revision" =~ ^[0-9a-f]{40}$ ]]; then
  echo "generate-queued: set MW_REVISION to the assigned 40-hex revision" >&2
  exit 2
fi

# The two internal waits carry bounded deadlines that exit 1 through the EXIT
# trap when they expire: waiting for the loop to fill every lane (default 90s)
# and waiting for the Coordinator to report the recorded state (default 180s).
# The environment may shorten them for tests that must exercise the deadline
# path itself; production runs keep the defaults.
lane_wait_secs=${MW_TEST_LANE_WAIT_SECS:-90}
coord_wait_secs=${MW_TEST_COORD_WAIT_SECS:-180}

work=$(mktemp -d) || exit 2
pgdata=
# pid:pgid pairs; pgid is empty when the child could not lead a group.
children=()
sentinel=$work/qa-sentinel

# Descendants of a pid, read from /proc via ps. One level per call.
descendants() {
  ps -eo pid=,ppid= 2>/dev/null | awk -v p="$1" '$2==p{print $1}'
}
# TERM or KILL a child: its whole process group when it leads one, otherwise
# the child and every living descendant, depth first.
kill_child() {
  local sig=$1 entry pid pgid d kids
  for entry in "${@:2}"; do
    pid=${entry%%:*}
    # Decide from the live process group at cleanup time: the launch check
    # can race the child's exec (setsid applies the new session after fork).
    pgid=$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')
    if [ -n "$pgid" ] && [ "$pgid" != 1 ] && [ "$pgid" = "$pid" ]; then
      kill -s "$sig" -- "-$pgid" 2>/dev/null
    else
      # No reliable group: walk the process tree instead.
      kids=$(descendants "$pid")
      for d in $kids; do kill_child "$sig" "$d:$d"; done
    fi
    kill -s "$sig" "$pid" 2>/dev/null
  done
}

cleanup() {
  local code=$?
  trap - EXIT
  # Ignore further signals while cleaning up, so a late TERM cannot skip
  # the cluster stop below.
  trap '' INT TERM
  set +e
  # Release the slow QA stage first, so waiting adapters exit on their own,
  # then stop every child (whole process group when the child leads one,
  # otherwise the child and its descendants) and, as a fallback, the child
  # itself.
  : > "$sentinel" 2>/dev/null
  kill_child TERM "${children[@]}"
  sleep 2
  kill_child KILL "${children[@]}"
  for entry in "${children[@]}"; do
    wait "${entry%%:*}" 2>/dev/null
  done
  if [ -n "$pgdata" ] && [ -x "${pgbin:-/nonexistent}/pg_ctl" ]; then
    "$pgbin/pg_ctl" -D "$pgdata" -m immediate -w -t 30 stop >/dev/null 2>&1
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

say() { echo "generate-queued lanes=$lanes: $*"; }

# Dump the tails of the long-running children's logs, so a deadline or
# recording failure names the child error instead of exiting silently:
# the EXIT trap deletes the whole work tree, so anything not printed here
# is lost with it.
dump_child_logs() {
  local f
  for f in "$work/loop.log" "$work/serve.log"; do
    if [ -s "$f" ]; then
      say "--- tail of ${f#$work/} ---"
      tail -40 "$f"
    fi
  done
  [ -s "$work/pg.log" ] && { say "--- tail of pg.log ---"; tail -20 "$work/pg.log"; }
  return 0
}

# Launch a long-running child in its own session and process group when the
# kernel grants one (setsid), verify the assignment, and record it either way
# so the EXIT trap can always stop it. A missing group never blocks the
# recording; the trap falls back to killing the child's descendants.
start_group() { # start_group LOGFILE CMD...
  local log=$1; shift
  local pid pgid
  if command -v setsid >/dev/null 2>&1; then
    setsid "$@" >"$log" 2>&1 &
  else
    "$@" >"$log" 2>&1 &
  fi
  pid=$!
  # The pgid read can race the child's exec, so retry before concluding
  # that the kernel did not grant the child its own group.
  pgid=
  for _ in 1 2 3 4 5 6 7 8; do
    pgid=$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')
    [ -n "$pgid" ] && [ "$pgid" = "$pid" ] && break
    sleep 0.2
  done
  if [ -n "$pgid" ] && [ "$pgid" = "$pid" ]; then
    children+=("$pid:$pgid")
    say "child $pid leads process group $pgid"
  else
    children+=("$pid:")
    say "child $pid has no own process group (pgid=${pgid:-unknown}); cleanup will kill its descendants"
  fi
}

# Build mw from the assigned revision in this checkout.
say "building mw from $root"
(cd "$root" && go build -o "$work/mw" ./cmd/mw) || exit 2

# Disposable PostgreSQL, exactly like internal/pgtest. Never a shared server.
pgbin=$(dirname "$(command -v initdb)") || exit 2
pgdata=$work/pgdata
sock=$work/pgsock
mkdir "$sock" || exit 2
"$pgbin/initdb" -D "$pgdata" -A trust -U mw -E UTF8 --no-locale --no-sync >"$work/initdb.log" 2>&1 || {
  cat "$work/initdb.log"; exit 2
}
"$pgbin/pg_ctl" -D "$pgdata" -l "$work/pg.log" -w -t 60 \
  -o "-c listen_addresses='' -k $sock -c fsync=off -c max_connections=200" start >"$work/pgstart.log" 2>&1 || {
  cat "$work/pgstart.log" "$work/pg.log" 2>/dev/null; exit 2
}
export MW_DATABASE_URL="postgres://mw@/postgres?sslmode=disable&host=$sock"

# Disposable Git repository with one seed commit on main. The seed carries
# the four core documents with a design document that quotes the Presidential
# UX principle, so the Coordinator's startup checks (the design-principle
# item and the core-documents item) find everything present on main and
# file nothing: the fixture records exactly the 63 synthetic changes.
repo=$work/repo.git
seed=$work/seed
git init -q --bare -b main "$repo" || exit 2
git init -q -b main "$seed" || exit 2
(
  cd "$seed" &&
  echo "Synthetic QA sample project. Contains no real records." > README.md &&
  cat > AGENTS.md <<'DOCS' &&
# Agent guide

Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md at the start of
a session and keep them current in the change that makes them stale.
DOCS
  printf '# CLAUDE.md\n\nRead AGENTS.md.\n' > CLAUDE.md &&
  mkdir -p docs &&
  cat > docs/product.md <<'DOCS' &&
# Product

The synthetic sample page shows the change text of the latest delivered
change. Every change must be visible on the sample page.
DOCS
  cat > docs/DESIGN.md <<'DOCS' &&
# Design

Presidential UX: design every screen as if the user were the President of the United States with a large staff of assistants. The product is the staff: it gathers the data, does the analysis and prepares the decision. The user only decides. The goal is the least possible cognitive load and the easiest possible decision.
DOCS
  cat > docs/SECURITY.md <<'DOCS' &&
# Security

The sample holds no secrets and no real records. Every change stays inside
the disposable sample repository.
DOCS
  git add README.md AGENTS.md CLAUDE.md docs &&
  git -c user.email=builder@qa-sample.invalid -c user.name='QA Builder' commit -qm 'Seed the synthetic sample' &&
  git push -q "$repo" main
) || exit 2

# Offline adapters. The Builder commits one distinct synthetic file per item;
# tests and review pass at once; the QA stage waits on the sentinel file, so
# items stay validating with a fresh lease until the trap releases them.
adapters=$work/adapters
mkdir "$adapters" || exit 2
cat > "$adapters/builder.sh" <<'EOF' || exit 2
#!/bin/sh
set -e
echo "Synthetic change $MW_ID for the busy delivery queue fixture." > "change-$MW_ID.txt"
git add "change-$MW_ID.txt"
git -c user.email=builder@qa-sample.invalid -c user.name='QA Builder' commit -qm "Synthetic change $MW_ID"
EOF
printf '#!/bin/sh\nexit 0\n' > "$adapters/pass.sh" || exit 2
cat > "$adapters/slow-qa.sh" <<EOF || exit 2
#!/bin/sh
# Synthetic slow QA: hold the assignment (and its lease) until the trap
# releases the sentinel, then fail fast so nothing lingers after the run.
while [ ! -e "$sentinel" ]; do sleep 1; done
exit 2
EOF
chmod 700 "$adapters"/*.sh || exit 2

# TestLanes is set to the requested lane count: the runner's default of two
# ordered lanes cannot carry four concurrent candidates, so the four-chain
# reproduction would stall on the ordered gate without it.
cat > "$work/project.json" <<EOF || exit 2
{"Repo":"$repo","Seconds":600,"TestLanes":$lanes,"Builder":"$adapters/builder.sh","TestRunner":"$adapters/pass.sh","Review":"$adapters/pass.sh","Validate":"$adapters/slow-qa.sh","Deploy":"$adapters/pass.sh","Live":"$adapters/pass.sh"}
EOF
export MW_PROJECT="$work/project.json"
mw="$work/mw"

# 63 distinct changes, entered through the real CLI.
say "adding 63 changes"
ids=
for i in $(seq 1 63); do
  id=$("$mw" add -title "Busy queue change $i: synthetic delivery check" \
    -criteria "The synthetic change is visible on the sample page.") || exit 2
  ids="$ids $id"
done

# One `mw step` per item advances the Builder stage: every item ends queued.
say "stepping 63 changes to the queue"
for id in $ids; do
  "$mw" step "$id" >/dev/null || exit 2
done

# Start the eight-worker loop of the diagnostic in its own process group.
# The loop alone advances the ordered lanes: it walks the first items through
# verifying and review into the slow QA stage, whose sentinel-held adapters
# hold fresh leases, until all LANES lanes are busy. Every remaining item
# then waits on the lane and the loop idles until shutdown. Advancing items
# with manual `mw step` chains instead stalls on the ordered gate, so the
# loop is the only dispatcher here, exactly as in the diagnostic.
say "starting the eight-worker loop"
start_group "$work/loop.log" "$mw" loop -workers 8 || exit 2

count() {
  node -e '
    const fs = require("node:fs")
    const st = JSON.parse(fs.readFileSync(0, "utf8"))
    const c = {}
    for (const w of st.work) c[w.stage] = (c[w.stage] || 0) + 1
    console.log((c.validation || 0) + " " + (c.queued || 0))
  '
}

# Wait until the loop has filled every lane with sentinel-held QA
# assignments, then wait for the Coordinator. The deadline exits 1 through
# the EXIT trap, which stops the loop, the Coordinator and the cluster.
deadline=$(( $(date +%s) + lane_wait_secs ))
validation=0
while :; do
  counts=$("$mw" state 2>/dev/null | count) || counts="0 0"
  validation=${counts%% *}
  [ "$validation" -eq "$lanes" ] && break
  if [ "$(date +%s)" -ge "$deadline" ]; then
    say "timed out waiting for $lanes validating items, state: $counts"
    tail -40 "$work/loop.log" 2>/dev/null
    exit 1
  fi
  sleep 1
done
say "$lanes items validating with fresh leases"

# Signal-only handshake for the reproducibility test: with
# MW_TEST_WAIT_TERM=1 the script pauses here, after the lanes hold and
# before any recording, and waits a bounded time for SIGTERM. The test
# sends the signal as soon as it has read the "items validating" line, so
# the interruption lands in the active slow QA deterministically instead of
# racing a poll. Production runs (the variable unset or 0) never pause. If
# the expected signal does not arrive within the bound, the script fails
# loudly with exit 2 rather than silently recording a partial state.
if [ "${MW_TEST_WAIT_TERM:-0}" = 1 ]; then
  say "waiting up to 15s for the test's SIGTERM"
  for _ in $(seq 1 150); do
    sleep 0.1
  done
  say "MW_TEST_WAIT_TERM set but no SIGTERM arrived; failing instead of recording"
  exit 2
fi

# A free loopback port instead of a fixed one, so a leftover listener
# cannot wedge the recording.
port=$(node -e '
  const net = require("node:net")
  const s = net.createServer()
  s.listen(0, "127.0.0.1", () => { console.log(s.address().port); s.close() })
') || exit 2

# The running Coordinator serves the dashboard and the state APIs, in its
# own process group like the loop.
start_group "$work/serve.log" "$mw" serve -port "$port" || exit 2
serve_pid=${children[${#children[@]}-1]%%:*}

want_queued=$(( 63 - lanes ))
deadline=$(( $(date +%s) + coord_wait_secs ))
while :; do
  kill -0 "$serve_pid" 2>/dev/null || {
    say "the Coordinator exited early, serve.log follows"
    cat "$work/serve.log"
    say "loop tail, in case the loop stalled first"
    tail -40 "$work/loop.log" 2>/dev/null
    exit 1
  }
  body=$(node -e '
    fetch("http://127.0.0.1:'"$port"'/api/state?overview", { signal: AbortSignal.timeout(3000) })
      .then(r => r.ok ? r.text() : Promise.reject(r.status))
      .then(t => {
        const st = JSON.parse(t)
        const c = {}
        for (const w of st.work) c[w.stage] = (c[w.stage] || 0) + 1
        console.log((c.validation || 0) + " " + (c.queued || 0))
      })
      .catch(() => console.log("0 0"))
  ' 2>/dev/null) || body="0 0"
  [ "$body" = "$lanes $want_queued" ] && break
  if [ "$(date +%s)" -ge "$deadline" ]; then
    say "timed out waiting for the Coordinator, overview: $body; child logs follow"
    dump_child_logs
    exit 1
  fi
  sleep 1
done

# Record exactly what the Coordinator reports. This is the backend evidence
# the fixture publishes; screenshots only ever render this state.
node -e '
  const fs = require("node:fs")
  const get = path => fetch("http://127.0.0.1:'"$port"'" + path, { signal: AbortSignal.timeout(5000) })
    .then(r => { if (!r.ok) throw new Error(path + " -> " + r.status); return r.json() })
  Promise.all([get("/api/state"), get("/api/state?overview"), get("/api/settings")]).then(([full, overview, settings]) => {
    fs.writeFileSync(process.argv[1], JSON.stringify(full, null, 2) + "\n")
    fs.writeFileSync(process.argv[2], JSON.stringify(overview, null, 2) + "\n")
    const counts = {}
    for (const w of full.work) counts[w.stage] = (counts[w.stage] || 0) + 1
    const lanes = Number(process.argv[3])
    const fixture = {
      project: "qa-sample-shop",
      synthetic: true,
      lead: { synthetic: true, name: "Sample Lead", contact: "lead@qa-sample.invalid", note: "Plans one goal at a time." },
      guide: { synthetic: true, title: "Sample project guide", text: "Keep each change small. Describe the visible result in the work criteria." },
      features: [{ id: "invoices", area: "Product", title: "Invoices", journeys: ["download-invoice"], tests: ["tests/invoices.spec.ts"] }],
      about: "Busy delivery queue for interactive QA of the Mainworks dashboard, recorded from a running Coordinator by scripts/qa-scenarios/generate-queued.sh on a disposable Git repository and PostgreSQL cluster: 63 distinct synthetic changes added with mw add and advanced with mw step, then an eight-worker mw loop filled " + lanes + " ordered " + (lanes === 1 ? "lane" : "lanes") + " with QA stages held on a sentinel file, leaving " + counts.validation + " " + (counts.validation === 1 ? "item" : "items") + " validating while " + counts.queued + " waited on the lane. The work list and queue reasons are the recorded /api/state output. Nothing here comes from a real project.",
      diagnostic: { changes: 63, concurrent_lanes: lanes, loop_workers: 8, validating: counts.validation, queued_waiting: counts.queued },
      generator: "scripts/qa-scenarios/generate-queued.sh",
      revision: process.argv[5],
      settings: settings,
      // The full recorded work snapshot and the queue reasons, exactly what
      // /api/state reported. The fixture carries no principals from the
      // machine that recorded it.
      work: full.work.map(w => ({ id: w.id, title: w.title, criteria: w.criteria || "",
        stage: w.stage, owner: w.owner || "", epoch: w.epoch || 0,
        updated_at: w.updated_at || "", expires: w.expires || "" })),
      queue: full.queue
    }
    fs.writeFileSync(process.argv[4], JSON.stringify(fixture, null, 2) + "\n")
    const bad = fixture.queue.filter(q => q.reason !== "lane")
    if (bad.length) { console.error("unexpected queue reasons:", JSON.stringify(bad.slice(0, 3))); process.exit(1) }
    if (counts.validation !== lanes || counts.queued !== 63 - lanes) {
      console.error("unexpected counts", counts); process.exit(1)
    }
    console.log("recorded " + counts.validation + " validating, " + counts.queued + " queued, revision " + process.argv[5])
  }).catch(error => { console.error(error); process.exit(1) })
' "$work/state.json" "$work/overview.json" "$lanes" "$out/fixture.json" "$revision" || {
  say "recording failed; child logs follow"
  dump_child_logs
  exit 2
}
say "stopping the loop, the Coordinator and the cluster"
exit 0
