#!/usr/bin/env bash
# The hand-run check of what a release would break, in one command. A person runs this by hand; no workflow does.
#
#   hack/proto-check.sh [--previous <tag>]
#
# buf lint (no finding that the previous tag lacks); buf breaking against the previous tag with the WIRE_JSON rule set;
# the contract rules (committed snapshots, change control) against the same tag; and apidiff as a report. Every step
# runs; lint, breaking and the contract rules decide the exit code. It changes nothing. Needs buf on PATH (and what buf
# needs to read its dependencies). The checks are in internal/release; see docs/releasing.md.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
export GOWORK=off
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
go build -o "$build/release" ./hack/release
status=0
"$build/release" proto-check "$@" || status=$?
exit "$status"
