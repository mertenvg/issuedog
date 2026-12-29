package hub

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// session is a signed-in user, as the session cookie holds it: their login,
// their ID in the store, the CSRF token every form of theirs carries, and
// when it ends. It holds no GitHub token: the user's is used only in the
// callback, to read who they are.
type session struct {
	Login   string    `json:"login"`
	UserID  int64     `json:"user_id"`
	CSRF    string    `json:"csrf"`
	Expires time.Time `json:"expires"`
}

// sealer seals a session into a cookie's value with AES-GCM, which signs it
// as it hides it, under a key drawn when the sealer is made: a session
// sealed by another sealer, as before a restart, doesn't open.
type sealer struct{ aead cipher.AEAD }

func newSealer() (*sealer, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	return &sealer{aead: aead}, nil
}

// sessionAD binds a sealed value to its use, so no other value the sealer
// might seal opens as a session.
var sessionAD = []byte("issuedog hub session")

// seal returns s sealed, in base64url: a random nonce, then the ciphertext.
func (k *sealer) seal(s session) (string, error) {
	plain, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("seal the session: %w", err)
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("seal the session: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(k.aead.Seal(nonce, nonce, plain, sessionAD)), nil
}

// open returns the session sealed in value, if the sealer sealed it and it
// hasn't ended by now.
func (k *sealer) open(value string, now time.Time) (session, error) {
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return session{}, fmt.Errorf("open the session: %w", err)
	}
	n := k.aead.NonceSize()
	if len(b) < n {
		return session{}, errors.New("open the session: too short")
	}
	plain, err := k.aead.Open(nil, b[:n], b[n:], sessionAD)
	if err != nil {
		return session{}, fmt.Errorf("open the session: %w", err)
	}
	var s session
	if err := json.Unmarshal(plain, &s); err != nil {
		return session{}, fmt.Errorf("open the session: %w", err)
	}
	if !now.Before(s.Expires) {
		return session{}, errors.New("open the session: it has ended")
	}
	return s, nil
}
