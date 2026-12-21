#!/bin/sh
# Build the ov release archives for one SDK tag. A person runs this by hand; no workflow does.
#
#   scripts/release-ov.sh <version> <out-dir>
#
# <version> is the tag, with or without the leading v (v0.59.0 or 0.59.0). The script builds ov for darwin, linux and
# windows on amd64 and arm64 with -trimpath and CGO_ENABLED=0, stamps the version into the binary, and writes into
# <out-dir>:
#
#   ov_<version>_<os>_<arch>.tar.gz   (ov_<version>_windows_<arch>.zip for windows)
#   SHA256SUMS
#
# File times are SOURCE_DATE_EPOCH when set, else the time of the commit being built, so the same commit gives the
# same archives. Upload them with `gh release upload <tag> <out-dir>/*`. The script never uploads and never tags.
#
# OV_RELEASE_TARGETS overrides the target list (space-separated <os>/<arch>); the release test sets it to build two.
set -eu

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
epoch=${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct)}

mkdir -p "$2"
out=$(cd "$2" && pwd)

stage=$(mktemp -d "${TMPDIR:-/tmp}/release-ov.XXXXXX")
trap 'rm -rf "$stage"' EXIT

cd "$root"
export GOWORK=off CGO_ENABLED=0

set --
for target in $targets; do
	goos=${target%/*}
	goarch=${target#*/}
	name=ov
	if [ "$goos" = windows ]; then
		name=ov.exe
	fi
	mkdir -p "$stage/${goos}_${goarch}"
	GOOS=$goos GOARCH=$goarch go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$stage/${goos}_${goarch}/$name" ./cmd/ov
	set -- "$@" "$goos/$goarch=$stage/${goos}_${goarch}/$name"
done

go run ./scripts/releasepack -version "$version" -epoch "$epoch" -license LICENSE -out "$out" "$@"
