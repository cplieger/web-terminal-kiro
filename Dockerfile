# check=error=true

# --- The page ---
FROM node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS page
WORKDIR /build/page
# The lock names each package by its sum. No script of a package runs: this page
# drives a shell.
COPY page/package.json page/package-lock.json page/.npmrc ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY page/ ./
COPY docs/openapi.json ../docs/
RUN node node_modules/vite/bin/vite.js build
# What the page is made of: a scanner cannot see it in the bundle.
RUN mkdir /sbom && npm sbom --package-lock-only --omit dev --sbom-format cyclonedx >/sbom/page.cdx.json

# --- The server, with the page in it ---
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS builder
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
WORKDIR /build
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY internal/toolset/required-tools.txt internal/toolset/
COPY bundled-tools.json ./

# Bake the published tool catalog, which carries the mise and aqua registries'
# license texts: the root-running tools engine installs from the addresses and
# checksums it names, and docs/tools.md "The catalog" says when this copy is
# used. The build checks TOOL_CATALOG_SHA256 first, since TLS authenticates
# GitHub, not the asset; `toolcatalog verify` then checks that every
# required-tools.txt name resolves for linux amd64 and arm64. Renovate moves
# TOOL_CATALOG_VERSION and the digest in one PR (the `# repin:` marker below).
# renovate: datasource=github-releases depName=cplieger/tool-catalog
ARG TOOL_CATALOG_VERSION=v2026.12.31
# repin: dep=cplieger/tool-catalog url=https://github.com/cplieger/tool-catalog/releases/download/{version}/tool-catalog.json
ARG TOOL_CATALOG_SHA256=952af6495ffb0764fc44917eda94012f0c4a35dd3760318d225c7e2281c22963 # tool-catalog v2026.07.24.1907
ARG TOOL_CATALOG_URL=https://github.com/cplieger/tool-catalog/releases/download/${TOOL_CATALOG_VERSION}/tool-catalog.json
# The verifier is the toolbelt module go.mod requires (a `tool` directive), so
# `go tool toolcatalog` is always the version the engine links, and resolving it
# through go.mod needs no VCS query (this stage has no git). Not `GOPROXY=off`:
# `go mod download` writes into a cache mount, which a layer-cache hit does not
# restore, so a cold module cache must stay able to fetch.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 20 --max-time 300 --retry 7 --retry-max-time 150 --retry-all-errors -fsSL -o /tmp/tool-catalog.json "${TOOL_CATALOG_URL}" && \
    printf '%s  /tmp/tool-catalog.json\n' "$TOOL_CATALOG_SHA256" | sha256sum -c - && \
    go tool toolcatalog verify -catalog /tmp/tool-catalog.json -require internal/toolset/required-tools.txt \
      -overlay bundled-tools.json

COPY . ./
COPY --from=page /build/page/dist/ dist/
COPY --from=page /build/page/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json /tmp/wire.json

# go.mod and package-lock.json name the engine each on its own. A page and a server
# that cannot talk to each other would refuse every terminal while /healthz is green.
# Built and then run, since `go run` gives 1 for every failure, and 2 says here that
# the check itself is broken.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -o /tmp/wirecheck ./scripts/wirecheck && /tmp/wirecheck -manifest /tmp/wire.json

RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /senechal-kiro .
# v1.0.0-dev.70
ADD https://github.com/escarcelle/ci.git#c15ef3032d579df1b7e58e641bf948d1bbb72834:licenses /ci/
RUN --mount=type=cache,target=/go/pkg/mod \
    sh /ci/collect-licenses.sh --name senechal-kiro . && \
    mkdir -p /out/usr/share/licenses/senechal-kiro/page && \
    cp -R dist/licenses/. /out/usr/share/licenses/senechal-kiro/page/ && \
    mkdir /out/data

