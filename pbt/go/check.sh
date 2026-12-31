#!/usr/bin/env bash
# Exercise the published binding and the fork's own Rust source. Run from anywhere.
set -euo pipefail
cd "$(dirname "$0")/../.."
export CGO_ENABLED=1
unset PBT_REPLAY_FILE PBT_PROFILE PBT_SEED PBT_FAILURE_DIR PBT_REPLAY PBT_MAX_RUNS PBT_STATS PBT_MAX_VALUE_CHARS VERIFY_PLANT_BUG
paths=(./pbt/go/... ./examples/go-properties)
go vet "${paths[@]}"
go test -race -count=1 "${paths[@]}"
cargo build --release --locked -p tear-pbt-ffi --target-dir target
go test -count=1 -tags tear_source "${paths[@]}"

# Show that a real failing go test prints a usable token, then verify the fix.
cd examples/go-properties
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
export PBT_FAILURE_DIR="$scratch/failures"
fail_reverse() {
    if VERIFY_PLANT_BUG=1 go test -count=1 -run '^TestReverse$' >"$1" 2>&1; then
        echo "TestReverse passed with the planted bug" >&2
        exit 1
    fi
    grep -F 'Counterexample: []int{0, 1}' "$1" || { tail -40 "$1" >&2; exit 1; }
}
fail_reverse "$scratch/discovery"
token="$(awk '/Replay: PBT_REPLAY=tpbt2_/ {sub(/^.*PBT_REPLAY=/,"");print $1; exit}' "$scratch/discovery")"
test -n "$token"
test -s "$(find "$PBT_FAILURE_DIR" -name TestReverse.jsonl -print -quit)"
PBT_REPLAY="$token" fail_reverse "$scratch/replay"
PBT_REPLAY="$token" go test -count=1 -run '^TestReverse$'
go test -count=1 -run '^TestReverse$'
test -z "$(find "$PBT_FAILURE_DIR" -name TestReverse.jsonl -print -quit)"
echo "Go binding: detected, shrunk, replayed, fixed and pruned."
