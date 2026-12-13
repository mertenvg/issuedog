#!/bin/sh
# Checks the sandbox from inside the image. `make sandbox-test` builds the
# image and runs this script in it as root, only so it can act as each user.
# The image itself runs as issuedog. Each check prints PASS or FAIL,
# and the script exits non-zero if any check failed.
set -u

failed=0

pass() { echo "PASS $1"; }
fail() { echo "FAIL $1"; failed=1; }

# check <name> <command...> passes when the command succeeds.
check() {
	name=$1
	shift
	if "$@" >/dev/null 2>&1; then pass "$name"; else fail "$name"; fi
}

# check_not <name> <command...> passes when the command fails.
check_not() {
	name=$1
	shift
	if "$@" >/dev/null 2>&1; then fail "$name"; else pass "$name"; fi
}

# expect <name> <want> <command...> passes when the command prints want.
expect() {
	name=$1
	want=$2
	shift 2
	got=$("$@" 2>&1)
	if [ "$got" = "$want" ]; then pass "$name"; else fail "$name: want '$want', got '$got'"; fi
}

# as <user> <command...> runs the command as user, with that user's HOME.
as() {
	user=$1
	shift
	home=$(getent passwd "$user" | cut -d: -f6)
	setpriv --reuid="$user" --regid="$user" --init-groups -- env HOME="$home" "$@"
}

# Users
expect "issuedog uid" 10001 id -u issuedog
expect "agent uid" 10002 id -u agent
expect "issuedog gid" 10001 id -g issuedog
expect "agent gid" 10002 id -g agent
expect "agent groups" agent id -nG agent

# Directories: owner, group and mode
expect "/work" "issuedog:issuedog 755" stat -c '%U:%G %a' /work
expect "/work/runs" "agent:agent 755" stat -c '%U:%G %a' /work/runs
expect "/state" "issuedog:issuedog 700" stat -c '%U:%G %a' /state
expect "/run/issuedog" "issuedog:issuedog 755" stat -c '%U:%G %a' /run/issuedog
expect "/home/agent" "agent:agent 700" stat -c '%U:%G %a' /home/agent

# Daemon binary
bin=/usr/local/bin/issuedog
expect "daemon binary owner and mode" "root:issuedog 750" stat -c '%U:%G %a' "$bin"
caps="$bin cap_setgid,cap_setuid,cap_net_admin=ep"
expect "daemon binary capabilities" "$caps" getcap "$bin"
expect "only the daemon has capabilities" "$caps" sh -c 'find / -xdev -type f -exec getcap {} + 2>/dev/null'
check "issuedog can run the daemon" as issuedog "$bin" --version
check_not "agent can't run the daemon" as agent "$bin" --version
check_not "agent can't read the daemon" as agent cat "$bin"

# App key: a 0600 key file owned by issuedog is readable by issuedog and not
# by agent. It goes in a directory agent can enter, so the file's own mode is
# what's checked.
key=/run/issuedog/sandbox-test-app-key.pem
install -o issuedog -g issuedog -m 0600 /dev/null "$key"
check "issuedog can read the key file" as issuedog cat "$key"
check_not "agent can't read the key file" as agent cat "$key"
rm -f "$key"

# Context files: a 0755 run dir and 0644 files owned by issuedog, which agent
# can read but not change (SPEC §3.2).
ctx=/run/issuedog/sandbox-test-run
install -d -o issuedog -g issuedog -m 0755 "$ctx"
install -o issuedog -g issuedog -m 0644 /dev/null "$ctx/prompt.md"
expect "context dir" "issuedog:issuedog 755" stat -c '%U:%G %a' "$ctx"
expect "context file" "issuedog:issuedog 644" stat -c '%U:%G %a' "$ctx/prompt.md"
check "agent can read a context file" as agent cat "$ctx/prompt.md"
check_not "agent can't write a context file" as agent sh -c 'echo x >>"$1"' sh "$ctx/prompt.md"
check_not "agent can't create files in the context dir" as agent touch "$ctx/new.md"
check_not "agent can't remove a context file" as agent rm -f "$ctx/prompt.md"
rm -rf "$ctx"

