package github

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mertenvg/logr/v2"
)

// RetryWaits are the pauses before each new try of a request GitHub
// couldn't serve. Tests shorten them.
var RetryWaits = []time.Duration{time.Second, 3 * time.Second, 8 * time.Second}

// retryUnavailable is a RoundTripper that tries a request again when GitHub
// answers 502, 503 or 504: its own way of saying "not now", which a minute
// later is usually over. Only requests that are safe to repeat are tried
// again: reads, and the minting of an installation token.
type retryUnavailable struct {
	next http.RoundTripper
}

func (t retryUnavailable) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if !repeatable(req) {
		return resp, err
	}
	for _, wait := range RetryWaits {
		if err != nil || !unavailable(resp.StatusCode) {
			return resp, err
		}
		logr.Infof("github: %s %s answered %d; trying again in %s", req.Method, req.URL.Path, resp.StatusCode, wait)
		// The body is read to its end and closed, so the connection can
		// be used again.
		_, copyErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		if closeErr := resp.Body.Close(); copyErr != nil || closeErr != nil {
			logr.Debugf("github: dropping the %d answer's body: %v %v", resp.StatusCode, copyErr, closeErr)
		}
		if err := sleep(req.Context(), wait); err != nil {
			return nil, err
		}
		resp, err = t.next.RoundTrip(req)
	}
	return resp, err
}

// repeatable reports whether req can be sent twice without doing anything
// twice.
func repeatable(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPost:
		return strings.HasSuffix(req.URL.Path, "/access_tokens")
	}
	return false
}

func unavailable(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
