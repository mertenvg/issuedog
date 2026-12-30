// Command issuedog-hub is the hub: it holds the GitHub App's key for the
// daemons it serves, signs repo admins in with GitHub, registers their repos,
// issues each a worker token, and mints installation tokens for the workers
// (docs/hub.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/mertenvg/logr/v2"
	"golang.org/x/crypto/acme/autocert"

	"github.com/mertenvg/issuedog/internal/appkey"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/hub"
)

// version is set at build time with -ldflags "-X main.version=...". When it
// is empty, binaryVersion falls back on the version Go recorded.
var version string

// binaryVersion is the binary's own version: built, the -X main.version
// value, when there is one; otherwise the module version Go recorded when it
// built the binary from the module cache, as go install pkg@ref does;
// otherwise "dev". A plain go build in a git checkout is stamped with
// vcs.* settings too, which a module cache build lacks. It is the daemon's
// rule (cmd/issuedog).
func binaryVersion(built string, info *debug.BuildInfo, ok bool) string {
	if built != "" {
		return built
	}
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return "dev"
		}
	}
	return info.Main.Version
}

func main() {
	stop := setupLogging(os.Stdout, os.Stderr)
	code := run(os.Args[1:], os.Environ(), os.Stdin, os.Stdout)
	logr.Wait()
	stop()
	os.Exit(code)
}

// setupLogging sends every log message to stdout, and errors and panics to
// stderr as well. The returned func removes both writers.
func setupLogging(stdout, stderr io.Writer) (stop func()) {
	stopOut := logr.AddWriter(stdout, logr.WithFilter(logr.All))
	stopErr := logr.AddWriter(stderr, logr.WithFilter(logr.Critical))
	return func() {
		stopErr()
		stopOut()
	}
}

const usage = `usage:
  issuedog-hub [-version]             serve the hub, with the settings in the environment (docs/hub.md)
  issuedog-hub key import [-path file] < app-key.pem
                                      the file defaults to ` + appkey.DefaultName + ` in the state directory`

// How signals stop the hub, how long a stop waits for the requests in
// flight, and the port of the listener for Let's Encrypt's HTTP-01
// challenge, with TLS on. Tests replace them.
var (
	notifyContext = signal.NotifyContext
	shutdownGrace = 10 * time.Second
	challengePort = "80"
)

// run is the whole program. It writes through logr, which main's
// setupLogging sends to stdout and stderr, except for the version and help
// text, which are the program's own output and go to stdout as plain text.
func run(args, environ []string, stdin io.Reader, stdout io.Writer) int {
	fs := flag.NewFlagSet("issuedog-hub", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // usage goes through logr
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return printOut(stdout, usage+"\n")
	} else if err != nil {
		logr.Errorf("issuedog-hub: %v\n%s", err, usage)
		return 2
	}
	if *showVersion {
		info, ok := debug.ReadBuildInfo()
		return printOut(stdout, "issuedog-hub "+binaryVersion(version, info, ok)+"\n")
	}
	state, err := stateDir(envMap(environ))
	if err != nil {
		logr.Errorf("reading the settings: %v", err)
		return 1
	}
	if fs.NArg() > 0 {
		return command(fs.Args(), state, stdin, stdout)
	}
	set, err := readSettings(environ)
	if err != nil {
		logr.Errorf("reading the settings: %v", err)
		return 1
	}
	info, ok := debug.ReadBuildInfo()
	logr.Infof("issuedog-hub %s starting for App %d at %s", binaryVersion(version, info, ok), set.appID, set.url)
	ctx, stop := notifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, set); err != nil {
		logr.Errorf("serving the hub: %v", err)
		return 1
	}
	logr.Info("stopped on a signal")
	return 0
}