# --- What runs ---
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
LABEL org.opencontainers.image.licenses="MPL-2.0 AND OFL-1.1 AND GPL-2.0-only AND GPL-3.0-or-later AND LGPL-2.0-or-later AND LGPL-2.1-or-later"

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
# build (the CI passes the number of its run); the `echo` consumes it, because BuildKit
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
    && install -d -m 0755 /opt/senechal-kiro/libexec \
    && dpkg-divert --local --rename --divert /opt/senechal-kiro/libexec/bwrap --add /usr/bin/bwrap \
    && test ! -e /usr/bin/bwrap \
    && /opt/senechal-kiro/libexec/bwrap --version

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

# Repoint root's pw_dir to /config/home so OpenSSH (which resolves "~"
# via getpwuid, NOT $HOME) reads and writes ~/.ssh/known_hosts under
# the persisted volume. Without this, every container recreation wipes
# the host-key cache.
RUN sed -i 's|^root:x:0:0:root:/root:|root:x:0:0:root:/config/home:|' /etc/passwd && \
    grep -q '^root:.*:/config/home:' /etc/passwd

COPY --from=builder /senechal-kiro /app/senechal-kiro
COPY --from=builder /out/usr/share/licenses /usr/share/licenses
COPY --from=page /sbom /usr/share/sbom
COPY --from=builder /tmp/tool-catalog.json /app/tool-catalog.json
# The bundled-tools file the engine merges over EVERY catalog it loads
# (baked, cached, fetched), so this app's four language servers survive a
# runtime catalog refresh. It is the same file the verify step above gates
# against, so the build cannot ship a catalog its own required set fails.
COPY bundled-tools.json /app/bundled-tools.json
COPY --chmod=755 entrypoint.sh /opt/senechal-kiro/entrypoint.sh
# With the command sandbox on, a tab's PATH leads with one of these two, so the
# bwrap kiro-cli resolves is the checked shim or one that refuses (internal/sandbox).
COPY --chmod=755 sandbox/bwrap.sh /opt/senechal-kiro/sandbox/bin/bwrap
COPY --chmod=755 sandbox/bwrap-unavailable.sh /opt/senechal-kiro/sandbox/unavailable/bwrap
# Where a pasted picture lands, and the parent of the server's /run/user/<uid> for the command
# sandbox. Made at build time and sticky world-writable like /tmp, because the container may
# run as a non-root user. A volume mounted at /uploads hides it and must be writable by that
# user.
RUN mkdir -p /uploads /run/user && chmod 1777 /uploads /run/user
# Empty, so that the server can tell a folder that was mounted from one that was forgotten.
COPY --from=builder --chmod=1777 /out/data /data

# The xclip link makes the server binary the clipboard tool kiro-cli copies with,
# which writes the copy to the terminal as OSC 52 (main.go). The
# paplay link makes it the tone player kiro-cli runs, which writes the tone to
# the terminal as DECPS notes the browser plays (internal/tone).
# dpkg overwrites a path no package owns, so installing the real xclip (apt:xclip)
# or paplay (apt:pulseaudio-utils) replaces its link.
RUN ln -s /app/senechal-kiro /usr/bin/xclip && \
    ln -s /app/senechal-kiro /usr/bin/paplay && \
    ln -s /app/senechal-kiro /usr/local/bin/senechal-kiro

WORKDIR /workspace
# HTTPS, the plain port that leads there, and health and metrics.
EXPOSE 9848 9849 9850

# start-period is the selected startup tolerance for a HEALTHY /healthz, which
# needs a completed kiro-cli install (about 528 MB) that runs in the background
# from the server's start. It is deliberately below the retry worst case: health
# never restarts the container, so a slow first boot only shows unhealthy until it
# converges. tests/image-smoke.conf sizes SMOKE_TIMEOUT from it and carries the
# derivation.
HEALTHCHECK --interval=30s --timeout=6s --retries=3 --start-period=20m \
    CMD ["/app/senechal-kiro", "health"]

# tini collects what a session leaves behind: a process whose parent ended goes to the
# container's first process, and the server waits only for those it started itself. -s
# lets it do so also behind another init, which `init: true` in compose puts first. The
# entrypoint ends in `exec`, so the server is tini's child and gets the signals.
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/opt/senechal-kiro/entrypoint.sh"]
