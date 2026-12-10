package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/is"
)

func TestRetryUnavailable(t *testing.T) {
	old := RetryWaits
	t.Cleanup(func() { RetryWaits = old })
	RetryWaits = []time.Duration{time.Millisecond, time.Millisecond}

	var calls, failing int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls <= failing {
			http.Error(w, "No server is currently available", http.StatusServiceUnavailable)
			return
		}
		_, err := io.WriteString(w, "ok")
		is.NoErr(t, err)
	}))
	defer srv.Close()
	client := &http.Client{Transport: retryUnavailable{next: http.DefaultTransport}}
	do := func(ctx context.Context, method, path string, fails int) (int, int) {
		t.Helper()
		calls, failing = 0, fails
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
		is.NoErr(t, err)
		resp, err := client.Do(req)
		is.NoErr(t, err)
		is.NoErr(t, resp.Body.Close())
		return resp.StatusCode, calls
	}
	ctx := context.Background()

	status, n := do(ctx, "GET", "/repos/o/r", 2)
	is.Equal(t, 200, status, "a read is tried again until it is served")
	is.Equal(t, 3, n)

	status, n = do(ctx, "GET", "/repos/o/r", 9)
	is.Equal(t, 503, status, "and given up on after the last wait")
	is.Equal(t, 3, n)

	status, n = do(ctx, "POST", "/repos/o/r/issues", 9)
	is.Equal(t, 503, status)
	is.Equal(t, 1, n, "a write is never sent twice")

	status, n = do(ctx, "POST", "/app/installations/7/access_tokens", 1)
	is.Equal(t, 200, status, "minting a token is safe to repeat")
	is.Equal(t, 2, n)

	// A cancelled context ends the wait.
	RetryWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	calls, failing = 0, 9
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/x", nil)
	is.NoErr(t, err)
	_, err = client.Do(req) //nolint:bodyclose // there is no response
	is.ErrIs(t, err, context.DeadlineExceeded)
}

func TestRetryGraphQL(t *testing.T) {
	old := RetryWaits
	t.Cleanup(func() { RetryWaits = old })
	RetryWaits = []time.Duration{time.Millisecond, time.Millisecond}

	var bodies []string
	var failing int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		is.NoErr(t, err)
		bodies = append(bodies, string(b))
		if len(bodies) <= failing {
			http.Error(w, "We couldn't respond to your request in time", http.StatusGatewayTimeout)
			return
		}
		_, err = io.WriteString(w, `{"data":{}}`)
		is.NoErr(t, err)
	}))
	defer srv.Close()
	client := &http.Client{Transport: retryUnavailable{next: http.DefaultTransport}}
	do := func(doc string, fails int) int {
		t.Helper()
		bodies, failing = nil, fails
		body, err := json.Marshal(map[string]any{"query": doc, "variables": map[string]any{"id": "I_1"}})
		is.NoErr(t, err)
		req, err := http.NewRequestWithContext(context.Background(), "POST", srv.URL+"/graphql", bytes.NewBuffer(body))
		is.NoErr(t, err)
		resp, err := client.Do(req)
		is.NoErr(t, err)
		is.NoErr(t, resp.Body.Close())
		return resp.StatusCode
	}

	status := do("query($id: ID!) { node(id: $id) { id } }", 1)
	is.Equal(t, 200, status, "a query is tried again until it is served")
	is.Equal(t, 2, len(bodies))
	is.Equal(t, bodies[0], bodies[1], "with the same body")
	is.Contains(t, bodies[1], "node(id: $id)")

	status = do("mutation($id: ID!) { pinIssue(input: {issueId: $id}) { issue { id } } }", 1)
	is.Equal(t, 504, status, "a mutation is never sent twice")
	is.Equal(t, 1, len(bodies))
}

func TestGraphQLQuery(t *testing.T) {
	for doc, want := range map[string]bool{
		"query($id: ID!) { node(id: $id) { id } }": true,
		"query Pinned { viewer { login } }":        true,
		"{ viewer { login } }":                     true,
		"\n\t , query { viewer { login } }":        true,
		"# a comment\n# another\r\nquery { x }":    true,
		"\ufeffquery { x }":                        true,
		"mutation($id: ID!) { pinIssue { id } }":   false,
		"subscription { x }":                       false,
		"# query { x }\nmutation { x }":            false,
		"queryish { x }":                           false,
		"fragment F on Issue { id }":               false,
		"":                                         false,
	} {
		body, err := json.Marshal(map[string]string{"query": doc})
		is.NoErr(t, err)
		req, err := http.NewRequest("POST", "https://api.github.com/graphql", bytes.NewBuffer(body))
		is.NoErr(t, err)
		is.Equal(t, want, repeatable(req), doc)
	}

	req, err := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader("not json"))
	is.NoErr(t, err)
	is.Equal(t, false, repeatable(req), "a body that can't be decoded is not repeated")

	req, err = http.NewRequest("POST", "https://api.github.com/graphql", io.NopCloser(strings.NewReader(`{"query":"query { x }"}`)))
	is.NoErr(t, err)
	is.Equal(t, false, repeatable(req), "nor one that can't be read again")
}
