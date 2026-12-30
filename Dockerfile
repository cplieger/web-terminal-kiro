# check=error=true

# --- Builder stage: compile Go server + vendor the web-terminal engine/UI TS ---
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS builder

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
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" && \
    printf '%s  /tmp/go.tar.gz\n' "$GO_SHA256" | sha256sum -c - && \
    tar -C /usr/local -xzf /tmp/go.tar.gz && \
    rm /tmp/go.tar.gz
ENV PATH="/usr/local/go/bin:${PATH}"

# tsc, the TypeScript 7 native compiler (a Go binary), compiles the browser
# client at build time; its emit lands in static/app.js for go:embed. It is the
# typescript package's per-platform tsc (@typescript/typescript-linux-<arch>).
# Runtime language servers are installed by the tools engine, not baked here.
# renovate: datasource=npm depName=typescript
ARG TS_VERSION=7.1.2
# sha256 of each arch's tsc tarball: npm publishes SHA-512 (dist.integrity), so
# the repin step recomputes these from the markers below when TS_VERSION moves.
# static-src's @typescript/native pins the same version, and the pin gate below
# refuses the build when the two differ.
# repin: dep=typescript url=https://registry.npmjs.org/@typescript/typescript-linux-x64/-/typescript-linux-x64-{version}.tgz
ARG TS_SHA256_X64=aebf2043dea481bfe914e5c5243c3cd988ab3b390a412340de0f96583938e866
# repin: dep=typescript url=https://registry.npmjs.org/@typescript/typescript-linux-arm64/-/typescript-linux-arm64-{version}.tgz
ARG TS_SHA256_ARM64=4a04ab4ee5df406b2de7fa09e8c32bdb6992d759cb7d646e176e19bbd8f2d7ea
RUN ARCH=$(dpkg --print-architecture) && \
    case "$ARCH" in \
      amd64) TS_ARCH="x64";   TS_SHA256="$TS_SHA256_X64" ;; \
      arm64) TS_ARCH="arm64"; TS_SHA256="$TS_SHA256_ARM64" ;; \
      *) echo "unsupported arch: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/tsc.tgz \
      "https://registry.npmjs.org/@typescript/typescript-linux-${TS_ARCH}/-/typescript-linux-${TS_ARCH}-${TS_VERSION}.tgz" && \
    printf '%s  /tmp/tsc.tgz\n' "$TS_SHA256" | sha256sum -c - && \
    tar -xz -C /tmp -f /tmp/tsc.tgz && \
    rm /tmp/tsc.tgz

# Monaspace Neon NF: kiro-cli's diff UI draws nerd-font private-use glyphs (line
# markers, file-type icons) that system monospace fonts lack. GitHub's Monaspace
# repo publishes the patched faces as WOFF2 (the nerd-fonts repo is OTF-only).
# The overlay's companion metrics in cell.json are constants, not a measurement:
# when this pin moves, re-measure them in cplieger/web-terminal-glyphs. The SIL
# OFL 1.1 requires the licence to travel with every copy; each licence file is
# named for its family because two licences share this directory.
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

# cplieger/web-terminal-glyphs is the tiling-glyph overlay (box drawing, blocks,
# shades, braille, Powerline, mosaics) drawn for Monaspace Neon NF's cell at 14px
# on a 17px row. It carries no letters, digits or space, so 00-tokens.css lists it
# first in --font-mono and the text face keeps its look; its upright outlines
# must never be slanted or thickened. Apache-2.0 section 4 requires LICENSE and
# NOTICE to travel with the font. cell.json, the released cell contract, is
# fetched for the fontcheck gate, not for the browser.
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

