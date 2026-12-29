.PHONY: vet lint test test-log image-test sandbox-test image network shadow run update logs stop hub-image hub-run hub-logs hub-stop

vet:
	go vet ./...

lint:
	golangci-lint run

test:
	go test ./...

# $(call logged,file,command) runs command and also writes its output to file,
# which it empties first. The file starts and ends with the date and time, so
# it shows how long the run took. Make fails when the command fails: its exit
# status leaves the pipe through fd 3, past tee.
define logged
	@mkdir -p $(dir $(1)) && : >$(1)
	@echo "started $$(date '+%Y-%m-%d %H:%M:%S %Z')" | tee -a $(1)
	@exec 4>&1; \
	status=$$( { { $(2) 2>&1; echo $$? >&3; } | tee -a $(1) >&4; } 3>&1 ); \
	echo "finished $$(date '+%Y-%m-%d %H:%M:%S %Z'), exit status $$status" | tee -a $(1); \
	exit $$status
endef

# Runs go test ./... as test does, writing its output to logs/go-test.out too.
test-log:
	$(call logged,logs/go-test.out,go test ./...)

# Needs Docker. Builds the image, then runs go test ./... in it as agent, the
# way verify.commands run, on a copy of this checkout, writing the output to
# logs/image-test.out too. HOME is agent's own: the image's HOME is
# issuedog's /work, which agent can't write.
IMAGE_TEST = docker run --rm --cap-add NET_ADMIN --user agent -e HOME=/home/agent \
	--entrypoint /bin/sh -v "$(CURDIR):/src:ro" $(IMAGE) \
	-c 'cp -r /src /tmp/src && cd /tmp/src && go version && go test ./...'
image-test:
	docker build -t $(IMAGE) .
	$(call logged,logs/image-test.out,$(IMAGE_TEST))

# Needs Docker and openssl. Builds the image, checks how it starts, then runs
# sandbox/test.sh inside it. The script runs as root only so it can act as
# each user. The image itself never runs as root.
IMAGE := issuedog:sandbox-test
sandbox-test:
	docker build -t $(IMAGE) .
	@user=$$(docker image inspect --format '{{.Config.User}}' $(IMAGE)); \
	if [ "$$user" = issuedog ]; then echo "PASS image user"; else echo "FAIL image user: want 'issuedog', got '$$user'"; exit 1; fi
	@entry=$$(docker image inspect --format '{{json .Config.Entrypoint}}' $(IMAGE)); \
	if [ "$$entry" = '["/usr/bin/tini","-s","--","/usr/local/bin/issuedog"]' ]; then echo "PASS tini starts the daemon, and reaps orphans"; else echo "FAIL image entrypoint: want tini starting the daemon, got $$entry"; exit 1; fi
	@if docker run --rm --cap-add NET_ADMIN $(IMAGE) --version >/dev/null; then echo "PASS the image starts the daemon"; else echo "FAIL the image starts the daemon"; exit 1; fi
	@if docker run --rm $(IMAGE) --version >/dev/null 2>&1; then echo "FAIL the image starts without NET_ADMIN"; exit 1; else echo "PASS the image refuses to start without NET_ADMIN"; fi
	@key=$$(mktemp) && openssl genrsa 2048 >"$$key" 2>/dev/null && chmod 0644 "$$key" && \
	docker run --rm --user root --cap-add NET_ADMIN --entrypoint /bin/sh \
		-v "$(CURDIR)/sandbox/test.sh:/test.sh:ro" -v "$$key:/test-key.pem:ro" $(IMAGE) /test.sh; \
	status=$$?; rm -f "$$key"; exit $$status