# Key import of a throwaway RSA key that make sandbox-test mounts.
key=/state/app-key.pem
check "issuedog imports the key" as issuedog "$bin" key import </test-key.pem
expect "imported key file" "issuedog:issuedog 600" stat -c '%U:%G %a' "$key"
check "issuedog can load the key" as issuedog "$bin" key check
check_not "agent can't read the imported key" as agent cat "$key"
check_not "agent started by the daemon can't read the imported key" as issuedog "$bin" as-agent -- cat "$key"
check_not "a non-PEM import is refused" as issuedog "$bin" key import </etc/hostname
check "the refused import kept the key" cmp -s /test-key.pem "$key"

# The daemon loads the key before it calls GitHub or applies the firewall.
# With placeholder settings it gets past them, logs that it loaded the key,
# and then stops at its first GitHub call, which these settings can't pass, so
# its log shows whether it got past the key. That line comes before any
# request, so this needs no internet access.
log=/run/issuedog/sandbox-test-daemon.log
as issuedog env ANTHROPIC_API_KEY=sandbox-test ISSUEDOG_REPO=sandbox/test \
	ISSUEDOG_APP_ID=1 ISSUEDOG_INSTALLATION_ID=1 "$bin" >"$log" 2>&1
check "the daemon starts with a 0600 key" grep -q "loaded the App key from $key" "$log"
chmod 0640 "$key"
as issuedog env ANTHROPIC_API_KEY=sandbox-test ISSUEDOG_REPO=sandbox/test \
	ISSUEDOG_APP_ID=1 ISSUEDOG_INSTALLATION_ID=1 "$bin" >"$log" 2>&1
check "the daemon refuses a 0640 key" grep -q "loading the App key: app key $key: mode 0640" "$log"
check_not "the daemon stops before egress with a 0640 key" grep -q 'egress proxy listening' "$log"
rm -f "$key" "$log"

# Agent processes (SPEC §3, §3.1). The unlisted `issuedog as-agent` starts a
# command as agent through the same uid switch as stage runs, from the
# daemon's cap_setuid and cap_setgid, so these check what an agent run gets.
expect "the daemon starts agent with agent's uid" 10002 as issuedog "$bin" as-agent -- id -u
expect "the daemon starts agent with agent's gid" 10002 as issuedog "$bin" as-agent -- id -g
expect "the daemon starts agent with no groups" 10002 as issuedog "$bin" as-agent -- id -G
zero=$(printf 'Cap%s:\t0000000000000000\n' Inh Prm Eff Amb)
expect "the daemon starts agent with no capabilities" "$zero" as issuedog "$bin" as-agent -- grep -E '^Cap(Eff|Prm|Inh|Amb):' /proc/self/status
check_not "agent started by the daemon can't read /state" as issuedog "$bin" as-agent -- ls /state
check_not "agent started by the daemon can't read the daemon" as issuedog "$bin" as-agent -- cat "$bin"

# Git handoff (SPEC §3.2). The unlisted `issuedog handoff` runs the daemon's
# own handoff of a run's commits: the bundle as agent, through the same uid
# switch as stage runs, then the fetch into the bare repo as issuedog. The
# agent's clone plants a hooks path, every hook, core.fsmonitor,
# core.sshCommand, and a filter and a diff driver its .gitattributes names.
# Each appends the uid it ran as to a marker of its own, so a plant git ran
# as issuedog would leave 10001 in one. The setup is checked too: a commit
# to hand off, the plants, a clone that can read the bare repo, and a plant
# that runs when agent's own git invites it. So a broken step fails by
# name, not through a later check that then tests nothing.
bare=/work/sandbox-test-handoff.git
run=sandbox-test-handoff
clone=/work/runs/$run
planted=$clone/.git/planted
markers=/tmp/sandbox-test-handoff-markers
# The global git config of git_as below: the bare repo, which agent doesn't
# own, is a safe.directory, as in the config the daemon's workspace writes
# for agent's clones.
gitconfig=/tmp/sandbox-test-handoff.gitconfig
printf '[safe]\n\tdirectory = %s\n' "$bare" >"$gitconfig"
chmod 0644 "$gitconfig"
install -d -m 1777 "$markers"

# git_as <user> <git args...> runs git as user, with gitconfig as its
# global config and a committer identity.
git_as() {
	gituser=$1
	shift
	as "$gituser" env GIT_CONFIG_GLOBAL="$gitconfig" GIT_AUTHOR_NAME=sandbox-test \
		GIT_AUTHOR_EMAIL=sandbox-test@example.invalid GIT_COMMITTER_NAME=sandbox-test \
		GIT_COMMITTER_EMAIL=sandbox-test@example.invalid git "$@"
}

