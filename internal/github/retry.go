package github

import (
	"context"
	"encoding/json"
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
// again: reads, GraphQL queries, and the minting of an installation token.
type retryUnavailable struct {
	next http.RoundTripper
}

func (t retryUnavailable) RoundTrip(req *http.Request) (*http.Response, error) {
	// Decided before the first try, which consumes the body a GraphQL
	// query is told from a mutation by.
	repeat := repeatable(req)
	resp, err := t.next.RoundTrip(req)
	if !repeat {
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
		again, rewindErr := rewound(req)
		if rewindErr != nil {
			return nil, rewindErr
		}
		resp, err = t.next.RoundTrip(again)
	}
	return resp, err
}

// repeatable reports whether req can be sent twice without doing anything
// twice. A request whose body can't be read again is never repeated.
func repeatable(req *http.Request) bool {
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPost:
		if strings.HasSuffix(req.URL.Path, "/graphql") {
			return graphQLQuery(req)
		}
		return strings.HasSuffix(req.URL.Path, "/access_tokens")
	}
	return false
}

// graphQLQuery reports whether req's body holds a GraphQL document that
// starts with a query: the keyword query, or { for the shorthand form. A
// mutation, a subscription, or a body that can't be read or decoded is not
// a query.
func graphQLQuery(req *http.Request) bool {
	if req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	var payload struct {
		Query string `json:"query"`
	}
	err = json.NewDecoder(body).Decode(&payload)
	if closeErr := body.Close(); err != nil || closeErr != nil {
		return false
	}
	doc := skipIgnored(payload.Query)
	if strings.HasPrefix(doc, "{") {
		return true
	}
	rest, ok := strings.CutPrefix(doc, "query")
	return ok && (rest == "" || !nameChar(rest[0]))
}

// skipIgnored drops what GraphQL ignores from the start of doc: white space,
// line ends, commas, a byte order mark, and # comments.
func skipIgnored(doc string) string {
	for {
		doc = strings.TrimLeft(doc, " \t\r\n,\ufeff")
		if !strings.HasPrefix(doc, "#") {
			return doc
		}
		end := strings.IndexAny(doc, "\r\n")
		if end < 0 {
			return ""
		}
		doc = doc[end:]
	}
}

func nameChar(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// rewound returns req to send again, with its body read anew from the
// start, since the try before consumed it.
func rewound(req *http.Request) (*http.Request, error) {
	if req.GetBody == nil {
		return req, nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	again := req.Clone(req.Context())
	again.Body = body
	return again, nil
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
