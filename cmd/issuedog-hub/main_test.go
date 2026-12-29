package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/hub"
	"github.com/mertenvg/issuedog/internal/is"
	"github.com/mertenvg/issuedog/internal/logtest"
)

// runLogged runs the program and returns its exit code and what it logged.
// It reads the process-wide logr output, so a test that calls it is not
// parallel.
func runLogged(t *testing.T, args, environ []string, stdin io.Reader) (int, string) {
	t.Helper()
	var logs bytes.Buffer
	stop := logtest.CaptureTo(t, &logs, logr.All)
	defer stop()
	code := run(args, environ, stdin, io.Discard)
	logr.Wait()
	return code, logs.String()
}

// testKey is a new RSA key in PEM, as GitHub gives an App's.
func testKey(t *testing.T) []byte {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	is.NoErr(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

// hubEnv is a state directory holding a usable key, and settings that name
// it and the rest, each set, with none of the defaults' settings.
func hubEnv(t *testing.T) (state string, environ []string) {
	t.Helper()
	state = t.TempDir()
	is.NoErr(t, os.WriteFile(filepath.Join(state, "app-key.pem"), testKey(t), 0o600))
	return state, []string{
		"ISSUEDOG_HUB_STATE_DIR=" + state,
		"ISSUEDOG_HUB_APP_ID=42",
		"ISSUEDOG_HUB_CLIENT_ID=Iv23liClient",
		"ISSUEDOG_HUB_CLIENT_SECRET=0123456789abcdef",
		"ISSUEDOG_HUB_URL=https://hub.example.com/",
	}
}

// TestRunPlainOutput checks that the version and help text go to stdout as
// plain text, not through logr.
func TestRunPlainOutput(t *testing.T) {
	// Not parallel: it reads the process-wide logr output, and sets version.
	oldVersion := version
	version = "v1.2.3"
	t.Cleanup(func() { version = oldVersion })
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-version"}, "issuedog-hub v1.2.3\n"},
		{[]string{"--version"}, "issuedog-hub v1.2.3\n"},
		{[]string{"-h"}, usage + "\n"},
		{[]string{"key", "import", "-h"}, usage + "\n"},
	} {
		var logs, stdout bytes.Buffer
		stop := logtest.CaptureTo(t, &logs, logr.All)
		code := run(tc.args, nil, nil, &stdout)
		logr.Wait()
		stop()
		if code != 0 || stdout.String() != tc.want || logs.Len() != 0 {
			t.Errorf("%q: exit code %d, stdout %q, logs %q; want 0, %q and no logs", tc.args, code, stdout.String(), logs.String(), tc.want)
		}
	}
}

func TestBinaryVersion(t *testing.T) {
	t.Parallel()
	moduleCache := &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261212162007-e94173f0a1b2"}}
	vcsStamped := &debug.BuildInfo{
		Main:     debug.Module{Version: "v0.0.0-20261212162007-e94173f0a1b2+dirty"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "e94173f0a1b2"}},
	}
	for _, tc := range []struct {
		name  string
		built string
		info  *debug.BuildInfo
		ok    bool
		want  string
	}{
		{"ldflags", "x", moduleCache, true, "x"},
		{"module cache", "", moduleCache, true, "v0.0.0-20261212162007-e94173f0a1b2"},
		{"vcs stamped", "", vcsStamped, true, "dev"},
		{"devel", "", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "dev"},
		{"no build info", "", nil, false, "dev"},
	} {
		is.Equal(t, tc.want, binaryVersion(tc.built, tc.info, tc.ok), tc.name)
	}
}

func TestRunUsage(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for _, args := range [][]string{{"-nope"}, {"key"}, {"key", "check"}, {"serve"}, {"key", "import", "extra"}, {"key", "import", "-nope"}} {
		code, logs := runLogged(t, args, nil, nil)
		if code != 2 || !strings.Contains(logs, "usage:") {
			t.Errorf("%q: exit code %d, logs %q; want 2 and the usage", args, code, logs)
		}
	}
}

// TestReadSettings checks the settings read whole, and the defaults of
// those that have one.
func TestReadSettings(t *testing.T) {
	t.Parallel()
	state, environ := hubEnv(t)
	set, err := readSettings(environ)
	is.NoErr(t, err)
	is.Equal(t, settings{
		appID: 42, clientID: "Iv23liClient", clientSecret: "0123456789abcdef",
		url: "https://hub.example.com", listen: ":8080",
		store: filepath.Join(state, "hub.sqlite"), keyPath: filepath.Join(state, "app-key.pem"),
	}, set)

	set, err = readSettings(append(environ,
		"ISSUEDOG_HUB_URL=http://127.0.0.1:8080/hub//",
		"ISSUEDOG_HUB_LISTEN=127.0.0.1:9090",
		"ISSUEDOG_HUB_STORE=/data/hub.db",
	))
	is.NoErr(t, err)
	is.Equal(t, "http://127.0.0.1:8080/hub", set.url)
	is.Equal(t, "127.0.0.1:9090", set.listen)
	is.Equal(t, "/data/hub.db", set.store)

	// The image's state directory, with ISSUEDOG_HUB_STATE_DIR unset or
	// empty.
	for _, dir := range []string{"ISSUEDOG_HUB_STATE_DIR=", "HOME=/elsewhere"} {
		set, err = readSettings(append(environ[1:], dir))
		is.NoErr(t, err)
		is.Equal(t, "/state/hub.sqlite", set.store)
		is.Equal(t, "/state/app-key.pem", set.keyPath)
	}
}