# plant <path> <marker> [filter] writes, as agent, a script at path that
# appends the uid it runs as to <marker>.<uid> in markers. A filter then
# passes its input on.
plant() {
	last=
	if [ "$#" -gt 2 ]; then last='exec cat'; fi
	as agent sh -c 'printf "%s\n" "#!/bin/sh" "id -u >>$2/$3.\$(id -u)" "$4" >"$1" && chmod 0755 "$1"' \
		sh "$1" "$markers" "$2" "$last"
}

git_as issuedog init --quiet --bare --initial-branch=main "$bare"
tree=$(git_as issuedog --git-dir="$bare" mktree </dev/null)
start=$(git_as issuedog --git-dir="$bare" commit-tree -m start "$tree")
git_as issuedog --git-dir="$bare" update-ref refs/heads/main "$start"

git_as agent clone --quiet --no-hardlinks "$bare" "$clone"
as agent sh -c 'echo "* filter=planted diff=planted" >"$1/.gitattributes" && echo run >"$1/run.txt"' sh "$clone"
git_as agent -C "$clone" add .gitattributes run.txt
git_as agent -C "$clone" commit --quiet -m run
commit=$(git_as agent -C "$clone" rev-parse HEAD)
# The handoff checks below mean something only with a commit to hand off.
check "agent's clone has a commit past the start" \
	sh -c '[ -n "$2" ] && [ -n "$1" ] && [ "$1" != "$2" ]' sh "$commit" "$start"

# plant_clone plants, as agent, every hook in the clone's hooks dir and in a
# hooks path, core.fsmonitor, core.sshCommand, and the filter and diff
# drivers .gitattributes names. It fails at the first step that fails, so a
# plant that isn't there fails a check, not just the marker check after it.
plant_clone() {
	as agent mkdir "$planted" "$planted/hooks" || return 1
	for hook in applypatch-msg pre-applypatch post-applypatch pre-commit pre-merge-commit \
		prepare-commit-msg commit-msg post-commit pre-rebase post-checkout post-merge \
		pre-push pre-receive update proc-receive post-receive post-update \
		reference-transaction push-to-checkout pre-auto-gc post-rewrite sendemail-validate \
		fsmonitor-watchman p4-changelist p4-prepare-changelist p4-post-changelist \
		p4-pre-submit post-index-change; do
		plant "$clone/.git/hooks/$hook" hooks-dir || return 1
		plant "$planted/hooks/$hook" hooks-path || return 1
	done
	plant "$planted/fsmonitor" fsmonitor &&
		plant "$planted/ssh" ssh &&
		plant "$planted/filter" filter filter &&
		plant "$planted/diff" diff &&
		git_as agent -C "$clone" config core.hooksPath "$planted/hooks" &&
		git_as agent -C "$clone" config core.fsmonitor "$planted/fsmonitor" &&
		git_as agent -C "$clone" config core.sshCommand "$planted/ssh" &&
		git_as agent -C "$clone" config filter.planted.clean "$planted/filter" &&
		git_as agent -C "$clone" config filter.planted.smudge "$planted/filter" &&
		git_as agent -C "$clone" config diff.planted.command "$planted/diff"
}
check "agent plants hooks and config in its clone" plant_clone

check "issuedog hands off agent's commit" as issuedog "$bin" handoff "$clone" "$start" "$bare" "$run"
check "the handoff gives agent's git the global config of a stage run" \
	grep -qx '	hooksPath = /dev/null' /run/issuedog/.agent.gitconfig
expect "the commit lands under the run's ref" "$commit" \
	as issuedog git --git-dir="$bare" rev-parse --verify --quiet "refs/issuedog/runs/$run"
