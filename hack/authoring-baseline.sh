#!/usr/bin/env bash
# Authoring baseline: follow today's plugin-authoring path from an empty folder and record where it breaks.
#
#   bash hack/authoring-baseline.sh
#
# What it does, in a temp folder outside any checkout:
#   1. Guide path. Runs the commands of omniview docs/plugin-development.md section 1.4 ("Creating a New Plugin") as
#      written, then each step a reader would need next (go.mod, the SDK dependency, the UI's npm packages), and
#      checks the guide's claims against the code it names.
#   2. Quickstart path. Runs the commands of the SDK docs/quickstart.md against an export of the SDK, then tries to use
#      the example it ends on as a plugin folder.
#   3. Dev-link. Runs the checks the host's dev server makes before it builds a linked folder (a pkg/ directory,
#      `go build ./pkg`, `pnpm run dev` in ui/). It does NOT link: a link writes the plugin into a development
#      instance's state, which this script never touches (see "Not attempted" in the report).
# It records every step with its result, time and output, and writes docs/plugins/BASELINE.md.
#
# Exit code: 0 when the report was written, even if steps failed (the failures are the result). Non-zero (1) only
# when the script could not do its job: a pinned input could not be read, or the report could not be written.
#
# Pinned inputs (the guide is deleted from omniview main by the W2 phase, so the script never reads a moving checkout):
#   OMNIVIEW_REF   omniview commit holding docs/plugin-development.md.        Default: cc4ef46 (full hash below).
#   OMNIVIEW_REPO  optional: a path to an omniview clone, worktree or .git directory that has that commit.
#                  Unset: the files are fetched from raw.githubusercontent.com at OMNIVIEW_REF.
#   SDK_REF        plugin-sdk commit whose docs/quickstart.md and example are followed.  Default: 220cc97.
#                  Use SDK_REF=HEAD to re-measure the path as the current checkout has it.
#   SDK_REPO       optional: the plugin-sdk repository to export SDK_REF from. Default: the one holding this script.
#                  Unset and the commit is not there: a tarball is fetched from codeload.github.com.
#   SDK_PIN        optional: plugin-sdk module version for the guide's plugin. Default: the version pinned by
#                  omniview's go.mod at OMNIVIEW_REF.
# Other:
#   BASELINE_OUT   report path. Default: docs/plugins/BASELINE.md in this repository.
#   BASELINE_ENV   words describing the machine for the timing label, e.g. "2-CPU container on Apple arm64".
#
# Network: needs github.com (module download, raw files) and the npm registry.
# Never touched: ~/.omniview, ~/.omniview-dev, any running Omniview, any plugin install. Go's module and build
# caches are used as they are (warm caches are what the five-minute target assumes); the npm and pnpm caches are
# redirected into the temp folder where the tool honours it. The temp folder is removed on exit.
#
# To measure on a limited machine, run it in a container, for example (one measurement at a time):
#   docker run --rm --cpus 2 -v "$PWD":/work -w /work -e BASELINE_ENV="2-CPU container on Apple arm64" \
#     <image with go, node, pnpm, git, curl, perl> bash hack/authoring-baseline.sh

set -uo pipefail

OMNIVIEW_REF=${OMNIVIEW_REF:-cc4ef4617}
SDK_REF=${SDK_REF:-220cc97}
# Full hashes of the defaults, for fetches by raw URL and tarball.
case $OMNIVIEW_REF in cc4ef4617) OMNIVIEW_FETCH_REF=cc4ef46177721ae681a2b4d696d58fb1e66466d0 ;; *) OMNIVIEW_FETCH_REF=$OMNIVIEW_REF ;; esac
case $SDK_REF in 220cc97) SDK_FETCH_REF=220cc97aef9107c64ccbef79590e9904c4731c0e ;; *) SDK_FETCH_REF=$SDK_REF ;; esac

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SDK_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
SDK_REPO=${SDK_REPO:-$SDK_ROOT}
BASELINE_OUT=${BASELINE_OUT:-$SDK_ROOT/docs/plugins/BASELINE.md}

