#!/bin/sh
# Builds dist/<system>/ for every supported system: the program, and next to it
# the languages folder. Needs only Go.
set -eu
cd "$(dirname "$0")"
rm -rf dist
mkdir -p dist/languages
for p in packs/*/; do
	n=$(basename "$p")
	go run . pack "packs/$n" "dist/languages/$n.calltrail"
done
for t in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
	os=${t%/*} arch=${t#*/}
	out=dist/$os-$arch
	ext=
	[ "$os" = windows ] && ext=.exe
	mkdir -p "$out"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$out/calltrail$ext" .
	cp -R dist/languages THIRD-PARTY.txt "$out/"
done
rm -rf dist/languages