// TestRunRefusesBadSettings checks that each setting, missing or
// malformed, stops the hub before it listens, with an error naming it.
func TestRunRefusesBadSettings(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for _, tc := range []struct {
		name, value string // an empty value unsets the setting
	}{
		{"ISSUEDOG_HUB_APP_ID", ""},
		{"ISSUEDOG_HUB_APP_ID", "abc"},
		{"ISSUEDOG_HUB_APP_ID", "0"},
		{"ISSUEDOG_HUB_APP_ID", "-3"},
		{"ISSUEDOG_HUB_CLIENT_ID", ""},
		{"ISSUEDOG_HUB_CLIENT_ID", "Iv23li Client"},
		{"ISSUEDOG_HUB_CLIENT_ID", `"Iv23liClient"`},
		{"ISSUEDOG_HUB_CLIENT_SECRET", ""},
		{"ISSUEDOG_HUB_CLIENT_SECRET", "0123456789abcdef\r"},
		{"ISSUEDOG_HUB_CLIENT_SECRET", "'0123456789abcdef'"},
		{"ISSUEDOG_HUB_URL", ""},
		{"ISSUEDOG_HUB_URL", "hub.example.com"},
		{"ISSUEDOG_HUB_URL", "ftp://hub.example.com"},
		{"ISSUEDOG_HUB_URL", "https://"},
		{"ISSUEDOG_HUB_URL", "https://hub.example.com/?a=b"},
		{"ISSUEDOG_HUB_URL", "https://hub.example.com/?"},
		{"ISSUEDOG_HUB_URL", "https://hub.example.com/#top"},
		{"ISSUEDOG_HUB_URL", "https://hub.example.com/#"},
		{"ISSUEDOG_HUB_URL", "https://user:pass@hub.example.com"},
		{"ISSUEDOG_HUB_LISTEN", "8080"},
		{"ISSUEDOG_HUB_LISTEN", "127.0.0.1"},
		{"ISSUEDOG_HUB_LISTEN", ":http"},
		{"ISSUEDOG_HUB_LISTEN", ":70000"},
		{"ISSUEDOG_HUB_STORE", "hub.sqlite"},
		{"ISSUEDOG_HUB_STATE_DIR", "state"},
	} {
		_, environ := hubEnv(t)
		var kept []string
		for _, kv := range environ {
			if !strings.HasPrefix(kv, tc.name+"=") {
				kept = append(kept, kv)
			}
		}
		if tc.value != "" {
			kept = append(kept, tc.name+"="+tc.value)
		}
		code, logs := runLogged(t, nil, kept, nil)
		if code != 1 || !strings.Contains(logs, "reading the settings: "+tc.name+" is ") {
			t.Errorf("%s=%q: exit code %d, logs %q; want 1 and an error naming %s", tc.name, tc.value, code, logs, tc.name)
		}
		if strings.Contains(logs, "listening") {
			t.Errorf("%s=%q: logs %q; want the hub to stop before it listens", tc.name, tc.value, logs)
		}
	}
}

// TestRunRefusesBadAppKey checks that a missing or loose key stops the hub
// before it opens the store, naming the key's path.
func TestRunRefusesBadAppKey(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	for name, tc := range map[string]struct {
		perm os.FileMode
		want string
	}{
		"missing":   {0, "no such file or directory"},
		"mode 0640": {0o640, "mode 0640 gives access to group or others"},
	} {
		t.Run(name, func(t *testing.T) {
			state, environ := hubEnv(t)
			path := filepath.Join(state, "app-key.pem")
			if tc.perm == 0 {
				is.NoErr(t, os.Remove(path))
			} else {
				is.NoErr(t, os.Chmod(path, tc.perm))
			}
			code, logs := runLogged(t, nil, environ, nil)
			if code != 1 || !strings.Contains(logs, "loading the App key: ") || !strings.Contains(logs, path) || !strings.Contains(logs, tc.want) {
				t.Errorf("exit code %d, logs %q; want 1 and the key error naming %s and %q", code, logs, path, tc.want)
			}
			if _, err := os.Stat(filepath.Join(state, "hub.sqlite")); !os.IsNotExist(err) {
				t.Errorf("the store: %v; want none made", err)
			}
		})
	}
}