die() {
	printf 'authoring-baseline: %s\n' "$*" >&2
	exit 1
}

now() {
	perl -MTime::HiRes=time -e 'printf "%.3f\n", time' 2>/dev/null || date +%s
}

# ---------------------------------------------------------------------------------------------------------------
# Temp folder: outside any checkout, removed on exit.
# ---------------------------------------------------------------------------------------------------------------
WORK=$(mktemp -d "${TMPDIR:-/tmp}/authoring-baseline.XXXXXX") || die "cannot create a temp folder"
WORK=$(cd "$WORK" && pwd -P)
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT
if git -C "$WORK" rev-parse --git-dir >/dev/null 2>&1; then
	die "temp folder $WORK is inside a git checkout; set TMPDIR to a folder outside every checkout"
fi
mkdir -p "$WORK/steps" "$WORK/plugin-root" "$WORK/sdk" "$WORK/out" "$WORK/cache" "$WORK/data" "$WORK/state" "$WORK/pins" "$WORK/tmp"
: >"$WORK/steps.tsv"
SCRIPT_START=$(now)
export WORK
export GOWORK=off GOFLAGS=
# Keep the package managers' caches in the temp folder.
export npm_config_cache="$WORK/cache/npm"
export npm_config_update_notifier=false
export XDG_CACHE_HOME="$WORK/cache" XDG_DATA_HOME="$WORK/data" XDG_STATE_HOME="$WORK/state" COLUMNS=1000
# Whatever the tools put in a temp directory goes into ours too (npm writes a Node compile cache there).
export TMPDIR="$WORK/tmp" NODE_COMPILE_CACHE="$WORK/cache/node"

# ---------------------------------------------------------------------------------------------------------------
# Pinned inputs.
# ---------------------------------------------------------------------------------------------------------------
omni_file() { # path at OMNIVIEW_REF
	if [ -n "${OMNIVIEW_REPO:-}" ]; then
		git -C "$OMNIVIEW_REPO" -c safe.directory='*' show "$OMNIVIEW_REF:$1"
	else
		curl -fsSL --retry 2 "https://raw.githubusercontent.com/omniviewdev/omniview/$OMNIVIEW_FETCH_REF/$1"
	fi
}

export_sdk() { # into $1
	if git -C "$SDK_REPO" -c safe.directory='*' cat-file -e "$SDK_REF^{commit}" 2>/dev/null; then
		git -C "$SDK_REPO" -c safe.directory='*' archive "$SDK_REF" | tar -x -C "$1"
	else
		curl -fsSL --retry 2 "https://codeload.github.com/omniviewdev/plugin-sdk/tar.gz/$SDK_FETCH_REF" | tar -xz --strip-components=1 -C "$1"
	fi
}

GUIDE=$WORK/pins/plugin-development.md
omni_file docs/plugin-development.md >"$GUIDE" 2>"$WORK/pins/err" || die "cannot read docs/plugin-development.md at omniview $OMNIVIEW_REF: $(head -n 1 "$WORK/pins/err")"
omni_file go.mod >"$WORK/pins/omniview-go.mod" 2>/dev/null || die "cannot read go.mod at omniview $OMNIVIEW_REF"
omni_file ui-next/plugins/contract/admit.ts >"$WORK/pins/admit.ts" 2>/dev/null || die "cannot read ui-next/plugins/contract/admit.ts at omniview $OMNIVIEW_REF"
EXPORT_T0=$(now)
export_sdk "$WORK/sdk" || die "cannot export plugin-sdk $SDK_REF"
EXPORT_SECS=$(awk -v a="$EXPORT_T0" -v b="$(now)" 'BEGIN { printf "%.1f", b - a }')
[ -f "$WORK/sdk/docs/quickstart.md" ] || die "plugin-sdk $SDK_REF has no docs/quickstart.md"
QUICKSTART=$WORK/sdk/docs/quickstart.md

