#!/usr/bin/env bash
# Proves templates/ui as an author gets it: copied into an empty folder, installed from npm, type-checked, tested and
# built. Needs Node, pnpm and the npm registry. The SDK tree is not written to.
#
#   bash hack/templates-check.sh
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A tree that was built in place for development holds these; an author's copy does not.
tar -C "$root/templates/ui" --exclude node_modules --exclude dist -cf - plugin.yaml ui | tar -C "$work" -xf -
cd "$work/ui"

# No lockfile yet: this first install writes the author's.
pnpm install --no-frozen-lockfile
pnpm run typecheck
pnpm run test
pnpm run build

for file in assets/entry.js assets/extensions.v2.json assets/views.js ui-facts.json; do
	[ -s "dist/$file" ] || {
		echo "templates-check: the build wrote no dist/$file" >&2
		exit 1
	}
done

echo "templates-check: templates/ui installs, type-checks, tests and builds"
