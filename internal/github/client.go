// Package github talks to the GitHub API as the issuedog GitHub App.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"
)

// Config identifies the App installation to act as.
type Config struct {
	AppID          int64
	InstallationID int64
	// Key is the App's PEM-encoded private key (see internal/appkey).
	Key []byte
	// BaseURL is the API root. Empty means https://api.github.com.
	BaseURL string
	// Transport carries the requests. Nil means http.DefaultTransport.
	Transport http.RoundTripper
}

// Client is a go-github client authenticated as an App installation. It
// takes its installation tokens from a TokenSource: New's mints one with
// the App's key on first use and a new one shortly before the cached token
// expires, and NewFromSource's asks another source as often. Its GETs are
// conditional (see etagCache).
type Client struct {
	*gogithub.Client
	// Meter counts GitHub's answers to the installation's requests, 304s
	// apart, by resource, with each resource's newest rate limit. The
	// daemon logs what it counted after each pass (SPEC §8.1, Polling
	// cost). The App's own requests, such as GET /app, aren't counted,
	// nor is the minting of a token.
	Meter *Meter
	src   TokenSource
	app   *gogithub.Client // as the App itself, with its key; nil without it (NewFromSource)
	clock *githubClock
	appID int64  // Config.AppID, ISSUEDOG_APP_ID's, or the source's (AppID)
	slug  string // the source's, read once by NewFromSource; "" asks src (AppSlug)
	cfg   Config // New's, for ForInstallation
}

// githubClock is a RoundTripper that keeps GitHub's clock: the Date of the
// latest response that has one, and the local time it came.
type githubClock struct {
	next        http.RoundTripper
	mu          sync.Mutex
	date, local time.Time
}

func (g *githubClock) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := g.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", req.Method, req.URL.Path, err)
	}
	if date, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
		g.mu.Lock()
		g.date, g.local = date, time.Now()
		g.mu.Unlock()
	}
	return resp, nil
}

// Now is GitHub's clock now: the Date of the latest response, moved on by
// the local time since, or the local clock before any response had one.
func (c *Client) Now() time.Time {
	c.clock.mu.Lock()
	defer c.clock.mu.Unlock()
	if c.clock.date.IsZero() {
		return time.Now()
	}
	return c.clock.date.Add(time.Since(c.clock.local))
}

// New returns a client for the installation in cfg. It makes no requests.
func New(cfg Config) (*Client, error) {
	base := cfg.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	// Below everything else, so the App's own calls, the minting of
	// tokens and every read get the same second chances.
	base = retryUnavailable{next: base}
	atr, err := ghinstallation.NewAppsTransport(base, cfg.AppID, cfg.Key)
	if err != nil {
		return nil, fmt.Errorf("github app %d installation %d: %w", cfg.AppID, cfg.InstallationID, err)
	}
	itr := ghinstallation.NewFromAppsTransport(atr, cfg.InstallationID)
	// The transports add the token or JWT to every request, a redirected
	// one too, so no client follows a redirect to another host. Minting a
	// token follows none.
	guarded := &http.Client{CheckRedirect: sameHost}
	// The ETag cache wraps the auth transport, so each installation has its own.
	// The meter sits between them, below the cache: it sees each request the
	// cache made conditional, and GitHub's own answer to it, a 304 still a
	// 304 before the cache turns it into the 200 it held, so a 304 is
	// counted apart from an answer that costs a request. Above the cache it
	// would see only 200s. It sits above the auth transport, so a token
	// mint, made below it, isn't counted as one of the installation's
	// requests.
	meter := &Meter{}
	clock := &githubClock{next: newETagCache(meterTransport{next: closeMintErrors{itr}, m: meter})}
	opts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(guarded), gogithub.WithTransport(clock)}
	appOpts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(guarded), gogithub.WithTransport(atr)}
	if cfg.BaseURL != "" {
		root := strings.TrimRight(cfg.BaseURL, "/")
		atr.BaseURL, itr.BaseURL = root, root
		base := root + "/"
		opts = append(opts, gogithub.WithURLs(&base, &base))
		appOpts = append(appOpts, gogithub.WithURLs(&base, &base))
	}
	client, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	app, err := gogithub.NewClient(appOpts...)
	if err != nil {
		return nil, fmt.Errorf("github app client: %w", err)
	}
	return &Client{Client: client, Meter: meter, src: keySource{installation: itr, app: app}, app: app, clock: clock, appID: cfg.AppID, cfg: cfg}, nil
}

