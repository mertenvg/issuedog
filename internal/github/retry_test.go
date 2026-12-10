package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