SDK_PIN=${SDK_PIN:-$(awk '$1 == "github.com/omniviewdev/plugin-sdk" { print $2; exit }' "$WORK/pins/omniview-go.mod")}
[ -n "$SDK_PIN" ] || die "cannot read the plugin-sdk pin from omniview go.mod at $OMNIVIEW_REF"
SDK_GO=$(awk '$1 == "go" { print $2; exit }' "$WORK/sdk/go.mod")
# The resource wire is a constant of pkg/resource/v2 in the refs before the contract table and a row of pkg/contract after it.
SDK_WIRE=$(awk '/^const WireVersion/ { print $NF; exit }' "$WORK/sdk/pkg/resource/v2/domain.go" 2>/dev/null)
[ -n "$SDK_WIRE" ] || SDK_WIRE=$(awk '$1 == "ResourceWire" { print $NF; exit }' "$WORK/sdk/pkg/contract/surfaces.go" 2>/dev/null)

FENCE='```'
# fence_block FILE HEADING-REGEX LANG: the first fenced block of that language after the heading, up to the next heading.
fence_block() {
	awk -v heading="$2" -v lang="$3" -v fence="$FENCE" '
		!on && $0 ~ heading { on = 1; next }
		on && !infence && (/^## / || /^### /) { exit }
		on && !infence && $0 == fence lang { infence = 1; next }
		on && infence && $0 == fence { exit }
		on && infence { print }
	' "$1"
}

SCAFFOLD=$(fence_block "$GUIDE" '^### 1\.4 ' bash)
[ -n "$SCAFFOLD" ] || die "section 1.4 of the guide at $OMNIVIEW_REF has no bash block"
QS_RUN=$(fence_block "$QUICKSTART" '^## 1\. ' sh)
QS_EXPECT=$(fence_block "$QUICKSTART" '^## 1\. ' text)
QS_BUILD=$(fence_block "$QUICKSTART" '^## 5\. ' sh)
[ -n "$QS_RUN" ] && [ -n "$QS_EXPECT" ] && [ -n "$QS_BUILD" ] || die "quickstart at $SDK_REF no longer has the sh blocks in sections 1 and 5 this script reads"
export SDK_PIN SDK_GO SDK_WIRE SDK_REF OMNIVIEW_REF GUIDE QUICKSTART

PD=$WORK/plugin-root/plugins/my-plugin # where section 1.4's commands put the plugin
SDKX=$WORK/sdk
export PD SDKX
printf '%s\n' "$QS_EXPECT" >"$WORK/pins/qs-expected.txt"

# ---------------------------------------------------------------------------------------------------------------
# Step runner. Each step has an id (g-* guide path, l-* the host's checks before a link, q-* quickstart path), a kind,
# a gap number from the plan ("-" when the plan has none) and a result.
#   kind: doc     a command the document gives, run as written
#         omitted a step the reader needs next that the document does not give
#         host    a check the host makes when a folder is linked
#         check   a claim of the document compared with the code or registry it names
# Result: PASS, FAIL, NOTE (a finding that is not a failure) or NOT ATTEMPTED.
# ---------------------------------------------------------------------------------------------------------------
STEP_CWD=$WORK
STEP_N=0

run_limited() {
	local secs=$1
	shift
	if command -v timeout >/dev/null 2>&1; then
		timeout "$secs" "$@"
	elif command -v gtimeout >/dev/null 2>&1; then
		gtimeout "$secs" "$@"
	else
		"$@"
	fi
}

record() { # id kind gap status secs title
	STEP_N=$((STEP_N + 1))
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$STEP_N" "$1" "$2" "$3" "$4" "$5" "$6" >>"$WORK/steps.tsv"
}

step() { # id kind gap title command [displayed-command]
	local id=$1 kind=$2 gap=$3 title=$4 cmd=$5 t0 t1 rc status
	printf '%s\n' "${6:-$cmd}" >"$WORK/steps/$id.cmd"
	t0=$(now)
	(cd "$STEP_CWD" && eval "$cmd") >"$WORK/steps/$id.out" 2>&1
	rc=$?
	t1=$(now)
	status=PASS
	[ $rc -ne 0 ] && status=FAIL
	record "$id" "$kind" "$gap" "$status" "$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.1f", b - a }')" "$title"
}

