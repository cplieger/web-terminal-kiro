#!/usr/bin/env bash
# scripts/assert-emit.sh gates the image build on the served page's module graph:
# every module the import map names is emitted, and every bare specifier an
# emitted module imports is a key of that map. A healthy build never takes its
# refusal branches, so each case here plants a page and a vendor tree that should
# be refused and checks the exit status and the code it prints.
#
# Lint directives, each against a stated guarantee:
#   SC2015 - `[ cond ] && ok || no` cannot mis-fire: lib.sh's ok/no return 0
#     unconditionally by design.
# shellcheck disable=SC2015
set -u

# shellcheck source-path=SCRIPTDIR
. "$(dirname -- "$0")/lib.sh"
new_workdir >/dev/null

# Overridable so a red-check can point the test at a mutated /tmp copy.
ASSERT_EMIT="${WT_ASSERT_EMIT:-$REPO_ROOT/scripts/assert-emit.sh}"
if [ ! -r "$ASSERT_EMIT" ]; then
  printf 'harness error: assert-emit.sh is not readable at %s\n' "$ASSERT_EMIT" >&2
  exit 1
fi

# plant <case> <module line>: a page mapping lib-a and lib-b, an app.js importing
# lib-a, and a vendored lib-b module whose one line is the given text.
plant() {
  local dir=$WORK/$1
  mkdir -p "$dir/static/vendor/lib-a" "$dir/static/vendor/lib-b"
  cat >"$dir/index.html" <<'HTML'
<script type="importmap">
  {
    "imports": {
      "lib-a": "/vendor/lib-a/a.js",
      "lib-b": "/vendor/lib-b/b.js"
    }
  }
</script>
HTML
  printf 'import { a } from "lib-a";\n' >"$dir/static/app.js"
  printf 'export const a = 1;\n' >"$dir/static/vendor/lib-a/a.js"
  printf '%s\n' "$2" >"$dir/static/vendor/lib-b/b.js"
}

# run_case <case>: runs assert-emit.sh on the planted case, leaving its exit
# status in $rc and its stderr in $err.
run_case() {
  local dir=$WORK/$1
  err=$(sh "$ASSERT_EMIT" "$dir/index.html" "$dir/static" 2>&1 >/dev/null)
  rc=$?
}

plant mapped 'import { a } from "lib-a"; // the mapped sibling'
run_case mapped
[ "$rc" -eq 0 ] \
  && ok "a page whose modules import only mapped specifiers passes" \
  || no "mapped page" "exit $rc, want 0: $err"

plant comment 'import { x } from "unmapped"; // a trailing comment'
run_case comment
[ "$rc" -eq 1 ] && printf '%s' "$err" | grep -q 'importmap-unmapped: a served module imports unmapped,' \
  && ok "an unmapped import followed by a comment is refused as importmap-unmapped" \
  || no "trailing comment" "exit $rc, want 1 naming unmapped: $err"

plant attribute "import data from 'unmapped-json' with { type: \"json\" };"
run_case attribute
[ "$rc" -eq 1 ] && printf '%s' "$err" | grep -q 'importmap-unmapped: a served module imports unmapped-json,' \
  && ok "an unmapped import with an import attribute is refused as importmap-unmapped" \
  || no "import attribute" "exit $rc, want 1 naming unmapped-json: $err"

plant reexport 'export * from "unmapped-reexport" // no semicolon'
run_case reexport
[ "$rc" -eq 1 ] && printf '%s' "$err" | grep -q 'importmap-unmapped: a served module imports unmapped-reexport,' \
  && ok "an unmapped re-export followed by a comment is refused as importmap-unmapped" \
  || no "re-export" "exit $rc, want 1 naming unmapped-reexport: $err"

plant wrapper 'import "imports";'
run_case wrapper
[ "$rc" -eq 1 ] && printf '%s' "$err" | grep -q 'importmap-unmapped: a served module imports imports,' \
  && ok "the map's \"imports\" wrapper is not taken for a key" \
  || no "imports wrapper" "exit $rc, want 1 naming imports: $err"

report
