# syntax=docker/dockerfile:1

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
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=${VERSION}" -o /out/issuedog ./cmd/issuedog

# The npm package's postinstall swaps bin/claude.exe for the native binary of
# the build platform, so only that one file is copied into the runtime image.
FROM node:22-trixie-slim AS claude
ARG CLAUDE_CODE_VERSION=2.1.287
RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && mkdir /out \
 && cp "$(npm root -g)/@anthropic-ai/claude-code/bin/claude.exe" /out/claude \
 && /out/claude --version | grep -F "${CLAUDE_CODE_VERSION}"

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git iptables libcap2-bin tini \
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

# The toolchain this repo's verify.commands need (`go vet ./...`,
# `golangci-lint run` and `go test ./...`), which run as agent with only
# /usr/local/bin, /usr/bin and /bin on PATH (agent.CommandEnv). One copy of
# the build stage's Go, with no module cache, and golangci-lint built with it.
COPY --from=build /usr/local/go /usr/local/go
COPY --from=build /out/golangci-lint /usr/local/bin/golangci-lint
RUN ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/

# The daemon gets the only capabilities in the image: switching to agent for
# stage runs, and applying the agent firewall (#25). Only root and the
# issuedog group can run it, so agent can't borrow them. setcap comes last
# because chown clears file capabilities.
#
# The kernel refuses to start the binary unless the container grants every
# one of these, so run the image with --cap-add NET_ADMIN, and without
# --security-opt no-new-privileges, which ignores file capabilities.
COPY --from=build /out/issuedog /usr/local/bin/issuedog
RUN chown root:issuedog /usr/local/bin/issuedog \
 && chmod 0750 /usr/local/bin/issuedog \
 && setcap cap_setuid,cap_setgid,cap_net_admin+ep /usr/local/bin/issuedog

# Nothing in the container runs as root.
USER issuedog
ENV HOME=/work

# tini is the container's PID 1 and starts the daemon. PID 1 inherits every
# process whose parent exits, such as git's detached maintenance after a
# fetch, and tini reaps each as it exits. The daemon reaps only what it
# starts, so as PID 1 it would keep the rest as zombies until the container
# ran out of PIDs. -s makes tini a subreaper when it isn't PID 1, as under
# docker run --init.
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/usr/local/bin/issuedog"]