mark() { # id kind gap status title text [seconds]
	printf '%s\n' "$6" >"$WORK/steps/$1.out"
	: >"$WORK/steps/$1.cmd"
	record "$1" "$2" "$3" "$4" "${7:-0.0}" "$5"
}

printf '%s\n' "$SCAFFOLD" >"$WORK/pins/scaffold.sh"
printf '%s\n' "$QS_RUN" >"$WORK/pins/qs-run.sh"
printf '%s\n' "$QS_BUILD" >"$WORK/pins/qs-build.sh"

# ----- Guide path ------------------------------------------------------------------------------------------------
STEP_CWD=$WORK/plugin-root
step g-scaffold doc - "Run section 1.4's commands as written, in an empty folder" 'bash "$WORK/pins/scaffold.sh"' "$SCAFFOLD"

STEP_CWD=$PD
step g-layout check 3 "Section 1.2's layout and a buildable module exist after section 1.4" '
missing=
for f in plugin.yaml pkg/main.go ui/src/entry.ts ui/package.json ui/vite.config.ts go.mod; do
  [ -e "$f" ] || missing="$missing $f"
done
echo "files written by section 1.4:"; find . -type f | sort
if [ -n "$missing" ]; then
  echo "missing:$missing"
  echo "(ui/package.json and ui/vite.config.ts are in section 1.2 layout; go.mod is needed by any build)"
  exit 1
fi'

STEP_CWD=$PD/ui
step l-ui-dev host 3 "UI dev server command the host runs in ui/ (pnpm run dev --port N --strictPort --host 127.0.0.1)" '
run_limited 60 pnpm run dev --port 5199 --strictPort --host 127.0.0.1'

STEP_CWD=$PD
step g-go-build-doc doc 3 "Build the Go entry point as the guide leaves it (go build ./pkg)" '
go build -o "$WORK/out/my-plugin" ./pkg'

step g-go-mod omitted - "Create go.mod and add plugin-sdk (the guide does not say how)" '
go mod init example.com/my-plugin &&
go get "github.com/omniviewdev/plugin-sdk@$SDK_PIN" &&
go mod tidy'

step l-go-build host - "Host's dev build command: go build -o <bin> ./pkg" '
go build -o "$WORK/out/my-plugin" ./pkg && echo "built: $(wc -c < "$WORK/out/my-plugin" | tr -d " ") bytes"'

step g-go-replace omitted - "Add the grpc replace the SDK's own go.mod carries (the guide does not mention it)" '
line=$(grep -E "^replace[[:space:]]+google.golang.org/grpc" "$SDKX/go.mod")
echo "from plugin-sdk go.mod: $line"
target=$(printf "%s" "$line" | sed -E "s#^replace +google.golang.org/grpc +=> +##")
go mod edit -replace "google.golang.org/grpc=${target% *}@${target##* }" &&
go mod tidy'

step l-go-build-replaced host - "Host's dev build command again, with the replace: go build -o <bin> ./pkg" '
go build -o "$WORK/out/my-plugin" ./pkg && echo "built: $(wc -c < "$WORK/out/my-plugin" | tr -d " ") bytes"'

mkdir -p "$PD/manifestcheck"
cat >"$PD/manifestcheck/main.go" <<'EOF'
package main

