package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/mertenvg/issuedog/internal/github"
)

// ErrUnauthorized is wrapped by the error for a 401 from the hub: it
// refused the worker token, as one that has been revoked.
var ErrUnauthorized = errors.New("the hub refused the worker token")

// Source is the worker's side of the hub: a github.TokenSource that asks
// the hub's worker endpoints, with a worker token, for installation tokens
// and for the App and the worker token's installation and repo, in place
// of the App's key.
type Source struct {
	url         string // the hub's, without a trailing slash
	workerToken string
	client      *http.Client

	// mu holds one info read at a time, so callers that ask together share
	// the first one's answer.
	mu   sync.Mutex
	read *InfoReply // from InfoPath, nil until it was read without error
}

var _ github.TokenSource = (*Source)(nil)

// NewSource returns a source that asks the hub at hubURL with workerToken,
// over transport. Nil means http.DefaultTransport. It makes no requests.
func NewSource(hubURL, workerToken string, transport http.RoundTripper) *Source {
	if transport == nil {
		transport = http.DefaultTransport
	}
	// It follows no redirect: the worker token goes on every request, a
	// redirected one too.
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Source{url: strings.TrimRight(hubURL, "/"), workerToken: workerToken, client: client}
}

// Token asks the token endpoint for a new installation token on every call
// and keeps none: the client built on the source keeps it, and asks again
// shortly before it expires.
func (s *Source) Token(ctx context.Context) (github.InstallationToken, error) {
	var r TokenReply
	if err := s.do(ctx, http.MethodPost, TokenPath, &r); err != nil {
		return github.InstallationToken{}, err
	}
	if r.Token == "" {
		return github.InstallationToken{}, fmt.Errorf("hub POST %s: no token in the answer", TokenPath)
	}
	return github.InstallationToken{Value: r.Token, ExpiresAt: r.ExpiresAt}, nil
}

// App returns the App's ID and slug from the info endpoint (info).
func (s *Source) App(ctx context.Context) (github.AppInfo, error) {
	info, err := s.info(ctx)
	if err != nil {
		return github.AppInfo{}, err
	}
	return github.AppInfo{ID: info.AppID, Slug: info.AppSlug}, nil
}

// InstallationID returns the worker token's installation from the info
// endpoint (info).
func (s *Source) InstallationID(ctx context.Context) (int64, error) {
	info, err := s.info(ctx)
	if err != nil {
		return 0, err
	}
	return info.InstallationID, nil
}

// Repo returns the worker token's repo, owner/name, from the info endpoint
// (info).
func (s *Source) Repo(ctx context.Context) (string, error) {
	info, err := s.info(ctx)
	if err != nil {
		return "", err
	}
	return info.Repo, nil
}

// info returns the info endpoint's answer, read the first time it is asked
// for and kept once read without error. A failed read keeps nothing, so the
// next ask reads again.
func (s *Source) info(ctx context.Context) (InfoReply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.read != nil {
		return *s.read, nil
	}
	var r InfoReply
	if err := s.do(ctx, http.MethodGet, InfoPath, &r); err != nil {
		return InfoReply{}, err
	}
	s.read = &r
	return r, nil
}

// maxBody is as much of an answer as the source reads.
const maxBody = 1 << 20

// do sends method to path with the worker token as a bearer token and
// decodes a 2xx answer into v. A 401 is an error wrapping ErrUnauthorized;
// it and any other failing status name the status and the hub's body.
func (s *Source) do(ctx context.Context, method, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, nil)
	if err != nil {
		return fmt.Errorf("hub %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+s.workerToken)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("hub %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("hub %s %s: read the answer: %w", method, path, err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("hub %s %s: %w: %s: %q", method, path, ErrUnauthorized, resp.Status, bytes.TrimSpace(body))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("hub %s %s: %s: %q", method, path, resp.Status, bytes.TrimSpace(body))
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("hub %s %s: decode the answer: %w", method, path, err)
	}
	return nil
}
