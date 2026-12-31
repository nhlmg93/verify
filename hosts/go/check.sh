#!/usr/bin/env bash
# Verify the Go-only host and its interoperation with this checkout's runner.
set -euo pipefail
cd "$(dirname "$0")/../.."
unset TEAR_REPLAY TEAR_CHANNEL_FDS TEAR_CHANNEL_ADDR TEAR_SOCKET TEAR_SOCKET_TOKEN
cargo build --locked -p tear-cli --target-dir target
export TEAR_BIN="$PWD/target/debug/tear"
cargo test --locked -p tear-cli --test init_go
cargo test --locked -p tear-run --lib
packages=(./hosts/go/... ./examples/go-queue ./examples/go-retry ./examples/go-service)
go vet "${packages[@]}"
CGO_ENABLED=0 go test -count=1 "${packages[@]}"
CGO_ENABLED=1 go test -race -count=1 "${packages[@]}"
