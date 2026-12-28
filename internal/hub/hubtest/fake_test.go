package hubtest_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/hub"
	"github.com/mertenvg/issuedog/internal/hub/hubtest"
	"github.com/mertenvg/issuedog/internal/is"
)

// send sends method to path on f with auth as Authorization unless it is
// empty, decodes a 200's answer into v, and returns the status.
func send(t *testing.T, f *hubtest.Fake, method, path, auth string, v any) int {
	t.Helper()
	req, err := http.NewRequest(method, f.URL()+path, nil)
	is.NoErr(t, err)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := (&http.Client{Transport: f.Transport()}).Do(req)
	is.NoErr(t, err)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK && v != nil {
		is.NoErr(t, json.NewDecoder(resp.Body).Decode(v))
	}
	return resp.StatusCode
}

func TestFakeServesAndRecords(t *testing.T) {
	t.Parallel()
	f := hubtest.New(t, hubtest.Config{WorkerToken: "wt", AppID: 7, Slug: "issuedog", InstallationID: 42, Repo: "acme/widgets", TokenExpiry: 10 * time.Minute})

	var info hub.InfoReply
	is.Equal(t, http.StatusOK, send(t, f, http.MethodGet, hub.InfoPath, "Bearer wt", &info))
	is.Equal(t, hub.InfoReply{AppID: 7, AppSlug: "issuedog", InstallationID: 42, Repo: "acme/widgets"}, info)
	for i, want := range []string{"hub-token-1", "hub-token-2"} {
		var tok hub.TokenReply
		is.Equal(t, http.StatusOK, send(t, f, http.MethodPost, hub.TokenPath, "Bearer wt", &tok))
		is.Equal(t, want, tok.Token, i)
		ahead := time.Until(tok.ExpiresAt)
		is.True(t, ahead > 9*time.Minute && ahead <= 10*time.Minute, "expires TokenExpiry from the mint, not", ahead)
	}
	is.Equal(t, http.StatusUnauthorized, send(t, f, http.MethodPost, hub.TokenPath, "Bearer other", nil))
	is.Equal(t, http.StatusUnauthorized, send(t, f, http.MethodGet, hub.InfoPath, "token wt", nil))
	is.Equal(t, http.StatusUnauthorized, send(t, f, http.MethodGet, hub.InfoPath, "", nil))

	is.Equal(t, []hubtest.Request{
		{Method: http.MethodGet, Path: hub.InfoPath, Bearer: "wt"},
		{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "wt"},
		{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "wt"},
		{Method: http.MethodPost, Path: hub.TokenPath, Bearer: "other"},
		{Method: http.MethodGet, Path: hub.InfoPath, Bearer: ""},
		{Method: http.MethodGet, Path: hub.InfoPath, Bearer: ""},
	}, f.Requests())
}

func TestFakeRevoked(t *testing.T) {
	t.Parallel()
	f := hubtest.New(t, hubtest.Config{WorkerToken: "wt", AppID: 7, Slug: "issuedog", InstallationID: 42, Repo: "acme/widgets"})
	is.Equal(t, http.StatusOK, send(t, f, http.MethodPost, hub.TokenPath, "Bearer wt", nil))

	f.Revoke()
	for range 2 {
		is.Equal(t, http.StatusUnauthorized, send(t, f, http.MethodPost, hub.TokenPath, "Bearer wt", nil))
		is.Equal(t, http.StatusUnauthorized, send(t, f, http.MethodGet, hub.InfoPath, "Bearer wt", nil))
	}
	is.Len(t, 5, f.Requests(), "the refused requests are recorded too")
}
