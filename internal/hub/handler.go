package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Handler serves the worker endpoints, each taking the worker token as
// Authorization: Bearer <worker token>:
//
//   - POST TokenPath answers a TokenReply, an installation token for the
//     worker token's repo alone and its expiry;
//   - GET InfoPath answers an InfoReply, the App's ID and slug and the
//     worker token's installation and repo.
//
// Neither takes a repo: the worker token names it. A missing, unknown or
// revoked worker token gets 401, with nothing said of which.
func (b *Broker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+TokenPath, func(w http.ResponseWriter, r *http.Request) {
		workerToken, ok := bearer(r)
		if !ok {
			unauthorized(w)
			return
		}
		t, err := b.Mint(r.Context(), workerToken)
		if err != nil {
			fail(w, err)
			return
		}
		// To the second, in UTC, so it encodes in RFC 3339 as GitHub gave it.
		reply(w, TokenReply{Token: t.Token, ExpiresAt: t.ExpiresAt.UTC().Truncate(time.Second)})
	})
	mux.HandleFunc("GET "+InfoPath, func(w http.ResponseWriter, r *http.Request) {
		workerToken, ok := bearer(r)
		if !ok {
			unauthorized(w)
			return
		}
		info, err := b.Info(r.Context(), workerToken)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, InfoReply(info))
	})
	return mux
}

// bearer is the request's bearer token, if it has a non-empty one.
func bearer(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token, ok && token != ""
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
}

// fail answers 401 for a worker token that is unknown or revoked, and 500,
// with no detail, for anything else, such as GitHub refusing a mint.
func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRevoked) {
		unauthorized(w)
		return
	}
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
