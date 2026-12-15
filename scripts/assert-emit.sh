#!/bin/sh
# Assert every module the served page loads was emitted non-empty, and every bare
# specifier one of them imports is an importmap key. Canonical
# recipe, shared by the Dockerfile builder and scripts/dev-build.sh: a tsconfig
# outDir/rootDir change or a lib src-layout move otherwise yields a clean build
# whose page 404s at runtime.
#
# The vendor targets are DERIVED from static/index.html's own importmap (the same
# extraction tests/image-smoke.conf's smoke_verify() runs against the SERVED
# page), so adding an importmap entry cannot leave a build path unchecked. The
# emit list used to be hardcoded twice -- once here, once in dev-build.sh -- and
# a new entry could ship a page that 404s the module it just added. static/app.js
# is asserted separately: it is the <script type=module src>, not an importmap
# entry, and so is every module it imports by relative path.
#
# The bare specifiers are DERIVED from the emitted modules the same way: a library
# that starts importing another package (engine 6.6.0-dev.69 imports
# @cplieger/ui/link) otherwise ships a page whose module graph fails to resolve,
# and the terminal never renders.
#
# Usage: assert-emit.sh [index.html] [static-dir]
set -eu
page=${1:-static/index.html}
root=${2:-static}

targets=$(sed -n '/<script type="importmap">/,/<\/script>/p' "$page" \
  | grep -o '"/[^"]*"' | tr -d '"')
[ -n "$targets" ] || {
  printf 'ERROR importmap-empty: no importmap targets found in %s\n' "$page" >&2
  exit 1
}

# app.js's own sibling modules are not importmap entries either, so derive them
# from its relative imports; an absent app.js is reported by the loop below.
siblings=$(grep -o 'from "\./[^"]*\.js"' "${root}/app.js" 2>/dev/null \
  | sed 's/^from "\.//; s/"$//' || true)

for t in /app.js $siblings $targets; do
  [ -s "${root}${t}" ] || {
    printf 'ERROR tsc-emit-missing: %s is absent or empty after the tsc steps, so %s would 404 at runtime (outDir/rootDir or vendored src layout drift?)\n' \
      "${root}${t}" "$t" >&2
    exit 1
  }
done

# tsc prints each static import or re-export on one line, so a line match finds
# them all, in either quote style, and takes the specifier whatever follows its
# closing quote (a semicolon, a comment, an import attribute). A dynamic import()
# with a literal specifier is found anywhere on a line; a computed one is not seen.
# A key is read only from a line whose value is a path, so the map's "imports"
# wrapper is not taken for one.
keys=$(sed -n '/<script type="importmap">/,/<\/script>/p' "$page" \
  | sed -n 's/^[[:space:]]*"\([^"]*\)":[[:space:]]*"\/.*/\1/p')
q="\"'"
modules=$(find "${root}/vendor" -type f -name '*.js')
specs=$(
  # shellcheck disable=SC2086 # one path per word: emitted paths carry no space
  {
    sed -nE \
      -e "s/^(import|export)[[:space:]][^${q}]*[[:space:]]from[[:space:]]*[${q}]([^${q}./][^${q}]*)[${q}].*\$/\\2/p" \
      -e "s/^import[[:space:]]*[${q}]([^${q}./][^${q}]*)[${q}].*\$/\\1/p" \
      "${root}/app.js" $modules
    grep -ohE "import\([[:space:]]*[${q}][^${q}./][^${q}]*[${q}]" "${root}/app.js" $modules \
      | sed -E "s/^import\([[:space:]]*[${q}]//; s/[${q}]\$//" || true
  } | sort -u
)
[ -n "$specs" ] || {
  printf 'ERROR vendor-imports-empty: no bare import found in %s/app.js or under %s/vendor (the extraction is broken, or nothing was emitted)\n' \
    "$root" "$root" >&2
  exit 1
}
status=0
for s in $specs; do
  printf '%s\n' "$keys" | grep -qxF -- "$s" || {
    printf 'ERROR importmap-unmapped: a served module imports %s, which the importmap in %s does not map, so the page module graph fails to resolve\n' \
      "$s" "$page" >&2
    status=1
  }
done
exit "$status"
