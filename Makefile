.PHONY: vet lint test test-log sandbox-test

vet:
	go vet ./...

lint:
	golangci-lint run

test:
	go test ./...

# Runs go test ./... as test does, and also writes its output to
# logs/go-test.out, which it empties first. The file starts and ends with the
# date and time, so it shows how long the run took. Make fails when go test
# fails: go test's exit status leaves the pipe through fd 3, past tee.
TEST_LOG := logs/go-test.out
test-log:
	@mkdir -p $(dir $(TEST_LOG)) && : >$(TEST_LOG)
	@echo "started $$(date '+%Y-%m-%d %H:%M:%S %Z')" | tee -a $(TEST_LOG)
	@exec 4>&1; \
	status=$$( { { go test ./... 2>&1; echo $$? >&3; } | tee -a $(TEST_LOG) >&4; } 3>&1 ); \
	echo "finished $$(date '+%Y-%m-%d %H:%M:%S %Z'), go test exited $$status" | tee -a $(TEST_LOG); \
	exit $$status

# Needs Docker and openssl. Builds the image, checks how it starts, then runs
# sandbox/test.sh inside it. The script runs as root only so it can act as
# each user. The image itself never runs as root.
IMAGE := issuedog:sandbox-test
sandbox-test:
	docker build -t $(IMAGE) .
	@user=$$(docker image inspect --format '{{.Config.User}}' $(IMAGE)); \
	if [ "$$user" = issuedog ]; then echo "PASS image user"; else echo "FAIL image user: want 'issuedog', got '$$user'"; exit 1; fi
	@if docker run --rm --cap-add NET_ADMIN $(IMAGE) --version >/dev/null; then echo "PASS the image starts the daemon"; else echo "FAIL the image starts the daemon"; exit 1; fi
	@if docker run --rm $(IMAGE) --version >/dev/null 2>&1; then echo "FAIL the image starts without NET_ADMIN"; exit 1; else echo "PASS the image refuses to start without NET_ADMIN"; fi
	@key=$$(mktemp) && openssl genrsa 2048 >"$$key" 2>/dev/null && chmod 0644 "$$key" && \
	docker run --rm --user root --cap-add NET_ADMIN --entrypoint /bin/sh \
		-v "$(CURDIR)/sandbox/test.sh:/test.sh:ro" -v "$$key:/test-key.pem:ro" $(IMAGE) /test.sh; \
	status=$$?; rm -f "$$key"; exit $$status
