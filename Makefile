.PHONY: vet lint test test-log image-test sandbox-test image repo-image network shadow run update logs stop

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

# Needs Docker and openssl. Builds the images as make image does, checks how
# $(RUN_IMAGE) starts, then runs sandbox/test.sh inside it, so the checks run
# on the image make run would run: the repo's own when it has one, and
# issuedog otherwise. The script runs as root only so it can act as each user.
# The image itself never runs as root.
IMAGE := issuedog:sandbox-test
sandbox-test: image
	@user=$$(docker image inspect --format '{{.Config.User}}' $(RUN_IMAGE)); \
	if [ "$$user" = issuedog ]; then echo "PASS image user"; else echo "FAIL image user: want 'issuedog', got '$$user'"; exit 1; fi
	@entry=$$(docker image inspect --format '{{json .Config.Entrypoint}}' $(RUN_IMAGE)); \
	if [ "$$entry" = '["/usr/bin/tini","-s","--","/usr/local/bin/issuedog"]' ]; then echo "PASS tini starts the daemon, and reaps orphans"; else echo "FAIL image entrypoint: want tini starting the daemon, got $$entry"; exit 1; fi
	@if docker run --rm --cap-add NET_ADMIN $(RUN_IMAGE) --version >/dev/null; then echo "PASS the image starts the daemon"; else echo "FAIL the image starts the daemon"; exit 1; fi
	@if docker run --rm $(RUN_IMAGE) --version >/dev/null 2>&1; then echo "FAIL the image starts without NET_ADMIN"; exit 1; else echo "PASS the image refuses to start without NET_ADMIN"; fi
	@key=$$(mktemp) && openssl genrsa 2048 >"$$key" 2>/dev/null && chmod 0644 "$$key" && \
	docker run --rm --user root --cap-add NET_ADMIN --entrypoint /bin/sh \
		-v "$(CURDIR)/sandbox/test.sh:/test.sh:ro" -v "$$key:/test-key.pem:ro" $(RUN_IMAGE) /test.sh; \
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
# CLAUDE_CODE_OAUTH_TOKEN and ANTHROPIC_API_KEY. The default is .env for the
# daemon named issuedog and $(NAME).env for any other; ENV_FILE=path names
# another file for any name. .env is kept out of git and out of the image's
# build context; $(NAME).env isn't.
#
# The image they run is issuedog, built from this checkout's Dockerfile, or
# the repo's own when the repo that ENV_FILE names has one at
# .issuedog/Dockerfile; see image below. RUN_IMAGE=name runs another.
NAME ?= issuedog
ENV_FILE ?= $(if $(filter issuedog,$(NAME)),.env,$(NAME).env)
# The repo's own image is issuedog-<repo name>, the part of ISSUEDOG_REPO in
# ENV_FILE after the slash, in lower case since a Docker tag takes none.
# HAS_REPO_IMAGE is y when the fetch found a Dockerfile. Both, and so
# RUN_IMAGE, are read when a recipe runs, after the fetch, not when this file
# is read; $(wildcard) would miss a Dockerfile the fetch has just written.
REPO_IMAGE = issuedog-$(shell sed -n 's/^ISSUEDOG_REPO=//p' $(ENV_FILE) 2>/dev/null | tail -n 1 | sed 's,.*/,,' | tr '[:upper:]' '[:lower:]')
HAS_REPO_IMAGE = $(shell test -f .repo-image/Dockerfile && echo y)
RUN_IMAGE ?= $(if $(HAS_REPO_IMAGE),$(REPO_IMAGE),issuedog)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# The App's key lives in the state volume, and the clone and the runs in the
# work volume. A shadow run has a work volume of its own, so it can run beside
# the daemon. NET_ADMIN is for the firewall the daemon puts around its runs.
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
		echo "  CLAUDE_CODE_OAUTH_TOKEN=...   (or ANTHROPIC_API_KEY=...)"; \
		echo "See docs/running.md, Running the image."; \
		exit 1; }

# Builds this checkout's Dockerfile as issuedog, with this checkout's version
# in it. When the repo that ENV_FILE names holds a Dockerfile at
# .issuedog/Dockerfile, starting FROM issuedog, it then builds that directory,
# fetched into .repo-image/ by repo-image, as $(REPO_IMAGE), the repo's own
# image, which make run, make shadow and make sandbox-test run in place of
# issuedog. The plain image is always rebuilt first, so the repo's own never
# runs on a stale base. make update works on either: Go stays in the image.
image: repo-image
	docker build --build-arg VERSION=$(VERSION) -t issuedog .
	$(if $(HAS_REPO_IMAGE),docker build -t $(REPO_IMAGE) .repo-image)

