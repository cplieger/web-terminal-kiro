# check=error=true

# --- Builder stage: compile Go server + vendor the web-terminal engine/UI TS ---
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS builder

SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Official Go tarballs currently set GOTOOLCHAIN=auto in $GOROOT/go.env; keep it
# explicit here so the builder's policy does not depend on that packaged default. A
# downloaded toolchain is checksum-database verified, so the tarball sha gate keeps
# its meaning when go.mod requires a newer toolchain.
ENV GOTOOLCHAIN=auto

# hadolint ignore=DL3008
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
    ca-certificates curl xz-utils && rm -rf /var/lib/apt/lists/*

# Go for building the web server. GO_VERSION and both per-arch tarball sha256
# pins move together, maintained by Renovate: the golang-amd64 / golang-arm64
# custom datasources (in cplieger/.github default.json) read go.dev's
# ?mode=json and rewrite GO_SHA256_AMD64 / GO_SHA256_ARM64 alongside GO_VERSION
# in one grouped "golang toolchain" PR (CI builds amd64 and arm64 natively).
# The `# go<version>` trailer on each sha line is the anchor Renovate uses to
# resolve that arch's digest — do not hand-edit; Renovate owns these lines.
# renovate: datasource=golang-version depName=golang
ARG GO_VERSION=1.27.5
# renovate: datasource=custom.golang-amd64 depName=golang-amd64
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91  # go1.27.5
# renovate: datasource=custom.golang-arm64 depName=golang-arm64
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb  # go1.27.5
RUN ARCH=$(dpkg --print-architecture) && \
    case "$ARCH" in \
      amd64) GO_SHA256="$GO_SHA256_AMD64" ;; \
      arm64) GO_SHA256="$GO_SHA256_ARM64" ;; \
      *) echo "unsupported arch: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" && \
    printf '%s  /tmp/go.tar.gz\n' "$GO_SHA256" | sha256sum -c - && \
    tar -C /usr/local -xzf /tmp/go.tar.gz && \
    rm /tmp/go.tar.gz
ENV PATH="/usr/local/go/bin:${PATH}"

# tsc — the TypeScript 7 native compiler (a Go binary) — compiles the browser
# client at build time (emit lands in static/app.js for go:embed). Matches
# apps/marotte's approach. Now that TS7 shipped stable, the native compiler is
# the `typescript` package's per-platform `tsc`
# (@typescript/typescript-linux-<arch>, published in lockstep with the
# metapackage). Runtime LSPs are not baked — the toolbelt engine installs
# them on demand from the /config/tools/tools.json manifest.
# renovate: datasource=npm depName=typescript
ARG TS_VERSION=7.0.2
# sha256 of the platform-specific tsc tarball, per arch. npm publishes SHA-512
# (dist.integrity), not this SHA-256, so the digests come from a different
# source than the version: Renovate bumps TS_VERSION and the repin
# postUpgradeTask recomputes both shas from the markers below in the same
# commit (the linux-x64 and linux-arm64 packages publish in lockstep).
# Upstream toolchain vuln tracking: the pinned 7.0.2 tsc binaries were built
# with Go 1.26.4 + golang.org/x/text v0.38.0, which govulncheck -mode=binary
# flags for GO-2026-5970 / GO-2026-5856 / GO-2026-4970. The compiler lives
# only in this discarded builder stage, so the residual risk is build/CI
# denial of service on crafted compiler input — nothing vulnerable ships in
# the runtime image. No rebuilt upstream package exists yet (7.0.2 is npm's
# latest). On the next TS native-compiler release: bump TS_VERSION and both
# shas together, then verify `go version -m` on both downloaded tsc binaries
# shows Go >= 1.26.5 and x/text >= v0.39.0, and re-run
# `govulncheck -mode=binary` as the gate. Never drop these sha256 checks or
# substitute an unpinned latest package while waiting.
# repin: dep=typescript url=https://registry.npmjs.org/@typescript/typescript-linux-x64/-/typescript-linux-x64-{version}.tgz
ARG TS_SHA256_X64=7ecad6f67377e831856367ab062ef394f21506a611405bf8ac0ff039348637d3
# repin: dep=typescript url=https://registry.npmjs.org/@typescript/typescript-linux-arm64/-/typescript-linux-arm64-{version}.tgz
ARG TS_SHA256_ARM64=c83d931ac9dd7549cde6e71246aa9d6a9812843023df3e277fe3b5dcf41dd0ea
RUN ARCH=$(dpkg --print-architecture) && \
    case "$ARCH" in \
      amd64) TS_ARCH="x64";   TS_SHA256="$TS_SHA256_X64" ;; \
      arm64) TS_ARCH="arm64"; TS_SHA256="$TS_SHA256_ARM64" ;; \
      *) echo "unsupported arch: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/tsc.tgz \
      "https://registry.npmjs.org/@typescript/typescript-linux-${TS_ARCH}/-/typescript-linux-${TS_ARCH}-${TS_VERSION}.tgz" && \
    printf '%s  /tmp/tsc.tgz\n' "$TS_SHA256" | sha256sum -c - && \
    tar -xz -C /tmp -f /tmp/tsc.tgz && \
    rm /tmp/tsc.tgz

# Nerd Font. kiro-cli's diff UI uses nerd-font private-use-area
# glyphs (line markers, file-type icons). System monospace fonts
# don't carry these, so they render as tofu (black squares) in
# the terminal display. Bundling one cell-width-icon Nerd Font +
# serving it via @font-face fixes that. The four Monaspace Neon NF
# WOFF2 faces come from GitHub's own Monaspace repo, which publishes
# official nerd-fonts-patched webfonts (the nerd-fonts release repo is
# OTF-only); WOFF2 halves the served bytes (~5.1 MB vs ~10.9 MB), and
# the swap was gated on a metrics check that covered HORIZONTAL metrics
# only: outlines and every PUA icon advance are identical to the
# previously bundled MonaspiceNe NFM OTFs (icons stay exactly one cell).
# The VERTICAL metrics are NOT identical, and that gap shipped a visible
# regression in v2.8.0 — these faces declare 0.945em ascent + 0.200em
# descent where the patched OTFs carried 0.995em + 0.250em, which is
# shorter than the terminal's 17px cell, so every row of application
# background gained a 1px unpainted stripe. web-terminal-ui's page.css used to
# restore the OTF pair with ascent-override/descent-override; it no longer
# does, because the row background is the run padding now and the cell owes
# the metrics nothing. What a Monaspace bump that moves those tables DOES
# need is the overlay's copied metrics re-measured — and no gate in this image
# can do that. The cell-contract gate below opens no font file, and the
# overlay's own build is forbidden from reading a Monaspace one, so its
# companion numbers are constants in cell.json rather than a measurement.
# Re-measuring them is a manual step in cplieger/web-terminal-glyphs whenever
# this pin moves.
# The faces grow the web-terminal-kiro
# binary via go:embed and ship pre-compressed over the wire.
#
# Its LICENSE travels with them: the SIL Open Font License 1.1 requires the
# copyright notice and the licence text to accompany every copy of the font,
# and serving the four woff2 files IS a copy. Every licence file lands under
# the name of the family it covers, because two differently-licensed families
# share this directory and a bare LICENSE beside five woff2 files names neither.
# renovate: datasource=github-releases depName=githubnext/monaspace
ARG MONASPACE_VERSION=v1.400
# sha256 per asset for this tag. Raw files at a git tag are as mutable as
# GitHub release assets (a force-pushed tag swaps the bytes under a fixed
# ref), so these gates are the real integrity anchor here.
# repin: dep=githubnext/monaspace url=https://raw.githubusercontent.com/githubnext/monaspace/{version}/LICENSE dest=MonaspaceNeonNF-LICENSE
ARG MONASPACE_LICENSE_SHA256=0e84e5f7dd6f05e74a00f2fb828ca43e489d954f5509ff0fa439ea18c0d35fe9
# repin: dep=githubnext/monaspace url=https://raw.githubusercontent.com/githubnext/monaspace/{version}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-Regular.woff2
ARG MONASPACE_REGULAR_SHA256=8063ea45b6997c658035a4d876f996ecfa306c88fd0541d35d533fb1f9400c84
# repin: dep=githubnext/monaspace url=https://raw.githubusercontent.com/githubnext/monaspace/{version}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-Bold.woff2
ARG MONASPACE_BOLD_SHA256=45f56dceff8e569d61b6e3168fe208432e7bf0bc3e56e41b4d754cc575a063bd
# repin: dep=githubnext/monaspace url=https://raw.githubusercontent.com/githubnext/monaspace/{version}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-Italic.woff2
ARG MONASPACE_ITALIC_SHA256=3d77eb9a5ec9e32c5ac7ea49c4325e5d6c8e5fefda7317527de905130a88f3cf
# repin: dep=githubnext/monaspace url=https://raw.githubusercontent.com/githubnext/monaspace/{version}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-BoldItalic.woff2
ARG MONASPACE_BOLDITALIC_SHA256=5dffc9465be18eb63263671f1f3ba266ede49043cb6b3edcd65ea993c909b3aa

# cplieger/web-terminal-glyphs is the tiling-glyph overlay: box drawing, block
# elements, shades, braille, Powerline and the Unicode mosaic blocks, drawn for
# Monaspace Neon NF's 1240/2000 em advance at 14px on a 17px row. It carries no
# letters, no digits and no space, which is why 00-tokens.css lists it FIRST in
# --font-mono and the text face behind it keeps its metrics and its look. It is
# what makes those ranges TILE: a font glyph cannot know its cell, so the text
# face's own box drawing leaves seams between rows and its shade lattices have
# periods that do not divide the cell. One asset serves four @font-face
# descriptor sets; the outlines are upright by design and must never be slanted
# or thickened.
#
# LICENSE and NOTICE are served beside the font: this repo is public and the font
# file is redistributed under Apache-2.0, whose section 4 requires both to travel
# with it. cell.json is the released CELL CONTRACT — the companion's advance and
# metrics, and the 14px/17px cell those glyphs are drawn for — and it is fetched
# for the gate after the CSS bundle rather than for the browser. The gate reads
# the CSS-side half of it (the stack and the cell numbers); the companion fields
# describe the font FILE, travel under the same release digest as the font, and
# are asserted against it in the overlay repo's own geometry tier. It lands in
# the same directory under the same per-family name so one derivation serves the
# image and scripts/dev-build.sh.
# renovate: datasource=github-releases depName=cplieger/web-terminal-glyphs
ARG WEB_TERMINAL_GLYPHS_VERSION=v1.1.10
# repin: dep=cplieger/web-terminal-glyphs url=https://github.com/cplieger/web-terminal-glyphs/releases/download/{version}/WebTerminalGlyphs.woff2
ARG WEB_TERMINAL_GLYPHS_SHA256=8f4720fa37eed4cdb3ca070d24fbbce85a5266b63c63e754d78a359509aeb94c
# repin: dep=cplieger/web-terminal-glyphs url=https://github.com/cplieger/web-terminal-glyphs/releases/download/{version}/cell.json dest=WebTerminalGlyphs-cell.json
ARG WEB_TERMINAL_GLYPHS_CELL_SHA256=67def948baef97343ab83d6eaeeb0573db598bd63d23982439bc3e1cb8471800
# repin: dep=cplieger/web-terminal-glyphs url=https://github.com/cplieger/web-terminal-glyphs/releases/download/{version}/LICENSE dest=WebTerminalGlyphs-LICENSE
ARG WEB_TERMINAL_GLYPHS_LICENSE_SHA256=c95bae1d1ce0235ecccd3560b772ec1efb97f348a79f0fbe0a634f0c2ccefe2c
# repin: dep=cplieger/web-terminal-glyphs url=https://github.com/cplieger/web-terminal-glyphs/releases/download/{version}/NOTICE dest=WebTerminalGlyphs-NOTICE
ARG WEB_TERMINAL_GLYPHS_NOTICE_SHA256=a5ac4badcc25b16fd3faed99e48caa48113a491cef3dbdd79d650243afefb4cb

WORKDIR /build
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod go mod download
# Only the files the network-heavy steps below actually need are copied
# before them, so a source edit doesn't invalidate the catalog compile,
# font fetch, or npm vendor fetch layers. The full tree lands after.
COPY required-tools.txt bundled-tools.json ./

# Bake the published tool catalog as the first-boot/offline fallback.
# The catalog (install knowledge for ~700 tools joined from the mise +
# aqua registries by cplieger/tool-catalog's daily publisher; both
# registries' MIT license texts travel INSIDE the JSON) is DATA on a
# daily upstream cadence — the runtime engine refreshes it at boot and
# on a schedule (TOOL_CATALOG_REFRESH), so this baked copy only serves
# a container that has never reached the publisher. Fetched from an
# IMMUTABLE release asset and gated on TOOL_CATALOG_SHA256 before use:
# `latest/download` was mutable, and TLS authenticates GitHub, not the
# artifact, so a swapped release asset (compromised publisher account)
# could replace the catalog between otherwise identical builds. That
# matters because catalog entries carry install recipes (including the
# `manual` shell-command source) executed by the root-running tool
# engine. `toolcatalog verify` below is a SEMANTIC coverage gate, not an
# authenticity one: it asserts every required-tools.txt name resolves to
# usable install knowledge for linux amd64+arm64 — a published catalog
# that drops a seed or migration tool FAILS THE BUILD here, and the
# runtime refresh re-runs the same check before every swap. The two
# checks cover different threats; both run, authenticity first.
# TOOL_CATALOG_VERSION + TOOL_CATALOG_SHA256 move together in one
# Renovate PR: Renovate bumps the version and the repin postUpgradeTask
# recomputes the digest from the marker below in the same commit. The
# `# tool-catalog <version>` trailer is that digest's version anchor, the
# same trailer model as the kiro-cli/golang per-arch sha pins; the
# grouping + repin rule lives in cplieger/.github's default.json, never
# in this repo's inherited renovate.json. The publisher's cadence is
# daily; the pin means the baked fallback is a REVIEWED catalog, while
# the runtime refresh keeps a running container current.
# renovate: datasource=github-releases depName=cplieger/tool-catalog
ARG TOOL_CATALOG_VERSION=v2026.12.15
# repin: dep=cplieger/tool-catalog url=https://github.com/cplieger/tool-catalog/releases/download/{version}/tool-catalog.json
ARG TOOL_CATALOG_SHA256=f3d56a5e77fab5b8e729ed282bf068b44d7e7f05167c978218362d860aba2221 # tool-catalog v2026.07.24.1907
ARG TOOL_CATALOG_URL=https://github.com/cplieger/tool-catalog/releases/download/${TOOL_CATALOG_VERSION}/tool-catalog.json
# The build-time verifier is the SAME module go.mod requires (the runtime engine
# that re-verifies required-tools.txt before every catalog swap), and that is now
# structural rather than checked: a `tool` directive in go.mod names the binary,
# so `go tool toolcatalog` can only ever be the version the engine links. This
# replaced a second pin here plus a toolbelt-pin-gate that compared the two --
# the gate that fail-closed every image build when this ARG sat at v2.4.1 while
# the grouped Go PR moved go.mod to v2.4.2. One pin cannot disagree with itself.
#
# It also drops a build-time network dependency. `go run <pkg>@<version>` resolves
# OUTSIDE the main module, so it re-fetched toolbelt and queried the module's
# latest version to report a deprecation; a 404 on either is the documented
# trigger to fall through to `direct`, direct means VCS, and this stage installs
# no git -- so a proxy hiccup failed the build on `unable to resolve git version`
# and said nothing about the catalog (measured on marotte's main, 2026-08-22, at
# this same step). Resolving through go.mod asks for neither query.
#
# Deliberately NOT `GOPROXY=off`, which marotte's copy of this step does carry:
# there `go mod download` writes into an image LAYER, while here it writes into a
# cache MOUNT, and a mount is not restored when its RUN is a layer-cache hit. So
# a cold module cache is legitimate at this point and must stay able to fetch.
# Verified against a cold cache with no git on PATH: resolves via the proxy and
# never shells out to git.
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/tool-catalog.json "${TOOL_CATALOG_URL}" && \
    printf '%s  /tmp/tool-catalog.json\n' "$TOOL_CATALOG_SHA256" | sha256sum -c - && \
    go tool toolcatalog verify -catalog /tmp/tool-catalog.json -require required-tools.txt \
      -overlay bundled-tools.json

# Fetch the terminal's two web fonts: the Monaspace Neon NF text faces and the
# Web Terminal Glyphs tiling overlay listed ahead of them.
#
# Each asset is verified in the SAME loop iteration that downloads it, so the
# downloaded set and the verified set are one list by construction: an asset added
# to a loop with no matching sha ARG dies on the `*)` arm instead of shipping
# unverified. `set -e` is what makes the per-iteration check bite -- a for-loop's
# status is only its LAST iteration's, so a failure inside an earlier one used to
# be swallowed. These gates are the only integrity anchor here (one source is a
# git tag, which a force-push can rewrite under a fixed ref), and both asset lists
# are also read by scripts/dev-build.sh from the `# repin:` markers above.
RUN set -e; mkdir -p static/vendor/fonts; \
    for face in Regular Bold Italic BoldItalic; do \
      case "$face" in \
        Regular) face_sha="$MONASPACE_REGULAR_SHA256" ;; \
        Bold) face_sha="$MONASPACE_BOLD_SHA256" ;; \
        Italic) face_sha="$MONASPACE_ITALIC_SHA256" ;; \
        BoldItalic) face_sha="$MONASPACE_BOLDITALIC_SHA256" ;; \
        *) echo "ERROR font-sha-missing: no sha256 ARG for Monaspace face $face" >&2; exit 1 ;; \
      esac; \
      curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL \
        -o "static/vendor/fonts/MonaspaceNeonNF-${face}.woff2" \
        "https://raw.githubusercontent.com/githubnext/monaspace/${MONASPACE_VERSION}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-${face}.woff2"; \
      printf '%s  static/vendor/fonts/MonaspaceNeonNF-%s.woff2\n' "$face_sha" "$face" | sha256sum -c -; \
    done; \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL \
      -o static/vendor/fonts/MonaspaceNeonNF-LICENSE \
      "https://raw.githubusercontent.com/githubnext/monaspace/${MONASPACE_VERSION}/LICENSE"; \
    printf '%s  static/vendor/fonts/MonaspaceNeonNF-LICENSE\n' "$MONASPACE_LICENSE_SHA256" | sha256sum -c -; \
    for asset in WebTerminalGlyphs.woff2 cell.json LICENSE NOTICE; do \
      case "$asset" in \
        WebTerminalGlyphs.woff2) asset_sha="$WEB_TERMINAL_GLYPHS_SHA256"; dest=WebTerminalGlyphs.woff2 ;; \
        cell.json) asset_sha="$WEB_TERMINAL_GLYPHS_CELL_SHA256"; dest=WebTerminalGlyphs-cell.json ;; \
        LICENSE) asset_sha="$WEB_TERMINAL_GLYPHS_LICENSE_SHA256"; dest=WebTerminalGlyphs-LICENSE ;; \
        NOTICE) asset_sha="$WEB_TERMINAL_GLYPHS_NOTICE_SHA256"; dest=WebTerminalGlyphs-NOTICE ;; \
        *) echo "ERROR font-sha-missing: no sha256 ARG for glyph asset $asset" >&2; exit 1 ;; \
      esac; \
      curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL \
        -o "static/vendor/fonts/${dest}" \
        "https://github.com/cplieger/web-terminal-glyphs/releases/download/${WEB_TERMINAL_GLYPHS_VERSION}/${asset}"; \
      printf '%s  static/vendor/fonts/%s\n' "$asset_sha" "$dest" | sha256sum -c -; \
    done

# All three packages ship TS source only; they are extracted side by side under
# static-src/node_modules/@cplieger so tsc resolves the UI's engine import and
# app.ts's @cplieger/ui types.
# renovate: datasource=npm depName=@cplieger/web-terminal-engine
ARG CPLIEGER_WEB_TERMINAL_ENGINE_VERSION=6.6.0-dev.69
# sha256 of the tarball: npm's dist.integrity is SHA-512, so this digest cannot be
# copied from the registry; a hand bump of the version re-runs scripts/repin-sha.sh.
# repin: dep=@cplieger/web-terminal-engine url=https://registry.npmjs.org/@cplieger/web-terminal-engine/-/web-terminal-engine-{version}.tgz
ARG CPLIEGER_WEB_TERMINAL_ENGINE_SHA256=1cb5b6e2be66c309f3b680069df9b6b0f1df966fad4058a7272579cbf3978911
# renovate: datasource=npm depName=@cplieger/web-terminal-ui
ARG CPLIEGER_WEB_TERMINAL_UI_VERSION=9.1.0-dev.24
# repin: dep=@cplieger/web-terminal-ui url=https://registry.npmjs.org/@cplieger/web-terminal-ui/-/web-terminal-ui-{version}.tgz
ARG CPLIEGER_WEB_TERMINAL_UI_SHA256=d14741a12ba61e17e4dc8c45c3ed1a6f4faa24648317c63aed8c1a1f63850399
# renovate: datasource=npm depName=@cplieger/ui
ARG CPLIEGER_UI_VERSION=1.3.0-dev.119
# repin: dep=@cplieger/ui url=https://registry.npmjs.org/@cplieger/ui/-/ui-{version}.tgz
ARG CPLIEGER_UI_SHA256=a494cc5ab27f17dc57e5df66dc5b5128ccbb2c12379a0b1b50c0e499eac9126e
# The served bundle is built from the ARG pins while local dev compiles against
# static-src/package.json, and nothing else fails when the two disagree. go.mod
# is deliberately not compared: the engine's Go module and npm package version
# independently, and their wire compatibility is asserted by the wirecheck gate
# below rather than by version equality.
COPY static-src/package.json static-src/package.json
RUN ENGINE_NPM=$(sed -n 's|.*"@cplieger/web-terminal-engine": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    UI_NPM=$(sed -n 's|.*"@cplieger/web-terminal-ui": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    CPLIEGER_UI_NPM=$(sed -n 's|.*"@cplieger/ui": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    : "${ENGINE_NPM:?pin-gate: no @cplieger/web-terminal-engine pin found in static-src/package.json}" && \
    : "${UI_NPM:?pin-gate: no @cplieger/web-terminal-ui pin found in static-src/package.json}" && \
    : "${CPLIEGER_UI_NPM:?pin-gate: no @cplieger/ui pin found in static-src/package.json}" && \
    if [ "$ENGINE_NPM" != "$CPLIEGER_WEB_TERMINAL_ENGINE_VERSION" ]; then \
      echo "ERROR engine-pin-mismatch: static-src/package.json pins @cplieger/web-terminal-engine ${ENGINE_NPM} but Dockerfile ARG CPLIEGER_WEB_TERMINAL_ENGINE_VERSION=${CPLIEGER_WEB_TERMINAL_ENGINE_VERSION}" >&2; exit 1; \
    fi && \
    if [ "$UI_NPM" != "$CPLIEGER_WEB_TERMINAL_UI_VERSION" ]; then \
      echo "ERROR ui-pin-mismatch: static-src/package.json pins @cplieger/web-terminal-ui ${UI_NPM} but Dockerfile ARG CPLIEGER_WEB_TERMINAL_UI_VERSION=${CPLIEGER_WEB_TERMINAL_UI_VERSION}" >&2; exit 1; \
    fi && \
    if [ "$CPLIEGER_UI_NPM" != "$CPLIEGER_UI_VERSION" ]; then \
      echo "ERROR cplieger-ui-pin-mismatch: static-src/package.json pins @cplieger/ui ${CPLIEGER_UI_NPM} but Dockerfile ARG CPLIEGER_UI_VERSION=${CPLIEGER_UI_VERSION}" >&2; exit 1; \
    fi && \
    TSC_NPM=$(sed -n 's|.*"@typescript/native": "npm:typescript@\([^"]*\)".*|\1|p' static-src/package.json) && \
    : "${TSC_NPM:?pin-gate: no @typescript/native pin found in static-src/package.json}" && \
    if [ "$TSC_NPM" != "$TS_VERSION" ]; then \
      echo "ERROR tsc-pin-mismatch: static-src/package.json pins @typescript/native npm:typescript@${TSC_NPM} but Dockerfile ARG TS_VERSION=${TS_VERSION}" >&2; exit 1; \
    fi && \
    mkdir -p static-src/node_modules/@cplieger/web-terminal-engine static-src/node_modules/@cplieger/web-terminal-ui static-src/node_modules/@cplieger/ui && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/engine.tgz "https://registry.npmjs.org/@cplieger/web-terminal-engine/-/web-terminal-engine-${CPLIEGER_WEB_TERMINAL_ENGINE_VERSION}.tgz" && \
    printf '%s  /tmp/engine.tgz\n' "$CPLIEGER_WEB_TERMINAL_ENGINE_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/web-terminal-engine --strip-components=1 -f /tmp/engine.tgz && \
    rm /tmp/engine.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/ui.tgz "https://registry.npmjs.org/@cplieger/web-terminal-ui/-/web-terminal-ui-${CPLIEGER_WEB_TERMINAL_UI_VERSION}.tgz" && \
    printf '%s  /tmp/ui.tgz\n' "$CPLIEGER_WEB_TERMINAL_UI_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/web-terminal-ui --strip-components=1 -f /tmp/ui.tgz && \
    rm /tmp/ui.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 3 --retry-delay 5 --retry-all-errors -fsSL -o /tmp/cplieger-ui.tgz "https://registry.npmjs.org/@cplieger/ui/-/ui-${CPLIEGER_UI_VERSION}.tgz" && \
    printf '%s  /tmp/cplieger-ui.tgz\n' "$CPLIEGER_UI_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/ui --strip-components=1 -f /tmp/cplieger-ui.tgz && \
    rm /tmp/cplieger-ui.tgz

# Full source tree, after every network fetch above so source edits reuse
# those layers. .dockerignore excludes static-src/node_modules/ and
# static/vendor/, so the pinned fetches above are never overlaid by local
# dev copies.
COPY . ./

# Wire-floor gate (cross-language compatibility): go.mod's engine module and
# the ARG-pinned npm client version independently (see the pin gate above),
# so their pairing is governed by the engine's exported wire-compatibility
# floors, not version strings. Assert both directional floors at build time —
# a declared-incompatible pairing would refuse every session at first connect
# (close code 4002) while /healthz stays green, so fail HERE instead.
# Client constants come from the vendored artifact's own language-neutral
# manifest (`wire-compatibility.json` at its package root, published via the
# npm `files` list and the `./wire-compatibility.json` export subpath — the
# engine generates it for exactly this consumer); server constants come from
# the engine's public Go API inside scripts/wirecheck. Neither half scrapes
# engine source: the gate reads the manifest with encoding/json, where the
# parse is unit-testable and cannot depend on the engine's src layout.
#
# The gate is BUILT and then INVOKED, never `go run`: `go run` reports its OWN
# exit status 1 for any non-zero program exit (it prints "exit status 2" to
# stderr but does not propagate the 2), which collapses the gate's two failure
# modes into one code. They mean opposite things — exit 2 is "the gate cannot
# read the client's declaration, fix the gate, do NOT bump a pin", exit 1 is
# "genuine wire incompatibility, move a pin" — so the machine-readable half of
# that distinction only survives when the compiled binary is the process the
# shell observes. The binary is written into a tmpfs mount, so it is discarded
# when the RUN ends and lands in neither this stage's layer nor a later one; it
# is a build-time gate with no runtime role.
#
# No `hadolint ignore=DL3062` here any more: that rule fires on an unpinned
# `go run`/`go install <pkg>` (it wants `@<version>`), which is meaningless for
# a local path — and with the `go run` gone, `go build ./scripts/wirecheck` does
# not trip it at all (verified with hadolint 2.14.0). Do not re-add the ignore;
# an unneeded one suppresses a real future warning on this step.
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=tmpfs,target=/tmp/wirecheck-bin \
    go build -o /tmp/wirecheck-bin/wirecheck ./scripts/wirecheck && \
    /tmp/wirecheck-bin/wirecheck -manifest static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json

# Compile client TypeScript and the engine + UI libs in a single layer.
# Must run before the binary build because main.go's `//go:embed static`
# captures static/ at `go build` time.
#
# Re-arm the bash SHELL for the RUNs below. It is already declared at the top of
# this stage and nothing changed it, but hadolint (>=2.15.0) resets its
# shell-dialect tracking to POSIX sh on any ARG or ENV that FOLLOWS a SHELL
# directive -- the Renovate-pinned ARGs above do exactly that -- and then
# shellchecks the rest of the stage as sh. The bash-only constructs that used to
# live in these RUNs (arrays, process substitution) now live in
# scripts/vendor-tsc.sh, which shellcheck reads as bash from its own shebang, so
# what this keeps honest is the stage's declared dialect matching the shell that
# actually runs it -- `-o pipefail` included. Docker-side this is a no-op: same
# shell, no layer. Drop it when upstream honours the first declaration again.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# app.ts compiles into static/app.js (tsconfig.json's outDir), then each package's
# TS into static/vendor/; tsc leaves the bare specifiers to the importmap in
# static/index.html. ui compiles only the importmap's entries and the modules they
# import. vendor-tsc.sh and assert-emit.sh are shared with scripts/dev-build.sh.
# Each build passes its own ui entry list, and assert-emit checks that build's
# output against the importmap. Each package's LICENSE and NOTICE are served
# beside its JS; ui's css/system.css names its icons/ and fonts/ by relative URL,
# so they land beside its css/.
RUN /tmp/package/lib/tsc --project static-src/tsconfig.json && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc engine \
      static-src/node_modules/@cplieger/web-terminal-engine/src \
      static/vendor/cplieger-web-terminal-engine && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc ui \
      static-src/node_modules/@cplieger/web-terminal-ui/src \
      static/vendor/cplieger-web-terminal-ui && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc cplieger-ui \
      static-src/node_modules/@cplieger/ui/src static/vendor/cplieger-ui \
      feedback/toast/toast.ts feedback/announce/announce.ts content/link/link.ts layout/splitter/splitter.ts && \
    sh scripts/assert-emit.sh && \
    for pkg in web-terminal-engine web-terminal-ui ui; do \
      cp "static-src/node_modules/@cplieger/$pkg/LICENSE" "static-src/node_modules/@cplieger/$pkg/NOTICE" "static/vendor/cplieger-$pkg/" || exit 1; \
    done && \
    cp -R static-src/node_modules/@cplieger/ui/css static-src/node_modules/@cplieger/ui/icons \
      static-src/node_modules/@cplieger/ui/fonts static/vendor/cplieger-ui/

# Concatenate the UI package's per-feature CSS splits into the served bundle
# (canonical recipe: scripts/css-bundle.sh, shared with scripts/dev-build.sh), then
# content-address the fonts that bundle just named so routes.go may serve them immutably.
# index.html is rewritten too: its font preload gates the first frame, so a stale href there
# spends a round trip on a 404 instead of starting the fetch the hint exists for. One RUN
# because they are one step of the build and hadolint's DL3059 objects to the split.
RUN sh scripts/css-bundle.sh static-src/node_modules/@cplieger/web-terminal-ui/css static/style.css && \
    sh scripts/font-fingerprint.sh static/vendor/fonts static/style.css static/index.html

# Cell-contract gate (the served CSS vs the released contract): the overlay's
# glyphs are drawn for ONE cell -- Monaspace's 1240/2000 em advance, its metrics
# copied, at 14px on a 17px row -- and are wrong at any other, while the overlay
# pin and the UI pin move in separate Renovate PRs. So the pairing is governed by
# the released cell.json rather than by version strings, and a bump on either
# side that moves the cell must fail HERE: the alternative is a silently
# reflowed terminal, or an emboldened stand-in drawn over box drawing, behind a
# green build and a healthy /healthz. It runs after the fonts AND after the
# CSS bundle above, because what it compares is the bundle this build just
# served plus the assets beside it.
#
# It opens NO font file, and that is the design rather than a gap: every asset
# fetched above is pinned by sha256 from the same release as cell.json, so the
# bytes are already fixed, and the font's own agreement with that document is
# asserted in the overlay repo's geometry tier. What only this image can see is
# the CSS a DIFFERENT release built beside the fonts a third pin fetched.
# `fontcheck -h` states the whole chain.
#
# BUILT, not `go run`, for the reason the wire-floor gate above states: the exit
# code is the contract (0 the contract holds, 1 a pin or the CSS has to move,
# 2 the gate itself is broken and no pin should move), and `go run` reports its
# own 1 for any non-zero program exit, collapsing "fix the gate" into "bump a
# pin". The binary goes into a tmpfs mount, so it lands in no layer.
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=tmpfs,target=/tmp/fontcheck-bin \
    go build -o /tmp/fontcheck-bin/fontcheck ./scripts/fontcheck && \
    /tmp/fontcheck-bin/fontcheck -cell static/vendor/fonts/WebTerminalGlyphs-cell.json -css static/style.css -fonts static/vendor/fonts

# Build the Go binary with static assets embedded via go:embed.
# CGO disabled so the binary runs on any glibc.
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /web-terminal-kiro .

COPY scripts/collect-licenses.sh scripts/
RUN --mount=type=cache,target=/root/go/pkg/mod \
    sh scripts/collect-licenses.sh --name web-terminal-kiro .

# --- Final stage: minimal runtime with kiro-cli + git ---
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ENV DEBIAN_FRONTEND=noninteractive
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# Baked-in dependencies. kiro-cli itself is NOT one of them: it is
# proprietary and cannot be redistributed in the image, so the Go server's
# install manager (toolbelt's pin) downloads and verifies it after the
# listener binds.
# Everything else here is stable utility surface web-terminal-kiro or the
# interactive user needs:
#   - bash: the entrypoint interpreter (entrypoint.sh is a bash
#     script; Debian's /bin/sh is dash)
#   - ca-certificates + curl: HTTPS trust, the archive/catalog fetches the
#     server and the toolbelt engine make, and the in-container API calls
#     the docs give
#   - unzip: `.zip` extraction from inside the terminal. Neither the toolbelt
#     engine nor its pin package needs it: both unpack zip archives in Go.
#   - git: source control from inside the terminal (gh is NOT baked; it
#     is opt-in via /config/tools/tools.json)
#   - openssh-client: git over ssh (and gh over ssh once gh is enabled)
#   - libnss-wrapper: the passwd entry ssh needs for a compose `user:` uid,
#     which the entrypoint serves through LD_PRELOAD (provide_passwd_entry)
#   - jq + less: standard kiro-cli diagnostic dependencies
#   - libasound2: kiro-cli dlopens libasound.so.2 at runtime. It is NOT
#     declared in kiro-cli's .deb manifest (which only lists GUI deps:
#     libayatana-appindicator3-1, libwebkit2gtk-4.1-0, libgtk-3-0) — it
#     gets pulled transitively via libwebkit2gtk on the desktop install.
#     Our headless zip variant bypasses apt entirely, so without this
#     line kiro-cli aborts on first invocation with
#     "error while loading shared libraries: libasound.so.2: cannot open
#     shared object file". Surfaced once kiro-cli >= 2.6 started
#     exercising the code path.
#   - xz-utils: .tar.xz extraction for tools the toolbelt engine
#     installs at runtime (several aqua/mise catalog entries ship
#     .tar.xz archives)
#   - bubblewrap + socat: kiro-cli's opt-in command sandbox and its network
#     proxy. bwrap is diverted off PATH (end of this RUN) so kiro-cli only
#     finds it through the shim the server exposes after its startup check
#     passes (sandbox.go); a later apt upgrade lands on the diverted path too.
#
# Session persistence is handled by the shared web-terminal-engine
# vt package — the server keeps an authoritative cell buffer and
# replays the current snapshot on each WS reconnect. No external
# multiplexer (tmux/dtach) is required.
# PKG_REFRESH busts the cache for this layer. Without it BuildKit restores the
# layer verbatim on every rebuild and `apt-get upgrade` never runs again, so the
# image keeps shipping whatever packages were current when the layer was first
# built (measured 2026-08: 11 days stale, with Debian security updates already
# out for util-linux, unzip and jq). The central release/CI/scan builds pass
# today's UTC date. The `echo` is load-bearing: BuildKit keys a RUN on the build
# args it actually CONSUMES, so a merely-declared ARG would change nothing.
ARG PKG_REFRESH=static
# Re-declared after the ARG above: hadolint >= 2.15.0 drops a stage's SHELL
# dialect at the next ARG/ENV and shellchecks the rest of the stage as POSIX
# sh. Docker-side a no-op (same shell, no layer); it keeps the SC checks live.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# libatomic1 is a RUNTIME dependency of the Node.js the tools engine
# installs: node's official linux-x64 binaries link libatomic.so.1 from
# v25 onward (v24.18.0 does not, v26.7.0 does). Listed explicitly because
# nothing else in this package set reliably pulls it in, and without it every
# npm-sourced tool dies with `npm failed: exit status 127`.
# hadolint ignore=DL3008
RUN echo "OS package refresh: ${PKG_REFRESH}" \
    && apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
    bash \
    bubblewrap \
    ca-certificates \
    curl \
    git \
    jq \
    less \
    libasound2 \
    libatomic1 \
    libnss-wrapper \
    openssh-client \
    socat \
    unzip \
    xz-utils \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -m 0755 /opt/web-terminal-kiro/libexec \
    && dpkg-divert --local --rename --divert /opt/web-terminal-kiro/libexec/bwrap --add /usr/bin/bwrap \
    && test ! -e /usr/bin/bwrap \
    && /opt/web-terminal-kiro/libexec/bwrap --version

# Language servers and developer tools (gh, linters, runtimes) are NOT
# baked into the image: the server's toolbelt engine installs them from
# the /config/tools/tools.json manifest (schema v2) against the image-baked
# catalog. First boot seeds disabled templates (gopls,
# typescript-language-server, pyright, rust-analyzer). Enable one by
# flipping "disabled": false and restarting, or through the loopback tools API.
# This keeps the image
# ~32 MB slimmer and free of the daily LSP-bump rebuild churn.

# HOME is under /config so Kiro authentication, settings and SSH state survive
# container recreation. It does NOT hold the kiro-cli install: server-managed
# versions live separately under /config/tools/kiro-cli-versions.
# Those paths are fixed and version-addressed, so kiro-cli's per-session binary
# pin (a copy under the data dir) protects nothing; the server purges old ones.
ENV HOME=/config/home
ENV KIRO_SKIP_BINARY_PINNING=1
# kiro-cli's self-updater rewrites the executable it ran from on exit, and
# app.disableAutoupdates covers one HOME only, so any process here running the
# pinned binary under another HOME would replace it. The server sets this on its
# own kiro-cli spawns too, for a parent that clears the environment.
ENV KIRO_NO_AUTO_UPDATE=1
# PATH leads with the kiro-cli install manager's link dir, so the pinned kiro-cli
# keeps its bare name over a tools-engine tool of that name, then the
# engine-managed bin dir. runtimes/{go,node}/bin stay off
# it: they would sit ahead of /usr/bin, this entrypoint never creates or repairs
# them, and a binary planted while a tree was group/other-writable stays
# executable after the mode is tightened. A restored pre-toolbelt volume needs
# its stray binaries symlinked into tools/bin instead.
# tools/go/bin stays: it is GOPATH/bin, where `go install` lands without the
# engine's GOBIN. Deleting a user's own go-installed tools would break the dev
# box, and anyone able to plant there already holds /config/home/.ssh.
ENV PATH="/config/tools/kiro-cli-bin:/config/tools/bin:/config/tools/go/bin:/config/home/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
# No GOROOT/GOBIN: the engine installs Go under versioned opt/go/<ver>/ trees
# and sets GOBIN itself at install time; the toolchain derives GOROOT.
ENV GOPATH="/config/tools/go"
ENV WORK_DIR=/workspace
ENV LISTEN_ADDR=:9848

# Repoint root's pw_dir to /config/home so OpenSSH (which resolves "~"
# via getpwuid, NOT $HOME) reads and writes ~/.ssh/known_hosts under
# the persisted volume. Without this, every container recreation wipes
# the host-key cache.
RUN sed -i 's|^root:x:0:0:root:/root:|root:x:0:0:root:/config/home:|' /etc/passwd && \
    grep -q '^root:.*:/config/home:' /etc/passwd

COPY --from=builder /web-terminal-kiro /app/web-terminal-kiro
COPY --from=builder /out/usr/share/licenses /usr/share/licenses
COPY --from=builder /tmp/tool-catalog.json /app/tool-catalog.json
# The bundled-tools file the engine merges over EVERY catalog it loads
# (baked, cached, fetched), so this app's four language servers survive a
# runtime catalog refresh. It is the same file the verify step above gates
# against, so the build cannot ship a catalog its own required set fails.
COPY bundled-tools.json /app/bundled-tools.json
# kiro-cli layers KIRO_DEFAULT_SETTINGS under cli.json only for a root-owned file
# no group or other can write; no --chmod, which would also make /etc/kiro-cli
# 0644 and untraversable for a non-root container user (docker/docs#20660).
COPY kiro-cli-defaults.json /etc/kiro-cli/default-settings.json
ENV KIRO_DEFAULT_SETTINGS=/etc/kiro-cli/default-settings.json
COPY --chmod=755 entrypoint.sh /opt/web-terminal-kiro/entrypoint.sh
# With KIRO_CLI_SANDBOX on, a tab's PATH leads with one of these two, so the
# bwrap kiro-cli resolves is the checked shim or one that refuses (sandbox.go).
COPY --chmod=755 sandbox/bwrap.sh /opt/web-terminal-kiro/sandbox/bin/bwrap
COPY --chmod=755 sandbox/bwrap-unavailable.sh /opt/web-terminal-kiro/sandbox/unavailable/bwrap
# Where a pasted image lands (upload.go), and the parent of the server's
# /run/user/<uid> (sandbox.go runUserRoot). Made at build time and sticky
# world-writable like /tmp, because the container may run as a non-root user.
# A volume mounted at /uploads hides it and must be writable by that user.
# The kas-node link makes the server binary kiro-cli's agent-engine node launcher
# when KIRO_CLI_HIGH_THROUGHPUT is on (enginetuning.go kasNodeLauncher).
RUN mkdir -p /uploads /run/user /opt/web-terminal-kiro/engine && chmod 1777 /uploads /run/user && \
    ln -s /app/web-terminal-kiro /opt/web-terminal-kiro/engine/kas-node

# The xclip link makes the server binary the clipboard tool kiro-cli copies with,
# which writes the copy to the terminal as OSC 52 (main.go clipboardCopy). The
# paplay link makes it the tone player kiro-cli runs, which writes the tone to
# the terminal as DECPS notes the browser plays (tonestandin.go toneMain).
# dpkg overwrites a path no package owns, so installing the real xclip (apt:xclip)
# or paplay (apt:pulseaudio-utils) replaces its link.
RUN ln -s /app/web-terminal-kiro /usr/bin/xclip && \
    ln -s /app/web-terminal-kiro /usr/bin/paplay

WORKDIR /workspace
EXPOSE 9848

# start-period is the SELECTED startup tolerance for reaching a HEALTHY
# /healthz, which means a completed kiro-cli install; it satisfies the
# smoke-harness sizing rule (tests/image-smoke.conf SMOKE_TIMEOUT 1260 = 1200 +
# two 30s probe intervals). KEPT AT 20m across the move of the installer into the
# server: the work the budget has to cover is the same ~528MB download plus
# install, and only its PLACE changed.
#
# What the ordering changed is the shape of a probe DURING that work, and it moved
# in the operator's favour. The entrypoint no longer installs anything at all: it
# hardens /config, repairs an interrupted dpkg transaction, prunes superseded
# kiro-cli agent runtimes, writes the theme and execs the server, so the listener
# binds within seconds. The install then runs in the background,
# and a probe against it answers 503 with a reason (kiro-cli installing / install
# retrying / unavailable) instead of being refused outright for want of a listener.
# Health still only reports 200 once a version is active, so neither this budget
# nor the smoke timeout got looser.
#
# FOREGROUND allowance-sum before the listener binds, explicit timeouts only:
# the interrupted-dpkg recovery (dpkg --audit 300, +30 kill-after;
# dpkg --configure -a 300, +30 kill-after) = 660s worst case, and effectively
# ZERO in the routine case — a healthy tree makes the audit a no-op and the
# repair never runs. Every remaining step is untimed local work (directory walks,
# stat/chmod, the agent-runtime prune, a small file write).
#
# The three apt phases this sum used to carry (update 300, pkgnames 60, install
# 600, +70 kill-after) are GONE with APT_PACKAGES: OS packages are the tools
# engine's now, so they install in the BACKGROUND after the listener binds, where
# a slow one shows up as a tools row rather than as a container nobody can reach.
# So the routine foreground sum went from 1030s to ~0 and the worst case from
# 1690s to 660s, both below this start-period rather than above it.
#
# Those 660s are only reached on a boot following an install killed
# mid-transaction (a docker stop inside the install window), where dpkg state in
# the container layer would otherwise refuse every later install for the
# container's life.
#
# BACKGROUND allowance-sum for one install attempt, all AFTER the bind: the
# archive fetch (bounded by a 60s no-progress stall guard and a 20s handshake
# deadline rather than a wall-clock cap, so a slow-but-progressing link is not cut
# off), local unzip and streaming SHA-256 (untimed, ~528MB), install.sh (120s),
# one --version probe on the staged binary plus one per selection candidate (10s
# each), and the settings calls (10s each: one required before publication, then
# four against the active binary). The manager then retries a failed attempt up to
# 4 times with 30s/60s/120s backoff, so a persistently failing install keeps the
# server up for the container's lifetime and reports the reason on /healthz.
#
# THE BUDGET IS DELIBERATELY BELOW THE WORST CASE (decided 2026-07, unchanged by
# the move). The two budgets protect different things and only one has teeth:
#   - At RUNTIME `unhealthy` is cosmetic. The restart policy acts on process exit,
#     not health status, so a very slow first boot shows unhealthy, keeps
#     downloading, and converges once a version is active. /healthz is
#     reachable throughout and names the phase, so the state is diagnosable while
#     it lasts. Tool installs converge in the BACKGROUND alongside it (only
#     session creation waits on them) and report through the informational "tools"
#     field.
#   - In CI the download runs on a GitHub-hosted runner over a fast link and takes
#     minutes. A smoke boot that exceeds this start-period means something is
#     genuinely wrong, so tests/image-smoke.sh failing there is CORRECT SIGNAL, not
#     a false negative on a healthy image.
# Raising both budgets to cover the retry envelope was considered and
# rejected: it would make a genuinely hung CI job burn ~3 hours of Actions time
# before failing, which is a real recurring cost against a theoretical worst case
# (CI cost matters on the free plan; validation is meant to stay minutes, not
# hours). Bounding or dropping the retries was also rejected: the stall guard
# already aborts a link that stops making progress, so the retries exist for the
# case worth keeping, a connection DROPPED mid-528MB.
# What this accepts, stated plainly: a download slow enough to outlast the
# start-period fails the smoke job, and an operator on a genuinely slow link sees
# an unhealthy interval on first boot before it converges. Both are the intended
# outcomes, not a gap awaiting a decision.
# Keep this comment and tests/image-smoke.conf's header in lockstep whenever a
# timeout on either side of the exec changes.
# Under `restart: unless-stopped`, health failures are reported
# but do not restart the container (restart policies react to process exit,
# not health status); under a liveness-acting orchestrator, wire /healthz
# to a readinessProbe and a tcpSocket probe on the port for liveness.
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=20m \
    CMD ["/app/web-terminal-kiro", "health"]

ENTRYPOINT ["/opt/web-terminal-kiro/entrypoint.sh"]