# Bake the published tool catalog, which carries the mise and aqua registries'
# license texts: the root-running tools engine installs from the addresses and
# checksums it names, and docs/tools.md "The catalog" says when this copy is
# used. The build checks TOOL_CATALOG_SHA256 first, since TLS authenticates
# GitHub, not the asset; `toolcatalog verify` then checks that every
# required-tools.txt name resolves for linux amd64 and arm64. Renovate moves
# TOOL_CATALOG_VERSION and the digest in one PR (the `# repin:` marker below).
# renovate: datasource=github-releases depName=cplieger/tool-catalog
ARG TOOL_CATALOG_VERSION=v2026.12.28
# repin: dep=cplieger/tool-catalog url=https://github.com/cplieger/tool-catalog/releases/download/{version}/tool-catalog.json
ARG TOOL_CATALOG_SHA256=5274c8a05e14fdea1ab4881bce0e2b50f9edc389f41d63ca1c043b6040fe45dc # tool-catalog v2026.07.24.1907
ARG TOOL_CATALOG_URL=https://github.com/cplieger/tool-catalog/releases/download/${TOOL_CATALOG_VERSION}/tool-catalog.json
# The verifier is the toolbelt module go.mod requires (a `tool` directive), so
# `go tool toolcatalog` is always the version the engine links, and resolving it
# through go.mod needs no VCS query (this stage has no git). Not `GOPROXY=off`:
# `go mod download` writes into a cache mount, which a layer-cache hit does not
# restore, so a cold module cache must stay able to fetch.
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/tool-catalog.json "${TOOL_CATALOG_URL}" && \
    printf '%s  /tmp/tool-catalog.json\n' "$TOOL_CATALOG_SHA256" | sha256sum -c - && \
    go tool toolcatalog verify -catalog /tmp/tool-catalog.json -require required-tools.txt \
      -overlay bundled-tools.json

# Fetch the terminal's two web fonts: the Monaspace Neon NF text faces and the
# Web Terminal Glyphs tiling overlay listed ahead of them. Each asset is verified
# in the iteration that downloads it, so an asset with no sha ARG dies on the
# `*)` arm, and `set -e` stops the loop at a failure in any iteration. These sha
# checks are the only integrity anchor (a git tag can be force-pushed), and
# scripts/dev-build.sh reads the same `# repin:` markers.
RUN set -e; mkdir -p static/vendor/fonts; \
    for face in Regular Bold Italic BoldItalic; do \
      case "$face" in \
        Regular) face_sha="$MONASPACE_REGULAR_SHA256" ;; \
        Bold) face_sha="$MONASPACE_BOLD_SHA256" ;; \
        Italic) face_sha="$MONASPACE_ITALIC_SHA256" ;; \
        BoldItalic) face_sha="$MONASPACE_BOLDITALIC_SHA256" ;; \
        *) echo "ERROR font-sha-missing: no sha256 ARG for Monaspace face $face" >&2; exit 1 ;; \
      esac; \
      curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL \
        -o "static/vendor/fonts/MonaspaceNeonNF-${face}.woff2" \
        "https://raw.githubusercontent.com/githubnext/monaspace/${MONASPACE_VERSION}/fonts/Web%20Fonts/NerdFonts%20Web%20Fonts/Monaspace%20Neon/MonaspaceNeonNF-${face}.woff2"; \
      printf '%s  static/vendor/fonts/MonaspaceNeonNF-%s.woff2\n' "$face_sha" "$face" | sha256sum -c -; \
    done; \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL \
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
      curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL \
        -o "static/vendor/fonts/${dest}" \
        "https://github.com/cplieger/web-terminal-glyphs/releases/download/${WEB_TERMINAL_GLYPHS_VERSION}/${asset}"; \
      printf '%s  static/vendor/fonts/%s\n' "$asset_sha" "$dest" | sha256sum -c -; \
    done