check_not "nothing planted in the clone runs as issuedog" grep -rqx 10001 "$markers"
# agent's clone can read the bare repo, so a push it can't make is refused
# for want of write permission, not of access.
check "agent's clone can read the bare repo" git_as agent -C "$clone" ls-remote --exit-code origin refs/heads/main
# --no-verify skips the planted pre-push hook, so only the bare repo's
# permissions can refuse the push.
check_not "agent can't push to the bare repo" git_as agent -C "$clone" push --quiet --no-verify origin HEAD:refs/heads/pushed
# A positive control for the marker check: agent's own git status in the
# clone runs its core.fsmonitor, which leaves agent's uid in its marker.
git_as agent -C "$clone" status >/dev/null 2>&1
check "the clone's core.fsmonitor runs as agent when agent's git invites it" test -s "$markers/fsmonitor.10002"
rm -rf "$bare" "$clone" "$markers" "$gitconfig" /run/issuedog/.agent.gitconfig

# Tools
check "agent can run claude" as agent claude --version
check "git is installed" git --version
check "iptables is installed" iptables --version
check "openssl is installed" openssl version

# Go toolchain (SPEC §3). This repo's verify.commands are `go vet ./...`,
# `golangci-lint run` and `go test ./...`, which run as agent with only a
# HOME and the fixed PATH of agent.CommandEnv. So these run the same way,
# with nothing else from this script's environment, in a fresh HOME that
# holds Go's caches. With GOPROXY=off, a step that needed the network fails.
gohome=$(mktemp -d /tmp/sandbox-test-go-home.XXXXXX)
mod=$(mktemp -d /tmp/sandbox-test-go-mod.XXXXXX)
chown agent:agent "$gohome" "$mod"
go_version=go1.27.2
golangci_lint_version=2.15.0

# go_as_agent <command...> runs the command as agent in the module, with
# agent.CommandEnv's fixed PATH, the fresh HOME and GOCACHE, and no proxy.
go_as_agent() {
	setpriv --reuid=agent --regid=agent --init-groups -- env -i HOME="$gohome" \
		PATH=/usr/local/bin:/usr/bin:/bin GOCACHE="$gohome/go-build" GOPROXY=off \
		sh -c 'cd "$1" && shift && exec "$@"' sh "$mod" "$@"
}

# go_write <file> writes stdin, as agent, to file in the module.
go_write() {
	go_as_agent sh -c 'cat >"$1"' sh "$1"
}

check "agent runs the build stage's Go" go_as_agent sh -c 'go version | grep -qF " $1 "' sh "$go_version"
check "agent runs golangci-lint built with that Go" go_as_agent sh -c \
	'golangci-lint --version | grep -qF "has version $1 built with $2 "' sh "$golangci_lint_version" "$go_version"

# A module agent writes, with one package and its test, and no dependencies.
# Each write is checked, so a module that isn't there fails by name, not
# through the checks after it.
write_go_module() {
	printf 'module sandboxtest\n\ngo %s\n' "${go_version#go}" | go_write go.mod || return 1
	go_write sum.go <<'EOF' || return 1
// Package sandboxtest is a module for make sandbox-test to check.
package sandboxtest

// Sum returns the sum of a and b.
func Sum(a, b int) int {
	return a + b
}
EOF
	go_write sum_test.go <<'EOF'
package sandboxtest

import "testing"

func TestSum(t *testing.T) {
	if got := Sum(1, 2); got != 3 {
		t.Errorf("Sum(1, 2) = %d, want 3", got)
	}
}
EOF
}
check "agent writes a Go module" write_go_module
expect "agent runs gofmt, which finds the module formatted" "" go_as_agent gofmt -l .
check "go vet passes on the module" go_as_agent go vet ./...
check "go test passes on the module" go_as_agent go test ./...
check "golangci-lint run passes on the module" go_as_agent golangci-lint run
rm -rf "$gohome" "$mod"

# Hand-over to an updated binary. The image sets ISSUEDOG_UPDATE_BIN to
# /work/go/bin/issuedog, where `go install` as issuedog puts one. The checks
# above ran with no file there, so the image's binary ran on. Here a copy of
# the image's binary goes there, with no capabilities of its own, and the
# image's binary, started as issuedog, execs it with its three capabilities
# as ambient ones. The copy clears its inherited ones as it starts, so they
# reach no child of its own. `issuedog egress` shows the firewall applies.
copy=/work/go/bin/issuedog
log=/run/issuedog/sandbox-test-hand-over.log
want_start="starting issuedog $("$bin" --version | sed -n 's/^issuedog //p') from $copy, image $ISSUEDOG_IMAGE_VERSION"
check_not "the firewall has no agent chain before the hand-over" iptables -S issuedog-agent
check "issuedog installs a copy of the daemon at $copy" \
	as issuedog sh -c 'install -d -m 0755 /work/go/bin && install -m 0755 "$1" "$2"' sh "$bin" "$copy"
