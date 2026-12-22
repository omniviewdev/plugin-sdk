#!/usr/bin/env bash
# Checks a release of the SDK and prints what it would do. A person runs this by hand; no workflow does.
#
#   hack/release.sh <version> [--previous <tag>] [--write] [--index-out <file>] [--date YYYY-MM-DD] [--no-fetch]
#
# Read-only by default (a dry run). It refuses a tree that is not clean, not on main, or not at origin/main; a version
# that is not semver or not above every tag; a surface major that moved under a version that does not break; and contract
# rules that fail against the previous tag. It never commits, tags or pushes: it prints the annotated `git tag` command.
# The checks are in internal/release; see docs/releasing.md.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
export GOWORK=off
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
go build -o "$build/release" ./hack/release
status=0
"$build/release" "$@" || status=$?
exit "$status"
