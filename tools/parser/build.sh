#!/bin/sh
# Rebuilds the parser.wasm files under packs/. Only needed when adding a
# language or updating a grammar; the results are checked in.
# Needs git and Zig 0.17+ (https://ziglang.org). Usage: tools/parser/build.sh [zig]
set -eu
ZIG=${1:-zig}
HERE=$(cd "$(dirname "$0")" && pwd)
PACKS=$HERE/../../packs
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# fetch <directory> <repository> <commit>
fetch() {
  git init -q "$WORK/$1"
  git -C "$WORK/$1" fetch -q --depth 1 "https://github.com/$2" "$3"
  git -C "$WORK/$1" -c advice.detachedHead=false checkout -q FETCH_HEAD
}
# build <symbol> <directory holding src/> <output>
build() {
  scanner=
  [ ! -f "$WORK/$2/src/scanner.c" ] || scanner=$WORK/$2/src/scanner.c
  (cd "$WORK" && "$ZIG" cc -target wasm32-wasi -mexec-model=reactor -O2 -s \
    -DCW_LANGUAGE="tree_sitter_$1" -Icore/lib/include -Icore/lib/src "-I$2/src" \
    "$HERE/shim.c" core/lib/src/lib.c "$2/src/parser.c" $scanner -o "$PACKS/$3")
  chmod 644 "$PACKS/$3"
  echo "built packs/$3"
}

fetch core tree-sitter/tree-sitter a1e07467b9bcfffe154936c496450ef0f7c0e80a
fetch python tree-sitter/tree-sitter-python 293fdc02038ee2bf0e2e206711b69c90ac0d413f
fetch typescript tree-sitter/tree-sitter-typescript f975a621f4e7f532fe322e13c4f79495e0a7b2e7
fetch java tree-sitter/tree-sitter-java 94703d5a6bed02b98e438d7cad1136c01a60ba2c
fetch go tree-sitter/tree-sitter-go 1547678a9da59885853f5f5cc8a99cc203fa2e2c
fetch c tree-sitter/tree-sitter-c b780e47fc780ddc8da13afa35a3f4ed5c157823d
fetch cpp tree-sitter/tree-sitter-cpp f41e1a044c8a84ea9fa8577fdd2eab92ec96de02

build python python python/python.wasm
build typescript typescript/typescript javascript/typescript.wasm
build tsx typescript/tsx javascript/tsx.wasm
build java java java/java.wasm
build go go go/go.wasm
build c c c-cpp/c.wasm
build cpp cpp c-cpp/cpp.wasm
