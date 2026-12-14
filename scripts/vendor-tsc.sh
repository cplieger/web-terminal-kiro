#!/usr/bin/env bash
# Compile one vendored @cplieger TS package into static/vendor/<name>/: the whole
# src tree, or only the entries (paths under src-dir) and what they import.
# Shared by the Dockerfile and scripts/dev-build.sh so both compile with one flag set.
# Only regular files (-type f) reach tsc: a FIFO named *.ts in a crafted tarball
# would block the build forever.
# Usage: vendor-tsc.sh <tsc-binary> <label> <src-dir> <out-dir> [<entry>...]
set -euo pipefail
usage='usage: vendor-tsc.sh <tsc-binary> <label> <src-dir> <out-dir> [<entry>...]'
tsc=${1:?$usage}
label=${2:?$usage}
src=${3:?$usage}
out=${4:?$usage}
shift 4

if [ $# -gt 0 ]; then
  # tsc never emits a module it reaches by import from under node_modules, so
  # the entries compile from a copy of the tree's regular *.ts files.
  copy=$(mktemp -d)
  trap 'rm -rf "$copy"' EXIT
  while IFS= read -r -d '' f; do
    mkdir -p "$copy/$(dirname "$f")"
    cp "$src/$f" "$copy/$f"
  done < <(cd "$src" && find . -type f -name '*.ts' -print0)
  sources=()
  for e in "$@"; do
    [ -f "$copy/$e" ] || {
      printf 'ERROR %s-entry-missing: %s is not a regular file\n' "$label" "$src/$e" >&2
      exit 1
    }
    sources+=("$copy/$e")
  done
  src=$copy
else
  mapfile -t sources < <(find "$src" -type f -name '*.ts')
fi
[ "${#sources[@]}" -gt 0 ] || {
  printf 'ERROR %s-src-empty: no *.ts under %s (tarball or checkout layout changed?)\n' \
    "$label" "$src" >&2
  exit 1
}

"$tsc" \
  --module ESNext \
  --target ESNext \
  --moduleResolution bundler \
  --outDir "$out" \
  --rootDir "$src" \
  --skipLibCheck \
  --strict \
  "${sources[@]}"
