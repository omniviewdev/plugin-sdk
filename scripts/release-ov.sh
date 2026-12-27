#!/bin/sh
# Build the ov release archives for one SDK tag. A person runs this by hand; no workflow does.
#
#   scripts/release-ov.sh <version> <out-dir>
#
# <version> is the tag, with or without the leading v (v0.59.0 or 0.59.0). Run it from a clean checkout of the tag:
# the script refuses a tree with uncommitted or untracked files. It builds ov for darwin, linux and windows on amd64
# and arm64 with -trimpath, -buildvcs=false and CGO_ENABLED=0, stamps the version into the binary, and writes into
# <out-dir>:
#
#   ov_<version>_<os>_<arch>.tar.gz   (ov_<version>_windows_<arch>.zip for windows)
#   SHA256SUMS
#
# The build needs no network. Unless you set them, GOFLAGS is -mod=readonly, GOPROXY is off and GOTOOLCHAIN is local,
# so a missing module or a Go older than go.mod fails instead of downloading. Before the first run on a machine, run
# `go mod download` in the checkout once: it fetches every module in go.sum, the ones only windows uses included, so
# all six targets then build offline. Or set GOPROXY (for example GOPROXY=https://proxy.golang.org) or GOTOOLCHAIN
# yourself to allow the download.
#
# File times are SOURCE_DATE_EPOCH when set, else the time of the commit being built, so the same commit gives the
# same archives. Upload them with `gh release upload <tag> <out-dir>/*`. The script never uploads and never tags.
#
# OV_RELEASE_TARGETS overrides the target list (space-separated <os>/<arch>, each one of the six above) and
# OV_RELEASE_ALLOW_DIRTY=1 skips the clean-tree check. Both exist for the release test; do not use either for a tag.
set -eu
# A target is text, never a pattern.
set -f

if [ "$#" -ne 2 ]; then
	echo "usage: $0 <version> <out-dir>" >&2
	exit 2
fi

version=${1#v}
case "$version" in
'' | *[!0-9A-Za-z.+-]*)
	echo "release-ov: version must hold only letters, digits, '.', '+' and '-': $1" >&2
	exit 2
	;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
targets=${OV_RELEASE_TARGETS:-"darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"}

# Check every target against the fixed list before the script touches the disk. scripts/releasepack checks it again.
seen=" "
for target in $targets; do
	case "$target" in
	darwin/amd64 | darwin/arm64 | linux/amd64 | linux/arm64 | windows/amd64 | windows/arm64) ;;
	*)
		echo "release-ov: unsupported target: $target" >&2
		exit 2
		;;
	esac
	case "$seen" in
	*" $target "*)
		echo "release-ov: unsupported target (listed twice): $target" >&2
		exit 2
		;;
	esac
	seen="$seen$target "
done
case "$targets" in
*[!\ ]*) ;;
*)
	echo "release-ov: unsupported target: none given" >&2
	exit 2
	;;
esac

if [ "${OV_RELEASE_ALLOW_DIRTY:-}" != 1 ]; then
	if ! changes=$(git -C "$root" status --porcelain); then
		echo "release-ov: $root is not a git checkout" >&2
		exit 1
	fi
	if [ -n "$changes" ]; then
		echo "release-ov: the tree has uncommitted changes or untracked files; build from a clean checkout of the tag" >&2
		exit 1
	fi
fi

epoch=${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct)}

mkdir -p "$2"
out=$(cd "$2" && pwd)

stage=$(mktemp -d "${TMPDIR:-/tmp}/release-ov.XXXXXX")
trap 'rm -rf "$stage"' EXIT

cd "$root"
export CGO_ENABLED=0
export GOFLAGS="${GOFLAGS:--mod=readonly}"
export GOPROXY="${GOPROXY:-off}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-local}"

# ov is a module of its own (cmd/ov/go.mod). A workspace of the two builds it with the SDK of this tree.
export GOWORK="$stage/go.work"
(cd "$stage" && go work init "$root" "$root/cmd/ov")

set --
for target in $targets; do
	goos=${target%/*}
	goarch=${target#*/}
	name=ov
	if [ "$goos" = windows ]; then
		name=ov.exe
	fi
	mkdir -p "$stage/${goos}_${goarch}"
	if ! GOOS=$goos GOARCH=$goarch go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$version" \
		-o "$stage/${goos}_${goarch}/$name" ./cmd/ov 2>"$stage/build.log"; then
		cat "$stage/build.log" >&2
		if grep -q -e 'module lookup disabled' -e 'cannot find module' -e 'missing go.sum entry' \
			-e 'updates to go.mod needed' "$stage/build.log"; then
			echo "release-ov: the build needs modules that are not in the module cache, and the network is off." >&2
			echo "release-ov: run \`go mod download\` first (it fetches every module in go.sum, the ones only windows uses" >&2
			echo "release-ov: included), or set GOPROXY to allow the download, then run this script again." >&2
		fi
		exit 1
	fi
	cat "$stage/build.log" >&2
	set -- "$@" "$goos/$goarch=$stage/${goos}_${goarch}/$name"
done

go run ./scripts/releasepack -version "$version" -epoch "$epoch" -license LICENSE -out "$out" "$@"
