package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gogithub "github.com/google/go-github/v92/github"
)

// TokenSource is what a Client acts with: a current installation token,
// and the App it's an installation of. The App's key is one source
// (keySource, New's); a client can be built on another (NewFromSource).
type TokenSource interface {
	// Token returns a current installation token, with when it expires.
	Token(ctx context.Context) (InstallationToken, error)
	// App returns the App's ID and slug.
	App(ctx context.Context) (AppInfo, error)
}

// InstallationToken is an installation token and when it expires.
type InstallationToken struct {
	Value     string
	ExpiresAt time.Time
}

// AppInfo is the App's ID and slug. Its comments are by "<slug>[bot]", and
// its check runs carry its ID.
type AppInfo struct {
	ID   int64
	Slug string
}

// ErrAppKeyNeeded is wrapped by the error for a call only the App itself may
// make, with its JWT, on a client built on a token source without the key
// (NewFromSource). It sends nothing.
var ErrAppKeyNeeded = errors.New("the App's key is needed, and this client was built on a token source without it")

// keySource is the TokenSource the App's key gives: installation tokens
// ghinstallation mints with the App's JWT, and GET /app, as the App.
type keySource struct {
	installation *ghinstallation.Transport
	app          *gogithub.Client // as the App itself, for GET /app
}

// Token returns ghinstallation's current token, minting one if needed, and
// the expiry ghinstallation keeps for it.
func (s keySource) Token(ctx context.Context) (InstallationToken, error) {
	tok, err := s.installation.Token(ctx)
	if err != nil {
		closeMintResponse(err)
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}
	expires, _, err := s.installation.Expiry()
	if err != nil {
		return InstallationToken{}, fmt.Errorf("its expiry: %w", err)
	}
	return InstallationToken{Value: tok, ExpiresAt: expires}, nil
}

// App reads GET /app, which only the App itself, not an installation, may
// call.
func (s keySource) App(ctx context.Context) (AppInfo, error) {
	app, _, err := s.app.Apps.Get(ctx, "")
	if err != nil {
		return AppInfo{}, fmt.Errorf("github app: %w", err)
	}
	if app.GetSlug() == "" {
		return AppInfo{}, errors.New("github app: GET /app gave no slug")
	}
	return AppInfo{ID: app.GetID(), Slug: app.GetSlug()}, nil
}

// tokenRefresh is how long before its expiry a token is replaced, as
// ghinstallation replaces its own.
const tokenRefresh = time.Minute

// sourceTransport is a RoundTripper that sets Authorization to a token from
// src on every request, as ghinstallation's transport sets its own. It
// keeps the last token, and asks src for a new one when it has none or the
// one it has expires within tokenRefresh. As a TokenSource, it gives that
// token, and src's App.
type sourceTransport struct {
	src  TokenSource
	next http.RoundTripper

	mu  sync.Mutex
	tok InstallationToken
}

// Token returns the kept token, or a new one from the source if it has none
// or the kept one expires within tokenRefresh.
func (t *sourceTransport) Token(ctx context.Context) (InstallationToken, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok.Value == "" || time.Until(t.tok.ExpiresAt) < tokenRefresh {
		tok, err := t.src.Token(ctx)
		if err != nil {
			return InstallationToken{}, fmt.Errorf("from the token source: %w", err)
		}
		t.tok = tok
	}
	return t.tok, nil
}

// App returns the source's App.
func (t *sourceTransport) App(ctx context.Context) (AppInfo, error) {
	info, err := t.src.App(ctx)
	if err != nil {
		return AppInfo{}, fmt.Errorf("from the token source: %w", err)
	}
	return info, nil
}

func (t *sourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tok, err := t.Token(req.Context())
	if err != nil {
		// A RoundTripper closes the body, even when it fails.
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("github installation token: %w", err)
	}
	creq := req.Clone(req.Context())
	creq.Header.Set("Authorization", "token "+tok.Value)
	resp, err := t.next.RoundTrip(creq)
	if err != nil {
		return nil, fmt.Errorf("github installation transport: %w", err)
	}
	return resp, nil
}