// serve loads the App's key, opens the store, and serves the sign-in pages
// and the worker endpoints on set.listen until ctx ends, then lets the
// requests in flight finish for up to shutdownGrace and closes the store.
// With TLS on, it serves them over HTTPS, and answers Let's Encrypt's
// challenge on challengePort too (serveTLS).
func serve(ctx context.Context, set settings) (err error) {
	key, err := appkey.Load(set.keyPath)
	if err != nil {
		return fmt.Errorf("loading the App key: %w", err)
	}
	logr.Infof("loaded the App key from %s", set.keyPath)
	store, err := hub.Open(ctx, set.store)
	if err != nil {
		return fmt.Errorf("opening the store: %w", err)
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("closing the store %s: %w", set.store, cerr))
		}
	}()
	logr.Infof("opened the store at %s", set.store)
	broker, err := hub.NewBroker(hub.Config{AppID: set.appID, Key: key}, store)
	if err != nil {
		return fmt.Errorf("starting the broker: %w", err)
	}
	// The App itself, for the installation lookup of a repo being
	// registered: it never acts as an installation, so it names none.
	app, err := github.New(github.Config{AppID: set.appID, Key: key})
	if err != nil {
		return fmt.Errorf("creating the App's GitHub client: %w", err)
	}
	web, err := hub.NewWeb(hub.WebConfig{ClientID: set.clientID, ClientSecret: set.clientSecret, URL: set.url, App: app}, broker)
	if err != nil {
		return fmt.Errorf("starting the pages: %w", err)
	}
	mux := http.NewServeMux()
	workers := broker.Handler()
	mux.Handle(hub.TokenPath, workers)
	mux.Handle(hub.InfoPath, workers)
	mux.Handle("/", web.Handler())
	if set.tls {
		return serveTLS(ctx, set, mux)
	}

	l, err := net.Listen("tcp", set.listen)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", set.listen, err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	logr.Infof("hub listening on http://%s, with the callback URL %s", l.Addr(), set.url+hub.CallbackPath)
	select {
	case err := <-served:
		return fmt.Errorf("serving on %s: %w", l.Addr(), err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("stopping the server: %w", err)
	}
	return nil
}

// serveTLS serves handler over HTTPS on set.listen, with a certificate
// autocert gets from Let's Encrypt for the host of set.url, and renews,
// keeping it in set.certCache; a handshake for any other name fails. The
// host's trailing dot, if any, is trimmed for autocert, which never sees
// one in a handshake's server name; set.url itself keeps it. A
// second listener, on challengePort of the same host, answers the HTTP-01
// challenge and redirects every other request to set.url. When ctx ends,
// or either stops serving, both stop under one shutdownGrace.
func serveTLS(ctx context.Context, set settings, handler http.Handler) (err error) {
	u, err := url.Parse(set.url)
	if err != nil {
		return fmt.Errorf("parsing ISSUEDOG_HUB_URL: %w", err)
	}
	if err := os.MkdirAll(set.certCache, 0o700); err != nil {
		return fmt.Errorf("making the certificate cache: %w", err)
	}
	if err := os.Chmod(set.certCache, 0o700); err != nil {
		return fmt.Errorf("making the certificate cache private: %w", err)
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(strings.TrimSuffix(u.Hostname(), ".")),
		Cache:      autocert.DirCache(set.certCache),
		Email:      set.tlsEmail,
	}
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, set.url+r.URL.RequestURI(), http.StatusMovedPermanently)
	})

	l, err := net.Listen("tcp", set.listen)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", set.listen, err)
	}
	host, _, _ := net.SplitHostPort(set.listen) // readSettings checked it
	challengeAddr := net.JoinHostPort(host, challengePort)
	challenge, err := net.Listen("tcp", challengeAddr)
	if err != nil {
		return errors.Join(fmt.Errorf("listening on %s: %w", challengeAddr, err), l.Close())
	}
	srv := &http.Server{Handler: handler, TLSConfig: m.TLSConfig(), ReadHeaderTimeout: 10 * time.Second}
	plain := &http.Server{Handler: m.HTTPHandler(redirect), ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 2)
	go func() { served <- fmt.Errorf("serving on %s: %w", l.Addr(), srv.ServeTLS(l, "", "")) }()
	go func() { served <- fmt.Errorf("serving on %s: %w", challenge.Addr(), plain.Serve(challenge)) }()
	logr.Infof("hub listening on https://%s, and on http://%s for Let's Encrypt's challenge and the redirect to %s, with the callback URL %s",
		l.Addr(), challenge.Addr(), set.url, set.url+hub.CallbackPath)
	select {
	case err = <-served:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	for _, s := range []*http.Server{srv, plain} {
		if serr := s.Shutdown(shutdownCtx); serr != nil {
			err = errors.Join(err, fmt.Errorf("stopping the server: %w", serr))
		}
	}
	return err
}