// TestRunKeyImport checks that key import stores the key from stdin with
// mode 0600, in the state directory or at -path, and refuses what isn't one.
func TestRunKeyImport(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	key := testKey(t)
	state := t.TempDir()
	environ := []string{"ISSUEDOG_HUB_STATE_DIR=" + state}
	path := filepath.Join(state, "app-key.pem")
	code, logs := runLogged(t, []string{"key", "import"}, environ, bytes.NewReader(key))
	if code != 0 || !strings.Contains(logs, "imported the App key to "+path) {
		t.Errorf("key import: exit code %d, logs %q; want 0 and the path", code, logs)
	}
	got, err := os.ReadFile(path)
	is.NoErr(t, err)
	is.True(t, bytes.Equal(key, got), "the stored key is the one imported")
	info, err := os.Stat(path)
	is.NoErr(t, err)
	is.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	other := filepath.Join(t.TempDir(), "key.pem")
	code, _ = runLogged(t, []string{"key", "import", "-path", other}, environ, bytes.NewReader(key))
	is.Equal(t, 0, code)
	info, err = os.Stat(other)
	is.NoErr(t, err)
	is.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	code, logs = runLogged(t, []string{"key", "import"}, environ, strings.NewReader("not a key"))
	if code != 1 || !strings.Contains(logs, "importing the App key: app key "+path) {
		t.Errorf("bad key: exit code %d, logs %q; want 1 and the import's error", code, logs)
	}
	got, err = os.ReadFile(path)
	is.NoErr(t, err)
	is.True(t, bytes.Equal(key, got), "a refused import leaves the stored key")
}

// listenWriter takes logr's lines and sends the address of the hub
// listening line on addr, once.
type listenWriter struct {
	mu   sync.Mutex
	logs bytes.Buffer
	addr chan string
	sent bool
}

var listening = regexp.MustCompile(`hub listening on http://(\S+),`)

func (w *listenWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logs.Write(p)
	if m := listening.FindSubmatch(p); m != nil && !w.sent {
		w.sent = true
		w.addr <- string(m[1])
	}
	return len(p), nil
}

func (w *listenWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.logs.String()
}

// TestRunServes starts the hub on a free port and checks that it serves
// the sign-in pages and the worker endpoints, then stops on a signal.
func TestRunServes(t *testing.T) {
	// Not parallel: it reads the process-wide logr output.
	state, environ := hubEnv(t)
	environ = append(environ, "ISSUEDOG_HUB_LISTEN=127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	old := notifyContext
	t.Cleanup(func() { notifyContext = old; cancel() })
	notifyContext = func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
		return ctx, func() {}
	}
	w := &listenWriter{addr: make(chan string, 1)}
	stop := logtest.CaptureTo(t, w, logr.All)
	defer stop()
	done := make(chan int, 1)
	go func() { done <- run(nil, environ, nil, io.Discard) }()

	var addr string
	select {
	case addr = <-w.addr:
	case code := <-done:
		logr.Wait()
		t.Fatalf("exit code %d before listening, logs %q", code, w.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("no listening line, logs %q", w.String())
	}
	base := "http://" + addr
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Get(base + "/")
	is.NoErr(t, err)
	body, err := io.ReadAll(resp.Body)
	is.NoErr(t, err)
	is.NoErr(t, resp.Body.Close())
	is.Equal(t, http.StatusOK, resp.StatusCode, "GET /")
	is.True(t, strings.Contains(string(body), `href="`+hub.LoginPath+`"`), "the home page links to the sign-in: "+string(body))

	resp, err = client.Get(base + hub.LoginPath)
	is.NoErr(t, err)
	is.NoErr(t, resp.Body.Close())
	is.Equal(t, http.StatusFound, resp.StatusCode, "GET "+hub.LoginPath)
	to, err := url.Parse(resp.Header.Get("Location"))
	is.NoErr(t, err)
	is.Equal(t, "https://github.com/login/oauth/authorize", to.Scheme+"://"+to.Host+to.Path)
	is.Equal(t, "Iv23liClient", to.Query().Get("client_id"))
	is.Equal(t, "https://hub.example.com"+hub.CallbackPath, to.Query().Get("redirect_uri"))

	for _, ep := range []struct{ method, path string }{{http.MethodPost, hub.TokenPath}, {http.MethodGet, hub.InfoPath}} {
		req, err := http.NewRequest(ep.method, base+ep.path, nil)
		is.NoErr(t, err)
		req.Header.Set("Authorization", "Bearer not-a-worker-token")
		resp, err := client.Do(req)
		is.NoErr(t, err)
		is.NoErr(t, resp.Body.Close())
		is.Equal(t, http.StatusUnauthorized, resp.StatusCode, ep.method+" "+ep.path)
	}

	cancel()
	select {
	case code := <-done:
		is.Equal(t, 0, code)
	case <-time.After(30 * time.Second):
		t.Fatal("the hub didn't stop on the signal")
	}
	logr.Wait()
	for _, want := range []string{
		"loaded the App key from " + filepath.Join(state, "app-key.pem"),
		"opened the store at " + filepath.Join(state, "hub.sqlite"),
		"with the callback URL https://hub.example.com" + hub.CallbackPath,
		"stopped on a signal",
	} {
		is.True(t, strings.Contains(w.String(), want), "logs hold "+want+": "+w.String())
	}
	_, err = os.Stat(filepath.Join(state, "hub.sqlite"))
	is.NoErr(t, err)
	_, err = client.Get(base + "/")
	is.True(t, err != nil, "the hub no longer listens")
}
