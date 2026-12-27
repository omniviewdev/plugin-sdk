#!/usr/bin/env bash
# Proves `ov plugin new` and templates/ui as an author gets them: ov is built from this tree, and a new plugin is made
# in an empty folder, installed from npm, type-checked, tested, built, packed and verified. Needs Go, Node, pnpm and
# the npm registry. The SDK tree is not written to.
#
#   bash hack/templates-check.sh
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(cd "$root" && GOWORK=off go build -o "$work/ov" ./cmd/ov)
cd "$work"

# The id is the name of a package that the app shares, and the name has to be quoted in YAML and in TypeScript: a new
# plugin of neither may break.
./ov plugin new react --name "Ann's \"notes\": React"
cd react/ui

pnpm run typecheck
pnpm run test
pnpm run build

for file in assets/entry.js assets/extensions.v2.json assets/views.js ui-facts.json; do
	[ -s "dist/$file" ] || {
		echo "templates-check: the build wrote no dist/$file" >&2
		exit 1
	}
done

cd ..
../ov plugin pack --version 0.1.0
../ov plugin verify dist/react.tar.gz

echo "templates-check: ov plugin new makes a plugin that installs, type-checks, tests, builds and packs"