// settings are the hub's own, from the environment (docs/hub.md).
type settings struct {
	appID                  int64
	clientID, clientSecret string
	url                    string // the public base URL, with no trailing slash
	listen                 string // host:port
	store                  string // the SQLite file
	keyPath                string // the App's key, app-key.pem in the state directory
	tls                    bool   // serving HTTPS with a certificate from Let's Encrypt
	tlsEmail               string // the Let's Encrypt account's contact, with TLS on, or none
	certCache              string // autocert's cache, certCacheName in the state directory, with TLS on
}

// defaultListen and defaultTLSListen are the addresses the hub listens on
// when ISSUEDOG_HUB_LISTEN is unset, with TLS off and on.
const (
	defaultListen    = ":8080"
	defaultTLSListen = ":443"
)

// certCacheName is the directory in the state directory where autocert
// keeps the certificate and the Let's Encrypt account's key, with TLS on.
const certCacheName = "autocert"

// storeName is the store's file name in the state directory, when
// ISSUEDOG_HUB_STORE is unset.
const storeName = "hub.sqlite"

// readSettings reads the hub's settings from environ. Each error names the
// setting and says what it must be. An empty setting is an unset one.
func readSettings(environ []string) (settings, error) {
	env := envMap(environ)
	state, err := stateDir(env)
	if err != nil {
		return settings{}, err
	}
	set := settings{keyPath: appkey.DefaultPath(state)}
	switch v := env["ISSUEDOG_HUB_TLS"]; v {
	case "", "off":
	case "letsencrypt":
		set.tls = true
		set.tlsEmail = env["ISSUEDOG_HUB_TLS_EMAIL"]
		set.certCache = filepath.Join(state, certCacheName)
	default:
		return settings{}, fmt.Errorf("ISSUEDOG_HUB_TLS is %q, not letsencrypt or off", v)
	}
	raw := env["ISSUEDOG_HUB_APP_ID"]
	if set.appID, err = strconv.ParseInt(raw, 10, 64); err != nil || set.appID <= 0 {
		return settings{}, fmt.Errorf("ISSUEDOG_HUB_APP_ID is %q, not a positive number", raw)
	}
	for _, s := range []struct {
		name, what string
		to         *string
	}{
		{"ISSUEDOG_HUB_CLIENT_ID", "the App's client ID", &set.clientID},
		{"ISSUEDOG_HUB_CLIENT_SECRET", "a client secret of the App's", &set.clientSecret},
	} {
		v := env[s.name]
		if v == "" || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || r == '"' || r == '\'' }) {
			return settings{}, fmt.Errorf("%s is %q, not %s: one word, with no spaces or quotes", s.name, v, s.what)
		}
		*s.to = v
	}
	if set.url, err = baseURL(env["ISSUEDOG_HUB_URL"]); err != nil {
		return settings{}, err
	}
	if set.tls {
		if err := tlsURL(set.url); err != nil {
			return settings{}, err
		}
	}
	set.listen = env["ISSUEDOG_HUB_LISTEN"]
	if set.listen == "" {
		set.listen = defaultListen
		if set.tls {
			set.listen = defaultTLSListen
		}
	}
	if _, port, err := net.SplitHostPort(set.listen); err != nil || !validPort(port) {
		return settings{}, fmt.Errorf("ISSUEDOG_HUB_LISTEN is %q, not host:port, such as %s or 127.0.0.1:8080", set.listen, defaultListen)
	}
	set.store = env["ISSUEDOG_HUB_STORE"]
	if set.store == "" {
		set.store = filepath.Join(state, storeName)
	}
	if !filepath.IsAbs(set.store) {
		return settings{}, fmt.Errorf("ISSUEDOG_HUB_STORE is %q, not an absolute path", set.store)
	}
	return set, nil
}