# Fetches the .issuedog/ directory of the repo that ENV_FILE names into
# .repo-image/, which git and the image's build context leave out, keeping
# subdirectories and executable bits, so a script beside the Dockerfile copies
# into the image runnable. It empties .repo-image/ first, so a Dockerfile from
# an earlier fetch never picks the image. Without ENV_FILE, without
# ISSUEDOG_REPO in it, or when the repo has no .issuedog/, it fetches nothing
# and the plain image is built and run. It reads the repo's default branch,
# or for make shadow the branch CONFIG_BRANCH names, so a Dockerfile can be
# tried before it merges. gh must be installed and logged in on this machine
# with read access to the repo: a fetch that fails stops the recipe before
# anything is built, so the plain image is never run in place of the repo's.
repo-image:
	@rm -rf .repo-image && mkdir .repo-image
	@[ -f $(ENV_FILE) ] || exit 0; \
	repo=$$(sed -n 's/^ISSUEDOG_REPO=//p' $(ENV_FILE) | tail -n 1); \
	[ -n "$$repo" ] || exit 0; \
	fail() { \
		echo "$$1"; \
		echo "$(ENV_FILE) names $$repo, so make fetches its .issuedog/ directory with gh to build its own image."; \
		echo "Nothing was built. See docs/running.md, Running the image."; \
		exit 1; }; \
	command -v gh >/dev/null || fail "gh is not installed. Install it (https://cli.github.com), then log in with gh auth login as an account that can read $$repo."; \
	default=$$(gh api "repos/$$repo" --jq .default_branch) || \
		fail "gh could not read $$repo. Log in with gh auth login as an account that can read $$repo, and check that ISSUEDOG_REPO in $(ENV_FILE) names it."; \
	branch='$(if $(filter shadow,$(MAKECMDGOALS)),$(CONFIG_BRANCH))'; branch=$${branch:-$$default}; \
	root=$$(gh api "repos/$$repo/commits/$$branch" --jq .commit.tree.sha) || \
		fail "gh could not read the branch $$branch of $$repo. Check that it exists."; \
	dir=$$(gh api "repos/$$repo/git/trees/$$root" --jq '.tree[] | select(.path == ".issuedog" and .type == "tree") | .sha') || \
		fail "gh could not list the files of $$repo on $$branch."; \
	if [ -z "$$dir" ]; then echo "$$repo has no .issuedog/ on $$branch, so issuedog is its image"; exit 0; fi; \
	files=$$(gh api "repos/$$repo/git/trees/$$dir?recursive=1" \
		--jq 'if .truncated then error("the list is truncated") else .tree[] | select(.type == "blob") | "\(.mode) \(.sha) \(.path)" end') || \
		fail "gh could not list the files under .issuedog/ of $$repo on $$branch."; \
	printf '%s\n' "$$files" | while read -r mode sha path; do \
		[ -n "$$path" ] || continue; \
		mkdir -p ".repo-image/$$(dirname "$$path")" && \
		gh api -H 'Accept: application/vnd.github.raw+json' "repos/$$repo/git/blobs/$$sha" >".repo-image/$$path" || \
			fail "gh could not download .issuedog/$$path of $$repo on $$branch."; \
		if [ "$$mode" = 100755 ]; then chmod 755 ".repo-image/$$path"; fi; \
	done || exit 1; \
	echo "fetched .issuedog/ of $$repo on $$branch into .repo-image/"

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
# CONFIG_BRANCH=name reads .issuedog/config.yaml, and fetches the repo's
# .issuedog/Dockerfile, from that branch in place of the default branch, for a
# config or an image that isn't merged yet.
shadow: need-env repo-image network image
	$(DOCKER_RUN) --rm --name $(NAME)-shadow -v $(NAME)-shadow-work:/work $(RUN_IMAGE) \
		-shadow $(if $(ISSUES),-issues $(ISSUES)) $(if $(CONFIG_BRANCH),-config-branch $(CONFIG_BRANCH))

# Builds the image and starts the daemon for real, in the background, as the
# container $(NAME). Docker starts it again if it stops with an error and
# when Docker itself starts. A daemon of that name that is running already is
# stopped first and replaced; a daemon of another name is left alone.
# Follow it with make logs, and stop it with make stop.
run: need-env repo-image network image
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