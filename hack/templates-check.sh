#!/usr/bin/env bash
# Proves `ov plugin new`, `ov plugin check` and the templates as an author gets them: ov is built from this tree, a new
# plugin of each kind is made in an empty folder, installed from npm and checked (which builds, tests and packs it), and
# the one of only UI is then packed and verified. Needs Go, Node, pnpm, the npm registry and the Go module proxy. The
# SDK tree is not written to.
#
#   bash hack/templates-check.sh
#
# The release check (hack/release.sh) also asks whether an app build has everything that the new plugin uses:
#
#   bash hack/templates-check.sh --app <version of @omniviewdev/runtime> [--pins <version>]
#
# --app takes the contract index of that runtime from npm. --pins makes the plugin with another version of the
# @omniviewdev packages than the template has, which the release is about to write.
set -euo pipefail

app='' pins=''
while [ $# -gt 0 ]; do
	case $1 in
	--app) app=$2 ;;
	--pins) pins=$2 ;;
	*)
		echo "templates-check: unknown argument $1" >&2
		exit 2
		;;
	esac
	shift 2
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(cd "$root" && GOWORK=off go build -o "$work/ov" ./cmd/ov)
cd "$work"

# The packages of the UI of the plugin in the current folder, at another version than the template's.
repin() {
	for package in kit runtime vite-plugin; do
		sed "s|\(\"@omniviewdev/$package\": \)\"[^\"]*\"|\1\"$pins\"|" package.json >package.json.new
		mv package.json.new package.json
	done
	pnpm install --no-frozen-lockfile
}

# ov plugin check on the folder $1, with no error and no stage left out. It only warns of a UI with no test script, and
# the template is to have one.
checked() {
	grep -q '"test": ' "$1/ui/package.json" || {
		echo "templates-check: the template of $1 has no test script" >&2
		exit 1
	}
	if ! said=$(./ov plugin check "$1"); then
		printf '%s\n' "$said" >&2
		echo "templates-check: ov plugin check finds an error in the new plugin $1" >&2
		exit 1
	fi
	printf '%s\n' "$said"
	# A stage that did not run says nothing: the comparison with an app too.
	case $said in
	*'not run: '*)
		echo "templates-check: a stage of ov plugin check did not run on the new plugin $1" >&2
		exit 1
		;;
	esac
}

# A plugin with a backend, built with the SDK of this tree in place of the release that the template names.
./ov plugin new notes-api --kind resource --no-install
(
	cd notes-api
	GOWORK=off go mod edit "-replace=github.com/omniviewdev/plugin-sdk=$root"
	GOWORK=off go mod tidy
	cd ui
	if [ -z "$pins" ]; then pnpm install --no-frozen-lockfile; else repin; fi
)
checked notes-api

# The id is the name of a package that the app shares, and the name has to be quoted in YAML and in TypeScript: a new
# plugin of neither may break.
if [ -z "$pins" ]; then
	./ov plugin new react --name "Ann's \"notes\": React"
	cd react/ui
else
	./ov plugin new react --name "Ann's \"notes\": React" --no-install
	cd react/ui
	repin
fi
cd ../..
checked react
cd react/ui

for file in assets/entry.js assets/extensions.v2.json assets/views.js ui-facts.json; do
	[ -s "dist/$file" ] || {
		echo "templates-check: the build wrote no dist/$file" >&2
		exit 1
	}
done

cd ..
../ov plugin pack --version 0.1.0
../ov plugin verify dist/react.tar.gz

if [ -n "$app" ]; then
	npm pack "@omniviewdev/runtime@$app" --pack-destination "$work" --loglevel=error >/dev/null
	mkdir "$work/app"
	tar -xzf "$work"/omniviewdev-runtime-*.tgz -C "$work/app" package/dist/contract
	# verify ends with 1 when the verdict is fail: what decides is the fit.
	report=$(../ov plugin verify dist/react.tar.gz --host "$work/app/package/dist/contract" --host-sdk "$root" --format json) || true
	case $report in
	*'"fit": "fits"'*) echo "templates-check: the app build of @omniviewdev/runtime@$app has what the plugin uses" ;;
	*)
		printf '%s\n' "$report" >&2
		echo "templates-check: a new plugin does not fit the app build of @omniviewdev/runtime@$app" >&2
		exit 1
		;;
	esac
fi

echo "templates-check: ov plugin new makes plugins of both kinds that install and pass ov plugin check"