// baseURL checks ISSUEDOG_HUB_URL, the hub's public base URL, and returns it
// without its trailing slash: an absolute http or https URL with a host, and
// no query or fragment, since the callback URL is it with a path added.
func baseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", fmt.Errorf("ISSUEDOG_HUB_URL is %q, not the hub's public http or https URL with no query or fragment, such as https://hub.example.com", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

// tlsURL checks ISSUEDOG_HUB_URL, as baseURL returned it, with TLS on: an
// https URL whose host is a DNS name Let's Encrypt can issue a certificate
// for, not an IP address or localhost, with no port or port 443, since the
// certificate is for that name and browsers reach it on that port.
func tlsURL(base string) error {
	u, err := url.Parse(base)
	host := ""
	if err == nil {
		host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	}
	if err != nil || u.Scheme != "https" || net.ParseIP(host) != nil || host == "localhost" ||
		!strings.Contains(host, ".") || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("ISSUEDOG_HUB_URL is %q, not an https URL whose host is a DNS name, not an IP address or localhost, with no port or port 443, such as https://hub.example.com, as ISSUEDOG_HUB_TLS=letsencrypt needs", base)
	}
	return nil
}

// validPort reports whether port is a port number, 0 to 65535.
func validPort(port string) bool {
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

// defaultStateDir is the image's state directory, a volume, where the App's
// key and the store are.
const defaultStateDir = "/state"

// stateDir is ISSUEDOG_HUB_STATE_DIR when it is set and not empty, as the
// daemon's ISSUEDOG_STATE_DIR replaces its own, else defaultStateDir.
func stateDir(env map[string]string) (string, error) {
	dir := env["ISSUEDOG_HUB_STATE_DIR"]
	if dir == "" {
		return defaultStateDir, nil
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("ISSUEDOG_HUB_STATE_DIR is %q, not an absolute path", dir)
	}
	return dir, nil
}

// envMap reads environ's NAME=value entries; a later one wins.
func envMap(environ []string) map[string]string {
	env := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return env
}

// printOut writes the program's own plain output, the version or help, and
// returns the exit code: 0, or 1 if stdout can't take it.
func printOut(stdout io.Writer, text string) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		logr.Errorf("writing to stdout: %v", err)
		return 1
	}
	return 0
}

// command runs "key import": it stores the App's key from stdin, by default
// in the state directory, with appkey.Import, as the daemon's key import
// does.
func command(args []string, state string, stdin io.Reader, stdout io.Writer) int {
	if len(args) < 2 || args[0] != "key" || args[1] != "import" {
		logr.Error(usage)
		return 2
	}
	fs := flag.NewFlagSet("issuedog-hub key import", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // usage goes through logr
	path := fs.String("path", appkey.DefaultPath(state), "the key file")
	err := fs.Parse(args[2:])
	if errors.Is(err, flag.ErrHelp) {
		return printOut(stdout, usage+"\n")
	}
	if err == nil && fs.NArg() > 0 {
		err = fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if err != nil {
		logr.Errorf("issuedog-hub key import: %v\n%s", err, usage)
		return 2
	}
	if err := appkey.Import(*path, stdin); err != nil {
		logr.Errorf("importing the App key: %v", err)
		return 1
	}
	logr.Infof("imported the App key to %s", *path)
	return 0
}
