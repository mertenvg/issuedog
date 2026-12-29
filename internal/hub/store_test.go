package hub

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mertenvg/issuedog/internal/is"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	is.NoErr(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// register puts a user and a repo and returns their IDs.
func register(t *testing.T, s *Store, login, repo string, installationID int64) (userID, registrationID int64) {
	t.Helper()
	ctx := context.Background()
	userID, err := s.PutUser(ctx, login)
	is.NoErr(t, err)
	registrationID, err = s.PutRegistration(ctx, repo, installationID)
	is.NoErr(t, err)
	return userID, registrationID
}

func TestFileKeepsOnlyTheHash(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	userID, regID := register(t, s, "octocat", "acme/widgets", 42)

	token, err := s.IssueWorkerToken(ctx, regID, userID)
	is.NoErr(t, err)
	raw, err := base64.RawURLEncoding.DecodeString(token)
	is.NoErr(t, err, "base64url without padding")
	is.Len(t, 32, raw)
	is.NoErr(t, s.Close())

	b, err := os.ReadFile(path)
	is.NoErr(t, err)
	is.False(t, strings.Contains(string(b), token), "the file holds the plaintext")
	is.True(t, strings.Contains(string(b), hash(token)), "the file holds the hash's hex")
}

func TestIssueLookUpRevoke(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	issued := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("CET", 3600))
	s.now = func() time.Time { return issued }
	userID, regID := register(t, s, "octocat", "acme/widgets", 42)

	token, err := s.IssueWorkerToken(ctx, regID, userID)
	is.NoErr(t, err)
	other, err := s.IssueWorkerToken(ctx, regID, userID)
	is.NoErr(t, err)
	is.True(t, token != other, "each token is drawn afresh")

	w, err := s.LookupWorkerToken(ctx, token)
	is.NoErr(t, err)
	is.Equal(t, WorkerToken{
		ID:           1,
		Registration: Registration{ID: regID, Repo: "acme/widgets", InstallationID: 42},
		Issuer:       "octocat",
		IssuedAt:     issued.UTC(),
	}, w)
	is.False(t, w.Revoked())

	revoked := issued.Add(time.Hour)
	s.now = func() time.Time { return revoked }
	is.NoErr(t, s.RevokeWorkerToken(ctx, token))
	w, err = s.LookupWorkerToken(ctx, token)
	is.NoErr(t, err)
	is.True(t, w.Revoked())
	is.Equal(t, revoked.UTC(), w.RevokedAt)

	s.now = func() time.Time { return revoked.Add(time.Hour) }
	is.NoErr(t, s.RevokeWorkerToken(ctx, token), "revoking again")
	w, err = s.LookupWorkerToken(ctx, token)
	is.NoErr(t, err)
	is.Equal(t, revoked.UTC(), w.RevokedAt, "the first revoked time stays")

	w, err = s.LookupWorkerToken(ctx, other)
	is.NoErr(t, err)
	is.False(t, w.Revoked(), "the other token is still live")

	_, err = s.LookupWorkerToken(ctx, "never-issued")
	is.ErrIs(t, err, ErrNotFound)
	is.ErrIs(t, s.RevokeWorkerToken(ctx, "never-issued"), ErrNotFound)
}

func TestTokensKeepTheirOwnRegistration(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	userID, widgets := register(t, s, "octocat", "acme/widgets", 42)
	_, gadgets := register(t, s, "octocat", "other/gadgets", 77)
	is.True(t, widgets != gadgets)

	widgetsToken, err := s.IssueWorkerToken(ctx, widgets, userID)
	is.NoErr(t, err)
	gadgetsToken, err := s.IssueWorkerToken(ctx, gadgets, userID)
	is.NoErr(t, err)

	w, err := s.LookupWorkerToken(ctx, widgetsToken)
	is.NoErr(t, err)
	is.Equal(t, Registration{ID: widgets, Repo: "acme/widgets", InstallationID: 42}, w.Registration)
	w, err = s.LookupWorkerToken(ctx, gadgetsToken)
	is.NoErr(t, err)
	is.Equal(t, Registration{ID: gadgets, Repo: "other/gadgets", InstallationID: 77}, w.Registration)
}

func TestReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a dir with spaces & a %", "hub.db")
	is.NoErr(t, os.Mkdir(filepath.Dir(path), 0o755))
	s := open(t, path)
	userID, regID := register(t, s, "octocat", "acme/widgets", 42)
	token, err := s.IssueWorkerToken(ctx, regID, userID)
	is.NoErr(t, err)
	is.NoErr(t, s.Close())
	_, err = os.Stat(path)
	is.NoErr(t, err, "the file is where Open was told")

	s = open(t, path)
	w, err := s.LookupWorkerToken(ctx, token)
	is.NoErr(t, err)
	is.Equal(t, Registration{ID: regID, Repo: "acme/widgets", InstallationID: 42}, w.Registration)
	is.Equal(t, "octocat", w.Issuer)

	again, err := s.PutUser(ctx, "octocat")
	is.NoErr(t, err)
	is.Equal(t, userID, again, "a known login keeps its ID")
	again, err = s.PutRegistration(ctx, "acme/widgets", 43)
	is.NoErr(t, err)
	is.Equal(t, regID, again, "a known repo keeps its ID")
	w, err = s.LookupWorkerToken(ctx, token)
	is.NoErr(t, err)
	is.Equal(t, int64(43), w.Registration.InstallationID, "with its new installation ID")
}

func TestRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	for _, repo := range []string{"", "acme", "/widgets", "acme/", "acme/widgets/x"} {
		_, err := s.PutRegistration(ctx, repo, 1)
		is.Err(t, err, "owner/name")
	}
	_, err := s.PutUser(ctx, "")
	is.Err(t, err, "empty login")

	userID, regID := register(t, s, "octocat", "acme/widgets", 42)
	_, err = s.IssueWorkerToken(ctx, regID+1, userID)
	is.Err(t, err, "FOREIGN KEY")
	_, err = s.IssueWorkerToken(ctx, regID, userID+1)
	is.Err(t, err, "FOREIGN KEY")
}

func TestWorkerTokensByRepoAndIssue(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { at = at.Add(time.Minute); return at }
	octocat, widgets := register(t, s, "octocat", "acme/widgets", 42)
	hubot, gadgets := register(t, s, "hubot", "acme/gadgets", 43)

	first, err := s.IssueWorkerToken(ctx, widgets, octocat)
	is.NoErr(t, err)
	_, err = s.IssueWorkerToken(ctx, gadgets, octocat)
	is.NoErr(t, err)
	_, err = s.IssueWorkerToken(ctx, widgets, hubot)
	is.NoErr(t, err)
	_, err = s.IssueWorkerToken(ctx, widgets, octocat)
	is.NoErr(t, err)
	is.NoErr(t, s.RevokeWorkerToken(ctx, first))

	tokens, err := s.WorkerTokens(ctx, octocat)
	is.NoErr(t, err)
	var got []string
	for _, w := range tokens {
		got = append(got, fmt.Sprintf("%d %s %s %v", w.ID, w.Registration.Repo, w.IssuedAt.Format("15:04"), w.Revoked()))
		is.Equal(t, "octocat", w.Issuer)
	}
	is.Equal(t, []string{"2 acme/gadgets 09:02 false", "1 acme/widgets 09:01 true", "4 acme/widgets 09:04 false"}, got,
		"the user's own, by repo and then by issue, revoked ones too")

	none, err := s.WorkerTokens(ctx, octocat+hubot)
	is.NoErr(t, err)
	is.Len(t, 0, none)

	h, err := s.issuedHash(ctx, 1, octocat)
	is.NoErr(t, err)
	is.Equal(t, hash(first), h)
	_, err = s.issuedHash(ctx, 3, octocat)
	is.ErrIs(t, err, ErrNotFound, "another user's token")
	_, err = s.issuedHash(ctx, 99, octocat)
	is.ErrIs(t, err, ErrNotFound)
}