# The recipes below need Docker. They build and run the image for real,
# against the repo that ENV_FILE names (docs/running.md, Running the image).
#
# NAME names the daemon, so a daemon for a second repo can run beside the
# first on one machine: make run NAME=other. It names the container $(NAME),
# the shadow run's container $(NAME)-shadow, and the volumes $(NAME)-state,
# $(NAME)-work and $(NAME)-shadow-work. The default is issuedog.
#
# ENV_FILE holds the daemon's settings, one NAME=value per line with no
# quotes: ISSUEDOG_REPO, ISSUEDOG_APP_ID, ISSUEDOG_INSTALLATION_ID, and one of
# CLAUDE_CODE_OAUTH_TOKEN and ANTHROPIC_API_KEY. A daemon against the hub
# names ISSUEDOG_HUB_URL and ISSUEDOG_HUB_TOKEN in place of ISSUEDOG_APP_ID
# and ISSUEDOG_INSTALLATION_ID, or ISSUEDOG_HUB_URL alone with hub-token in
# the state volume (docs/running.md, Running against the hub). The default
# is .env for the daemon named issuedog and $(NAME).env for any other;
# ENV_FILE=path names another file for any name. .env is kept out of git and
# out of the image's build context; $(NAME).env isn't.
#
# The settings file may also name extra tools for the image, which the image
# recipe passes as build arguments, for the repo's verify commands and runs:
# IMAGE_APT_PACKAGES, a space-separated list of Debian packages, and
# IMAGE_GO_TOOLS, a space-separated list of Go tools as module@version, such
# as
#   IMAGE_APT_PACKAGES=postgresql-client protobuf-compiler
#   IMAGE_GO_TOOLS=google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
# The Dockerfile merges them on top of image.conf.yaml and local.conf.yaml at
# the root of this checkout, which it reads from the build context itself,
# so they need no build argument. Nothing in the container runs as root,
# and a run sits behind the firewall and the egress proxy, so nothing can be
# installed during a run; a changed list takes effect when the image is
# built again. A missing file or line is an empty list, which adds nothing.
# A host install puts such tools in /usr/local/bin, /usr/bin or /bin itself
# (docs/running.md).
NAME ?= issuedog
RUN_IMAGE ?= issuedog
ENV_FILE ?= $(if $(filter issuedog,$(NAME)),.env,$(NAME).env)
# $(call setting,KEY) is the value of the last KEY= line in $(ENV_FILE),
# or empty when the file or the line is missing.
setting = $(if $(wildcard $(ENV_FILE)),$(shell sed -n 's/^$(1)=//p' $(ENV_FILE) | tail -n 1))
IMAGE_APT_PACKAGES = $(call setting,IMAGE_APT_PACKAGES)
IMAGE_GO_TOOLS = $(call setting,IMAGE_GO_TOOLS)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# The App's key or the hub's worker token lives in the state volume, and the
# clone and the runs in the work volume. A shadow run has a work volume of its
# own, so it can run beside the daemon. NET_ADMIN is for the firewall the
# daemon puts around its runs.
# Both run on the Docker network issuedog, which the network target creates.
DOCKER_RUN = docker run --cap-add NET_ADMIN --network issuedog --env-file $(ENV_FILE) -v $(NAME)-state:/state
# The file make logs writes the daemon's log to: logs/live.out for the daemon
# named issuedog, and logs/live-$(NAME).out for any other.
LIVE_LOG = $(if $(filter issuedog,$(NAME)),logs/live.out,logs/live-$(NAME).out)

# Fails before anything is built when the settings file is missing.
.PHONY: need-env
need-env:
	@test -f $(ENV_FILE) || { \
		echo "$(ENV_FILE) is missing. Create it with the daemon's settings, one NAME=value per line, no quotes:"; \
		echo "  ISSUEDOG_REPO=owner/name"; \
		echo "  ISSUEDOG_APP_ID=..."; \
		echo "  ISSUEDOG_INSTALLATION_ID=..."; \
		echo "    or, against the hub, in place of those two and the App's key:"; \
		echo "    ISSUEDOG_HUB_URL=..."; \
		echo "    ISSUEDOG_HUB_TOKEN=...   (or hub-token in the state volume)"; \
		echo "  CLAUDE_CODE_OAUTH_TOKEN=...   (or ANTHROPIC_API_KEY=...)"; \
		echo "See docs/running.md, Running the image, and Running against the hub."; \
		exit 1; }