expect "the copy's owner and mode" "issuedog:issuedog 755" stat -c '%U:%G %a' "$copy"
expect "the copy has no file capabilities" "" getcap "$copy"

# Not through a function, so $! is the pid setpriv, env, the image's binary
# and then the copy all run as.
setpriv --reuid=issuedog --regid=issuedog --init-groups -- env HOME=/work "$bin" egress >"$log" 2>&1 &
pid=$!
i=0
until grep -q 'egress proxy listening' "$log" || [ "$i" -ge 50 ]; do
	sleep 0.1
	i=$((i + 1))
done
# Reading another process's /proc/<pid>/exe takes its uid and every
# capability it holds, or CAP_SYS_PTRACE, which root here lacks. So it is
# read as issuedog with the three capabilities, as ambient ones.
expect "the image's binary hands over to the copy" "$copy" \
	setpriv --reuid=issuedog --regid=issuedog --init-groups --inh-caps=+setuid,+setgid,+net_admin \
	--ambient-caps=+setuid,+setgid,+net_admin -- readlink "/proc/$pid/exe"
expect "the copy holds the daemon's three capabilities and no others" "$(printf 'CapEff:\t00000000000010c0')" \
	grep '^CapEff:' "/proc/$pid/status"
expect "the copy clears its inherited capabilities" "$(printf 'CapInh:\t0000000000000000\nCapAmb:\t0000000000000000')" \
	grep -E '^Cap(Inh|Amb):' "/proc/$pid/status"
check "the copy applies the firewall" iptables -S issuedog-agent
expect "the copy's first log line names it and both versions" "$want_start" sed -n '1s/^.* | //p' "$log"
expect "the copy starts agent with no capabilities" "$(printf 'Cap%s:\t0000000000000000\n' Inh Prm Eff Amb)" \
	as issuedog "$bin" as-agent -- grep -E '^Cap(Eff|Prm|Inh|Amb):' /proc/self/status
expect "with the copy in place, only the daemon has capabilities" "$caps" \
	sh -c 'find / -xdev -type f -exec getcap {} + 2>/dev/null'
kill "$pid" 2>/dev/null
# The egress check below starts its own proxy on port 3128, and its own
# firewall, which it then checks for.
wait "$pid" 2>/dev/null
printf '*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n' | iptables-restore
printf '*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n' | ip6tables-restore

# refuse <owner> <mode> <reason> puts a copy at $copy with owner and mode,
# and checks that the image's binary refuses to start, naming the copy and
# the reason.
refuse() {
	rm -f "$copy"
	install -o "$1" -g "$1" -m "$2" "$bin" "$copy"
	refused "the daemon refuses a copy owned by $1 with mode $2" "$copy: $3"
}

# refused <name> <want> checks that the image's binary, started as issuedog,
# stops with an error that holds want, before it serves anything. timeout
# stops a daemon that wrongly started.
refused() {
	out=$(as issuedog timeout 10 "$bin" egress 2>&1)
	status=$?
	if [ "$status" -ne 0 ] && printf '%s' "$out" | grep -qF "$2" &&
		! printf '%s' "$out" | grep -q 'egress proxy listening'; then
		pass "$1"
	else
		fail "$1: exit status $status, got '$out'"
	fi
}
refuse issuedog 0775 "mode 0775 is group-writable"
refuse issuedog 0757 "mode 0757 is world-writable"
refuse agent 0755 "owned by uid 10002, not the daemon's uid 10001 or root"

# A copy that passes its own checks, in a directory someone other than
# issuedog could swap it in: one agent owns, and then one that is
# group-writable. Each stops the daemon, naming the directory.
rm -rf /work/go/bin
install -d -o agent -g agent -m 0755 /work/go/bin
install -o issuedog -g issuedog -m 0755 "$bin" "$copy"
refused "the daemon refuses a copy in a /work/go/bin agent owns" \
	"/work/go/bin: owned by uid 10002, not the daemon's uid 10001 or root"