import (
	"fmt"
	"os"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func main() {
	f, err := os.Open("plugin.yaml")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	var m config.PluginMeta
	if err := m.Load(f); err != nil {
		fmt.Println("manifest rejected:", err)
		os.Exit(1)
	}
	fmt.Printf("manifest accepted: id=%s capabilities=%v\n", m.ID, m.Capabilities)
}
EOF
step g-manifest check - "The guide's plugin.yaml loads under the SDK's pkg/config" 'go run ./manifestcheck'
rm -rf "$PD/manifestcheck"

step g-entry-admission check 3 "The guide's ui/src/entry.ts has the export the host admits" '
export_name=$(sed -n "s/^export const CONTRIBUTION_EXPORT_V1 = .\(.*\).;.*/\1/p" "$WORK/pins/admit.ts" | head -n 1)
echo "host admit.ts (omniview $OMNIVIEW_REF) reads this bundle export: ${export_name:-<not found>}"
echo "guide entry.ts:"; sed "s/^/  /" ui/src/entry.ts
if [ -n "$export_name" ] && grep -q "$export_name" ui/src/entry.ts; then exit 0; fi
echo "entry.ts does not export $export_name; it has a default export of {routes, components}, the old-shell shape"
exit 1'

step g-old-ui-refs check 3 "The guide teaches only the new UI" '
n=$(grep -c -E "base-ui|ThemeDefinitionV1" "$GUIDE")
echo "lines of the guide naming base-ui or ThemeDefinitionV1: $n"
grep -n -E "base-ui|ThemeDefinitionV1" "$GUIDE" | cut -c1-160 | head -n 8
[ "$n" -eq 0 ]'

step g-go-version check 3 "The guide's Go prerequisite is at least the SDK's" '
claim=$(sed -n "/^### 1.1 /,/^### 1.2 /p" "$GUIDE" | grep -E "^\| Go " | head -n 1)
echo "guide section 1.1:        $claim"
echo "plugin-sdk $SDK_REF go.mod: go $SDK_GO"
claimed=$(printf "%s" "$claim" | awk -F"|" "{ gsub(/[ +]/, \"\", \$3); print \$3 }")
want=${SDK_GO%.*}
[ -n "$claimed" ] && [ "$(printf "%s\n%s\n" "$want" "$claimed" | sort -V | head -n 1)" = "$want" ]'

STEP_CWD=$PD/ui
step g-ui-install omitted 4 "Install the UI's npm packages (kit, runtime, vite plugin; the guide does not name them)" '
cat > package.json <<EOF2
{
  "name": "my-plugin-ui",
  "private": true,
  "type": "module",
  "scripts": { "dev": "vite" },
  "dependencies": { "@omniviewdev/kit": "*", "@omniviewdev/runtime": "*" },
  "devDependencies": { "@omniviewdev/vite-plugin": "*", "vite": "*" }
}
EOF2
if command -v pnpm >/dev/null 2>&1; then
  echo "+ pnpm install --lockfile-only --ignore-scripts"
  pnpm install --lockfile-only --ignore-scripts
else
  echo "+ npm install --package-lock-only --ignore-scripts"
  npm install --package-lock-only --ignore-scripts
fi'

step g-npm-packages check 4 "Which of the three UI packages are on the npm registry" '
rc=0
for p in @omniviewdev/kit @omniviewdev/runtime @omniviewdev/vite-plugin; do
  out=$(npm view "$p" version 2>&1); st=$?
  if [ $st -eq 0 ]; then echo "$p: published, latest $out"
  elif printf "%s" "$out" | grep -q E404; then echo "$p: not on npm (404)"; rc=1
  else echo "$p: registry query failed: $(printf "%s" "$out" | head -n 1)"; rc=1; fi
done
exit $rc'

# ----- Quickstart path -------------------------------------------------------------------------------------------
STEP_CWD=$SDKX
mark q-checkout doc - PASS "Get a checkout of the SDK (quickstart prerequisite)" \
	"Exported plugin-sdk $SDK_REF into the temp folder with git archive. A network clone would take longer; its time is not measured." "$EXPORT_SECS"

step q-run doc - "Quickstart section 1: run the provider with --smoke" '
bash "$WORK/pins/qs-run.sh" >"$WORK/out/qs-run.stdout" 2>"$WORK/out/qs-run.stderr"; rc=$?
cat "$WORK/out/qs-run.stdout"; cat "$WORK/out/qs-run.stderr"
[ $rc -eq 0 ] || exit $rc
diff "$WORK/out/qs-run.stdout" "$WORK/pins/qs-expected.txt" >/dev/null || { echo "stdout differs from the quickstart Expected output"; exit 1; }' "$QS_RUN"

step q-build doc - "Quickstart section 5: build the host-facing binary and smoke-run it" '
bash "$WORK/pins/qs-build.sh" >"$WORK/out/qs-build.stdout" 2>"$WORK/out/qs-build.stderr"; rc=$?
cat "$WORK/out/qs-build.stdout"; cat "$WORK/out/qs-build.stderr"
[ $rc -eq 0 ] || exit $rc
diff "$WORK/out/qs-build.stdout" "$WORK/pins/qs-expected.txt" >/dev/null || { echo "stdout differs from the quickstart checkpoint"; exit 1; }' "$QS_BUILD"

step q-docs-current check 3 "The SDK docs name the current wire version and SDK version" '
echo "resource wire in code (pkg/contract/surfaces.go, or pkg/resource/v2/domain.go before it): $SDK_WIRE;  SDK version the host pins: $SDK_PIN"
bad=0
for f in docs/*.md; do
  hdr=$(head -n 12 "$f")
  if printf "%s" "$hdr" | grep -q -i "supersede"; then continue; fi
  for w in $(printf "%s" "$hdr" | grep -o -i -E "resource( RPC)? wire .[0-9]+" | grep -o -E "[0-9]+$"); do
    [ "$w" = "$SDK_WIRE" ] || { echo "$f: header says resource wire $w"; bad=1; }
  done
  for v in $(printf "%s" "$hdr" | grep -o -E "(targets|target) SDK v[0-9]+\.[0-9]+\.[0-9]+" | grep -o -E "v[0-9.]+$"); do
    [ "$v" = "$SDK_PIN" ] || { echo "$f: header targets SDK $v, host pins $SDK_PIN"; bad=1; }
  done
done
[ $bad -eq 0 ] || exit 1
echo "all headers current"'

step q-ends-linked check 11 "The quickstart ends with the example linked and loaded in Omniview" '
if grep -n -i -E "dev.?link|link (the|your|this) (plugin|folder|example)|plugins page|omniview-dev plugin" docs/quickstart.md; then exit 0; fi
echo "docs/quickstart.md has no instruction to link or load the example. Its last section, Installation and launch boundary, says:"
grep -n -E "does not supply a host installer|Use your host" docs/quickstart.md | cut -c1-200
exit 1'

STEP_CWD=$SDKX/examples/resource-plugin
step q-link-example host 2 "Use the SDK example as the plugin folder: the host's pkg/ check and go build ./pkg" '
if [ ! -d pkg ]; then
  echo "Plugin pkg/ directory does not exist: $PWD/pkg   (the host dev server refuses a linked folder with no pkg/)"
fi
echo "folder holds: $(ls | tr "\n" " ")"
go build -o "$WORK/out/example" ./pkg'

# ----- Not attempted -----------------------------------------------------------------------------------------------
mark l-link host 11 "NOT ATTEMPTED" "Link the folder (plugins page, pick a development folder; or omniview-dev plugin dev link)" \
	"Not run, so that no run of this script can leave a linked plugin or touch a development instance. Linking installs the folder as a development plugin in a running Omniview's state root (by default a profile under ~/.omniview-dev/profiles/<workspace>/state/plugins), and the terminal route needs a running development instance built with the devcontrol tag; release builds link a stub. The steps above reproduce the checks the host makes before it builds a linked folder (pkg/, go build ./pkg, the UI dev command); the link itself needs a person or a development instance."
mark l-load host 11 "NOT ATTEMPTED" "Plugin loaded and visible in the app" \
	"Not run: it needs the link above. Time from nothing to a loaded plugin is therefore not measured; the report gives the time to the last step the script can reach."

SCRIPT_END=$(now)

# ---------------------------------------------------------------------------------------------------------------
# Report.
# ---------------------------------------------------------------------------------------------------------------
tidy() { # no colour codes, no machine paths
	perl -pe 's/\e\[[0-9;?]*[A-Za-z]//g; s/\r//g' | sed -E -e "s#[^ \"]*/authoring-baseline\.[A-Za-z0-9]+#<tmp>#g" -e "s#authoring-baseline\.[A-Za-z0-9]+#<tmp>#g" -e "s#${HOME:-/nonexistent}#~#g"
}

