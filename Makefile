.PHONY: vet lint test test-log image-test sandbox-test

vet:
	go vet ./...

lint:
	golangci-lint run

# go test's own deadline for each package, 18m, matches verify.commands in
# .issuedog/config.yaml. It clears the default 10m, which internal/daemon can
# reach on a loaded host, and stays under verify's 20m command_timeout, so a
# package that hangs still panics with its goroutine dump.
GO_TEST = go test -timeout 18m ./...

test:
	$(GO_TEST)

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

# Runs go test as test does, writing its output to logs/go-test.out too.
test-log:
	$(call logged,logs/go-test.out,$(GO_TEST))

# Needs Docker. Builds the image, then runs go test in it as agent, the
# way verify.commands run, on a copy of this checkout, writing the output to
# logs/image-test.out too. HOME is agent's own: the image's HOME is
# issuedog's /work, which agent can't write.
IMAGE_TEST = docker run --rm --cap-add NET_ADMIN --user agent -e HOME=/home/agent \
	--entrypoint /bin/sh -v "$(CURDIR):/src:ro" $(IMAGE) \
	-c 'cp -r /src /tmp/src && cd /tmp/src && go version && $(GO_TEST)'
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
