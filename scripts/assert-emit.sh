#!/bin/sh
# Asserts the page's entry modules were emitted non-empty (app.js, the sibling
# modules app.js imports and every importmap target), and every bare specifier
# app.js or a vendored module imports is an importmap key. The Dockerfile builder
# and scripts/dev-build.sh both run it: an outDir/rootDir change, a library
# src-layout move or a newly imported package otherwise builds clean and 404s at
# runtime. Both lists are derived from the built page and modules, so a new
# importmap entry or import cannot go unchecked.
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
# is matched anywhere on a line by its leading string literal, so a concatenation
# is checked as that literal prefix and a fully computed specifier is not seen.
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
