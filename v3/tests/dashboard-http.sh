#!/bin/bash
set -eu
export HOME=$(mktemp -d)
holder= producer_pid=
cleanup() {
    # Release a held test slot even when an assertion fails early.
    for child in $producer_pid $holder; do kill "$child" 2>/dev/null || true; done
    wait 2>/dev/null || true
    rm -rf "$HOME"
}
trap cleanup EXIT
export MW_REVISION=$(printf %040d 1) MW_ENVIRONMENT=live MW_PROOFS='["dashboard-http"]'
export MW_OBSERVED_REVISION="$HOME/observed" MW_EVIDENCE="$HOME/proof"
curl() {
    while [[ $1 != -o ]]; do shift; done
    case ${!#} in
        */api/version) echo "{\"revision\":\"$MW_REVISION\"}" > "$2"; echo 200;;
        */api/state) echo '{"paused":false,"work":[],"events":[]}' > "$2"; echo "$status";;
        */factory) echo '<title>Mainworks · Factory</title>' > "$2"; echo 200;;
    esac
}
export -f curl
status=0
status=503 scripts/dashboard-producer a b c http://fixture || status=$?
test "$status" = 75
test ! -e "$MW_EVIDENCE"
# A producer refusal here is a failed assertion of this test, not a shell refusal.
rc=0
status=200 scripts/dashboard-producer a b c http://fixture || rc=$?
test "$rc" = 0
test -s "$MW_EVIDENCE"
bwrap() { return "$sandbox"; }
export -f bwrap
# The trial mounts a fresh /run without a login session.
mkdir -p -m 700 "/run/user/$(id -u)"
export MW_ENVIRONMENT=candidate MW_SCENARIO_TREE=/fixture
for sandbox in 1 42; do
    status=0
    sandbox=$sandbox scripts/dashboard-producer a b c http://fixture || status=$?
    if [[ $sandbox == 1 ]]; then test "$status" = 75; else test "$status" = 1; fi
done

# A peer holding the shared test slot makes a candidate wait instead of
# failing. Use the real lock with short holds and deadlines.
lock="/run/user/$(id -u)/mw-test.lock"
export lock
hold() {
    rm -f "$HOME/held"
    (exec 8>>"$lock"; flock 8; touch "$HOME/held"; exec sleep "$1") &
    holder=$!
    until [[ -e $HOME/held ]]; do sleep .05; done
}
# Nobody else can take the slot while the observer runs.
bwrap() { flock -n "$lock" true && return 3; echo "$MW_REVISION"; }
export -f bwrap
echo 'Contention: a held slot is waited for, then released'
rm -f "$MW_EVIDENCE"
hold 2
start=$(date +%s%N)
rc=0
MW_DEADLINE=$(( $(date +%s) + 600 )) scripts/dashboard-producer a b c http://fixture 2>"$HOME/err" || rc=$?
test "$rc" = 0
test $(( ($(date +%s%N) - start) / 1000000 )) -ge 1000
wait "$holder"
holder=
test -s "$MW_EVIDENCE"
grep -q 'Waiting up to' "$HOME/err"

echo 'Timeout: a slot busy past the bound or the deadline means a retry'
rm -f "$MW_EVIDENCE"
hold 60
for extra in 242 0; do
    start=$(date +%s)
    status=0
    MW_DEADLINE=$((start + extra)) scripts/dashboard-producer a b c http://fixture 2>"$HOME/err" || status=$?
    test "$status" = 75
    test $(( $(date +%s) - start )) -le 10
    test ! -e "$MW_EVIDENCE"
    if [[ $extra == 0 ]]; then grep -q 'too little assignment time' "$HOME/err"; else grep -q 'Timed out after' "$HOME/err"; fi
    if grep -qF "$lock" "$HOME/err"; then exit 1; fi
done

echo 'Cancellation: a signal stops the wait promptly and frees the slot'
rm -f "$HOME/err"
MW_DEADLINE=$(( $(date +%s) + 900 )) scripts/dashboard-producer a b c http://fixture 2>"$HOME/err" &
producer_pid=$!
until grep -q 'Waiting up to' "$HOME/err" 2>/dev/null; do kill -0 "$producer_pid"; sleep .05; done
start=$(date +%s)
kill -TERM "$producer_pid"
status=0
wait "$producer_pid" || status=$?
producer_pid=
test "$status" = 75
test $(( $(date +%s) - start )) -le 2
grep -q 'Stopped waiting' "$HOME/err"
test ! -e "$MW_EVIDENCE"
kill "$holder"
wait "$holder" || true
holder=
flock -n "$lock" true

# Exercise the actual sandbox build command in each checkout layout. Stop
# at the compiler so this test needs neither user namespaces nor a server.
producer=$PWD/scripts/dashboard-producer
bwrap() {
    while [[ $1 != -- ]]; do shift; done
    shift
    "$@"
}
go() {
    printf '%s %s\n' "$PWD" "$*" >&3
    exit 75
}
curl() { return 1; }
export -f bwrap go curl
for layout in standalone combined; do
    checkout=$HOME/$layout
    module=$checkout
    if [[ $layout == combined ]]; then module=$checkout/v3; fi
    mkdir -p "$module"
    touch "$module/go.mod"
    status=0
    (cd "$checkout" && "$producer" --observe "$MW_REVISION") 3>"$HOME/build" || status=$?
    test "$status" = 75
    test "$(cat "$HOME/build")" = "$module build -mod=readonly -buildvcs=true -o /tmp/mw ./cmd/mw"
done
