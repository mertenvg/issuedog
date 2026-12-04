// Package agent runs Claude stages as the agent uid.
package agent

import (
	"errors"
	"slices"
	"strings"
)

// The two Claude credentials the daemon accepts (SPEC §3.3).
const (
	OAuthTokenVar = "CLAUDE_CODE_OAUTH_TOKEN"
	APIKeyVar     = "ANTHROPIC_API_KEY"
)

// NonessentialTrafficVar, set to 1 in the agent's environment, turns off
// Claude Code's nonessential traffic: telemetry, error reports and update
// checks, which the egress proxy would deny (SPEC §3.3).
const NonessentialTrafficVar = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"

// agentPath is the agent's PATH. It's fixed rather than inherited, so
// nothing in the daemon's environment reaches the agent.
const agentPath = "/usr/local/bin:/usr/bin:/bin"

// Cred is the one Claude credential passed to the agent, as an environment
// variable name and value.
type Cred struct {
	Name  string
	Value string
}

// Credential picks the Claude credential from environ (os.Environ format).
// Exactly one of CLAUDE_CODE_OAUTH_TOKEN and ANTHROPIC_API_KEY must be set;
// a variable set to the empty string counts as unset.
func Credential(environ []string) (Cred, error) {
	oauth := lookup(environ, OAuthTokenVar)
	apiKey := lookup(environ, APIKeyVar)
	switch {
	case oauth != "" && apiKey != "":
		return Cred{}, errors.New("both " + OAuthTokenVar + " and " + APIKeyVar + " are set; set exactly one")
	case oauth != "":
		return Cred{Name: OAuthTokenVar, Value: oauth}, nil
	case apiKey != "":
		return Cred{Name: APIKeyVar, Value: apiKey}, nil
	default:
		return Cred{}, errors.New("no Claude credential: set " + OAuthTokenVar + " or " + APIKeyVar)
	}
}

// Env builds the agent's whole environment: the credential, the switch that
// turns off Claude Code's nonessential traffic, the egress proxy, HOME and a
// fixed PATH. Nothing else is inherited from the daemon.
func Env(cred Cred, proxyURL, home string) []string {
	return append([]string{cred.Name + "=" + cred.Value, NonessentialTrafficVar + "=1"}, CommandEnv(proxyURL, home)...)
}

// CommandEnv builds the whole environment of a repo command, such as one of
// verify.commands: the egress proxy, HOME and a fixed PATH, with no Claude
// or GitHub credential (SPEC §3.1). Nothing else is inherited from the daemon.
func CommandEnv(proxyURL, home string) []string {
	return []string{
		"HTTPS_PROXY=" + proxyURL,
		"HTTP_PROXY=" + proxyURL,
		"HOME=" + home,
		"PATH=" + agentPath,
	}
}

// WithHome is env with home as its only HOME, such as a verifier run's fresh
// one (SPEC §3.3). env itself is left as it is.
func WithHome(env []string, home string) []string {
	kept := slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "HOME=") })
	return append(kept, "HOME="+home)
}

// lookup returns the value of the last entry for name in environ, as os/exec
// does when Cmd.Env repeats a name.
func lookup(environ []string, name string) string {
	value := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			value = v
		}
	}
	return value
}