# Builds the image as $(RUN_IMAGE), with this checkout's version and the extra
# tools image.conf.yaml, local.conf.yaml and the settings file name in it.
# run and shadow build it this way too.
image:
	docker build --build-arg VERSION=$(VERSION) \
		--build-arg 'IMAGE_APT_PACKAGES=$(IMAGE_APT_PACKAGES)' \
		--build-arg 'IMAGE_GO_TOOLS=$(IMAGE_GO_TOOLS)' \
		-t $(RUN_IMAGE) .

# Creates the Docker network issuedog when there is none. A run reaches only
# loopback, so the daemon relays each entry of network.services there, and
# resolves the entry's host through the DNS Docker gives a user-defined
# network; a service's container joins it to be reached:
# docker network connect issuedog <name>. The name is the same whatever NAME
# is, so one network serves every daemon on the machine. The network outlives
# the containers, and make stop leaves it, so a service joins it once.
network:
	@docker network inspect issuedog >/dev/null 2>&1 || docker network create issuedog

# Builds the image and makes a shadow run in the foreground: it logs what the
# daemon would do and writes nothing to GitHub. Ctrl-C ends it. Each turn is a
# real run of Claude, so limit it: make shadow ISSUES=12,15
# CONFIG_BRANCH=name reads .issuedog/config.yaml from that branch in place of
# the default branch, for a config that isn't merged yet.
shadow: need-env network image
	$(DOCKER_RUN) --rm --name $(NAME)-shadow -v $(NAME)-shadow-work:/work $(RUN_IMAGE) \
		-shadow $(if $(ISSUES),-issues $(ISSUES)) $(if $(CONFIG_BRANCH),-config-branch $(CONFIG_BRANCH))

# Builds the image and starts the daemon for real, in the background, as the
# container $(NAME). Docker starts it again if it stops with an error and
# when Docker itself starts. A daemon of that name that is running already is
# stopped first and replaced; a daemon of another name is left alone.
# Follow it with make logs, and stop it with make stop.
run: need-env network image
	@if docker container inspect $(NAME) >/dev/null 2>&1; then \
		echo "replacing the running $(NAME) container"; \
		docker stop $(NAME) >/dev/null && docker rm $(NAME) >/dev/null; \
	fi
	$(DOCKER_RUN) -d --name $(NAME) --restart unless-stopped -v $(NAME)-work:/work $(RUN_IMAGE)

# Updates the running daemon $(NAME) to issuedog at REF, a branch, tag or
# commit, without a rebuild: make update REF=v0.1.0. REF is main when unset.
# docker exec $(NAME) go install github.com/mertenvg/issuedog/cmd/issuedog@$(REF)
# runs as the image's user, issuedog, whose HOME is /work, so the binary lands
# at /work/go/bin/issuedog in the work volume. docker restart $(NAME) then
# starts the container again, where the image's binary hands over to that
# file, which logs its path, its own version and the image's as it starts.
# Last, docker exec $(NAME) issuedog --version prints the two versions.
# The file outlives make run, which keeps the work volume. To go back to the
# image's binary: docker exec $(NAME) rm /work/go/bin/issuedog, then
# docker restart $(NAME).
REF ?= main
update:
	docker exec $(NAME) go install github.com/mertenvg/issuedog/cmd/issuedog@$(REF)
	docker restart $(NAME)
	docker exec $(NAME) issuedog --version

# Follows the daemon's log, and writes it to $(LIVE_LOG) too.
logs:
	docker logs -f $(NAME) 2>/dev/null | tee $(LIVE_LOG)

# Stops the daemon. Docker doesn't start it again until make run does.
stop:
	docker stop $(NAME)

