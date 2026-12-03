package github

import (
	"os"
	"testing"
)

// TestMain clears the proxy variables before any test runs, as Go reads them
// once per process. The tests reach their fake servers directly. A repo
// command runs behind the egress proxy, and Go skips a proxy only for
// localhost in lower case, so a redirect to LOCALHOST would go to the proxy.
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