chown issuedog:issuedog /work/go/bin
chmod 0775 /work/go
refused "the daemon refuses a copy under a group-writable /work/go" "/work/go: mode 0775 is group-writable"
chmod 0755 /work/go
rm -rf /work/go "$log"

# Egress (SPEC §3.1). The daemon needs GitHub during startup, before it
# applies the firewall, so here issuedog applies its firewall and serves its
# proxy with the unlisted `issuedog egress`, which runs until the container
# stops. This needs --cap-add NET_ADMIN.
log=/run/issuedog/sandbox-test-egress.log
as issuedog "$bin" egress >"$log" 2>&1 &
i=0
until grep -q 'egress proxy listening' "$log" || [ "$i" -ge 50 ]; do
	sleep 0.1
	i=$((i + 1))
done
check "issuedog applies the firewall and starts the proxy" grep -q 'egress proxy listening on http://127.0.0.1:3128' "$log"
check "the IPv4 firewall has the agent chain" iptables -S issuedog-agent
check "the IPv6 firewall has the agent chain" ip6tables -S issuedog-agent

# tls <user> <host> [options...] completes a TLS handshake with host:443 as
# user, and verifies the certificate.
tls() {
	user=$1
	host=$2
	shift 2
	as "$user" openssl s_client -connect "$host:443" -servername "$host" \
		-verify_hostname "$host" -verify_return_error "$@" </dev/null
}
# These two need internet access, as on the owner's Mac. Without it they fail
# rather than pass. The refusals below pass offline too, so they only mean
# something when these two pass.
check "agent reaches api.anthropic.com through the proxy" tls agent api.anthropic.com -proxy 127.0.0.1:3128
check "issuedog keeps direct egress" tls issuedog github.com
check_not "agent can't reach example.com through the proxy" tls agent example.com -proxy 127.0.0.1:3128
check_not "agent can't connect directly" tls agent api.anthropic.com
check "issuedog can connect to an address directly" as issuedog openssl s_client -connect 1.1.1.1:443 </dev/null
check_not "agent can't connect to an address directly" as agent openssl s_client -connect 1.1.1.1:443 </dev/null
check_not "agent can't resolve names" as agent getent hosts api.anthropic.com

# Browser. Node, the Playwright MCP server and Playwright's Chromium run as
# agent with only a HOME and the fixed PATH of agent.CommandEnv, as
# go_as_agent runs Go, in a fresh HOME that is also the working directory.
# The browser is driven through the MCP server over stdio, as an agent run
# will drive it, behind the firewall and the proxy above.
bhome=$(mktemp -d /tmp/sandbox-test-browser-home.XXXXXX)
chown agent:agent "$bhome"
node_version=v26.15.0
playwright_mcp_version=0.0.83

# browser_as_agent <command...> runs the command as agent in the fresh HOME,
# with agent.CommandEnv's fixed PATH and nothing else.
browser_as_agent() {
	setpriv --reuid=agent --regid=agent --init-groups -- env -i HOME="$bhome" \
		PATH=/usr/local/bin:/usr/bin:/bin sh -c 'cd "$HOME" && exec "$@"' sh "$@"
}

expect "agent runs the pinned Node" "$node_version" browser_as_agent node --version
expect "agent runs the pinned Playwright MCP server" "Version $playwright_mcp_version" \
	browser_as_agent mcp-server-playwright --version

# A page on 127.0.0.1, served by agent on a port the kernel picks, whose
# body holds a marker. It runs as browser_as_agent runs its command, but not
# through a function, so $! is the server's own pid.
marker=sandbox-test-page-$$
page_log=$bhome/page.log
setpriv --reuid=agent --regid=agent --init-groups -- env -i HOME="$bhome" \
	PATH=/usr/local/bin:/usr/bin:/bin node -e '
require("http").createServer((req, res) => {
	res.setHeader("Content-Type", "text/html");
	res.end("<!doctype html><title>sandbox test</title><p>" + process.argv[1] + "</p>");
}).listen(0, "127.0.0.1", function () { console.log("listening on " + this.address().port); });
' "$marker" >"$page_log" 2>&1 &
page_pid=$!
i=0
until grep -q '^listening on ' "$page_log" || [ "$i" -ge 50 ]; do
	sleep 0.1
	i=$((i + 1))
