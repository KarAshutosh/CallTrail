#!/bin/sh
# Builds dist/<system>/ for every supported system: the program, and next to it
# the languages folder, and dist/browser/ for web pages. Needs only Go.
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
# For web pages. Go's own wasm_exec.js has to be from the same version of Go.
out=dist/browser
mkdir -p "$out"
GOOS=js GOARCH=wasm go build -trimpath -ldflags "-s -w" -o "$out/calltrail.wasm" ./browser
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" browser/calltrail.js THIRD-PARTY.txt "$out/"
cp -R dist/languages "$out/"
rm -rf dist/languages
