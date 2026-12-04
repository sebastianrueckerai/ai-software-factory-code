#!/bin/sh
# scripts/load-test.sh [plan] runs the load test's driver, cmd/loadtest. plan
# prints the 24 cards and runs the preconditions, without filing anything.
set -eu
cd "$(dirname "$0")/.."
bin=$(mktemp -d)/loadtest
trap 'rm -rf "$(dirname "$bin")"' EXIT
go build -o "$bin" ./cmd/loadtest
"$bin" "$@"