# The hub (docs/hub.md) has an image of its own, from Dockerfile.hub, and
# these recipes, which need Docker too. HUB_NAME names its container and its
# volume, $(HUB_NAME)-state, which holds the App's key and the store; the
# default is issuedog-hub. HUB_IMAGE names the image it runs.
#
# HUB_ENV_FILE holds the hub's settings, one NAME=value per line with no
# quotes: ISSUEDOG_HUB_APP_ID, ISSUEDOG_HUB_CLIENT_ID,
# ISSUEDOG_HUB_CLIENT_SECRET and ISSUEDOG_HUB_URL, and, when the defaults
# won't do, ISSUEDOG_HUB_LISTEN and ISSUEDOG_HUB_STORE. The default is
# hub.env, which is kept out of git and out of the images' build context.
# The App's key is stored in the volume once, before make hub-run:
#   docker run --rm -i -v issuedog-hub-state:/state issuedog-hub key import < app-key.pem
HUB_ENV_FILE ?= hub.env
HUB_NAME ?= issuedog-hub
HUB_IMAGE ?= issuedog-hub
# $(call hub_setting,KEY) is the value of the last KEY= line in
# $(HUB_ENV_FILE), or empty when the file or the line is missing, as
# setting is for $(ENV_FILE).
hub_setting = $(if $(wildcard $(HUB_ENV_FILE)),$(shell sed -n 's/^$(1)=//p' $(HUB_ENV_FILE) | tail -n 1))
# The port the hub listens on in its container: the port of
# ISSUEDOG_HUB_LISTEN, or 8080, its default, when that is unset. HUB_PORT is
# the host's port that make hub-run publishes it on, the same one unless
# set: make hub-run HUB_PORT=80.
HUB_LISTEN_PORT = $(or $(lastword $(subst :, ,$(call hub_setting,ISSUEDOG_HUB_LISTEN))),8080)
HUB_PORT ?= $(HUB_LISTEN_PORT)

# Fails before anything is built when the hub's settings file is missing.
.PHONY: need-hub-env
need-hub-env:
	@test -f $(HUB_ENV_FILE) || { \
		echo "$(HUB_ENV_FILE) is missing. Create it with the hub's settings, one NAME=value per line, no quotes:"; \
		echo "  ISSUEDOG_HUB_APP_ID=..."; \
		echo "  ISSUEDOG_HUB_CLIENT_ID=..."; \
		echo "  ISSUEDOG_HUB_CLIENT_SECRET=..."; \
		echo "  ISSUEDOG_HUB_URL=https://...   (the hub's public URL)"; \
		echo "  ISSUEDOG_HUB_LISTEN=:8080   (optional; :8080 when unset)"; \
		echo "  ISSUEDOG_HUB_STORE=...   (optional; /state/hub.sqlite when unset)"; \
		echo "See docs/hub.md."; \
		exit 1; }

# Builds the hub's image as $(HUB_IMAGE), with this checkout's version.
hub-image:
	docker build -f Dockerfile.hub --build-arg VERSION=$(VERSION) -t $(HUB_IMAGE) .

# Builds the hub's image and starts the hub in the background, as the
# container $(HUB_NAME), publishing its port on the host's $(HUB_PORT).
# Docker starts it again if it stops with an error and when Docker itself
# starts. A hub of that name that is running already is stopped first and
# replaced. Follow it with make hub-logs, and stop it with make hub-stop.
hub-run: need-hub-env hub-image
	@if docker container inspect $(HUB_NAME) >/dev/null 2>&1; then \
		echo "replacing the running $(HUB_NAME) container"; \
		docker stop $(HUB_NAME) >/dev/null && docker rm $(HUB_NAME) >/dev/null; \
	fi
	docker run -d --name $(HUB_NAME) --restart unless-stopped --env-file $(HUB_ENV_FILE) \
		-v $(HUB_NAME)-state:/state -p $(HUB_PORT):$(HUB_LISTEN_PORT) $(HUB_IMAGE)

# Follows the hub's log, and writes it to logs/hub.out too.
hub-logs:
	@mkdir -p logs
	docker logs -f $(HUB_NAME) 2>/dev/null | tee logs/hub.out

# Stops the hub. Docker doesn't start it again until make hub-run does.
hub-stop:
	docker stop $(HUB_NAME)
