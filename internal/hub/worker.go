package hub

import "time"

// The worker endpoints' paths, which the broker's Handler serves and a
// Source asks, each with the worker token as Authorization: Bearer.
const (
	// TokenPath answers POST with a TokenReply.
	TokenPath = "/worker/token"
	// InfoPath answers GET with an InfoReply.
	InfoPath = "/worker/info"
)

// TokenReply is the token endpoint's answer: an installation token for the
// worker token's repo alone, and when GitHub expires it, in RFC 3339.
type TokenReply struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// InfoReply is the info endpoint's answer: the App's ID and slug, and the
// worker token's installation and repo (owner/name).
type InfoReply struct {
	AppID          int64  `json:"app_id"`
	AppSlug        string `json:"app_slug"`
	InstallationID int64  `json:"installation_id"`
	Repo           string `json:"repo"`
}