secs_sum() { awk -F '\t' -v p="$1" 'index($2, p) == 1 { s += $6 } END { printf "%.1f", s }' "$WORK/steps.tsv"; }
count_status() { awk -F '\t' -v s="$1" '$5 == s { n++ } END { print n + 0 }' "$WORK/steps.tsv"; }
gap_cell() { awk -F '\t' -v g="$1" '$4 == g && $5 == "FAIL" { printf "%s`%s`", (n++ ? ", " : ""), $2 } END { if (!n) printf "none" }' "$WORK/steps.tsv"; }

REPORT=$WORK/BASELINE.md
CPUS=$( (nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null) | head -n 1)
MACHINE=${BASELINE_ENV:-"$(uname -s) $(uname -m), ${CPUS:-unknown} CPUs visible, not CPU-limited"}
TOTAL=$(awk -v a="$SCRIPT_START" -v b="$SCRIPT_END" 'BEGIN { printf "%.1f", b - a }')
FAILS=$(count_status FAIL)
RAN=$(awk -F '\t' '$5 == "PASS" || $5 == "FAIL" { n++ } END { print n + 0 }' "$WORK/steps.tsv")
FAILED_IDS=$(awk -F '\t' '$5 == "FAIL" { printf "%s`%s`", (n++ ? ", " : ""), $2 } END { if (!n) printf "none" }' "$WORK/steps.tsv")

