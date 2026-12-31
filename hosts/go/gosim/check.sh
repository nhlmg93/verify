#!/usr/bin/env bash
# Real Gosim integration, separate from ordinary Go SDK checks. Run on Linux
# with Go 1.27.3+ in the 1.27 family, a C compiler, Rust and Cargo.
set -euo pipefail
cd "$(dirname "$0")/../../.."
root="$PWD"
export GOWORK=off
unset TEAR_REPLAY TEAR_CHANNEL_FDS TEAR_CHANNEL_ADDR TEAR_SOCKET TEAR_SOCKET_TOKEN VERIFY_PLANT_BUG VERIFY_GOSIM_TESTBIN
cargo build --locked --release -p tear-cli --target-dir target
export TEAR_BIN="$root/target/release/tear"
export VERIFY_GOSIM_ADAPTER="$root/target/verify-gosim"
export VERIFY_GOSIM_TESTBIN="$root/target/gosim-example.test"
go build -o "$VERIFY_GOSIM_ADAPTER" ./cmd/verify-gosim
(
  cd examples/go-gosim
  go mod download
  go mod verify
  "$VERIFY_GOSIM_ADAPTER" build -o "$VERIFY_GOSIM_TESTBIN" .
  go test -count=1 .
)
"$VERIFY_GOSIM_ADAPTER" list -bin "$VERIFY_GOSIM_TESTBIN"
go test -count=1 -v -run '^TestGosimInTear$' ./cmd/verify-gosim
