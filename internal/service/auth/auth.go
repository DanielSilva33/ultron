// Package auth issues and checks bearer tokens. A token is random, carries
// its class in clear, and is stored only as a SHA-256 hash.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

const prefix = "ult_"

var ErrInvalidToken = errors.New("invalid token")

// Generate returns a fresh token for class c.
func Generate(c domain.Class) (string, error) {
	if !c.Valid() {
		return "", errors.New("unknown class " + string(c))
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + string(c) + "_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// Hash is the stored form of a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Authenticator maps a presented token to its class.
type Authenticator struct {
	hashes map[domain.Class][]byte
}

// NewAuthenticator takes hex SHA-256 hashes per class. A class with no hash
// cannot authenticate.
func NewAuthenticator(hexHashes map[domain.Class]string) (*Authenticator, error) {
	a := &Authenticator{hashes: map[domain.Class][]byte{}}
	for c, h := range hexHashes {
		if !c.Valid() {
			return nil, errors.New("unknown class " + string(c))
		}
		raw, err := hex.DecodeString(h)
		if err != nil || len(raw) != sha256.Size {
			return nil, errors.New("bad hash for class " + string(c))
		}
		a.hashes[c] = raw
	}
	return a, nil
}

// Authenticate compares against every class in constant time per class, so
// timing does not reveal which class matched.
func (a *Authenticator) Authenticate(token string) (domain.Class, error) {
	if !strings.HasPrefix(token, prefix) || len(token) > 128 {
		return "", ErrInvalidToken
	}
	sum := sha256.Sum256([]byte(token))
	var found domain.Class
	for _, c := range domain.Classes {
		h, ok := a.hashes[c]
		if ok && subtle.ConstantTimeCompare(sum[:], h) == 1 {
			found = c
		}
	}
	if found == "" {
		return "", ErrInvalidToken
	}
	return found, nil
}
