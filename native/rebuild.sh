#!/bin/sh
# 用已有种子在全新目录重建标量核心，不启动宿主、Node 或 Python。
set -eu
[ "$#" = 2 ] && [ -x "$1" ] && [ ! -e "$2" ] || {
    echo "usage: $0 /absolute/seed /absolute/new-directory" >&2
    exit 2
}
case "$1:$2" in /*:/*) ;; *) exit 2 ;; esac
home=$(CDPATH='' cd "$(dirname "$0")" && pwd)
mkdir -m 700 "$2"
cd "$2"
"$1" < "$home/compiler.lang-go" > stage0.ll
test -s stage0.ll
prev=stage0
for stage in stage1 stage2; do
    clang -O3 -Wno-override-module -DLANG_COMPILER "$prev.ll" "$home/runtime.c" -o "$stage"
    "./$stage" < "$home/compiler.lang-go" > "$stage.ll"
    cmp "$prev.ll" "$stage.ll"
    prev=$stage
done
echo 'stage0 == stage1 == stage2'