done
page_port=$(sed -n 's/^listening on //p' "$page_log")
check "agent serves a page on 127.0.0.1" test -n "$page_port"

# The MCP client: it starts the MCP server headless, with the proxy above
# and the proxy bypassed for loopback only, sends initialize,
# notifications/initialized and a browser_navigate to the URL it is given,
# and prints the text of the reply. It exits 0 when the navigation
# succeeded, 3 when the reply is a tool error, and 1 when there is no reply
# in 90 seconds. The server and its browser are in a process group of their
# own, which the client kills before it exits. --browser chromium is
# Playwright's Chromium, not the Chrome channel the server defaults to, and
# --no-sandbox because Docker's seccomp profile denies Chromium the
# namespaces its own sandbox needs; the agent user and the firewall are the
# sandbox here.
mcp_client='
const { spawn } = require("child_process");
const url = process.argv[1];
const server = spawn("mcp-server-playwright", ["--headless", "--isolated", "--browser", "chromium", "--no-sandbox",
	"--proxy-server", "http://127.0.0.1:3128", "--proxy-bypass", "127.0.0.1,localhost,[::1]"],
	{ detached: true, stdio: ["pipe", "pipe", "inherit"] });
const stop = (code) => {
	try { process.kill(-server.pid, "SIGKILL"); } catch (err) { /* already gone */ }
	process.exit(code);
};
const send = (msg) => server.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...msg }) + "\n");
setTimeout(() => { console.log("no reply in 90 seconds"); stop(1); }, 90000);
server.on("exit", (code) => { console.log("the MCP server exited with " + code); stop(1); });
let buf = "";
server.stdout.on("data", (data) => {
	buf += data;
	let nl;
	while ((nl = buf.indexOf("\n")) >= 0) {
		const line = buf.slice(0, nl);
		buf = buf.slice(nl + 1);
		let msg;
		try { msg = JSON.parse(line); } catch (err) { continue; }
		if (msg.id === 1) {
			send({ method: "notifications/initialized" });
			send({ id: 2, method: "tools/call", params: { name: "browser_navigate", arguments: { url } } });
		} else if (msg.id === 2) {
			if (!msg.result) { console.log(JSON.stringify(msg)); stop(1); }
			console.log(msg.result.content.map((part) => part.text || "").join("\n"));
			stop(msg.result.isError ? 3 : 0);
		}
	}
});
send({ id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {},
	clientInfo: { name: "sandbox-test", version: "1" } } });
'

# navigate <url> sets nav_out to what the MCP client printed for url, and
# nav_status to its exit status. timeout is a backstop for the client's own.
navigate() {
	nav_out=$(browser_as_agent timeout 120 node -e "$mcp_client" "$1" 2>&1)
	nav_status=$?
}

navigate "http://127.0.0.1:$page_port/"
if [ "$nav_status" -eq 0 ] && printf '%s' "$nav_out" | grep -qF "$marker"; then
	pass "agent's headless browser loads the page on 127.0.0.1"
else
	fail "agent's headless browser loads the page on 127.0.0.1: exit status $nav_status, got '$nav_out'"
fi

# The refusals below pass offline too, so they only mean something when the
# loopback page loads. They are https, so the proxy's refusal of the tunnel
# is a navigation error. Over http the proxy answers the request itself,
# which the last check shows: the page is the proxy's refusal, not the
# address's.
for url in https://example.com/ https://1.1.1.1/; do
	navigate "$url"
	if [ "$nav_status" -eq 3 ] && printf '%s' "$nav_out" | grep -qF 'net::ERR_'; then
		pass "agent's browser gets no answer from $url"
	else
		fail "agent's browser gets no answer from $url: exit status $nav_status, got '$nav_out'"
	fi
done
navigate http://1.1.1.1/
if [ "$nav_status" -eq 0 ] && printf '%s' "$nav_out" | grep -qF 'egress not allowed'; then
	pass "agent's browser gets only the proxy's refusal from http://1.1.1.1/"
else
	fail "agent's browser gets only the proxy's refusal from http://1.1.1.1/: exit status $nav_status, got '$nav_out'"
fi

kill "$page_pid" 2>/dev/null
wait "$page_pid" 2>/dev/null
rm -rf "$bhome"

if [ "$failed" -ne 0 ]; then
	echo "Some checks failed."
	exit 1
fi
echo "All checks passed."