# All packages ship TS source only; they are extracted side by side under
# static-src/node_modules/@cplieger so tsc resolves the UI's engine import and
# app.ts's @cplieger/ui types.
# renovate: datasource=npm depName=@cplieger/web-terminal-engine
ARG CPLIEGER_WEB_TERMINAL_ENGINE_VERSION=6.6.0-dev.145
# sha256 of the tarball: npm's dist.integrity is SHA-512, so this digest cannot be
# copied from the registry; a hand bump of the version re-runs scripts/repin-sha.sh.
# repin: dep=@cplieger/web-terminal-engine url=https://registry.npmjs.org/@cplieger/web-terminal-engine/-/web-terminal-engine-{version}.tgz
ARG CPLIEGER_WEB_TERMINAL_ENGINE_SHA256=cede022fec6d73cc1874dc85e92b18c45651d7ad14d38a34783a5b534443aa66
# renovate: datasource=npm depName=@cplieger/web-terminal-ui
ARG CPLIEGER_WEB_TERMINAL_UI_VERSION=9.1.0-dev.39
# repin: dep=@cplieger/web-terminal-ui url=https://registry.npmjs.org/@cplieger/web-terminal-ui/-/web-terminal-ui-{version}.tgz
ARG CPLIEGER_WEB_TERMINAL_UI_SHA256=41d7f5d24e27368db3ee7a212a28319aac0990b9b0bdf5e2cc11f9fa23e0026a
# renovate: datasource=npm depName=@cplieger/ui
ARG CPLIEGER_UI_VERSION=1.3.0-dev.161
# repin: dep=@cplieger/ui url=https://registry.npmjs.org/@cplieger/ui/-/ui-{version}.tgz
ARG CPLIEGER_UI_SHA256=beac177a7b6a6d499954bf9eb601b0f799d688728a506988d0090c0ffd95b88a
# The forms of ui's settings page run on it.
# renovate: datasource=npm depName=@cplieger/reactive
ARG CPLIEGER_REACTIVE_VERSION=3.0.0-dev.21
# repin: dep=@cplieger/reactive url=https://registry.npmjs.org/@cplieger/reactive/-/reactive-{version}.tgz dest=reactive.tgz
ARG CPLIEGER_REACTIVE_SHA256=ef8cd90ab500da23e9edb549af79ee88e34f0da11b19e95dce6d1def1b65b7a9
# Only for tsc: ui and reactive name httpwire's types, and nothing of it is served.
# renovate: datasource=npm depName=@cplieger/httpwire
ARG CPLIEGER_HTTPWIRE_VERSION=1.0.0-dev.127
# repin: dep=@cplieger/httpwire url=https://registry.npmjs.org/@cplieger/httpwire/-/httpwire-{version}.tgz dest=httpwire.tgz
ARG CPLIEGER_HTTPWIRE_SHA256=0fc230da2b8a8e0faeb15fc7e2c1f5a196589b165364353f5d0e679944b22d7f
# The served bundle is built from the ARG pins while local dev compiles against
# static-src/package.json, and nothing else fails when the two disagree. go.mod
# is deliberately not compared: the engine's Go module and npm package version
# independently, and their wire compatibility is asserted by the wirecheck gate
# below rather than by version equality.
COPY static-src/package.json static-src/package.json
RUN ENGINE_NPM=$(sed -n 's|.*"@cplieger/web-terminal-engine": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    UI_NPM=$(sed -n 's|.*"@cplieger/web-terminal-ui": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    CPLIEGER_UI_NPM=$(sed -n 's|.*"@cplieger/ui": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    REACTIVE_NPM=$(sed -n 's|.*"@cplieger/reactive": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    : "${REACTIVE_NPM:?pin-gate: no @cplieger/reactive pin found in static-src/package.json}" && \
    : "${ENGINE_NPM:?pin-gate: no @cplieger/web-terminal-engine pin found in static-src/package.json}" && \
    : "${UI_NPM:?pin-gate: no @cplieger/web-terminal-ui pin found in static-src/package.json}" && \
    : "${CPLIEGER_UI_NPM:?pin-gate: no @cplieger/ui pin found in static-src/package.json}" && \
    HTTPWIRE_NPM=$(sed -n 's|.*"@cplieger/httpwire": "\([^"]*\)".*|\1|p' static-src/package.json) && \
    : "${HTTPWIRE_NPM:?pin-gate: no @cplieger/httpwire pin found in static-src/package.json}" && \
    if [ "$HTTPWIRE_NPM" != "$CPLIEGER_HTTPWIRE_VERSION" ]; then \
      echo "ERROR httpwire-pin-mismatch: static-src/package.json pins @cplieger/httpwire ${HTTPWIRE_NPM} but Dockerfile ARG CPLIEGER_HTTPWIRE_VERSION=${CPLIEGER_HTTPWIRE_VERSION}" >&2; exit 1; \
    fi && \
    if [ "$REACTIVE_NPM" != "$CPLIEGER_REACTIVE_VERSION" ]; then \
      echo "ERROR reactive-pin-mismatch: static-src/package.json pins @cplieger/reactive ${REACTIVE_NPM} but Dockerfile ARG CPLIEGER_REACTIVE_VERSION=${CPLIEGER_REACTIVE_VERSION}" >&2; exit 1; \
    fi && \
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
    mkdir -p static-src/node_modules/@cplieger/web-terminal-engine static-src/node_modules/@cplieger/web-terminal-ui static-src/node_modules/@cplieger/ui static-src/node_modules/@cplieger/reactive static-src/node_modules/@cplieger/httpwire && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/reactive.tgz "https://registry.npmjs.org/@cplieger/reactive/-/reactive-${CPLIEGER_REACTIVE_VERSION}.tgz" && \
    printf '%s  /tmp/reactive.tgz\n' "$CPLIEGER_REACTIVE_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/reactive --strip-components=1 -f /tmp/reactive.tgz && \
    rm /tmp/reactive.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/httpwire.tgz "https://registry.npmjs.org/@cplieger/httpwire/-/httpwire-${CPLIEGER_HTTPWIRE_VERSION}.tgz" && \
    printf '%s  /tmp/httpwire.tgz\n' "$CPLIEGER_HTTPWIRE_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/httpwire --strip-components=1 -f /tmp/httpwire.tgz && \
    rm /tmp/httpwire.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/engine.tgz "https://registry.npmjs.org/@cplieger/web-terminal-engine/-/web-terminal-engine-${CPLIEGER_WEB_TERMINAL_ENGINE_VERSION}.tgz" && \
    printf '%s  /tmp/engine.tgz\n' "$CPLIEGER_WEB_TERMINAL_ENGINE_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/web-terminal-engine --strip-components=1 -f /tmp/engine.tgz && \
    rm /tmp/engine.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/ui.tgz "https://registry.npmjs.org/@cplieger/web-terminal-ui/-/web-terminal-ui-${CPLIEGER_WEB_TERMINAL_UI_VERSION}.tgz" && \
    printf '%s  /tmp/ui.tgz\n' "$CPLIEGER_WEB_TERMINAL_UI_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/web-terminal-ui --strip-components=1 -f /tmp/ui.tgz && \
    rm /tmp/ui.tgz && \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/cplieger-ui.tgz "https://registry.npmjs.org/@cplieger/ui/-/ui-${CPLIEGER_UI_VERSION}.tgz" && \
    printf '%s  /tmp/cplieger-ui.tgz\n' "$CPLIEGER_UI_SHA256" | sha256sum -c - && \
    tar -xz -C static-src/node_modules/@cplieger/ui --strip-components=1 -f /tmp/cplieger-ui.tgz && \
    rm /tmp/cplieger-ui.tgz

# Full source tree, after every network fetch above so source edits reuse
# those layers. .dockerignore excludes static-src/node_modules/ and
# static/vendor/, so the pinned fetches above are never overlaid by local
# dev copies.
COPY . ./

# Wire-floor gate: go.mod's engine module and the npm client pin move
# independently, so their pairing is governed by the engine's wire-compatibility
# floors; a declared-incompatible pair refuses every session at first connect
# (close 4002) while /healthz stays green. The client floors come from the
# vendored package's wire-compatibility.json, the server floors from the engine's
# Go API in scripts/wirecheck. Built, then invoked: `go run` reports 1 for any
# non-zero exit, and the gate's 2 means "fix the gate, move no pin".
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=tmpfs,target=/tmp/wirecheck-bin \
    go build -o /tmp/wirecheck-bin/wirecheck ./scripts/wirecheck && \
    /tmp/wirecheck-bin/wirecheck -manifest static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json

# Compile client TypeScript and the engine + UI libs in one layer, before the
# binary build (main.go's `//go:embed static` captures static/ at build time).
# SHELL is declared again because hadolint >= 2.15.0 resets its dialect to sh
# after an ARG that follows a SHELL directive; drop it when upstream fixes that.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# app.ts compiles into static/app.js (tsconfig.json's outDir), then each package's
# TS into static/vendor/; tsc leaves the bare specifiers to the importmap in
# static/index.html. Keep the cplieger-ui compilation roots in sync with the
# @cplieger/ui targets in static/index.html. Each package's LICENSE and NOTICE
# are served beside its JS; ui's css/system.css names its icons/ and fonts/ by
# relative URL, so they land beside its css/.
RUN /tmp/package/lib/tsc --project static-src/tsconfig.json && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc engine \
      static-src/node_modules/@cplieger/web-terminal-engine/src \
      static/vendor/cplieger-web-terminal-engine && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc ui \
      static-src/node_modules/@cplieger/web-terminal-ui/src \
      static/vendor/cplieger-web-terminal-ui && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc cplieger-ui \
      static-src/node_modules/@cplieger/ui/src static/vendor/cplieger-ui \
      feedback/toast/toast.ts feedback/announce/announce.ts content/link/link.ts \
      layout/splitter/splitter.ts layout/settings/settings.ts && \
    bash scripts/vendor-tsc.sh /tmp/package/lib/tsc reactive \
      static-src/node_modules/@cplieger/reactive/src static/vendor/cplieger-reactive dom/index.ts && \
    for pkg in web-terminal-engine web-terminal-ui ui reactive; do \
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
    sh scripts/font-fingerprint.sh static/vendor/fonts static/style.css static/index.html && \
    bash scripts/assert-emit.sh /tmp/package/lib/tsc static/index.html static

# Cell-contract gate: the overlay's glyphs are drawn for one cell, and the overlay
# pin and the UI pin move in separate Renovate PRs, so a bump that moves the cell
# must fail here rather than reflow the terminal behind a green build. It runs
# after the fonts and the CSS bundle because it compares the bundle this build
# serves with the assets beside it; `fontcheck -h` states what it checks. Built,
# not `go run`, for the wire-floor gate's reason; the binary stays in tmpfs.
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
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979

ENV DEBIAN_FRONTEND=noninteractive
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# Baked packages. kiro-cli is not one: it is proprietary, so the server's install
# manager downloads and verifies it in the background from the server's start.
#   bash: the entrypoint (Debian's /bin/sh is dash); ca-certificates + curl: HTTPS
#   fetches; xz-utils: .tar.xz tool archives; unzip, git, openssh-client, jq, less:
#   terminal and kiro-cli diagnostic tools; libnss-wrapper: the passwd entry ssh
#   needs for a compose `user:` uid; tini: see ENTRYPOINT; libasound2: kiro-cli dlopens it, and its
#   headless zip declares no dependencies; bubblewrap + socat: kiro-cli's sandbox
#   and proxy (dpkg-divert moves bwrap off PATH, and a later upgrade lands there).

# PKG_REFRESH busts this layer's cache so `apt-get upgrade` runs on each release
# build (CI passes today's UTC date); the `echo` consumes it, because BuildKit
# keys a RUN only on the build args it uses.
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
    tini \
    unzip \
    xz-utils \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -m 0755 /opt/web-terminal-kiro/libexec \
    && dpkg-divert --local --rename --divert /opt/web-terminal-kiro/libexec/bwrap --add /usr/bin/bwrap \
    && test ! -e /usr/bin/bwrap \
    && /opt/web-terminal-kiro/libexec/bwrap --version

# Language servers and developer tools are not baked into the image: the
# tools engine installs them at runtime from /config/tools/tools.json, as
# docs/tools.md says, which keeps the image about 32 MB smaller and free of
# a rebuild for every language-server release.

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
# PATH leads with the install manager's link dir, so the pinned kiro-cli keeps its
# bare name over a tools-engine tool of that name, then the engine's bin dir.
# runtimes/{go,node}/bin stay off it: they would sit ahead of /usr/bin and shadow it.
# tools/go/bin stays: it is GOPATH/bin, where the user's own `go install` lands.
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

# start-period is the selected startup tolerance for a HEALTHY /healthz, which
# needs a completed kiro-cli install (about 528 MB) that runs in the background
# from the server's start. It is deliberately below the retry worst case: health
# never restarts the container, so a slow first boot only shows unhealthy until it
# converges. tests/image-smoke.conf sizes SMOKE_TIMEOUT from it and carries the
# derivation.
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=20m \
    CMD ["/app/web-terminal-kiro", "health"]

# tini collects what a session leaves behind: a process whose parent ended goes to the
# container's first process, and the server waits only for those it started itself. -s
# lets it do so also behind another init, which `init: true` in compose puts first. The
# entrypoint ends in `exec`, so the server is tini's child and gets the signals.
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/opt/web-terminal-kiro/entrypoint.sh"]
