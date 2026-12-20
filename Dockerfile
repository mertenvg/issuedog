# syntax=docker/dockerfile:1

# Node, for Claude Code's npm package and for the Playwright MCP server, in
# one exact version for both stages and the runtime image: an LTS release.
ARG NODE_VERSION=26.15.0
# The Playwright MCP server, and the playwright-core it depends on. That
# playwright-core names the Chromium build Playwright installs (its
# browsers.json), so it pins Chromium too. Bump them together:
# PLAYWRIGHT_VERSION is the exact version of playwright-core in the
# dependencies of that release of @playwright/mcp, as
# `npm view @playwright/mcp@<version> dependencies` prints them.
ARG PLAYWRIGHT_MCP_VERSION=0.0.83
ARG PLAYWRIGHT_VERSION=1.64.0-alpha-1790635538000

FROM golang:1.27.2-trixie AS build
WORKDIR /src
# golangci-lint is built with this stage's Go, which the runtime image
# carries too, so the linter and the toolchain it checks with agree.
ARG GOLANGCI_LINT_VERSION=v2.15.0
RUN CGO_ENABLED=0 GOBIN=/out go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}" \
 && /out/golangci-lint --version | grep -F "version ${GOLANGCI_LINT_VERSION#v} built with $(go env GOVERSION) from"
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The extra tools the runtime stage installs for the repo the daemon serves
# (docs/running.md, Extra tools in the image), in three layers:
# image.conf.yaml at the root of this checkout, then local.conf.yaml beside
# it, the host's override kept out of git, then the settings file's
# IMAGE_APT_PACKAGES and IMAGE_GO_TOOLS lines, which the Makefile passes as
# build arguments and a plain docker build leaves empty. cmd/imageconf merges
# each list and writes it to /out/image, one entry per line; a malformed
# layer fails the build here, naming the file or the line and the key or
# entry. Neither file reaches the runtime stage.
ARG IMAGE_APT_PACKAGES=""
ARG IMAGE_GO_TOOLS=""
RUN go run ./cmd/imageconf -dir . -out /out/image -apt "${IMAGE_APT_PACKAGES}" -go "${IMAGE_GO_TOOLS}"
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=${VERSION}" -o /out/issuedog ./cmd/issuedog

# The npm package's postinstall swaps bin/claude.exe for the native binary of
# the build platform, so only that one file is copied into the runtime image.
FROM node:${NODE_VERSION}-trixie-slim AS claude
ARG CLAUDE_CODE_VERSION=2.1.287
RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && mkdir /out \
 && cp "$(npm root -g)/@anthropic-ai/claude-code/bin/claude.exe" /out/claude \
 && /out/claude --version | grep -F "${CLAUDE_CODE_VERSION}"

# The Playwright MCP server, with Playwright's Chromium and its headless shell
# inside playwright-core's own tree (PLAYWRIGHT_BROWSERS_PATH=0), so the one
# package directory holds all of it. playwright-core's own CLI installs them,
# so they are the builds the installed playwright-core names. npx would fetch
# whatever playwright the registry has instead.
FROM node:${NODE_VERSION}-trixie-slim AS playwright
ARG PLAYWRIGHT_MCP_VERSION
RUN npm install -g "@playwright/mcp@${PLAYWRIGHT_MCP_VERSION}" \
 && PLAYWRIGHT_BROWSERS_PATH=0 node "$(npm root -g)/@playwright/mcp/node_modules/playwright-core/cli.js" install chromium

# libatomic1 is for the node binary copied in below: on arm64 it links
# libatomic.so.1, which debian's slim image lacks and Node's own image has.
FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git iptables libatomic1 libcap2-bin tini \
 && rm -rf /var/lib/apt/lists/*

# Fixed uids and gids, so files on mounted volumes keep their owners across
# rebuilds.
RUN groupadd --system --gid 10001 issuedog \
 && groupadd --system --gid 10002 agent \
 && useradd --system --uid 10001 --gid issuedog --home-dir /work --no-create-home --shell /usr/sbin/nologin issuedog \
 && useradd --system --uid 10002 --gid agent --home-dir /home/agent --create-home --shell /usr/sbin/nologin agent \
 && chmod 0700 /home/agent \
 && install -d -o issuedog -g issuedog -m 0755 /work \
 && install -d -o agent -g agent -m 0755 /work/runs \
 && install -d -o issuedog -g issuedog -m 0700 /state \
 && install -d -o issuedog -g issuedog -m 0755 /run/issuedog

COPY --from=claude /out/claude /usr/local/bin/claude

# Node, the Playwright MCP server and Playwright's Chromium, for a browser an
# agent run can drive, root-owned and world-readable. An agent run gets only
# /usr/local/bin, /usr/bin and /bin on PATH and no other environment
# (agent.CommandEnv), so mcp-server-playwright is a script there that sets
# the PLAYWRIGHT_BROWSERS_PATH the browsers were installed with; without it,
# Playwright looks in the user's ~/.cache. Chromium's system libraries come
# from playwright-core's install-deps, while this stage is still root.
COPY --from=playwright /usr/local/bin/node /usr/local/bin/node
COPY --from=playwright /usr/local/lib/node_modules/@playwright/mcp /usr/local/lib/node_modules/@playwright/mcp
COPY --chmod=0755 <<'EOF' /usr/local/bin/mcp-server-playwright
#!/bin/sh
PLAYWRIGHT_BROWSERS_PATH=0 exec /usr/local/bin/node /usr/local/lib/node_modules/@playwright/mcp/cli.js "$@"
EOF
RUN apt-get update \
 && node /usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core/cli.js install-deps chromium \
 && rm -rf /var/lib/apt/lists/*

# Each pin is checked on what the image holds: Node, the MCP server, its
# playwright-core, and the Chromium builds that playwright-core names, which
# must be the only ones installed.
ARG NODE_VERSION
ARG PLAYWRIGHT_MCP_VERSION
ARG PLAYWRIGHT_VERSION
RUN node --version | grep -Fx "v${NODE_VERSION}" \
 && mcp-server-playwright --version | grep -Fx "Version ${PLAYWRIGHT_MCP_VERSION}" \
 && core=/usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core \
 && node -p "require('$core/package.json').version" | grep -Fx "${PLAYWRIGHT_VERSION}" \
 && want=$(node -e "for (const b of require('$core/browsers.json').browsers) if (b.name === 'chromium' || b.name === 'chromium-headless-shell') console.log(b.name.replace(/-/g, '_') + '-' + b.revision)" | sort) \
 && echo "$want" | grep -qx 'chromium-[0-9]*' \
 && echo "$want" | grep -qx 'chromium_headless_shell-[0-9]*' \
 && browsers=$(find /usr/local/lib/node_modules/@playwright/mcp -type d -name .local-browsers) \
 && test "$(echo "$browsers" | wc -l)" -eq 1 \
 && got=$(ls "$browsers" | grep '^chromium' | sort) \
 && echo "Chromium builds: want" $want "got" $got \
 && test "$got" = "$want"

# The toolchain this repo's verify.commands need (`go vet ./...`,
# `golangci-lint run` and `go test ./...`), which run as agent with only
# /usr/local/bin, /usr/bin and /bin on PATH (agent.CommandEnv). One copy of
# the build stage's Go, with no module cache, and golangci-lint built with it.
COPY --from=build /usr/local/go /usr/local/go
COPY --from=build /out/golangci-lint /usr/local/bin/golangci-lint
RUN ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/

# Extra tools for the repo the daemon serves, which its verify commands or
# its runs need: the Debian packages and the Go tools, as module@version,
# that the build stage merged, one entry per line. Each RUN mounts the build
# stage's lists rather than copying them, so the image holds neither them nor
# the files they came from, and this stage takes no build argument for them.
# They are installed here, while this stage is still root: nothing in the
# container runs as root, and a run sits behind the firewall and the egress
# proxy, so nothing can be installed during one. Go tools go into
# /usr/local/bin, on an agent run's fixed PATH (agent.CommandEnv), built with
# the image's own Go, and leave no module or build cache behind. An empty
# list installs nothing.
RUN --mount=type=bind,from=build,source=/out/image,target=/tmp/image \
    set -f; set -- $(cat /tmp/image/apt-packages); set +f; \
    if [ $# -gt 0 ]; then \
      apt-get update \
   && apt-get install -y --no-install-recommends "$@" \
   && rm -rf /var/lib/apt/lists/*; \
    fi
RUN --mount=type=bind,from=build,source=/out/image,target=/tmp/image \
    set -f; set -- $(cat /tmp/image/go-tools); set +f; \
    if [ $# -gt 0 ]; then \
      for tool; do \
        HOME=/tmp/go-install GOPATH=/tmp/go-install/go GOCACHE=/tmp/go-install/cache GOFLAGS=-modcacherw GOTOOLCHAIN=local GOBIN=/usr/local/bin \
          go install "$tool" || exit 1; \
      done \
   && rm -rf /tmp/go-install; \
    fi

# The daemon gets the only capabilities in the image: switching to agent for
# stage runs, and applying the agent firewall (#25). Only root and the
# issuedog group can run it, so agent can't borrow them. setcap comes last
# because chown clears file capabilities.
#
# The kernel refuses to start the binary unless the container grants every
# one of these, so run the image with --cap-add NET_ADMIN, and without
# --security-opt no-new-privileges, which ignores file capabilities.
#
# An updated binary at ISSUEDOG_UPDATE_BIN gets no capabilities of its own:
# this binary hands these three on to it as ambient capabilities when it
# starts, and the updated binary clears its inheritable and ambient sets
# first thing, so they reach no child it doesn't raise them for.
COPY --from=build /out/issuedog /usr/local/bin/issuedog
RUN chown root:issuedog /usr/local/bin/issuedog \
 && chmod 0750 /usr/local/bin/issuedog \
 && setcap cap_setuid,cap_setgid,cap_net_admin+ep /usr/local/bin/issuedog

# Nothing in the container runs as root.
USER issuedog
ENV HOME=/work
# `go install` run as issuedog in the container puts an updated binary here,
# under HOME, in the work volume, so it outlives the container. When a file
# is there, owned by issuedog or root and writable by nobody else, the
# image's binary execs it with its own capabilities; with none there, the
# image's binary runs on.
ENV ISSUEDOG_UPDATE_BIN=/work/go/bin/issuedog
# The image's version, which `issuedog --version` prints beside the binary's
# own: the same VERSION the build stage builds into the binary, and the
# environment carries it to any binary the container later runs.
ARG VERSION=dev
ENV ISSUEDOG_IMAGE_VERSION=${VERSION}

# tini is the container's PID 1 and starts the daemon. PID 1 inherits every
# process whose parent exits, such as git's detached maintenance after a
# fetch, and tini reaps each as it exits. The daemon reaps only what it
# starts, so as PID 1 it would keep the rest as zombies until the container
# ran out of PIDs. -s makes tini a subreaper when it isn't PID 1, as under
# docker run --init.
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/usr/local/bin/issuedog"]