// NewFromSource returns a client that acts with src's installation tokens,
// as New's acts with the ones the App's key mints, on the API root and the
// transport in cfg; it ignores cfg's other fields. It asks src for the App
// once, so AppSlug and AppID answer without a request, and makes no other
// request. Without the key, the calls only the App itself may make,
// RepositoryInstallation, ForInstallation and Installations, return an
// error wrapping ErrAppKeyNeeded and send nothing.
func NewFromSource(ctx context.Context, src TokenSource, cfg Config) (*Client, error) {
	info, err := src.App(ctx)
	if err != nil {
		return nil, fmt.Errorf("github app from the token source: %w", err)
	}
	if info.Slug == "" || info.ID == 0 {
		return nil, fmt.Errorf("github app from the token source: ID %d and slug %q, want both", info.ID, info.Slug)
	}
	base := cfg.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	// As in New: the retries below everything, the source's token where
	// the installation transport sits, and the meter, the ETag cache and
	// the clock above it.
	stp := &sourceTransport{src: src, next: retryUnavailable{next: base}}
	meter := &Meter{}
	clock := &githubClock{next: newETagCache(meterTransport{next: stp, m: meter})}
	opts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(&http.Client{CheckRedirect: sameHost}), gogithub.WithTransport(clock)}
	if cfg.BaseURL != "" {
		root := strings.TrimRight(cfg.BaseURL, "/") + "/"
		opts = append(opts, gogithub.WithURLs(&root, &root))
	}
	client, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	return &Client{Client: client, Meter: meter, src: stp, clock: clock, appID: info.ID, slug: info.Slug}, nil
}

// ForInstallation returns a client for another installation of the same
// App, as for a repo the daemon reaches beside its own: it shares the key,
// the API root and the transport New was given, and mints its own token on
// first use. It makes no requests. A client without the key can't, and
// returns an error wrapping ErrAppKeyNeeded.
func (c *Client) ForInstallation(id int64) (*Client, error) {
	if c.app == nil {
		return nil, fmt.Errorf("a client for installation %d: %w", id, ErrAppKeyNeeded)
	}
	cfg := c.cfg
	cfg.InstallationID = id
	return New(cfg)
}

// ErrCrossHostRedirect is wrapped by the error for a redirect to another
// host, which no client follows.
var ErrCrossHostRedirect = errors.New("a redirect to another host")

// sameHost is a CheckRedirect that refuses a redirect to another host or
// scheme, and stops after 10, as the default does.
func sameHost(req *http.Request, via []*http.Request) error {
	if from := via[0].URL; !strings.EqualFold(req.URL.Host, from.Host) || req.URL.Scheme != from.Scheme {
		return fmt.Errorf("%w: from %s to %s", ErrCrossHostRedirect, from.Host, req.URL.Host)
	}
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	return nil
}

// AppSlug returns the App's slug: with the key, from GET /app, which only
// the App itself, not an installation, may call; on a token source, the
// one NewFromSource read from it, with no request. Its comments are by
// "<slug>[bot]".
func (c *Client) AppSlug(ctx context.Context) (string, error) {
	if c.slug != "" {
		return c.slug, nil
	}
	info, err := c.src.App(ctx)
	if err != nil {
		return "", err // keySource's says "github app: " already
	}
	return info.Slug, nil
}

// RepositoryInstallation returns the ID of the App's installation on
// owner/repo, from GET /repos/{owner}/{repo}/installation, which only the
// App itself may call, or 0 with no error when GitHub answers 404: the App
// isn't installed there, or the repo doesn't exist. A client without the
// key can't ask, and returns an error wrapping ErrAppKeyNeeded.
func (c *Client) RepositoryInstallation(ctx context.Context, owner, repo string) (int64, error) {
	if c.app == nil {
		return 0, fmt.Errorf("the installation on %s/%s: %w", owner, repo, ErrAppKeyNeeded)
	}
	inst, resp, err := c.app.Apps.GetRepositoryInstallation(ctx, owner, repo)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("the installation on %s/%s: %w", owner, repo, err)
	}
	if inst.GetID() == 0 {
		return 0, fmt.Errorf("the installation on %s/%s: GitHub gave no ID", owner, repo)
	}
	return inst.GetID(), nil
}

// Token returns a current installation token from the source, which mints
// one with the key if needed. git uses it to fetch the repo.
func (c *Client) Token(ctx context.Context) (string, error) {
	tok, err := c.src.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("github installation token: %w", err)
	}
	return tok.Value, nil
}

// closeMintErrors closes the response a failed token mint leaves open.
// ghinstallation returns it inside an *ghinstallation.HTTPError without
// closing its body, which would leak a connection per failure.
type closeMintErrors struct {
	next http.RoundTripper
}

func (t closeMintErrors) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		closeMintResponse(err)
		return nil, fmt.Errorf("github installation transport: %w", err)
	}
	return resp, nil
}

// closeMintResponse closes the body held by a ghinstallation.HTTPError.
func closeMintResponse(err error) {
	var herr *ghinstallation.HTTPError
	if errors.As(err, &herr) && herr.Response != nil && herr.Response.Body != nil {
		if cerr := herr.Response.Body.Close(); cerr != nil {
			logr.Warnf("closing the body of a failed installation token mint: %v", cerr)
		}
	}
}
