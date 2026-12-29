package hub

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

// ErrRevoked is what Mint and Info return for a worker token that has been
// revoked.
var ErrRevoked = errors.New("worker token revoked")

// Config identifies the App the broker mints for: github.Config's fields
// without an installation, which each registration names for itself.
type Config struct {
	AppID int64
	// Key is the App's PEM-encoded private key (see internal/appkey).
	Key []byte
	// BaseURL is the API root. Empty means https://api.github.com.
	BaseURL string
	// Transport carries the requests. Nil means http.DefaultTransport.
	Transport http.RoundTripper
}

// Broker hands a worker installation tokens for its registered repo alone,
// minted with the App's key, and revokes the last one it handed out when
// the worker token is revoked. It keeps that last token per worker token in
// memory only: a broker started afresh, as after a restart, holds none, and
// a revoke then leaves the token to expire as GitHub set it.
type Broker struct {
	store *Store
	app   *gogithub.Client // as the App itself, with its JWT
	cfg   Config

	// gate lets mints run together but not beside a revoke, so a mint
	// that looked the worker token up as live has recorded its token
	// before a revoke looks for it, and none starts until the revoke is
	// in the store.
	gate sync.RWMutex
	mu   sync.Mutex
	last map[string]string // the worker token's hash to the last installation token

	// slugMu guards slug alone, apart from mu, so a mint never waits on
	// GET /app. Info callers wait on each other here, which keeps the
	// read to one request.
	slugMu sync.Mutex
	slug   string // the App's, from GET /app on first use
}

// InstallationToken is a token Mint handed out and when GitHub expires it.
type InstallationToken struct {
	Token     string
	ExpiresAt time.Time
}

// Info is what a worker is told of the App and its registration.
type Info struct {
	AppID          int64 // Config.AppID
	AppSlug        string
	InstallationID int64
	Repo           string // owner/name
}

// NewBroker returns a broker for the App in cfg on store. It makes no
// requests.
func NewBroker(cfg Config, store *Store) (*Broker, error) {
	base := cfg.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	atr, err := ghinstallation.NewAppsTransport(base, cfg.AppID, cfg.Key)
	if err != nil {
		return nil, fmt.Errorf("github app %d: %w", cfg.AppID, err)
	}
	opts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(noRedirects), gogithub.WithTransport(atr)}
	if root := apiRoot(cfg.BaseURL); root != "" {
		atr.BaseURL = strings.TrimRight(root, "/")
		opts = append(opts, gogithub.WithURLs(&root, &root))
	}
	app, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("github app client: %w", err)
	}
	return &Broker{store: store, app: app, cfg: cfg, last: map[string]string{}}, nil
}

// noRedirects follows no redirect: the transports put a JWT or a token on
// every request, a redirected one too.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// apiRoot is the API root with one trailing slash, as go-github wants it,
// or "" for the default.
func apiRoot(baseURL string) string {
	if baseURL == "" {
		return ""
	}
	return strings.TrimRight(baseURL, "/") + "/"
}

// live looks a worker token up and refuses it unless it is live: the error
// wraps ErrNotFound for one the store never issued and is ErrRevoked for a
// revoked one.
func (b *Broker) live(ctx context.Context, workerToken string) (WorkerToken, error) {
	w, err := b.store.LookupWorkerToken(ctx, workerToken)
	if err != nil {
		return WorkerToken{}, err
	}
	if w.Revoked() {
		return WorkerToken{}, ErrRevoked
	}
	return w, nil
}

// Mint mints an installation token for a live worker token's registration,
// with its repo's name as the only repository, and keeps it as the last one
// handed out for that worker token.
func (b *Broker) Mint(ctx context.Context, workerToken string) (InstallationToken, error) {
	b.gate.RLock()
	defer b.gate.RUnlock()
	w, err := b.live(ctx, workerToken)
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint: %w", err)
	}
	_, name, _ := strings.Cut(w.Registration.Repo, "/")
	t, _, err := b.app.Apps.CreateInstallationToken(ctx, w.Registration.InstallationID,
		&gogithub.InstallationTokenOptions{Repositories: []string{name}})
	if err != nil {
		return InstallationToken{}, fmt.Errorf("mint for %s on installation %d: %w", w.Registration.Repo, w.Registration.InstallationID, err)
	}
	b.mu.Lock()
	b.last[hash(workerToken)] = t.GetToken()
	b.mu.Unlock()
	return InstallationToken{Token: t.GetToken(), ExpiresAt: t.GetExpiresAt().Time}, nil
}

// Info answers the App's ID and slug and a live worker token's installation
// and repo.
func (b *Broker) Info(ctx context.Context, workerToken string) (Info, error) {
	w, err := b.live(ctx, workerToken)
	if err != nil {
		return Info{}, fmt.Errorf("info: %w", err)
	}
	slug, err := b.appSlug(ctx)
	if err != nil {
		return Info{}, fmt.Errorf("info: %w", err)
	}
	return Info{AppID: b.cfg.AppID, AppSlug: slug, InstallationID: w.Registration.InstallationID, Repo: w.Registration.Repo}, nil
}