{
	cat <<EOF
# Authoring baseline

Generated by \`hack/authoring-baseline.sh\`. Rerun the script to refresh; do not edit by hand.

This is the path a person follows today to write a plugin and get it into Omniview, run from an empty temp folder outside any checkout. The target in the agent-written plugins plan is under five minutes from \`ov plugin new\` to a plugin loaded in a development build, with no hand edits.

## What was run

| Input | Value |
| --- | --- |
| Omniview guide | \`docs/plugin-development.md\` section 1.4, read at omniview \`$OMNIVIEW_REF\` (the W2 phase deletes the file from \`main\`) |
| SDK quickstart and example | \`docs/quickstart.md\` and \`examples/resource-plugin\`, exported from plugin-sdk \`$SDK_REF\` |
| SDK version for the guide's plugin | \`$SDK_PIN\`, read from omniview's \`go.mod\` at \`$OMNIVIEW_REF\` |
| Run | $(date -u +%Y-%m-%dT%H:%M:%SZ) |
| Machine | $MACHINE |
| Tools | $(go version | cut -d' ' -f3-), node $(node -v 2>/dev/null || echo none), pnpm $(pnpm -v 2>/dev/null || echo none), npm $(npm -v 2>/dev/null || echo none) |

The commands of both documents are extracted from the documents and run as written. Where the next step needs something the document does not give, the step is marked "omitted". Link and load were not run: see "Notes and steps not attempted".

## Result

- Steps run: $RAN. Failed: $FAILS. Notes: $(count_status NOTE). Not attempted: $(count_status "NOT ATTEMPTED").
- Failing steps: $FAILED_IDS

## Gaps from the plan

| Gap | What the baseline shows | Failing steps |
| --- | --- | --- |
| 2. The SDK example has no \`./pkg\` | The SDK's only example cannot be built the way the host builds a linked folder | $(gap_cell 2) |
| 3. The main guide teaches an old-shell \`entry.ts\` and the old theme engine; SDK docs go stale | The guide's scaffold has no \`go.mod\`, no UI package and an entry the host does not admit; its Go prerequisite is below the SDK's; the SDK docs' version headers are behind | $(gap_cell 3) |
| 4. \`@omniviewdev/kit\` is not on npm | A UI cannot be installed outside the omniview checkout | $(gap_cell 4) |
| 11. Linking needs a person or a \`devcontrol\` build | The quickstart stops before the app, and the link was not run | $(gap_cell 11), \`l-link\` and \`l-load\` not attempted |

Failing steps outside the plan's list of twelve gaps (gap \`-\`): $(gap_cell -).

## Time

Local approximation, $MACHINE, to be re-recorded on the CI runner class. Inputs: omniview \`$OMNIVIEW_REF\`, plugin-sdk \`$SDK_REF\`, the npm registry as it was at the run time above. Go module and build caches as found on the machine; network time is included.

| Part | Seconds |
| --- | --- |
| Guide path: the \`g-*\` steps | $(secs_sum g-) |
| Host checks before a link: the \`l-*\` steps that ran | $(secs_sum l-) |
| Empty folder to the last step the script can reach (\`g-*\` and \`l-*\`) | $(awk -v a="$(secs_sum g-)" -v b="$(secs_sum l-)" 'BEGIN { printf "%.1f", a + b }') |
| Quickstart path: the \`q-*\` steps | $(secs_sum q-) |
| Whole script, including reading the pinned inputs | $TOTAL |

Time from nothing to a loaded plugin is not measured, because the path never reaches one. Linking and loading need a person and a running development instance, and the guide's own path fails before them. Reading time is not included.

## All steps

| # | Id | Kind | Gap | Result | Seconds | Step |
| --- | --- | --- | --- | --- | --- | --- |
EOF
	awk -F '\t' '{ printf "| %s | `%s` | %s | %s | %s | %s | %s |\n", $1, $2, $3, $4, $5, $6, $7 }' "$WORK/steps.tsv"
	cat <<EOF

Kind: \`doc\` = a command the document gives; \`omitted\` = a step the reader needs next that the document does not give; \`host\` = a check the host makes when a folder is linked; \`check\` = a claim of the document compared with the code or registry it names.

## Failing steps

Each failing step with its command and output (the last 40 lines of output).
EOF
	awk -F '\t' '$5 == "FAIL" { print $2 }' "$WORK/steps.tsv" | while read -r id; do
		title=$(awk -F '\t' -v i="$id" '$2 == i { print $7 }' "$WORK/steps.tsv")
		gap=$(awk -F '\t' -v i="$id" '$2 == i { print $4 }' "$WORK/steps.tsv")
		kind=$(awk -F '\t' -v i="$id" '$2 == i { print $3 }' "$WORK/steps.tsv")
		printf '\n### `%s`: %s\n\nKind: %s. Plan gap: %s.\n\nCommand:\n\n%stext\n' "$id" "$title" "$kind" "$gap" "$FENCE"
		tidy <"$WORK/steps/$id.cmd" | sed -e 's/[[:space:]]*$//' | sed '/./,$!d'
		printf '%s\n\nOutput:\n\n%stext\n' "$FENCE" "$FENCE"
		lines=$(wc -l <"$WORK/steps/$id.out" | tr -d ' ')
		if [ "$lines" -gt 40 ]; then printf '(%s earlier lines omitted)\n' "$((lines - 40))"; fi
		tail -n 40 "$WORK/steps/$id.out" | tidy | sed -e 's/[[:space:]]*$//'
		printf '%s\n' "$FENCE"
	done
	cat <<EOF

## Notes and steps not attempted
EOF
	awk -F '\t' '$5 == "NOTE" || $5 == "NOT ATTEMPTED" { print $2 }' "$WORK/steps.tsv" | while read -r id; do
		title=$(awk -F '\t' -v i="$id" '$2 == i { print $7 }' "$WORK/steps.tsv")
		status=$(awk -F '\t' -v i="$id" '$2 == i { print $5 }' "$WORK/steps.tsv")
		printf '\n### `%s`: %s (%s)\n\n' "$id" "$title" "$status"
		tidy <"$WORK/steps/$id.out"
	done
	cat <<EOF

## Cleanup

The script removes its temp folder on exit. It never links or installs a plugin and never reads or writes \`~/.omniview\` or \`~/.omniview-dev\`. The Go module and build caches are the machine's own; the npm cache and the pnpm cache and data directories were kept in the temp folder (pnpm only where it honours XDG variables).
EOF
} >"$REPORT"

mkdir -p "$(dirname "$BASELINE_OUT")" || die "cannot create $(dirname "$BASELINE_OUT")"
cp "$REPORT" "$BASELINE_OUT" || die "cannot write $BASELINE_OUT"
printf 'authoring-baseline: %s step(s) failed; report written to %s\n' "$FAILS" "$BASELINE_OUT"
exit 0