// appSlug is the App's slug, from GET /app with the JWT the first time it
// is read without error, and kept. A failed read keeps nothing, so the next
// call reads again.
func (b *Broker) appSlug(ctx context.Context) (string, error) {
	b.slugMu.Lock()
	defer b.slugMu.Unlock()
	if b.slug != "" {
		return b.slug, nil
	}
	app, _, err := b.app.Apps.Get(ctx, "")
	if err != nil {
		return "", fmt.Errorf("get the app: %w", err)
	}
	if app.GetSlug() == "" {
		return "", errors.New("get the app: no slug")
	}
	b.slug = app.GetSlug()
	return b.slug, nil
}

// AdminOn reports whether login has admin on repo, owner/name, which the
// App's installation installationID covers, as the daemon's authority check
// reads a login's role: it mints an installation token for the
// installation with the repo as the only repository, as Mint does for a
// worker, asks GET /repos/{owner}/{repo}/collaborators/{login}/permission
// with it, and revokes the token after. A login GitHub doesn't know as a
// collaborator of the repo has no admin.
func (b *Broker) AdminOn(ctx context.Context, installationID int64, repo, login string) (bool, error) {
	owner, name, _ := strings.Cut(repo, "/")
	t, _, err := b.app.Apps.CreateInstallationToken(ctx, installationID,
		&gogithub.InstallationTokenOptions{Repositories: []string{name}})
	if err != nil {
		return false, fmt.Errorf("admin of %s: mint on installation %d: %w", repo, installationID, err)
	}
	c, err := b.tokenClient(t.GetToken())
	if err != nil {
		return false, fmt.Errorf("admin of %s: %w", repo, err)
	}
	defer func() {
		if _, err := c.Apps.RevokeInstallationToken(context.WithoutCancel(ctx)); err != nil {
			logr.Warnf("hub: admin of %s: revoke the installation token of the check: %v", repo, err)
		}
	}()
	p, resp, err := c.Repositories.GetPermissionLevel(ctx, owner, name, login)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("admin of %s: permission of %s: %w", repo, login, err)
	}
	return p.GetPermission() == "admin", nil
}

// Revoke revokes a worker token in the store and, when the broker holds the
// last installation token it handed out for it, revokes that on GitHub with
// DELETE /installation/token. Holding none, it sends nothing. When the
// DELETE fails, the token is kept, so revoking again tries again. For a
// token the store never issued, the error wraps ErrNotFound.
func (b *Broker) Revoke(ctx context.Context, workerToken string) error {
	return b.revoke(ctx, hash(workerToken))
}

// RevokeIssued revokes the worker token with the store's ID id, as Revoke
// does, if the user issuerID issued it. For any other, the error wraps
// ErrNotFound.
func (b *Broker) RevokeIssued(ctx context.Context, id, issuerID int64) error {
	h, err := b.store.issuedHash(ctx, id, issuerID)
	if err != nil {
		return err
	}
	return b.revoke(ctx, h)
}

// revoke revokes a worker token by its hash, as Revoke does.
func (b *Broker) revoke(ctx context.Context, h string) error {
	b.gate.Lock()
	defer b.gate.Unlock()
	if err := b.store.revokeHash(ctx, h); err != nil {
		return err
	}
	b.mu.Lock()
	token, ok := b.last[h]
	b.mu.Unlock()
	if !ok {
		return nil
	}
	if err := b.revokeOnGitHub(ctx, token); err != nil {
		return fmt.Errorf("revoke worker token: %w", err)
	}
	b.mu.Lock()
	delete(b.last, h)
	b.mu.Unlock()
	return nil
}

// revokeOnGitHub sends DELETE /installation/token with the installation
// token itself as Authorization.
func (b *Broker) revokeOnGitHub(ctx context.Context, token string) error {
	c, err := b.tokenClient(token)
	if err != nil {
		return fmt.Errorf("github client for the revoke: %w", err)
	}
	if _, err := c.Apps.RevokeInstallationToken(ctx); err != nil {
		return fmt.Errorf("revoke the installation token: %w", err)
	}
	return nil
}

// tokenClient is a client of the API acting with an installation token.
func (b *Broker) tokenClient(token string) (*gogithub.Client, error) {
	base := b.cfg.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	opts := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(noRedirects), gogithub.WithTransport(tokenAuth{token: token, next: base})}
	if root := apiRoot(b.cfg.BaseURL); root != "" {
		opts = append(opts, gogithub.WithURLs(&root, &root))
	}
	c, err := gogithub.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("an installation token's github client: %w", err)
	}
	return c, nil
}

// tokenAuth sets an installation token as Authorization, in the form
// ghinstallation sends it.
type tokenAuth struct {
	token string
	next  http.RoundTripper
}

func (t tokenAuth) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "token "+t.token)
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", req.Method, req.URL.Path, err)
	}
	return resp, nil
}
